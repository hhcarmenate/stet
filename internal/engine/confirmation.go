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
	"slices"
	"strings"
	"time"
)

type humanConfirmation struct {
	RunID       string    `json:"run_id"`
	Approval    Approval  `json:"approval"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

// ConfirmDraft records a human decision for the whole approved draft. It does
// not invoke an agent or change the reviewed text.
func ConfirmDraft(ctx context.Context, dir, digest string) (Summary, error) {
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size {
		return Summary{}, fmt.Errorf("confirmation requires the exact draft SHA-256")
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return Summary{}, err
	}
	files := store{dir: dir}
	unlock, err := files.lockDelivery()
	if err != nil {
		return Summary{}, err
	}
	defer unlock()
	summary, err := files.loadSummary()
	if err != nil {
		return Summary{}, err
	}
	if summary.RunID != filepath.Base(dir) || summary.Status != "APPROVED" {
		return Summary{}, fmt.Errorf("confirmation requires an approved run")
	}
	draft, err := files.readDraft(summary.Artifacts["draft"])
	if err != nil {
		return Summary{}, err
	}
	if !files.matchesApproval(summary, draft) || !strings.EqualFold(digest, draft.sha256) {
		return Summary{}, fmt.Errorf("draft or SHA-256 does not match the current editorial approval")
	}
	var text struct{ Post string }
	if err := json.Unmarshal(draft.data, &text); err != nil || strings.TrimSpace(text.Post) == "" {
		return Summary{}, fmt.Errorf("approved draft has no valid post")
	}
	human, err := files.humanReview(summary, draft, text.Post)
	if err != nil {
		return Summary{}, err
	}
	if err := ctx.Err(); err != nil {
		return Summary{}, err
	}
	if human.Status == "PENDING" {
		name := confirmationFile(summary.Approval.Review)
		if err := files.json(name, humanConfirmation{summary.RunID, *summary.Approval, time.Now().UTC()}); err != nil {
			return Summary{}, err
		}
		human.Status, human.Confirmation = "CONFIRMED", name
	}
	summary.Directory, summary.Post, summary.Human = dir, text.Post, human
	return summary, nil
}

func confirmationFile(review string) string {
	return strings.TrimSuffix(review, ".json") + ".human-confirmation.json"
}

func (s store) humanReview(summary Summary, draft draftSnapshot, post string) (*HumanReview, error) {
	reviewed, err := s.readArtifact(summary.Approval.Review)
	if err != nil {
		return nil, err
	}
	var decision verdict
	if err := json.Unmarshal(reviewed, &decision); err != nil || decision.Decision != "APPROVED" ||
		decision.problem() != "" || !sameJSON(summary.Decision, reviewed) {
		return nil, fmt.Errorf("review artifact does not match the recorded editorial decision")
	}
	human := &HumanReview{Status: "PENDING", DraftSHA256: draft.sha256, Opinions: []string{}}
	for _, data := range [][]byte{draft.data, reviewed} {
		var listed struct {
			Opinions    []string `json:"opinions_to_confirm"`
			Experiences []string `json:"experiences_to_confirm"`

			Used []experienceSource `json:"experience_sources"`
		}
		if err := json.Unmarshal(data, &listed); err != nil {
			return nil, err
		}
		human.Opinions = appendExcerpts(human.Opinions, listed.Opinions, post)
		human.Experiences = appendExcerpts(human.Experiences, listed.Experiences, post)
		for _, source := range listed.Used {
			human.Experiences = appendExcerpts(human.Experiences, []string{source.Excerpt}, post)
		}
	}
	name := confirmationFile(summary.Approval.Review)
	var confirmation humanConfirmation
	err = s.decode(name, &confirmation)
	if errors.Is(err, os.ErrNotExist) {
		return human, nil
	}
	if err != nil {
		return nil, err
	}
	if confirmation.RunID != summary.RunID || confirmation.Approval != *summary.Approval || confirmation.ConfirmedAt.IsZero() {
		return nil, fmt.Errorf("human confirmation does not match the current approved draft")
	}
	human.Status, human.Confirmation = "CONFIRMED", name
	return human, nil
}

func appendExcerpts(dst, excerpts []string, post string) []string {
	for _, excerpt := range excerpts {
		if strings.TrimSpace(excerpt) != "" && strings.Contains(post, excerpt) && !slices.Contains(dst, excerpt) {
			dst = append(dst, excerpt)
		}
	}
	return dst
}
