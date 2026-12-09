// Package harness runs claude, codex, pi and opencode turns as foreground child processes and keeps their sessions on disk.
// pi's docs ship in its npm package (docs/), opencode's in its repo (services/site/src/docs/content/).
package harness

import (
	"errors"
	"time"

	"github.com/causalens-labs/computronium/internal/trace"
)

// Status is the state of a turn; a session reports its latest turn's status.
type Status string

// Turn and session statuses.
const (
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
	StatusTimedOut  Status = "timed_out"
)

// Harnesses names the supported harness CLIs.
var Harnesses = []string{"claude", "codex", "pi", "opencode", "test"}

// Errors the CLI maps to distinct exit codes.
var (
	ErrUnknownSession = errors.New("unknown session")
	ErrBusy           = errors.New("session has a running turn")
	ErrHarness        = errors.New("harness failure")
)

// Session is the normalized, harness-independent view of a conversation.
type Session struct {
	ID           string   `json:"id"`
	Harness      string   `json:"harness"`
	Model        string   `json:"model"`
	SystemPrompt string   `json:"system_prompt,omitempty"`
	Cwd          string   `json:"cwd"`
	Skills       []string `json:"skills,omitempty"`     // absolute Agent Skill dirs every turn gets
	Lean         bool     `json:"lean,omitempty"`       // minimal harness prompt, tools and ambient context (harness run --lean)
	Effort       string   `json:"effort,omitempty"`     // reasoning effort of its latest turn (harness run --effort)
	MaxTokens    int64    `json:"max_tokens,omitempty"` // output token cap of the current run (harness run --max-tokens), not stored
	NoTools      bool     `json:"-"`                    // a lean session without tools (harness run --no-tools), not stored
	// ModelConfig is the env and provider of the --models model the session runs, kept in its dir's model.json.
	ModelConfig *ModelConfig `json:"model_config,omitempty"`
	// MCPServers are the capability MCP servers every turn runs (harness run --capability-mcp), kept in its dir's mcp-servers.json.
	MCPServers []MCPServer `json:"mcp_servers,omitempty"`
	// Updates are the current run's (harness run --updates), kept in its dir's updates.json for the hooks.
	Updates *Updates `json:"-"`
	// Check is how the current run's --check ended; only the run's output has it, so the store needs no column for it.
	Check            *CheckResult `json:"check,omitempty"`
	Status           Status       `json:"status"`
	HarnessSessionID string       `json:"harness_session_id,omitempty"`
	CreatedAt        time.Time    `json:"created_at"`
	// PromptedAt is when its latest run's message was built, so the next run's prompt can show only what changed since.
	PromptedAt *time.Time `json:"prompted_at,omitempty"`
	Turns      []Turn     `json:"turns"`
	// Error is the latest turn's error, repeated here so callers need not inspect turns.
	Error *Error `json:"error,omitempty"`
}

// Turn is one user message and everything the harness did in response.
type Turn struct {
	InactivityLimit time.Duration `json:"inactivity_limit"`
	RuntimeLimit    time.Duration `json:"runtime_limit"`
	Status          Status        `json:"status"`
	StartedAt       time.Time     `json:"started_at"`
	EndedAt         *time.Time    `json:"ended_at,omitempty"`
	ExitCode        *int          `json:"exit_code,omitempty"`
	Items           []Item        `json:"items"`
	// Result is the final assistant text of the turn.
	Result string `json:"result,omitempty"`
	Usage  *Usage `json:"usage,omitempty"`
	// ContextTokens is the context window use after the turn, replaced each turn and never summed: reported for claude, pi and opencode,
	// an estimate for codex (previous turn's plus this turn's uncached input and output). Nil when unknown.
	ContextTokens *int64 `json:"context_tokens,omitempty"`
	Error         *Error `json:"error,omitempty"`
}

// What a turn produced is the trace package's shapes, which harness stores as they are.
type (
	// Item is a trace element of a turn, in harness order.
	Item = trace.Element
	// ToolCall is a tool invocation.
	ToolCall = trace.ToolCall
	// Usage is a turn's token usage.
	Usage = trace.Usage
	// Error explains a failed turn.
	Error = trace.Error
)

// Item types.
const (
	ItemUser      = trace.TypeUser
	ItemAssistant = trace.TypeAssistant
	ItemThinking  = trace.TypeThinking
	ItemTool      = trace.TypeTool
	ItemSystem    = trace.TypeSystem
)
