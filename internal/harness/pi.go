package harness

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// piDriver runs pi: `pi --mode json`. Its docs ship in its npm package (docs/).
type piDriver struct{ driverDefaults }

func (piDriver) name() string { return modelproviders.HarnessPi }

// command opens or creates pi's session under our ID every turn, so a retried first turn resumes what pi saved.
// --approve loads the project's own resources (skills, settings, .pi/mcp.json), which a headless run would otherwise skip.
// Lean drops --approve and every discovered resource, loading only the session's skills and MCP servers.
func (piDriver) command(m Manager, session Session) []string {
	argv := m.piArgv(m.Bins[session.Harness], session)
	// An explicit -e loads an extension even with --no-extensions.
	argv = append(argv, "-e", m.piScrubPath(session.ID))
	if session.provider() != nil {
		argv = append(argv, "-e", m.piProviderPath(session.ID))
	}
	if session.Updates != nil {
		argv = append(argv, "-e", m.piUpdatesPath(session.ID))
	}
	if len(session.MCPServers) > 0 {
		if session.Lean {
			// --no-extensions also drops pi's built-in MCP support, which connects the servers the extension registers.
			argv = append(argv, "-e", "builtin:mcp")
		}
		argv = append(argv, "-e", m.piMCPPath(session.ID))
	}
	if session.Effort != "" {
		argv = append(argv, "--thinking", session.Effort)
	}
	return argv
}

// piArgv is pi's argv for the session, without its effort.
func (m Manager) piArgv(bin string, session Session) []string {
	if session.Lean {
		// An MCP tool no --tools entry names is never declared to the model.
		tools := []string{"--tools", strings.Join(append([]string{"bash", "read"}, piMCPTools(session)...), ",")}
		if session.NoTools {
			tools = []string{"--no-tools"}
		}
		argv := append([]string{bin, "--mode", "json", "--session-id", session.ID, "--model", session.Model, "--system-prompt", m.promptPath(session.ID)},
			tools...)
		argv = append(argv, "--no-context-files", "--no-skills", "--no-extensions", "--no-prompt-templates", "--no-themes")
		for _, dir := range session.Skills {
			argv = append(argv, "--skill", dir)
		}
		return argv
	}
	argv := []string{bin, "--mode", "json", "--approve", "--session-id", session.ID, "--model", session.Model}
	if session.SystemPrompt != "" {
		argv = append(argv, "--append-system-prompt", m.promptPath(session.ID))
	}
	return argv
}

// env turns off pi's version check and telemetry.
func (piDriver) env(Session) []string { return []string{"PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0"} }

// prepare writes the extensions -e loads (the placeholder scrub, MCP servers, the model's provider, the updates hook) and
// the prompt.
func (piDriver) prepare(m Manager, session Session) error {
	if err := m.writePiScrub(session); err != nil {
		return err
	}
	if len(session.MCPServers) > 0 {
		if err := m.writePiMCP(session); err != nil {
			return err
		}
	}
	// Rewritten every turn, so a resumed session registers its model's provider again.
	if session.provider() != nil {
		if err := m.writePiProvider(session); err != nil {
			return err
		}
	}
	if session.Updates != nil {
		if err := m.writePiUpdates(session); err != nil {
			return err
		}
	}
	// pi reads a value naming an existing file as that file, so the prompt always goes by file; a lean one even when empty.
	if session.Lean || session.SystemPrompt != "" {
		return m.writePrompt(session)
	}
	return nil
}

func (piDriver) ownsConversationID() bool { return true }

// tools are the built-in names as of the capability's pinned pi.
func (piDriver) tools(session Session) []string {
	tools := []string{"bash", "read"}
	if !session.Lean {
		tools = append(tools, "edit", "write")
	}
	return tools
}

// capsOutput: pi takes MaxTokens in the custom provider harness registers; a built-in model's limit is pi's own catalog's.
func (piDriver) capsOutput(config *ModelConfig) bool { return config != nil && config.Provider != nil }

// skillsDir: pi scans ~/.agents/skills, so its sessions get exactly their skills there.
func (piDriver) skillsDir(_ Manager, home string) string {
	return filepath.Join(home, ".agents", "skills")
}

func (piDriver) invocation(model modelproviders.Model) (modelproviders.Invocation, error) {
	invocation, err := modelproviders.ProviderInvocation(model)
	if err == nil && invocation.Provider != nil {
		// A private endpoint's CA is in the system store, which node ignores without it.
		invocation.Env["NODE_USE_SYSTEM_CA"] = "1"
	}
	return invocation, err
}

