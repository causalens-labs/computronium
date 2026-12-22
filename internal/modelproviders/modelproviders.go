// Package modelproviders is the shape of a model provider, its model classes and a model chosen from one, shared by compc and
// harness: validation, a best-effort check of a secret bundle's keys, discovery of a provider's models and the mapping of a
// model to a harness call. It is a stdlib-only leaf.
package modelproviders

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Provider types.
const (
	TypeAnthropic        = "anthropic"
	TypeOpenAI           = "openai"
	TypeGoogle           = "google"
	TypeOpenAICompatible = "openai-compatible"
)

// Types are the provider types, in the order a picker lists them.
var Types = []string{TypeAnthropic, TypeOpenAI, TypeGoogle, TypeOpenAICompatible}

// Harnesses harness run takes.
const (
	HarnessClaude   = "claude"
	HarnessCodex    = "codex"
	HarnessPi       = "pi"
	HarnessOpencode = "opencode"
	HarnessAgy      = "agy"
	HarnessDsh      = "dsh"
)

// HarnessNames are the harnesses harness run takes for a model, in the order lists and messages give them; harness's
// registry of drivers matches it.
var HarnessNames = []string{HarnessClaude, HarnessCodex, HarnessPi, HarnessOpencode, HarnessAgy, HarnessDsh}

// Model class kinds: an llm generates text and runs a harness; a decision model (System One) returns probabilities over
// options a caller gives and generates no text, so it cannot drive an agent loop.
const (
	KindLLM      = "llm"
	KindDecision = "decision"
)

// ParamEffort is the parameter every harness passes as its reasoning effort, the only one NativeInvocation maps.
const ParamEffort = "effort"

// Provider is where models come from: a type and, for openai-compatible, its endpoint (CompatibleExtra).
type Provider struct {
	Type  string          `json:"type"`
	Extra json.RawMessage `json:"extra,omitempty"`
}

// CompatibleExtra is an openai-compatible provider's extra.
type CompatibleExtra struct {
	// BaseURL is the endpoint ending before /models and /chat/completions, e.g. https://host/v1.
	BaseURL string `json:"base_url"`
	// APIKeyEnv names the env key holding the API key, OPENAI_API_KEY when empty.
	APIKeyEnv string `json:"api_key_env,omitempty"`
	// Compat is pi's openai-completions compat object (its docs/models.md), passed through to pi and partly to opencode.
	Compat json.RawMessage `json:"compat,omitempty"`
	// Headers are sent by pi, opencode, dsh and discovery (not decision calls), a "$NAME" value read from env key NAME, e.g. Vertex
	// AI's x-goog-api-key. Any other
	// value is a literal without $ or a leading !, which pi would interpolate or run.
	Headers map[string]string `json:"headers,omitempty"`
	// ContextWindow and MaxTokens are its models' limits in tokens, pi's defaults when 0.
	ContextWindow int64 `json:"context_window,omitempty"`
	MaxTokens     int64 `json:"max_tokens,omitempty"`
}

// Parameter is a model class's tunable: Choices, or a number from Min to Max.
type Parameter struct {
	Name    string   `json:"name"`
	Choices []string `json:"choices,omitempty"`
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
}

// ModelClass is a model a provider serves and the parameters it takes.
type ModelClass struct {
	ID         string      `json:"id"`
	Parameters []Parameter `json:"parameters"`
	// Kind is KindLLM or KindDecision; empty is KindLLM.
	Kind string `json:"kind,omitempty"`
}

// Model is a model class of a provider with its parameters chosen: a string choice or a number each.
type Model struct {
	ModelProvider Provider       `json:"model_provider"`
	ID            string         `json:"id"`
	Params        map[string]any `json:"params,omitempty"`
	// ProviderRef is the compc provider it was picked from, platform:slug or tenant:slug, which harness ignores.
	ProviderRef string `json:"provider_ref,omitempty"`
	// Harness runs it unless harness run's --harness is set, the provider's native one when empty.
	Harness string `json:"harness,omitempty"`
	// Kind is its class's kind, empty for KindLLM; a KindDecision model is called (ForDecision), never run by a harness.
	Kind string `json:"kind,omitempty"`
}

// IsDecision is whether m is a decision model.
func (m Model) IsDecision() bool { return m.Kind == KindDecision }

