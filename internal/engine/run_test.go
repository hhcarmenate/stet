package engine_test

import (
	"context"
	"encoding/json"
	"errors"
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

type scripted struct {
	t          *testing.T
	checks     []engine.Capability
	calls      []string
	decisions  []string
	fail       string
	writes     int
	researches int
}

func (*scripted) Name() string { return "scripted-test" }

func (s *scripted) Check(_ context.Context, capability engine.Capability) error {
	s.checks = append(s.checks, capability)
	if s.fail == "permission" && capability == engine.NoTools {
		return errors.New("runtime cannot enforce no-tool mode")
	}
	if s.fail == "research permission" && capability == engine.WebRead && len(s.calls) > 0 && s.calls[len(s.calls)-1] == "editor" {
		return errors.New("runtime cannot enforce research tool mode")
	}
	return nil
}

func (s *scripted) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	s.calls = append(s.calls, inv.Role)
	expected := engine.NoTools
	if inv.Role == "researcher" || inv.Role == "checker" {
		expected = engine.WebRead
	}
	if inv.Capability != expected || s.checks[len(s.checks)-1] != expected {
		s.t.Fatalf("invalid capability for %s", inv.Role)
	}
	if inv.Role == "editor" && s.fail == "provider" {
		return engine.Result{Trace: []byte("{\"event\":\"provider error\"}\n")}, errors.New("provider offline")
	}
	result, err := (mock.Adapter{}).Invoke(ctx, inv)
	if err != nil {
		return result, err
	}
	var input map[string]json.RawMessage
	if err := json.Unmarshal(inv.Input, &input); err != nil {
		s.t.Fatal(err)
	}
	var fields []string
	switch inv.Role {
	case "researcher":
		fields = []string{"topic", "as_of"}
		s.researches++
		if s.researches > 1 {
			fields = append(fields, "previous_report", "feedback")
			if !strings.Contains(string(input["feedback"]), "Find the published follow-up") ||
				!strings.Contains(string(input["previous_report"]), "https://example.invalid/editorial") {
				s.t.Fatalf("research retry lacks its report or evidence question: %s", inv.Input)
			}
			result.Output = []byte(strings.ReplaceAll(string(result.Output), "https://example.invalid/editorial", "https://example.invalid/follow-up"))
		}
	case "writer":
		fields = []string{"topic", "report", "style_guide"}
		s.writes++
		if s.writes > 1 {
			fields = append(fields, "feedback", "previous_draft", "editorial_history")
			if !strings.Contains(string(input["feedback"]), "specific example") && !strings.Contains(string(input["feedback"]), "published follow-up") {
				s.t.Fatalf("revision lacks feedback: %s", inv.Input)
			}
			result.Output = []byte(strings.Replace(string(result.Output), "Offline example", "Revised example", 1))
		}
		if s.researches > 1 {
			if !strings.Contains(string(input["report"]), "https://example.invalid/follow-up") {
				s.t.Fatalf("writer did not receive the replacement report: %s", inv.Input)
			}
			result.Output = []byte(strings.ReplaceAll(string(result.Output), "https://example.invalid/editorial", "https://example.invalid/follow-up"))
		}
		if s.fail == "schema" {
			result.Output = []byte(`{"unexpected":true}`)
		}
	case "checker":
		fields = []string{"draft", "as_of"}
	case "editor":
		fields = []string{"topic", "report", "draft", "source_check"}
		if input["editorial_history"] != nil {
			fields = append(fields, "editorial_history")
		}
		feedback := map[string]string{"severity": "BLOCKER", "origin": "NEW", "criterion": "clarity", "detail": "Give a specific example.", "justification": "Test classification."}
		if s.decisions[0] == "RESEARCH_REQUIRED" {
			feedback["criterion"], feedback["detail"] = "freshness", "Find the published follow-up and compare its outcome."
		}
		if s.decisions[0] == "APPROVED" {
			feedback["severity"] = "SUGGESTION"
		}
		result.Output, err = json.Marshal(map[string]any{
			"decision": s.decisions[0], "opinions_to_confirm": []string{"I prefer retention over minimizing storage."},
			"feedback": []map[string]string{feedback},
		})
		s.decisions = s.decisions[1:]
	}
	if len(input) != len(fields) {
		s.t.Fatalf("%s received unexpected inputs: %s", inv.Role, inv.Input)
	}
	for _, field := range fields {
		if input[field] == nil {
			s.t.Fatalf("%s missing %s", inv.Role, field)
		}
	}
	if s.fail == "session" {
		result.SessionID = "shared"
	}
	return result, err
}

