package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// codexDriver runs Codex: `codex exec --json`.
type codexDriver struct{ driverDefaults }

func (codexDriver) name() string { return modelproviders.HarnessCodex }

func (codexDriver) command(m Manager, session Session) []string {
	bin := m.Bins[session.Harness]
	argv := []string{bin, "exec"}
	if codexProfile(session) {
		argv = []string{bin, "--profile", "harness-" + session.ID, "exec"}
	}
	if session.HarnessSessionID != "" {
		argv = append(argv, "resume")
	}
	argv = append(argv, "--json", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--model", session.Model)
	// Checks and reporting a one-shot turn in a sandbox has no use for.
	argv = append(argv, "--config", "check_for_update_on_startup=false", "--config", "analytics.enabled=false", "--config", "feedback.enabled=false")
	// codex ignores OPENAI_BASE_URL in the env, so it goes by config like claude's ANTHROPIC_BASE_URL goes by env.
	if baseURL := session.env("OPENAI_BASE_URL"); baseURL != "" {
		argv = append(argv, "--config", "openai_base_url="+tomlString(baseURL))
	} else if strings.HasPrefix(session.env(codexAccessTokenKey), placeholderPrefix) {
		argv = append(argv, "--config", codexChatGPTProvider, "--config", "model_provider=\"chatgpt\"")
	}
	if session.Effort != "" {
		argv = append(argv, "--config", "model_reasoning_effort="+tomlString(session.Effort))
	}
	if session.Updates != nil {
		argv = append(argv, "--config", m.codexUpdatesHooks(session), "--dangerously-bypass-hook-trust")
	}
	for _, c := range codexMCPConfig(session) {
		argv = append(argv, "--config", c)
	}
	switch {
	case session.Lean:
		argv = append(argv, "--config", "model_instructions_file="+tomlString(m.promptPath(session.ID)))
		for _, c := range codexLeanConfig {
			argv = append(argv, "--config", c)
		}
		if session.NoTools {
			argv = append(argv, "--config", "features.shell_tool=false", "--config", "include_apply_patch_tool=false", "--config", "tools.view_image=false")
		}
	case session.SystemPrompt != "" && len(session.SystemPrompt) <= inlinePromptLimit:
		argv = append(argv, "--config", "developer_instructions="+tomlString(session.SystemPrompt))
	}
	argv = append(argv, "--")
	if session.HarnessSessionID != "" {
		argv = append(argv, session.HarnessSessionID)
	}
	return append(argv, "-")
}

// codexLeanConfig turns off codex's ambient context: AGENTS.md, bundled skills, the sandbox-permissions text, web search,
// and the apps and plugins it fetches at startup (about a second). Features go by config, which only warns on a name a later
// codex drops, where --disable fails the run.
var codexLeanConfig = []string{
	"project_doc_max_bytes=0", "skills.bundled.enabled=false", "include_permissions_instructions=false", `web_search="disabled"`,
	"features.apps=false", "features.plugins=false", "features.remote_plugin=false", "features.plugin_discovery_prefetch=false",
}

// codexDefaultLeanPrompt is a lean session's instructions file when it has no system prompt.
const codexDefaultLeanPrompt = "You are a helpful assistant."

// codexProfile is whether codex runs with the session's own profile, which holds a large prompt: unless lean, whose prompt is
// a file of its own.
func codexProfile(session Session) bool {
	return len(session.SystemPrompt) > inlinePromptLimit && !session.Lean
}

// prepare writes a lean prompt, or the session's profile holding a large prompt in CodexDir; MCP servers go in argv.
func (codexDriver) prepare(m Manager, session Session) error {
	if session.Lean {
		// A lean prompt replaces codex's own, so it goes by file, which codex refuses empty.
		if session.SystemPrompt == "" {
			session.SystemPrompt = codexDefaultLeanPrompt
		}
		if err := m.writePrompt(session); err != nil {
			return err
		}
	}
	if !codexProfile(session) {
		return nil
	}
	if m.CodexDir == "" {
		return errors.New("codex home is required for large system prompts")
	}
	if err := os.MkdirAll(m.CodexDir, 0o700); err != nil {
		return fmt.Errorf("create codex home: %w", err)
	}
	content := "developer_instructions = " + tomlString(session.SystemPrompt) + "\n"
	path := filepath.Join(m.CodexDir, "harness-"+session.ID+".config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil { // #nosec G703 -- session IDs are generated UUIDs.
		return fmt.Errorf("write codex profile: %w", err)
	}
	return nil
}

// tools are the built-in names as of the capability's pinned codex.
func (codexDriver) tools(session Session) []string {
	tools := []string{"shell", "apply_patch", "update_plan", "view_image"}
	if !session.Lean {
		tools = append(tools, "web_search")
	}
	return tools
}

// skillsDir: codex scans ~/.agents/skills, not CODEX_HOME.
func (codexDriver) skillsDir(_ Manager, home string) string {
	return filepath.Join(home, ".agents", "skills")
}

func (codexDriver) invocation(model modelproviders.Model) (modelproviders.Invocation, error) {
	return modelproviders.NativeInvocation(model)
}

func (codexDriver) hook() hookKind { return hookPostToolUse }

// codexUpdatesHooks is the --config value of the PostToolUse hook running updates-hook; additionalContextLimit=0 keeps
// codex from truncating it.
func (m Manager) codexUpdatesHooks(session Session) string {
	return fmt.Sprintf(`hooks.PostToolUse=[{matcher="*",hooks=[{type="command",command=%s,timeout=%d,additionalContextLimit=0}]}]`,
		tomlString(m.hookCommand(session)), int(hookTimeout.Seconds()))
}

const codexAccessTokenKey = "CODEX_ACCESS_TOKEN"

// codexChatGPTProvider sends CODEX_ACCESS_TOKEN as a plain bearer to ChatGPT's Codex backend, for when it holds a
// credential placeholder. codex takes the token for a workspace access token only by its "at-" prefix, else parses it as
// an agent identity JWT; a placeholder fails that, codex drops the error and falls back to api.openai.com with no key (401).
var codexChatGPTProvider = "model_providers.chatgpt={name=\"ChatGPT\", base_url=\"https://chatgpt.com/backend-api/codex\", env_key=" +
	tomlString(codexAccessTokenKey) + ", wire_api=\"responses\"}"

// codexMCPConfig is a --config value per server. codex starts stdio servers with a minimal env, so the secret keys set pass
// through env_vars by name (plus, for one run through MCPSecretsCommand, the env that command needs to read its keys itself), and its tools run without approval like every other.
func codexMCPConfig(session Session) []string {
	var configs []string
	for _, server := range session.MCPServers {
		if server.URL != "" {
			configs = append(configs, "mcp_servers."+server.Name+"={"+strings.Join(codexRemote(session, server), ", ")+"}")
			continue
		}
		fields := []string{"command=" + tomlString(server.Command[0]), "args=" + tomlArray(server.Command[1:])}
		if len(server.Env) > 0 {
			var env []string
			for _, k := range slices.Sorted(maps.Keys(server.Env)) {
				env = append(env, tomlString(k)+"="+tomlString(server.Env[k]))
			}
			fields = append(fields, "env={"+strings.Join(env, ", ")+"}")
		}
		keys := session.mcpSecrets(server)
		if server.SecretsCommand {
			keys = slices.Concat(keys, secretsCommandEnv())
		}
		if len(keys) > 0 {
			fields = append(fields, "env_vars="+tomlArray(keys))
		}
		fields = append(fields, `default_tools_approval_mode="approve"`)
		configs = append(configs, "mcp_servers."+server.Name+"={"+strings.Join(fields, ", ")+"}")
	}
	return configs
}

// codexRemote are a remote server's fields: a secret header goes by name as env_http_headers, or bearer_token_env_var for
// Authorization's Bearer, codex's only way to prefix one.
func codexRemote(session Session, server MCPServer) []string {
	fields := []string{"url=" + tomlString(server.URL)}
	var literal, secret []string
	for _, name := range slices.Sorted(maps.Keys(server.Headers)) {
		switch m := headerRef.FindStringSubmatch(server.Headers[name]); {
		case m == nil:
			literal = append(literal, tomlString(name)+"="+tomlString(server.Headers[name]))
		case session.env(m[2]) == "":
		case m[1] != "":
			fields = append(fields, "bearer_token_env_var="+tomlString(m[2]))
		default:
			secret = append(secret, tomlString(name)+"="+tomlString(m[2]))
		}
	}
	if len(literal) > 0 {
		fields = append(fields, "http_headers={"+strings.Join(literal, ", ")+"}")
	}
	if len(secret) > 0 {
		fields = append(fields, "env_http_headers={"+strings.Join(secret, ", ")+"}")
	}
	return append(fields, `default_tools_approval_mode="approve"`)
}

// tomlArray is a TOML array of strings.
func tomlArray(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, tomlString(v))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

type codexEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Message  string          `json:"message"`
	Item     json.RawMessage `json:"item"`
	Error    struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		InputTokens       int64 `json:"input_tokens"`
		CachedInputTokens int64 `json:"cached_input_tokens"`
		OutputTokens      int64 `json:"output_tokens"`
	} `json:"usage"`
}

