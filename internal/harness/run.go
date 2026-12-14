package harness

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/causalens-labs/computronium/internal/trace"
)

// Request is one turn: the first of a new session, or with Resume a follow-up in an existing one.
type Request struct {
	Harness      string
	Model        string
	SystemPrompt string
	Message      string
	Cwd          string
	// Skills are skill names in Manager.SkillsDir, or paths to skill dirs, linked for the harness before the first turn and each resume.
	Skills []string
	// CapabilitySkills adds the skills the capability manifests in Manager.CapabilitiesDir declare, after Skills.
	CapabilitySkills bool
	// CapabilityMCP runs the MCP servers the capability manifests in Manager.CapabilitiesDir declare, each turn of the session.
	CapabilityMCP bool
	// MCPServers run after the capabilities', each turn of the session (CommandMCPServers gives --mcp-servers').
	MCPServers []MCPServer
	// Lean runs the harness with SystemPrompt instead of its own coding-agent prompt, a shell and file reading as tools, and
	// no ambient context (context files, user config, bundled skills, web search).
	Lean bool
	// Effort is the reasoning effort passed verbatim to the harness, or empty for the harness's default; on a resume, empty
	// keeps the session's.
	Effort string
	// MaxTokens caps the model's output tokens per response (0: the harness's default); see capsOutput. Each run sets its own.
	MaxTokens int64
	// NoTools, with Lean, gives the model no tools at all and links no skills, for one-shot answers (harness run --no-tools).
	NoTools bool
	// ModelConfig is the env and provider (pi, opencode) of the --models model UseModels found for Model, which every turn gets.
	ModelConfig *ModelConfig
	// Resume is the ID of the session to continue; its own harness, model, prompt, working directory, skills, MCP servers
	// and leanness apply, and its effort unless Effort is set.
	Resume string
	// ResumeLatest makes ResolveResume resume the latest session matching Harness and Model (when set) within the limits,
	// else start a new one from this request's own fields. It excludes Resume.
	ResumeLatest bool
	// ResumeMaxContext is the largest context_tokens a session may have to be resumed (0: no limit; unrecorded never blocks).
	ResumeMaxContext int64
	// ResumeMaxAge is how long ago a session's latest turn may have ended to be resumed (0: no limit).
	ResumeMaxAge time.Duration
	// ResumeMessage is the message when a session is resumed; Message is then used only for a new session.
	ResumeMessage string
	// ResumedPromptedAt is the resumed session's PromptedAt, which ResolveResume sets; nil for a new session or one without it.
	ResumedPromptedAt *time.Time
	// PromptedAt is when the message was built, kept as the session's PromptedAt; nil is when the run starts.
	PromptedAt *time.Time
	// Updates, when set, hands lane updates to this run's turns, new or resumed; its Cwd is the session's.
	Updates *Updates
	// Check, when set, gates the run's end on a command; see Check.
	Check *Check
	// Gate, when set, gates the run's start; see Gate.
	Gate Gate
}

// Hooks observe a turn as it runs.
type Hooks struct {
	// Events gets every item the harness produces, in order, as its output arrives: each tool call when it starts and again
	// when its result arrives (without its input), then the turn's system messages, usage and error. It must not block.
	Events func(Item)
	// HarnessSessionID gets the harness's own conversation id (claude session, codex thread, pi or opencode session) when it becomes
	// known, before the items that follow it: at the start of a resumed turn, else as the harness reports it. It must not block.
	HarnessSessionID func(string)
	// Raw gets the harness's raw stdout and stderr as they arrive; a write error stops further writes to it.
	Raw io.Writer
	// NewSession gets the session's start once, when a turn begins a new harness conversation (none to resume yet): before
	// the harness runs, or for claude at its init event, after HarnessSessionID. It must not block.
	NewSession func(SessionStart)
}

// Limits bounds each turn from its start, with inactivity reset on stdout or stderr bytes.
type Limits struct {
	Inactivity time.Duration
	Runtime    time.Duration
}

// DefaultLimits are the production turn deadlines.
func DefaultLimits() Limits { return Limits{Inactivity: 30 * time.Minute, Runtime: 4 * time.Hour} }

// Manager runs turns of sessions kept in Store.
type Manager struct {
	Limits *Limits
	Store  Store
	// Bins maps each harness to its executable, so tests can substitute stubs.
	Bins map[string]string
	// Self is this harness executable, which the harnesses run as their updates hook.
	Self string
	// ClaudeDir is claude's config directory, used to find a saved transcript when retrying a first turn.
	ClaudeDir string
	// CodexDir holds Codex configuration and generated per-session prompt profiles.
	CodexDir string
	// SkillsDir is where skill names resolve.
	SkillsDir string
	// CapabilitiesDir holds the worker image's capabilities, each a dir with its capability.json.
	CapabilitiesDir string
	// SkillLinks maps each harness to the skills dir it discovers on its own, where a session's skills are linked at its start and each resume.
	SkillLinks map[string]string
	Logger     *slog.Logger
}

// cancelSteps escalate like a user interrupting a chat: claude and codex save their transcript on SIGINT, pi and opencode each
// message as it completes (opencode stops its server and tools, in their own process groups, itself). SIGKILL follows, for at most 5s in all.
var cancelSteps = []struct {
	signal syscall.Signal
	grace  time.Duration
}{{syscall.SIGINT, 2 * time.Second}, {syscall.SIGTERM, 2 * time.Second}}

const killGrace = time.Second

// errCancelled marks a turn stopped by its context.
var errCancelled = errors.New("turn cancelled")

