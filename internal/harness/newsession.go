package harness

// SessionStart describes a new harness conversation as far as harness can tell: the prompt it passes and the tools the
// model gets. Hooks.NewSession gets it once, before the conversation's first items.
type SessionStart struct {
	Harness        string
	HarnessVersion string
	Model          string
	Effort         string
	Lean           bool
	// SystemPrompt is the session's own prompt; unless lean, claude, codex, pi and opencode put their built-in prompt ahead of it.
	SystemPrompt string
	// Skills are the skill names the session links; MCPServers the capability MCP servers it runs.
	Skills     []string
	MCPServers []string
	// Tools are the names of the model's tools: claude's own list from its init event, else what harness configures for the
	// harness (its built-in tools as of the capability's pinned version, MCP servers' tools as SERVER.*).
	Tools []string
}

// sessionStart is the session's SessionStart before the harness runs; claude's tools and version come from its init event,
// the other harnesses' version is not recorded.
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

// configuredTools are the tool names harness gives the model of a codex, pi or opencode session; nil for claude, which reports
// its own. Built-in names are those of the capabilities' pinned versions and may lag a harness update.
func configuredTools(session Session) []string {
	if session.NoTools {
		return []string{}
	}
	var tools []string
	switch session.Harness {
	case "codex":
		tools = []string{"shell", "apply_patch", "update_plan", "view_image"}
		if !session.Lean {
			tools = append(tools, "web_search")
		}
	case "pi":
		tools = []string{"bash", "read"}
		if !session.Lean {
			tools = append(tools, "edit", "write")
		}
	case "opencode":
		tools = []string{"shell", "read"}
		if !session.Lean {
			tools = append(tools, "write", "edit", "glob", "grep", "list", "patch", "todowrite", "webfetch", "task")
		}
		if !session.Lean || len(session.Skills) > 0 {
			tools = append(tools, "skill")
		}
	default:
		return nil
	}
	for _, s := range session.MCPServers {
		tools = append(tools, s.Name+".*")
	}
	return tools
}
