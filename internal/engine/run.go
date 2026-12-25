package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type Request struct {
	Format string  `json:"format,omitempty"`
	Source *Source `json:"source,omitempty"`
	From   string  `json:"-"` // directory of an approved run whose report is reused

	Topic         string `json:"topic"`
	Language      string `json:"language"`
	Author        string `json:"author,omitempty"`
	MaxReviews    int    `json:"max_reviews"`
	MaxResearches int    `json:"max_researches"`

	// From the author's voice file. Only the writer receives them.
	Voice       string   `json:"voice,omitempty"`
	Experiences []string `json:"experiences,omitempty"`
}

type Summary struct {
	RunID      string            `json:"run_id"`
	Directory  string            `json:"directory"`
	Runtime    string            `json:"runtime"`
	Status     string            `json:"status"`
	Stage      string            `json:"stage"`
	Reviews    int               `json:"reviews"`
	Researches int               `json:"researches"`
	Artifacts  map[string]string `json:"latest_artifacts"`
	Post       string            `json:"post,omitempty"`
	Sources    []source          `json:"sources,omitempty"`
	Check      json.RawMessage   `json:"source_check,omitempty"`
	Decision   json.RawMessage   `json:"editorial_decision,omitempty"`
	Approval   *Approval         `json:"approval,omitempty"`
	Error      string            `json:"error,omitempty"`
	// Human is present only with a delivered post. Editorial approval does not
	// authorize publication.
	Human *HumanReview `json:"human_review,omitempty"`
}

type HumanReview struct {
	Status       string   `json:"status"`
	DraftSHA256  string   `json:"draft_sha256,omitempty"`
	Opinions     []string `json:"opinions_to_confirm"`
	Experiences  []string `json:"experiences_to_confirm,omitempty"`
	Confirmation string   `json:"confirmation,omitempty"`
}

type source struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Locator     string `json:"locator"`
	PublishedOn string `json:"published_on,omitempty"`
}

type attempt struct {
	ID          string            `json:"id"`
	Stage       string            `json:"stage"`
	Role        string            `json:"role"`
	Capability  Capability        `json:"capability"`
	StartedAt   time.Time         `json:"started_at"`
	Inputs      json.RawMessage   `json:"inputs"`
	Parents     map[string]string `json:"parent_artifacts"`
	DraftSHA256 string            `json:"draft_sha256,omitempty"`
}

func (e *Engine) Run(ctx context.Context, runtime Runtime, outputDir string, req Request) (summary Summary, err error) {
	if req.Format == "" {
		req.Format = DefaultFormat
	}
	if _, err := findFormat(req.Format); err != nil {
		return summary, err
	}
	var report json.RawMessage
	if req.From != "" {
		if report, err = e.importReport(&req, runtime.Name()); err != nil {
			return summary, err
		}
	}
	if req.MaxReviews == 0 {
		req.MaxReviews = e.workflow.MaxReviews
	}
	if req.MaxResearches == 0 {
		req.MaxResearches = e.workflow.MaxResearches
	}
	if !validLimit(req.MaxReviews) || !validLimit(req.MaxResearches) || strings.TrimSpace(req.Topic) == "" || strings.TrimSpace(req.Language) == "" {
		return summary, fmt.Errorf("topic and language are required; cycle limits must be between 1 and 20")
	}
	outputDir, err = filepath.Abs(outputDir)
	if err != nil {
		return summary, err
	}
	if err = os.MkdirAll(outputDir, 0700); err != nil {
		return summary, err
	}
	started := time.Now().UTC()
	dir, err := os.MkdirTemp(outputDir, started.Format("20060102T150405Z-"))
	if err != nil {
		return summary, err
	}
	files := store{dir: dir}
	unlock, err := files.lockDelivery()
	if err != nil {
		return summary, err
	}
	defer unlock()
	summary = Summary{RunID: filepath.Base(dir), Directory: dir, Runtime: runtime.Name(), Status: "RUNNING", Stage: e.workflow.Start, Artifacts: map[string]string{}}
	if err = files.json("run.json", map[string]any{"run_id": summary.RunID, "started_at": started, "runtime": runtime.Name(), "status": summary.Status, "workflow_version": e.workflow.Version, "request": req}); err != nil {
		return summary, err
	}
	values := newInputs(e.styles[req.Format], req, started)
	if report != nil {
		if err = files.write(sourceReport, report); err != nil {
			return summary, err
		}
		if values["report"], err = e.loadSourceReport(files, *req.Source); err != nil {
			return summary, err
		}
		summary.Artifacts["report"] = sourceReport
		if summary.Sources, err = reportSources(report); err != nil {
			return summary, err
		}
	}
	return e.execute(ctx, runtime, &files, req, summary, 1, map[string]int{}, values, map[string]bool{})
}

