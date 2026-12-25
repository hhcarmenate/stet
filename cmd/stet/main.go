package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hhcarmenate/stet/definition"
	"github.com/hhcarmenate/stet/internal/claude"
	"github.com/hhcarmenate/stet/internal/codex"
	"github.com/hhcarmenate/stet/internal/engine"
	"github.com/hhcarmenate/stet/internal/mock"
)

// version is set by release builds with -ldflags "-X main.version=...".
var version string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("stet", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: stet [options] -- <topic>")
		fmt.Fprintln(flags.Output(), "       stet [options] --suggest [-- <area>]")
		fmt.Fprintln(flags.Output(), "       stet [options] --deliver <run-directory>")
		fmt.Fprintln(flags.Output(), "       stet [options] --from <run-directory> [--format article] [--language Spanish]")
		fmt.Fprintln(flags.Output(), "       stet --confirm <run-directory> --draft-sha256 <sha256>")
		fmt.Fprintln(flags.Output(), "       stet --resume <run-directory> --authorize-resume --instructions <brief> [additional budget options]")
		flags.PrintDefaults()
	}
	runtimeName := flags.String("runtime", "claude", "role runtime: claude, codex or mock")
	executable := flags.String("claude-bin", "", "absolute path to the native Claude Code binary")
	codexBin := flags.String("codex-bin", "", "absolute path to the native Codex binary")
	model := flags.String("model", "", "optional model override for the chosen runtime")
	timeout := flags.Duration("timeout", 5*time.Minute, "timeout per session")
	language := flags.String("language", "English", "language of the LinkedIn post")
	formatName := flags.String("format", engine.DefaultFormat, "what to write: post or article")
	fromDir := flags.String("from", "", "reuse the research of an approved run to write another format or language")
	maxReviews := flags.Int("max-reviews", 0, "maximum number of reviews (0 uses workflow default)")
	maxResearches := flags.Int("max-researches", 0, "maximum number of research sessions, including the first (0 uses workflow default)")
	author := flags.String("author", os.Getenv("STET_AUTHOR"), "who signs the post, for example \"Ada Lovelace, a backend developer\" (default $STET_AUTHOR)")
	voiceFile := flags.String("voice", os.Getenv("STET_VOICE"), "file with samples of your writing and experiences you approve, or \"none\" (default $STET_VOICE or voice.md in $STET_HOME)")
	outputDir := flags.String("output-dir", "", "local directory for run artifacts (default $STET_HOME/runs or ~/.stet/runs)")
	showVersion := flags.Bool("version", false, "print the version and exit")
	topicFile := flags.String("topic-file", "", "read topic from a UTF-8 file instead of an argument")
	suggest := flags.Bool("suggest", false, "propose topics instead of writing a post; the argument narrows the area")
	ideas := flags.Int("ideas", 5, "number of topics for --suggest")
	deliveryDir := flags.String("deliver", "", "verify and deliver an existing run; re-review a changed draft")
	confirmDir := flags.String("confirm", "", "explicitly confirm the whole approved draft as a human")
	confirmHash := flags.String("draft-sha256", "", "exact approved draft hash for --confirm")
	resumeDir := flags.String("resume", "", "continue a run that reached a review or research limit")
	authorized := flags.Bool("authorize-resume", false, "explicit human authorization to continue the run")
	instructions := flags.String("instructions", "", "human editorial instructions for the continuation")
	additionalReviews := flags.Int("additional-reviews", 0, "add this many reviews to the persisted limit")
	additionalResearches := flags.Int("additional-researches", 0, "add this many research sessions to the persisted limit")
	researchFirst := flags.Bool("research-first", false, "resume with complementary research using available budget")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Println("stet", buildVersion())
		return nil
	}
	topic := strings.Join(flags.Args(), " ")
	if *fromDir != "" && (flags.NArg() != 0 || *topicFile != "" || *confirmDir != "" || *deliveryDir != "" || *resumeDir != "") {
		return fmt.Errorf("--from takes its topic from the run and starts a new one")
	}
	if *confirmDir != "" {
		if *suggest || flags.NArg() != 0 || *topicFile != "" || *deliveryDir != "" || *resumeDir != "" ||
			*authorized || *instructions != "" || *additionalReviews != 0 || *additionalResearches != 0 || *researchFirst {
			return fmt.Errorf("--confirm is a standalone operation")
		}
		summary, err := engine.ConfirmDraft(ctx, *confirmDir, *confirmHash)
		if err != nil {
			return err
		}
		return printSummary(summary)
	}
	if *confirmHash != "" {
		return fmt.Errorf("--draft-sha256 requires --confirm")
	}
	if (*deliveryDir != "" || *resumeDir != "") && (flags.NArg() != 0 || *topicFile != "") {
		return fmt.Errorf("--deliver and --resume cannot be combined with a topic")
	}
	if *resumeDir != "" && (*deliveryDir != "" || *maxReviews != 0 || *maxResearches != 0) {
		return fmt.Errorf("--resume uses the saved run and its additional budget options")
	}
	if *resumeDir == "" && (*authorized || *instructions != "" || *additionalReviews != 0 || *additionalResearches != 0 || *researchFirst) {
		return fmt.Errorf("continuation options require --resume")
	}
	if *suggest && (*confirmDir != "" || *deliveryDir != "" || *resumeDir != "") {
		return fmt.Errorf("--suggest is a standalone operation")
	}
	if *topicFile != "" {
		if flags.NArg() != 0 {
			return fmt.Errorf("provide a topic argument or --topic-file")
		}
		data, err := os.ReadFile(*topicFile)
		if err != nil {
			return err
		}
		topic = strings.TrimPrefix(string(data), "\ufeff")
	}
	topic = strings.TrimSpace(topic)
	if !utf8.ValidString(topic) || len(topic) > 8192 || *timeout <= 0 {
		return fmt.Errorf("the topic must be UTF-8 and at most 8192 bytes, and timeout must be positive")
	}
	byline := strings.TrimSpace(*author)
	if !utf8.ValidString(byline) || len(byline) > 200 || strings.ContainsAny(byline, "\r\n") {
		return fmt.Errorf("the author must be one line of UTF-8 text, at most 200 bytes")
	}
	request := engine.Request{Topic: topic, Language: strings.TrimSpace(*language), Author: byline, MaxReviews: *maxReviews, MaxResearches: *maxResearches}
	var runtime engine.Runtime
	switch *runtimeName {
	case "claude":
		runtime = &claude.Adapter{Binary: *executable, Model: *model, Timeout: *timeout}
	case "codex":
		runtime = &codex.Adapter{Binary: *codexBin, Model: *model, Timeout: *timeout}
	case "mock":
		runtime = mock.Adapter{}
	default:
		return fmt.Errorf("unknown runtime %q", *runtimeName)
	}
	if *resumeDir == "" && *deliveryDir == "" {
		var err error
		if request.Voice, request.Experiences, err = readVoice(*voiceFile); err != nil {
			return err
		}
	}
	workflow, err := engine.Load(definition.Files)
	if err != nil {
		return err
	}
	if *suggest {
		home, err := stetHome()
		if err != nil {
			return err
		}
		runs := *outputDir
		if runs == "" {
			runs = filepath.Join(home, "runs")
		}
		result, err := workflow.Suggest(ctx, runtime, filepath.Join(home, "ideas"), engine.SuggestRequest{Area: topic, Count: *ideas, RunsDir: runs})
		if err != nil {
			return err
		}
		return printJSON(result)
	}
	var summary engine.Summary
	if *resumeDir != "" {
		summary, err = workflow.Resume(ctx, runtime, *resumeDir, engine.ResumeRequest{
			Authorized: *authorized, Instructions: *instructions, AdditionalReviews: *additionalReviews,
			AdditionalResearches: *additionalResearches, ResearchFirst: *researchFirst,
		})
	} else if *deliveryDir != "" {
		summary, err = workflow.Deliver(ctx, runtime, *deliveryDir)
	} else {
		request.Format, request.From = *formatName, *fromDir
		directory := *outputDir
		if directory == "" {
			if directory, err = defaultOutputDir(); err != nil {
				return err
			}
		}
		summary, err = workflow.Run(ctx, runtime, directory, request)
	}
	if summary.RunID == "" {
		return err
	}
	return errors.Join(err, printSummary(summary))
}

// defaultOutputDir keeps runs out of whatever project the caller is working in.
func defaultOutputDir() (string, error) {
	home, err := stetHome()
	return filepath.Join(home, "runs"), err
}

func stetHome() (string, error) {
	if home := os.Getenv("STET_HOME"); home != "" {
		return home, nil
	}
	user, err := os.UserHomeDir()
	return filepath.Join(user, ".stet"), err
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

func printSummary(summary engine.Summary) error { return printJSON(summary) }

func printJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
