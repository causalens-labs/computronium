package harness

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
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
	// init is claude's init event: the model's tools and claude's version.
	init *claudeInit
}

type claudeInit struct {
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
	harness string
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
	// onInit gets claude's tools and version once, at its init event.
	onInit func(tools []string, version string)
}

func newLineParser(harness string, sink func(Item)) *lineParser {
	lp := &lineParser{
		harness: harness, p: parsed{items: []Item{}, result: "", usage: nil, harnessSessionID: "", completed: false, err: nil, context: 0, contextRelative: false, init: nil},
		t: tools{p: nil, index: map[string]int{}}, now: time.Now, sink: sink, partial: nil, skip: false, emitted: 0, open: nil,
		onSessionID: nil, reportedID: "", onInit: nil,
	}
	lp.t.p = &lp.p
	return lp
}

// parse normalizes recorded harness stdout; lines that are not JSON are skipped.
func parse(harness string, raw io.Reader) (parsed, error) {
	lp := newLineParser(harness, nil)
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

// flush parses output the harness left without a trailing newline.
func (lp *lineParser) flush() {
	if !lp.skip {
		lp.feed(bytes.TrimSpace(lp.partial))
	}
	lp.partial = nil
}

// feed normalizes one line; a line the parsers cannot take is dropped so it never fails the turn.
func (lp *lineParser) feed(line []byte) {
	if len(line) == 0 || line[0] != '{' {
		return
	}
	defer func() { _ = recover() }() //nolint:errcheck // loose parsing: a malformed event must not stop the turn.
	at := lp.now().UTC()
	switch lp.harness {
	case "claude":
		parseClaude(at, line, &lp.p, lp.t)
	case "pi":
		parsePi(at, line, &lp.p, lp.t)
	case "opencode":
		parseOpencode(at, line, &lp.p, lp.t)
	default:
		parseCodex(at, line, &lp.p, lp.t)
	}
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

type claudeEvent struct {
	Type            string   `json:"type"`
	Subtype         string   `json:"subtype"`
	Tools           []string `json:"tools"`
	Version         string   `json:"claude_code_version"`
	SessionID       string   `json:"session_id"`
	ParentToolUseID string   `json:"parent_tool_use_id"`
	Message         struct {
		Content json.RawMessage `json:"content"`
		Usage   *claudeUsage    `json:"usage"`
	} `json:"message"`
	Result         string       `json:"result"`
	IsError        bool         `json:"is_error"`
	Errors         []string     `json:"errors"`
	APIErrorStatus *int         `json:"api_error_status"`
	TotalCostUSD   *float64     `json:"total_cost_usd"`
	Usage          *claudeUsage `json:"usage"`
}

type claudeUsage struct {
	InputTokens         int64 `json:"input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
}

type claudeBlock struct {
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

// parseClaude reads `claude -p --output-format stream-json --verbose` events.
func parseClaude(at time.Time, line []byte, p *parsed, t tools) {
	var event claudeEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if event.SessionID != "" {
		p.harnessSessionID = event.SessionID
	}
	// A subagent's messages carry the id of the Agent call that spawned it, which its items keep as their parent.
	subagent := event.ParentToolUseID
	if subagent != "" {
		defer markParent(p, len(p.items), subagent)
	}
	if event.Type == "system" && event.Subtype == "init" && p.init == nil {
		p.init = &claudeInit{Tools: event.Tools, Version: event.Version}
	}
	var blocks []claudeBlock
	if event.Type == "assistant" || event.Type == "user" {
		// User content may be a plain string, which is the prompt we already recorded.
		if json.Unmarshal(event.Message.Content, &blocks) != nil {
			return
		}
	}
	switch event.Type {
	case "assistant":
		// The last model call's usage is the context the next call starts from; a subagent's is its own context.
		if u := event.Message.Usage; u != nil && subagent == "" {
			p.context = u.InputTokens + u.CacheCreationTokens + u.CacheReadTokens + u.OutputTokens
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: b.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
				}
			// Claude's thinking has had no text, so a thinking block with text is a mislabelled reply: post it.
			case "thinking":
				if strings.TrimSpace(b.Thinking) != "" {
					p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: b.Thinking, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
				}
			case "tool_use":
				t.upsert(at, ToolCall{ID: b.ID, Name: b.Name, Input: b.Input, Output: "", IsError: false, EndedAt: time.Time{}})
			}
		}
	case "user":
		for _, b := range blocks {
			if b.Type == "tool_result" {
				t.finish(at, b.ToolUseID, blockText(b.Content), b.IsError)
			}
		}
	case "result":
		p.completed = true
		p.result = event.Result
		if event.Usage != nil {
			u := event.Usage
			p.usage = &Usage{
				InputTokens:  u.InputTokens + u.CacheCreationTokens + u.CacheReadTokens,
				OutputTokens: u.OutputTokens, CostUSD: event.TotalCostUSD,
			}
		}
		if event.IsError {
			msg := strings.TrimSpace(strings.Join(append([]string{event.Result}, event.Errors...), "\n"))
			status := 0
			if event.APIErrorStatus != nil {
				status = *event.APIErrorStatus
			}
			p.err = &Error{Message: msg, Retriable: retriable(status, msg)}
		}
	}
}

// markParent sets parent on the items from index from on, the ones the current event added.
func markParent(p *parsed, from int, parent string) {
	for i := from; i < len(p.items); i++ {
		p.items[i].Parent = parent
	}
}

// blockText flattens a tool result's content, which is a string or a list of text blocks.
func blockText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []claudeBlock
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

type codexEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Message  string          `json:"message"`
	Item     json.RawMessage `json:"item"`
	Error    struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		InputTokens       int64 `json:"input_tokens"`
		CachedInputTokens int64 `json:"cached_input_tokens"`
		OutputTokens      int64 `json:"output_tokens"`
	} `json:"usage"`
}

type codexItem struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Text             string          `json:"text"`
	Command          string          `json:"command"`
	AggregatedOutput string          `json:"aggregated_output"`
	ExitCode         *int            `json:"exit_code"`
	Status           string          `json:"status"`
	Server           string          `json:"server"`
	Tool             string          `json:"tool"`
	Arguments        json.RawMessage `json:"arguments"`
	Result           json.RawMessage `json:"result"`
	Error            *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// parseCodex reads `codex exec --json` events.
func parseCodex(at time.Time, line []byte, p *parsed, t tools) {
	var event codexEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "thread.started":
		p.harnessSessionID = event.ThreadID
	case "item.started", "item.updated", "item.completed":
		var item codexItem
		if json.Unmarshal(event.Item, &item) != nil {
			return
		}
		codexItemEvent(at, event.Type == "item.completed", item, event.Item, p, t)
	case "turn.completed":
		p.completed, p.err = true, nil
		if event.Usage != nil {
			p.usage = &Usage{InputTokens: event.Usage.InputTokens, OutputTokens: event.Usage.OutputTokens, CostUSD: nil}
			// Codex reports only turn totals, so cached input (context re-read) is excluded from the growth: an estimate.
			p.context = event.Usage.InputTokens - event.Usage.CachedInputTokens + event.Usage.OutputTokens
			p.contextRelative = true
		}
	case "turn.failed":
		p.completed = true
		p.err = codexError(event.Error.Message)
	case "error":
		// Codex also reports recoverable errors (e.g. reconnects); only turn.failed fails the turn.
		if p.err == nil {
			p.err = codexError(event.Message)
		}
	}
}

func codexItemEvent(at time.Time, completed bool, item codexItem, raw json.RawMessage, p *parsed, t tools) {
	var ended time.Time
	if completed {
		ended = at
	}
	switch item.Type {
	case "agent_message":
		// An empty message, a turn that chose to say nothing, is no message to post.
		if completed && strings.TrimSpace(item.Text) != "" {
			p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: item.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
			p.result = item.Text
		}
	case "reasoning", "error", "todo_list", "user_message":
		// Reasoning and warnings are not part of the conversation; the user message is recorded from the request.
	case "command_execution":
		input, err := json.Marshal(map[string]string{"command": item.Command})
		if err != nil {
			return
		}
		failed := item.Status == "failed" || (item.ExitCode != nil && *item.ExitCode != 0)
		t.upsert(at, ToolCall{
			ID: item.ID, Name: "shell", Input: input, Output: item.AggregatedOutput, IsError: failed, EndedAt: ended,
		})
	case "mcp_tool_call":
		output := string(item.Result)
		if item.Error != nil {
			output = item.Error.Message
		}
		if output == "null" {
			output = ""
		}
		t.upsert(at, ToolCall{
			ID: item.ID, Name: item.Server + "." + item.Tool, Input: item.Arguments, Output: output,
			IsError: item.Status == "failed", EndedAt: ended,
		})
	default:
		// file_change, web_search and future tools keep the raw item as their input.
		t.upsert(at, ToolCall{
			ID: item.ID, Name: item.Type, Input: raw, Output: "", IsError: item.Status == "failed", EndedAt: ended,
		})
	}
}

// codexError unwraps codex's API errors, which embed the provider's JSON error as the message.
func codexError(message string) *Error {
	var api struct {
		Status int `json:"status"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(message), &api) == nil && api.Error.Message != "" {
		return &Error{Message: api.Error.Message, Retriable: retriable(api.Status, api.Error.Message)}
	}
	return &Error{Message: message, Retriable: retriable(0, message)}
}

type piEvent struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Aborted bool   `json:"aborted"`
	Success bool   `json:"success"`
	Message struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			Redacted  bool            `json:"redacted"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"content"`
		StopReason   string `json:"stopReason"`
		ErrorMessage string `json:"errorMessage"`
		Usage        struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
			Cost       struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	} `json:"message"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Result     struct {
		Content json.RawMessage `json:"content"`
	} `json:"result"`
	IsError bool `json:"isError"`
}

// parsePi reads `pi --mode json` events; pi exits 0 on API errors, so a failed turn is the last assistant message's stopReason.
func parsePi(at time.Time, line []byte, p *parsed, t tools) {
	var event piEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "session":
		p.harnessSessionID = event.ID
	case "message_end":
		if event.Message.Role != "assistant" {
			return
		}
		m := event.Message
		var texts []string
		for _, c := range m.Content {
			switch {
			// A redacted block's thinking is pi's placeholder, not the model's.
			case c.Type == "thinking" && !c.Redacted && strings.TrimSpace(c.Thinking) != "":
				p.items = append(p.items, Item{Type: ItemThinking, At: at, Text: c.Thinking, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
			case c.Type == "text" && strings.TrimSpace(c.Text) != "":
				p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: c.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
				texts = append(texts, c.Text)
			case c.Type == "toolCall":
				t.upsert(at, ToolCall{ID: c.ID, Name: c.Name, Input: c.Arguments, Output: "", IsError: false, EndedAt: time.Time{}})
			}
		}
		if len(texts) > 0 {
			p.result = strings.Join(texts, "\n")
		}
		if p.usage == nil {
			p.usage = &Usage{InputTokens: 0, OutputTokens: 0, CostUSD: new(float64)}
		}
		p.usage.InputTokens += m.Usage.Input + m.Usage.CacheRead + m.Usage.CacheWrite
		p.usage.OutputTokens += m.Usage.Output
		if total := m.Usage.Input + m.Usage.CacheRead + m.Usage.CacheWrite + m.Usage.Output; total > 0 {
			p.context = total
		}
		*p.usage.CostUSD += m.Usage.Cost.Total
		// A later message, e.g. after pi's own retry, supersedes an earlier error.
		p.err = nil
		if m.StopReason == "error" {
			p.err = piError(m.ErrorMessage)
		}
	case "tool_execution_end":
		t.finish(at, event.ToolCallID, blockText(event.Result.Content), event.IsError)
	case "auto_retry_end":
		// pi already backed off on a transient error (3 retries, settings.json retry.*); one outlasting them is likely config.
		if !event.Success && p.err != nil {
			p.err.Retriable = false
		}
	case "agent_settled":
		p.completed = true
		if event.Aborted && p.err == nil {
			p.err = &Error{Message: "pi aborted the turn", Retriable: true}
		}
	}
}

// piError unwraps pi's provider errors, whose message may itself be the provider's JSON error.
func piError(message string) *Error {
	var api struct {
		Error struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(message), &api) != nil || api.Error.Message == "" {
		return &Error{Message: message, Retriable: retriable(0, message)}
	}
	status, msg := api.Error.Code, api.Error.Message
	if json.Unmarshal([]byte(msg), &api) == nil && api.Error.Message != "" {
		msg = api.Error.Message
	}
	return &Error{Message: msg, Retriable: retriable(status, msg)}
}

type opencodeEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Part      struct {
		ID    string `json:"id"`
		Text  string `json:"text"`
		Tool  string `json:"tool"`
		State struct {
			Status string          `json:"status"`
			Input  json.RawMessage `json:"input"`
			Output string          `json:"output"`
			Error  string          `json:"error"`
		} `json:"state"`
		Reason string  `json:"reason"`
		Cost   float64 `json:"cost"`
		Tokens struct {
			Input     int64 `json:"input"`
			Output    int64 `json:"output"`
			Reasoning int64 `json:"reasoning"`
			Cache     struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	} `json:"part"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Status  int    `json:"status"`
	} `json:"error"`
}