// DefaultAuthor describes the byline when the caller does not give one.
const DefaultAuthor = "its author, a working software developer"

func newInputs(style string, req Request, asOf time.Time) map[string]any {
	author := req.Author
	if author == "" {
		author = DefaultAuthor
	}
	return map[string]any{
		"format":  req.Format, // selects limits and prompt wording; not an agent input
		"request": map[string]any{"topic": req.Topic, "as_of": asOf.Format(time.DateOnly)},
		"style":   strings.NewReplacer("{{language}}", req.Language, "{{author}}", author).Replace(style) + voiceGuide(req),
		// Not an agent input. The engine checks the draft against it.
		"experiences": req.Experiences,
	}
}

func (e *Engine) execute(ctx context.Context, runtime Runtime, files *store, req Request, initial Summary, sequence int, versions map[string]int, values map[string]any, seenSessions map[string]bool) (summary Summary, err error) {
	summary = initial
	deliveryFinalized := false
	defer func() {
		if deliveryFinalized {
			return
		}
		if err != nil {
			summary.Status = "FAILED"
			summary.Error = err.Error()
			summary.Post = ""
			summary.Approval = nil
		}
		err = errors.Join(err, files.saveSummary(summary))
	}()
	for ; sequence <= 160; sequence++ {
		if err = ctx.Err(); err != nil {
			return summary, err
		}
		stage := skipResearch(e.workflow.Steps[summary.Stage], req)
		next := stage.Next
		if stage.Role != "" {
			versions[stage.Save]++
			name := fmt.Sprintf("%02d-%s-v%02d", sequence, stage.Save, versions[stage.Save])
			var draft draftSnapshot
			if stage.CountReview {
				draft, err = files.readDraft(summary.Artifacts["draft"])
				if err != nil {
					return summary, err
				}
				values["draft"] = draft.data
			}
			result, runErr := e.runStep(ctx, runtime, *files, name, summary.Stage, stage, values, summary.Artifacts, seenSessions, draft.sha256)
			if runErr != nil {
				return summary, fmt.Errorf("%s: %w", summary.Stage, runErr)
			}
			var object map[string]any
			if err := json.Unmarshal(result, &object); err != nil {
				return summary, err
			}
			values[stage.Save] = object
			summary.Artifacts[stage.Save] = name + ".json"
			if stage.Save == "report" {
				if summary.Sources, err = reportSources(result); err != nil {
					return summary, err
				}
			}
			if stage.Role == "checker" {
				summary.Check = result
			}
			if stage.CountResearch {
				summary.Researches++
			}
			if stage.CountReview {
				summary.Reviews++
				summary.Decision = result
			}
			problem := ""
			if stage.CountReview {
				event, err := reviewEvent(summary.Reviews, name+".json", summary.Artifacts["draft"], draft, result)
				if err != nil {
					return summary, err
				}
				appendHistory(values, event)
				problem = event.Problem
			}
			choice, _ := object[stage.BranchOn].(string)
			next = nextStage(summary.Stage, stage, choice, problem, summary, req)
			if next == "APPROVED" {
				if err := files.recordApproval(&summary, draft); err != nil {
					return summary, err
				}
			}
		}
		if err := files.json(fmt.Sprintf("%02d-transition.json", sequence), transition{summary.Stage, next, summary.Reviews, summary.Researches, time.Now().UTC()}); err != nil {
			return summary, err
		}
		if slices.Contains(e.workflow.Terminals, next) {
			summary.Status = next
			if next == "APPROVED" {
				err = e.deliver(ctx, runtime, files, &summary, req.MaxReviews, seenSessions)
				deliveryFinalized = true
			}
			return summary, err
		}
		summary.Stage = next
	}
	return summary, fmt.Errorf("workflow exceeded its transition safety limit")
}

// nextStage repeats a review whose decision contradicts its own classification.
// The repeated review spends the same budget as any other.
func nextStage(name string, stage step, choice, problem string, summary Summary, req Request) string {
	if stage.BranchOn == "" {
		return stage.Next
	}
	if problem != "" {
		for _, route := range stage.LimitRoutes {
			if route.Counter == "reviews" && summary.Reviews >= req.MaxReviews {
				return route.Next
			}
		}
		return name
	}
	for _, route := range stage.LimitRoutes {
		exhausted := route.Counter == "reviews" && summary.Reviews >= req.MaxReviews ||
			route.Counter == "researches" && summary.Researches >= req.MaxResearches
		if exhausted && slices.Contains(route.When, choice) {
			return route.Next
		}
	}
	return stage.Routes[choice]
}

