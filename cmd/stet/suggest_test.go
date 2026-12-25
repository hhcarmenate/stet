package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSuggestIsStandalone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("STET_HOME", home)
	if err := run(context.Background(), []string{"--runtime", "mock", "--suggest"}); err != nil {
		t.Fatal(err)
	}
	if ideas, err := filepath.Glob(filepath.Join(home, "ideas", "*", "ideas.json")); err != nil || len(ideas) != 1 {
		t.Fatalf("ideas: %v, %v", ideas, err)
	}
	if _, err := os.Stat(filepath.Join(home, "runs")); !os.IsNotExist(err) {
		t.Fatalf("a suggestion started a run: %v", err)
	}
	for _, operation := range []string{"--deliver", "--resume", "--confirm"} {
		if err := run(context.Background(), []string{"--runtime", "mock", "--suggest", operation, home}); err == nil {
			t.Fatalf("--suggest accepted %s", operation)
		}
	}
}
