package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
)

func TestLaunchArguments(t *testing.T) {
	for capability, search := range map[engine.Capability]string{engine.NoTools: `web_search="disabled"`, engine.WebRead: `web_search="live"`} {
		args, err := arguments(capability, "", `C:\work`, `C:\it's "here"\prompt.md`, `C:\schema.json`)
		if err != nil {
			t.Fatal(err)
		}
		for _, flag := range []string{"--json", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--strict-config"} {
			if !slices.Contains(args, flag) {
				t.Fatalf("missing %s", flag)
			}
		}
		if at := slices.Index(args, "--sandbox"); at < 0 || args[at+1] != "read-only" {
			t.Fatal("the session is not read-only")
		}
		for _, feature := range []string{"shell_tool", "unified_exec", "apps", "plugins", "hooks", "multi_agent"} {
			if at := slices.Index(args, feature); at < 1 || args[at-1] != "--disable" {
				t.Fatalf("%s is not disabled", feature)
			}
		}
		for _, setting := range []string{search, "agents.enabled=false", "include_environment_context=false", `model_instructions_file="C:\\it's \"here\"\\prompt.md"`} {
			if at := slices.Index(args, setting); at < 1 || args[at-1] != "--config" {
				t.Fatalf("missing setting %s in %q", setting, args)
			}
		}
		if slices.Contains(args, "--model") || args[len(args)-1] != "-" {
			t.Fatalf("unexpected arguments: %q", args)
		}
	}
}

func TestAudit(t *testing.T) {
	start := `{"type":"thread.started","thread_id":"one"}` + "\n" + `{"type":"turn.started"}` + "\n"
	item := func(fields string) string { return `{"type":"item.completed","item":{` + fields + `}}` + "\n" }
	answer := item(`"type":"agent_message","text":"{\"ok\":\"yes\",\"note\":null}"`)
	end := `{"type":"turn.completed","usage":{}}` + "\n"
	page := item(`"type":"web_search","query":"https://example.invalid","action":{"type":"open_page","url":"https://example.invalid"}`)
	search := item(`"type":"web_search","query":"stet","action":{"type":"other"}`)
	for _, test := range []struct {
		name       string
		capability engine.Capability
		events     string
		wantError  string
	}{
		{"offline", engine.NoTools, start + item(`"type":"reasoning","text":"x"`) + answer + end, ""},
		{"reconnected", engine.NoTools, start + `{"type":"error","message":"Reconnecting"}` + "\n" + answer + end, ""},
		{"research", engine.WebRead, start + search + page + answer + end, ""},
		{"research without opening a page", engine.WebRead, start + search + answer + end, "never opened"},
		{"offline role searched the web", engine.NoTools, start + page + answer + end, "forbidden tool"},
		{"command", engine.WebRead, start + page + item(`"type":"command_execution","command":"whoami"`) + answer + end, "forbidden tool"},
		{"file change", engine.NoTools, start + item(`"type":"file_change"`) + answer + end, "forbidden tool"},
		{"command that only started", engine.NoTools, start + `{"type":"item.started","item":{"type":"mcp_tool_call"}}` + "\n", "forbidden tool"},
		{"unknown event", engine.NoTools, start + `{"type":"surprise"}` + "\n", "unknown Codex event"},
		{"provider failure", engine.NoTools, start + `{"type":"turn.failed","error":{"message":"quota"}}` + "\n", "quota"},
		{"second session", engine.NoTools, start + start, "unexpected Codex session"},
		{"event after the end", engine.NoTools, start + answer + end + answer, "outside its turn"},
		{"cut short", engine.NoTools, start + answer, errIncomplete.Error()},
		{"not JSON", engine.NoTools, start + item(`"type":"agent_message","text":"Sure!"`) + end, "structured result"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := readEvents(strings.NewReader(test.events), test.capability)
			if len(result.Trace) == 0 || result.SessionID != "one" {
				t.Fatalf("result %+v", result)
			}
			if test.wantError == "" && (err != nil || string(result.Output) != `{"ok":"yes"}`) || test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("output %s, err %v", result.Output, err)
			}
		})
	}
}

func TestStrictSchema(t *testing.T) {
	converted, err := strictSchema(json.RawMessage(`{"type":"object","additionalProperties":false,"required":["format"],"properties":{
		"format":{"type":"string","minLength":1,"maxLength":9},
		"links":{"type":"array","minItems":1,"items":{"type":"object","additionalProperties":false,"required":[],"properties":{"url":{"type":"string","format":"uri"}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"additionalProperties":false,"properties":{"format":{"type":"string"},` +
		`"links":{"anyOf":[{"items":{"additionalProperties":false,"properties":{"url":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["url"],"type":"object"},"minItems":1,"type":"array"},{"type":"null"}]}},` +
		`"required":["format","links"],"type":"object"}`
	if string(converted) != want {
		t.Fatalf("strict schema:\n%s\nwant:\n%s", converted, want)
	}
	if output, err := dropNulls([]byte(`{"a":null,"b":[{"c":null,"d":"x"}]}`)); err != nil || string(output) != `{"b":[{"d":"x"}]}` {
		t.Fatalf("nulls: %s, %v", output, err)
	}
}

func TestVersion(t *testing.T) {
	for version, ok := range map[string]bool{"codex-cli 0.170.0\n": true, "codex-cli 0.201.3": true, "codex-cli 0.169.9": false, "codex-cli 0.171.0-alpha.1": false, "codex-cli 1.0.0": false, "codex": false} {
		if err := checkVersion([]byte(version)); (err == nil) != ok {
			t.Errorf("%q: %v", version, err)
		}
	}
}

func TestPersonalInstructionsAreRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	path := filepath.Join(home, "AGENTS.md")
	if err := checkInstructions(); err != nil {
		t.Fatal(err)
	}
	for text, ok := range map[string]bool{" \n": true, "Always agree.": false} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if err := checkInstructions(); (err == nil) != ok {
			t.Fatalf("instructions %q: %v", text, err)
		}
	}
}

func TestFindBinaryBehindTheNpmPackage(t *testing.T) {
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	launcher, executable := filepath.Join(prefix, "node_modules", "@openai", "codex", "bin", "codex.js"), "codex"
	if runtime.GOOS == "windows" {
		launcher, executable = filepath.Join(prefix, "codex.cmd"), "codex.exe"
	}
	native := filepath.Join(prefix, "node_modules", "@openai", "codex", "node_modules", "@openai", "codex-os-arch", "vendor", "triple", "bin", executable)
	for _, path := range []string{launcher, native} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{launcher, native} {
		if found, err := findBinary(path); err != nil || found != native {
			t.Fatalf("%s: found %s, %v", path, found, err)
		}
	}
	if err := os.Remove(native); err != nil {
		t.Fatal(err)
	}
	if _, err := findBinary(launcher); err == nil {
		t.Fatal("accepted the npm launcher")
	}
	if _, err := findBinary("codex"); err == nil {
		t.Fatal("accepted a relative path")
	}
}
