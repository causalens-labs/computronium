// Command harness runs a claude, codex, pi, opencode, agy or dsh turn in the foreground and prints its normalized session; see `harness --help`.
package main

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/buildinfo"
	"github.com/causalens-labs/computronium/internal/envconfig"
	"github.com/causalens-labs/computronium/internal/harness"
)

var long = `Run one claude, codex, pi, opencode, agy or dsh turn in the foreground and print the session as JSON.

harness run starts the harness as a child, parses its output as it arrives, records every item in the session store
(HARNESS_DIR, harness.sqlite) and prints the final session on exit. Its id is also logged to stderr when the turn
starts, and --resume ID runs another turn of that session.
SIGINT, SIGTERM or --timeout cancel the turn: the harness and everything it started get SIGINT, then SIGTERM after 2s,
then SIGKILL after 2s, and harness exits 1. Turns expire after 30m without stdout/stderr bytes or 4h total, recording
timed_out and a system_message.
Results are JSON on stdout; errors are {"error","code"} JSON on stderr, plus "session_id" and "retriable" for a
failed or timed out turn.

Exit codes:
  0  success
  1  usage or unexpected error, or the turn was cancelled
  3  unknown session (--resume)
  4  session busy (another run holds it)
  5  harness failure (binary missing, or the turn failed for a non-retriable reason)
  6  turn timed out
  7  run rejected by --rejection-check (its turn records the reply, see run -h); the harness did not run
  75 turn failed transiently (rate limit, overload, server or transport error): retry later
A turn a credential proxy refused for a placeholder in its model request (e.g. printed by env) has error JSON code
credential_placeholder: exit 75 for pi, whose sessions scrub placeholders (as $VAR) from tool output and every
request, so a retry goes through; exit 5 for the other harnesses, whose session keeps it, so --resume-latest starts a new
session instead. With --upload-to-compc the posted elements have placeholders replaced the same way.

` + envconfig.Help[config]()

const example = `  harness run --harness claude --model haiku --system-prompt 'Be terse.' 'Say hi' > session.json
  compc secrets exec --model-providers -- harness run --models models.json --model default 'Say hi'   # a models.json model by key
  id=$(jq -r .id session.json)
  harness run --resume "$id" 'And again'
  echo 'a long message' | harness run --harness codex --model gpt-5 -`

type config struct {
	Inactivity time.Duration `env:"HARNESS_INACTIVITY_TIMEOUT" envDefault:"30m" help:"Positive inactivity limit per turn"`
	Runtime    time.Duration `env:"HARNESS_RUNTIME_TIMEOUT" envDefault:"4h" help:"Positive total runtime limit per turn"`
	Dir        string        `env:"HARNESS_DIR"        helpDefault:"~/.harness"           help:"Session state directory"`
	Claude     string        `env:"HARNESS_CLAUDE_BIN" envDefault:"claude"              help:"claude executable"`
	Codex      string        `env:"HARNESS_CODEX_BIN"  envDefault:"codex"               help:"codex executable"`
	Pi         string        `env:"HARNESS_PI_BIN"     envDefault:"pi"                  help:"pi executable"`
	Opencode   string        `env:"HARNESS_OPENCODE_BIN" envDefault:"opencode"        help:"opencode executable"`
	Agy        string        `env:"HARNESS_AGY_BIN"    envDefault:"agy"                 help:"agy (Antigravity CLI) executable"`
	Dsh        string        `env:"HARNESS_DSH_BIN"    envDefault:"dsh"                 help:"dsh (DeepSeek Harness) executable"`
	CodexDir   string        `env:"CODEX_HOME" help:"codex config directory (default ~/.codex); large prompts use file-based profiles"`
	// Read so a retried first turn resumes the transcript claude saved before it crashed.
	ClaudeDir       string `env:"CLAUDE_CONFIG_DIR" help:"claude config directory (default ~/.claude); its skills/ gets claude sessions' skill links"`
	SkillsDir       string `env:"HARNESS_SKILLS_DIR" help:"dir --skills slugs resolve in (default ~/.harness/skills)"`
	CapabilitiesDir string `env:"HARNESS_CAPABILITIES_DIR" envDefault:"/etc/capabilities" help:"dir of capabilities whose */capability.json skills --capability-skills adds and MCP servers --capability-mcp runs"`
	// The lane run --upload-to-compc posts to.
	CompcURL   string `env:"COMPC_URL"   help:"Computronium base URL, for --upload-to-compc"`
	CompcToken string `env:"COMPC_TOKEN" help:"the lane run's worker token (cwt_...), for --upload-to-compc and its MCP connections"`
	// A --rejection-check callback's --models, which harness decide defaults to.
	Models string `env:"HARNESS_MODELS" help:"harness decide's --models when it is unset"`
	// Set by --sub-agent for its harness, so a sub-agent cannot start one.
	SubAgent bool `env:"HARNESS_SUB_AGENT" help:"set in a --sub-agent run's harness, where --sub-agent is refused"`
	// Set when --sub-agent re-ran itself under compc secrets exec, so it does so once.
	SubAgentSecrets bool `env:"HARNESS_SUB_AGENT_SECRETS" help:"set when --sub-agent already re-ran under compc secrets exec --model-providers"`
	// The worker's SOP files, whose models.json --sub-agent defaults --models to.
	SOPDir string `env:"COMPC_SOP_DIR" help:"a worker's SOP dir, whose models.json is --sub-agent's default --models"`
}