// BecomeSubreaper makes processes orphaned by the harness's tools children of this process, so a stop reaches them too.
func BecomeSubreaper() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("enable subreaper: %w", err)
	}
	return nil
}

// Run runs one turn in the foreground and returns the session with its outcome: ctx ending cancels the turn, which a
// subreaper process (BecomeSubreaper) stops along with everything the harness started. The session stays locked until it returns.
func (m Manager) Run(ctx context.Context, request Request, hooks Hooks) (Session, error) {
	if request.Message == "" {
		return Session{}, errors.New("message is required")
	}
	if request.ResumeLatest {
		return Session{}, errors.New("resolve ResumeLatest with ResolveResume before Run")
	}
	fresh := request.Resume == ""
	var session Session
	var unlock func() error
	var err error
	if fresh {
		session, unlock, err = m.begin(request) //nolint:contextcheck // store waits bound themselves.
	} else {
		session, unlock, err = m.resume(request.Resume) //nolint:contextcheck // store waits bound themselves.
		session.Effort = cmp.Or(request.Effort, session.Effort)
	}
	if err != nil {
		return Session{}, err
	}
	if request.Updates != nil {
		u := *request.Updates
		u.Cwd = session.Cwd
		session.Updates = &u
	}
	session.MaxTokens = request.MaxTokens
	if session.MaxTokens > 0 && !capsOutput(session.Harness, session.ModelConfig) {
		m.Logger.Warn("--max-tokens has no effect: the harness takes no output limit for this model", "harness", session.Harness, "model", session.Model)
	}
	session.PromptedAt = request.PromptedAt
	if session.PromptedAt == nil {
		now := time.Now().UTC()
		session.PromptedAt = &now
	}
	err = m.Store.writeUpdates(session.ID, session.Updates)
	var rejection *Rejection
	if err == nil && request.Gate != nil {
		rejection = request.Gate(ctx, session, request.Message)
		// A cancel cut the check short, so its rejection says nothing and no turn is recorded.
		if ctx.Err() != nil {
			err = fmt.Errorf("run cancelled during its pre-run check: %w", context.Cause(ctx))
			if fresh {
				err = errors.Join(err, os.RemoveAll(m.Store.sessionDir(session.ID)))
			}
			return Session{}, errors.Join(err, unlock())
		}
	}
	switch {
	case err != nil:
	case rejection != nil:
		session, err = m.rejectTurn(session, request.Message, *rejection, hooks) //nolint:contextcheck // SQLite waits are bounded.
	default:
		session, err = m.runTurn(ctx, session, request.Message, hooks)
	}
	// After each successful turn, pending updates (the stop check), else a failing --check, are the message of another.
	updateTurns := 0
	for rejection == nil && err == nil && session.Status == StatusSucceeded && ctx.Err() == nil {
		message := ""
		if session.Updates != nil && updateTurns < session.Updates.MaxTurns {
			if message, err = m.checkUpdates(ctx, session.ID, true); err != nil {
				break
			}
			if message != "" {
				updateTurns++
			}
		}
		if message == "" && request.Check != nil {
			if message = m.doneCheck(ctx, &session, *request.Check); message == "" {
				break
			}
		}
		if message == "" {
			break
		}
		session, err = m.runTurn(ctx, session, message, hooks)
	}
	// A cancel may have cut a stop check or --check off after it consumed updates, so the run must not end succeeded.
	if err == nil && rejection == nil && (session.Updates != nil || request.Check != nil) && session.Status == StatusSucceeded && ctx.Err() != nil {
		session = m.finish(session, session.Turns[len(session.Turns)-1], StatusCancelled, nil)
		err = m.Store.write(session) //nolint:contextcheck // SQLite waits are bounded, and the record must survive a cancel.
	}
	if fresh && err != nil && len(session.Turns) == 0 {
		err = errors.Join(err, os.RemoveAll(m.Store.sessionDir(session.ID)))
	}
	return session, errors.Join(err, unlock())
}

// begin validates a request and creates its locked session, which has no turn yet.
func (m Manager) begin(request Request) (Session, func() error, error) {
	if !slices.Contains(Harnesses, request.Harness) {
		return Session{}, nil, fmt.Errorf("unknown harness %q (want one of %s)", request.Harness, strings.Join(Harnesses, ", "))
	}
	if request.Model == "" {
		return Session{}, nil, errors.New("model and message are required")
	}
	if info, err := os.Stat(request.Cwd); err != nil || !info.IsDir() {
		return Session{}, nil, fmt.Errorf("working directory %q is not a directory", request.Cwd)
	}
	if err := m.lookPath(request.Harness); err != nil {
		return Session{}, nil, err
	}
	skills, err := m.resolveSkills(request.Skills)
	if err != nil {
		return Session{}, nil, err
	}
	if request.CapabilitySkills {
		skills = m.addCapabilitySkills(skills)
	}
	servers, err := m.mcpServers(request)
	if err != nil {
		return Session{}, nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return Session{}, nil, fmt.Errorf("generate session id: %w", err)
	}
	if err = m.Store.create(id.String()); err != nil {
		return Session{}, nil, err
	}
	// A resumed conversation keeps the skills it started with: resume relinks session.Skills.
	links, err := m.skillLinks(id.String(), skills)
	if err == nil {
		err = m.Store.writeModel(id.String(), request.ModelConfig)
	}
	if err == nil {
		err = m.Store.writeMCPServers(id.String(), servers)
	}
	// A tool-less session leaves the harness's skills dir to the sessions beside it.
	if err == nil && !request.NoTools {
		err = m.linkSkills(m.SkillLinks[request.Harness], links)
	}
	if err != nil {
		return Session{}, nil, errors.Join(err, os.RemoveAll(m.Store.sessionDir(id.String())))
	}
	session := Session{
		MaxTokens: 0,
		ID:        id.String(), Harness: request.Harness, Model: request.Model, SystemPrompt: request.SystemPrompt,
		Cwd: request.Cwd, Status: StatusRunning, HarnessSessionID: "", CreatedAt: time.Now().UTC(),
		PromptedAt: nil, Turns: nil, Error: nil, Skills: nil, Lean: request.Lean, NoTools: request.NoTools, Effort: request.Effort, ModelConfig: request.ModelConfig, MCPServers: servers, Updates: nil, Check: nil,
	}
	for _, s := range skills {
		session.Skills = append(session.Skills, s.dir)
	}
	unlock, err := m.Store.tryLock(session.ID)
	if err != nil {
		return Session{}, nil, errors.Join(err, os.RemoveAll(m.Store.sessionDir(session.ID)))
	}
	return session, unlock, nil
}