func (piDriver) hook() hookKind { return hookSteer }

func (m Manager) piMCPPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "mcp.ts")) //nolint:errcheck // as promptPath.
	return path
}

// writePiMCP writes the extension pi loads with -e to register the session's MCP servers; rewritten every turn, as the env may differ.
func (m Manager) writePiMCP(session Session) error {
	var source strings.Builder
	source.WriteString("// Generated by harness: the session's MCP servers.\nexport default function (pi) {\n")
	for _, server := range session.MCPServers {
		// Direct, so the tools are declared to the model like claude's and codex's.
		var config []byte
		var err error
		if server.URL != "" {
			config, err = json.Marshal(mcpRemote{Type: "http", URL: server.URL, Headers: session.mcpHeaders(server, piLiteral, mcpRef), Exposure: "direct"})
		} else {
			config, err = json.Marshal(mcpStdio{
				Type: "", Command: server.Command[0], Args: server.Command[1:], Exposure: "direct",
				Env: session.mcpEnv(server, piLiteral),
			})
		}
		if err != nil {
			return fmt.Errorf("encode pi mcp server %s: %w", server.Name, err)
		}
		// mcpName leaves only letters, digits, _ and -, so a Go quote is a JS string.
		source.WriteString("  pi.registerMcpServer(" + strconv.Quote(server.Name) + ", " + string(config) + ");\n")
	}
	source.WriteString("}\n")
	return wrap("write pi mcp extension", os.WriteFile(m.piMCPPath(session.ID), []byte(source.String()), 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

// piLiteral escapes v from pi's config value expansion: $$ is a literal $, and a leading $! a literal ! rather than a command.
func piLiteral(v string) string {
	v = strings.ReplaceAll(v, "$", "$$")
	if strings.HasPrefix(v, "!") {
		v = "$" + v
	}
	return v
}

// piMCPTools are the --tools entries that declare each server's tools, named mcp__<server>__<tool> with - as _.
func piMCPTools(session Session) []string {
	var tools []string
	for _, server := range session.MCPServers {
		tools = append(tools, "mcp__"+strings.ReplaceAll(server.Name, "-", "_")+"__*")
	}
	return tools
}

func (m Manager) piScrubPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "pi-scrub.ts")) //nolint:errcheck // as promptPath.
	return path
}

// piScrubSource is the extension that keeps credential placeholders (smolvm's SMOL_PLACEHOLDER_<NAME>_<hex>, the guest's
// stand-in for a secret the host proxy swaps in on HTTPS) out of the model's context. A placeholder a tool printed (env,
// a config file) would otherwise reach the next model request's body, which the proxy refuses with a 403 as it only
// substitutes headers. tool_result replaces it in tool, MCP and file output before pi stores it, and
// before_provider_request in every request payload, which also cleans history a session stored before, on a resumed or
// retried turn, and session_before_compact in what compaction summarizes, as its request skips before_provider_request. Each becomes $VAR, VAR the env var holding it, so a command reusing it still gets the placeholder, else <credential:NAME>, NAME the placeholder's (ScrubPlaceholders). Signatures are
// left alone: a provider checks them against its own bytes.
const piScrubSource = `// Generated by harness: credential placeholders never reach the model.
const prefix = "SMOL_PLACEHOLDER_";
const known = Object.entries(process.env)
  .filter(([, v]) => typeof v === "string" && v.startsWith(prefix))
  .sort((a, b) => b[1].length - a[1].length);
const token = /SMOL_PLACEHOLDER_[A-Za-z0-9_]+/g;
const scrubText = (s) => {
  if (!s.includes(prefix)) return s;
  for (const [name, v] of known) s = s.split(v).join("$" + name);
  return s.replace(token, (t) => "<credential:" + (t.slice(prefix.length).replace(/_[0-9a-fA-F]+$/, "") || "unknown") + ">");
};
const plain = (v) => {
  const p = Object.getPrototypeOf(v);
  return p === Object.prototype || p === null;
};
// scrub returns v itself when it holds no placeholder, else a copy with them replaced.
const scrub = (v) => {
  if (typeof v === "string") return scrubText(v);
  if (Array.isArray(v)) {
    let out = v;
    v.forEach((x, i) => {
      const y = scrub(x);
      if (y !== x) {
        if (out === v) out = v.slice();
        out[i] = y;
      }
    });
    return out;
  }
  if (v && typeof v === "object" && plain(v)) {
    let out = v;
    for (const [k, x] of Object.entries(v)) {
      if (/signature$/i.test(k)) continue;
      const y = scrub(x);
      if (y !== x) {
        if (out === v) out = { ...v };
        out[k] = y;
      }
    }
    return out;
  }
  return v;
};
export default function (pi) {
  pi.on("tool_result", (event) => {
    const content = scrub(event.content), details = scrub(event.details), structuredContent = scrub(event.structuredContent);
    if (content === event.content && details === event.details && structuredContent === event.structuredContent) return undefined;
    return { content, details, structuredContent };
  });
  pi.on("before_provider_request", (event) => {
    const payload = scrub(event.payload);
    return payload === event.payload ? undefined : payload;
  });
  // Compaction's summary request skips before_provider_request; pi summarizes this same preparation object.
  pi.on("session_before_compact", (event) => {
    const p = event.preparation;
    for (const k of ["messagesToSummarize", "turnPrefixMessages", "previousSummary"]) {
      if (p && p[k] !== undefined) p[k] = scrub(p[k]);
    }
    return undefined;
  });
}
`

