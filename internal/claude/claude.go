// Package claude runs isolated, non-interactive Claude Code sessions.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hhcarmenate/stet/internal/engine"
)

const settings = `{"disableAllHooks":true,"disableClaudeAiConnectors":true,"disableRemoteControl":true,"disableArtifact":true,"autoMemoryEnabled":false}`

type Adapter struct {
	Binary    string
	Model     string
	Timeout   time.Duration
	path      string
	configDir string
}

func (*Adapter) Name() string { return "claude" }

var versionPattern = regexp.MustCompile(`^2\.1\.([0-9]+) \(Claude Code\)\s*$`)
var webTools = []string{"WebSearch", "WebFetch"}

func (a *Adapter) Check(ctx context.Context, capability engine.Capability) error {
	if capability != engine.NoTools && capability != engine.WebRead {
		return fmt.Errorf("unsupported capability %q", capability)
	}
	if err := checkLocalPolicy(); err != nil {
		return err
	}
	if a.path != "" {
		return requireAbsent(filepath.Join(a.configDir, "remote-settings.json"))
	}
	binary, err := findBinary(a.Binary)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	version, err := command(ctx, binary, "--version").Output()
	match := versionPattern.FindSubmatch(version)
	if err != nil || len(match) != 2 {
		return fmt.Errorf("cannot identify a supported Claude Code 2.1 executable")
	}
	patch, err := strconv.Atoi(string(match[1]))
	if err != nil || patch < 354 {
		return fmt.Errorf("requires Claude Code 2.1.354 or newer within 2.1")
	}
	help, err := command(ctx, binary, "--help").Output()
	if err != nil {
		return fmt.Errorf("cannot inspect Claude Code CLI flags: %w", err)
	}
	for _, flag := range []string{"--restricted", "--safe-mode", "--strict-mcp-config", "--mcp-config", "--tools", "--disallowedTools", "--allowedTools", "--permission-mode", "--no-chrome", "--disable-slash-commands", "--no-session-persistence", "--setting-sources", "--settings", "--system-prompt", "--json-schema", "--output-format", "--session-id"} {
		if !bytes.Contains(help, []byte(flag)) {
			return fmt.Errorf("Claude Code is missing required flag %s", flag)
		}
	}
	data, err := command(ctx, binary, "--restricted", "--safe-mode", "--setting-sources", "", "auth", "status").Output()
	if err != nil {
		return fmt.Errorf("Claude Code authentication check failed: %w", err)
	}
	var auth struct {
		LoggedIn        bool   `json:"loggedIn"`
		Method          string `json:"authMethod"`
		Provider        string `json:"apiProvider"`
		Subscription    string `json:"subscriptionType"`
		ConfigDirectory string `json:"configDirectory"`
	}
	if json.Unmarshal(data, &auth) != nil || !auth.LoggedIn || auth.Method != "claude.ai" ||
		auth.Provider != "firstParty" || !slices.Contains([]string{"pro", "max", "ultra"}, auth.Subscription) ||
		!filepath.IsAbs(auth.ConfigDirectory) {
		return fmt.Errorf("requires an existing personal Claude subscription login and identifiable configuration directory")
	}
	if err := requireAbsent(filepath.Join(auth.ConfigDirectory, "remote-settings.json")); err != nil {
		return err
	}
	a.path, a.configDir = binary, auth.ConfigDirectory
	return nil
}

func (a *Adapter) Invoke(ctx context.Context, request engine.Invocation) (engine.Result, error) {
	if err := a.Check(ctx, request.Capability); err != nil {
		return engine.Result{}, err
	}
	dir, err := os.MkdirTemp("", "stet-claude-")
	if err != nil {
		return engine.Result{}, err
	}
	defer os.RemoveAll(dir)
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := command(ctx, a.path, arguments(request, a.Model)...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(request.Input)
	cmd.WaitDelay = 2 * time.Second
	var stderr capture
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return engine.Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return engine.Result{}, err
	}
	result, auditErr := readEvents(stdout, request.ID, request.Role, request.Capability)
	if auditErr != nil && !errors.Is(auditErr, errIncomplete) {
		cancel()
	}
	waitErr := cmd.Wait()
	result.Stderr = stderr.Bytes()
	if errors.Is(auditErr, errIncomplete) {
		return result, fmt.Errorf("incomplete Claude Code stream: %w", errors.Join(ctx.Err(), waitErr, auditErr))
	}
	if auditErr != nil {
		return result, auditErr
	}
	if waitErr != nil {
		return result, fmt.Errorf("Claude Code process: %w", errors.Join(ctx.Err(), waitErr))
	}
	return result, nil
}

func arguments(request engine.Invocation, model string) []string {
	tools := ""
	allowed := "StructuredOutput"
	if request.Capability == engine.WebRead {
		tools = strings.Join(webTools, ",")
		allowed += "," + tools
	}
	args := []string{
		"-p", "--restricted", "--safe-mode", "--setting-sources", "",
		"--no-chrome", "--disable-slash-commands", "--no-session-persistence",
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--settings", settings, "--permission-mode", "dontAsk",
		"--disallowedTools", "mcp__*", "--tools", tools, "--allowedTools", allowed,
		"--session-id", request.ID, "--output-format", "stream-json", "--verbose",
		"--system-prompt", request.SystemPrompt, "--json-schema", string(request.OutputSchema),
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

func findBinary(override string) (string, error) {
	if override == "" {
		path, err := exec.LookPath("claude")
		if err == nil && filepath.IsAbs(path) && (runtime.GOOS != "windows" || strings.EqualFold(filepath.Ext(path), ".exe")) {
			return path, nil
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		override = filepath.Join(home, ".local", "bin", "claude")
		if runtime.GOOS == "windows" {
			override += ".exe"
		}
	}
	if !filepath.IsAbs(override) || (runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(override), ".exe")) {
		return "", fmt.Errorf("use an absolute path to the native Claude Code executable")
	}
	path, err := exec.LookPath(override)
	if err != nil {
		return "", fmt.Errorf("Claude Code executable unavailable: %w", err)
	}
	return path, nil
}

func command(ctx context.Context, binary string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = []string{"DISABLE_AUTOUPDATER=1", "ENABLE_CLAUDEAI_MCP_SERVERS=false"}
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(name) {
		case "HOME", "USERPROFILE", "USERNAME", "USER", "LOGNAME", "PATH", "PATHEXT", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "CLAUDE_CONFIG_DIR":
			cmd.Env = append(cmd.Env, pair)
		}
	}
	return cmd
}