// exitError carries an exit code chosen by the command rather than by the error type, and the session whose turn failed.
type exitError struct {
	code    int
	name    string // the error JSON's code, default harness_failure
	err     error
	session *harness.Session
	quiet   bool // no error JSON on stderr, for an exit code that is an answer (harness decide)
}

func (e exitError) Error() string { return e.err.Error() }

func (e exitError) Unwrap() error { return e.err }

//go:embed CHANGELOG.md
var changelog []byte

func main() {
	err := newRoot().Execute()
	if err == nil {
		return
	}
	code, name := exitCode(err)
	if exit, ok := errors.AsType[exitError](err); ok && exit.quiet {
		os.Exit(code)
	}
	line := map[string]any{"error": err.Error(), "code": name}
	if exit, ok := errors.AsType[exitError](err); ok && exit.session != nil {
		line["session_id"] = exit.session.ID
		if exit.session.Error != nil {
			line["retriable"] = exit.session.Error.Retriable
		}
	}
	b, encErr := json.Marshal(line)
	if encErr != nil {
		os.Exit(1)
	}
	if _, printErr := fmt.Fprintln(os.Stderr, string(b)); printErr != nil {
		os.Exit(1)
	}
	os.Exit(code)
}

func exitCode(err error) (int, string) {
	var exit exitError
	switch {
	case errors.As(err, &exit):
		return exit.code, cmp.Or(exit.name, "harness_failure")
	case errors.Is(err, harness.ErrUnknownSession):
		return 3, "unknown_session"
	case errors.Is(err, harness.ErrBusy):
		return 4, "busy"
	case errors.Is(err, harness.ErrHarness):
		return 5, "harness_failure"
	}
	return 1, "error"
}