// resume loads a locked session to continue. Holding the lock means no run owns a turn still marked running, so it is
// failed (retriable) first: the process that ran it died without recording a result.
func (m Manager) resume(id string) (Session, func() error, error) {
	id, err := canonical(id)
	if err != nil {
		return Session{}, nil, err
	}
	unlock, err := m.Store.tryLock(id)
	if err != nil {
		return Session{}, nil, err
	}
	session, err := m.Store.read(id)
	if err == nil && session.Status == StatusRunning {
		session = m.finish(session, session.Turns[len(session.Turns)-1], StatusFailed, &Error{
			Message: "harness run ended without recording a result (killed or sandbox restarted)", Retriable: true,
		})
		err = m.Store.write(session)
	}
	if err == nil && session.HarnessSessionID == "" && !ownsConversationID(session.Harness) {
		err = fmt.Errorf("session %s has no harness conversation to continue; start a new one", session.ID)
	}
	if err == nil {
		err = m.lookPath(session.Harness)
	}
	if err != nil {
		return Session{}, nil, errors.Join(err, unlock())
	}
	// A resume may run on a fresh machine, so the session's skills are linked again; views are rewritten.
	if err = m.relinkSkills(session); err != nil {
		return Session{}, nil, errors.Join(err, unlock())
	}
	return session, unlock, nil
}

