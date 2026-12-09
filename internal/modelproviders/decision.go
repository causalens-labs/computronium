package modelproviders

import (
	"errors"
	"fmt"
)

// GeminiDecisionModel is Google's decision model, served by its Decisions API with the provider's GEMINI_API_KEY.
const GeminiDecisionModel = "gemini-decision-1"

// geminiDecisionURL is the Decisions API endpoint (package decision's GeminiURL).
const geminiDecisionURL = googleURL + "/decisions"

// The dialects of a DecisionEndpoint, package decision's Gemini and SystemOne.
const (
	DialectGemini    = "gemini"
	DialectSystemOne = "systemone"
)

// DecisionEndpoint is what a caller builds a decision model's client from (package decision's NewGemini or NewSystemOne).
type DecisionEndpoint struct {
	URL     string
	Dialect string // DialectGemini or DialectSystemOne.
	Model   string
	APIKey  string // Empty for a keyless endpoint.
}

// ForDecision is the endpoint a caller calls m, a decision model, on: a google provider's model on the Gemini Decisions API
// with GEMINI_API_KEY, an openai-compatible one on {base_url}/systemone with its api_key_env. getenv reads the caller's env
// for the key.
func ForDecision(m Model, getenv func(string) string) (DecisionEndpoint, error) {
	var none DecisionEndpoint
	if !m.IsDecision() {
		return none, fmt.Errorf("model %s is not a decision model", m.ID)
	}
	if err := m.Validate(nil); err != nil {
		return none, err
	}
	switch m.ModelProvider.Type {
	case TypeGoogle:
		return DecisionEndpoint{URL: geminiDecisionURL, Dialect: DialectGemini, Model: m.ID, APIKey: getenv("GEMINI_API_KEY")}, nil
	case TypeOpenAICompatible:
		extra, _ := m.ModelProvider.compatible() //nolint:errcheck // Validate checked it.
		return DecisionEndpoint{URL: extra.BaseURL + "/systemone", Dialect: DialectSystemOne, Model: m.ID, APIKey: getenv(extra.APIKeyEnv)}, nil
	default:
		return none, fmt.Errorf("decision model %s: %s providers serve none, only google and openai-compatible ones", m.ID, m.ModelProvider.Type)
	}
}

// errDecisionHarness is a decision model given to a harness.
var errDecisionHarness = errors.New("is a decision model: it returns probabilities over given options and generates no text, so no harness runs it")