var (
	envKey    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
	paramName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	// headerName is an HTTP header name's token characters.
	headerName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$")
	// providerRef is compc's platform:slug or tenant:slug.
	providerRef = regexp.MustCompile(`^(?:platform|tenant):[a-z0-9][a-z0-9_-]{0,63}$`)
)

// Validate checks the type and its extra: none for the native types, a well-formed CompatibleExtra for openai-compatible.
func (p Provider) Validate() error {
	switch p.Type {
	case TypeAnthropic, TypeOpenAI, TypeGoogle:
		var extra map[string]json.RawMessage
		if err := json.Unmarshal([]byte(cmp.Or(string(p.Extra), "null")), &extra); err != nil || len(extra) > 0 {
			return fmt.Errorf("provider %s takes no extra", p.Type)
		}
		return nil
	case TypeOpenAICompatible:
		_, err := p.compatible()
		return err
	}
	return fmt.Errorf("provider type %q is not one of %s", p.Type, strings.Join(Types, ", "))
}

// compatible decodes an openai-compatible provider's extra strictly, with its base URL trimmed and api_key_env defaulted.
func (p Provider) compatible() (CompatibleExtra, error) {
	var extra CompatibleExtra
	if len(p.Extra) == 0 {
		return extra, errors.New("openai-compatible provider needs extra base_url")
	}
	decoder := json.NewDecoder(bytes.NewReader(p.Extra))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&extra); err != nil {
		return extra, fmt.Errorf("openai-compatible extra: %w", err)
	}
	extra.BaseURL = strings.TrimRight(extra.BaseURL, "/")
	if u, err := url.Parse(extra.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return extra, fmt.Errorf("openai-compatible extra base_url %q must be an http or https URL", extra.BaseURL)
	}
	extra.APIKeyEnv = cmp.Or(extra.APIKeyEnv, "OPENAI_API_KEY")
	if !envKey.MatchString(extra.APIKeyEnv) {
		return extra, fmt.Errorf("openai-compatible extra api_key_env %q must match %s", extra.APIKeyEnv, envKey)
	}
	if len(extra.Compat) > 0 {
		var compat map[string]json.RawMessage
		if err := json.Unmarshal(extra.Compat, &compat); err != nil || compat == nil {
			return extra, errors.New("openai-compatible extra compat must be an object")
		}
	}
	for name, value := range extra.Headers {
		if !headerName.MatchString(name) {
			return extra, fmt.Errorf("openai-compatible extra header %q is not a header name", name)
		}
		if strings.ContainsFunc(value, unicode.IsControl) {
			return extra, fmt.Errorf("openai-compatible extra header %s value has a control character", name)
		}
		env, isRef := strings.CutPrefix(value, "$")
		if isRef && !envKey.MatchString(env) || !isRef && (strings.Contains(value, "$") || strings.HasPrefix(value, "!")) {
			return extra, fmt.Errorf("openai-compatible extra header %s value %q must be $NAME with NAME matching %s, or a literal without $ and not starting with ! (pi runs those)", name, value, envKey)
		}
	}
	if extra.ContextWindow < 0 || extra.MaxTokens < 0 {
		return extra, errors.New("openai-compatible extra context_window and max_tokens must be positive")
	}
	return extra, nil
}

// Validate checks the id and that each parameter is named once and takes choices, or a number from min to max.
func (c ModelClass) Validate() error {
	if c.ID == "" || len(c.ID) > 256 || strings.ContainsFunc(c.ID, unicode.IsSpace) {
		return fmt.Errorf("model class id %q must be 1 to 256 characters without spaces", c.ID)
	}
	if err := checkKind(c.Kind); err != nil {
		return fmt.Errorf("model class %s: %w", c.ID, err)
	}
	seen := map[string]bool{}
	for _, p := range c.Parameters {
		if !paramName.MatchString(p.Name) {
			return fmt.Errorf("model class %s parameter %q must match %s", c.ID, p.Name, paramName)
		}
		if seen[p.Name] {
			return fmt.Errorf("model class %s parameter %s repeats", c.ID, p.Name)
		}
		seen[p.Name] = true
		bounds := p.Min != nil || p.Max != nil
		switch {
		case len(p.Choices) > 0 && bounds:
			return fmt.Errorf("model class %s parameter %s has both choices and min or max", c.ID, p.Name)
		case len(p.Choices) > 0:
			if slices.Contains(p.Choices, "") || len(slices.Compact(slices.Sorted(slices.Values(p.Choices)))) != len(p.Choices) {
				return fmt.Errorf("model class %s parameter %s choices must be distinct and not empty", c.ID, p.Name)
			}
		case p.Min == nil || p.Max == nil:
			return fmt.Errorf("model class %s parameter %s needs choices, or min and max", c.ID, p.Name)
		case *p.Min > *p.Max:
			return fmt.Errorf("model class %s parameter %s min %g is above max %g", c.ID, p.Name, *p.Min, *p.Max)
		}
	}
	return nil
}

