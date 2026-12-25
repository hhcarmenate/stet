package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

func checkLocalPolicy() error {
	var directory string
	switch runtime.GOOS {
	case "windows":
		if err := checkRegistry(); err != nil {
			return err
		}
		directory = `C:\Program Files\ClaudeCode`
	case "linux":
		directory = "/etc/claude-code"
	case "darwin":
		directory = "/Library/Application Support/ClaudeCode"
		profiles := "/Library/Managed Preferences"
		if err := requireAbsent(filepath.Join(profiles, "com.anthropic.claudecode.plist")); err != nil {
			return err
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if err := requireAbsent(filepath.Join(profiles, filepath.Base(home), "com.anthropic.claudecode.plist")); err != nil {
			return err
		}
	default:
		return fmt.Errorf("Claude Code policy verification is unavailable on %s", runtime.GOOS)
	}
	for _, name := range []string{"managed-settings.json", "managed-settings.d", "managed-mcp.json"} {
		if err := requireAbsent(filepath.Join(directory, name)); err != nil {
			return err
		}
	}
	return nil
}

func requireAbsent(path string) error {
	_, err := os.Lstat(path)
	if err == nil {
		return fmt.Errorf("managed Claude Code configuration is present at %s", path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot verify absence of managed Claude Code configuration: %w", err)
	}
	return nil
}
