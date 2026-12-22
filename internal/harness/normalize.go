package harness

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// parsed is what a turn's raw harness output says, before the process outcome is known.
type parsed struct {
	items  []Item
	result string
	usage  *Usage
	// context is the context window use the harness reported after the turn, or for codex (contextRelative) only this turn's
	// growth, which the caller adds to the previous turn's. Zero is unknown.
	context          int64
	contextRelative  bool
	harnessSessionID string
	// completed is set once the harness reported the end of the turn.
	completed bool
	err       *Error
	// init is the harness's init event (driver.reportsInit): the model's tools and the harness's version.
	init *harnessInit
	// partial is agy's response text per step until the step ends.
	partial map[int]string
	// tasks are claude's running tasks by id.
	tasks map[string]*claudeTask
	// uncut are dsh's whole events whose cut ones have yet to come.
	uncut []dshEvent
}

type harnessInit struct {
	Tools   []string
	Version string
}

// tools indexes tool calls by ID so results and completions update the call in place.
type tools struct {
	p     *parsed
	index map[string]int
}

// upsert adds a tool call seen at at, or updates it in place keeping when it first appeared.
func (t tools) upsert(at time.Time, call ToolCall) {
	if i, ok := t.index[call.ID]; ok {
		t.p.items[i].Tool = &call
		return
	}
	if call.ID != "" {
		t.index[call.ID] = len(t.p.items)
	}
	t.p.items = append(t.p.items, Item{Type: ItemTool, At: at, Text: "", Tool: &call, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
}

func (t tools) finish(at time.Time, id, output string, isError bool) {
	if i, ok := t.index[id]; ok {
		tool := t.p.items[i].Tool
		tool.Output, tool.IsError, tool.EndedAt = output, isError, at
	}
}

// maxLine bounds one line of harness output; a longer one is skipped rather than buffered without limit.
const maxLine = 64 << 20

// lineParser normalizes harness stdout as it arrives. Write is called from one goroutine; the sink gets each new item, and
// each tool call a second time when its result arrives.
type lineParser struct {
	parse   func(at time.Time, line []byte, p *parsed, t tools)
	p       parsed
	t       tools
	now     func() time.Time
	sink    func(Item)
	partial []byte
	skip    bool
	// emitted is how many items the sink has seen; open are the tool calls it has seen without a result.
	emitted int
	open    []int
	// onSessionID gets the harness session id each time it changes from reportedID.
	onSessionID func(string)
	reportedID  string
	// onInit gets the harness's tools and version once, at its init event.
	onInit func(tools []string, version string)
}

// newLineParser parses the output of d's harness.
func newLineParser(d driver, sink func(Item)) *lineParser {
	lp := &lineParser{
		parse: d.parse, p: parsed{items: []Item{}, result: "", usage: nil, harnessSessionID: "", completed: false, err: nil, context: 0, contextRelative: false, init: nil, partial: nil, tasks: nil, uncut: nil},
		t: tools{p: nil, index: map[string]int{}}, now: time.Now, sink: sink, partial: nil, skip: false, emitted: 0, open: nil,
		onSessionID: nil, reportedID: "", onInit: nil,
	}
	lp.t.p = &lp.p
	return lp
}

// parse normalizes recorded harness stdout; lines that are not JSON are skipped.
func parse(harness string, raw io.Reader) (parsed, error) {
	lp := newLineParser(drivers[harness], nil)
	_, err := io.Copy(lp, raw)
	lp.flush()
	return lp.p, wrap("read harness output", err)
}

// Write splits b into lines, skipping any that is not a JSON object.
func (lp *lineParser) Write(b []byte) (int, error) {
	for rest := b; len(rest) > 0; {
		line, tail, found := bytes.Cut(rest, []byte("\n"))
		rest = tail
		if !lp.skip {
			lp.partial = append(lp.partial, line...)
			if len(lp.partial) > maxLine {
				lp.partial, lp.skip = nil, true
			}
		}
		if !found {
			break
		}
		if !lp.skip {
			lp.feed(bytes.TrimSpace(lp.partial))
		}
		lp.partial, lp.skip = lp.partial[:0], false
	}
	return len(b), nil
}

// flush ends the output: it parses a last line without a newline and closes the calls of tasks still in the background.
func (lp *lineParser) flush() {
	if !lp.skip {
		lp.feed(bytes.TrimSpace(lp.partial))
	}
	lp.partial = nil
	lp.p.endTasks(lp.now().UTC(), lp.t)
	lp.emit()
}

// feed normalizes one line; a line the parsers cannot take is dropped so it never fails the turn.
func (lp *lineParser) feed(line []byte) {
	if len(line) == 0 || line[0] != '{' {
		return
	}
	defer func() { _ = recover() }() //nolint:errcheck // loose parsing: a malformed event must not stop the turn.
	at := lp.now().UTC()
	lp.parse(at, line, &lp.p, lp.t)
	if lp.onSessionID != nil && lp.p.harnessSessionID != lp.reportedID {
		lp.reportedID = lp.p.harnessSessionID
		lp.onSessionID(lp.reportedID)
	}
	if lp.onInit != nil && lp.p.init != nil {
		lp.onInit(lp.p.init.Tools, lp.p.init.Version)
		lp.onInit = nil
	}
	lp.emit()
}

// emit passes the sink the items added since the last line, and the results of tool calls that finished.
func (lp *lineParser) emit() {
	if lp.sink == nil {
		return
	}
	for ; lp.emitted < len(lp.p.items); lp.emitted++ {
		item := lp.p.items[lp.emitted]
		if item.Tool != nil {
			call := *item.Tool
			item.Tool = &call
			if call.EndedAt.IsZero() {
				lp.open = append(lp.open, lp.emitted)
			}
		}
		lp.sink(item)
	}
	lp.open = slices.DeleteFunc(lp.open, func(i int) bool {
		call := lp.p.items[i].Tool
		if call.EndedAt.IsZero() {
			return false
		}
		result := ToolCall{ID: call.ID, Name: call.Name, Input: nil, Output: call.Output, IsError: call.IsError, EndedAt: call.EndedAt}
		lp.sink(Item{Type: ItemTool, At: call.EndedAt, Text: "", Tool: &result, Usage: nil, Error: nil, Truncated: nil, Parent: lp.p.items[i].Parent})
		return true
	})
}

// contentBlock is a message content block as Anthropic's API has it, in claude's messages and pi's tool results.
type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// blockText flattens a tool result's content, which is a string or a list of text blocks.
func blockText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []contentBlock
	if json.Unmarshal(content, &blocks) != nil {
		return string(content)
	}
	texts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Text != "" {
			texts = append(texts, b.Text)
		}
	}
	return strings.Join(texts, "\n")
}

