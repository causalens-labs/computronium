package modelproviders

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var (
	// ErrMissingKey is a discovery whose env has none of the keys the provider authenticates with.
	ErrMissingKey = errors.New("missing key")
	// ErrUnauthorized is a provider rejecting the credential (HTTP 401 or 403).
	ErrUnauthorized = errors.New("unauthorized")
)

const (
	anthropicURL = "https://api.anthropic.com"
	openAIURL    = "https://api.openai.com/v1"
	googleURL    = "https://generativelanguage.googleapis.com/v1beta"
	codexURL     = "https://chatgpt.com/backend-api/codex"
	// codexClientVersion is the Codex the harness installs (assets/core/capabilities/codex/asset.json): the ChatGPT
	// backend lists only the models that version runs, and none without it.
	codexClientVersion = "0.172.0"
	// maxPages bounds a paginated listing, which real providers finish in one or two pages.
	maxPages = 20
)

// efforts orders the effort levels a provider reports, which come as an unordered object.
var efforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// googleEfforts are the --thinking levels pi maps for a Gemini model that thinks.
var googleEfforts = []string{"low", "medium", "high"}

// openAISkip are fragments of the ids of OpenAI's models that are not chat models, which /v1/models lists alongside them.
var openAISkip = []string{"embedding", "tts", "whisper", "dall-e", "moderation", "image", "audio", "realtime", "transcribe", "search", "davinci", "babbage", "sora"}

// Test (send "write only 42" to a Model with env's keys, best effort like Discover) is not implemented yet: ENG-334.

// Discover lists the model classes p serves, with the credential and endpoint keys in env (a secret bundle's values), sorted
// by id. Parameters are best effort: effort choices where the provider says the model reasons. client is the caller's
// webclient. Errors wrap ErrMissingKey, ErrUnauthorized or the provider's HTTP error.
//
// Keys: anthropic takes ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN or CLAUDE_CODE_OAUTH_TOKEN and ANTHROPIC_BASE_URL; openai
// CODEX_API_KEY or OPENAI_API_KEY and OPENAI_BASE_URL, or CODEX_ACCESS_TOKEN, a ChatGPT subscription, for the models its plan offers; google GEMINI_API_KEY; openai-compatible its api_key_env, if set, and its headers.
func Discover(ctx context.Context, client *http.Client, p Provider, env map[string]string) ([]ModelClass, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	var classes []ModelClass
	var err error
	switch p.Type {
	case TypeAnthropic:
		classes, err = discoverAnthropic(ctx, client, env)
	case TypeOpenAI:
		key := cmp.Or(env["CODEX_API_KEY"], env["OPENAI_API_KEY"])
		switch {
		case key == "" && env["CODEX_ACCESS_TOKEN"] != "":
			classes, err = discoverCodex(ctx, client, env["CODEX_ACCESS_TOKEN"])
		case key == "":
			return nil, fmt.Errorf("discover openai models: %w: CODEX_API_KEY or OPENAI_API_KEY", ErrMissingKey)
		default:
			classes, err = discoverOpenAI(ctx, client, cmp.Or(env["OPENAI_BASE_URL"], openAIURL), key, true, nil)
		}
	case TypeGoogle:
		classes, err = discoverGoogle(ctx, client, env["GEMINI_API_KEY"])
	case TypeOpenAICompatible:
		extra, _ := p.compatible() //nolint:errcheck // Validate checked it.
		classes, err = discoverOpenAI(ctx, client, extra.BaseURL, env[extra.APIKeyEnv], false, resolveHeaders(extra.Headers, env))
	}
	if err != nil {
		return nil, fmt.Errorf("discover %s models: %w", p.Type, err)
	}
	slices.SortFunc(classes, func(a, b ModelClass) int { return strings.Compare(a.ID, b.ID) })
	return slices.CompactFunc(classes, func(a, b ModelClass) bool { return a.ID == b.ID }), nil
}