// runTurn appends a turn to the session, runs the harness and records the outcome; the caller holds the session lock.
func (m Manager) runTurn(ctx context.Context, session Session, message string, hooks Hooks) (Session, error) {
	now := time.Now().UTC()
	limits := DefaultLimits()
	if m.Limits != nil {
		limits = *m.Limits
	}
	if limits.Inactivity <= 0 || limits.Runtime <= 0 {
		return session, errors.New("harness limits must be positive")
	}
	index := len(session.Turns)
	// The caller's env wins over the model's, so a user's secrets and base URLs configure the harness.
	under := append(harnessEnv(session), session.ModelConfig.env()...)
	over := m.sessionEnv(session)
	if session.Harness == "claude" && session.MaxTokens > 0 {
		over = append(over, "CLAUDE_CODE_MAX_OUTPUT_TOKENS="+strconv.FormatInt(session.MaxTokens, 10))
	}
	if session.Updates != nil {
		// updates-hook finds the session in this store, whatever the caller's HARNESS_DIR.
		dir, err := filepath.Abs(m.Store.Dir)
		if err != nil {
			return session, fmt.Errorf("resolve store dir: %w", err)
		}
		over = append(over, "HARNESS_DIR="+dir)
	}
	if err := m.prepareTurn(session); err != nil {
		return session, err
	}
	if err := os.Remove(m.Store.deliveriesPath(session.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return session, fmt.Errorf("clear delivered updates: %w", err)
	}
	session.Turns = append(session.Turns, Turn{
		InactivityLimit: limits.Inactivity, RuntimeLimit: limits.Runtime,
		Status: StatusRunning, StartedAt: now, EndedAt: nil, ExitCode: nil,
		Items: []Item{{Type: ItemUser, At: now, Text: message, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""}}, Result: "", Usage: nil, ContextTokens: nil, Error: nil,
	})
	session.Status, session.Error = StatusRunning, nil
	if err := m.Store.write(session); err != nil { //nolint:contextcheck // SQLite waits are bounded.
		return session, err
	}
	m.Logger.Info("session", "session_id", session.ID)

	parser := newLineParser(session.Harness, hooks.Events)
	parser.onSessionID, parser.reportedID = hooks.HarnessSessionID, session.HarnessSessionID
	if hooks.HarnessSessionID != nil && session.HarnessSessionID != "" {
		hooks.HarnessSessionID(session.HarnessSessionID)
	}
	if hooks.NewSession != nil && session.HarnessSessionID == "" {
		start := sessionStart(session)
		if session.Harness == "claude" {
			parser.onInit = func(tools []string, version string) {
				start.Tools, start.HarnessVersion = tools, version
				hooks.NewSession(start)
			}
		} else {
			hooks.NewSession(start)
		}
	}
	var raw *sharedWriter
	if hooks.Raw != nil {
		raw = &sharedWriter{mu: sync.Mutex{}, w: hooks.Raw, err: nil}
	}
	exitCode, stderr, runErr := m.runHarness(ctx, session.Turns[index], session.Cwd, m.command(session), under, over, parser, raw)
	parser.flush()
	p := parser.p
	t := apply(session.Turns[index], p)
	t.Items = m.takeDeliveries(session.ID, t.Items)
	t.ExitCode = exitCode
	t.ContextTokens = contextTokens(session.Turns[:index], p)
	if p.harnessSessionID != "" {
		session.HarnessSessionID = p.harnessSessionID
	}
	status, turnErr := outcome(session, runErr, exitCode, p, stderr)
	if timeout, ok := errors.AsType[*timeoutError](runErr); ok {
		status, turnErr = StatusTimedOut, &Error{Message: timeout.Error(), Retriable: true}
		t.Items = append(t.Items, Item{Type: ItemSystem, At: time.Now().UTC(), Text: timeout.Error(), Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
	} else if errors.Is(runErr, errCancelled) {
		status, turnErr = StatusCancelled, nil
	}
	session = m.finish(session, t, status, turnErr)
	if hooks.Events != nil {
		endEvents(hooks.Events, t)
	}
	return session, errors.Join(m.Store.write(session), raw.error()) //nolint:contextcheck // SQLite waits are bounded, and the record must survive a cancel.
}

// contextTokens is the context size after a turn that parsed as p, given the turns before it; nil when the harness reported none.
func contextTokens(before []Turn, p parsed) *int64 {
	if p.context <= 0 {
		return nil
	}
	tokens := p.context
	if p.contextRelative {
		for _, turn := range slices.Backward(before) {
			if turn.ContextTokens != nil {
				tokens += *turn.ContextTokens
				break
			}
		}
	}
	return &tokens
}

// endEvents passes what the parser cannot see: the turn's system messages, usage and error.
func endEvents(events func(Item), t Turn) {
	for _, item := range t.Items {
		if item.Type == ItemSystem {
			events(item)
		}
	}
	at := time.Now().UTC()
	if t.Usage != nil {
		events(Item{Type: trace.TypeUsage, At: at, Text: "", Tool: nil, Usage: t.Usage, Error: nil, Truncated: nil, Parent: ""})
	}
	if t.Error != nil {
		events(Item{Type: trace.TypeError, At: at, Text: "", Tool: nil, Usage: nil, Error: t.Error, Truncated: nil, Parent: ""})
	}
}

// command is the harness argv for one turn, which reads the message from stdin to avoid argv size limits.
// Approvals are bypassed because the sandbox is the boundary.
func (m Manager) command(session Session) []string {
	if session.Harness == "test" {
		return []string{m.Bins["test"], "test-harness", "--mode", session.Model}
	}
	bin := m.Bins[session.Harness]
	if session.Harness == "pi" {
		return m.piCommand(bin, session)
	}
	if session.Harness == "opencode" {
		// --standalone runs a private server with our env and config; without it run attaches to a shared per-user one.
		argv := []string{bin, "run", "--standalone", "--format", "json", "--thinking", "--auto", "--session", opencodeSessionID(session), "--model", session.Model}
		if session.Effort != "" {
			argv[len(argv)-1] += "#" + session.Effort
		}
		return argv
	}
	if session.Harness == "claude" {
		settings := `{"sandbox":{"enabled":false}}`
		if session.Lean {
			// Without the commit and PR attribution text claude otherwise adds to its prompt.
			settings = `{"sandbox":{"enabled":false},"attribution":{"commit":"","pr":""}}`
		}
		if session.Updates != nil {
			settings = strings.TrimSuffix(settings, "}") + `,"hooks":` + m.claudeUpdatesHooks(session) + "}"
		}
		argv := []string{
			bin, "-p", "--output-format", "stream-json", "--verbose", "--dangerously-skip-permissions",
			"--settings", settings, "--model", session.Model,
		}
		if session.Effort != "" {
			argv = append(argv, "--effort", session.Effort)
		}
		switch {
		case session.Lean:
			// Only the user's own settings and skills, where the session's skills are linked; bundled skills are off by env.
			argv = append(argv, "--system-prompt-file", m.promptPath(session.ID), "--setting-sources", "user", "--tools="+claudeLeanTools(session))
		case len(session.SystemPrompt) > inlinePromptLimit:
			argv = append(argv, "--append-system-prompt-file", m.promptPath(session.ID))
		case session.SystemPrompt != "":
			argv = append(argv, "--append-system-prompt", session.SystemPrompt)
		}
		if !session.Lean {
			argv = append(argv, "--disallowedTools="+claudeWaitTools)
		}
		if len(session.MCPServers) > 0 {
			// The = form, as --mcp-config takes several values.
			argv = append(argv, "--mcp-config="+m.claudeMCPPath(session.ID))
		}
		if session.Lean {
			argv = append(argv, "--strict-mcp-config")
		}
		switch {
		case session.HarnessSessionID != "":
			argv = append(argv, "--resume", session.HarnessSessionID)
		case m.claudeConversationExists(session.Cwd, session.ID):
			// A first turn that died after claude saved the conversation but before init reached us.
			argv = append(argv, "--resume", session.ID)
		default:
			argv = append(argv, "--session-id", session.ID)
		}
		return argv
	}
	argv := []string{bin, "exec"}
	if m.codexProfile(session) {
		argv = []string{bin, "--profile", "harness-" + session.ID, "exec"}
	}
	if session.HarnessSessionID != "" {
		argv = append(argv, "resume")
	}
	argv = append(argv, "--json", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--model", session.Model)
	// Checks and reporting a one-shot turn in a sandbox has no use for.
	argv = append(argv, "--config", "check_for_update_on_startup=false", "--config", "analytics.enabled=false", "--config", "feedback.enabled=false")
	// codex ignores OPENAI_BASE_URL in the env, so it goes by config like claude's ANTHROPIC_BASE_URL goes by env.
	if baseURL := session.env("OPENAI_BASE_URL"); baseURL != "" {
		argv = append(argv, "--config", "openai_base_url="+tomlString(baseURL))
	}
	if session.Effort != "" {
		argv = append(argv, "--config", "model_reasoning_effort="+tomlString(session.Effort))
	}
	if session.Updates != nil {
		argv = append(argv, "--config", m.codexUpdatesHooks(session), "--dangerously-bypass-hook-trust")
	}
	for _, c := range codexMCPConfig(session) {
		argv = append(argv, "--config", c)
	}
	switch {
	case session.Lean:
		argv = append(argv, "--config", "model_instructions_file="+tomlString(m.promptPath(session.ID)))
		for _, c := range codexLeanConfig {
			argv = append(argv, "--config", c)
		}
		if session.NoTools {
			argv = append(argv, "--config", "features.shell_tool=false", "--config", "include_apply_patch_tool=false", "--config", "tools.view_image=false")
		}
	case session.SystemPrompt != "" && len(session.SystemPrompt) <= inlinePromptLimit:
		argv = append(argv, "--config", "developer_instructions="+tomlString(session.SystemPrompt))
	}
	argv = append(argv, "--")
	if session.HarnessSessionID != "" {
		argv = append(argv, session.HarnessSessionID)
	}
	return append(argv, "-")
}

// ownsConversationID is whether the harness opens or creates its conversation under our session ID, so a first turn that
// failed before reporting it can be retried.
func ownsConversationID(harness string) bool {
	return harness == "claude" || harness == "pi" || harness == "opencode"
}

// opencodeSessionID is opencode's session for ours: --session opens it or creates it under that ID, which needs the ses prefix.
func opencodeSessionID(session Session) string {
	return cmp.Or(session.HarnessSessionID, "ses_"+session.ID)
}

// piCommand opens or creates pi's session under our ID every turn, so a retried first turn resumes what pi saved.
// --approve loads the project's own resources (skills, settings, .pi/mcp.json), which a headless run would otherwise skip.
// Lean drops --approve and every discovered resource, loading only the session's skills and MCP servers.
func (m Manager) piCommand(bin string, session Session) []string {
	argv := m.piArgv(bin, session)
	// An explicit -e loads the model's provider extension even with --no-extensions.
	if session.provider() != nil {
		argv = append(argv, "-e", m.piProviderPath(session.ID))
	}
	if session.Updates != nil {
		argv = append(argv, "-e", m.piUpdatesPath(session.ID))
	}
	if len(session.MCPServers) > 0 {
		if session.Lean {
			// --no-extensions also drops pi's built-in MCP support, which connects the servers the extension registers.
			argv = append(argv, "-e", "builtin:mcp")
		}
		argv = append(argv, "-e", m.piMCPPath(session.ID))
	}
	if session.Effort != "" {
		argv = append(argv, "--thinking", session.Effort)
	}
	return argv
}

// piArgv is pi's argv for the session, without its effort.
func (m Manager) piArgv(bin string, session Session) []string {
	if session.Lean {
		// An MCP tool no --tools entry names is never declared to the model.
		tools := []string{"--tools", strings.Join(append([]string{"bash", "read"}, piMCPTools(session)...), ",")}
		if session.NoTools {
			tools = []string{"--no-tools"}
		}
		argv := append([]string{bin, "--mode", "json", "--session-id", session.ID, "--model", session.Model, "--system-prompt", m.promptPath(session.ID)},
			tools...)
		argv = append(argv, "--no-context-files", "--no-skills", "--no-extensions", "--no-prompt-templates", "--no-themes")
		for _, dir := range session.Skills {
			argv = append(argv, "--skill", dir)
		}
		return argv
	}
	argv := []string{bin, "--mode", "json", "--approve", "--session-id", session.ID, "--model", session.Model}
	if session.SystemPrompt != "" {
		argv = append(argv, "--append-system-prompt", m.promptPath(session.ID))
	}
	return argv
}

// codexLeanConfig turns off codex's ambient context: AGENTS.md, bundled skills, the sandbox-permissions text, web search,
// and the apps and plugins it fetches at startup (about a second). Features go by config, which only warns on a name a later
// codex drops, where --disable fails the run.
var codexLeanConfig = []string{
	"project_doc_max_bytes=0", "skills.bundled.enabled=false", "include_permissions_instructions=false", `web_search="disabled"`,
	"features.apps=false", "features.plugins=false", "features.remote_plugin=false", "features.plugin_discovery_prefetch=false",
}

// claudeWaitTools keep a run alive and idle until they fire: claude -p waits for them as background work, and no tool
// call means no updates hook, so posts queue unseen behind it until a cancel drops them. compc reminders wake a lane
// with a new run instead.
const claudeWaitTools = "ScheduleWakeup,CronCreate,CronDelete,CronList"

// claudeLeanTools are a shell and file reading, plus the Skill tool when the session has skills, or none with NoTools.
func claudeLeanTools(session Session) string {
	if session.NoTools {
		return ""
	}
	if len(session.Skills) > 0 {
		return "Bash,Read,Skill"
	}
	return "Bash,Read"
}

// harnessEnv goes under the caller's env: no telemetry, update or version checks, which only slow a one-shot turn, and
// for a lean claude no bundled skills. claude -p stops background subagents still running 10 minutes after the main
// agent's last turn; an hour lets a long subagent finish, under the turn's own inactivity and runtime limits. Subagents
// start no subagents of their own.
func harnessEnv(session Session) []string {
	switch session.Harness {
	case "claude":
		env := []string{
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=3600000",
			"CLAUDE_CODE_MAX_SUBAGENT_SPAWN_DEPTH=1",
		}
		if session.Lean {
			env = append(env, "CLAUDE_CODE_DISABLE_BUNDLED_SKILLS=1", "CLAUDE_CODE_DISABLE_CLAUDE_API_SKILL=1")
		}
		return env
	case "pi":
		return []string{"PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0"}
	case "opencode":
		// Without the models.dev refresh opencode resolves models from the catalog bundled with it.
		return []string{"OPENCODE_DISABLE_AUTOUPDATE=1", "OPENCODE_DISABLE_MODELS_FETCH=1"}
	}
	return nil
}

// sessionEnv goes over the caller's env: opencode's per-session config and database, and for a lean session no user or
// project config, context files or claude skills.
func (m Manager) sessionEnv(session Session) []string {
	if session.Harness != "opencode" {
		return nil
	}
	dir := filepath.Dir(m.promptPath(session.ID))
	// A database per session, since concurrent first runs on a fresh shared one race on its migrations.
	// A fresh one imports a legacy auth.json into its credentials, so keys go by env, never opencode auth login.
	env := []string{"OPENCODE_CONFIG=" + filepath.Join(dir, "opencode.json"), "OPENCODE_DB=" + filepath.Join(dir, "opencode.db")}
	if session.Lean {
		env = append(env, "OPENCODE_CONFIG_DIR="+filepath.Join(dir, "opencode"), "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_CLAUDE_CODE=1")
	}
	return env
}

// Leave headroom for TOML escaping within Linux's per-argument limit.
const inlinePromptLimit = 16 << 10

func (m Manager) promptPath(id string) string {
	path, _ := filepath.Abs(filepath.Join(m.Store.sessionDir(id), "system-prompt.txt")) //nolint:errcheck // Store paths are usable before this is called.
	return path
}

// codexProfile is whether codex runs with the session's own profile, which holds a large prompt: unless lean, whose prompt is
// a file of its own.
func (m Manager) codexProfile(session Session) bool {
	return len(session.SystemPrompt) > inlinePromptLimit && !session.Lean
}

// prepareTurn writes the files a turn's argv or env names: the system prompt when it goes by file, MCP config, pi's
// extensions and opencode's config.
func (m Manager) prepareTurn(session Session) error {
	if session.Harness == "test" {
		return nil
	}
	if len(session.MCPServers) > 0 {
		if err := m.writeMCP(session); err != nil {
			return err
		}
	}
	if session.Lean {
		// A lean prompt replaces the harness's own, so it goes by file even when empty.
		if err := os.WriteFile(m.promptPath(session.ID), []byte(session.SystemPrompt), 0o600); err != nil { // #nosec G703 -- session IDs are generated UUIDs.
			return fmt.Errorf("write system prompt: %w", err)
		}
	}
	if session.Harness == "opencode" {
		return m.writeOpencodeConfig(session)
	}
	if session.Harness == "pi" {
		// Rewritten every turn, so a resumed session registers its model's provider again.
		if session.provider() != nil {
			if err := m.writePiProvider(session); err != nil {
				return err
			}
		}
		if session.Updates != nil {
			if err := m.writePiUpdates(session); err != nil {
				return err
			}
		}
		// pi reads a value naming an existing file as that file, so the prompt always goes by file.
		if session.SystemPrompt == "" {
			return nil
		}
		if err := os.WriteFile(m.promptPath(session.ID), []byte(session.SystemPrompt), 0o600); err != nil { // #nosec G703 -- session IDs are generated UUIDs.
			return fmt.Errorf("write system prompt: %w", err)
		}
		return nil
	}
	if session.Harness == "claude" {
		if len(session.SystemPrompt) <= inlinePromptLimit {
			return nil
		}
		if err := os.WriteFile(m.promptPath(session.ID), []byte(session.SystemPrompt), 0o600); err != nil { // #nosec G703 -- session IDs are generated UUIDs.
			return fmt.Errorf("write system prompt: %w", err)
		}
		return nil
	}
	if !m.codexProfile(session) {
		return nil
	}
	if m.CodexDir == "" {
		return errors.New("codex home is required for large system prompts")
	}
	if err := os.MkdirAll(m.CodexDir, 0o700); err != nil {
		return fmt.Errorf("create codex home: %w", err)
	}
	content := "developer_instructions = " + tomlString(session.SystemPrompt) + "\n"
	path := filepath.Join(m.CodexDir, "harness-"+session.ID+".config.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil { // #nosec G703 -- session IDs are generated UUIDs.
		return fmt.Errorf("write codex profile: %w", err)
	}
	return nil
}

// opencodeRule is an opencode permission rule.
type opencodeRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// writeOpencodeConfig writes the session's opencode.json (OPENCODE_CONFIG), layered over the user's and under the project's,
// every turn: rules that never ask, the system prompt by file, and the model's provider and the updates plugin when set.
func (m Manager) writeOpencodeConfig(session Session) error {
	prompt := m.promptPath(session.ID)
	dir := filepath.Dir(prompt)
	// No share links, and no extra model call to title each new session.
	agents := map[string]any{"title": map[string]bool{"disabled": true}}
	config := map[string]any{
		// No rule means ask, which --auto approves; the rule also overrides opencode's own asks and denials.
		"permissions": []opencodeRule{{Action: "*", Resource: "*", Effect: "allow"}},
		"share":       "disabled", "agents": agents,
	}
	switch {
	case session.Lean:
		// An agent replacing the prompt, whose denied tools are left out of the request; session skills by their link names.
		rules := []opencodeRule{{Action: "*", Resource: "*", Effect: "deny"}}
		if !session.NoTools {
			rules = append(rules, opencodeRule{Action: "shell", Resource: "*", Effect: "allow"}, opencodeRule{Action: "read", Resource: "*", Effect: "allow"},
				opencodeRule{Action: "external_directory", Resource: "*", Effect: "allow"})
		}
		for _, name := range skillNames(session) {
			rules = append(rules, opencodeRule{Action: "skill", Resource: name, Effect: "allow"})
		}
		for _, server := range session.MCPServers {
			rules = append(rules, opencodeRule{Action: server.Name + "_*", Resource: "*", Effect: "allow"})
		}
		agents["harness"] = map[string]any{"mode": "primary", "system": "{file:" + prompt + "}", "permissions": rules}
		config["default_agent"] = "harness"
		config["snapshots"], config["formatter"], config["lsp"], config["automations"] = false, false, false, false
		// The empty OPENCODE_CONFIG_DIR, in place of the user's.
		if err := os.MkdirAll(filepath.Join(dir, "opencode"), 0o750); err != nil {
			return fmt.Errorf("create opencode config dir: %w", err)
		}
	case session.SystemPrompt != "":
		if err := os.WriteFile(prompt, []byte(session.SystemPrompt), 0o600); err != nil { // #nosec G703 -- session IDs are generated UUIDs.
			return fmt.Errorf("write system prompt: %w", err)
		}
		config["instructions"] = []string{prompt}
	}
	if len(session.MCPServers) > 0 {
		config["mcp"] = map[string]any{"servers": opencodeMCPServers(session)}
	}
	if session.provider() != nil {
		config["providers"] = opencodeProviders(session)
	}
	if session.Updates != nil {
		plugin, err := m.writeOpencodeUpdates(session)
		if err != nil {
			return err
		}
		config["plugins"] = []any{plugin}
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("encode opencode config: %w", err)
	}
	return wrap("write opencode config", os.WriteFile(filepath.Join(dir, "opencode.json"), data, 0o600)) // #nosec G703 -- session IDs are generated UUIDs.
}

// claudeConversationExists checks claude's transcript at claudeTranscriptPath.
func (m Manager) claudeConversationExists(cwd, id string) bool {
	if m.ClaudeDir == "" {
		return false
	}
	_, err := os.Stat(m.claudeTranscriptPath(cwd, id)) // #nosec G703 -- id is our UUID, cwd is the session's.
	return err == nil
}

// claudeTranscriptPath is <config dir>/projects/<cwd, non-alphanumerics as '-'>/<id>.jsonl.
func (m Manager) claudeTranscriptPath(cwd, id string) string {
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	project := strings.Map(func(r rune) rune {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return r
		}
		return '-'
	}, cwd)
	return filepath.Join(m.ClaudeDir, "projects", project, id+".jsonl")
}

func (m Manager) lookPath(harness string) error {
	if _, err := exec.LookPath(m.Bins[harness]); err != nil {
		return fmt.Errorf("%w: %s binary %q not found: %w", ErrHarness, harness, m.Bins[harness], err)
	}
	return nil
}

// finish ends the latest turn; the session mirrors its status and error.
func (m Manager) finish(session Session, turn Turn, status Status, turnErr *Error) Session {
	now := time.Now().UTC()
	turn.Status, turn.EndedAt, turn.Error = status, &now, turnErr
	session.Turns[len(session.Turns)-1] = turn
	session.Status, session.Error = status, turnErr
	return session
}

// apply puts the parsed harness output after the turn's user message.
func apply(turn Turn, p parsed) Turn {
	turn.Items = append(turn.Items[:1:1], p.items...)
	turn.Result, turn.Usage = p.result, p.usage
	return turn
}

// runHarness runs argv with env under this process's env and override over it, its stdout parsed as it arrives,
// returning its exit code, the tail of its stderr and how it ended.
func (m Manager) runHarness(ctx context.Context, turn Turn, cwd string, argv, env, override []string, parser *lineParser, raw *sharedWriter) (*int, string, error) {
	// Not tied to ctx: a cancel stops the harness through its escalating signals, not an immediate kill.
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...) //nolint:contextcheck,gosec // argv is the harness command built by command; see above.
	var activity atomic.Int64
	activity.Store(turn.StartedAt.UnixNano())
	var stdout io.Writer = parser
	tail := new(tailBuffer)
	var stderr io.Writer = tail
	if raw != nil {
		stdout, stderr = io.MultiWriter(parser, raw), io.MultiWriter(tail, raw)
	}
	cmd.Dir, cmd.Stdout, cmd.Stderr = cwd, &activityWriter{w: stdout, activity: &activity}, &activityWriter{w: stderr, activity: &activity}
	cmd.Stdin = strings.NewReader(turn.Items[0].Text)
	cmd.Env = append(append(slices.Clone(env), os.Environ()...), override...)
	// Its own process group, so a terminal's interrupt reaches it only through the stop sequence.
	cmd.SysProcAttr = new(syscall.SysProcAttr)
	cmd.SysProcAttr.Setpgid = true
	// Background tools may inherit stdout; stop copying shortly after the harness itself exits.
	cmd.WaitDelay = 2 * time.Second
	runErr := runBounded(ctx, cmd, turn, &activity)
	if cmd.ProcessState == nil {
		return nil, "", runErr
	}
	code := cmd.ProcessState.ExitCode()
	if code < 0 {
		return nil, stderrTail(tail.b), errors.Join(runErr, fmt.Errorf("harness killed: %s", cmd.ProcessState))
	}
	return &code, stderrTail(tail.b), runErr
}

type timeoutError struct{ limit string }

func (e *timeoutError) Error() string { return "harness timeout: " + e.limit + " limit expired" }

type activityWriter struct {
	w        io.Writer
	activity *atomic.Int64
}

func (w *activityWriter) Write(b []byte) (int, error) {
	if len(b) > 0 {
		w.activity.Store(time.Now().UnixNano())
	}
	n, err := w.w.Write(b)
	return n, wrap("write activity output", err)
}

// tailBuffer keeps the end of what is written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(b []byte) (int, error) {
	t.b = append(t.b, b...)
	if len(t.b) > 64<<10 {
		t.b = slices.Clone(t.b[len(t.b)-32<<10:])
	}
	return len(b), nil
}

// sharedWriter serializes the two output streams onto one writer and remembers its first failure.
type sharedWriter struct {
	mu  sync.Mutex
	w   io.Writer
	err error
}

func (s *sharedWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		_, s.err = s.w.Write(b)
	}
	return len(b), nil
}

