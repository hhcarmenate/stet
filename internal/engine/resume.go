package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type ResumeRequest struct {
	Authorized           bool
	Instructions         string
	AdditionalReviews    int
	AdditionalResearches int
	ResearchFirst        bool
}

type resumeAuthorization struct {
	Authorized           bool      `json:"authorized"`
	Instructions         string    `json:"instructions"`
	At                   time.Time `json:"at"`
	From                 string    `json:"from"`
	Next                 string    `json:"next"`
	AdditionalReviews    int       `json:"additional_reviews"`
	AdditionalResearches int       `json:"additional_researches"`
	MaxReviews           int       `json:"max_reviews"`
	MaxResearches        int       `json:"max_researches"`
	WorkflowVersion      int       `json:"workflow_version,omitempty"`
}

type transition struct {
	From       string    `json:"from"`
	Next       string    `json:"next"`
	Reviews    int       `json:"reviews"`
	Researches int       `json:"researches"`
	At         time.Time `json:"at"`
}

type runHistory struct {
	req      Request
	summary  Summary
	versions map[string]int
	values   map[string]any
	sessions map[string]bool
	last     int
	version  int    // workflow version that ran the current segment
	problem  string // contract problem of the latest review
}

func resumable(status string) bool {
	return status == "REVIEW_LIMIT_REACHED" || status == "RESEARCH_LIMIT_REACHED"
}

func (e *Engine) Resume(ctx context.Context, runtime Runtime, dir string, request ResumeRequest) (Summary, error) {
	text := strings.TrimSpace(request.Instructions)
	if !request.Authorized || text == "" || len(text) > 8192 || !utf8.ValidString(text) {
		return Summary{}, fmt.Errorf("resume requires explicit human authorization and UTF-8 instructions (1–8192 bytes)")
	}
	if request.AdditionalReviews < 0 || request.AdditionalReviews > 20 || request.AdditionalResearches < 0 ||
		request.AdditionalResearches > 20 || request.AdditionalReviews+request.AdditionalResearches == 0 {
		return Summary{}, fmt.Errorf("authorize at least one additional review or research session")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Summary{}, err
	}
	files := store{dir: dir}
	unlock, err := files.lockDelivery()
	if err != nil {
		return Summary{}, err
	}
	defer unlock()
	summary, err := files.loadSummary()
	if err != nil {
		return Summary{}, err
	}
	if !resumable(summary.Status) {
		return Summary{}, fmt.Errorf("execution status %q is not resumable", summary.Status)
	}
	h, err := e.replay(files, summary, runtime.Name())
	if err != nil {
		return Summary{}, err
	}
	if err := ctx.Err(); err != nil {
		return Summary{}, err
	}
	next := "WRITE"
	switch {
	case request.ResearchFirst:
		next = "RESEARCH"
	case h.problem != "":
		next = "REVIEW"
	case h.decision() == "RESEARCH_REQUIRED":
		next = "RESEARCH"
	}
	now := time.Now().UTC()
	record := resumeAuthorization{
		Authorized: true, Instructions: text, At: now, From: summary.Status, Next: next,
		AdditionalReviews: request.AdditionalReviews, AdditionalResearches: request.AdditionalResearches,
		MaxReviews: h.req.MaxReviews + request.AdditionalReviews, MaxResearches: h.req.MaxResearches + request.AdditionalResearches,
		WorkflowVersion: e.workflow.Version,
	}
	if err := h.applyAuthorization(record); err != nil {
		return Summary{}, err
	}
	files.resumeNumber, files.summaryIndex = h.last+1, 0
	name := fmt.Sprintf("%02d-resume.json", files.resumeNumber)
	if err := files.json(name, record); err != nil {
		return Summary{}, err
	}
	values := newInputs(e.styles[cmp.Or(h.req.Format, DefaultFormat)], h.req, now)
	h.recordInstructions(name, record)
	maps.Copy(values, h.values)
	summary.Directory = dir
	summary.Status, summary.Stage, summary.Error = "RUNNING", next, ""
	summary.Artifacts = h.summary.Artifacts
	return e.execute(ctx, runtime, &files, h.req, summary, h.last+2, h.versions, values, h.sessions)
}

func (h *runHistory) decision() string {
	review, _ := h.values["review"].(map[string]any)
	decision, _ := review["decision"].(string)
	return decision
}

// recordInstructions makes a new human brief available to the sessions after it.
func (h *runHistory) recordInstructions(name string, record resumeAuthorization) {
	h.summary.Artifacts["instructions"] = name
	h.values["instructions"] = record.Instructions
	appendHistory(h.values, instructionsEvent(name, record.Instructions))
	if h.version < historyVersion {
		h.summary.Artifacts["previous_draft"] = h.summary.Artifacts["draft"]
		h.values["previous_draft"] = h.values["draft"]
		return
	}
	delete(h.summary.Artifacts, "previous_draft")
	delete(h.values, "previous_draft")
}

