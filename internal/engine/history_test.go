package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/definition"
	"github.com/hhcarmenate/stet/internal/engine"
	"github.com/hhcarmenate/stet/internal/mock"
)

type historyInput struct {
	Draft         map[string]any `json:"draft"`
	PreviousDraft map[string]any `json:"previous_draft"`
	Feedback      []struct {
		Detail string `json:"detail"`
	} `json:"feedback"`
	History []struct {
		Event        string `json:"event"`
		Artifact     string `json:"artifact"`
		Instructions string `json:"instructions"`
		Draft        string `json:"draft"`
		DraftSHA256  string `json:"draft_sha256"`
		Decision     string `json:"decision"`
		Problem      string `json:"contract_problem"`
		Corrections  []struct {
			RequestID string `json:"request_id"`
		} `json:"corrections_applied"`
		Requests []struct {
			ID       string `json:"id"`
			Severity string `json:"severity"`
			Detail   string `json:"detail"`
		} `json:"requests"`
	} `json:"editorial_history"`
}

type scriptedReview struct{ decision, severity string }

var (
	revise           = scriptedReview{"REVISION_REQUIRED", "BLOCKER"}
	approve          = scriptedReview{"APPROVED", "SUGGESTION"}
	approveBlocked   = scriptedReview{"APPROVED", "BLOCKER"}
	reviseSuggestion = scriptedReview{"REVISION_REQUIRED", "SUGGESTION"}
)

// historyRuntime numbers every draft and observation and records what each
// independent session received.
type historyRuntime struct {
	*continuationRuntime
	name    string
	reviews []scriptedReview
	posts   []string
	writers []historyInput
	editors []historyInput
}

func (r *historyRuntime) Name() string { return r.name }

func (r *historyRuntime) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	var input historyInput
	if err := json.Unmarshal(inv.Input, &input); err != nil {
		r.t.Fatal(err)
	}
	r.calls = append(r.calls, inv.Role)
	var output any
	switch inv.Role {
	case "checker":
		return (mock.Adapter{}).Invoke(ctx, inv)
	case "writer":
		r.writers = append(r.writers, input)
		post := fmt.Sprintf("post number %d", len(r.posts)+1)
		r.posts = append(r.posts, post)
		notes := []map[string]string{}
		if n := len(input.History); n > 0 {
			for _, event := range input.History {
				for _, request := range event.Requests {
					notes = append(notes, map[string]string{"request_id": request.ID, "action": "APPLIED", "detail": post})
				}
			}
			notes = notes[len(notes)-1:]
		}
		output = map[string]any{"post": post, "language": "English", "revision_notes": notes, "opinions_to_confirm": []string{},
			"claim_sources": []any{map[string]any{"claim": "Claim", "urls": []string{"https://example.invalid/a"}}}}
	case "editor":
		r.editors = append(r.editors, input)
		next := r.reviews[0]
		r.reviews = r.reviews[1:]
		output = map[string]any{"decision": next.decision, "opinions_to_confirm": []string{}, "feedback": []map[string]string{{
			"severity": next.severity, "origin": "NEW", "criterion": "clarity",
			"detail": fmt.Sprintf("observation %d", len(r.editors)), "justification": "Test."}}}
	default:
		return engine.Result{SessionID: inv.ID, Output: json.RawMessage(`{"angle":"Idea","freshness_check":"Checked","practical_example":{"scenario":"Case","relevance":"Why","urls":["https://example.invalid/a"]},"tradeoff":{"point":"Cost","decision":"Choice","urls":["https://example.invalid/a"]},"findings":[{"claim":"Claim","evidence":"Evidence","title":"Title","url":"https://example.invalid/a","locator":"Section","published_on":"undated","limitations":"None","kind":"verified_fact"}],"limitations":[]}`)}, nil
	}
	data, err := json.Marshal(output)
	return engine.Result{SessionID: inv.ID, Output: data}, err
}

func newHistoryRuntime(t *testing.T, name string, reviews ...scriptedReview) *historyRuntime {
	return &historyRuntime{continuationRuntime: &continuationRuntime{t: t}, name: name, reviews: reviews}
}

