package engine_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
	"github.com/hhcarmenate/stet/internal/mock"
)

// formatRuntime writes a post of a given length and records prompts and inputs.
type formatRuntime struct {
	*scripted
	resumed bool // answer with the mock; scripted only knows first runs
	words   int
	prompts map[string]string
	inputs  map[string]string
}

func newFormatRuntime(t *testing.T, words int, decisions ...string) *formatRuntime {
	return &formatRuntime{scripted: &scripted{t: t, decisions: decisions}, words: words, prompts: map[string]string{}, inputs: map[string]string{}}
}

func (r *formatRuntime) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	r.prompts[inv.Role], r.inputs[inv.Role] = inv.SystemPrompt, string(inv.Input)
	var result engine.Result
	var err error
	if r.resumed {
		r.calls = append(r.calls, inv.Role)
		result, err = (mock.Adapter{}).Invoke(ctx, inv)
	} else {
		result, err = r.scripted.Invoke(ctx, inv)
	}
	if err == nil && inv.Role == "writer" && r.words > 0 {
		var draft map[string]any
		if err := json.Unmarshal(result.Output, &draft); err != nil {
			return result, err
		}
		draft["post"] = strings.TrimSpace(strings.Repeat("word ", r.words))
		draft["opinions_to_confirm"] = []string{}
		result.Output, err = json.Marshal(draft)
	}
	return result, err
}

func TestFormatsHaveTheirOwnLengthAndStyle(t *testing.T) {
	for _, tc := range []struct {
		format string
		words  int
		ok     bool
	}{{"", 240, true}, {"post", 241, false}, {"article", 1300, true}, {"article", 1301, false}} {
		r := newFormatRuntime(t, tc.words, "APPROVED")
		result, err := loadEngine(t).Run(context.Background(), r, t.TempDir(), engine.Request{Topic: "test", Language: "English", Format: tc.format})
		if (err == nil) != tc.ok || tc.ok && result.Status != "APPROVED" {
			t.Fatalf("%q with %d words: %+v, %v", tc.format, tc.words, result, err)
		}
		limit, label := "240", "LinkedIn post"
		if tc.format == "article" {
			limit, label = "1300", "technical article"
		}
		if prompt := r.prompts["writer"]; !strings.Contains(prompt, limit) || !strings.Contains(prompt, label) || strings.Contains(prompt, "{{") {
			t.Fatalf("writer prompt for %q: %s", tc.format, prompt)
		}
		if tc.ok && (!strings.Contains(r.prompts["editor"], limit) || strings.Contains(r.prompts["editor"], "{{")) {
			t.Fatalf("editor prompt for %q: %s", tc.format, r.prompts["editor"])
		}
		if article := strings.Contains(r.inputs["writer"], "Write the article in English"); article != (tc.format == "article") {
			t.Fatalf("wrong style guide for %q", tc.format)
		}
	}
	if _, err := loadEngine(t).Run(context.Background(), newFormatRuntime(t, 0), t.TempDir(), engine.Request{Topic: "test", Language: "English", Format: "thread"}); err == nil {
		t.Fatal("accepted an unknown format")
	}
}

func TestApprovedResearchIsReused(t *testing.T) {
	ctx, e, out := context.Background(), loadEngine(t), t.TempDir()
	original, err := e.Run(ctx, &scripted{t: t, decisions: []string{"APPROVED"}}, out, engine.Request{Topic: "Original topic", Language: "English"})
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotFiles(t, original.Directory)
	r := newFormatRuntime(t, 0, "REVISION_REQUIRED")
	limited, err := e.Run(ctx, r, out, engine.Request{From: original.Directory, Format: "article", Language: "Spanish", MaxReviews: 1})
	if err != nil || limited.Status != "REVIEW_LIMIT_REACHED" || limited.Researches != 0 || len(limited.Sources) != len(original.Sources) || r.calls[0] != "writer" {
		t.Fatalf("derived run: %+v, calls %v, %v", limited, r.calls, err)
	}
	if !strings.Contains(r.inputs["writer"], "Original topic") || !strings.Contains(r.inputs["writer"], "Write the article in Spanish") {
		t.Fatalf("writer input: %s", r.inputs["writer"])
	}
	assertHistoryUnchanged(t, original.Directory, before)

	// Resuming replays the reused report and keeps the format.
	next := newFormatRuntime(t, 1000)
	next.resumed = true
	resumed, err := e.Resume(ctx, next, limited.Directory, engine.ResumeRequest{Authorized: true, Instructions: "Shorten it.", AdditionalReviews: 1})
	if err != nil || resumed.Status != "APPROVED" || slices.Contains(next.calls, "researcher") || !strings.Contains(next.prompts["writer"], "1300") {
		t.Fatalf("resumed derived run: %+v, calls %v, %v", resumed, next.calls, err)
	}
	path := filepath.Join(limited.Directory, "source-report.json")
	if err := os.WriteFile(path, append(readFile(t, path), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Resume(ctx, newFormatRuntime(t, 0), limited.Directory, engine.ResumeRequest{Authorized: true, Instructions: "Again.", AdditionalReviews: 1}); err == nil {
		t.Fatal("resumed a run whose reused report changed")
	}
}

func TestOnlyIntactApprovedRunsAreReused(t *testing.T) {
	ctx, e, out := context.Background(), loadEngine(t), t.TempDir()
	rejected, err := e.Run(ctx, &scripted{t: t, decisions: []string{"REJECTED"}}, out, engine.Request{Topic: "test", Language: "English"})
	if err != nil {
		t.Fatal(err)
	}
	edited, err := e.Run(ctx, &scripted{t: t, decisions: []string{"APPROVED"}}, out, engine.Request{Topic: "test", Language: "English"})
	if err != nil {
		t.Fatal(err)
	}
	editDraft(t, filepath.Join(edited.Directory, edited.Artifacts["draft"]))
	for name, dir := range map[string]string{"rejected": rejected.Directory, "edited": edited.Directory, "missing": filepath.Join(out, "missing")} {
		r := newFormatRuntime(t, 0)
		if _, err := e.Run(ctx, r, out, engine.Request{From: dir, Language: "English"}); err == nil || len(r.calls) != 0 {
			t.Errorf("reused a run that is %s: %v, %v", name, r.calls, err)
		}
	}
}
