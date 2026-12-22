package harness

// SessionStart describes a new harness conversation as far as harness can tell: the prompt it passes and the tools the
// model gets. Hooks.NewSession gets it once, before the conversation's first items.
type SessionStart struct {
	Harness        string
	HarnessVersion string
	Model          string
	Effort         string
	Lean           bool
	// SystemPrompt is the session's own prompt; unless lean, claude, codex, pi, opencode and dsh put their built-in prompt ahead of it, and agy part of its own.
	SystemPrompt string
	// Skills are the skill names the session links; MCPServers the capability MCP servers it runs.
	Skills     []string
	MCPServers []string
	// Tools are the names of the model's tools: claude's own list from its init event, else what harness configures for the
	// harness (its built-in tools as of the capability's pinned version, MCP servers' tools as SERVER.*).
	Tools []string
}

// sessionStart is the session's SessionStart before the harness runs; a harness that reports an init event (driver.reportsInit)
// gives its tools and version there, the other harnesses' version is not recorded.
func sessionStart(session Session) SessionStart {
	var servers []string
	for _, s := range session.MCPServers {
		servers = append(servers, s.Name)
	}
	return SessionStart{
		Harness: session.Harness, HarnessVersion: "", Model: session.Model, Effort: session.Effort, Lean: session.Lean,
		SystemPrompt: session.SystemPrompt, Skills: skillNames(session), MCPServers: servers, Tools: configuredTools(session),
	}
}

// configuredTools are the tool names harness gives the model of a session whose harness does not report its own (nil for
// one that does), MCP servers' as SERVER.*. Built-in names are those of the capabilities' pinned versions and may lag a
// harness update.
func configuredTools(session Session) []string {
	if session.NoTools {
		return []string{}
	}
	tools := session.driver().tools(session)
	if tools == nil {
		return nil
	}
	for _, s := range session.MCPServers {
		tools = append(tools, s.Name+".*")
	}
	return tools
}