func loadEngine(t *testing.T) *engine.Engine {
	t.Helper()
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestConsecutiveRevisionsAfterResumeReceiveLatestDraftAndHistory(t *testing.T) {
	ctx, e := context.Background(), loadEngine(t)
	r := newHistoryRuntime(t, "scripted-test", revise, revise, revise, revise, approve)
	limited, err := e.Run(ctx, r, t.TempDir(), engine.Request{Topic: "test", Language: "English", MaxReviews: 1})
	if err != nil || limited.Status != "REVIEW_LIMIT_REACHED" {
		t.Fatalf("initial run: %+v, %v", limited, err)
	}
	before := snapshotFiles(t, limited.Directory)
	first, err := e.Resume(ctx, r, limited.Directory, engine.ResumeRequest{Authorized: true, Instructions: "First brief.", AdditionalReviews: 3})
	if err != nil || first.Status != "REVIEW_LIMIT_REACHED" || first.Reviews != 4 {
		t.Fatalf("first continuation: %+v, %v", first, err)
	}
	// The second continuation also proves that the recorded history replays.
	result, err := e.Resume(ctx, r, limited.Directory, engine.ResumeRequest{Authorized: true, Instructions: "Second brief.", AdditionalReviews: 1})
	if err != nil || result.Status != "APPROVED" || result.Post != "post number 5" || len(r.writers) != 5 || len(r.editors) != 5 {
		t.Fatalf("second continuation: %+v, %v", result, err)
	}
	if result.Approval.DraftSHA256 != hashFile(t, filepath.Join(result.Directory, result.Artifacts["draft"])) {
		t.Fatal("approval is not bound to the approved draft")
	}
	assertHistoryUnchanged(t, limited.Directory, before)
	for i, input := range r.writers {
		if i == 0 {
			if input.PreviousDraft != nil || input.History != nil {
				t.Fatalf("first draft received earlier context: %+v", input)
			}
			continue
		}
		if input.PreviousDraft["post"] != fmt.Sprintf("post number %d", i) {
			t.Errorf("draft %d was revised from %v", i+1, input.PreviousDraft["post"])
		}
		if input.Feedback[0].Detail != fmt.Sprintf("observation %d", i) {
			t.Errorf("draft %d received feedback %+v", i+1, input.Feedback)
		}
	}
	for i, input := range r.editors {
		if input.Draft["post"] != fmt.Sprintf("post number %d", i+1) {
			t.Fatalf("review %d judged %v", i+1, input.Draft["post"])
		}
		reviews, briefs := 0, []string{}
		for _, event := range input.History {
			if event.Event == "human_instructions" {
				briefs = append(briefs, event.Instructions)
				continue
			}
			reviews++
			request := event.Requests[0]
			if event.Decision != "REVISION_REQUIRED" || request.ID != fmt.Sprintf("R%d.1", reviews) || request.Severity != "BLOCKER" ||
				request.Detail != fmt.Sprintf("observation %d", reviews) || event.DraftSHA256 != hashFile(t, filepath.Join(result.Directory, event.Draft)) {
				t.Fatalf("review %d received event %+v", i+1, event)
			}
			if reviews > 1 && (len(event.Corrections) != 1 || event.Corrections[0].RequestID != fmt.Sprintf("R%d.1", reviews-1)) {
				t.Fatalf("review %d lacks the applied corrections: %+v", i+1, event)
			}
		}
		if reviews != i {
			t.Fatalf("review %d received %d earlier reviews", i+1, reviews)
		}
		// Review 1 precedes both briefs, reviews 2-4 follow the first and review 5 the second.
		want := []string{"First brief.", "Second brief."}[:(i+2)/3]
		if !slices.Equal(briefs, want) {
			t.Fatalf("review %d received briefs %v, want %v", i+1, briefs, want)
		}
	}
}

func TestInconsistentReviewIsRepeatedWithinBudget(t *testing.T) {
	ctx, e := context.Background(), loadEngine(t)
	for _, tc := range []struct {
		name    string
		limit   int
		reviews []scriptedReview
		status  string
		calls   []string
	}{
		{"approval with a blocker", 3, []scriptedReview{approveBlocked, approve}, "APPROVED", []string{"researcher", "writer", "checker", "editor", "editor"}},
		{"revision without a blocker", 3, []scriptedReview{reviseSuggestion, revise, approve}, "APPROVED", []string{"researcher", "writer", "checker", "editor", "editor", "writer", "checker", "editor"}},
		{"approval with a blocker at the limit", 1, []scriptedReview{approveBlocked}, "REVIEW_LIMIT_REACHED", []string{"researcher", "writer", "checker", "editor"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHistoryRuntime(t, "scripted-test", tc.reviews...)
			result, err := e.Run(ctx, r, t.TempDir(), engine.Request{Topic: "test", Language: "English", MaxReviews: tc.limit})
			if err != nil || result.Status != tc.status || result.Reviews != len(tc.reviews) || !slices.Equal(r.calls, tc.calls) {
				t.Fatalf("result %+v, calls %v, %v", result, r.calls, err)
			}
			if tc.limit > 1 {
				if r.editors[1].History[0].Problem == "" || r.editors[1].Draft["post"] != "post number 1" {
					t.Fatalf("repeated review lacks its reason: %+v", r.editors[1])
				}
				return
			}
			if result.Post != "" || result.Approval != nil {
				t.Fatalf("contradictory approval was delivered: %+v", result)
			}
			r.reviews = []scriptedReview{approve}
			resumed, err := e.Resume(ctx, r, result.Directory, engine.ResumeRequest{Authorized: true, Instructions: "Review it again.", AdditionalReviews: 1})
			if err != nil || resumed.Status != "APPROVED" || resumed.Post != "post number 1" || r.calls[len(r.calls)-1] != "editor" || len(r.writers) != 1 {
				t.Fatalf("resumed review: %+v, calls %v, %v", resumed, r.calls, err)
			}
		})
	}
}

func TestDeliveryReviewKeepsHistoryAndRejectsContradictoryApproval(t *testing.T) {
	ctx, e := context.Background(), loadEngine(t)
	r := newHistoryRuntime(t, "scripted-test", revise, approve)
	approved, err := e.Run(ctx, r, t.TempDir(), engine.Request{Topic: "test", Language: "English", MaxReviews: 4})
	if err != nil || approved.Status != "APPROVED" {
		t.Fatalf("initial approval: %+v, %v", approved, err)
	}
	path := filepath.Join(approved.Directory, approved.Artifacts["draft"])
	edited := strings.Replace(string(readFile(t, path)), "post number 2", "edited post", 1)
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	r.reviews = []scriptedReview{approveBlocked, approve}
	blocked, err := e.Deliver(ctx, r, approved.Directory)
	if err != nil || blocked.Status != "APPROVAL_INVALIDATED" || blocked.Post != "" || blocked.Approval != nil {
		t.Fatalf("contradictory approval: %+v, %v", blocked, err)
	}
	result, err := e.Deliver(ctx, r, approved.Directory)
	if err != nil || result.Status != "APPROVED" || result.Post != "edited post" || result.Approval.DraftSHA256 != hashFile(t, path) {
		t.Fatalf("second delivery: %+v, %v", result, err)
	}
	history := r.editors[3].History
	if len(history) != 3 || history[0].DraftSHA256 == history[1].DraftSHA256 || history[1].DraftSHA256 != approved.Approval.DraftSHA256 ||
		history[2].DraftSHA256 != result.Approval.DraftSHA256 || history[2].Problem == "" {
		t.Fatalf("delivery review history: %+v", history)
	}
}

// The fixture keeps the structure of a run made with workflow versions 3 and 4,
// with synthetic text. It includes a revision that received the draft pinned by the old resume bug.
func TestResumeAcceptsHistoryRecordedBeforeVersion5(t *testing.T) {
	const id = "20260101T190938Z-0000000001"
	dir := filepath.Join(t.TempDir(), id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range snapshotFiles(t, filepath.Join("testdata", "legacy-resumed-run")) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshotFiles(t, dir)
	r := newHistoryRuntime(t, "claude", revise, approve)
	result, err := loadEngine(t).Resume(context.Background(), r, dir, engine.ResumeRequest{Authorized: true, Instructions: "New brief.", AdditionalReviews: 2})
	if err != nil || result.Status != "APPROVED" || result.Reviews != 9 || result.Researches != 3 || !slices.Equal(r.calls, []string{"writer", "checker", "editor", "writer", "checker", "editor"}) {
		t.Fatalf("legacy continuation: %+v, calls %v, %v", result, r.calls, err)
	}
	assertHistoryUnchanged(t, dir, before)
	var last struct {
		Post string `json:"post"`
	}
	if err := json.Unmarshal(before["19-draft-v07.json"], &last); err != nil {
		t.Fatal(err)
	}
	if r.writers[0].PreviousDraft["post"] != last.Post || r.writers[1].PreviousDraft["post"] != "post number 1" {
		t.Fatal("writer did not receive the immediately preceding draft")
	}
	// Seven earlier reviews and three briefs, in order.
	if history := r.writers[0].History; len(history) != 10 || history[3].Event != "human_instructions" || history[8].Requests[0].ID != "R7.1" || history[9].Instructions != "New brief." {
		t.Fatalf("incomplete legacy history: %+v", history)
	}
}