// writePiScrub writes the extension pi loads with -e to keep credential placeholders out of the model's context.
func (m Manager) writePiScrub(session Session) error {
	return wrap("write pi scrub extension", os.WriteFile(m.piScrubPath(session.ID), []byte(piScrubSource), 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

func (m Manager) piUpdatesPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "updates.ts")) //nolint:errcheck // as promptPath.
	return path
}

// writePiUpdates writes the extension pi loads with -e to steer updates-hook's output in after each top-level tool call.
// pi's own user message_end for the steer is not parsed, so the hook's record is the only one.
func (m Manager) writePiUpdates(session Session) error {
	argv, err := json.Marshal(m.hookArgv(session))
	if err != nil {
		return fmt.Errorf("encode pi updates hook: %w", err)
	}
	source := `// Generated by harness: lane updates at tool boundaries (harness run --updates).
const [bin, ...args] = ` + string(argv) + `;
export default function (pi) {
  pi.on("tool_execution_end", async (event) => {
    if (event.parentToolCallId) return;
    // pi.exec reports a signal-killed child as code 0, hence killed.
    const r = await pi.exec(bin, args, { timeout: ` + strconv.FormatInt(hookTimeout.Milliseconds(), 10) + ` });
    const out = r.stdout.trim();
    if (r.code === 0 && !r.killed && out) pi.sendUserMessage(out, { deliverAs: "steer" });
  });
}
`
	return wrap("write pi updates extension", os.WriteFile(m.piUpdatesPath(session.ID), []byte(source), 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

func (m Manager) piProviderPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "pi-provider.ts")) //nolint:errcheck // as promptPath.
	return path
}

