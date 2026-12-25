package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
)

func TestConfirmWholeDraftRequiresCurrentApprovalAndHash(t *testing.T) {
	ctx := context.Background()
	e := loadEngine(t)
	original, err := e.Run(ctx, &scripted{t: t, decisions: []string{"APPROVED"}}, t.TempDir(),
		engine.Request{Topic: "A supported engineering decision", Language: "English"})
	if err != nil || original.Human.Status != "PENDING" || original.Human.DraftSHA256 != original.Approval.DraftSHA256 {
		t.Fatalf("invalid pending state: %+v, %v", original, err)
	}
	dir, hash := original.Directory, original.Approval.DraftSHA256
	before := snapshotFiles(t, dir)
	for _, invalid := range []string{"", strings.Repeat("0", 64)} {
		if _, err := engine.ConfirmDraft(ctx, dir, invalid); err == nil {
			t.Fatalf("accepted invalid approval hash %q", invalid)
		}
	}
	if len(snapshotFiles(t, dir)) != len(before) {
		t.Fatal("refused confirmation wrote an artifact")
	}
	confirmed, err := engine.ConfirmDraft(ctx, dir, hash)
	if err != nil || confirmed.Human.Status != "CONFIRMED" || confirmed.Post != original.Post {
		t.Fatalf("invalid confirmation: %+v, %v", confirmed, err)
	}
	assertHistoryUnchanged(t, dir, before)
	receipt := filepath.Join(dir, confirmed.Human.Confirmation)
	data := readFile(t, receipt)
	again, err := engine.ConfirmDraft(ctx, dir, hash)
	if err != nil || again.Human.Confirmation != confirmed.Human.Confirmation || string(readFile(t, receipt)) != string(data) {
		t.Fatal("repeat confirmation replaced the receipt")
	}
	delivered, err := e.Deliver(ctx, &scripted{t: t}, dir)
	if err != nil || delivered.Human.Status != "CONFIRMED" {
		t.Fatalf("delivery did not recover the confirmation: %+v, %v", delivered, err)
	}
	editDraft(t, filepath.Join(dir, original.Artifacts["draft"]))
	if _, err := engine.ConfirmDraft(ctx, dir, hash); err == nil {
		t.Fatal("edited draft reused the previous human confirmation")
	}
	revised, err := e.Deliver(ctx, &scripted{t: t, decisions: []string{"APPROVED"}}, dir)
	if err != nil || revised.Human.Status != "PENDING" || revised.Human.DraftSHA256 == hash ||
		revised.Human.Confirmation != "" || !strings.Contains(revised.Post, "Edited example") {
		t.Fatalf("editorially reapproved version inherited human confirmation: %+v, %v", revised, err)
	}
	if saved, err := os.ReadFile(receipt); err != nil || string(saved) != string(data) {
		t.Fatal("historical confirmation was lost")
	}
}