// Validate checks the provider, the id, the provider_ref's shape and that each param is a string or a number; with class, also that the class is the
// model's and each param one of its parameters, a string among its choices or a number within its bounds.
func (m Model) Validate(class *ModelClass) error {
	if err := m.ModelProvider.Validate(); err != nil {
		return fmt.Errorf("model %s: %w", m.ID, err)
	}
	if m.ID == "" {
		return errors.New("model id is empty")
	}
	if m.ProviderRef != "" && !providerRef.MatchString(m.ProviderRef) {
		return fmt.Errorf("model %s provider_ref %q must be platform:slug or tenant:slug", m.ID, m.ProviderRef)
	}
	if err := checkKind(m.Kind); err != nil {
		return fmt.Errorf("model %s: %w", m.ID, err)
	}
	if m.Harness != "" && !slices.Contains(HarnessNames, m.Harness) {
		return fmt.Errorf("model %s harness %q is not %s", m.ID, m.Harness, OrList(HarnessNames))
	}
	if class != nil {
		if err := class.Validate(); err != nil {
			return err
		}
		if class.ID != m.ID {
			return fmt.Errorf("model %s is not of class %s", m.ID, class.ID)
		}
		if cmp.Or(class.Kind, KindLLM) != cmp.Or(m.Kind, KindLLM) {
			return fmt.Errorf("model %s is of kind %s, its class %s", m.ID, cmp.Or(m.Kind, KindLLM), cmp.Or(class.Kind, KindLLM))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Params)) {
		value := m.Params[name]
		s, isString := value.(string)
		n, isNumber := number(value)
		if !isString && !isNumber {
			return fmt.Errorf("model %s param %s must be a string or a number, not %T", m.ID, name, value)
		}
		if class == nil {
			continue
		}
		i := slices.IndexFunc(class.Parameters, func(p Parameter) bool { return p.Name == name })
		if i < 0 {
			return fmt.Errorf("model %s takes no param %s", m.ID, name)
		}
		p := class.Parameters[i]
		switch {
		case len(p.Choices) > 0 && !slices.Contains(p.Choices, s):
			return fmt.Errorf("model %s param %s %v is not one of %s", m.ID, name, value, strings.Join(p.Choices, ", "))
		case len(p.Choices) == 0 && !isNumber:
			return fmt.Errorf("model %s param %s must be a number", m.ID, name)
		case len(p.Choices) == 0 && (p.Min != nil && n < *p.Min || p.Max != nil && n > *p.Max):
			return fmt.Errorf("model %s param %s %g is outside %g to %g", m.ID, name, n, *p.Min, *p.Max)
		}
	}
	return nil
}

// checkKind refuses a kind other than empty, KindLLM and KindDecision.
func checkKind(kind string) error {
	if kind != "" && kind != KindLLM && kind != KindDecision {
		return fmt.Errorf("kind %q is not %s or %s", kind, KindLLM, KindDecision)
	}
	return nil
}

// OrList is "a, b or c".
func OrList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// number is value as a float64 when it is a number: float64 when decoded from JSON, an int when set in Go.
func number(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	}
	return 0, false
}

// credentialKeys is the env keys each harness reads a provider's credential from, any one enough; openai-compatible's is the
// extra's api_key_env, and CheckSecrets wants its headers' keys too. A missing pair is one the harness cannot run.
var credentialKeys = map[string]map[string][]string{
	TypeAnthropic: {
		HarnessClaude: {"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"},
		HarnessPi:     {"ANTHROPIC_API_KEY"}, HarnessOpencode: {"ANTHROPIC_API_KEY"},
	},
	TypeOpenAI: {
		HarnessCodex: {"CODEX_API_KEY", "CODEX_ACCESS_TOKEN"},
		HarnessPi:    {"OPENAI_API_KEY"}, HarnessOpencode: {"OPENAI_API_KEY"},
	},
	TypeGoogle: {HarnessPi: {"GEMINI_API_KEY"}, HarnessOpencode: {"GEMINI_API_KEY"}, HarnessAgy: {"GEMINI_API_KEY"}},
	// dsh runs only these: DeepSeek's own API and Vertex Model Garden are both openai-compatible.
	TypeOpenAICompatible: {HarnessPi: nil, HarnessOpencode: nil, HarnessDsh: nil},
}