var authFailure = regexp.MustCompile(`(?i)(not logged in|log ?in|authenticat|unauthori[sz]ed|api key|credential|forbidden)`)

// placeholderRefused is smolvm's proxy refusing a request whose body holds a credential placeholder: it substitutes
// headers only.
var placeholderRefused = regexp.MustCompile(`(?i)body substitution is disabled`)

// PlaceholderMessage starts the error of a turn whose model request the proxy refused for a credential placeholder.
const PlaceholderMessage = "the context contained a credential placeholder"

// IsPlaceholderError reports whether e is a turn's model request refused for a credential placeholder.
func IsPlaceholderError(e *Error) bool {
	return e != nil && strings.HasPrefix(e.Message, PlaceholderMessage)
}

// placeholderError explains a proxy refusal of a credential placeholder in the request body. A pi session's next request
// goes through, as its scrub extension removes placeholders from every request, so it is retriable; other harnesses keep
// the placeholder in their history, so their session keeps failing. Other errors stay.
func placeholderError(harness string, e *Error) *Error {
	if e == nil || !placeholderRefused.MatchString(e.Message) {
		return e
	}
	if harness == modelproviders.HarnessPi {
		return &Error{Message: PlaceholderMessage + "; it was removed, so a retry goes through (" + e.Message + ")", Retriable: true}
	}
	return &Error{Message: PlaceholderMessage + " (e.g. printed by env), which " + harness + " keeps in this session, so its turns keep failing; the next run with --resume-latest starts a new session (" + e.Message + ")", Retriable: false}
}

var transientFailure = regexp.MustCompile(`(?i)(rate limit|overloaded|timed? ?out|temporar|unavailable|connection|reconnect)`)

// retriable treats rate limits, server errors and transport trouble as transient and everything else as permanent.
func retriable(status int, message string) bool {
	switch {
	case status == 429 || status >= 500:
		return true
	case status >= 400:
		return false
	case authFailure.MatchString(message):
		return false
	default:
		return transientFailure.MatchString(message)
	}
}

// stderrTail is the last few lines of stderr, used when a harness fails without a structured error.
func stderrTail(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.Join(lines[max(0, len(lines)-5):], "\n")
}
