package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// MCPServer is a capability's stdio or remote MCP server (compcapi.ManifestMCP), or one --mcp-servers gives, as a session runs it.
type MCPServer struct {
	Name    string            `json:"name"`
	Command []string          `json:"command,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	// URL is a remote server's; its Headers are literals or name a secret key as ${KEY} or Bearer ${KEY}.
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// Secrets are its secret keys (a capability's); each turn passes those set in the env by name, never their values.
	Secrets []string `json:"secrets,omitempty"`
}

// envName is a key every harness can reference as ${NAME}.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// headerRef is a header value naming a secret key, after an optional Bearer, as compcapi.ManifestMCP's.
var headerRef = regexp.MustCompile(`^(Bearer )?\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)

// mcpName is name with every character but letters, digits, _ and - replaced by _, the names pi and codex accept.
func mcpName(name string) string {
	return strings.Map(func(r rune) rune {
		if r < 128 && (r == '_' || r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, name)
}

// capabilityMCPServers are the MCP servers each CapabilitiesDir/*/capability.json declares, in dir name order, each with
// its capability's secret keys. A server serverProblem rejects, or a malformed key, only warns.
func (m Manager) capabilityMCPServers() []MCPServer {
	var servers []MCPServer
	taken := map[string]bool{}
	for path, manifest := range m.manifests() {
		var secrets []string
		for _, key := range slices.Concat(manifest.Secrets...) {
			if !envName.MatchString(key) {
				m.Logger.Warn("skipping capability secret key", "manifest", path, "key", key)
				continue
			}
			if !slices.Contains(secrets, key) {
				secrets = append(secrets, key)
			}
		}
		for _, server := range manifest.MCPServers {
			server.Name, server.Secrets = mcpName(server.Name), secrets
			if err := serverProblem(server, taken); err != nil {
				m.Logger.Warn("skipping capability mcp server", "manifest", path, "error", err.Error())
				continue
			}
			servers = append(servers, server)
		}
	}
	return servers
}

// mcpServers are a new session's: the capabilities' with CapabilityMCP, then the request's own MCPServers, which must all be valid.
func (m Manager) mcpServers(request Request) ([]MCPServer, error) {
	var servers []MCPServer
	if request.CapabilityMCP {
		servers = m.capabilityMCPServers()
	}
	taken := map[string]bool{}
	for _, server := range servers {
		taken[server.Name] = true
	}
	for _, server := range request.MCPServers {
		server.Name = mcpName(server.Name)
		if err := serverProblem(server, taken); err != nil {
			return nil, fmt.Errorf("--mcp-servers: %w", err)
		}
		servers = append(servers, server)
	}
	return servers, nil
}

// CommandMCPServers runs cmd (harness run --mcp-servers) like an --updates command, in cwd, and decodes its stdout as []MCPServer.
func CommandMCPServers(ctx context.Context, cmd, cwd string) ([]MCPServer, error) {
	out, err := shell(ctx, cmd, cwd)
	if err != nil {
		return nil, fmt.Errorf("run --mcp-servers command: %w", err)
	}
	var servers []MCPServer
	if err = json.Unmarshal(out, &servers); err != nil {
		return nil, fmt.Errorf("decode --mcp-servers output: %w", err)
	}
	return servers, nil
}

// serverProblem is what keeps a server from running: no name, a remote one remoteProblem rejects, a stdio one without a
// command, a malformed secret key, or a name in taken, where it otherwise adds it.
func serverProblem(server MCPServer, taken map[string]bool) error {
	var err error
	switch {
	case server.Name == "":
		err = errors.New("mcp server has no name")
	case server.URL != "":
		err = remoteProblem(server, server.Secrets)
	case len(server.Command) == 0 || server.Command[0] == "":
		err = fmt.Errorf("mcp server %s has no command", server.Name)
	}
	switch {
	case err != nil:
	case slices.ContainsFunc(server.Secrets, func(key string) bool { return !envName.MatchString(key) }):
		err = fmt.Errorf("mcp server %s has a malformed secret key", server.Name)
	case taken[server.Name]:
		err = fmt.Errorf("another mcp server is named %s", server.Name)
	default:
		taken[server.Name] = true
	}
	return err
}

// remoteProblem is what keeps a remote server from running: no http(s) URL, a command, or a header every harness cannot
// write by name (a literal with $, { or }, a key not among secrets, or Bearer outside Authorization).
func remoteProblem(server MCPServer, secrets []string) error {
	if u, err := url.Parse(server.URL); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || len(server.Command) > 0 ||
		strings.ContainsAny(server.URL, "${}") {
		return fmt.Errorf("mcp server %s needs an http(s) url and no command", server.Name)
	}
	for name, value := range server.Headers {
		ref := headerRef.FindStringSubmatch(value)
		if !envName.MatchString(strings.ReplaceAll(name, "-", "_")) || ref == nil && strings.ContainsAny(value, "${}") ||
			ref != nil && (!slices.Contains(secrets, ref[2]) || ref[1] != "" && !strings.EqualFold(name, "Authorization")) {
			return fmt.Errorf("mcp server %s header %s is not a literal, ${KEY} or Bearer ${KEY} of a secrets key", server.Name, name)
		}
	}
	return nil
}

// mcpHeaders are the remote server's headers, each literal through literal and each secret through ref(prefix, key); one
// whose key the env lacks is left out.
func (s Session) mcpHeaders(server MCPServer, literal func(string) string, ref func(prefix, key string) string) map[string]string {
	headers := map[string]string{}
	for name, value := range server.Headers {
		switch m := headerRef.FindStringSubmatch(value); {
		case m == nil:
			headers[name] = literal(value)
		case s.env(m[2]) != "":
			headers[name] = ref(m[1], m[2])
		}
	}
	return headers
}

// mcpSecrets are the server's secret keys set in the env the harness inherits.
func (s Session) mcpSecrets(server MCPServer) []string {
	var keys []string
	for _, key := range server.Secrets {
		if s.env(key) != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// mcpEnv is the server's env for a harness that expands ${NAME}: its manifest env, each value through literal, and a
// ${KEY} reference per secret key set.
func (s Session) mcpEnv(server MCPServer, literal func(string) string) map[string]string {
	env := map[string]string{}
	for k, v := range server.Env {
		env[k] = literal(v)
	}
	for _, key := range s.mcpSecrets(server) {
		env[key] = "${" + key + "}"
	}
	return env
}

// mcpServersPath is where a session started with --capability-mcp keeps its servers, so every turn runs them as it started.
func (s Store) mcpServersPath(id string) string {
	return filepath.Join(s.sessionDir(id), "mcp-servers.json")
}

func (s Store) writeMCPServers(id string, servers []MCPServer) error {
	if len(servers) == 0 {
		return nil
	}
	data, err := json.Marshal(servers)
	if err != nil {
		return fmt.Errorf("encode session mcp servers: %w", err)
	}
	return wrap("write session mcp servers", os.WriteFile(s.mcpServersPath(id), data, 0o600))
}

func (s Store) readMCPServers(id string) ([]MCPServer, error) {
	data, err := os.ReadFile(s.mcpServersPath(id)) // #nosec G304 -- id is a parsed UUID.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read session %s mcp servers: %w", id, err)
	}
	var servers []MCPServer
	if err = json.Unmarshal(data, &servers); err != nil {
		return nil, fmt.Errorf("decode session %s mcp servers: %w", id, err)
	}
	return servers, nil
}

func (m Manager) claudeMCPPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "claude-mcp.json")) //nolint:errcheck // as promptPath.
	return path
}

