package harness

import (
	"fmt"
	"strings"
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// driver is everything one harness CLI supplies; each lives in a file of its own and is listed in registry. Shared code
// reaches a harness only through its driver. Each embeds driverDefaults and overrides what differs.
type driver interface {
	// name is the harness's --harness value.
	name() string
	// command is a turn's argv: the harness reads the message on stdin, and approvals are bypassed as the sandbox is the boundary.
	command(m Manager, session Session) []string
	// env goes under the caller's env (and the model's), sessionEnv over it.
	env(session Session) []string
	sessionEnv(m Manager, session Session) []string
	// prepare writes the files a turn's argv or env names (system prompt, MCP config, updates hook, model provider), every turn.
	prepare(m Manager, session Session) error
	// parse normalizes one JSON line of the harness's stdout into p.
	parse(at time.Time, line []byte, p *parsed, t tools)
	// ownsConversationID is whether the harness opens or creates its conversation under our session ID, so a first turn that
	// failed before reporting it can be retried.
	ownsConversationID() bool
	// reportsInit is whether parse sets parsed.init, which a new conversation's SessionStart then waits for.
	reportsInit() bool
	// tools are the built-in tool names harness configures for the session's model, nil when the harness reports its own.
	tools(session Session) []string
	// capsOutput is whether the harness takes Session.MaxTokens for a model with config.
	capsOutput(config *ModelConfig) bool
	// transcriptMissing is whether the saved conversation of a session to resume is gone, false where that is no cheap check.
	transcriptMissing(m Manager, h sessionHead) bool
	// skillsDir is the dir the harness discovers skills in on its own, empty for none.
	skillsDir(m Manager, home string) string
	// skillName is the name a skill is linked under, its slug unless the harness would skip a skill of that name.
	skillName(slug string) string
	// invocation maps a --models model to the harness's call.
	invocation(model modelproviders.Model) (modelproviders.Invocation, error)
	// hook is how updates-hook talks to the harness at a tool boundary.
	hook() hookKind
	// stdin is the turn's message as the harness reads it on stdin.
	stdin(message string) string
}

// hookKind is how a harness runs updates-hook (see UpdatesHook).
type hookKind int

const (
	// hookNone harnesses never run it.
	hookNone hookKind = iota
	// hookSteer harnesses run it from their own extension, which skips subagents and steers its raw output in.
	hookSteer
	// hookPostToolUse harnesses run it as a PostToolUse hook: its input marks a subagent's call, and it prints hook JSON.
	hookPostToolUse
	// hookPreInvocation harnesses (agy) run it before each model call: its input tells a turn's first call and a subagent's,
	// and it prints the steps to inject.
	hookPreInvocation
)

// driverDefaults answer for a harness that needs no env or files beyond its argv, owns no conversation ID, reports no init
// event, names no tools for shared code to list, caps no output, keeps no transcript to check, discovers no skills and runs
// no updates hook, and pass the message on stdin as is.
type driverDefaults struct{}

func (driverDefaults) env(Session) []string                        { return nil }
func (driverDefaults) sessionEnv(Manager, Session) []string        { return nil }
func (driverDefaults) prepare(Manager, Session) error              { return nil }
func (driverDefaults) ownsConversationID() bool                    { return false }
func (driverDefaults) reportsInit() bool                           { return false }
func (driverDefaults) tools(Session) []string                      { return nil }
func (driverDefaults) capsOutput(*ModelConfig) bool                { return false }
func (driverDefaults) transcriptMissing(Manager, sessionHead) bool { return false }
func (driverDefaults) skillsDir(Manager, string) string            { return "" }
func (driverDefaults) skillName(slug string) string                { return shortName(slug) }
func (driverDefaults) hook() hookKind                              { return hookNone }
func (driverDefaults) stdin(message string) string                 { return message }

// registry is every harness, in the order help and errors list them.
//
// Adding a harness: its driver file here with tests and JSONL fixtures in testdata/, listed here; then, as tests and
// --help point out:
//   - go/internal/modelproviders: its Harness* constant in HarnessNames, credentialKeys, and nativeHarnesses if native.
//   - go/cmd/harness/main.go: its HARNESS_<NAME>_BIN config field and harnessBins entry, the run help's per-harness
//     notes, and updates-hook's --kind usage if it runs the hook.
//   - The API enum WorkerModel.Harness (go/internal/compcapi/workermodel.go), then mise run go:generate and
//     frontend:generate; frontend provider presets and texts naming harnesses (routes/models/presets.ts, connect-ai).
//   - Its capability assets/core/capabilities/<name>/ (binary, auth, skills dir), the compc cache policy
//     go/internal/compcache/default.json for its session dirs, and models.md#harness-auth in the compc skill.
//   - An e2e test in e2e_test.go (mise run harness:e2e, which passes its key too).
var registry = []driver{claudeDriver{driverDefaults{}}, codexDriver{driverDefaults{}}, piDriver{driverDefaults{}}, opencodeDriver{driverDefaults{}}, agyDriver{driverDefaults{}}, dshDriver{driverDefaults{}}, testDriver{driverDefaults{}}}

// drivers indexes registry by name. Entry points taking a harness name resolve it with lookup; past begin, which does, a
// session's harness is known and Session.driver indexes this directly.
var drivers = func() map[string]driver {
	byName := map[string]driver{}
	for _, d := range registry {
		byName[d.name()] = d
	}
	return byName
}()

// Harnesses names the supported harness CLIs.
var Harnesses = func() []string {
	names := make([]string, 0, len(registry))
	for _, d := range registry {
		names = append(names, d.name())
	}
	return names
}()

// HarnessList is Harnesses as "a, b or c".
var HarnessList = modelproviders.OrList(Harnesses)

// lookup is harness's driver, or an error naming the known ones.
func lookup(harness string) (driver, error) {
	if d := drivers[harness]; d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("unknown harness %q (want one of %s)", harness, strings.Join(Harnesses, ", "))
}

// DefaultSkillLinks maps each harness to the skills dir it discovers on its own, given the user's home dir and m's harness dirs.
func (m Manager) DefaultSkillLinks(home string) map[string]string {
	links := map[string]string{}
	for _, d := range registry {
		if dir := d.skillsDir(m, home); dir != "" {
			links[d.name()] = dir
		}
	}
	return links
}

// driver is the session's harness's driver, which begin checked exists.
func (s Session) driver() driver { return drivers[s.Harness] }
