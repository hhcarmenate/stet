package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hhcarmenate/stet/internal/engine"
)

// readVoice loads the author's voice file. Only the default file may be missing.
func readVoice(name string) (voice string, experiences []string, err error) {
	if name == "none" {
		return "", nil, nil
	}
	fallback := name == ""
	if fallback {
		home, err := stetHome()
		if err != nil {
			return "", nil, err
		}
		name = filepath.Join(home, "voice.md")
	}
	data, err := os.ReadFile(name)
	if fallback && errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	voice, experiences, err = engine.ParseVoice(data)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	return voice, experiences, nil
}
