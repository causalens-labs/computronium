// Package trace is the shape of an agent's trace element: one message, tool call record, usage or error a harness produced,
// as harness stores it. It is a leaf with no domain dependencies.
//
// The shape is loose by design: consumers read the fields they know and ignore the rest, and a store validates only the
// envelope (Validate). Schema documents the shape without being enforced strictly.
package trace

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Element types. Only Type is required of an element; fields a type does not use are absent.
const (
	TypeUser      = "user_message"
	TypeAssistant = "assistant_message"
	// TypeThinking is the model's readable reasoning before its answer, when the harness gets it in plaintext.
	TypeThinking = "thinking"
	TypeTool     = "tool_call"
	TypeSystem   = "system_message"
	TypeUsage    = "usage"
	TypeError    = "error"
)

// Element is one trace element. A tool call is two append-only records with the same Tool.ID: one when it starts (name, input)
// and one when its result arrives (output, is_error, ended_at); a consumer merges them by id.
type Element struct {
	Type string `json:"type"`
	// At is when the element first appeared in the harness output (or the turn started, for the user message).
	At    time.Time `json:"at,omitzero"`
	Text  string    `json:"text,omitempty"`
	Tool  *ToolCall `json:"tool,omitempty"`
	Usage *Usage    `json:"usage,omitempty"`
	Error *Error    `json:"error,omitempty"`
	// Truncated maps a field Trim shortened ("text", "tool.output", "error.message") to its original size in bytes.
	Truncated map[string]int `json:"truncated,omitempty"`
	// Parent is the id of the tool call that spawned the subagent which produced the element, empty for the agent's own.
	Parent string `json:"parent,omitempty"`
}

// ToolCall is a tool invocation; Output stays empty until the tool finishes.
type ToolCall struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// Input is the call's arguments; Trim replaces an oversized one with a Truncation.
	Input   json.RawMessage `json:"input,omitempty"`
	Output  string          `json:"output,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
	EndedAt time.Time       `json:"ended_at,omitzero"`
}

// Usage is the token usage of a turn as reported by the harness.
type Usage struct {
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CostUSD      *float64 `json:"cost_usd,omitempty"`
}

// Error explains a failed turn; Retriable hints whether the same message may succeed later.
type Error struct {
	Message   string `json:"message"`
	Retriable bool   `json:"retriable"`
}

// Schema is the JSON Schema (draft 2020-12) documenting an element; unknown fields are allowed.
//
//go:embed element.schema.json
var Schema []byte

// MaxElementBytes is the hard cap of one element's JSON, which Marshal trims to: under compc's 256 KiB, leaving room for jsonb's spaces.
const MaxElementBytes = 240 << 10

// MaxToolBytes is the lower cap Marshal trims a tool call to, as the model reads its input and output in full.
const MaxToolBytes = 64 << 10

// Validate checks an element's envelope: a JSON object of at most MaxElementBytes with a non-empty string `type`.
func Validate(raw []byte) error {
	if len(raw) > MaxElementBytes {
		return fmt.Errorf("a trace element is at most %d bytes", MaxElementBytes)
	}
	var env struct {
		Type any `json:"type"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return errors.New("a trace element is a JSON object")
	}
	if s, ok := env.Type.(string); !ok || s == "" {
		return errors.New("a trace element has a string type")
	}
	return nil
}
