package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/hhcarmenate/stet/internal/engine"
)

const traceLimit = 8 << 20

var errIncomplete = errors.New("missing initialization or final result")

type capture struct{ bytes.Buffer }

func (out *capture) Write(p []byte) (int, error) {
	remaining := max(0, traceLimit-out.Len())
	_, _ = out.Buffer.Write(p[:min(len(p), remaining)])
	return len(p), nil
}

type event struct {
	Type       string            `json:"type"`
	Subtype    string            `json:"subtype"`
	Error      *bool             `json:"is_error"`
	SessionID  string            `json:"session_id"`
	Mode       string            `json:"permissionMode"`
	Tools      []string          `json:"tools"`
	MCP        []json.RawMessage `json:"mcp_servers"`
	Skills     []string          `json:"skills"`
	Structured json.RawMessage   `json:"structured_output"`
	Plugins    []struct {
		Path   string `json:"path"`
		Source string `json:"source"`
	} `json:"plugins"`
	Message struct {
		Content []struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
			Error     bool   `json:"is_error"`
		} `json:"content"`
	} `json:"message"`
}

func allowedTool(name string, capability engine.Capability) bool {
	return name == "StructuredOutput" || (capability == engine.WebRead && slices.Contains(webTools, name))
}

func readEvents(input io.Reader, sessionID, role string, capability engine.Capability) (result engine.Result, err error) {
	var trace bytes.Buffer
	defer func() { result.Trace = trace.Bytes() }()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), traceLimit)
	initialized, completed := false, false
	calls := map[string]string{}
	succeeded, answered := map[string]bool{}, map[string]bool{}
	for scanner.Scan() {
		line := scanner.Bytes()
		if trace.Len()+len(line)+1 > traceLimit {
			return result, fmt.Errorf("Claude Code trace exceeded %d bytes", traceLimit)
		}
		trace.Write(line)
		trace.WriteByte('\n')
		var item event
		if err := json.Unmarshal(line, &item); err != nil {
			return result, fmt.Errorf("invalid Claude Code event: %w", err)
		}
		if item.SessionID != "" && item.SessionID != sessionID {
			return result, fmt.Errorf("unexpected Claude Code session ID")
		}
		if item.Type == "system" && item.Subtype == "init" {
			if initialized || item.SessionID != sessionID || item.Mode != "dontAsk" ||
				item.Tools == nil || item.MCP == nil || item.Plugins == nil || item.Skills == nil || len(item.Skills)+len(item.MCP) != 0 {
				return result, fmt.Errorf("unsafe or incomplete Claude Code initialization inventory")
			}
			for _, plugin := range item.Plugins {
				if plugin.Path != "builtin" || !strings.HasSuffix(plugin.Source, "@builtin") {
					return result, fmt.Errorf("Claude Code loaded an external plugin")
				}
			}
			for _, tool := range item.Tools {
				if !allowedTool(tool, capability) {
					return result, fmt.Errorf("Claude Code exposed a forbidden tool: %s", tool)
				}
			}
			expected := []string{"StructuredOutput"}
			if capability == engine.WebRead {
				expected = append(expected, webTools...)
			}
			for _, tool := range expected {
				if !slices.Contains(item.Tools, tool) {
					return result, fmt.Errorf("Claude Code did not expose required tool %s", tool)
				}
			}
			initialized = true
			result.SessionID = sessionID
		}
		if item.Type == "assistant" {
			if !initialized || completed {
				return result, fmt.Errorf("Claude Code produced an assistant event outside an initialized turn")
			}
			for _, block := range item.Message.Content {
				if block.Type == "tool_use" || block.Type == "server_tool_use" || block.Type == "mcp_tool_use" {
					if !allowedTool(block.Name, capability) {
						return result, fmt.Errorf("Claude Code attempted a forbidden tool: %s", block.Name)
					}
					if block.ID != "" {
						calls[block.ID] = block.Name
					}
				}
			}
		}
		if item.Type == "user" {
			for _, block := range item.Message.Content {
				if tool := calls[block.ToolUseID]; tool != "" && block.Type == "tool_result" {
					answered[tool] = true
					succeeded[tool] = succeeded[tool] || !block.Error
				}
			}
		}
		if item.Type == "result" {
			if item.Subtype != "success" || item.Error == nil || *item.Error {
				return result, fmt.Errorf("Claude Code returned a provider error (%s); see trace", item.Subtype)
			}
			if !initialized || completed || item.SessionID != sessionID || len(item.Structured) == 0 {
				return result, fmt.Errorf("invalid Claude Code structured result")
			}
			result.Output = item.Structured
			completed = true
		}
	}
	if err := scanner.Err(); err != nil {
		return result, fmt.Errorf("read Claude Code stream: %w", err)
	}
	if !initialized || !completed {
		return result, errIncomplete
	}
	if role == "checker" {
		// The checker may find every source unreachable, but it has to try.
		if !answered["WebFetch"] {
			return result, fmt.Errorf("source check never tried to open a page")
		}
	} else if capability == engine.WebRead {
		for _, tool := range webTools {
			if !succeeded[tool] {
				return result, fmt.Errorf("research session recorded no successful %s result", tool)
			}
		}
	}
	return result, nil
}
