// Package mock provides a deterministic offline smoke test.
package mock

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/hhcarmenate/stet/internal/engine"
)

type Adapter struct{}

func (Adapter) Name() string { return "mock" }

func (Adapter) Check(_ context.Context, capability engine.Capability) error {
	if capability == engine.NoTools || capability == engine.WebRead {
		return nil
	}
	return fmt.Errorf("unsupported mock capability %q", capability)
}

func (a Adapter) Invoke(ctx context.Context, request engine.Invocation) (engine.Result, error) {
	if err := ctx.Err(); err != nil {
		return engine.Result{}, err
	}
	if err := a.Check(ctx, request.Capability); err != nil {
		return engine.Result{}, err
	}
	var output json.RawMessage
	switch request.Role {
	case "scout":
		output = json.RawMessage(`{"ideas":[{
			"topic":"Whether reviewers should see every draft of a document or only the last one.",
			"angle":"Hiding earlier drafts makes reviews slower.",
			"objection":"Old drafts distract reviewers from the text they have to approve.",
			"why_now":"Offline fixture. It is not tied to anything recent.",
			"sources":[{"title":"Editorial mock fixture","url":"https://example.invalid/editorial","published_on":"undated"}]
		}]}`)
	case "researcher":
		output = json.RawMessage(`{
			"angle":"Keep draft history visible to reviewers.",
			"freshness_check":"Offline fixture.",
			"practical_example":{"scenario":"Hypothetical: a reviewer compares two drafts.","relevance":"Shows why history matters.","urls":["https://example.invalid/editorial"]},
			"tradeoff":{"point":"Keeping every draft uses more storage.","decision":"How long to retain drafts.","urls":["https://example.invalid/editorial"]},
			"findings":[{"claim":"The demo records each draft version.","evidence":"A synthetic source for testing the workflow.","title":"Editorial mock fixture","url":"https://example.invalid/editorial","locator":"Version history","published_on":"undated","limitations":"Synthetic example.","kind":"verified_fact"}],
			"limitations":["Synthetic fixture. No research was performed."]
		}`)
	case "writer":
		output = json.RawMessage(`{
			"post":"Offline example: keep every draft so a reviewer can see what changed and why. I value auditability. I prefer retention over minimizing storage.",
			"language":"English",
			"claim_sources":[{"claim":"The demo records each draft version.","urls":["https://example.invalid/editorial"]}],
			"revision_notes":[],
			"opinions_to_confirm":["I value auditability."]
		}`)
	case "checker":
		var input struct {
			Draft struct {
				Claims []struct {
					Claim string   `json:"claim"`
					URLs  []string `json:"urls"`
				} `json:"claim_sources"`
			} `json:"draft"`
		}
		if err := json.Unmarshal(request.Input, &input); err != nil {
			return engine.Result{}, err
		}
		checks := []map[string]string{}
		for _, entry := range input.Draft.Claims {
			for _, url := range entry.URLs {
				checks = append(checks, map[string]string{"claim": entry.Claim, "url": url, "verdict": "SUPPORTED", "source_says": "Synthetic check. No page was opened."})
			}
		}
		var err error
		output, err = json.Marshal(map[string]any{"checks": checks, "uncited_claims": []string{}})
		if err != nil {
			return engine.Result{}, err
		}
	case "editor":
		output = json.RawMessage(`{
			"decision":"APPROVED",
			"opinions_to_confirm":["I value auditability.","I prefer retention over minimizing storage."],
			"feedback":[{"severity":"SUGGESTION","origin":"NEW","criterion":"evidence","detail":"Approved for the offline demonstration only.","justification":"Synthetic review."}]
		}`)
	default:
		return engine.Result{}, fmt.Errorf("unsupported mock role %q", request.Role)
	}
	return engine.Result{SessionID: request.ID, Output: output}, nil
}
