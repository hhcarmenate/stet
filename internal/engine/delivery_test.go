package engine_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/definition"
	"github.com/hhcarmenate/stet/internal/engine"
)

type reviewObserver struct {
	*scripted
	beforeEditor func(engine.Invocation)
	afterEditor  func()
}

func (s reviewObserver) Invoke(ctx context.Context, inv engine.Invocation) (engine.Result, error) {
	if inv.Role == "editor" && s.beforeEditor != nil {
		s.beforeEditor(inv)
	}
	result, err := s.scripted.Invoke(ctx, inv)
	if inv.Role == "editor" && s.afterEditor != nil {
		s.afterEditor()
	}
	return result, err
}

func TestDeliverRechecksDraftEditedAfterApproval(t *testing.T) {
	for _, tc := range []struct {
		name       string
		changed    bool
		limit      int
		decision   string
		wantStatus string
	}{
		{"unchanged", false, 2, "", "APPROVED"},
		{"edited draft declined", true, 2, "REVISION_REQUIRED", "REVISION_REQUIRED"},
		{"edited draft gets its own approval", true, 2, "APPROVED", "APPROVED"},
		{"no reviews left", true, 1, "", "REVIEW_LIMIT_REACHED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			e, err := engine.Load(definition.Files)
			if err != nil {
				t.Fatal(err)
			}
			initial := &scripted{t: t, decisions: []string{"APPROVED"}}
			approved, err := e.Run(ctx, initial, t.TempDir(), engine.Request{Topic: "test", Language: "English", MaxReviews: tc.limit})
			if err != nil || approved.Approval == nil {
				t.Fatalf("initial approval: %+v, %v", approved, err)
			}
			draftPath := filepath.Join(approved.Directory, approved.Artifacts["draft"])
			digest := hashFile(t, draftPath)
			if approved.Approval.DraftSHA256 != digest {
				t.Fatal("approval was not bound to the exact persisted bytes")
			}
			if tc.changed {
				editDraft(t, draftPath)
			}
			next := &scripted{t: t, decisions: []string{tc.decision}}
			observer := reviewObserver{scripted: next, beforeEditor: func(inv engine.Invocation) {
				if !strings.Contains(string(inv.Input), "Edited example") {
					t.Fatalf("editor did not receive the edited draft: %s", inv.Input)
				}
				current := readSummary(t, approved.Directory)
				if current.Status != "APPROVAL_INVALIDATED" || current.Approval != nil || current.Post != "" || len(current.Decision) != 0 {
					t.Fatalf("stale approval remained visible while re-reviewing: %+v", current)
				}
			}}
			result, err := e.Deliver(ctx, observer, approved.Directory)
			if err != nil || result.Status != tc.wantStatus {
				t.Fatalf("delivery: %+v, %v", result, err)
			}
			if tc.decision == "" && len(next.calls) != 0 || tc.decision != "" && !slices.Equal(next.calls, []string{"checker", "editor"}) {
				t.Fatalf("delivery invoked unexpected roles: %v", next.calls)
			}
			persisted := readSummary(t, approved.Directory)
			if result.Post != persisted.Post || result.Status != persisted.Status {
				t.Fatalf("published summary differs from the delivery result: %+v", persisted)
			}
			if tc.wantStatus == "APPROVED" {
				if result.Approval == nil || result.Approval.DraftSHA256 != hashFile(t, draftPath) || result.Post == "" {
					t.Fatalf("delivery lacks a matching approval: %+v", result)
				}
				if tc.changed && (result.Approval.DraftSHA256 == digest || result.Approval.Review == approved.Approval.Review || !strings.Contains(result.Post, "Edited example")) {
					t.Fatal("original approval was reused for edited content")
				}
			} else if result.Approval != nil || result.Post != "" {
				t.Fatalf("unapproved post was delivered: %+v", result)
			}
			if tc.changed {
				assertFile(t, approved.Directory, "05-review-v01.invalidation.json")
			}
			if hashFile(t, filepath.Join(approved.Directory, approved.Approval.Snapshot)) != digest {
				t.Fatal("the snapshot of the version reviewed originally was changed")
			}
			assertFile(t, approved.Directory, "05-review-v01.approval.json")
		})
	}
}

func TestEditBetweenReviewAndInitialDelivery(t *testing.T) {
	ctx := context.Background()
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	base := &scripted{t: t, decisions: []string{"APPROVED", "REJECTED"}}
	result, err := e.Run(ctx, reviewObserver{scripted: base, afterEditor: func() {
		if len(base.calls) == 4 {
			paths, err := filepath.Glob(filepath.Join(out, "*", "03-draft-v01.json"))
			if err != nil || len(paths) != 1 {
				t.Fatalf("locating draft: %v, %v", paths, err)
			}
			editDraft(t, paths[0])
		}
	}}, out, engine.Request{Topic: "test", Language: "English"})
	if err != nil || result.Status != "REJECTED" || result.Post != "" || result.Approval != nil ||
		!slices.Equal(base.calls, []string{"researcher", "writer", "checker", "editor", "checker", "editor"}) {
		t.Fatalf("changed draft escaped re-review: %+v, calls %v, %v", result, base.calls, err)
	}
}

func TestApprovedPostStaysPendingHumanConfirmation(t *testing.T) {
	e, err := engine.Load(definition.Files)
	if err != nil {
		t.Fatal(err)
	}
	result, err := e.Run(context.Background(), &scripted{t: t, decisions: []string{"APPROVED"}}, t.TempDir(), engine.Request{Topic: "test", Language: "English"})
	if err != nil || result.Human == nil || result.Human.Status != "PENDING" ||
		!slices.Equal(result.Human.Opinions, []string{"I value auditability.", "I prefer retention over minimizing storage."}) {
		t.Fatalf("approved post lacks its human checks: %+v, %v", result.Human, err)
	}
	editDraft(t, filepath.Join(result.Directory, result.Artifacts["draft"]))
	changed, err := e.Deliver(context.Background(), &scripted{t: t, decisions: []string{"REVISION_REQUIRED"}}, result.Directory)
	if err != nil || changed.Post != "" || changed.Human != nil || readSummary(t, result.Directory).Human != nil {
		t.Fatalf("unapproved text kept its human review: %+v, %v", changed, err)
	}
}

func readSummary(t *testing.T, dir string) engine.Summary {
	t.Helper()
	var result engine.Summary
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "summary.json")), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func hashFile(t *testing.T, path string) string {
	t.Helper()
	hash := sha256.Sum256(readFile(t, path))
	return hex.EncodeToString(hash[:])
}

func editDraft(t *testing.T, path string) {
	t.Helper()
	edited := strings.Replace(string(readFile(t, path)), "Offline example", "Edited example", 1)
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
