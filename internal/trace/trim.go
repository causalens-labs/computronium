package trace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// Truncation replaces an oversized JSON field, which Trim cannot shorten as text: the head and tail of its JSON text.
type Truncation struct {
	Truncated bool   `json:"truncated"`
	OrigBytes int    `json:"orig_bytes"`
	Head      string `json:"head"`
	Tail      string `json:"tail"`
}

// minFieldBytes is the least Trim keeps of a field.
const minFieldBytes = 64

// Marshal encodes the element, trimming oversized fields to fit MaxElementBytes, or MaxToolBytes for a tool call.
func Marshal(e Element) ([]byte, error) {
	limit := MaxElementBytes
	if e.Type == TypeTool {
		limit = MaxToolBytes
	}
	out, err := encode(e)
	if err != nil || len(out) <= limit {
		return out, err
	}
	// Escaping can inflate a trimmed field, so tighten the per-field budget until the whole fits.
	for budget := limit / 2; ; budget /= 2 {
		out, err = encode(Trim(e, budget))
		if err != nil || len(out) <= limit || budget <= minFieldBytes {
			break
		}
	}
	if err == nil && len(out) > limit {
		return nil, fmt.Errorf("encode trace element: %d bytes after trimming, over the %d limit", len(out), limit)
	}
	return out, err
}

func encode(e Element) ([]byte, error) {
	out, err := json.Marshal(e)
	if err != nil {
		return nil, wrap(err)
	}
	return replaceNULEscapes(out), nil
}

// replaceNULEscapes swaps each \u0000 escape for U+FFFD, which Postgres jsonb rejects; an escaped backslash before u0000 is kept.
func replaceNULEscapes(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u0000`)) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '\\' && bytes.HasPrefix(b[i+1:], []byte("u0000")):
			out = append(out, `\ufffd`...)
			i += 5
		case b[i] == '\\' && i+1 < len(b):
			out = append(out, b[i:i+2]...)
			i++
		default:
			out = append(out, b[i])
		}
	}
	return out
}

// Trim returns the element with every text field and tool input longer than limit bytes cut to limit, keeping head and tail
// with a marker between: strings record the original size in Truncated, input becomes a Truncation.
func Trim(e Element, limit int) Element {
	trimmed := map[string]int{}
	cut := func(name string, s *string) {
		if len(*s) > limit {
			trimmed[name] = len(*s)
			*s = cutString(*s, limit)
		}
	}
	cut("text", &e.Text)
	if e.Tool != nil {
		tool := *e.Tool
		cut("tool.output", &tool.Output)
		if len(tool.Input) > limit {
			head, tail := split(string(tool.Input), limit)
			// A struct of strings and numbers always marshals.
			tool.Input = mustMarshal(Truncation{Truncated: true, OrigBytes: len(tool.Input), Head: head, Tail: tail})
		}
		e.Tool = &tool
	}
	if e.Error != nil {
		errCopy := *e.Error
		cut("error.message", &errCopy.Message)
		e.Error = &errCopy
	}
	if len(trimmed) > 0 {
		e.Truncated = trimmed
	}
	return e
}

// split is the first and last half-limit bytes of s, cut on rune boundaries.
func split(s string, limit int) (string, string) {
	half := limit / 2
	head, tail := half, len(s)-half
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	return s[:head], s[tail:]
}

func cutString(s string, limit int) string {
	head, tail := split(s, limit)
	return fmt.Sprintf("%s\n[... %d bytes truncated ...]\n%s", head, len(s)-len(head)-len(tail), tail)
}

func wrap(err error) error {
	if err != nil {
		return fmt.Errorf("encode trace element: %w", err)
	}
	return nil
}

func mustMarshal(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return out
}
