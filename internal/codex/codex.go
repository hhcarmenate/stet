// Package codex runs isolated, non-interactive Codex sessions.
//
// Codex has no equivalent of the tool inventory that Claude Code reports when a
// session starts. The adapter turns off every tool it can, relies on Codex's own
// read-only sandbox for the rest, and rejects a session whose events show
// anything other than the web searches its role may make.
package codex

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

const minVersion = 170

// disabled lists the Codex features that add tools or outside context. The host
// for code mode stays on because web search runs through it.
var disabled = []string{
	"apps", "auth_elicitation", "browser_use", "browser_use_external", "computer_use", "goals", "hooks",
	"image_generation", "in_app_browser", "in_app_local_automation", "memories", "multi_agent", "multi_agent_v2",
	"plugin_sharing", "plugins", "remote_plugin", "shell_snapshot", "shell_tool", "skill_mcp_dependency_install",
	"skill_search", "sleep_tool", "tool_suggest", "unified_exec", "unified_exec_tty", "view_image", "workspace_dependencies",
}

var settings = []string{
	"agents.enabled=false",
	"include_apps_instructions=false",
	"include_collaboration_mode_instructions=false",
	"include_environment_context=false",
	"include_permissions_instructions=false",
	`model_reasoning_effort="medium"`,
	"project_doc_max_bytes=0",
	"skills.bundled.enabled=false",
	"skills.include_instructions=false",
}

type Adapter struct {
	Binary  string
	Model   string
	Timeout time.Duration
	path    string
}

func (*Adapter) Name() string { return "codex" }

var versionPattern = regexp.MustCompile(`^codex-cli 0\.([0-9]+)\.[0-9]+\s*$`)

func (a *Adapter) Check(ctx context.Context, capability engine.Capability) error {
	if capability != engine.NoTools && capability != engine.WebRead {
		return fmt.Errorf("unsupported capability %q", capability)
	}
	if err := checkInstructions(); err != nil {
		return err
	}
	if a.path != "" {
		return nil
	}
	binary, err := findBinary(a.Binary)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	version, err := command(ctx, binary, "--version").Output()
	if err != nil {
		return fmt.Errorf("cannot run Codex: %w", err)
	}
	if err := checkVersion(version); err != nil {
		return err
	}
	status, err := command(ctx, binary, "login", "status").CombinedOutput()
	if err != nil || !bytes.Contains(status, []byte("Logged in using ChatGPT")) {
		return fmt.Errorf("requires a Codex login with a ChatGPT subscription; run codex login")
	}
	a.path = binary
	return nil
}

func checkVersion(output []byte) error {
	match := versionPattern.FindSubmatch(output)
	if len(match) != 2 {
		return fmt.Errorf("cannot identify a supported Codex 0.x release")
	}
	if minor, err := strconv.Atoi(string(match[1])); err != nil || minor < minVersion {
		return fmt.Errorf("requires Codex 0.%d.0 or newer within 0.x", minVersion)
	}
	return nil
}

// checkInstructions refuses personal instructions, which Codex adds to every
// session and offers no way to leave out.
func checkInstructions() error {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		home = filepath.Join(user, ".codex")
	}
	for _, name := range []string{"AGENTS.override.md", "AGENTS.md"} {
		path := filepath.Join(home, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) || err == nil && len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("Codex would add %s to every role; set CODEX_HOME to a separate directory, run codex login there and try again", path)
	}
	return nil
}

func (a *Adapter) Invoke(ctx context.Context, request engine.Invocation) (engine.Result, error) {
	if err := a.Check(ctx, request.Capability); err != nil {
		return engine.Result{}, err
	}
	schema, err := strictSchema(request.OutputSchema)
	if err != nil {
		return engine.Result{}, fmt.Errorf("output schema: %w", err)
	}
	dir, err := os.MkdirTemp("", "stet-codex-")
	if err != nil {
		return engine.Result{}, err
	}
	defer os.RemoveAll(dir)
	workDir := filepath.Join(dir, "work")
	promptFile, schemaFile := filepath.Join(dir, "prompt.md"), filepath.Join(dir, "schema.json")
	if err := errors.Join(os.Mkdir(workDir, 0700), os.WriteFile(promptFile, []byte(request.SystemPrompt), 0600), os.WriteFile(schemaFile, schema, 0600)); err != nil {
		return engine.Result{}, err
	}
	timeout := a.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args, err := arguments(request.Capability, a.Model, workDir, promptFile, schemaFile)
	if err != nil {
		return engine.Result{}, err
	}
	cmd := command(ctx, a.path, args...)
	cmd.Dir = workDir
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
	result, auditErr := readEvents(stdout, request.Capability)
	if auditErr != nil && !errors.Is(auditErr, errIncomplete) {
		cancel()
	}
	waitErr := cmd.Wait()
	result.Stderr = stderr.Bytes()
	if errors.Is(auditErr, errIncomplete) {
		return result, fmt.Errorf("incomplete Codex stream: %w", errors.Join(ctx.Err(), waitErr, auditErr))
	}
	if auditErr != nil {
		return result, auditErr
	}
	if waitErr != nil {
		return result, fmt.Errorf("Codex process: %w", errors.Join(ctx.Err(), waitErr))
	}
	return result, nil
}

func arguments(capability engine.Capability, model, workDir, promptFile, schemaFile string) ([]string, error) {
	// A JSON string is also a valid TOML string.
	prompt, err := json.Marshal(promptFile)
	if err != nil {
		return nil, err
	}
	args := []string{
		"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules", "--strict-config",
		"--sandbox", "read-only", "--cd", workDir, "--output-schema", schemaFile,
	}
	for _, feature := range disabled {
		args = append(args, "--disable", feature)
	}
	search := `web_search="disabled"`
	if capability == engine.WebRead {
		search = `web_search="live"`
	}
	for _, setting := range append(slices.Clone(settings), search, "model_instructions_file="+string(prompt)) {
		args = append(args, "--config", setting)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return append(args, "-"), nil // the input arrives on stdin
}

// findBinary returns the native executable. The npm package installs a script
// in front of it, and stopping that script would leave Codex running.
func findBinary(override string) (string, error) {
	name := "codex"
	if override != "" {
		if !filepath.IsAbs(override) {
			return "", fmt.Errorf("use an absolute path to the native Codex executable")
		}
		name = override
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("Codex executable unavailable: %w", err)
	}
	if path, err = filepath.Abs(path); err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	extension := strings.ToLower(filepath.Ext(path))
	if runtime.GOOS == "windows" && extension == ".exe" || runtime.GOOS != "windows" && extension != ".js" {
		return path, nil
	}
	executable, module := "codex", filepath.Dir(filepath.Dir(path)) // <module>/bin/codex.js
	if runtime.GOOS == "windows" {
		executable, module = "codex.exe", filepath.Join(filepath.Dir(path), "node_modules", "@openai", "codex")
	}
	for _, packages := range []string{filepath.Join(module, "node_modules", "@openai"), filepath.Dir(module)} {
		found, err := filepath.Glob(filepath.Join(packages, "codex-*", "vendor", "*", "bin", executable))
		if err != nil {
			return "", err
		}
		if len(found) == 1 {
			return found[0], nil
		}
	}
	return "", fmt.Errorf("cannot find the native Codex executable behind %s; pass its absolute path with --codex-bin", path)
}

func command(ctx context.Context, binary string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = []string{}
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(name) {
		case "HOME", "USERPROFILE", "USERNAME", "USER", "LOGNAME", "PATH", "PATHEXT", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "CODEX_HOME":
			cmd.Env = append(cmd.Env, pair)
		}
	}
	return cmd
}