// writePiProvider writes the extension pi loads with -e to register the session's provider, translated to pi's camel case.
// Unlike models.json, registerProvider neither defaults a model's fields nor gives it the provider's compat, so both are filled
// here with models.json's defaults. A model reasons when the turn has an effort, off included, which a qwen chat template
// sends as enable_thinking. apiKey and headers keep pi's $NAME interpolation, read from the env per request.
func (m Manager) writePiProvider(session Session) error {
	provider := session.provider()
	type model struct {
		ID            string          `json:"id"`
		Name          string          `json:"name"`
		Reasoning     bool            `json:"reasoning"`
		Input         []string        `json:"input"`
		Cost          map[string]int  `json:"cost"`
		ContextWindow int64           `json:"contextWindow"`
		MaxTokens     int64           `json:"maxTokens"`
		Compat        json.RawMessage `json:"compat,omitempty"`
	}
	config := struct {
		BaseURL string            `json:"baseUrl"`
		API     string            `json:"api"`
		APIKey  string            `json:"apiKey"`
		Compat  json.RawMessage   `json:"compat,omitempty"`
		Headers map[string]string `json:"headers,omitempty"`
		Models  []model           `json:"models"`
	}{BaseURL: provider.BaseURL, API: provider.API, APIKey: provider.APIKey, Compat: provider.Compat, Headers: provider.Headers, Models: nil}
	for _, pm := range provider.Models {
		config.Models = append(config.Models, model{
			ID: pm.ID, Name: pm.ID, Reasoning: session.Effort != "", Input: []string{"text"},
			Cost:          map[string]int{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
			ContextWindow: cmp.Or(pm.ContextWindow, defaultContextWindow), MaxTokens: cmp.Or(session.MaxTokens, pm.MaxTokens, defaultMaxTokens), Compat: provider.Compat,
		})
	}
	data, err := json.Marshal(config) // #nosec G117 -- apiKey is a $NAME reference, into a 0600 session file.
	if err != nil {
		return fmt.Errorf("encode pi provider: %w", err)
	}
	name, err := json.Marshal(provider.Name)
	if err != nil {
		return fmt.Errorf("encode pi provider name: %w", err)
	}
	source := "// Generated by harness: the session's pi provider.\nexport default function (pi) {\n  pi.registerProvider(" +
		string(name) + ", " + string(data) + ");\n}\n"
	return wrap("write pi provider extension", os.WriteFile(m.piProviderPath(session.ID), []byte(source), 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

type piEvent struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Aborted bool   `json:"aborted"`
	Success bool   `json:"success"`
	Message struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			Redacted  bool            `json:"redacted"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"content"`
		StopReason   string `json:"stopReason"`
		ErrorMessage string `json:"errorMessage"`
		Usage        struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
			Cost       struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	} `json:"message"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Result     struct {
		Content json.RawMessage `json:"content"`
	} `json:"result"`
	IsError bool `json:"isError"`
}

// parse reads `pi --mode json` events; pi exits 0 on API errors, so a failed turn is the last assistant message's stopReason.
func (piDriver) parse(at time.Time, line []byte, p *parsed, t tools) {
	var event piEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "session":
		p.harnessSessionID = event.ID
	case "message_end":
		if event.Message.Role != "assistant" {
			return
		}
		m := event.Message
		var texts []string
		for _, c := range m.Content {
			switch {
			// A redacted block's thinking is pi's placeholder, not the model's.
			case c.Type == "thinking" && !c.Redacted && strings.TrimSpace(c.Thinking) != "":
				p.items = append(p.items, Item{Type: ItemThinking, At: at, Text: c.Thinking, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
			case c.Type == "text" && strings.TrimSpace(c.Text) != "":
				p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: c.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
				texts = append(texts, c.Text)
			case c.Type == "toolCall":
				t.upsert(at, ToolCall{ID: c.ID, Name: c.Name, Input: c.Arguments, Output: "", IsError: false, EndedAt: time.Time{}})
			}
		}
		if len(texts) > 0 {
			p.result = strings.Join(texts, "\n")
		}
		if p.usage == nil {
			p.usage = &Usage{InputTokens: 0, OutputTokens: 0, CostUSD: new(float64)}
		}
		p.usage.InputTokens += m.Usage.Input + m.Usage.CacheRead + m.Usage.CacheWrite
		p.usage.OutputTokens += m.Usage.Output
		if total := m.Usage.Input + m.Usage.CacheRead + m.Usage.CacheWrite + m.Usage.Output; total > 0 {
			p.context = total
		}
		*p.usage.CostUSD += m.Usage.Cost.Total
		// A later message, e.g. after pi's own retry, supersedes an earlier error.
		p.err = nil
		if m.StopReason == "error" {
			p.err = piError(m.ErrorMessage)
		}
	case "tool_execution_end":
		t.finish(at, event.ToolCallID, blockText(event.Result.Content), event.IsError)
	case "auto_retry_end":
		// pi already backed off on a transient error (3 retries, settings.json retry.*); one outlasting them is likely config.
		if !event.Success && p.err != nil {
			p.err.Retriable = false
		}
	case "agent_settled":
		p.completed = true
		if event.Aborted && p.err == nil {
			p.err = &Error{Message: "pi aborted the turn", Retriable: true}
		}
	}
}

// piError unwraps pi's provider errors, whose message may itself be the provider's JSON error.
func piError(message string) *Error {
	var api struct {
		Error struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(message), &api) != nil || api.Error.Message == "" {
		return &Error{Message: message, Retriable: retriable(0, message)}
	}
	status, msg := api.Error.Code, api.Error.Message
	if json.Unmarshal([]byte(msg), &api) == nil && api.Error.Message != "" {
		msg = api.Error.Message
	}
	return &Error{Message: msg, Retriable: retriable(status, msg)}
}