func (h *runHistory) applyAuthorization(record resumeAuthorization) error {
	version := record.WorkflowVersion
	if version == 0 {
		version = 4 // the only version that resumed runs without recording it
	}
	if version < h.version {
		return fmt.Errorf("continuation workflow version %d precedes version %d", version, h.version)
	}
	if !resumable(h.summary.Status) || record.From != h.summary.Status || !record.Authorized ||
		strings.TrimSpace(record.Instructions) == "" || record.At.IsZero() ||
		(record.Next != "WRITE" && record.Next != "RESEARCH" && record.Next != "REVIEW") || (record.Next == "REVIEW") != (h.problem != "" && record.Next != "RESEARCH") ||
		(h.problem == "" && h.decision() == "RESEARCH_REQUIRED" && record.Next != "RESEARCH") ||
		record.AdditionalReviews < 0 || record.AdditionalReviews > 20 || record.AdditionalResearches < 0 || record.AdditionalResearches > 20 ||
		record.AdditionalReviews+record.AdditionalResearches == 0 ||
		record.MaxReviews != h.req.MaxReviews+record.AdditionalReviews || record.MaxResearches != h.req.MaxResearches+record.AdditionalResearches ||
		!validLimit(record.MaxReviews) || !validLimit(record.MaxResearches) {
		return fmt.Errorf("invalid human continuation authorization or cumulative limits")
	}
	if h.summary.Reviews >= record.MaxReviews || (record.Next == "RESEARCH" && h.summary.Researches >= record.MaxResearches) {
		return fmt.Errorf("continuation has no authorized budget for its next work")
	}
	h.req.MaxReviews, h.req.MaxResearches = record.MaxReviews, record.MaxResearches
	h.summary.Status, h.summary.Stage = "RUNNING", record.Next
	h.version = version
	return nil
}

func (e *Engine) replay(files store, expected Summary, runtime string) (runHistory, error) {
	var run struct {
		RunID           string    `json:"run_id"`
		Runtime         string    `json:"runtime"`
		StartedAt       time.Time `json:"started_at"`
		Status          string    `json:"status"`
		WorkflowVersion int       `json:"workflow_version"`
		Request         Request   `json:"request"`
	}
	if err := files.decode("run.json", &run); err != nil {
		return runHistory{}, err
	}
	if _, err := findFormat(run.Request.Format); err != nil {
		return runHistory{}, err
	}
	if run.RunID != filepath.Base(files.dir) || expected.RunID != run.RunID ||
		run.Runtime != runtime || expected.Runtime != runtime || run.StartedAt.IsZero() || run.Status != "RUNNING" ||
		run.WorkflowVersion < 2 || run.WorkflowVersion > e.workflow.Version ||
		!validLimit(run.Request.MaxReviews) || !validLimit(run.Request.MaxResearches) ||
		strings.TrimSpace(run.Request.Topic) == "" || strings.TrimSpace(run.Request.Language) == "" {
		return runHistory{}, fmt.Errorf("run metadata, runtime or original limits do not match")
	}
	entries, err := os.ReadDir(files.dir)
	if err != nil {
		return runHistory{}, err
	}
	last := 0
	for _, entry := range entries {
		if match := numberedFile.FindStringSubmatch(entry.Name()); match != nil {
			n, err := strconv.Atoi(match[1])
			if err != nil || n < 1 || n > 160 {
				return runHistory{}, fmt.Errorf("invalid history sequence %s", entry.Name())
			}
			last = max(last, n)
		}
	}
	h := runHistory{req: run.Request, last: last, version: run.WorkflowVersion, versions: map[string]int{}, values: map[string]any{}, sessions: map[string]bool{},
		summary: Summary{Stage: e.workflow.Start, Status: "RUNNING", Artifacts: map[string]string{}}}
	if source := run.Request.Source; source != nil {
		report, err := e.loadSourceReport(files, *source)
		if err != nil {
			return runHistory{}, err
		}
		h.values["report"], h.summary.Artifacts["report"] = report, sourceReport
	}
	for seq := 1; seq <= last; seq++ {
		if resumable(h.summary.Status) {
			name := fmt.Sprintf("%02d-resume.json", seq)
			var record resumeAuthorization
			if err := files.decode(name, &record); err != nil {
				return runHistory{}, err
			}
			if err := h.applyAuthorization(record); err != nil {
				return runHistory{}, fmt.Errorf("%s: %w", name, err)
			}
			if h.version > e.workflow.Version {
				return runHistory{}, fmt.Errorf("%s: unsupported workflow version %d", name, h.version)
			}
			h.recordInstructions(name, record)
			continue
		}
		if h.summary.Status != "RUNNING" {
			return runHistory{}, fmt.Errorf("unexpected artifacts after terminal state %s", h.summary.Status)
		}
		if err := e.replayStage(files, &h, seq); err != nil {
			return runHistory{}, fmt.Errorf("history step %d: %w", seq, err)
		}
	}
	if h.summary.Status != expected.Status || h.summary.Stage != expected.Stage ||
		h.summary.Reviews != expected.Reviews || h.summary.Researches != expected.Researches ||
		!maps.Equal(h.summary.Artifacts, expected.Artifacts) || !sameJSON(h.summary.Decision, expected.Decision) ||
		expected.Post != "" || expected.Approval != nil {
		return runHistory{}, fmt.Errorf("summary does not match the recorded workflow history")
	}
	for _, key := range []string{"report", "draft", "review"} {
		if h.values[key] == nil {
			return runHistory{}, fmt.Errorf("missing %s artifact", key)
		}
	}
	return h, nil
}