func (s *sharedWriter) error() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return wrap("write raw harness output", s.err)
}

// runBounded runs cmd until it exits, ctx ends or a limit expires, stopping everything the harness started in the last two cases.
// Byte activity is watched independently of parsing, and inherited output pipes are bounded.
func runBounded(ctx context.Context, cmd *exec.Cmd, turn Turn, activity *atomic.Int64) error {
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start harness: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return errors.Join(errCancelled, stopTree(cmd.Process.Pid), <-done)
		case <-ticker.C:
			now := time.Now()
			limit := ""
			switch {
			case !now.Before(turn.StartedAt.Add(turn.RuntimeLimit)):
				limit = "total-runtime"
			case now.Sub(time.Unix(0, activity.Load())) >= turn.InactivityLimit:
				limit = "inactivity"
			}
			if limit == "" {
				continue
			}
			return errors.Join(&timeoutError{limit: limit}, stopTree(cmd.Process.Pid), <-done)
		}
	}
}

// stopTree interrupts the harness like a user stopping a chat, escalating to SIGKILL, until it and every process it
// started (this process's descendants) are gone.
func stopTree(pgid int) error {
	for _, step := range cancelSteps {
		if err := signalTree(pgid, step.signal); err != nil {
			return err
		}
		if waitFor(func() bool { return !treeRunning() }, step.grace) {
			return nil
		}
	}
	if err := signalTree(pgid, syscall.SIGKILL); err != nil {
		return err
	}
	if !waitFor(func() bool { return !treeRunning() }, killGrace) {
		return errors.New("harness processes survived SIGKILL")
	}
	return nil
}

