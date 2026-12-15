package harness

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// opencodeDriver runs opencode: `opencode run --format json`. Its docs are in its repo (services/site/src/docs/content/).
type opencodeDriver struct{ driverDefaults }

func (opencodeDriver) name() string { return modelproviders.HarnessOpencode }

func (opencodeDriver) command(m Manager, session Session) []string {
	// --standalone runs a private server with our env and config; without it run attaches to a shared per-user one.
	argv := []string{m.Bins[session.Harness], "run", "--standalone", "--format", "json", "--thinking", "--auto", "--session", opencodeSessionID(session), "--model", session.Model}
	if session.Effort != "" {
		argv[len(argv)-1] += "#" + session.Effort
	}
	return argv
}

// opencodeSessionID is opencode's session for ours: --session opens it or creates it under that ID, which needs the ses prefix.
func opencodeSessionID(session Session) string {
	return cmp.Or(session.HarnessSessionID, "ses_"+session.ID)
}

// env turns off autoupdate; without the models.dev refresh opencode resolves models from the catalog bundled with it.
func (opencodeDriver) env(Session) []string {
	return []string{"OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_MODELS_FETCH=1"}
}

// sessionEnv is opencode's per-session config and database, and for a lean session no user or project config, context
// files or claude skills.
func (opencodeDriver) sessionEnv(m Manager, session Session) []string {
	dir := filepath.Dir(m.promptPath(session.ID))
	// A database per session, since concurrent first runs on a fresh shared one race on its migrations.
	// A fresh one imports a legacy auth.json into its credentials, so keys go by env, never opencode auth login.
	env := []string{"OPENCODE_CONFIG=" + filepath.Join(dir, "opencode.json"), "OPENCODE_DB=" + filepath.Join(dir, "opencode.db")}
	if session.Lean {
		env = append(env, "OPENCODE_CONFIG_DIR="+filepath.Join(dir, "opencode"), "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_CLAUDE_CODE=1")
	}
	return env
}

// prepare writes a lean prompt and the session's opencode.json, which holds everything else.
func (opencodeDriver) prepare(m Manager, session Session) error {
	if session.Lean {
		// A lean prompt replaces opencode's own, so it goes by file even when empty.
		if err := m.writePrompt(session); err != nil {
			return err
		}
	}
	return m.writeOpencodeConfig(session)
}

func (opencodeDriver) ownsConversationID() bool { return true }

// tools are the built-in names as of the capability's pinned opencode.
func (opencodeDriver) tools(session Session) []string {
	tools := []string{"shell", "read"}
	if !session.Lean {
		tools = append(tools, "write", "edit", "glob", "grep", "list", "patch", "todowrite", "webfetch", "task")
	}
	if !session.Lean || len(session.Skills) > 0 {
		tools = append(tools, "skill")
	}
	return tools
}

// capsOutput: opencode takes MaxTokens in the custom provider harness registers; a built-in model's limit is its own catalog's.
func (opencodeDriver) capsOutput(config *ModelConfig) bool {
	return config != nil && config.Provider != nil
}

// skillsDir: opencode scans ~/.agents/skills, so its sessions get exactly their skills there.
func (opencodeDriver) skillsDir(_ Manager, home string) string {
	return filepath.Join(home, ".agents", "skills")
}

func (opencodeDriver) invocation(model modelproviders.Model) (modelproviders.Invocation, error) {
	return modelproviders.ProviderInvocation(model)
}

func (opencodeDriver) hook() hookKind { return hookSteer }

