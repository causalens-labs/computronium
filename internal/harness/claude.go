package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// claudeDriver runs Claude Code: `claude -p --output-format stream-json`.
type claudeDriver struct{ driverDefaults }

func (claudeDriver) name() string { return modelproviders.HarnessClaude }

func (claudeDriver) command(m Manager, session Session) []string {
	settings := `{"sandbox":{"enabled":false}}`
	if session.Lean {
		// Without the commit and PR attribution text claude otherwise adds to its prompt.
		settings = `{"sandbox":{"enabled":false},"attribution":{"commit":"","pr":""}}`
	}
	if session.Updates != nil {
		settings = strings.TrimSuffix(settings, "}") + `,"hooks":` + m.claudeUpdatesHooks(session) + "}"
	}
	argv := []string{
		m.Bins[session.Harness], "-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions",
		"--settings", settings, "--model", session.Model,
	}
	if session.Effort != "" {
		argv = append(argv, "--effort", session.Effort)
	}
	switch {
	case session.Lean:
		// Only the user's own settings and skills, where the session's skills are linked; bundled skills are off by env.
		argv = append(argv, "--system-prompt-file", m.promptPath(session.ID), "--setting-sources", "user", "--tools="+claudeLeanTools(session))
	case len(session.SystemPrompt) > inlinePromptLimit:
		argv = append(argv, "--append-system-prompt-file", m.promptPath(session.ID))
	case session.SystemPrompt != "":
		argv = append(argv, "--append-system-prompt", session.SystemPrompt)
	}
	if !session.Lean {
		argv = append(argv, "--disallowedTools="+claudeWaitTools)
	}
	if len(session.MCPServers) > 0 {
		// The = form, as --mcp-config takes several values.
		argv = append(argv, "--mcp-config="+m.claudeMCPPath(session.ID))
	}
	if session.Lean {
		argv = append(argv, "--strict-mcp-config")
	}
	switch {
	case session.HarnessSessionID != "":
		argv = append(argv, "--resume", session.HarnessSessionID)
	case m.claudeConversationExists(session.Cwd, session.ID):
		// A first turn that died after claude saved the conversation but before init reached us.
		argv = append(argv, "--resume", session.ID)
	default:
		argv = append(argv, "--session-id", session.ID)
	}
	return argv
}

// claudeWaitTools keep a run alive and idle until they fire: claude -p waits for them as background work, and no tool
// call means no updates hook, so posts queue unseen behind it until a cancel drops them. compc reminders wake a lane
// with a new run instead.
const claudeWaitTools = "ScheduleWakeup,CronCreate,CronDelete,CronList"

// claudeLeanTools are a shell and file reading, plus the Skill tool when the session has skills, or none with NoTools.
func claudeLeanTools(session Session) string {
	if session.NoTools {
		return ""
	}
	if len(session.Skills) > 0 {
		return "Bash,Read,Skill"
	}
	return "Bash,Read"
}

// env turns off nonessential traffic, and for a lean session bundled skills. claude -p stops background subagents still
// running 10 minutes after the main agent's last turn; an hour lets a long subagent finish, under the turn's own inactivity
// and runtime limits. Subagents start no subagents of their own.
func (claudeDriver) env(session Session) []string {
	env := []string{
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=3600000",
		"CLAUDE_CODE_MAX_SUBAGENT_SPAWN_DEPTH=1",
	}
	if session.Lean {
		env = append(env, "CLAUDE_CODE_DISABLE_BUNDLED_SKILLS=1", "CLAUDE_CODE_DISABLE_CLAUDE_API_SKILL=1")
	}
	return env
}

// sessionEnv caps the output tokens, over the caller's own cap.
func (claudeDriver) sessionEnv(_ Manager, session Session) []string {
	if session.MaxTokens > 0 {
		return []string{"CLAUDE_CODE_MAX_OUTPUT_TOKENS=" + strconv.FormatInt(session.MaxTokens, 10)}
	}
	return nil
}

// prepare writes the --mcp-config file and a prompt that goes by file: a lean one, or one too long for argv.
func (claudeDriver) prepare(m Manager, session Session) error {
	if len(session.MCPServers) > 0 {
		if err := m.writeClaudeMCP(session); err != nil {
			return err
		}
	}
	if session.Lean || len(session.SystemPrompt) > inlinePromptLimit {
		return m.writePrompt(session)
	}
	return nil
}

func (claudeDriver) ownsConversationID() bool { return true }

// reportsInit: claude names its tools at its init event, so tools is nil.
func (claudeDriver) reportsInit() bool { return true }

// capsOutput: claude takes MaxTokens by env for any model.
func (claudeDriver) capsOutput(*ModelConfig) bool { return true }

// transcriptMissing checks claude's saved transcript, a cheap file lookup.
func (claudeDriver) transcriptMissing(m Manager, h sessionHead) bool {
	if m.ClaudeDir == "" {
		return false
	}
	id := h.harnessSessionID
	if id == "" {
		id = h.id
	}
	_, err := os.Stat(m.claudeTranscriptPath(h.cwd, id)) // #nosec G703 -- id is a stored session id, cwd the session's.
	return err != nil
}

func (claudeDriver) skillsDir(m Manager, _ string) string {
	return filepath.Join(m.ClaudeDir, "skills")
}

func (claudeDriver) invocation(model modelproviders.Model) (modelproviders.Invocation, error) {
	return modelproviders.NativeInvocation(model)
}

func (claudeDriver) hook() hookKind { return hookPostToolUse }