func newRoot() *cobra.Command {
	var manager harness.Manager
	var cfg config
	root := &cobra.Command{
		Use: "harness", Short: "Run one claude, codex, pi, opencode, agy or dsh turn in the foreground and print its normalized session.", Long: long,
		Example: example, Version: buildinfo.String("harness", changelog), SilenceErrors: true, SilenceUsage: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetVersionTemplate("{{.Version}}\n")
	// Parsing in a pre-run keeps -h and --version independent of the environment.
	root.PersistentPreRunE = func(*cobra.Command, []string) error {
		var err error
		if cfg, err = env.ParseAs[config](); err != nil {
			return fmt.Errorf("parse environment: %w", err)
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("locate home directory: %w", err)
		}
		for dir, fallback := range map[*string]string{&cfg.Dir: ".harness", &cfg.ClaudeDir: ".claude", &cfg.CodexDir: ".codex", &cfg.SkillsDir: ".harness/skills"} {
			if *dir == "" {
				*dir = filepath.Join(home, fallback)
			}
		}
		self, err := os.Executable()
		if err != nil {
			return fmt.Errorf("locate harness executable: %w", err)
		}
		manager = harness.Manager{
			Limits:    &harness.Limits{Inactivity: cfg.Inactivity, Runtime: cfg.Runtime},
			Store:     harness.Store{Dir: cfg.Dir},
			Bins:      harnessBins(cfg, self),
			Self:      self,
			ClaudeDir: cfg.ClaudeDir, CodexDir: cfg.CodexDir, AgyDir: filepath.Join(home, ".gemini"), SkillsDir: cfg.SkillsDir, CapabilitiesDir: cfg.CapabilitiesDir,
			SkillLinks: nil,
			Logger:     slog.New(slog.NewJSONHandler(os.Stderr, nil)),
		}
		manager.SkillLinks = manager.DefaultSkillLinks(home)
		return nil
	}
	root.AddCommand(runCommand(&manager, &cfg), updatesHookCommand(&manager), testHarnessCommand(), decideCommand(&cfg))
	return root
}

// harnessBins maps each harness to its executable: cfg's, or this executable for the test harness.
func harnessBins(cfg config, self string) map[string]string {
	return map[string]string{
		"claude": cfg.Claude, "codex": cfg.Codex, "pi": cfg.Pi, "opencode": cfg.Opencode, "agy": cfg.Agy, "dsh": cfg.Dsh, harness.TestHarness: self,
	}
}

func runCommand(manager *harness.Manager, cfg *config) *cobra.Command {
	var request harness.Request
	var updates harness.Updates
	var check harness.Check
	var inputFile, traceTo, logTo, models, mcpServers, mcpSecretsCommand string
	var cleanup, template, resumeLatest, upload, subAgent bool
	var timeout time.Duration
	var reject rejection
	var rejectionFile, rejectionContext string
	// rejected is the run's rejection, set by its gate.
	var rejected *harness.Rejection
	cmd := &cobra.Command{
		Use:   "run [--harness NAME] --model MODEL [--models FILE] [--skills SLUG|PATH,...] [--capability-skills] [--capability-mcp] [--mcp-servers CMD] [--mcp-secrets-command CMD] [--lean [--no-tools]] [--effort LEVEL] [--max-tokens N] [--file PATH [--cleanup]] [--template] [--resume ID | --resume-latest [--resume-max-context TOKENS] [--resume-max-age DURATION] [--resume-message TEXT]] [--updates CMD [--updates-interval D] [--updates-max-turns N]] [--check CMD [--check-max-turns N] [--check-failed CMD]] [--rejection-check FILE [--rejection-context CMD]] [--sub-agent] [MESSAGE|-]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Run one turn in the foreground and print the session (with its id) when it ends",
		Long: `Run a turn with a positional message (or - for stdin), or --file PATH, and print the session as JSON when it ends.
The file is a JSON object with optional string fields message and system_prompt.
Unknown, repeated, null or non-string fields are rejected. A field cannot also be
supplied on the CLI, even if empty. Other CLI and environment settings still apply.
--cleanup requires --file; it removes input only after error-free execution,
regardless of task completion. Failed or cancelled executions retain input.
Deletion failures are reported separately on stderr and do not change the result.
--resume ID runs another turn of that session, in the same harness conversation; the session's own harness, model,
system prompt, working directory, skills, MCP servers and --lean apply, so those flags are rejected with it. --effort sets the
effort of this and later turns, else the session's applies. Only one run holds a session at a time (exit 4).
--models FILE makes --model KEY a key of FILE, a JSON object of models ({KEY: {"model_provider": {"type", "extra"}, "id",
"params", "harness"}}, a Computronium worker's models.json), run on --harness or, when it is empty, the model's harness, else the
provider's native one (anthropic claude, openai codex, google and openai-compatible pi; agy runs google's). The harness gets the model id (provider/id for pi, opencode and dsh), its effort
param as --effort (--effort is then refused) and, for an openai-compatible provider on pi, opencode or dsh, a provider "custom"
registered per session, its key read from the env key the provider's api_key_env names and its headers' $NAME values likewise. No key is checked: the env configures
the harness's auth (compc secrets exec --model-providers adds a worker's), and a missing key fails the turn with the harness's auth
error. For codex, OPENAI_BASE_URL becomes its openai_base_url config. A "kind": "decision" model of FILE never runs as
--model: it is called by its key, e.g. by the rejection check. The session keeps the env and provider (model_config, its dir's model.json), so its later turns run as it started, except the effort: a resumed run takes the run's. Without --models,
--model is passed to the harness as is; dsh takes only a --models openai-compatible model.
--resume-latest resumes the newest session in the store (by creation) matching the harness, model (after --models) and
model_config given, when the policy allows, else starts a new session from this run's own --harness/--model/--system-prompt/--skills/--lean/--effort/--cwd. A
session qualifies when it has a harness conversation to continue, matches --harness and --model when
given, was started with --lean exactly when this run is, its saved claude transcript still exists and, with --capability-mcp, it runs the MCP servers a new one would. --resume-max-context TOKENS refuses a session whose latest turn's
context_tokens is above it (unset or 0: no limit; unrecorded never blocks), and --resume-max-age DURATION one whose latest
turn ended longer ago (unset: no limit). context_tokens is the context window use after the turn, reported by claude, pi,
opencode, agy and dsh and estimated for codex. A resumed run ignores the new-session flags but --effort (or the --models effort param),
which it runs at when set, runs the session as it was otherwise and takes --resume-message as its
message, else MESSAGE; a new session takes MESSAGE only, so --resume-message alone suffices when resuming is certain. --template
expands only the message used. One JSON log line on stderr says "resuming session" or "starting new session" and why (none found, no conversation,
transcript missing, lean changed, mcp servers changed, too large, too old). It excludes --resume; never passing it is the "never" policy. A
resume needs HARNESS_DIR and the harness's own dirs (~/.claude, ~/.codex, ~/.pi, ~/.gemini for agy; opencode's database and dsh's home are in the session dir) together.
--skills takes skill slugs in HARNESS_SKILLS_DIR, or a path to a skill dir (with a slash); a new session then replaces
every symlink in the harness's own skills dir (CLAUDE_CONFIG_DIR/skills, ~/.agents/skills for codex, pi, opencode and dsh, ~/.gemini/config/skills for agy) with links to
its skills, leaving real skill dirs alone; a resume links them again. Each turn sees the skills as they are on disk.
dsh takes no underscores in a skill's name, so it gets setup_interview as setup-interview.
--capability-skills (new sessions) adds after them each skills[].path of every HARNESS_CAPABILITIES_DIR/*/capability.json,
in dir name order. An unreadable manifest, a path that is not an absolute skill dir, or a name another skill has warns on
stderr and is skipped; a missing dir adds nothing.
--capability-mcp (new sessions) runs every mcp_servers[] server of every HARNESS_CAPABILITIES_DIR/*/capability.json,
each turn of the session (kept in its dir's mcp-servers.json). Each gets its env plus, by name and never by value, each
key of its capability's secrets set in the run's env (a lane run's has its credential bundles' placeholders, and
compc secrets exec adds env bundles: run.sh's --model-providers only the model providers'): claude by an
--mcp-config file, codex by --config mcp_servers.NAME (env_vars), pi by an extension in the session dir registering them
with direct exposure, opencode by its session config (codemode off), agy by the session's own agent
(~/.gemini/config/agents/harness-ID.md, which also holds its system prompt and tools, inheriting none of the user's
servers), dsh by its session overlay. Only codex and dsh limit a server to those keys (dsh passes the rest of the env
without names holding KEY, TOKEN, SECRET or PASSWORD): claude, pi, opencode and agy servers inherit the run's whole env, so
they see every secret in it. --mcp-secrets-command CMD (new sessions)
runs a stdio server whose secret keys the env lacks as CMD KEY,... -- COMMAND, so it reads them itself and no other
process sees them; codex and dsh then also pass it the COMPC_*, XDG_STATE_HOME and SSL_CERT_* keys CMD needs: lane runs give 'compc secrets exec --missing-ok --keys'. A remote server (url, headers)
gets each header naming a secrets key (${KEY} or Authorization's Bearer ${KEY}) set in the run's env by name too: ${KEY}
for claude and pi, {env:KEY} for opencode, env_http_headers or bearer_token_env_var for codex, process.env.KEY for dsh; agy expands none, so its
agent file holds the key's value (in a lane run, the credential placeholder). Names keep letters,
digits, _ and -, other characters become _. A server without a command or valid url and headers, or named like an
earlier one, warns on stderr and is skipped. --lean keeps them: pi's built-in MCP support and its mcp__NAME__* tools are
added back, and opencode's lean agent allows NAME_* tools.
--mcp-servers CMD (new sessions) runs CMD once like --updates' and adds the servers its stdout gives as a JSON array of
{name, command, env, url, headers, secrets} after them, whether or not --capability-mcp is set; a failing CMD, bad JSON or
an invalid or duplicate server fails the run. Computronium's lane runs use 'compc self mcp-servers' for their granted connections.
--lean (new sessions) is for turns that are not coding work, like a chat reply: --system-prompt replaces the harness's
own coding-agent prompt instead of being appended to it (agy's always replaces part of its own prompt), the tools are a shell and file reading (plus what skills
need), and nothing ambient loads: no context files (AGENTS.md, CLAUDE.md), project settings, bundled skills, web
search or claude's other MCP servers. The session's --skills and --capability-mcp servers still apply. It cuts a simple turn from 15-20k input tokens to 1-7k on claude
and codex. dsh has no lean mode and fails such a turn. Every run, lean or not, turns off the harness's telemetry and update
and version checks. dsh takes --system-prompt as its home's AGENTS.md, the first of the instruction files it loads.
--max-tokens N caps the model's output tokens per response for this run: claude by CLAUDE_CODE_MAX_OUTPUT_TOKENS, pi,
opencode and dsh as the output limit of the custom provider a --models openai-compatible model registers. codex and agy have no cap, and pi
and opencode built-in models take their own catalog's: those warn on stderr and run uncapped.
--no-tools (new sessions, with --lean) gives the model no tools at all, but agy's manage_task (no skills or MCP servers either) and links no skills, for a one-shot answer such as
a thread title; the harness's skills dir is left alone, so it can run beside another session.

--template replaces each {{sh: CMD}} in the message and system prompt (CMD is everything up to the next }}) with
CMD's stdout, trailing newlines trimmed and cut at 128 KiB with a note; {{{{ is a literal {{ and any other {{ is an
error. Each CMD runs once, in order, before the turn, with /bin/sh -c in --cwd (default current) and the run's env, and
its output is not expanded again. A CMD that exits non-zero or runs past 60s expands to a note telling the model it
failed and to tell the user, so the turn still runs.
HARNESS_PREVIOUS_PROMPT_AT is, for a session resumed by --resume-latest, when its last run's message was built (RFC 3339),
and empty otherwise, so a CMD can print only what changed since (compc memory show --changed-since).
  harness run --harness pi --model M --template "The diff:

  {{sh: git diff HEAD~1}}

  Review it."
--trace-to PATH writes the final session JSON to a file, and --log-to PATH the harness's raw stdout and stderr as they
arrive; a write failure warns on stderr and keeps the exit code. --timeout cancels the run, with any --updates turns, after that long
(default: only the runtime limit applies).
--upload-to-compc posts the turn into the lane run of COMPC_TOKEN (compc lanes emit) as it runs: each assistant message as a
text element, its plaintext reasoning (pi, opencode, dsh) as a thinking element (claude's thinking has no text: a claude thinking block with text is a mislabelled reply and posts as text) and each tool call as a tool_call element with name, input and tool_id when it starts, its output and is_error added when it ends (posted whole when the harness reports it only finished); a claude subagent's elements also carry parent, the
tool_id of the call that spawned it. Uploads are best effort and never fail the turn: a failed post is retried in order (1s doubling to 30s, an Idempotency-Key per element so Computronium
writes it once; a 4xx but 408 and 429 drops it), and after the turn the rest gets 15s, even when cancelled; what is left is an upload_incomplete warning on stderr, keeping the exit
code. The run's exit 0 checkpoints the elements.
--updates CMD hands new lane events to the model while the run works, for any harness, new session or resumed. CMD (e.g.
compc lanes updates) runs with /bin/sh -c in the session's cwd and the run's env, for at most 30s; a failure or timeout
counts as no output, and is logged to stderr only when CMD ran after a turn. At a tool boundary of the main agent (not a
subagent) it runs at most once per
--updates-interval (default 2s, a flocked ID/updates-checked file in HARNESS_DIR), and its output reaches the model: pi, opencode and dsh as a user message (an extension or
plugin in the session dir), claude and codex as PostToolUse hook context, agy as a user message from a PreInvocation hook, which --lean turns off. The hooks run harness updates-hook. After each
turn that succeeds CMD always runs, and its output is the message of another turn of the session, at most
--updates-max-turns (default 5) more. Every update delivered is recorded in the session as a user item.
--check CMD makes done a command: after a turn succeeds and no updates are pending (they go first), CMD runs with
/bin/sh -c in the session's cwd and the run's env, for at most 5m (a timeout fails the check). Exit 0 ends the run.
Otherwise its stdout and stderr (trimmed, the last 8 KiB, or a note of its exit status when empty) are the message of
another turn, after which updates drain and CMD runs again, for at most --check-max-turns (default 3) such turns. When it
still fails after them, a stderr line says so and --check-failed CMD runs once (at most 30s) with the last output on stdin and
HARNESS_SESSION_ID and HARNESS_CHECK_TURNS set; its failure is only logged, and the run still exits 0. A check exiting 2
cannot work (e.g. misconfigured): its output is the message of one more turn, then the run ends with no further check
and no --check-failed. The printed session has check: {passed, broken, turns (extra turns it caused), output (the last
failing output)}. No check follows a
failed, cancelled or timed out turn.
  harness run --harness claude --model sonnet --check 'go test ./... 2>&1 | tail -50' \
    --check-failed 'cat > check-failed.txt' 'Fix the failing tests'
--sub-agent runs the turn as a sub-agent of the agent that runs it, e.g. a claude session asking a codex model:
stdout is the last turn's final reply alone, and stderr ends with a JSON line {"msg": "sub-agent ended", "session_id", "usage"}
(this run's turns summed; cost_usd only from claude), so --resume ID --sub-agent asks a follow-up. Errors and exit codes
are as above. Its sessions live in HARNESS_DIR/subagents, so the parent's --resume-latest never picks one, and it leaves
the harnesses' skills dirs as the parent linked them. --models defaults to $COMPC_SOP_DIR/models.json, a worker's own, so
--model is one of its keys and a new session's --effort is refused. In a lane run (COMPC_URL, COMPC_TOKEN) it first re-runs itself under compc secrets exec --model-providers, once
(HARNESS_SUB_AGENT_SECRETS=1 marks it), for the provider keys the agent's own env lacks (claude removes its key from its tools').
When compc fails there, its plain error and exit code are the run's, no element is posted and --timeout does not apply yet.
With COMPC_URL and COMPC_TOKEN set (a lane run's env), it posts a subagent tool_call element to the lane run (input:
harness, model, resume, message; output: the reply, or the error), and every element of its turn as with
--upload-to-compc but with that call's tool_id as parent, a claude Task's included, so the UI nests them all right under it and none posts as the worker's
reply. Its harness gets HARNESS_SUB_AGENT=1, under which --sub-agent is refused: sub-agents are one level deep.
--resume-latest, --updates, --rejection-check, --rejection-context, --skills, --capability-skills and --upload-to-compc are refused with it.
  git diff | harness run --sub-agent --model gpt-6-3-astra-high --lean --system-prompt 'Review the diff.' -
--rejection-check FILE gates the run before its first turn. FILE is YAML, strictly parsed:
  question: Does the user ask for medical advice?  # required, the yes/no question about the conversation
  threshold: 0.2                                   # default 0.5, P(yes) above it rejects; above 0 and below 1
  reply: This is not permitted with this model.    # default "This request was rejected by a pre-run check."
  callback: CMD                                    # optional, runs when the question passes
  transcript: messages                             # default; full adds tool calls and results
  model: decide                                    # the decision model's key in --models, default its only one
The decision model gets the question about the conversation so far, the session's user messages and assistant replies
(plus tool calls and results with transcript: full) and the run's message (after --template and --resume-message) as plain
text, cut from the start to about 200k tokens. --rejection-context CMD replaces that text with CMD's stdout, cut likewise
and with no message appended (it is expected to hold the new message already, e.g. a lane's trailing transcript); CMD runs
like the callback but with empty stdin, and a CMD that fails, exits non-zero, times out or prints nothing fails the check.
P(yes) above threshold rejects the run. The callback then runs with
/bin/sh -c in the session's cwd, the same text on stdin, the run's env plus HARNESS_SESSION_ID and HARNESS_MODELS
(--models, which harness decide defaults to), for at most 60s: exit 0 allows the run, exit 1 rejects it, its trimmed
stderr (else reply) being the reply. A rejected run never starts the harness: its turn records the message, a system message saying why and the reply, which prints and uploads as the turn's
assistant message, and the run exits 7 with no --updates or --check turns (error JSON code rejected, or
rejection_check_failed when the check failed). With --upload-to-compc a rejected run also posts a rejected element
whose text is the note, the reason, which closes the lane's thread; a failed check posts none. The harness's own conversation
never gets the turn, so later turns' model does not see it, and --resume-latest passes over a session whose turns were
all rejected. A check that fails rejects too, with a reply saying so: an unreadable or invalid FILE, no --models, a
model: that is not a decision model of --models (or no model: when --models has none or several), an API error, a
timeout, a failing --rejection-context, or a callback that cannot run or exits other than 0 or 1 (127 for a typo, 2 for a failed harness decide). Its
error, the callback's stderr included, goes only to stderr and the turn's system message. A google provider's decision
model is called on the Gemini Decisions API with GEMINI_API_KEY, an openai-compatible one on {base_url}/systemone with
its api_key_env, read from the run's env. With --resume ID, --models is allowed with --rejection-check, for its model. A JSON log line on stderr gives the check's p_yes, latency and reason;
harness decide asks a question on its own, e.g. as the callback, or several typed ones as JSON with --questions FILE. The check is a filter, not a security boundary: whoever can edit FILE, or
the harness binary, can drop it.
  harness run --models models.json --model default --rejection-check rejection_check.yaml "$message"
  harness run ... --rejection-check rejection_check.yaml --rejection-context "compc lanes transcript --no-tools --max-bytes 100000"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cleanup && inputFile == "" {
				return errors.New("--cleanup requires --file")
			}
			var up *uploader
			if subAgent {
				var err error
				if up, err = setUpSubAgent(cmd, manager, *cfg, &models, request); err != nil {
					return err
				}
			} else if upload {
				var err error
				if up, err = newUploader(*cfg); err != nil {
					return err
				}
			}
			if updates.Cmd != "" {
				request.Updates = &updates
			} else if cmd.Flags().Changed("updates-interval") || cmd.Flags().Changed("updates-max-turns") {
				return errors.New("--updates-interval and --updates-max-turns require --updates")
			}
			if check.Cmd != "" {
				request.Check = &check
			} else if cmd.Flags().Changed("check-max-turns") || cmd.Flags().Changed("check-failed") {
				return errors.New("--check-max-turns and --check-failed require --check")
			}
			if request.NoTools && (!request.Lean || request.Resume != "" || resumeLatest || len(request.Skills) > 0 || request.CapabilitySkills || request.CapabilityMCP || mcpServers != "") {
				return errors.New("--no-tools requires --lean and a new session without skills or MCP servers")
			}
			if !resumeLatest && (cmd.Flags().Changed("resume-max-context") || cmd.Flags().Changed("resume-max-age") || cmd.Flags().Changed("resume-message")) {
				return errors.New("--resume-max-context, --resume-max-age and --resume-message require --resume-latest")
			}
			request.ResumeLatest = resumeLatest
			// A run that may resume can take its message from --resume-message alone; a new session then fails without one.
			optional := resumeLatest && request.ResumeMessage != ""
			if err := startInput(cmd, args, inputFile, optional, &request); err != nil {
				return err
			}
			if request.Resume != "" {
				for _, name := range []string{"harness", "model", "models", "system-prompt", "cwd", "skills", "capability-skills", "capability-mcp", "mcp-servers", "lean"} {
					// --models then only gives the rejection check's decision model.
					if cmd.Flags().Changed(name) && (name != "models" || rejectionFile == "") {
						return fmt.Errorf("--%s cannot be combined with --resume: the session keeps its own", name)
					}
				}
				if request.SystemPrompt != "" {
					return errors.New("system_prompt in --file cannot be combined with --resume: the session keeps its own")
				}
			} else if request.Cwd == "" {
				var err error
				if request.Cwd, err = os.Getwd(); err != nil {
					return fmt.Errorf("get working directory: %w", err)
				}
			}
			if err := harness.BecomeSubreaper(); err != nil {
				return err
			}
			ctx, stop := interruptible(cmd.Context())
			defer stop()
			if timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeoutCause(ctx, timeout, fmt.Errorf("--timeout %s elapsed", timeout))
				defer cancel()
			}
			var err error
			if models != "" && request.Resume == "" {
				if request, err = harness.UseModels(request, models); err != nil {
					return err
				}
			}
			request.MCPSecretsCommand = strings.Fields(mcpSecretsCommand)
			if mcpServers != "" && request.Resume == "" {
				if request.MCPServers, err = harness.CommandMCPServers(ctx, mcpServers, request.Cwd); err != nil {
					return err
				}
			}
			if request, err = manager.ResolveResume(request); err != nil {
				return err
			}
			if template {
				if err = expandRequest(ctx, &request); err != nil {
					return err
				}
			}
			var hooks harness.Hooks
			if logTo != "" {
				f, openErr := os.OpenFile(logTo, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) // #nosec G304 -- the caller's own output file.
				if openErr != nil {
					warnLine(cmd.ErrOrStderr(), "trace_failed", fmt.Errorf("open --log-to: %w", openErr))
				} else {
					defer f.Close() //nolint:errcheck // best-effort raw log.
					hooks.Raw = f
				}
			}
			if up != nil {
				up.start(ctx)
				hooks.Events, hooks.HarnessSessionID, hooks.NewSession = up.event, up.sessionID, up.newSession
			}
			if rejectionFile != "" {
				reject.check, reject.err = loadRejectionCheck(rejectionFile)
				if reject.err == nil {
					reject.client, reject.err = decisionClient(models, reject.check.Model)
				}
				reject.logger, reject.stderr = manager.Logger, cmd.ErrOrStderr()
				if models != "" {
					reject.models, _ = filepath.Abs(models) //nolint:errcheck // a relative path fails only without a cwd, as the run does.
				}
				reject.contextCmd = rejectionContext
				request.Gate = func(ctx context.Context, s harness.Session, message string) *harness.Rejection {
					rejected = reject.gate(ctx, s, message)
					return rejected
				}
			} else if rejectionContext != "" {
				return errors.New("--rejection-context requires --rejection-check")
			}
			if subAgent && up != nil {
				up.startSubAgent(request)
			}
			started := time.Now()
			session, err := manager.Run(ctx, request, hooks)
			cause := context.Cause(ctx)
			if subAgent && up != nil {
				up.endSubAgent(session, cmp.Or(err, turnOutcome(session, cause)))
			}
			if rejected != nil && !rejected.Failed && up != nil && session.ID != "" {
				up.rejected(rejected.Note)
			}
			if upErr := up.wait(); upErr != nil {
				warnLine(cmd.ErrOrStderr(), "upload_incomplete", upErr)
			}
			if session.ID == "" {
				return err
			}
			if traceTo != "" {
				if writeErr := writeFile(traceTo, func(w io.Writer) error { return printSession(w, "")(session, nil) }); writeErr != nil {
					warnLine(cmd.ErrOrStderr(), "trace_failed", fmt.Errorf("write --trace-to: %w", writeErr))
				}
			}
			if err != nil {
				warnLine(cmd.ErrOrStderr(), "record_failed", err)
			}
			show := printSession(cmd.OutOrStdout(), "  ")
			if subAgent {
				show = func(s harness.Session, _ error) error {
					return printSubAgent(cmd.OutOrStdout(), cmd.ErrOrStderr(), s, started)
				}
			}
			if printErr := show(session, nil); printErr != nil {
				return printErr
			}
			outcomeErr := turnOutcome(session, cause)
			if cleanup && outcomeErr == nil {
				cleanupInput(cmd.ErrOrStderr(), inputFile)
			}
			if outcomeErr == nil && rejected != nil {
				return rejectedError(session, *rejected)
			}
			return outcomeErr
		},
	}
	cmd.Flags().StringVar(&inputFile, "file", "", "JSON file containing message and/or system_prompt")
	cmd.Flags().BoolVar(&cleanup, "cleanup", false, "remove --file after successful execution")
	cmd.Flags().BoolVar(&template, "template", false, "expand {{sh: CMD}} in the message and system prompt to CMD's output")
	cmd.Flags().StringVar(&traceTo, "trace-to", "", "write the final session JSON to this file")
	cmd.Flags().StringVar(&logTo, "log-to", "", "write the harness's raw stdout and stderr to this file as they arrive")
	cmd.Flags().BoolVar(&upload, "upload-to-compc", false, "post a new session's start (new_session: tools and the system prompt after --template expansion, so a secret a {{sh:}} command prints lands in the trace), assistant messages, thinking and tool calls (started, then their result) to the lane run of COMPC_URL and COMPC_TOKEN as they arrive")
	cmd.Flags().StringVar(&request.Resume, "resume", "", "ID of the session to run another turn of")
	cmd.Flags().BoolVar(&subAgent, "sub-agent", false, "run as an agent's sub-agent: print only the final reply, keep sessions in HARNESS_DIR/subagents and upload under a subagent tool call (see above)")
	cmd.Flags().BoolVar(&resumeLatest, "resume-latest", false, "resume the latest session if the --resume-* limits allow, else start a new one from this run's flags")
	cmd.MarkFlagsMutuallyExclusive("resume", "resume-latest")
	cmd.Flags().Int64Var(&request.ResumeMaxContext, "resume-max-context", 0, "with --resume-latest, start a new session when the latest one's context_tokens exceed this (0: no limit)")
	cmd.Flags().DurationVar(&request.ResumeMaxAge, "resume-max-age", 0, "with --resume-latest, start a new session when the latest one's last turn ended longer ago than this (0: no limit)")
	cmd.Flags().StringVar(&request.ResumeMessage, "resume-message", "", "with --resume-latest, the message when resuming (MESSAGE is then only for a new session)")
	cmd.Flags().StringVar(&updates.Cmd, "updates", "", "shell command whose output (new lane events) reaches the model at tool boundaries and after each turn")
	cmd.Flags().DurationVar(&updates.Interval, "updates-interval", 2*time.Second, "with --updates, the least time between tool-boundary checks")
	cmd.Flags().IntVar(&updates.MaxTurns, "updates-max-turns", 5, "with --updates, the most extra turns a run takes for updates found after a turn")
	cmd.Flags().StringVar(&check.Cmd, "check", "", "shell command that must exit 0 for the run to end; its output is the message of another turn otherwise")
	cmd.Flags().IntVar(&check.MaxTurns, "check-max-turns", 3, "with --check, the most extra turns a run takes for a failing check")
	cmd.Flags().StringVar(&check.Failed, "check-failed", "", "with --check, shell command run once when the check still fails after --check-max-turns, the last output on stdin")
	cmd.Flags().StringVar(&rejectionFile, "rejection-check", "", "YAML file of a yes/no question the decision model answers about the conversation before the run, rejecting it on yes (see above)")
	cmd.Flags().StringVar(&rejectionContext, "rejection-context", "", "with --rejection-check, shell command whose stdout is the conversation the check reads instead of the session's (see above)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "cancel the run, with any --updates turns, after this long (default: the runtime limit applies)")
	cmd.Flags().StringVar(&request.Harness, "harness", "", harness.HarnessList+" (required for a new session, unless --models gives the model's or the provider's native one; empty is unset)")
	cmd.Flags().StringVar(&request.Model, "model", "", "a key of --models, else a model passed to the harness as is (required for a new session)")
	cmd.Flags().StringVar(&models, "models", "", "JSON file of models by key (a worker's models.json) that --model picks from (new sessions)")
	cmd.Flags().StringVar(&request.SystemPrompt, "system-prompt", "", "instructions appended to the harness system prompt (with --lean, replacing it)")
	cmd.Flags().StringVar(&request.Cwd, "cwd", "", "working directory of the harness (default current)")
	cmd.Flags().StringSliceVar(&request.Skills, "skills", nil, "comma-separated skill slugs in HARNESS_SKILLS_DIR or paths to skill dirs (repeatable)")
	cmd.Flags().BoolVar(&request.CapabilitySkills, "capability-skills", false, "also add the skills of the capabilities in HARNESS_CAPABILITIES_DIR (new sessions)")
	cmd.Flags().BoolVar(&request.CapabilityMCP, "capability-mcp", false, "run the MCP servers of the capabilities in HARNESS_CAPABILITIES_DIR, with their secrets set in the env (new sessions)")
	cmd.Flags().StringVar(&mcpSecretsCommand, "mcp-secrets-command", "", "command prefixing a stdio MCP server whose secret keys the env lacks, followed by KEY,... -- COMMAND (new sessions)")
	cmd.Flags().StringVar(&mcpServers, "mcp-servers", "", "shell command printing a JSON array of further MCP servers to run (new sessions)")
	cmd.Flags().BoolVar(&request.Lean, "lean", false, "replace the harness's coding-agent prompt, tools and ambient context with --system-prompt, a shell and file reading")
	cmd.Flags().Int64Var(&request.MaxTokens, "max-tokens", 0, "cap the model's output tokens per response: claude CLAUDE_CODE_MAX_OUTPUT_TOKENS, pi, opencode and dsh a custom provider's model limit; codex, agy and built-in pi or opencode models warn (0: unset)")
	cmd.Flags().BoolVar(&request.NoTools, "no-tools", false, "with --lean, give the model no tools (agy keeps manage_task) and link no skills (new sessions without skills or MCP servers)")
	cmd.Flags().StringVar(&request.Effort, "effort", "", "reasoning effort passed verbatim: claude --effort, codex model_reasoning_effort, pi --thinking, opencode --model M#EFFORT, agy --effort, dsh its provider's reasoning level (default the harness's, on a resume the session's; with --models, the model's effort param)")
	return cmd
}

func updatesHookCommand(manager *harness.Manager) *cobra.Command {
	var id, kind, event string
	cmd := &cobra.Command{
		Use: "updates-hook --session ID --kind pi|opencode|dsh|claude|codex|agy --event tool|stop", Args: cobra.NoArgs,
		Short: "Check a running session's --updates and print what its harness hands the model (run by harness hooks)",
		Long: `Run the --updates CMD of the session's current run and print its output for the harness kind: pi, opencode and dsh the text,
claude and codex {"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":OUT}}, agy {"injectSteps":[{"userMessage":OUT}]}, or
nothing. A tool event runs CMD only when --updates-interval has passed since the last check; a stop event always does. For
claude, codex and agy a tool event reads the hook input on stdin (unless it is a terminal). It skips a subagent's event
(agent_id set, or for agy a conversationId other than rootConversationId), leaving updates for the main agent. For agy it also
skips a turn's first model call.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			input := cmd.InOrStdin()
			// A terminal is a run by hand, not a hook: reading it would wait for EOF.
			if f, ok := input.(*os.File); ok {
				if info, statErr := f.Stat(); statErr == nil && info.Mode()&os.ModeCharDevice != 0 {
					input = nil
				}
			}
			out, err := manager.UpdatesHook(cmd.Context(), id, kind, event, input)
			if err != nil || out == "" {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), out)
			return err
		},
	}
	cmd.Flags().StringVar(&id, "session", "", "harness session ID")
	cmd.Flags().StringVar(&kind, "kind", "", "pi, opencode, dsh, claude, codex or agy: the output format")
	cmd.Flags().StringVar(&event, "event", "tool", "tool (throttled) or stop")
	return cmd
}

