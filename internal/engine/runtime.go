package engine

import (
	"context"
	"encoding/json"
)

type Capability string

const (
	NoTools Capability = "none"
	WebRead Capability = "web-read"
)

type Invocation struct {
	ID, Role, SystemPrompt string
	Capability             Capability
	Input, OutputSchema    json.RawMessage
}

type Result struct {
	SessionID string
	Output    json.RawMessage
	Trace     []byte
	Stderr    []byte
}

// Runtime must enforce the exact capability before sending input to an agent.
// Check must reject unsupported capabilities or unsafe runtime configurations.
// Invoke must start a fresh session and reject an unexpected tool inventory.
type Runtime interface {
	Name() string
	Check(context.Context, Capability) error
	Invoke(context.Context, Invocation) (Result, error)
}