// claudeConversationExists checks claude's transcript at claudeTranscriptPath.
func (m Manager) claudeConversationExists(cwd, id string) bool {
	if m.ClaudeDir == "" {
		return false
	}
	_, err := os.Stat(m.claudeTranscriptPath(cwd, id)) // #nosec G703 -- id is our UUID, cwd is the session's.
	return err == nil
}

// claudeTranscriptPath is <config dir>/projects/<cwd, non-alphanumerics as '-'>/<id>.jsonl.
func (m Manager) claudeTranscriptPath(cwd, id string) string {
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	project := strings.Map(func(r rune) rune {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return '-'
	}, cwd)
	return filepath.Join(m.ClaudeDir, "projects", project, id+".jsonl")
}

func (m Manager) claudeMCPPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "claude-mcp.json")) //nolint:errcheck // as promptPath.
	return path
}

// writeClaudeMCP writes the session's MCP servers as claude's --mcp-config file; rewritten every turn, as the env may differ.
func (m Manager) writeClaudeMCP(session Session) error {
	servers := map[string]any{}
	for _, server := range session.MCPServers {
		if server.URL != "" {
			servers[server.Name] = mcpRemote{Type: "http", URL: server.URL, Headers: session.mcpHeaders(server, func(v string) string { return v }, mcpRef), Exposure: ""}
			continue
		}
		servers[server.Name] = mcpStdio{
			Type: "stdio", Command: server.Command[0], Args: server.Command[1:], Exposure: "",
			Env: session.mcpEnv(server, func(v string) string { return v }),
		}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return fmt.Errorf("encode claude mcp config: %w", err)
	}
	return wrap("write claude mcp config", os.WriteFile(m.claudeMCPPath(session.ID), data, 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

// claudeUpdatesHooks is the settings hooks key running updates-hook after every tool call.
func (m Manager) claudeUpdatesHooks(session Session) string {
	// tomlString quotes it as JSON too.
	return fmt.Sprintf(`{"PostToolUse":[{"matcher":"*","hooks":[{"type":"command","command":%s,"timeout":%d}]}]}`,
		tomlString(m.hookCommand(session)), int(hookTimeout.Seconds()))
}

type claudeEvent struct {
	Type            string   `json:"type"`
	Subtype         string   `json:"subtype"`
	Tools           []string `json:"tools"`
	Version         string   `json:"claude_code_version"`
	SessionID       string   `json:"session_id"`
	ParentToolUseID string   `json:"parent_tool_use_id"`
	Message         struct {
		Content json.RawMessage `json:"content"`
		Usage   *claudeUsage    `json:"usage"`
	} `json:"message"`
	Result         string       `json:"result"`
	IsError        bool         `json:"is_error"`
	Errors         []string     `json:"errors"`
	APIErrorStatus *int         `json:"api_error_status"`
	TotalCostUSD   *float64     `json:"total_cost_usd"`
	Usage          *claudeUsage `json:"usage"`
}

type claudeUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
}

// parse reads `claude -p --output-format stream-json --verbose` events.
func (claudeDriver) parse(at time.Time, line []byte, p *parsed, t tools) {
	var event claudeEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if event.SessionID != "" {
		p.harnessSessionID = event.SessionID
	}
	// A subagent's messages carry the id of the Agent call that spawned it, which its items keep as their parent.
	subagent := event.ParentToolUseID
	if subagent != "" {
		defer markParent(p, len(p.items), subagent)
	}
	if event.Type == "system" && event.Subtype == "init" && p.init == nil {
		p.init = &harnessInit{Tools: event.Tools, Version: event.Version}
	}
	var blocks []contentBlock
	if event.Type == "assistant" || event.Type == "user" {
		// User content may be a plain string, which is the prompt we already recorded.
		if json.Unmarshal(event.Message.Content, &blocks) != nil {
			return
		}
	}
	switch event.Type {
	case "assistant":
		// The last model call's usage is the context the next call starts from; a subagent's is its own context.
		if u := event.Message.Usage; u != nil && subagent == "" {
			p.context = u.InputTokens + u.CacheCreationTokens + u.CacheReadTokens + u.OutputTokens
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: b.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
				}
			// Claude's thinking has had no text, so a thinking block with text is a mislabelled reply: post it.
			case "thinking":
				if strings.TrimSpace(b.Thinking) != "" {
					p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: b.Thinking, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
				}
			case "tool_use":
				t.upsert(at, ToolCall{ID: b.ID, Name: b.Name, Input: b.Input, Output: "", IsError: false, EndedAt: time.Time{}})
			}
		}
	case "user":
		for _, b := range blocks {
			if b.Type == "tool_result" {
				t.finish(at, b.ToolUseID, blockText(b.Content), b.IsError)
			}
		}
	case "result":
		p.completed = true
		p.result = event.Result
		if event.Usage != nil {
			u := event.Usage
			p.usage = &Usage{
				InputTokens:  u.InputTokens + u.CacheCreationTokens + u.CacheReadTokens,
				OutputTokens: u.OutputTokens, CostUSD: event.TotalCostUSD,
			}
		}
		if event.IsError {
			msg := strings.TrimSpace(strings.Join(append([]string{event.Result}, event.Errors...), "\n"))
			status := 0
			if event.APIErrorStatus != nil {
				status = *event.APIErrorStatus
			}
			p.err = &Error{Message: msg, Retriable: retriable(status, msg)}
		}
	}
}

// markParent sets parent on the items from index from on, the ones the current event added.
func markParent(p *parsed, from int, parent string) {
	for i := from; i < len(p.items); i++ {
		p.items[i].Parent = parent
	}
}
