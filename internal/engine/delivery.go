package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hhcarmenate/stet/internal/contract"
)

const approvalInvalidated = "APPROVAL_INVALIDATED"

type Approval struct {
	Draft       string `json:"draft"`
	DraftSHA256 string `json:"draft_sha256"`
	Review      string `json:"review"`
	Snapshot    string `json:"snapshot"`
}

type draftSnapshot struct {
	data   json.RawMessage
	sha256 string
}

func (s store) readArtifact(name string) ([]byte, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || !strings.HasSuffix(name, ".json") {
		return nil, fmt.Errorf("invalid artifact name %q", name)
	}
	return os.ReadFile(filepath.Join(s.dir, name))
}

func (s store) readDraft(name string) (draftSnapshot, error) {
	data, err := s.readArtifact(name)
	if err != nil {
		return draftSnapshot{}, err
	}
	digest := sha256.Sum256(data)
	return draftSnapshot{data: data, sha256: hex.EncodeToString(digest[:])}, nil
}

func (s store) recordApproval(summary *Summary, draft draftSnapshot) error {
	receipt := Approval{Draft: summary.Artifacts["draft"], DraftSHA256: draft.sha256, Review: summary.Artifacts["review"]}
	if receipt.Draft == "" || receipt.Review == "" || receipt.DraftSHA256 == "" {
		return fmt.Errorf("approval is missing the reviewed draft or review")
	}
	receipt.Snapshot = strings.TrimSuffix(receipt.Review, ".json") + ".approved-draft.json"
	if err := s.write(receipt.Snapshot, draft.data); err != nil {
		return err
	}
	if err := s.json(approvalFile(receipt.Review), receipt); err != nil {
		return err
	}
	summary.Approval = &receipt
	return nil
}

func approvalFile(review string) string {
	return strings.TrimSuffix(review, ".json") + ".approval.json"
}

func (s store) matchesApproval(summary Summary, draft draftSnapshot) bool {
	a := summary.Approval
	if a == nil || a.Draft != summary.Artifacts["draft"] || a.Review != summary.Artifacts["review"] ||
		a.DraftSHA256 == "" || a.DraftSHA256 != draft.sha256 {
		return false
	}
	copy, err := s.readDraft(a.Snapshot)
	if err != nil || copy.sha256 != a.DraftSHA256 {
		return false
	}
	raw, err := s.readArtifact(approvalFile(a.Review))
	var recorded Approval
	return err == nil && contract.Decode(raw, &recorded) == nil && recorded == *a
}

// Deliver reopens the persisted run and checks what can be delivered now.
// A changed draft goes to the source checker and the editor under the original review budget.
func (e *Engine) Deliver(ctx context.Context, runtime Runtime, dir string) (Summary, error) {
	var summary Summary
	dir, err := filepath.Abs(dir)
	if err != nil {
		return summary, err
	}
	files := store{dir: dir}
	unlock, err := files.lockDelivery()
	if err != nil {
		return summary, err
	}
	defer unlock()
	summary, err = files.loadSummary()
	if err != nil {
		return summary, err
	}
	summary.Directory = dir
	summary.Post, summary.Human = "", nil
	if summary.Status != "APPROVED" && summary.Status != approvalInvalidated {
		summary.Approval = nil
		return summary, nil
	}
	raw, err := files.readArtifact("run.json")
	var run struct {
		Runtime string
		Request Request
	}
	if err == nil {
		err = json.Unmarshal(raw, &run)
	}
	if err == nil && (run.Runtime != runtime.Name() || summary.Runtime != run.Runtime) {
		err = fmt.Errorf("delivery must use the recorded runtime %q", run.Runtime)
	}
	if err == nil && files.resumeNumber != 0 {
		var authorization resumeAuthorization
		err = files.decode(fmt.Sprintf("%02d-resume.json", files.resumeNumber), &authorization)
		if err == nil {
			run.Request.MaxReviews = authorization.MaxReviews
		}
	}
	if err == nil && !validLimit(run.Request.MaxReviews) {
		err = fmt.Errorf("invalid persisted review limit")
	}
	if err != nil {
		summary.Status = "FAILED"
		summary.Approval = nil
		summary.Decision = nil
		summary.Error = err.Error()
		return summary, err
	}
	err = e.deliver(ctx, runtime, &files, &summary, run.Request.MaxReviews, map[string]bool{})
	return summary, err
}

