package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// agyDriver runs Google's Antigravity CLI: `agy --print= --output-format stream-json`. Its docs are at
// antigravity.google/docs/cli/headless.
//
// agy reads its prompt, MCP servers and rules from ~/.gemini, which every session on the machine shares, so each session
// runs as a custom agent of its own (AgyDir/config/agents/harness-<id>.md): its body is the system prompt, and its
// frontmatter names its tools and MCP servers, inheriting none of the user's.
type agyDriver struct{ driverDefaults }

func (agyDriver) name() string { return modelproviders.HarnessAgy }

// env keeps agy's self-updater off.
func (agyDriver) env(Session) []string { return []string{"AGY_CLI_DISABLE_AUTO_UPDATE=1"} }

// command runs one turn of a print-mode session: the message arrives on stdin as one stream-json line (stdin), as plain
// text on stdin is not read. --print= takes no prompt of its own; --no-server runs a private language server, not one shared
// with other sessions that outlives the turn; a Gemini API key needs modelProvider, which --settings sets without saving it.
func (agyDriver) command(m Manager, session Session) []string {
	argv := []string{
		m.Bins[session.Harness], "--print=", "--output-format", "stream-json", "--input-format", "stream-json",
		"--no-server", "--disable-slash-commands", "--dangerously-skip-permissions",
		"--settings", `{"modelProvider":"gemini"}`, "--agent", agyAgentName(session), "--model", session.Model,
	}
	if session.Effort != "" {
		argv = append(argv, "--effort", session.Effort)
	}
	if session.HarnessSessionID != "" {
		argv = append(argv, "--conversation", session.HarnessSessionID)
	}
	if agyUpdates(session) {
		argv = append(argv, "--add-dir", m.agyUpdatesDir(session.ID))
	}
	return argv
}

// stdin is the message as agy's stream-json input: one user event, after which agy ends the turn at EOF.
func (agyDriver) stdin(message string) string {
	type block struct {
		Text string `json:"text"`
		Type string `json:"type"`
	}
	type content struct {
		Content []block `json:"content"`
	}
	line, _ := json.Marshal(struct { //nolint:errcheck,errchkjson // strings always encode.
		Event   string  `json:"event"`
		Message content `json:"message"`
	}{Event: "user", Message: content{Content: []block{{Text: message, Type: "text"}}}})
	return string(line) + "\n"
}

func (agyDriver) hook() hookKind { return hookPreInvocation }

// agyUpdates is whether the session runs updates-hook: agy runs no hooks for a lean session's agent (inheritCustomizations off).
func agyUpdates(session Session) bool { return session.Updates != nil && !session.Lean }

// agyUpdatesDir is a workspace dir of the session's own holding only its updates hook, as agy otherwise finds hooks in the
// user's workspace or in ~/.gemini, which every session shares.
func (m Manager) agyUpdatesDir(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "agy-updates")) //nolint:errcheck // as promptPath.
	return path
}