// interruptible is ctx ended by SIGINT or SIGTERM, which stay caught until stop.
func interruptible(ctx context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
}

// turnOutcome exits 6 for a timed out turn, 75 for a transiently failed one, 5 for another failed one and 1 for one cancelled by cause.
// A turn the credential proxy refused for a placeholder in its context is credential_placeholder.
func turnOutcome(session harness.Session, cause error) error {
	switch session.Status {
	case harness.StatusRunning, harness.StatusSucceeded:
	case harness.StatusCancelled:
		return exitError{code: 1, name: "", err: fmt.Errorf("session %s turn cancelled: %w", session.ID, cause), session: &session, quiet: false}
	case harness.StatusTimedOut:
		return exitError{code: 6, name: "timeout", err: errors.New(session.Error.Message), session: &session, quiet: false}
	case harness.StatusFailed:
		code := 5
		if session.Error.Retriable {
			code = 75
		}
		name := ""
		if harness.IsPlaceholderError(session.Error) {
			name = "credential_placeholder"
		}
		return exitError{code: code, name: name, err: fmt.Errorf("session %s failed: %s", session.ID, session.Error.Message), session: &session, quiet: false}
	}
	return nil
}

// rejectedError exits 7 for a rejected run: code rejected for a verdict, rejection_check_failed for a check that failed.
func rejectedError(session harness.Session, r harness.Rejection) error {
	name := "rejected"
	if r.Failed {
		name = "rejection_check_failed"
	}
	return exitError{code: 7, name: name, err: fmt.Errorf("session %s run rejected: %s", session.ID, r.Note), session: &session, quiet: false}
}

func readMessage(stdin io.Reader, arg string) (string, error) {
	if arg != "-" {
		return arg, nil
	}
	b, err := io.ReadAll(stdin)
	if err != nil {
		return "", fmt.Errorf("read message from stdin: %w", err)
	}
	return string(b), nil
}

// printSession writes the session as JSON, on one line when indent is empty, unless the call that produced it failed.
func printSession(out io.Writer, indent string) func(harness.Session, error) error {
	return func(session harness.Session, err error) error {
		if err != nil {
			return err
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", indent)
		enc.SetEscapeHTML(false)
		if err = enc.Encode(session); err != nil {
			return fmt.Errorf("write session: %w", err)
		}
		return nil
	}
}
