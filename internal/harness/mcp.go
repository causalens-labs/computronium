package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	// SecretsCommand is whether Command runs through Request.MCPSecretsCommand, which reads the secret keys itself and
	// needs the caller's compc env (its token): codex then passes that too.
	SecretsCommand bool `json:"secrets_command,omitempty"`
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
	for i, server := range servers {
		servers[i] = withSecretsCommand(server, request.MCPSecretsCommand)
	}
	return servers, nil
}

// withSecretsCommand is the stdio server run through prefix, KEY,... and -- when prefix is set and the env lacks some of
// its secret keys, so only its process reads them; else it is server.
func withSecretsCommand(server MCPServer, prefix []string) MCPServer {
	var missing []string
	for _, key := range server.Secrets {
		if callerEnv(key) == "" {
			missing = append(missing, key)
		}
	}
	if len(prefix) == 0 || server.URL != "" || len(missing) == 0 {
		return server
	}
	server.Command = slices.Concat(prefix, []string{strings.Join(missing, ","), "--"}, server.Command)
	server.SecretsCommand = true
	return server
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

// mcpStdio and mcpRemote are a server as claude's --mcp-config and pi's registerMcpServer take it.
type mcpStdio struct {
	Type     string            `json:"type,omitempty"`
	Command  string            `json:"command"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	Exposure string            `json:"exposure,omitempty"`
}

type mcpRemote struct {
	Type     string            `json:"type"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers"`
	Exposure string            `json:"exposure,omitempty"`
}

// mcpRef is a secret header as ${KEY}, which claude and pi both expand.
func mcpRef(prefix, key string) string { return prefix + "${" + key + "}" }
