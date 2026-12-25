package claude

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/hhcarmenate/stet/internal/engine"
)

func TestLaunchArguments(t *testing.T) {
	for _, capability := range []engine.Capability{engine.NoTools, engine.WebRead} {
		args := arguments(engine.Invocation{Capability: capability}, "")
		for _, flag := range []string{"--restricted", "--safe-mode", "--strict-mcp-config", "--no-chrome", "--disable-slash-commands", "--no-session-persistence"} {
			if !slices.Contains(args, flag) {
				t.Fatalf("missing %s", flag)
			}
		}
		expected, allowed := "", "StructuredOutput"
		if capability == engine.WebRead {
			expected = "WebSearch,WebFetch"
			allowed += "," + expected
		}
		for flag, value := range map[string]string{"--tools": expected, "--allowedTools": allowed, "--permission-mode": "dontAsk", "--disallowedTools": "mcp__*", "--mcp-config": `{"mcpServers":{}}`} {
			at := slices.Index(args, flag)
			if at < 0 || at+1 == len(args) || args[at+1] != value {
				t.Fatalf("unexpected %s for %s", flag, capability)
			}
		}
	}
}

func TestAudit(t *testing.T) {
	offline := []string{"StructuredOutput"}
	web := append(slices.Clone(offline), "WebSearch", "WebFetch")
	success := `{"type":"result","subtype":"success","is_error":false,"session_id":"one","structured_output":{"ok":"yes"}}` + "\n"
	calls := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a","name":"WebSearch"},{"type":"tool_use","id":"b","name":"WebFetch"}]}}` + "\n"
	results := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a"},{"type":"tool_result","tool_use_id":"b"}]}}` + "\n"
	for _, test := range []struct {
		name       string
		role       string
		capability engine.Capability
		tools      []string
		mcp        string
		end        string
		wantError  bool
	}{
		{"offline", "", engine.NoTools, offline, "[]", success, false},
		{"research", "", engine.WebRead, web, "[]", calls + results + success, false},
		{"extra shell", "", engine.NoTools, append(slices.Clone(offline), "Bash"), "[]", success, true},
		{"extra subagent", "", engine.NoTools, append(slices.Clone(offline), "Agent"), "[]", success, true},
		{"external connector", "", engine.WebRead, web, `[{"name":"connector"}]`, success, true},
		{"writer web inventory", "", engine.NoTools, web, "[]", calls + success, true},
		{"writer web call", "", engine.NoTools, offline, "[]", calls + success, true},
		{"research missing web access", "", engine.WebRead, offline, "[]", success, true},
		{"research did not get web results", "", engine.WebRead, web, "[]", calls + success, true},
		{"research received a web error", "", engine.WebRead, web, "[]", calls + strings.Replace(results, `"tool_use_id":"b"`, `"tool_use_id":"b","is_error":true`, 1) + success, true},
		{"checker could not open any source", "checker", engine.WebRead, web, "[]", calls + strings.Replace(results, `"tool_use_id":"b"`, `"tool_use_id":"b","is_error":true`, 1) + success, false},
		{"checker did not try to open a source", "checker", engine.WebRead, web, "[]", success, true},
		{"provider failure", "", engine.NoTools, offline, "[]", `{"type":"result","subtype":"error","is_error":true}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tools, _ := json.Marshal(test.tools)
			init := `{"type":"system","subtype":"init","session_id":"one","permissionMode":"dontAsk","skills":[],"plugins":[],"mcp_servers":` + test.mcp + `,"tools":` + string(tools) + "}\n"
			result, err := readEvents(strings.NewReader(init+test.end), "one", test.role, test.capability)
			if (err != nil) != test.wantError || len(result.Trace) == 0 {
				t.Fatalf("result %+v, err %v", result, err)
			}
		})
	}
}