type codexItem struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Text             string          `json:"text"`
	Command          string          `json:"command"`
	AggregatedOutput string          `json:"aggregated_output"`
	ExitCode         *int            `json:"exit_code"`
	Status           string          `json:"status"`
	Server           string          `json:"server"`
	Tool             string          `json:"tool"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Error            *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (codexDriver) parse(at time.Time, line []byte, p *parsed, t tools) { parseCodex(at, line, p, t) }

// parseCodex reads `codex exec --json` events.
func parseCodex(at time.Time, line []byte, p *parsed, t tools) {
	var event codexEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "thread.started":
		p.harnessSessionID = event.ThreadID
	case "item.started", "item.updated", "item.completed":
		var item codexItem
		if json.Unmarshal(event.Item, &item) != nil {
			return
		}
		codexItemEvent(at, event.Type == "item.completed", item, event.Item, p, t)
	case "turn.completed":
		p.completed, p.err = true, nil
		if event.Usage != nil {
			p.usage = &Usage{InputTokens: event.Usage.InputTokens, OutputTokens: event.Usage.OutputTokens, CostUSD: nil}
			// Codex reports only turn totals, so cached input (context re-read) is excluded from the growth: an estimate.
			p.context = event.Usage.InputTokens - event.Usage.CachedInputTokens + event.Usage.OutputTokens
			p.contextRelative = true
		}
	case "turn.failed":
		p.completed = true
		p.err = codexError(event.Error.Message)
	case "error":
		// Codex also reports recoverable errors (e.g. reconnects); only turn.failed fails the turn.
		if p.err == nil {
			p.err = codexError(event.Message)
		}
	}
}

func codexItemEvent(at time.Time, completed bool, item codexItem, raw json.RawMessage, p *parsed, t tools) {
	var ended time.Time
	if completed {
		ended = at
	}
	switch item.Type {
	case "agent_message":
		// An empty message, a turn that chose to say nothing, is no message to post.
		if completed && strings.TrimSpace(item.Text) != "" {
			p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: item.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
			p.result = item.Text
		}
	case "reasoning", "error", "todo_list", "user_message":
		// Reasoning and warnings are not part of the conversation; the user message is recorded from the request.
	case "command_execution":
		input, err := json.Marshal(map[string]string{"command": item.Command})
		if err != nil {
			return
		}
		failed := item.Status == "failed" || (item.ExitCode != nil && *item.ExitCode != 0)
		t.upsert(at, ToolCall{
			ID: item.ID, Name: "shell", Input: input, Output: item.AggregatedOutput, IsError: failed, EndedAt: ended,
		})
	case "mcp_tool_call":
		output := string(item.Result)
		if item.Error != nil {
			output = item.Error.Message
		}
		if output == "null" {
			output = ""
		}
		t.upsert(at, ToolCall{
			ID: item.ID, Name: item.Server + "." + item.Tool, Input: item.Arguments, Output: output,
			IsError: item.Status == "failed", EndedAt: ended,
		})
	default:
		// file_change, web_search and future tools keep the raw item as their input.
		t.upsert(at, ToolCall{
			ID: item.ID, Name: item.Type, Input: raw, Output: "", IsError: item.Status == "failed", EndedAt: ended,
		})
	}
}

// codexError unwraps codex's API errors, which embed the provider's JSON error as the message.
func codexError(message string) *Error {
	var api struct {
		Status int `json:"status"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(message), &api) == nil && api.Error.Message != "" {
		return &Error{Message: api.Error.Message, Retriable: retriable(api.Status, api.Error.Message)}
	}
	return &Error{Message: message, Retriable: retriable(0, message)}
}