// writeAgyUpdates writes the hook running updates-hook before each model call. agy's stream shows the user message it injects
// as a step without text, which is not parsed, so the hook's record is the only one.
func (m Manager) writeAgyUpdates(session Session) error {
	hook := map[string]any{"type": "command", "command": m.hookCommand(session), "timeout": int(hookTimeout.Seconds())}
	data, err := json.Marshal(map[string]any{"harness-updates": map[string]any{"PreInvocation": []any{hook}}})
	if err != nil {
		return fmt.Errorf("encode agy updates hook: %w", err)
	}
	dir := filepath.Join(m.agyUpdatesDir(session.ID), ".agents")
	if err = os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create agy updates dir: %w", err)
	}
	return wrap("write agy updates hook", os.WriteFile(filepath.Join(dir, "hooks.json"), data, 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

// agyAgentName is the session's custom agent.
func agyAgentName(session Session) string { return "harness-" + session.ID }

// agyTools are the agent's tools as of the capability's pinned agy: what its default agent offers that a custom agent may
// name, less the browser tools, schedule, run_workflow, ask_question and update_steps. A custom agent naming none gets a small
// read-only set.
var agyTools = []string{
	"command_status", "define_subagent", "find_by_name", "grep_search", "invoke_subagent", "list_dir", "manage_subagents", "manage_task",
	"multi_replace_file_content", "notebook_edit", "read_url_content", "replace_file_content", "run_command", "search_web",
	"send_command_input", "send_message", "view_file", "wait", "write_to_file",
}

// tools are the session's agent's. agy's init event lists every tool it knows instead, so parse skips that list. A lean
// session has the shell and reading files; with NoTools agy still offers the model manage_task, which nothing turns off.
func (agyDriver) tools(session Session) []string {
	switch {
	case session.NoTools:
		return []string{}
	case session.Lean:
		return []string{"run_command", "view_file"}
	default:
		return agyTools
	}
}

// agyAgent is a custom agent file's frontmatter.
type agyAgent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	MainAgent   bool   `json:"mainAgent"`
	// Subagent is whether agy offers it as a subagent type, to every session on the machine.
	Subagent   bool `json:"subagent"`
	InheritMCP bool `json:"inheritMcp"`
	// InheritCustomizations is whether the model gets GEMINI.md and AGENTS.md files, and whether workspace hooks run.
	InheritCustomizations bool             `json:"inheritCustomizations"`
	Tools                 []string         `json:"tools"`
	MCPServers            []map[string]any `json:"mcpServers,omitempty"`
}

// prepare writes the session's custom agent and updates hook, every turn.
func (d agyDriver) prepare(m Manager, session Session) error {
	if m.AgyDir == "" {
		return errors.New("agy needs its config dir (~/.gemini)")
	}
	if agyUpdates(session) {
		if err := m.writeAgyUpdates(session); err != nil {
			return err
		}
	}
	agent := agyAgent{
		Name: agyAgentName(session), Description: "harness session " + session.ID, MainAgent: true, Subagent: false, InheritMCP: false,
		InheritCustomizations: !session.Lean, Tools: d.tools(session), MCPServers: agyMCPServers(session),
	}
	// YAML is a superset of JSON, so each field is written as a JSON value on a line of its own.
	var b strings.Builder
	b.WriteString("---\n")
	for _, field := range []struct {
		key   string
		value any
	}{{"name", agent.Name}, {"description", agent.Description}, {"mainAgent", agent.MainAgent}, {"subagent", agent.Subagent}, {"inheritMcp", agent.InheritMCP}, {"inheritCustomizations", agent.InheritCustomizations}, {"tools", agent.Tools}, {"mcpServers", agent.MCPServers}} {
		if field.key == "mcpServers" && len(agent.MCPServers) == 0 {
			continue
		}
		value, err := json.Marshal(field.value)
		if err != nil {
			return fmt.Errorf("encode agy agent: %w", err)
		}
		b.WriteString(field.key + ": " + string(value) + "\n")
	}
	b.WriteString("---\n")
	b.WriteString(session.SystemPrompt)
	b.WriteString("\n")
	dir := filepath.Join(m.AgyDir, "config", "agents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create agy agents dir: %w", err)
	}
	return wrap("write agy agent", os.WriteFile(filepath.Join(dir, agyAgentName(session)+".md"), []byte(b.String()), 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

// agyMCPServers are the agent's mcpServers. agy starts stdio servers with its own env, which holds the secret keys, and
// expands no ${NAME}, so env values pass as is; a remote server's secret header takes the key's value from the env, which
// in a sandbox is the credential placeholder the proxy swaps on its way out.
func agyMCPServers(session Session) []map[string]any {
	var servers []map[string]any
	for _, server := range session.MCPServers {
		if server.URL != "" {
			headers := session.mcpHeaders(server, func(v string) string { return v }, func(prefix, key string) string { return prefix + session.env(key) })
			servers = append(servers, map[string]any{"name": server.Name, "serverUrl": server.URL, "headers": headers})
			continue
		}
		entry := map[string]any{"name": server.Name, "command": server.Command[0], "args": server.Command[1:]}
		if len(server.Env) > 0 {
			entry["env"] = server.Env
		}
		servers = append(servers, entry)
	}
	return servers
}

// transcriptMissing checks agy's conversation database, a cheap file lookup.
func (agyDriver) transcriptMissing(m Manager, h sessionHead) bool {
	if m.AgyDir == "" || h.harnessSessionID == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(m.AgyDir, "antigravity-cli", "conversations", h.harnessSessionID+".db")) // #nosec G703 -- a stored conversation id.
	return err != nil
}

// skillsDir: agy scans ~/.gemini/config/skills.
func (agyDriver) skillsDir(m Manager, _ string) string {
	if m.AgyDir == "" {
		return ""
	}
	return filepath.Join(m.AgyDir, "config", "skills")
}

// invocation: agy takes a Gemini model by its own id, and the effort by --effort.
func (agyDriver) invocation(model modelproviders.Model) (modelproviders.Invocation, error) {
	return modelproviders.NativeInvocation(model)
}

type agyUsage struct {
	Input     int64 `json:"input_tokens"`
	Output    int64 `json:"output_tokens"`
	CacheRead int64 `json:"cache_read_tokens"`
}

type agyEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	StepUpdate     struct {
		ConversationID string    `json:"conversation_id"`
		StepIndex      int       `json:"step_index"`
		State          string    `json:"state"`
		StepType       string    `json:"step_type"`
		ToolName       string    `json:"tool_name"`
		TextDelta      string    `json:"text_delta"`
		Usage          *agyUsage `json:"usage"`
		ToolInfo       struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
			Output     string          `json:"output"`
			Error      struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"tool_info"`
		SubagentInfo json.RawMessage `json:"subagent_info"`
	} `json:"step_update"`
	Result struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Response       string `json:"response"`
		Error          string `json:"error"`
	} `json:"result"`
}

// parse reads agy's stream-json events: init, step_update per step as it runs (ACTIVE) and ends (DONE, or ERROR for a
// failed tool), and result. A response step streams its text as deltas, added as one item when the step is done; each model call's DONE step
// carries its usage. result's usage sums the whole conversation, so the turn's is the steps'. A subagent step is a tool call
// that is DONE once its subagents have started; their own steps, report and usage are not in the stream, and nor is an ERROR's message.
func (agyDriver) parse(at time.Time, line []byte, p *parsed, t tools) {
	var event agyEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Event {
	case "init":
		p.harnessSessionID = event.ConversationID
	case "step_update":
		step := event.StepUpdate
		if step.ConversationID != "" {
			p.harnessSessionID = step.ConversationID
		}
		switch step.StepType {
		case "agent_response":
			agyText(at, step.StepIndex, step.TextDelta, step.State, p)
		case "tool", "subagent":
			id := "step-" + strconv.Itoa(step.StepIndex)
			info := step.ToolInfo
			call := ToolCall{ID: id, Name: info.Name, Input: info.Parameters, Output: "", IsError: false, EndedAt: time.Time{}}
			if call.Name == "" {
				call.Name = step.ToolName
			}
			if step.StepType == "subagent" {
				call.Input = step.SubagentInfo
			}
			switch step.State {
			case "DONE":
				call.Output, call.EndedAt = info.Output, at
			case "ERROR":
				call.Output, call.IsError, call.EndedAt = info.Error.Message, true, at
			}
			t.upsert(at, call)
		}
		if u := step.Usage; u != nil && step.State == "DONE" {
			if p.usage == nil {
				p.usage = &Usage{InputTokens: 0, OutputTokens: 0, CostUSD: nil}
			}
			input := u.Input + u.CacheRead
			p.usage.InputTokens += input
			p.usage.OutputTokens += u.Output // includes thinking
			if input > 0 {
				p.context = input + u.Output
			}
		}
	case "result":
		r := event.Result
		p.completed = true
		if r.ConversationID != "" {
			p.harnessSessionID = r.ConversationID
		}
		if r.Status == "SUCCESS" {
			p.result = strings.TrimRight(r.Response, "\n")
			return
		}
		message := r.Error
		if message == "" {
			message = "agy turn ended " + strings.ToLower(r.Status)
		}
		p.err = &Error{Message: message, Retriable: retriable(agyStatus(message), message)}
	}
}

// agyAPIError is the Gemini API's HTTP status in agy's error message.
var agyAPIError = regexp.MustCompile(`\bError (\d{3}), Message:`)

// agyStatus is the HTTP status message names, 0 for none.
func agyStatus(message string) int {
	match := agyAPIError.FindStringSubmatch(message)
	if match == nil {
		return 0
	}
	status, _ := strconv.Atoi(match[1]) //nolint:errcheck // three digits always parse.
	return status
}

// agyText collects a response step's text deltas, and adds them as one assistant item once the step is done.
func agyText(at time.Time, step int, delta, state string, p *parsed) {
	if p.partial == nil {
		p.partial = map[int]string{}
	}
	text := p.partial[step] + delta
	if state != "DONE" {
		p.partial[step] = text
		return
	}
	delete(p.partial, step)
	if strings.TrimSpace(text) != "" {
		p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: strings.TrimRight(text, "\n"), Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
	}
}
