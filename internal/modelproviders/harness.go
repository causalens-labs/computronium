package modelproviders

import (
	"encoding/json"
	"fmt"
)

// CustomProviderName is the name pi and opencode register an openai-compatible provider under, its models' --model prefix.
const CustomProviderName = "custom"

// Invocation is what a harness call needs to run a Model. It holds no secret: the harness reads its credential from the run's
// env, which a misconfigured one fails the turn on with the harness's own auth error.
type Invocation struct {
	// Model is the harness's --model value.
	Model string
	// Effort is the harness's --effort value, empty for its default.
	Effort string
	// Env is non-secret env for the harness process.
	Env map[string]string
	// Provider is the OpenAI-compatible provider pi and opencode register for the session, nil for a built-in one.
	Provider *CustomProvider
}

// CustomProvider is the OpenAI-compatible provider harness registers per session for pi and opencode and keeps in the session
// dir: APIKey is a $NAME env reference, never a value.
type CustomProvider struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	API     string `json:"api"`
	APIKey  string `json:"api_key"`
	// Compat is pi's compat object, from the provider's extra.
	Compat json.RawMessage `json:"compat,omitempty"`
	// Headers are the extra's, a value a literal or a $NAME env reference.
	Headers map[string]string `json:"headers,omitempty"`
	Models  []CustomModel     `json:"models"`
}

// CustomModel is a CustomProvider's model; harness fills the limits it leaves out with pi's defaults. It reasons when the
// session's turn has an effort, so an effort change keeps the provider and the session.
type CustomModel struct {
	ID            string `json:"id"`
	ContextWindow int64  `json:"context_window,omitempty"`
	MaxTokens     int64  `json:"max_tokens,omitempty"`
}

// ForHarness maps m to harness's call: claude runs anthropic models, codex openai ones, and pi and opencode every type, the
// built-in ones as provider/id and openai-compatible through a CustomProvider. The effort param is the harness's effort and
// other params are ignored, and any other pair is tried as claude's or pi's would be, so a harness tries rather than fails.
func ForHarness(harness string, m Model) (Invocation, error) {
	invocation := Invocation{Model: m.ID, Effort: "", Env: map[string]string{}, Provider: nil}
	if err := m.Validate(nil); err != nil {
		return invocation, err
	}
	if m.IsDecision() {
		return invocation, fmt.Errorf("model %s %w", m.ID, errDecisionHarness)
	}
	if effort, ok := m.Params[ParamEffort].(string); ok {
		invocation.Effort = effort
	}
	if harness == HarnessClaude || harness == HarnessCodex {
		return invocation, nil
	}
	if m.ModelProvider.Type != TypeOpenAICompatible {
		invocation.Model = m.ModelProvider.Type + "/" + m.ID
		return invocation, nil
	}
	extra, _ := m.ModelProvider.compatible() //nolint:errcheck // Validate checked it.
	invocation.Model = CustomProviderName + "/" + m.ID
	invocation.Provider = &CustomProvider{
		Name: CustomProviderName, BaseURL: extra.BaseURL, API: "openai-completions", APIKey: "$" + extra.APIKeyEnv, Compat: extra.Compat, Headers: extra.Headers,
		Models: []CustomModel{{ID: m.ID, ContextWindow: extra.ContextWindow, MaxTokens: extra.MaxTokens}},
	}
	if harness == HarnessPi {
		// A private endpoint's CA is in the system store, which node ignores without it.
		invocation.Env["NODE_USE_SYSTEM_CA"] = "1"
	}
	return invocation, nil
}
