package harness

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// ModelConfig is what a --models model gives a session besides its model and effort (modelproviders.Invocation), kept in
// its dir's model.json so every turn runs it as it started.
type ModelConfig struct {
	// Env is non-secret env each turn gets under the caller's.
	Env map[string]string `json:"env,omitempty"`
	// Provider is the OpenAI-compatible provider pi, opencode and dsh register each turn.
	Provider *modelproviders.CustomProvider `json:"provider,omitempty"`
}

// UseModels makes a new session's request run the model its Model names in the models file at path ({key:
// modelproviders.Model}), on its Harness, else the model's, else the provider's native one: the harness's driver gives its model,
// effort, env and provider. The model's effort param is the effort, so Effort must be unset. No key is checked: the caller's
// env configures the harness's auth, and a misconfigured one fails the turn with the harness's own auth error.
func UseModels(request Request, path string) (Request, error) {
	if request.Effort != "" {
		return request, errors.New("--effort cannot be combined with --models: the model's effort param is its effort")
	}
	models, err := ReadModels(path)
	if err != nil {
		return request, err
	}
	model, ok := models[request.Model]
	if !ok {
		return request, fmt.Errorf("--models %s has no model %q (has %s)", path, request.Model, strings.Join(slices.Sorted(maps.Keys(models)), ", "))
	}
	if request.Harness == "" {
		request.Harness = cmp.Or(model.Harness, modelproviders.NativeHarness(model.ModelProvider))
	}
	d, err := lookup(request.Harness)
	if err != nil {
		return request, err
	}
	invocation, err := d.invocation(model)
	if err != nil {
		return request, fmt.Errorf("--models %s model %s: %w", path, request.Model, err)
	}
	request.Model, request.Effort, request.ModelConfig = invocation.Model, invocation.Effort, nil
	if len(invocation.Env) > 0 || invocation.Provider != nil {
		request.ModelConfig = &ModelConfig{Env: invocation.Env, Provider: invocation.Provider}
	}
	return request, nil
}

// ReadModels reads the models file at path, {key: modelproviders.Model}.
func ReadModels(path string) (map[string]modelproviders.Model, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the caller's own models file.
	if err != nil {
		return nil, fmt.Errorf("read --models: %w", err)
	}
	var models map[string]modelproviders.Model
	if err = json.Unmarshal(data, &models); err != nil {
		return nil, fmt.Errorf("decode --models %s: %w", path, err)
	}
	return models, nil
}

// DecisionModel is the endpoint of the decision model key names in the models file at path, default its only one
// (modelproviders.ForDecision), its key read from the caller's env.
func DecisionModel(path, key string) (modelproviders.DecisionEndpoint, error) {
	return decisionModel(path, key, callerEnv)
}

func decisionModel(path, key string, getenv func(string) string) (modelproviders.DecisionEndpoint, error) {
	var none modelproviders.DecisionEndpoint
	if path == "" {
		return none, errors.New("no decision model: it is a key of --models, which is not set")
	}
	models, err := ReadModels(path)
	if err != nil {
		return none, err
	}
	if key == "" {
		decisions := slices.DeleteFunc(slices.Sorted(maps.Keys(models)), func(k string) bool { return !models[k].IsDecision() })
		switch len(decisions) {
		case 0:
			return none, fmt.Errorf("no decision model: --models %s has none", path)
		case 1:
			key = decisions[0]
		default:
			return none, fmt.Errorf("--models %s has decision models %s: name one as model", path, strings.Join(decisions, ", "))
		}
	}
	model, ok := models[key]
	if !ok {
		return none, fmt.Errorf("--models %s has no model %q (has %s)", path, key, strings.Join(slices.Sorted(maps.Keys(models)), ", "))
	}
	endpoint, err := modelproviders.ForDecision(model, getenv)
	if err != nil {
		return none, fmt.Errorf("--models %s model %s: %w", path, key, err)
	}
	return endpoint, nil
}

// callerEnv is name's value in the caller's env, as the harness CLIs read it.
func callerEnv(name string) string {
	v, _ := lookupCallerEnv(name)
	return v
}

// secretsCommandEnv are the caller's env keys an MCPSecretsCommand (compc secrets exec) needs beside codex's minimal
// env: compc's COMPC_* (its URL and token), its state dir and TLS roots. Sorted.
func secretsCommandEnv() []string {
	var names []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "COMPC_") || slices.Contains([]string{"XDG_STATE_HOME", "SSL_CERT_FILE", "SSL_CERT_DIR"}, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func lookupCallerEnv(name string) (string, bool) {
	for _, kv := range os.Environ() {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v, true
		}
	}
	return "", false
}

// sameJSON is whether a and b encode alike, as two sessions' stored model configs or MCP servers compare.
func sameJSON(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

// env is key's value in the env the harness inherits (see runHarness): the caller's, else the session's model's.
func (s Session) env(key string) string {
	if v, ok := lookupCallerEnv(key); ok {
		return v
	}
	if s.ModelConfig == nil {
		return ""
	}
	return s.ModelConfig.Env[key]
}

// env is the model's env, sorted, as K=V.
func (c *ModelConfig) env() []string {
	if c == nil {
		return nil
	}
	env := make([]string, 0, len(c.Env))
	for k, v := range c.Env {
		env = append(env, k+"="+v)
	}
	slices.Sort(env)
	return env
}

// modelPath is where a session started from --models keeps its ModelConfig.
func (s Store) modelPath(id string) string { return filepath.Join(s.sessionDir(id), "model.json") }

func (s Store) writeModel(id string, config *ModelConfig) error {
	if config == nil {
		return nil
	}
	data, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode session model: %w", err)
	}
	return wrap("write session model", os.WriteFile(s.modelPath(id), data, 0o600))
}

// readModel is the session's ModelConfig, nil when it has none.
func (s Store) readModel(id string) (*ModelConfig, error) {
	data, err := os.ReadFile(s.modelPath(id)) // #nosec G304 -- id is a parsed UUID.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // no model config is not an error.
	}
	if err != nil {
		return nil, fmt.Errorf("read session %s model: %w", id, err)
	}
	var config ModelConfig
	if err = json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("decode session %s model: %w", id, err)
	}
	return &config, nil
}

// provider is the session's custom provider, nil for a built-in one.
func (s Session) provider() *modelproviders.CustomProvider {
	if s.ModelConfig == nil {
		return nil
	}
	return s.ModelConfig.Provider
}

// Limits pi's models.json defaults a model to, which opencode gets too, unless the provider's extra sets them.
const (
	defaultContextWindow = 128000
	defaultMaxTokens     = 16384
)