func TestResearchLoop(t *testing.T) {
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		decisions      []string
		researchLimit  int
		reviewLimit    int
		wantStatus     string
		wantResearches int
	}{
		{"approve after research", []string{"RESEARCH_REQUIRED", "APPROVED"}, 0, 0, "APPROVED", 2},
		{"default research limit", []string{"RESEARCH_REQUIRED", "RESEARCH_REQUIRED"}, 0, 0, "RESEARCH_LIMIT_REACHED", 2},
		{"configured research limit", []string{"RESEARCH_REQUIRED"}, 1, 0, "RESEARCH_LIMIT_REACHED", 1},
		{"review limit prevents more research", []string{"RESEARCH_REQUIRED"}, 2, 1, "REVIEW_LIMIT_REACHED", 1},
		{"approve at both limits", []string{"RESEARCH_REQUIRED", "APPROVED"}, 2, 2, "APPROVED", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &scripted{t: t, decisions: tc.decisions}
			req := engine.Request{Topic: "test", Language: "English", MaxResearches: tc.researchLimit, MaxReviews: tc.reviewLimit}
			result, err := e.Run(context.Background(), s, t.TempDir(), req)
			if err != nil || result.Status != tc.wantStatus || result.Reviews != len(tc.decisions) || result.Researches != tc.wantResearches {
				t.Fatalf("unexpected result %+v, error %v", result, err)
			}
			wantCalls := []string{"researcher", "writer", "checker", "editor"}
			if tc.wantResearches == 2 {
				wantCalls = append(wantCalls, wantCalls...)
				for _, name := range []string{"06-report-v02.json", "07-draft-v02.json", "09-review-v02.json"} {
					assertFile(t, result.Directory, name)
				}
				if len(result.Sources) != 1 || result.Sources[0].URL != "https://example.invalid/follow-up" {
					t.Fatalf("summary includes stale sources: %+v", result.Sources)
				}
				data, err := os.ReadFile(filepath.Join(result.Directory, "06-report-v02.attempt.json"))
				if err != nil || !strings.Contains(string(data), `"previous_report": "02-report-v01.json"`) ||
					!strings.Contains(string(data), `"feedback": "05-review-v01.json"`) {
					t.Fatalf("missing input lineage: %v, %s", err, data)
				}
			}
			if !slices.Equal(s.calls, wantCalls) || (result.Post != "") != (tc.wantStatus == "APPROVED") {
				t.Fatalf("calls %v, result %+v", s.calls, result)
			}
			for _, name := range []string{"02-report-v01.json", "03-draft-v01.json", "04-check-v01.json", "05-review-v01.json"} {
				assertFile(t, result.Directory, name)
			}
		})
	}
}

func TestResearchRetryFailsClosed(t *testing.T) {
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	s := &scripted{t: t, fail: "research permission", decisions: []string{"RESEARCH_REQUIRED"}}
	result, err := e.Run(context.Background(), s, t.TempDir(), engine.Request{Topic: "test", Language: "English"})
	if err == nil || !strings.Contains(err.Error(), "permission preflight") || result.Status != "FAILED" ||
		result.Researches != 1 || !slices.Equal(s.calls, []string{"researcher", "writer", "checker", "editor"}) {
		t.Fatalf("retry did not fail closed: %+v, calls %v, err %v", result, s.calls, err)
	}
	for _, name := range []string{"02-report-v01.json", "03-draft-v01.json", "05-review-v01.json", "06-report-v02.result.json"} {
		assertFile(t, result.Directory, name)
	}
}

func TestEditorialPaths(t *testing.T) {
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		decisions []string
		limit     int
		want      string
	}{
		{"direct", []string{"APPROVED"}, 0, "APPROVED"},
		{"rewrite", []string{"REVISION_REQUIRED", "APPROVED"}, 0, "APPROVED"},
		{"reject", []string{"REJECTED"}, 0, "REJECTED"},
		{"default limit", []string{"REVISION_REQUIRED", "REVISION_REQUIRED", "REVISION_REQUIRED"}, 0, "REVIEW_LIMIT_REACHED"},
		{"configured limit", []string{"REVISION_REQUIRED"}, 1, "REVIEW_LIMIT_REACHED"},
		{"approval at limit", []string{"APPROVED"}, 1, "APPROVED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &scripted{t: t, decisions: tc.decisions}
			req := engine.Request{Topic: "AI-assisted software development", Language: "English", MaxReviews: tc.limit}
			result, err := e.Run(context.Background(), s, t.TempDir(), req)
			if err != nil || result.Status != tc.want || result.Reviews != len(tc.decisions) || len(s.calls) != 1+3*len(tc.decisions) {
				t.Fatalf("unexpected result %+v, calls %v, error %v", result, s.calls, err)
			}
			if (result.Post != "") != (tc.want == "APPROVED") || len(result.Sources) == 0 || len(result.Decision) == 0 {
				t.Fatalf("incomplete result %+v", result)
			}
			if tc.name == "rewrite" && !strings.Contains(result.Post, "Revised example") {
				t.Fatal("returned original draft instead of approved revision")
			}
			for i := range tc.decisions {
				assertFile(t, result.Directory, fmt.Sprintf("%02d-draft-v%02d.json", 3+i*3, i+1))
				assertFile(t, result.Directory, fmt.Sprintf("%02d-review-v%02d.json", 5+i*3, i+1))
			}
			assertFile(t, result.Directory, "summary.json")
		})
	}
}

func TestFailurePreservesArtifacts(t *testing.T) {
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, message, preserved string
		wantCalls                []string
	}{
		{"provider", "provider offline", "05-review-v01.trace.jsonl", []string{"researcher", "writer", "checker", "editor"}},
		{"schema", "output contract", "03-draft-v01.output.raw", []string{"researcher", "writer"}},
		{"permission", "permission preflight", "03-draft-v01.result.json", []string{"researcher"}},
		{"session", "fresh session ID", "03-draft-v01.result.json", []string{"researcher", "writer"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &scripted{t: t, fail: tc.name}
			result, err := e.Run(context.Background(), s, t.TempDir(), engine.Request{Topic: "test", Language: "English"})
			if err == nil || !strings.Contains(err.Error(), tc.message) || result.Status != "FAILED" || result.Post != "" {
				t.Fatalf("unexpected result %+v, %v", result, err)
			}
			if !slices.Equal(s.calls, tc.wantCalls) {
				t.Fatalf("called %v, want %v", s.calls, tc.wantCalls)
			}
			for _, file := range []string{"02-report-v01.json", tc.preserved, "summary.json"} {
				assertFile(t, result.Directory, file)
			}
		})
	}
}

func assertFile(t *testing.T, directory, name string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(directory, name)); err != nil {
		t.Fatal(err)
	}
}