// discoverAnthropic pages through GET /v1/models, whose capabilities say which effort levels each model takes. A
// subscription's OAuth token lists models too, under its beta header.
func discoverAnthropic(ctx context.Context, client *http.Client, env map[string]string) ([]ModelClass, error) {
	header := http.Header{"Anthropic-Version": {"2023-06-01"}}
	var keyName string
	switch {
	case env["ANTHROPIC_API_KEY"] != "":
		keyName = "ANTHROPIC_API_KEY"
		header.Set("X-Api-Key", env[keyName])
	case env["ANTHROPIC_AUTH_TOKEN"] != "":
		header.Set("Authorization", "Bearer "+env["ANTHROPIC_AUTH_TOKEN"])
	case env["CLAUDE_CODE_OAUTH_TOKEN"] != "":
		keyName = "CLAUDE_CODE_OAUTH_TOKEN"
		header.Set("Authorization", "Bearer "+env[keyName])
		header.Set("Anthropic-Beta", "oauth-2025-04-20")
	default:
		return nil, fmt.Errorf("%w: ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN or CLAUDE_CODE_OAUTH_TOKEN", ErrMissingKey)
	}
	base := strings.TrimRight(cmp.Or(env["ANTHROPIC_BASE_URL"], anthropicURL), "/") + "/v1/models?limit=1000"
	classes := []ModelClass{}
	after := ""
	for range maxPages {
		var page struct {
			Data []struct {
				ID           string `json:"id"`
				Capabilities struct {
					Effort map[string]json.RawMessage `json:"effort"`
				} `json:"capabilities"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		pageURL := base
		if after != "" {
			pageURL += "&after_id=" + url.QueryEscape(after)
		}
		if err := get(ctx, client, pageURL, header, &page); err != nil {
			if hint := anthropicKeyHint(keyName, env[keyName]); hint != "" && errors.Is(err, ErrUnauthorized) {
				err = fmt.Errorf("%w; %s", err, hint)
			}
			return nil, err
		}
		for _, m := range page.Data {
			classes = append(classes, ModelClass{ID: m.ID, Parameters: effortParameter(anthropicEfforts(m.Capabilities.Effort)), Kind: KindLLM})
		}
		if !page.HasMore || page.LastID == "" {
			break
		}
		after = page.LastID
	}
	return classes, nil
}

// anthropicKeyPrefix is an Anthropic key's kind and version, e.g. sk-ant-api03-.
var anthropicKeyPrefix = regexp.MustCompile(`^sk-ant-[a-z]{3}[0-9]{2}-`)

// anthropicKeyHint says why Anthropic refused key when its value has the other kind's prefix: an API key
// (sk-ant-api...) as CLAUDE_CODE_OAUTH_TOKEN, which Anthropic reports as "invalid x-api-key" though it went as a bearer
// token, or a subscription token (sk-ant-oat...) as ANTHROPIC_API_KEY. It quotes the value's kind and version, e.g.
// sk-ant-api03-, or only its kind when the version has another shape, never the secret part. "" when the value fits its
// key or is unknown.
func anthropicKeyHint(key, value string) string {
	pasted := anthropicKeyPrefix.FindString(value)
	if pasted == "" {
		pasted = value[:min(len(value), len("sk-ant-api"))]
	}
	switch {
	case key == "CLAUDE_CODE_OAUTH_TOKEN" && strings.HasPrefix(value, "sk-ant-api"):
		return fmt.Sprintf("CLAUDE_CODE_OAUTH_TOKEN starts with %s, so it is an API key, not a Claude subscription token (sk-ant-oat01-...): "+
			"run claude setup-token and paste the token it prints, or set the API key as ANTHROPIC_API_KEY instead", pasted)
	case key == "ANTHROPIC_API_KEY" && strings.HasPrefix(value, "sk-ant-oat"):
		return fmt.Sprintf("ANTHROPIC_API_KEY starts with %s, so it is a Claude subscription token, not an API key (sk-ant-api03-...): "+
			"set it as CLAUDE_CODE_OAUTH_TOKEN instead and delete ANTHROPIC_API_KEY", pasted)
	}
	return ""
}

// anthropicEfforts are the levels a model's effort capability supports, e.g. {"supported": true, "low": {"supported": true}}.
func anthropicEfforts(capability map[string]json.RawMessage) []string {
	supported := func(raw json.RawMessage) bool {
		var leaf struct {
			Supported bool `json:"supported"`
		}
		return json.Unmarshal(raw, &leaf) == nil && leaf.Supported
	}
	var top bool
	if json.Unmarshal(capability["supported"], &top) != nil || !top {
		return nil
	}
	var levels []string
	for level, raw := range capability {
		if level != "supported" && supported(raw) {
			levels = append(levels, level)
		}
	}
	return sortEfforts(levels)
}

// discoverOpenAI lists GET {base}/models, which says nothing of reasoning, so its classes take no parameters. OpenAI's own
// listing drops the models that are not chat models; a compatible server lists what it serves, with or without a key.
func discoverOpenAI(ctx context.Context, client *http.Client, base, key string, openAI bool, extra map[string]string) ([]ModelClass, error) {
	header := http.Header{}
	if key != "" {
		header.Set("Authorization", "Bearer "+key)
	}
	for name, value := range extra {
		header.Set(name, value)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := get(ctx, client, strings.TrimRight(base, "/")+"/models", header, &list); err != nil {
		return nil, err
	}
	classes := []ModelClass{}
	for _, m := range list.Data {
		if openAI && slices.ContainsFunc(openAISkip, func(s string) bool { return strings.Contains(m.ID, s) }) {
			continue
		}
		classes = append(classes, ModelClass{ID: m.ID, Parameters: []Parameter{}, Kind: KindLLM})
	}
	return classes, nil
}

// discoverCodex lists the models a ChatGPT subscription's plan offers, as Codex's own model picker does: GET
// {codexURL}/models, keeping those it shows ("list", not "hide"), with their effort levels but "ultra", Codex's own mode
// that hands work to sub-agents.
func discoverCodex(ctx context.Context, client *http.Client, token string) ([]ModelClass, error) {
	var list struct {
		Models []struct {
			Slug       string `json:"slug"`
			Visibility string `json:"visibility"`
			Levels     []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	header := http.Header{"Authorization": {"Bearer " + token}}
	if err := get(ctx, client, codexURL+"/models?client_version="+codexClientVersion, header, &list); err != nil {
		return nil, err
	}
	classes := []ModelClass{}
	for _, m := range list.Models {
		if m.Visibility != "list" {
			continue
		}
		levels := []string{}
		for _, l := range m.Levels {
			if l.Effort != "ultra" {
				levels = append(levels, l.Effort)
			}
		}
		classes = append(classes, ModelClass{ID: m.Slug, Parameters: effortParameter(sortEfforts(levels)), Kind: KindLLM})
	}
	return classes, nil
}

// resolveHeaders is an openai-compatible provider's headers with each "$NAME" value read from env, as pi reads them, one
// naming a missing key left out.
func resolveHeaders(headers map[string]string, env map[string]string) map[string]string {
	resolved := make(map[string]string, len(headers))
	for name, value := range headers {
		if key, ok := strings.CutPrefix(value, "$"); ok {
			value = env[key]
		}
		if value != "" {
			resolved[name] = value
		}
	}
	return resolved
}

// discoverGoogle pages through the Gemini API's models that generate content, one that thinks taking pi's thinking levels,
// and adds gemini-decision-1, which the Decisions API serves and the listing leaves out.
func discoverGoogle(ctx context.Context, client *http.Client, key string) ([]ModelClass, error) {
	if key == "" {
		return nil, fmt.Errorf("%w: GEMINI_API_KEY", ErrMissingKey)
	}
	header := http.Header{"X-Goog-Api-Key": {key}}
	classes := []ModelClass{{ID: GeminiDecisionModel, Parameters: []Parameter{}, Kind: KindDecision}}
	token := ""
	for range maxPages {
		var page struct {
			Models []struct {
				Name     string   `json:"name"`
				Methods  []string `json:"supportedGenerationMethods"`
				Thinking bool     `json:"thinking"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		pageURL := googleURL + "/models?pageSize=1000"
		if token != "" {
			pageURL += "&pageToken=" + url.QueryEscape(token)
		}
		if err := get(ctx, client, pageURL, header, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Models {
			if !slices.Contains(m.Methods, "generateContent") {
				continue
			}
			var levels []string
			if m.Thinking {
				levels = googleEfforts
			}
			classes = append(classes, ModelClass{ID: strings.TrimPrefix(m.Name, "models/"), Parameters: effortParameter(levels), Kind: KindLLM})
		}
		if page.NextPageToken == "" {
			break
		}
		token = page.NextPageToken
	}
	return classes, nil
}

// effortParameter is the parameters of a model taking levels as its effort: none without levels.
func effortParameter(levels []string) []Parameter {
	if len(levels) == 0 {
		return []Parameter{}
	}
	return []Parameter{{Name: ParamEffort, Choices: levels, Min: nil, Max: nil}}
}

// sortEfforts orders levels as efforts does, unknown ones last by name.
func sortEfforts(levels []string) []string {
	rank := func(level string) int {
		if i := slices.Index(efforts, level); i >= 0 {
			return i
		}
		return len(efforts)
	}
	slices.SortFunc(levels, func(a, b string) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a, b)) })
	return levels
}

// get decodes rawURL's JSON body into out. A non-200 status is an error quoting the start of the provider's message.
func get(ctx context.Context, client *http.Client, rawURL string, header http.Header, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fmt.Errorf("build GET %s: %w", rawURL, err)
	}
	request.Header = header
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("GET %s: %w", rawURL, err)
	}
	defer response.Body.Close() //nolint:errcheck // a read-only body.
	// The caller's webclient caps the body.
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("read GET %s: %w", rawURL, err)
	}
	if response.StatusCode != http.StatusOK {
		message := strings.Join(strings.Fields(string(body)), " ")
		if strings.HasPrefix(message, "<") {
			// An HTML error page, e.g. Google's 404, says nothing its status does not.
			message = "an HTML page"
		}
		if len(message) > 300 {
			message = strings.ToValidUTF8(message[:300], "") + "..."
		}
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			return fmt.Errorf("GET %s: %w (%s): %s", rawURL, ErrUnauthorized, response.Status, message)
		}
		return fmt.Errorf("GET %s: %s: %s", rawURL, response.Status, message)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode GET %s: %w", rawURL, err)
	}
	return nil
}