// opencodeRule is an opencode permission rule.
type opencodeRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// writeOpencodeConfig writes the session's opencode.json (OPENCODE_CONFIG), layered over the user's and under the project's,
// every turn: rules that never ask, the system prompt by file, and the model's provider and the updates plugin when set.
func (m Manager) writeOpencodeConfig(session Session) error {
	prompt := m.promptPath(session.ID)
	dir := filepath.Dir(prompt)
	// No share links, and no extra model call to title each new session.
	agents := map[string]any{"title": map[string]bool{"disabled": true}}
	config := map[string]any{
		// No rule means ask, which --auto approves; the rule also overrides opencode's own asks and denials.
		"permissions": []opencodeRule{{Action: "*", Resource: "*", Effect: "allow"}},
		"share":       "disabled", "agents": agents,
	}
	switch {
	case session.Lean:
		// An agent replacing the prompt, whose denied tools are left out of the request; session skills by their link names.
		rules := []opencodeRule{{Action: "*", Resource: "*", Effect: "deny"}}
		if !session.NoTools {
			rules = append(rules, opencodeRule{Action: "shell", Resource: "*", Effect: "allow"}, opencodeRule{Action: "read", Resource: "*", Effect: "allow"},
				opencodeRule{Action: "external_directory", Resource: "*", Effect: "allow"})
		}
		for _, name := range skillNames(session) {
			rules = append(rules, opencodeRule{Action: "skill", Resource: name, Effect: "allow"})
		}
		for _, server := range session.MCPServers {
			rules = append(rules, opencodeRule{Action: server.Name + "_*", Resource: "*", Effect: "allow"})
		}
		agents["harness"] = map[string]any{"mode": "primary", "system": "{file:" + prompt + "}", "permissions": rules}
		config["default_agent"] = "harness"
		config["snapshots"], config["formatter"], config["lsp"], config["automations"] = false, false, false, false
		// The empty OPENCODE_CONFIG_DIR, in place of the user's.
		if err := os.MkdirAll(filepath.Join(dir, "opencode"), 0o750); err != nil {
			return fmt.Errorf("create opencode config dir: %w", err)
		}
	case session.SystemPrompt != "":
		if err := m.writePrompt(session); err != nil {
			return err
		}
		config["instructions"] = []string{prompt}
	}
	if len(session.MCPServers) > 0 {
		config["mcp"] = map[string]any{"servers": opencodeMCPServers(session)}
	}
	if session.provider() != nil {
		config["providers"] = opencodeProviders(session)
	}
	if session.Updates != nil {
		plugin, err := m.writeOpencodeUpdates(session)
		if err != nil {
			return err
		}
		config["plugins"] = []any{plugin}
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("encode opencode config: %w", err)
	}
	return wrap("write opencode config", os.WriteFile(filepath.Join(dir, "opencode.json"), data, 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

// opencodeMCPServers is opencode's config mcp.servers: direct tools like pi's, not Code Mode's. opencode starts local
// servers with its own env, which holds the secret keys; env values pass as is, like claude's. Remote servers skip
// opencode's own OAuth and take a secret header as {env:KEY}.
func opencodeMCPServers(session Session) map[string]any {
	servers := map[string]any{}
	for _, server := range session.MCPServers {
		if server.URL != "" {
			headers := session.mcpHeaders(server, func(v string) string { return v }, func(prefix, key string) string { return prefix + "{env:" + key + "}" })
			servers[server.Name] = map[string]any{"type": "remote", "url": server.URL, "headers": headers, "oauth": false, "codemode": false}
			continue
		}
		servers[server.Name] = map[string]any{"type": "local", "command": server.Command, "environment": server.Env, "codemode": false}
	}
	return servers
}

// opencodeProviders is the session's provider as opencode's providers config, with pi's default limits. Its $NAME api key
// and header values become opencode's {env:NAME}, and with an effort the model reasons, taking the effort as its one variant.
func opencodeProviders(session Session) map[string]any {
	provider := session.provider()
	settings := map[string]any{"baseURL": provider.BaseURL}
	if name, ok := strings.CutPrefix(provider.APIKey, "$"); ok {
		settings["apiKey"] = opencodeEnv(name)
	}
	if len(provider.Headers) > 0 {
		headers := map[string]string{}
		for header, value := range provider.Headers {
			if name, ok := strings.CutPrefix(value, "$"); ok {
				value = opencodeEnv(name)
			}
			headers[header] = value
		}
		settings["headers"] = headers
	}
	var compat struct {
		ThinkingFormat          string `json:"thinkingFormat"`
		SupportsReasoningEffort *bool  `json:"supportsReasoningEffort"`
	}
	_ = json.Unmarshal(provider.Compat, &compat) //nolint:errcheck // absent or foreign compat means pi's defaults.
	models := map[string]any{}
	reasoning := session.Effort != ""
	for _, pm := range provider.Models {
		config := map[string]any{
			"modelID": pm.ID, "name": pm.ID,
			"capabilities": map[string]any{"tools": true, "input": []string{"text"}, "output": []string{"text"}, "reasoning": map[string]any{"supported": reasoning}},
			"limit":        map[string]int64{"context": cmp.Or(pm.ContextWindow, defaultContextWindow), "output": cmp.Or(session.MaxTokens, pm.MaxTokens, defaultMaxTokens)},
		}
		if reasoning {
			config["variants"] = []map[string]any{opencodeVariant(session.Effort, compat.ThinkingFormat == "qwen-chat-template", compat.SupportsReasoningEffort == nil || *compat.SupportsReasoningEffort)}
		}
		models[pm.ID] = config
	}
	return map[string]any{provider.Name: map[string]any{
		"name": provider.Name, "package": "@opencode/ai/providers/openai-compatible", "settings": settings, "models": models,
	}}
}

// opencodeEnv is opencode's reference to env var name.
func opencodeEnv(name string) string { return "{env:" + name + "}" }

// opencodeVariant spells an effort as pi's openai-completions does: off sends no reasoning_effort, and a qwen chat template
// switches thinking by enable_thinking instead.
func opencodeVariant(effort string, qwen, reasoningEffort bool) map[string]any {
	variant := map[string]any{"id": effort}
	switch {
	case qwen:
		variant["body"] = map[string]any{"chat_template_kwargs": map[string]bool{"enable_thinking": effort != "off", "preserve_thinking": true}}
	case effort != "off" && reasoningEffort:
		variant["settings"] = map[string]string{"reasoningEffort": effort}
	}
	return variant
}

// opencodeUpdatesPlugin steers updates-hook's output in after each of the run's own top-level tool calls, not Code Mode's
// nested ones or a subagent's. opencode's stream does not show the steered message, so the hook's record is the only one.
const opencodeUpdatesPlugin = `// Generated by harness: lane updates at tool boundaries (harness run --updates).
import { execFile } from "node:child_process"
import { promisify } from "node:util"

const run = promisify(execFile)

export default {
  id: "harness-updates",
  async setup(ctx) {
    const { argv: [bin, ...args], session, timeout } = ctx.options
    await ctx.tool.hook("execute.after", async (event) => {
      if (event.codemode || event.sessionID !== session) return
      const out = await run(bin, args, { timeout }).then((r) => r.stdout.trim(), () => "")
      if (out) await ctx.session.prompt({ sessionID: session, text: out, delivery: "steer" }).catch(() => {})
    })
  },
}
`

// writeOpencodeUpdates writes the plugin dir opencode loads by config and returns its plugins entry.
func (m Manager) writeOpencodeUpdates(session Session) (map[string]any, error) {
	dir, err := filepath.Abs(filepath.Join(m.Store.sessionDir(session.ID), "opencode-updates"))
	if err == nil {
		err = os.MkdirAll(dir, 0o750)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "index.js"), []byte(opencodeUpdatesPlugin), 0o600) // #nosec G703 -- session IDs are generated UUIDs.
	}
	if err != nil {
		return nil, fmt.Errorf("write opencode updates plugin: %w", err)
	}
	options := map[string]any{"argv": m.hookArgv(session), "session": opencodeSessionID(session), "timeout": hookTimeout.Milliseconds()}
	return map[string]any{"package": dir, "options": options}, nil
}

type opencodeEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Part      struct {
		ID    string `json:"id"`
		Text  string `json:"text"`
		Tool  string `json:"tool"`
		State struct {
			Status string          `json:"status"`
			Input  json.RawMessage `json:"input"`
			Output string          `json:"output"`
			Error  string          `json:"error"`
		} `json:"state"`
		Reason string  `json:"reason"`
		Cost   float64 `json:"cost"`
		Tokens struct {
			Input     int64 `json:"input"`
			Output    int64 `json:"output"`
			Reasoning int64 `json:"reasoning"`
			Cache     struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	} `json:"part"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Status  int    `json:"status"`
	} `json:"error"`
}

// parse reads `opencode run --format json` events. With no result event, a turn ends with a step that called no tools,
// or an error before opencode exits 1; tool calls are reported only once finished.
func (opencodeDriver) parse(at time.Time, line []byte, p *parsed, t tools) {
	var event opencodeEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if event.SessionID != "" {
		p.harnessSessionID = event.SessionID
	}
	part := event.Part
	switch event.Type {
	case "step_start":
		p.result = ""
	case "text":
		if strings.TrimSpace(part.Text) != "" {
			p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: part.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
			// The result is the last step's text parts, joined like pi's.
			p.result = strings.TrimPrefix(p.result+"\n"+part.Text, "\n")
		}
	case "reasoning":
		// --thinking emits each reasoning block once finished.
		if strings.TrimSpace(part.Text) != "" {
			p.items = append(p.items, Item{Type: ItemThinking, At: at, Text: part.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
		}
	case "tool_use":
		output := part.State.Output
		if part.State.Status == "error" {
			output = part.State.Error
		}
		t.upsert(at, ToolCall{ID: part.ID, Name: part.Tool, Input: part.State.Input, Output: output, IsError: part.State.Status == "error", EndedAt: at})
	case "step_finish":
		tokens := part.Tokens
		if p.usage == nil {
			p.usage = &Usage{InputTokens: 0, OutputTokens: 0, CostUSD: new(float64)}
		}
		input := tokens.Input + tokens.Cache.Read + tokens.Cache.Write
		p.usage.InputTokens += input
		p.usage.OutputTokens += tokens.Output + tokens.Reasoning
		*p.usage.CostUSD += part.Cost
		// input excludes cached tokens; like claude's and pi's, the context counts the last step's output too.
		if input > 0 {
			p.context = input + tokens.Output
		}
		p.completed = part.Reason != "tool-calls"
	case "error":
		// opencode already retried a transient provider error (10 times, up to an hour when unreachable), so one reaching us is likely config.
		e := event.Error
		p.completed = true
		p.err = &Error{Message: e.Message, Retriable: !strings.HasPrefix(e.Type, "provider.") && retriable(e.Status, e.Message)}
	}
}
