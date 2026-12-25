package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hhcarmenate/stet/definition"
	"github.com/hhcarmenate/stet/internal/engine"
	"github.com/hhcarmenate/stet/internal/mock"
)

type continuationRuntime struct {
	t            *testing.T
	instructions string
	decision     string
	calls        []string
}

func (r *continuationRuntime) Name() string { return "scripted-test" }

func (r *continuationRuntime) Check(ctx context.Context, capability engine.Capability) error {
	return (mock.Adapter{}).Check(ctx, capability)
}

func (r *continuationRuntime) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	r.calls = append(r.calls, inv.Role)
	var input map[string]json.RawMessage
	if err := json.Unmarshal(inv.Input, &input); err != nil {
		r.t.Fatal(err)
	}
	var instructions string
	if inv.Role == "checker" {
		if inv.Capability != engine.WebRead || len(input) != 2 || input["draft"] == nil || input["as_of"] == nil {
			r.t.Fatalf("checker saw more than the draft: %s", inv.Input)
		}
		return (mock.Adapter{}).Invoke(ctx, inv)
	}
	if err := json.Unmarshal(input["human_instructions"], &instructions); err != nil || instructions != r.instructions {
		r.t.Fatalf("missing human instructions: %s", inv.Input)
	}
	if inv.Role == "researcher" {
		if inv.Capability != engine.WebRead || input["previous_report"] == nil || input["feedback"] == nil || input["draft"] != nil {
			r.t.Fatalf("bad continuation research input or permissions: %+v", inv)
		}
	} else if inv.Capability != engine.NoTools {
		r.t.Fatalf("%s gained web access", inv.Role)
	}
	if inv.Role == "writer" && (input["report"] == nil || input["previous_draft"] == nil || input["feedback"] == nil) {
		r.t.Fatalf("writer missing persisted context: %s", inv.Input)
	}
	result, err := (mock.Adapter{}).Invoke(ctx, inv)
	if err == nil && inv.Role == "editor" {
		severity := "BLOCKER"
		if r.decision == "APPROVED" {
			severity = "SUGGESTION"
		}
		result.Output, err = json.Marshal(map[string]any{
			"decision": r.decision, "opinions_to_confirm": []string{},
			"feedback": []map[string]string{{"severity": severity, "origin": "NEW", "criterion": "freshness", "detail": "Inspect the original documentation.", "justification": "Test classification."}},
		})
	}
	return result, err
}

func TestResumeAccumulatesLimitsAndPreservesHistory(t *testing.T) {
	ctx := context.Background()
	e, initial := createLimitedRun(t, "REVISION_REQUIRED")
	before := snapshotFiles(t, initial.Directory)
	r := &continuationRuntime{t: t, instructions: "Verify the Laravel support dates.", decision: "RESEARCH_REQUIRED"}
	first, err := e.Resume(ctx, r, initial.Directory, engine.ResumeRequest{Authorized: true, Instructions: r.instructions, AdditionalReviews: 1, ResearchFirst: true})
	if err != nil || first.Status != "REVIEW_LIMIT_REACHED" || first.Reviews != 2 || first.Researches != 2 ||
		!slices.Equal(r.calls, []string{"researcher", "writer", "checker", "editor"}) || first.Approval != nil {
		t.Fatalf("first continuation: %+v, calls %v, error %v", first, r.calls, err)
	}
	assertHistoryUnchanged(t, initial.Directory, before)
	for _, name := range []string{"06-resume.json", "06-summary-0001.json", "07-report-v02.json", "08-draft-v02.json", "10-review-v02.json"} {
		assertFile(t, initial.Directory, name)
	}
	before = snapshotFiles(t, initial.Directory)
	secondRuntime := &continuationRuntime{t: t, instructions: "Verify the second source too.", decision: "APPROVED"}
	second, err := e.Resume(ctx, secondRuntime, initial.Directory, engine.ResumeRequest{
		Authorized: true, Instructions: secondRuntime.instructions, AdditionalReviews: 1, AdditionalResearches: 1,
	})
	if err != nil || second.Status != "APPROVED" || second.Reviews != 3 || second.Researches != 3 ||
		!slices.Equal(secondRuntime.calls, []string{"researcher", "writer", "checker", "editor"}) || second.Approval == nil ||
		second.Approval.DraftSHA256 != hashFile(t, filepath.Join(second.Directory, "13-draft-v03.json")) {
		t.Fatalf("second continuation: %+v, calls %v, error %v", second, secondRuntime.calls, err)
	}
	assertHistoryUnchanged(t, initial.Directory, before)
	for _, name := range []string{"11-resume.json", "11-summary-0001.json", "12-report-v03.json", "15-review-v03.approval.json"} {
		assertFile(t, initial.Directory, name)
	}
	before = snapshotFiles(t, initial.Directory)
	delivered, err := e.Deliver(ctx, secondRuntime, initial.Directory)
	if err != nil || delivered.Status != "APPROVED" || delivered.Post != second.Post {
		t.Fatalf("delivery loaded incorrect checkpoint: %+v, %v", delivered, err)
	}
	assertHistoryUnchanged(t, initial.Directory, before)
}

