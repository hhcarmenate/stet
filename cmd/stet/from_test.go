package main

import (
	"context"
	"path/filepath"
	"testing"
)

func TestFromStartsAnotherFormat(t *testing.T) {
	out := t.TempDir()
	if err := run(context.Background(), []string{"--runtime", "mock", "--output-dir", out, "--", "topic"}); err != nil {
		t.Fatal(err)
	}
	runs, err := filepath.Glob(filepath.Join(out, "*"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %v, %v", runs, err)
	}
	from := []string{"--runtime", "mock", "--output-dir", out, "--from", runs[0], "--format", "article"}
	if err := run(context.Background(), append(from, "--", "another topic")); err == nil {
		t.Fatal("--from accepted a second topic")
	}
	if err := run(context.Background(), from); err != nil {
		t.Fatal(err)
	}
	if reports, err := filepath.Glob(filepath.Join(out, "*", "source-report.json")); err != nil || len(reports) != 1 {
		t.Fatalf("reused reports: %v, %v", reports, err)
	}
}
