// Package decision calls System One decision models: one prefill pass that returns probabilities over
// developer-given options instead of generated text.
//
// Two wire dialects share one question schema (noul, choice, score with instructions and criteria):
//   - [Gemini]: Google's Decisions API, POST https://generativelanguage.googleapis.com/v1beta/decisions with
//     model gemini-decision-1, the shared context in "input" and an x-goog-api-key header.
//   - [SystemOne]: the /v1/systemone shape served by llama-server, the
//     shared context in "state" and an optional bearer key.
//
// The package uses only the standard library; callers pass the *http.Client. With webclient use a
// one-minute timeout, since big requests can take 8-31 s and webclient defaults to 10 s per attempt.
// Decisions have no side effects, so retrying the POST with RetryWrites is safe:
//
//	hc := webclient.New(webclient.WithTimeout(time.Minute), webclient.WithRetry(2, time.Second, webclient.RetryWrites()))
//	c := decision.NewGemini(hc, os.Getenv("GEMINI_API_KEY"))
//	// or: decision.NewSystemOne(hc, "https://llama.example.com/v1/systemone", key)
//	resp, err := c.Decide(ctx, decision.Request{
//		Input: trace,
//		Questions: map[string]decision.Question{
//			"exfil": decision.Noul("Does this send secrets outside the company?"),
//			"kind":  decision.Choice("Classify.", map[string]string{"exfil": "", "benign": ""}),
//		},
//	})
//	// resp.Answers["exfil"].Noul, resp.Answers["kind"].Choice, resp.Usage.InputTokens; non-2xx is *APIError
package decision

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Dialect selects the request and response shape of an endpoint.
type Dialect string

const (
	// Gemini is Google's Decisions API (v1beta/decisions).
	Gemini Dialect = "gemini"
	// SystemOne is the /v1/systemone API.
	SystemOne Dialect = "systemone"
)

// GeminiURL is the Decisions API endpoint and GeminiModel its only model.
const (
	GeminiURL   = "https://generativelanguage.googleapis.com/v1beta/decisions"
	GeminiModel = "gemini-decision-1"
)

// maxResponse caps a response body; answers are small even for 1,000 questions.
const maxResponse = 8 << 20

// Question types.
const (
	TypeNoul   = "noul"
	TypeChoice = "choice"
	TypeScore  = "score"
)

// Question is one typed question asked against the shared input.
type Question struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	// Criteria is map[string]string option descriptions for choice, []string levels (lowest first) for score,
	// and nil or a [NoulCriteria] for noul.
	Criteria any `json:"criteria,omitempty"`
}

// NoulCriteria optionally describes what yes and no mean (Gemini only).
type NoulCriteria struct {
	TrueDescription  string `json:"true_description,omitempty"`
	FalseDescription string `json:"false_description,omitempty"`
}

// Noul asks a yes/no question.
func Noul(instructions string) Question {
	return Question{Type: TypeNoul, Instructions: instructions, Criteria: nil}
}

// Choice asks a single-select question over options keyed by name, valued by description (may be empty).
func Choice(instructions string, options map[string]string) Question {
	return Question{Type: TypeChoice, Instructions: instructions, Criteria: options}
}

// Score asks for a rating over ordered levels, lowest first.
func Score(instructions string, levels ...string) Question {
	return Question{Type: TypeScore, Instructions: instructions, Criteria: levels}
}

// Request is one decision call: questions evaluated independently against one shared input.
type Request struct {
	// Input is a string, or for SystemOne any JSON-encodable state object.
	Input     any
	Questions map[string]Question
}

// Answer is one question's result; which fields are set depends on Type.
type Answer struct {
	Type string `json:"type"`
	// Noul is P(yes); Gemini clamps it to [0.01, 0.99].
	Noul float64 `json:"noul,omitempty"`
	// Choice is the top option key.
	Choice string `json:"choice,omitempty"`
	// Score is the probability-weighted mean level index.
	Score float64 `json:"score,omitempty"`
	// Legend maps a score level index ("0", "1", ...) to its description.
	Legend map[string]string `json:"legend,omitempty"`
	// Probabilities maps option keys (choice) or level indices (score) to probabilities summing to 1.
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	// Confidence is the probability that the top answer is right; zero when the server omits it.
	Confidence float64 `json:"confidence,omitempty"`
}

// Usage counts tokens; decision models bill input only.
type Usage struct {
	InputTokens int `json:"input_tokens"`
}

// Response holds answers keyed by question key.
type Response struct {
	Model   string            `json:"model,omitempty"`
	Answers map[string]Answer `json:"answers"`
	Usage   Usage             `json:"usage"`
}

