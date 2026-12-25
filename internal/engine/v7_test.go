package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
)

type v7Reviewer struct {
	*scripted
	issue string
}

func (r v7Reviewer) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	result, err := r.scripted.Invoke(ctx, inv)
	if err != nil || inv.Role != "editor" {
		return result, err
	}
	var inputs struct {
		Topic   string `json:"topic"`
		History []struct {
			Problem string `json:"contract_problem"`
		} `json:"editorial_history"`
	}
	if err := json.Unmarshal(inv.Input, &inputs); err != nil || inputs.Topic != "Working developer topic" {
		r.t.Fatalf("editor cannot check the original topic: %s (%v)", inv.Input, err)
	}
	if r.issue != "" {
		if len(inputs.History) > 0 && !strings.Contains(inputs.History[0].Problem, r.issue) {
			r.t.Fatal("retry lost the reason the previous editorial decision was invalid")
		}
		result.Output = json.RawMessage(fmt.Sprintf(`{"decision":"APPROVED","opinions_to_confirm":[],"feedback":[
			{"severity":"SUGGESTION","origin":"NEW","criterion":"evidence","detail":"Test issue.","justification":"Synthetic.","material_issue":%q}]}`, r.issue))
		return result, nil
	}
	result.Output = json.RawMessage(`{"decision":"APPROVED","opinions_to_confirm":[
		"I value auditability.","I value auditability.","Forged excerpt absent from the draft."
	],"experiences_to_confirm":["I maintained this internal service."],"feedback":[
		{"severity":"SUGGESTION","origin":"NEW","criterion":"voice","detail":"Optional wording.","justification":"Style only."}
	]}`)
	return result, nil
}

func TestV7MaterialIssuesCannotBeApprovedAsSuggestions(t *testing.T) {
	for _, issue := range []string{"TOPIC_DRIFT", "UNSUPPORTED_CENTRAL_CLAIM", "CONTRADICTORY_RECOMMENDATION"} {
		t.Run(issue, func(t *testing.T) {
			e := loadEngine(t)
			base := &scripted{t: t, decisions: []string{"APPROVED", "APPROVED"}}
			result, err := e.Run(context.Background(), v7Reviewer{scripted: base, issue: issue}, t.TempDir(),
				engine.Request{Topic: "Working developer topic", Language: "English", MaxReviews: 2})
			if err != nil || result.Status != "REVIEW_LIMIT_REACHED" || result.Post != "" || result.Approval != nil ||
				!slices.Equal(base.calls, []string{"researcher", "writer", "checker", "editor", "editor"}) {
				t.Fatalf("material issue escaped review: %+v, %v; %v", result, err, base.calls)
			}
		})
	}
}

func TestV7HumanExcerptsAreVerbatimAndGrouped(t *testing.T) {
	e := loadEngine(t)
	base := &scripted{t: t, decisions: []string{"APPROVED"}}
	r := v7Reviewer{scripted: base}
	result, err := e.Run(context.Background(), experienceWriter{r}, t.TempDir(),
		engine.Request{Topic: "Working developer topic", Language: "English"})
	if err != nil || result.Status != "APPROVED" || result.Human == nil ||
		!slices.Equal(result.Human.Opinions, []string{"I value auditability."}) ||
		!slices.Equal(result.Human.Experiences, []string{"I maintained this internal service."}) {
		t.Fatalf("invalid grouped review: %+v, %v", result.Human, err)
	}
	assertFile(t, result.Directory, filepath.Base(result.Approval.Draft))
}

type experienceWriter struct{ v7Reviewer }

func (r experienceWriter) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	result, err := r.v7Reviewer.Invoke(ctx, inv)
	if err == nil && inv.Role == "writer" {
		result.Output = json.RawMessage(strings.Replace(string(result.Output),
			"I value auditability.", "I maintained this internal service. I value auditability.", 1))
	}
	return result, err
}

func TestV7WriterWordCeiling(t *testing.T) {
	for _, words := range []int{240, 241} {
		t.Run(fmt.Sprint(words), func(t *testing.T) {
			e := loadEngine(t)
			base := &scripted{t: t, decisions: []string{"APPROVED"}}
			result, err := e.Run(context.Background(), wordBudgetWriter{base, words}, t.TempDir(),
				engine.Request{Topic: "Word budget", Language: "English"})
			if words == 240 {
				if err != nil || result.Status != "APPROVED" || len(strings.Fields(result.Post)) != words {
					t.Fatalf("writer ceiling rejected a 240-word draft: %+v, %v", result, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "maximum is 240") ||
				result.Status != "FAILED" || result.Post != "" ||
				!slices.Equal(base.calls, []string{"researcher", "writer"}) {
				t.Fatalf("overlong draft reached editorial review: %+v, %v", result, err)
			}
		})
	}
}

type wordBudgetWriter struct {
	*scripted
	words int
}

func (r wordBudgetWriter) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	result, err := r.scripted.Invoke(ctx, inv)
	if err == nil && inv.Role == "writer" {
		var draft map[string]json.RawMessage
		if err := json.Unmarshal(result.Output, &draft); err != nil {
			return result, err
		}
		draft["post"], _ = json.Marshal(strings.TrimSpace(strings.Repeat("word ", r.words)))
		result.Output, err = json.Marshal(draft)
	}
	return result, err
}
