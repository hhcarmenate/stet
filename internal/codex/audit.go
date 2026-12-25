package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/hhcarmenate/stet/internal/engine"
)

const traceLimit = 8 << 20

var errIncomplete = errors.New("missing session start or final result")

type capture struct{ bytes.Buffer }

func (out *capture) Write(p []byte) (int, error) {
	remaining := max(0, traceLimit-out.Len())
	_, _ = out.Buffer.Write(p[:min(len(p), remaining)])
	return len(p), nil
}

type event struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Item     struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		Action struct {
			Type string `json:"type"`
		} `json:"action"`
	} `json:"item"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

func readEvents(input io.Reader, capability engine.Capability) (result engine.Result, err error) {
	var trace bytes.Buffer
	defer func() { result.Trace = trace.Bytes() }()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), traceLimit)
	answer, opened, completed := "", false, false
	for scanner.Scan() {
		line := scanner.Bytes()
		if trace.Len()+len(line)+1 > traceLimit {
			return result, fmt.Errorf("Codex trace exceeded %d bytes", traceLimit)
		}
		trace.Write(line)
		trace.WriteByte('\n')
		var item event
		if err := json.Unmarshal(line, &item); err != nil {
			return result, fmt.Errorf("invalid Codex event: %w", err)
		}
		if item.Type == "thread.started" {
			if result.SessionID != "" || item.ThreadID == "" {
				return result, fmt.Errorf("unexpected Codex session")
			}
			result.SessionID = item.ThreadID
			continue
		}
		if result.SessionID == "" && item.Type != "error" || completed {
			return result, fmt.Errorf("Codex produced a %s event outside its turn", item.Type)
		}
		switch item.Type {
		case "turn.started", "error": // Codex also reports retries as errors
		case "turn.failed":
			return result, fmt.Errorf("Codex returned a provider error: %s", item.Error.Message)
		case "turn.completed":
			completed = true
		case "item.started", "item.updated", "item.completed":
			switch item.Item.Type {
			case "reasoning", "error":
			case "agent_message":
				if item.Type == "item.completed" {
					answer = item.Item.Text
				}
			case "web_search":
				if capability != engine.WebRead {
					return result, fmt.Errorf("Codex attempted a forbidden tool: web_search")
				}
				opened = opened || item.Type == "item.completed" && item.Item.Action.Type == "open_page"
			default:
				return result, fmt.Errorf("Codex attempted a forbidden tool: %s", item.Item.Type)
			}
		default:
			return result, fmt.Errorf("unknown Codex event %q", item.Type)
		}
	}
	if err := scanner.Err(); err != nil {
		return result, fmt.Errorf("read Codex stream: %w", err)
	}
	if !completed || answer == "" {
		return result, errIncomplete
	}
	if capability == engine.WebRead && !opened {
		return result, fmt.Errorf("the session never opened a web page")
	}
	result.Output, err = dropNulls([]byte(answer))
	return result, err
}
