package engine

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
)

// historyVersion is the first workflow version that carries the editorial
// history, binds previous_draft to the latest draft and classifies feedback.
const historyVersion = 5

// checkVersion is the first workflow version that checks the cited sources
// before each review.
const checkVersion = 8

// historyEvent is one entry of the editorial_history input. The engine derives
// it from recorded artifacts, so replay can recompute and compare it.
type historyEvent struct {
	Event        string            `json:"event"`
	Artifact     string            `json:"artifact"`
	Instructions string            `json:"instructions,omitempty"`
	Draft        string            `json:"draft,omitempty"`
	DraftSHA256  string            `json:"draft_sha256,omitempty"`
	Corrections  []json.RawMessage `json:"corrections_applied,omitempty"`
	Decision     string            `json:"decision,omitempty"`
	Problem      string            `json:"contract_problem,omitempty"`
	Requests     []historyRequest  `json:"requests,omitempty"`
}

type historyRequest struct {
	ID string `json:"id"`
	observation
}

type observation struct {
	MaterialIssue string `json:"material_issue,omitempty"`
	Severity      string `json:"severity,omitempty"`
	Origin        string `json:"origin,omitempty"`
	Criterion     string `json:"criterion"`
	Detail        string `json:"detail"`
	Justification string `json:"justification,omitempty"`
}

type verdict struct {
	Decision string        `json:"decision"`
	Feedback []observation `json:"feedback"`
}

// problem reports a decision that contradicts its own classification: a draft
// is approved exactly when no BLOCKER remains. Reviews from older workflow
// versions have no severity and cannot be checked.
func (v verdict) problem() string {
	blockers := 0
	for _, item := range v.Feedback {
		if item.Severity == "" {
			return ""
		}
		if item.MaterialIssue != "" && item.Severity != "BLOCKER" {
			return fmt.Sprintf("%s must be classified as BLOCKER", item.MaterialIssue)
		}
		if item.Severity == "BLOCKER" {
			blockers++
		}
	}
	switch {
	case v.Decision == "APPROVED" && blockers > 0:
		return fmt.Sprintf("APPROVED contradicts %d BLOCKER observations", blockers)
	case v.Decision != "APPROVED" && blockers == 0:
		return fmt.Sprintf("%s has no BLOCKER observation", v.Decision)
	}
	return ""
}

// reviewEvent summarizes a completed review for later sessions.
func reviewEvent(number int, artifact, draftName string, draft draftSnapshot, review json.RawMessage) (historyEvent, error) {
	var v verdict
	if err := json.Unmarshal(review, &v); err != nil {
		return historyEvent{}, err
	}
	var notes struct {
		Corrections []json.RawMessage `json:"revision_notes"`
	}
	if err := json.Unmarshal(draft.data, &notes); err != nil {
		return historyEvent{}, err
	}
	event := historyEvent{Event: "review", Artifact: artifact, Draft: draftName, DraftSHA256: draft.sha256, Corrections: notes.Corrections, Decision: v.Decision, Problem: v.problem()}
	for i, item := range v.Feedback {
		event.Requests = append(event.Requests, historyRequest{ID: fmt.Sprintf("R%d.%d", number, i+1), observation: item})
	}
	return event, nil
}

func instructionsEvent(artifact, text string) historyEvent {
	return historyEvent{Event: "human_instructions", Artifact: artifact, Instructions: text}
}

// appendHistory copies the slice so inputs already recorded never change.
func appendHistory(values map[string]any, event historyEvent) {
	previous, _ := values["history"].([]historyEvent)
	values["history"] = append(previous[:len(previous):len(previous)], event)
}

// historyAfter rebuilds the history known once the given review finished.
func (s store) historyAfter(review string, number int) ([]historyEvent, error) {
	var call attempt
	if err := s.decode(strings.TrimSuffix(review, ".json")+".attempt.json", &call); err != nil {
		return nil, err
	}
	var inputs struct {
		Draft   json.RawMessage `json:"draft"`
		History []historyEvent  `json:"editorial_history"`
	}
	if err := json.Unmarshal(call.Inputs, &inputs); err != nil {
		return nil, err
	}
	data, err := s.readArtifact(review)
	if err != nil {
		return nil, err
	}
	// The recorded inputs are the text that was reviewed, even if the file changed later.
	event, err := reviewEvent(number, review, call.Parents["draft"], draftSnapshot{inputs.Draft, call.DraftSHA256}, data)
	if err != nil {
		return nil, err
	}
	return append(inputs.History, event), nil
}

// recordedStage returns the input wiring that the given workflow version used.
// Before historyVersion, previous_draft stayed pinned to the draft that existed
// when the run was resumed, and no history was sent.
func (e *Engine) recordedStage(name string, version int) (step, bool) {
	stage, exists := e.workflow.Steps[name]
	if version < checkVersion {
		if name == "CHECK" {
			return step{}, false
		}
		if stage.Next == "CHECK" {
			stage.Next = "REVIEW"
		}
		if stage.Role == "editor" {
			stage.Inputs = maps.Clone(stage.Inputs)
			delete(stage.Inputs, "source_check")
		}
	}
	if exists && version < 7 && stage.Role == "editor" {
		stage.Inputs = maps.Clone(stage.Inputs)
		delete(stage.Inputs, "topic")
	}
	if exists && version < historyVersion {
		stage.OptionalInputs = maps.Clone(stage.OptionalInputs)
		delete(stage.OptionalInputs, "editorial_history")
		if _, bound := stage.OptionalInputs["previous_draft"]; bound {
			stage.OptionalInputs["previous_draft"] = "previous_draft"
		}
	}
	return stage, exists
}
