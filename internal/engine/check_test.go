package engine_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
)

// checkRuntime replaces the checker's report and records what the editor got.
type checkRuntime struct {
	*scripted
	report string
	seen   []string
}

func (r *checkRuntime) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	result, err := r.scripted.Invoke(ctx, inv)
	if inv.Role == "checker" && r.report != "" {
		result.Output = json.RawMessage(r.report)
	}
	if inv.Role == "editor" {
		var input struct {
			Check json.RawMessage `json:"source_check"`
		}
		if err := json.Unmarshal(inv.Input, &input); err != nil {
			r.t.Fatal(err)
		}
		r.seen = append(r.seen, string(input.Check))
	}
	return result, err
}

func TestEditorReceivesWhatTheSourcesSay(t *testing.T) {
	r := &checkRuntime{scripted: &scripted{t: t, decisions: []string{"APPROVED"}}, report: `{"checks":[{"claim":"The demo records each draft version.",
		"url":"https://example.invalid/editorial","verdict":"NOT_SUPPORTED","source_says":"The page describes something else.","problem":"Different claim."}],"uncited_claims":[]}`}
	result, err := loadEngine(t).Run(context.Background(), r, t.TempDir(), engine.Request{Topic: "test", Language: "English"})
	if err != nil || len(r.seen) != 1 || !strings.Contains(r.seen[0], "NOT_SUPPORTED") || !strings.Contains(string(result.Check), "NOT_SUPPORTED") {
		t.Fatalf("the source check was lost: %+v, %v, %v", result, r.seen, err)
	}
}

func TestSourceCheckMustCoverEverySource(t *testing.T) {
	r := &checkRuntime{scripted: &scripted{t: t}, report: `{"checks":[{"claim":"The demo records each draft version.",
		"url":"https://example.invalid/another","verdict":"SUPPORTED","source_says":"Yes."}],"uncited_claims":[]}`}
	result, err := loadEngine(t).Run(context.Background(), r, t.TempDir(), engine.Request{Topic: "test", Language: "English"})
	if err == nil || !strings.Contains(err.Error(), "skipped https://example.invalid/editorial") || result.Status != "FAILED" ||
		!slices.Equal(r.calls, []string{"researcher", "writer", "checker"}) {
		t.Fatalf("a skipped source went unnoticed: %+v, %v", result, err)
	}
}