// IsTokenKey says whether key is one a harness reads a provider's credential from: a one-line token, never with whitespace.
func IsTokenKey(key string) bool {
	for _, harnesses := range credentialKeys {
		for _, keys := range harnesses {
			if slices.Contains(keys, key) {
				return true
			}
		}
	}
	return false
}

// nativeHarnesses is the harness each provider type's models run on by default.
var nativeHarnesses = map[string]string{
	TypeAnthropic: HarnessClaude, TypeOpenAI: HarnessCodex, TypeGoogle: HarnessPi, TypeOpenAICompatible: HarnessPi,
}

// NativeHarness is the harness a provider's models run on by default, empty for an unknown type.
func NativeHarness(p Provider) string { return nativeHarnesses[p.Type] }

// Harnesses are the harnesses that can run a provider's models, the native one first: those that sign in with one of keys, its
// secret's set ones, or every harness of its type when none does, as with no secret yet or keys unknown here.
func Harnesses(p Provider, keys []string) []string {
	all, signIn := []string{}, []string{}
	for _, h := range append([]string{NativeHarness(p)}, HarnessNames...) {
		want, ok := credentialKeys[p.Type][h]
		if !ok || slices.Contains(all, h) {
			continue
		}
		all = append(all, h)
		if signsRequests(h, keys) || slices.ContainsFunc(want, func(k string) bool { return slices.Contains(keys, k) }) {
			signIn = append(signIn, h)
		}
	}
	if len(signIn) == 0 {
		return all
	}
	return signIn
}

// signsRequests is whether keys switch harness to Bedrock or Vertex, which sign requests with keys of their own.
func signsRequests(harness string, keys []string) bool {
	return harness == HarnessClaude && (slices.Contains(keys, "CLAUDE_CODE_USE_BEDROCK") || slices.Contains(keys, "CLAUDE_CODE_USE_VERTEX"))
}

// CheckSecrets warns, best effort, when keys (a secret bundle's, secret and public) lack what harness (the provider's native
// one when empty) reads the provider's credential from, or carry two credentials the harness picks between silently.
func CheckSecrets(p Provider, harness string, keys []string) []string {
	if err := p.Validate(); err != nil {
		return []string{err.Error()}
	}
	harness = cmp.Or(harness, NativeHarness(p))
	want, ok := credentialKeys[p.Type][harness]
	if !ok {
		return []string{fmt.Sprintf("harness %s cannot run %s models", harness, p.Type)}
	}
	if p.Type == TypeOpenAICompatible {
		extra, _ := p.compatible() //nolint:errcheck // Validate checked it.
		var warnings []string
		for _, name := range slices.Sorted(maps.Keys(extra.Headers)) {
			if key, ok := strings.CutPrefix(extra.Headers[name], "$"); ok && !slices.Contains(keys, key) {
				warnings = append(warnings, fmt.Sprintf("%s reads header %s from %s, which the secret lacks", harness, name, key))
			}
		}
		if !slices.Contains(keys, extra.APIKeyEnv) {
			warnings = append(warnings, fmt.Sprintf("%s reads its %s credential from %s, which the secret has none of", harness, p.Type, extra.APIKeyEnv))
		}
		return warnings
	}
	if signsRequests(harness, keys) {
		return nil
	}
	var have []string
	for _, k := range want {
		if slices.Contains(keys, k) {
			have = append(have, k)
		}
	}
	switch {
	case len(have) > 1:
		return []string{fmt.Sprintf("%s has both %s: grant one, since it picks one without saying", harness, strings.Join(have, " and "))}
	case len(have) == 1:
		return nil
	case harness == HarnessCodex && slices.Contains(keys, "OPENAI_API_KEY"):
		return []string{"codex ignores OPENAI_API_KEY: it reads CODEX_API_KEY or CODEX_ACCESS_TOKEN"}
	}
	return []string{fmt.Sprintf("%s reads its %s credential from %s, which the secret has none of", harness, p.Type, strings.Join(want, " or "))}
}
