package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVoiceFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("STET_HOME", home)
	t.Setenv("STET_VOICE", "")
	writerInput := func(args ...string) string {
		t.Helper()
		if err := run(context.Background(), append(args, "--runtime", "mock", "--", "topic")); err != nil {
			t.Fatal(err)
		}
		attempts, err := filepath.Glob(filepath.Join(home, "runs", "*", "*-draft-v01.attempt.json"))
		if err != nil || len(attempts) != 1 {
			t.Fatalf("writer attempts: %v, %v", attempts, err)
		}
		data, err := os.ReadFile(attempts[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(home, "runs")); err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if strings.Contains(writerInput(), "voice_samples") {
		t.Fatal("found a voice without a voice file")
	}
	if err := os.WriteFile(filepath.Join(home, "voice.md"), []byte("# Voice\nPlain and short.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(writerInput(), "Plain and short.") {
		t.Fatal("the default voice file was ignored")
	}
	if strings.Contains(writerInput("--voice", "none"), "Plain and short.") {
		t.Fatal("--voice none still used the voice file")
	}
	if err := run(context.Background(), []string{"--runtime", "mock", "--voice", filepath.Join(home, "missing.md"), "--", "topic"}); err == nil {
		t.Fatal("accepted a missing voice file")
	}
}
