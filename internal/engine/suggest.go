package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxIdeas          = 10
	maxPreviousTopics = 50
)

type SuggestRequest struct {
	Area  string
	Count int
	// RunsDir holds earlier runs. Topics with an approved post are not repeated.
	RunsDir string
}

type Suggestions struct {
	Directory string          `json:"directory"`
	Avoided   int             `json:"previous_topics"`
	Ideas     json.RawMessage `json:"ideas"`
}

type previousTopic struct {
	Topic string `json:"topic"`
	Angle string `json:"angle,omitempty"`
}

// Suggest asks the scout for topics. It runs outside the editorial workflow and
// its result is only a proposal: nothing is written until a topic is run.
func (e *Engine) Suggest(ctx context.Context, runtime Runtime, outputDir string, request SuggestRequest) (Suggestions, error) {
	if request.Count < 1 || request.Count > maxIdeas {
		return Suggestions{}, fmt.Errorf("the number of ideas must be between 1 and %d", maxIdeas)
	}
	previous, err := approvedTopics(request.RunsDir)
	if err != nil {
		return Suggestions{}, err
	}
	outputDir, err = filepath.Abs(outputDir)
	if err != nil {
		return Suggestions{}, err
	}
	if err := os.MkdirAll(outputDir, 0700); err != nil {
		return Suggestions{}, err
	}
	now := time.Now().UTC()
	dir, err := os.MkdirTemp(outputDir, now.Format("20060102T150405Z-"))
	if err != nil {
		return Suggestions{}, err
	}
	values := map[string]any{"as_of": now.Format(time.DateOnly), "count": strconv.Itoa(request.Count)}
	inputs := map[string]string{"as_of": "as_of", "count": "count"}
	if area := strings.TrimSpace(request.Area); area != "" {
		values["area"], inputs["area"] = area, "area"
	}
	if len(previous) > 0 {
		values["previous"], inputs["previous_topics"] = previous, "previous"
	}
	stage := step{Role: "scout", Save: "ideas", Inputs: inputs}
	output, err := e.runStep(ctx, runtime, store{dir: dir}, "ideas", "SUGGEST", stage, values, nil, map[string]bool{}, "")
	if err != nil {
		return Suggestions{}, fmt.Errorf("SUGGEST (%s): %w", dir, err)
	}
	var result struct{ Ideas json.RawMessage }
	if err := json.Unmarshal(output, &result); err != nil {
		return Suggestions{}, err
	}
	return Suggestions{Directory: dir, Avoided: len(previous), Ideas: result.Ideas}, nil
}

// approvedTopics lists what earlier runs already covered, newest first. Runs it
// cannot read are skipped, because a damaged run must not block new ideas.
func approvedTopics(runsDir string) ([]previousTopic, error) {
	entries, err := os.ReadDir(runsDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	slices.Reverse(entries) // run names start with their date
	var topics []previousTopic
	for _, entry := range entries {
		if len(topics) == maxPreviousTopics {
			break
		}
		files := store{dir: filepath.Join(runsDir, entry.Name())}
		if !entry.IsDir() {
			continue
		}
		summary, err := files.loadSummary()
		if err != nil || summary.Status != "APPROVED" || summary.Runtime == "mock" {
			continue
		}
		var run struct{ Request Request }
		raw, err := files.readArtifact("run.json")
		if err != nil || json.Unmarshal(raw, &run) != nil || strings.TrimSpace(run.Request.Topic) == "" {
			continue
		}
		topic := previousTopic{Topic: run.Request.Topic}
		var report struct{ Angle string }
		if raw, err := files.readArtifact(summary.Artifacts["report"]); err == nil && json.Unmarshal(raw, &report) == nil {
			topic.Angle = report.Angle
		}
		if !slices.Contains(topics, topic) {
			topics = append(topics, topic)
		}
	}
	return topics, nil
}