func TestResumeAfterResearchLimit(t *testing.T) {
	e, initial := createLimitedRun(t, "RESEARCH_REQUIRED")
	r := &continuationRuntime{t: t, instructions: "Resolve the conflicting research.", decision: "APPROVED"}
	result, err := e.Resume(context.Background(), r, initial.Directory, engine.ResumeRequest{
		Authorized: true, Instructions: r.instructions, AdditionalResearches: 1,
	})
	if err != nil || initial.Status != "RESEARCH_LIMIT_REACHED" || result.Status != "APPROVED" ||
		result.Reviews != 2 || result.Researches != 2 || !slices.Equal(r.calls, []string{"researcher", "writer", "checker", "editor"}) {
		t.Fatalf("research continuation: %+v, calls %v, %v", result, r.calls, err)
	}
}

func TestResumeFromRevisionStartsWithWriter(t *testing.T) {
	e, initial := createLimitedRun(t, "REVISION_REQUIRED")
	r := &continuationRuntime{t: t, instructions: "Use the existing evidence and focus on support policy.", decision: "APPROVED"}
	result, err := e.Resume(context.Background(), r, initial.Directory, engine.ResumeRequest{
		Authorized: true, Instructions: r.instructions, AdditionalReviews: 1,
	})
	if err != nil || result.Status != "APPROVED" || result.Reviews != 2 || result.Researches != 1 ||
		!slices.Equal(r.calls, []string{"writer", "checker", "editor"}) || result.Artifacts["report"] != initial.Artifacts["report"] {
		t.Fatalf("writer continuation: %+v, calls %v, %v", result, r.calls, err)
	}
}

func TestResumeRejectsCorruptionAndMissingAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name    string
		file    string
		replace func([]byte) []byte
	}{
		{"missing authorization", "", nil},
		{"changed draft", "03-draft-v01.json", func(data []byte) []byte { return bytes.ReplaceAll(data, []byte("Offline example"), []byte("corrupt")) }},
		{"corrupt report", "02-report-v01.json", func([]byte) []byte { return []byte("{") }},
		{"corrupt feedback", "05-review-v01.json", func(data []byte) []byte {
			return bytes.ReplaceAll(data, []byte("specific example"), []byte("fabricated feedback"))
		}},
		{"forged counters", "summary.json", func(data []byte) []byte {
			return bytes.ReplaceAll(data, []byte(`"reviews": 1`), []byte(`"reviews": 0`))
		}},
		{"forged transition", "05-transition.json", func(data []byte) []byte {
			return bytes.ReplaceAll(data, []byte("REVIEW_LIMIT_REACHED"), []byte("APPROVED"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, initial := createLimitedRun(t, "REVISION_REQUIRED")
			if tc.file != "" {
				path := filepath.Join(initial.Directory, tc.file)
				if err := os.WriteFile(path, tc.replace(readFile(t, path)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotFiles(t, initial.Directory)
			r := &continuationRuntime{t: t}
			_, err := e.Resume(context.Background(), r, initial.Directory, engine.ResumeRequest{
				Authorized: tc.file != "", Instructions: "Recheck the draft.", AdditionalReviews: 1,
			})
			if err == nil || len(r.calls) != 0 || len(snapshotFiles(t, initial.Directory)) != len(before) {
				t.Fatalf("unsafe continuation: calls %v, error %v", r.calls, err)
			}
			assertHistoryUnchanged(t, initial.Directory, before)
		})
	}
}

func createLimitedRun(t *testing.T, decision string) (*engine.Engine, engine.Summary) {
	t.Helper()
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	req := engine.Request{Topic: "Laravel", Language: "English", MaxReviews: 1, MaxResearches: 2}
	if decision == "RESEARCH_REQUIRED" {
		req.MaxReviews, req.MaxResearches = 2, 1
	}
	result, err := e.Run(context.Background(), &scripted{t: t, decisions: []string{decision}}, t.TempDir(), req)
	if err != nil {
		t.Fatal(err)
	}
	return e, result
}

func snapshotFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, entry := range entries {
		files[entry.Name()] = readFile(t, filepath.Join(dir, entry.Name()))
	}
	return files
}

func assertHistoryUnchanged(t *testing.T, dir string, before map[string][]byte) {
	t.Helper()
	for name, contents := range before {
		if !bytes.Equal(readFile(t, filepath.Join(dir, name)), contents) {
			t.Fatalf("historical artifact was overwritten: %s", name)
		}
	}
}
