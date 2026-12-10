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
	// Provider is the OpenAI-compatible provider pi and opencode register each turn.
	Provider *modelproviders.CustomProvider `json:"provider,omitempty"`
}

// UseModels makes a new session's request run the model its Model names in the models file at path ({key:
// modelproviders.Model}), on its Harness, else the model's, else the provider's native one: modelproviders.ForHarness gives the harness's model,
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
	invocation, err := modelproviders.ForHarness(request.Harness, model)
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

func (m Manager) piProviderPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "pi-provider.ts")) //nolint:errcheck // as promptPath.
	return path
}

// capsOutput is whether harness takes MaxTokens for a model with config: claude by env, pi and opencode in the custom provider
// harness registers (a built-in model's limit is their own catalog's), and codex never.
func capsOutput(harness string, config *ModelConfig) bool {
	return harness == "claude" || (harness == "pi" || harness == "opencode") && config != nil && config.Provider != nil
}

// Limits pi's models.json defaults a model to, which opencode gets too, unless the provider's extra sets them.
const (
	defaultContextWindow = 128000
	defaultMaxTokens     = 16384
)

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