func (e *Engine) deliver(ctx context.Context, runtime Runtime, files *store, summary *Summary, maxReviews int, seen map[string]bool) (err error) {
	summary.Post, summary.Human = "", nil
	summary.Error = ""
	defer func() {
		if err != nil {
			summary.Post, summary.Human = "", nil
			summary.Approval = nil
			summary.Decision = nil
			summary.Status = approvalInvalidated
			summary.Error = err.Error()
		}
		if writeErr := files.saveSummary(*summary); writeErr != nil {
			summary.Post, summary.Human = "", nil
			summary.Approval = nil
			summary.Decision = nil
			summary.Status = approvalInvalidated
			summary.Error = writeErr.Error()
			err = errors.Join(err, writeErr)
		}
	}()

	for {
		draft, readErr := files.readDraft(summary.Artifacts["draft"])
		if readErr == nil && summary.Status == "APPROVED" && files.matchesApproval(*summary, draft) {
			var approved struct {
				Post string `json:"post"`
			}
			if err := json.Unmarshal(draft.data, &approved); err != nil || strings.TrimSpace(approved.Post) == "" {
				return fmt.Errorf("approved draft has no valid post")
			}
			human, err := files.humanReview(*summary, draft, approved.Post)
			if err != nil {
				return err
			}
			summary.Post, summary.Human = approved.Post, human
			return nil
		}
		if summary.Status == "APPROVED" {
			if err := files.invalidateApproval(summary, draft.sha256); err != nil {
				return err
			}
		}
		if readErr != nil {
			return readErr
		}
		if summary.Reviews >= maxReviews {
			summary.Status = "REVIEW_LIMIT_REACHED"
			summary.Error = "draft approval was invalidated and the review budget is exhausted"
			return nil
		}
		if err := e.reviewChangedDraft(ctx, runtime, *files, summary, draft, seen); err != nil {
			return err
		}
		if summary.Status != "APPROVED" {
			return nil
		}
	}
}

func (s *store) invalidateApproval(summary *Summary, observedHash string) error {
	previous := summary.Approval
	summary.Status = approvalInvalidated
	summary.Approval = nil
	summary.Decision = nil
	summary.Check = nil
	if err := s.saveSummary(*summary); err != nil {
		return err
	}
	name := strings.TrimSuffix(summary.Artifacts["review"], ".json")
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return fmt.Errorf("invalid review artifact name %q", name)
	}
	return s.json(name+".invalidation.json", map[string]any{
		"previous_approval": previous, "observed_draft_sha256": observedHash, "at": time.Now().UTC(),
	})
}

func (e *Engine) reviewChangedDraft(ctx context.Context, runtime Runtime, files store, summary *Summary, draft draftSnapshot, seen map[string]bool) error {
	report, err := files.readArtifact(summary.Artifacts["report"])
	if err != nil {
		return err
	}
	id, err := sessionID()
	if err != nil {
		return err
	}
	name := "delivery-review-" + id
	raw, err := files.readArtifact("run.json")
	if err != nil {
		return err
	}
	var run struct{ Request Request }
	if err := json.Unmarshal(raw, &run); err != nil {
		return err
	}
	if strings.TrimSpace(run.Request.Topic) == "" {
		return fmt.Errorf("run has no review topic")
	}
	values := map[string]any{"report": json.RawMessage(report), "draft": draft.data, "request": map[string]any{"topic": run.Request.Topic, "as_of": time.Now().UTC().Format(time.DateOnly)}}
	if name := summary.Artifacts["instructions"]; name != "" {
		var record resumeAuthorization
		if err := files.decode(name, &record); err != nil {
			return err
		}
		values["instructions"] = record.Instructions
	}
	values["format"] = run.Request.Format
	history, err := files.historyAfter(summary.Artifacts["review"], summary.Reviews)
	if err != nil {
		return err
	}
	values["history"] = history
	if stage, exists := e.workflow.Steps["CHECK"]; exists {
		check := "delivery-check-" + id
		result, err := e.runStep(ctx, runtime, files, check, "CHECK", stage, values, summary.Artifacts, seen, "")
		if err != nil {
			return err
		}
		values["check"], summary.Check = result, result
		summary.Artifacts["check"] = check + ".json"
	}
	review, err := e.runStep(ctx, runtime, files, name, "REVIEW", e.workflow.Steps["REVIEW"], values, summary.Artifacts, seen, draft.sha256)
	if err != nil {
		return err
	}
	var result verdict
	if err := json.Unmarshal(review, &result); err != nil {
		return err
	}
	summary.Status = result.Decision
	summary.Stage = "REVIEW"
	summary.Reviews++
	summary.Decision = review
	summary.Artifacts["review"] = name + ".json"
	if problem := result.problem(); problem != "" {
		// Leave the draft unapproved so that a later delivery can review it again.
		summary.Status = approvalInvalidated
		summary.Error = "inconsistent review: " + problem
		return nil
	}
	if result.Decision == "APPROVED" {
		return files.recordApproval(summary, draft)
	}
	return nil
}