func (e *Engine) runStep(ctx context.Context, runtime Runtime, files store, name, stageName string, stage step, values map[string]any, artifacts map[string]string, seen map[string]bool, draftSHA256 string) (output json.RawMessage, err error) {
	spec := e.roles[stage.Role]
	kind, err := findFormat(values["format"])
	if err != nil {
		return nil, err
	}
	id, err := sessionID()
	if err != nil {
		return nil, err
	}
	inputs, parents := bind(stage, values, artifacts)
	payload, err := json.Marshal(inputs)
	if err != nil {
		return nil, err
	}
	started := attempt{id, stageName, stage.Role, spec.Capability, time.Now().UTC(), payload, parents, draftSHA256}
	if err := files.json(name+".attempt.json", started); err != nil {
		return nil, err
	}
	var result Result
	defer func() {
		logged := map[string]any{"id": id, "session_id": result.SessionID, "finished_at": time.Now().UTC()}
		if err != nil {
			logged["error"] = err.Error()
		}
		err = errors.Join(err, files.json(name+".result.json", logged))
	}()
	if err := spec.input.Validate(payload); err != nil {
		return nil, fmt.Errorf("input contract: %w", err)
	}
	if err := runtime.Check(ctx, spec.Capability); err != nil {
		return nil, fmt.Errorf("permission preflight: %w", err)
	}
	result, err = runtime.Invoke(ctx, Invocation{id, stage.Role, kind.prompt(spec.prompt), spec.Capability, payload, spec.outputSchema})
	for suffix, data := range map[string][]byte{".trace.jsonl": result.Trace, ".stderr.txt": result.Stderr, ".output.raw": result.Output} {
		if len(data) > 0 {
			err = errors.Join(err, files.write(name+suffix, data))
		}
	}
	if err != nil {
		return nil, err
	}
	if result.SessionID == "" || seen[result.SessionID] {
		return nil, fmt.Errorf("runtime did not return a fresh session ID")
	}
	seen[result.SessionID] = true
	if err := spec.output.Validate(result.Output); err != nil {
		return nil, fmt.Errorf("output contract: %w", err)
	}
	if stage.Role == "writer" {
		if err := checkExperiences(result.Output, values["experiences"]); err != nil {
			return nil, err
		}
	}
	if stage.Role == "writer" {
		var draft struct{ Post string }
		if err := json.Unmarshal(result.Output, &draft); err != nil {
			return nil, err
		}
		if err := kind.check(draft.Post); err != nil {
			return nil, err
		}
	}
	if stage.Role == "checker" {
		if err := coversSources(payload, result.Output); err != nil {
			return nil, err
		}
	}
	return result.Output, files.json(name+".json", result.Output)
}

// coversSources rejects a check that skipped one of the draft's sources.
func coversSources(input, output json.RawMessage) error {
	var draft struct {
		Draft struct {
			Claims []struct{ URLs []string } `json:"claim_sources"`
		}
	}
	var report struct{ Checks []struct{ URL string } }
	if err := errors.Join(json.Unmarshal(input, &draft), json.Unmarshal(output, &report)); err != nil {
		return err
	}
	checked := map[string]bool{}
	for _, item := range report.Checks {
		checked[item.URL] = true
	}
	for _, claim := range draft.Draft.Claims {
		for _, url := range claim.URLs {
			if !checked[url] {
				return fmt.Errorf("the source check skipped %s", url)
			}
		}
	}
	return nil
}

func bind(stage step, values map[string]any, artifacts map[string]string) (map[string]any, map[string]string) {
	inputs := map[string]any{}
	parents := map[string]string{}
	for _, bindings := range []map[string]string{stage.Inputs, stage.OptionalInputs} {
		for field, reference := range bindings {
			parts := strings.Split(reference, ".")
			var value any = values
			for _, part := range parts {
				object, _ := value.(map[string]any)
				value = object[part]
			}
			if value != nil {
				inputs[field] = value
				if artifact := artifacts[parts[0]]; artifact != "" {
					parents[field] = artifact
				}
			}
		}
	}
	return inputs, parents
}

func sessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