// signalTree signals each descendant of this process, then the harness's process group.
func signalTree(pgid int, sig syscall.Signal) error {
	members, err := descendants(os.Getpid())
	if err != nil {
		return err
	}
	for _, pid := range members {
		if err = syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("signal descendant: %w", err)
		}
	}
	if err = syscall.Kill(-pgid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("send %s: %w", sig, err)
	}
	return nil
}

// waitFor polls done until it holds or grace passes, reporting whether it held.
func waitFor(done func() bool, grace time.Duration) bool {
	for deadline := time.Now().Add(grace); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

// treeRunning reports whether any descendant of this process is alive.
func treeRunning() bool {
	members, err := descendants(os.Getpid())
	return err != nil || len(members) > 0
}

// outcome decides a finished turn's status from the process result and what the harness reported.
func outcome(session Session, runErr error, exitCode *int, p parsed, stderr string) (Status, *Error) {
	detail := func(msg string) string {
		if stderr == "" {
			return msg
		}
		return msg + ": " + stderr
	}
	switch {
	case exitCode == nil && runErr != nil:
		// A missing binary or working directory will not fix itself; a killed harness may.
		missing := errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, fs.ErrNotExist)
		return StatusFailed, &Error{Message: detail(runErr.Error()), Retriable: !missing}
	case p.err != nil:
		return StatusFailed, p.err
	case *exitCode != 0:
		msg := detail(fmt.Sprintf("%s exited with code %d", session.Harness, *exitCode))
		return StatusFailed, &Error{Message: msg, Retriable: retriable(0, msg)}
	case !p.completed:
		return StatusFailed, &Error{Message: detail(session.Harness + " exited without finishing the turn"), Retriable: true}
	case runErr != nil:
		return StatusFailed, &Error{Message: runErr.Error(), Retriable: true}
	}
	return StatusSucceeded, nil
}