func (e *Engine) replayStage(files store, h *runHistory, seq int) error {
	var event transition
	if err := files.decode(fmt.Sprintf("%02d-transition.json", seq), &event); err != nil {
		return err
	}
	stage, exists := e.recordedStage(event.From, h.version)
	if !exists || event.From != h.summary.Stage || event.At.IsZero() {
		return fmt.Errorf("unexpected transition from %s", event.From)
	}
	stage = skipResearch(stage, h.req)
	choice, problem := "", ""
	if stage.Role != "" {
		h.versions[stage.Save]++
		name := fmt.Sprintf("%02d-%s-v%02d", seq, stage.Save, h.versions[stage.Save])
		data, err := files.readArtifact(name + ".json")
		if err != nil {
			return err
		}
		output := e.roles[stage.Role].output
		if schema := e.recorded[stage.Save]; schema != nil && h.version < e.workflow.Version {
			output = schema
		}
		if err := output.Validate(data); err != nil {
			return fmt.Errorf("%s is invalid: %w", name, err)
		}
		raw, err := os.ReadFile(filepath.Join(files.dir, name+".output.raw"))
		if err != nil || !sameJSON(raw, data) {
			return fmt.Errorf("%s differs from its recorded agent output", name)
		}
		var call attempt
		var result struct {
			ID         string    `json:"id"`
			SessionID  string    `json:"session_id"`
			FinishedAt time.Time `json:"finished_at"`
			Error      string    `json:"error"`
		}
		if err := files.decode(name+".attempt.json", &call); err != nil {
			return err
		}
		if err := files.decode(name+".result.json", &result); err != nil {
			return err
		}
		if call.Stage != event.From || call.Role != stage.Role || call.Capability != e.roles[stage.Role].Capability ||
			call.ID == "" || result.ID != call.ID || result.SessionID == "" || h.sessions[result.SessionID] ||
			result.Error != "" || call.StartedAt.IsZero() || result.FinishedAt.IsZero() {
			return fmt.Errorf("%s has invalid role or session history", name)
		}
		if err := e.roles[stage.Role].input.Validate(call.Inputs); err != nil {
			return fmt.Errorf("%s recorded invalid inputs: %w", name, err)
		}
		expectedInputs, expectedParents := bind(stage, h.values, h.summary.Artifacts)
		if !maps.Equal(call.Parents, expectedParents) {
			return fmt.Errorf("%s has inconsistent input ancestry", name)
		}
		var inputs map[string]json.RawMessage
		if err := json.Unmarshal(call.Inputs, &inputs); err != nil {
			return err
		}
		if stage.Role == "editor" && h.version >= 7 {
			topic, _ := json.Marshal(h.req.Topic)
			if !sameJSON(inputs["topic"], topic) {
				return fmt.Errorf("%s input topic differs from the run request", name)
			}
		}
		for field, value := range expectedInputs {
			saved, err := json.Marshal(value)
			if err != nil || !sameJSON(inputs[field], saved) {
				return fmt.Errorf("%s input %s differs from its source artifact", name, field)
			}
		}
		if stage.CountReview && call.DraftSHA256 != "" {
			draft, err := files.readDraft(h.summary.Artifacts["draft"])
			if err != nil || draft.sha256 != call.DraftSHA256 {
				return fmt.Errorf("%s draft hash differs from the reviewed artifact", name)
			}
		}
		h.sessions[result.SessionID] = true
		var object map[string]any
		if err := json.Unmarshal(data, &object); err != nil {
			return err
		}
		h.values[stage.Save] = object
		h.summary.Artifacts[stage.Save] = name + ".json"
		if stage.CountResearch {
			h.summary.Researches++
		}
		if stage.CountReview {
			h.summary.Reviews++
			h.summary.Decision = data
			draft, err := files.readDraft(h.summary.Artifacts["draft"])
			if err != nil {
				return err
			}
			review, err := reviewEvent(h.summary.Reviews, name+".json", h.summary.Artifacts["draft"], draft, data)
			if err != nil {
				return err
			}
			appendHistory(h.values, review)
			problem = review.Problem
			h.problem = problem
		}
		choice, _ = object[stage.BranchOn].(string)
	}
	if event.Reviews != h.summary.Reviews || event.Researches != h.summary.Researches || event.Next != nextStage(event.From, stage, choice, problem, h.summary, h.req) {
		return fmt.Errorf("transition does not match the decision and cumulative counters")
	}
	if slices.Contains(e.workflow.Terminals, event.Next) {
		h.summary.Status = event.Next
	} else {
		h.summary.Stage = event.Next
	}
	return nil
}

func sameJSON(a, b []byte) bool {
	var left, right any
	decode := func(data []byte, value *any) bool {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		return json.Valid(data) && d.Decode(value) == nil
	}
	return decode(a, &left) && decode(b, &right) && reflect.DeepEqual(left, right)
}