func (m Manager) piMCPPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "mcp.ts")) //nolint:errcheck // as promptPath.
	return path
}

// writeMCP writes the session's MCP servers where its harness's argv names them: claude's --mcp-config file, or the
// extension pi loads with -e to register them; codex takes them in argv, opencode in its config. Rewritten every turn, as the env may differ.
func (m Manager) writeMCP(session Session) error {
	type stdio struct {
		Type     string            `json:"type,omitempty"`
		Command  string            `json:"command"`
		Args     []string          `json:"args"`
		Env      map[string]string `json:"env"`
		Exposure string            `json:"exposure,omitempty"`
	}
	type remote struct {
		Type     string            `json:"type"`
		URL      string            `json:"url"`
		Headers  map[string]string `json:"headers"`
		Exposure string            `json:"exposure,omitempty"`
	}
	// claude and pi both expand ${KEY} in headers.
	ref := func(prefix, key string) string { return prefix + "${" + key + "}" }
	switch session.Harness {
	case "claude":
		servers := map[string]any{}
		for _, server := range session.MCPServers {
			if server.URL != "" {
				servers[server.Name] = remote{Type: "http", URL: server.URL, Headers: session.mcpHeaders(server, func(v string) string { return v }, ref), Exposure: ""}
				continue
			}
			servers[server.Name] = stdio{
				Type: "stdio", Command: server.Command[0], Args: server.Command[1:], Exposure: "",
				Env: session.mcpEnv(server, func(v string) string { return v }),
			}
		}
		data, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return fmt.Errorf("encode claude mcp config: %w", err)
		}
		return wrap("write claude mcp config", os.WriteFile(m.claudeMCPPath(session.ID), data, 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
	case "pi":
		var source strings.Builder
		source.WriteString("// Generated by harness: the session's MCP servers.\nexport default function (pi) {\n")
		for _, server := range session.MCPServers {
			// Direct, so the tools are declared to the model like claude's and codex's.
			var config []byte
			var err error
			if server.URL != "" {
				config, err = json.Marshal(remote{Type: "http", URL: server.URL, Headers: session.mcpHeaders(server, piLiteral, ref), Exposure: "direct"})
			} else {
				config, err = json.Marshal(stdio{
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
	return nil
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

// codexMCPConfig is a --config value per server. codex starts stdio servers with a minimal env, so the secret keys set pass
// through env_vars by name, and its tools run without approval like every other.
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
		if keys := session.mcpSecrets(server); len(keys) > 0 {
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

// tomlArray is a TOML array of strings.
func tomlArray(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, tomlString(v))
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