type processInfo struct {
	pid    int
	parent int
	group  int
}

// processTable snapshots live processes; zombies cannot fork or retain output pipes.
func processTable() ([]processInfo, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	var processes []processInfo
	for _, entry := range entries {
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil {
			continue
		}
		stat, readErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat")) // #nosec G304 -- numeric /proc entry.
		end := strings.LastIndex(string(stat), ") ")
		if readErr != nil || end < 0 {
			continue
		}
		fields := strings.Fields(string(stat)[end+2:])
		if len(fields) < 3 || fields[0] == "Z" {
			continue
		}
		parent, parentErr := strconv.Atoi(fields[1])
		group, groupErr := strconv.Atoi(fields[2])
		if parentErr == nil && groupErr == nil {
			processes = append(processes, processInfo{pid: pid, parent: parent, group: group})
		}
	}
	return processes, nil
}

// descendants lists root's live descendants, including orphans a subreaper adopted.
func descendants(root int) ([]int, error) {
	processes, err := processTable()
	if err != nil {
		return nil, err
	}
	included := map[int]bool{root: true}
	for changed := true; changed; {
		changed = false
		for _, process := range processes {
			if !included[process.pid] && included[process.parent] {
				included[process.pid], changed = true, true
			}
		}
	}
	var members []int
	for _, process := range processes {
		if included[process.pid] && process.pid != root {
			members = append(members, process.pid)
		}
	}
	return members, nil
}

// tomlString quotes s for codex's TOML --config values; JSON string escapes are valid TOML basic-string escapes.
func tomlString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}