// APIError is a non-2xx response.
type APIError struct {
	StatusCode int
	// Code is the server's error code, e.g. "safety" for a Gemini safety block; may be empty.
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("decision api: http %d %s: %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("decision api: http %d: %s", e.StatusCode, e.Message)
}

// Client calls one decision endpoint.
type Client struct {
	Dialect Dialect
	// URL is the full endpoint, e.g. GeminiURL or https://llama.example.com/v1/systemone.
	URL string
	// Model is sent as "model"; required for Gemini, optional for SystemOne.
	Model string
	// APIKey goes in x-goog-api-key (Gemini) or Authorization: Bearer (SystemOne); empty sends none.
	APIKey string
	// HTTP sends the request; required.
	HTTP *http.Client
}

// NewGemini returns a client for gemini-decision-1.
func NewGemini(hc *http.Client, apiKey string) *Client {
	return &Client{Dialect: Gemini, URL: GeminiURL, Model: GeminiModel, APIKey: apiKey, HTTP: hc}
}

// NewSystemOne returns a client for a /v1/systemone endpoint.
func NewSystemOne(hc *http.Client, url, bearer string) *Client {
	return &Client{Dialect: SystemOne, URL: url, Model: "", APIKey: bearer, HTTP: hc}
}

type wireRequest struct {
	Model     string              `json:"model,omitempty"`
	Input     any                 `json:"input,omitempty"`
	State     any                 `json:"state,omitempty"`
	Questions map[string]Question `json:"questions"`
}

type wireResponse struct {
	Model   string            `json:"model"`
	Answers map[string]Answer `json:"answers"`
	Usage   struct {
		InputTokens      int `json:"input_tokens"`
		TotalInputTokens int `json:"total_input_tokens"`
	} `json:"usage"`
}

type wireError struct {
	Error struct {
		// Code is a string ("safety") or Google's numeric HTTP code.
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Status  string          `json:"status"`
		// Type is llama-server's error class, e.g. "invalid_request_error".
		Type string `json:"type"`
	} `json:"error"`
}

// Decide asks every question in req and returns the answers.
func (c *Client) Decide(ctx context.Context, req Request) (*Response, error) {
	if len(req.Questions) == 0 {
		return nil, errors.New("decision: no questions")
	}
	if req.Input == nil || req.Input == "" {
		return nil, errors.New("decision: empty input")
	}
	if c.HTTP == nil {
		return nil, errors.New("decision: no HTTP client")
	}
	wire := wireRequest{Model: c.Model, Input: nil, State: nil, Questions: req.Questions}
	switch c.Dialect {
	case Gemini:
		if _, ok := req.Input.(string); !ok {
			return nil, errors.New("decision: gemini input must be a string")
		}
		wire.Input = req.Input
	case SystemOne:
		wire.State = req.Input
	default:
		return nil, fmt.Errorf("decision: unknown dialect %q", c.Dialect)
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("decision: encode request: %w", err)
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("decision: build request: %w", err)
	}
	hreq.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		if c.Dialect == Gemini {
			hreq.Header.Set("x-goog-api-key", c.APIKey)
		} else {
			hreq.Header.Set("Authorization", "Bearer "+c.APIKey)
		}
	}
	resp, err := c.HTTP.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("decision: call %s: %w", c.URL, err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	err = errors.Join(err, resp.Body.Close())
	if err != nil {
		return nil, fmt.Errorf("decision: read response: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, parseError(resp.StatusCode, raw)
	}
	var w wireResponse
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("decision: decode response: %w", err)
	}
	out := &Response{Model: w.Model, Answers: w.Answers, Usage: Usage{InputTokens: max(w.Usage.InputTokens, w.Usage.TotalInputTokens)}}
	for key := range req.Questions {
		if _, ok := out.Answers[key]; !ok {
			return nil, fmt.Errorf("decision: response has no answer for %q", key)
		}
	}
	return out, nil
}

// Ask asks one question and returns its answer.
func (c *Client) Ask(ctx context.Context, input any, q Question) (Answer, error) {
	resp, err := c.Decide(ctx, Request{Input: input, Questions: map[string]Question{"q": q}})
	if err != nil {
		return Answer{}, err
	}
	return resp.Answers["q"], nil
}

func parseError(status int, raw []byte) error {
	e := &APIError{StatusCode: status, Code: "", Message: ""}
	var w wireError
	if json.Unmarshal(raw, &w) == nil && w.Error.Message != "" {
		e.Message = w.Error.Message
		var code string
		if json.Unmarshal(w.Error.Code, &code) == nil {
			e.Code = code
		} else {
			e.Code = cmp.Or(w.Error.Status, w.Error.Type)
		}
		return e
	}
	e.Message = strings.TrimSpace(string(raw))
	if len(e.Message) > 500 {
		e.Message = e.Message[:500]
	}
	return e
}