// parseOpencode reads `opencode run --format json` events. With no result event, a turn ends with a step that called no tools,
// or an error before opencode exits 1; tool calls are reported only once finished.
func parseOpencode(at time.Time, line []byte, p *parsed, t tools) {
	var event opencodeEvent
	if json.Unmarshal(line, &event) != nil {
		return
	}
	if event.SessionID != "" {
		p.harnessSessionID = event.SessionID
	}
	part := event.Part
	switch event.Type {
	case "step_start":
		p.result = ""
	case "text":
		if strings.TrimSpace(part.Text) != "" {
			p.items = append(p.items, Item{Type: ItemAssistant, At: at, Text: part.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
			// The result is the last step's text parts, joined like pi's.
			p.result = strings.TrimPrefix(p.result+"\n"+part.Text, "\n")
		}
	case "reasoning":
		// --thinking emits each reasoning block once finished.
		if strings.TrimSpace(part.Text) != "" {
			p.items = append(p.items, Item{Type: ItemThinking, At: at, Text: part.Text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
		}
	case "tool_use":
		output := part.State.Output
		if part.State.Status == "error" {
			output = part.State.Error
		}
		t.upsert(at, ToolCall{ID: part.ID, Name: part.Tool, Input: part.State.Input, Output: output, IsError: part.State.Status == "error", EndedAt: at})
	case "step_finish":
		tokens := part.Tokens
		if p.usage == nil {
			p.usage = &Usage{InputTokens: 0, OutputTokens: 0, CostUSD: new(float64)}
		}
		input := tokens.Input + tokens.Cache.Read + tokens.Cache.Write
		p.usage.InputTokens += input
		p.usage.OutputTokens += tokens.Output + tokens.Reasoning
		*p.usage.CostUSD += part.Cost
		// input excludes cached tokens; like claude's and pi's, the context counts the last step's output too.
		if input > 0 {
			p.context = input + tokens.Output
		}
		p.completed = part.Reason != "tool-calls"
	case "error":
		// opencode already retried a transient provider error (10 times, up to an hour when unreachable), so one reaching us is likely config.
		e := event.Error
		p.completed = true
		p.err = &Error{Message: e.Message, Retriable: !strings.HasPrefix(e.Type, "provider.") && retriable(e.Status, e.Message)}
	}
}

var authFailure = regexp.MustCompile(`(?i)(not logged in|log ?in|authenticat|unauthori[sz]ed|api key|credential|forbidden)`)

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
