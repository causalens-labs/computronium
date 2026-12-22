package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/causalens-labs/computronium/internal/modelproviders"
)

// Updates are a run's lane updates (harness run --updates): Cmd's output reaches the model at tool boundaries, at most once
// per Interval, and after each successful turn as the message of another, up to MaxTurns more.
type Updates struct {
	Cmd      string        `json:"cmd"`
	Interval time.Duration `json:"interval"`
	MaxTurns int           `json:"max_turns"`
	// Cwd is where Cmd runs: the session's working directory.
	Cwd string `json:"cwd"`
}

// shellTimeout bounds one run of an --updates, --mcp-servers or --check-failed command.
const shellTimeout = 30 * time.Second

// shellCommand is cmd with /bin/sh -c in dir and the run's env, in its own process group so ending ctx also stops what it started.
func shellCommand(ctx context.Context, cmd, dir string) *exec.Cmd {
	c := exec.CommandContext(ctx, "/bin/sh", "-c", cmd) // #nosec G204 -- the run's own command.
	c.Dir, c.WaitDelay = dir, time.Second
	c.SysProcAttr = new(syscall.SysProcAttr)
	c.SysProcAttr.Setpgid = true
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	return c
}

// shell runs shellCommand for at most shellTimeout and returns its stdout, failing when it exits non-zero.
func shell(ctx context.Context, cmd, dir string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, shellTimeout)
	defer cancel()
	c := shellCommand(ctx, cmd, dir)
	c.Stderr = os.Stderr
	out, err := c.Output()
	if err != nil {
		return nil, errors.Join(err, context.Cause(ctx))
	}
	return out, nil
}

// updatesPath holds the running run's Updates, which updates-hook reads.
func (s Store) updatesPath(id string) string { return filepath.Join(s.sessionDir(id), "updates.json") }

// deliveriesPath collects the updates handed to the model at tool boundaries, as ItemUser lines runTurn merges into the turn.
func (s Store) deliveriesPath(id string) string {
	return filepath.Join(s.sessionDir(id), "updates-delivered.jsonl")
}

// writeUpdates stores a run's updates for its hooks, or removes those of an earlier run.
func (s Store) writeUpdates(id string, u *Updates) error {
	if u == nil {
		if err := os.Remove(s.updatesPath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove session updates: %w", err)
		}
		return nil
	}
	data, err := json.Marshal(u)
	if err != nil {
		return fmt.Errorf("encode session updates: %w", err)
	}
	return wrap("write session updates", os.WriteFile(s.updatesPath(id), data, 0o600))
}

// UpdatesHook is `harness updates-hook`: it checks the session's updates for event (tool or stop) and returns what the hook
// prints for kind, a harness: the raw text for a hookSteer one, PostToolUse JSON for a hookPostToolUse one, PreInvocation JSON
// for a hookPreInvocation one; empty when there is nothing to deliver. input is the hook's stdin, read for a tool event of the
// latter two: a subagent's gets nothing and leaves the updates pending for the main agent, as the hookSteer extensions skip one.
func (m Manager) UpdatesHook(ctx context.Context, id, kind, event string, input io.Reader) (string, error) {
	id, err := canonical(id)
	if err != nil {
		return "", err
	}
	d, err := lookup(kind)
	if err != nil || event != "tool" && event != "stop" || d.hook() == hookNone {
		return "", fmt.Errorf("want --kind %s and --event tool or stop, not %q and %q", hookKinds(), kind, event)
	}
	hook := d.hook()
	if event == "tool" && skipHookInput(hook, input) {
		return "", nil
	}
	out, err := m.checkUpdates(ctx, id, event == "stop")
	if err != nil || out == "" || hook == hookSteer || event == "stop" {
		return out, err
	}
	output := map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": "PostToolUse", "additionalContext": out}}
	if hook == hookPreInvocation {
		output = map[string]any{"injectSteps": []map[string]string{{"userMessage": out}}}
	}
	data, err := json.Marshal(output)
	return string(data), wrap("encode hook output", err)
}

// hookKinds lists the harnesses that run updates-hook, as "a, b or c".
func hookKinds() string {
	var kinds []string
	for _, d := range registry {
		if d.hook() != hookNone {
			kinds = append(kinds, d.name())
		}
	}
	return modelproviders.OrList(kinds)
}

// skipHookInput reports whether a tool event's input JSON gets no updates, which stay pending. claude's is skipped for a
// subagent, marked with agent_id; unreadable input counts as the main agent's. agy's is skipped for a subagent, whose
// conversation is not the root one, for a turn's first model call (invocationNum 0), and when unreadable.
func skipHookInput(kind hookKind, input io.Reader) bool {
	if input == nil || kind != hookPostToolUse && kind != hookPreInvocation {
		return false
	}
	var hook struct {
		AgentID            string `json:"agent_id"`
		InvocationNum      int    `json:"invocationNum"`
		ConversationID     string `json:"conversationId"`
		RootConversationID string `json:"rootConversationId"`
	}
	err := json.NewDecoder(input).Decode(&hook)
	if kind == hookPreInvocation {
		return err != nil || hook.InvocationNum == 0 || hook.ConversationID != hook.RootConversationID
	}
	return err == nil && hook.AgentID != ""
}

// checkUpdates runs the session's updates Cmd, unless a tool check finds the last check within the interval, and returns its
// trimmed output. A tool check's output is recorded as delivered. A failing Cmd is logged and counts as empty.
func (m Manager) checkUpdates(ctx context.Context, id string, stop bool) (string, error) {
	data, err := os.ReadFile(m.Store.updatesPath(id)) // #nosec G304 -- id is a parsed UUID.
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read session updates: %w", err)
	}
	var u Updates
	if err = json.Unmarshal(data, &u); err != nil {
		return "", fmt.Errorf("decode session updates: %w", err)
	}
	interval := u.Interval
	if stop {
		interval = 0
	}
	if due, throttleErr := m.Store.throttle(id, interval); throttleErr != nil || !due {
		return "", throttleErr
	}
	stdout, err := shell(ctx, u.Cmd, u.Cwd)
	if err != nil {
		m.Logger.Warn("updates command failed, treated as empty", "session_id", id, "error", err)
		return "", nil
	}
	out := strings.TrimSpace(string(stdout))
	if out == "" || stop {
		return out, nil
	}
	line, err := json.Marshal(Item{Type: ItemUser, At: time.Now().UTC(), Text: out, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
	if err != nil {
		return "", fmt.Errorf("encode delivered update: %w", err)
	}
	f, err := os.OpenFile(m.Store.deliveriesPath(id), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 -- id is a parsed UUID.
	if err != nil {
		return "", fmt.Errorf("record delivered update: %w", err)
	}
	_, err = f.Write(append(line, '\n'))
	return out, errors.Join(wrap("record delivered update", err), f.Close())
}

// throttle reports whether a check is due, interval after the last one, and if so records now as the last check. The state
// file is flocked, so of parallel tool calls one checks.
func (s Store) throttle(id string, interval time.Duration) (bool, error) {
	f, err := os.OpenFile(filepath.Join(s.sessionDir(id), "updates-checked"), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- id is a parsed UUID.
	if err != nil {
		return false, fmt.Errorf("open updates state: %w", err)
	}
	defer f.Close()                                                    //nolint:errcheck // closing releases the lock; writes are checked below.
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { // #nosec G115 -- fds fit in int.
		return false, fmt.Errorf("lock updates state: %w", err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return false, fmt.Errorf("read updates state: %w", err)
	}
	now := time.Now()
	if last, parseErr := time.Parse(time.RFC3339Nano, string(data)); parseErr == nil && now.Sub(last) < interval {
		return false, nil
	}
	if err = f.Truncate(0); err == nil {
		_, err = f.WriteAt([]byte(now.Format(time.RFC3339Nano)), 0)
	}
	return true, wrap("write updates state", err)
}

// takeDeliveries merges the updates delivered during a turn into its items by time and clears them.
func (m Manager) takeDeliveries(id string, items []Item) []Item {
	f, err := os.Open(m.Store.deliveriesPath(id)) // #nosec G304 -- id is a parsed UUID.
	if errors.Is(err, fs.ErrNotExist) {
		return items
	}
	if err != nil {
		m.Logger.Warn("delivered updates unreadable", "session_id", id, "error", err)
		return items
	}
	defer os.Remove(f.Name()) //nolint:errcheck // a leftover is cleared before the next turn.
	defer f.Close()           //nolint:errcheck // read only.
	for scanner := bufio.NewScanner(f); scanner.Scan(); {
		var item Item
		if json.Unmarshal(scanner.Bytes(), &item) == nil {
			items = append(items, item)
		}
	}
	// The user message stays first; parsed items are already in time order.
	slices.SortStableFunc(items[1:], func(a, b Item) int { return a.At.Compare(b.At) })
	return items
}

// hookArgv is the updates-hook command a harness runs at a tool boundary.
func (m Manager) hookArgv(session Session) []string {
	return []string{m.Self, "updates-hook", "--session", session.ID, "--kind", session.Harness, "--event", "tool"}
}

// hookCommand is hookArgv as a shell command, for a PostToolUse or PreInvocation hook; only the path needs quoting.
func (m Manager) hookCommand(session Session) string {
	argv := m.hookArgv(session)
	return "'" + strings.ReplaceAll(argv[0], "'", `'\''`) + "' " + strings.Join(argv[1:], " ")
}

// hookTimeout lets updates-hook outlast its CMD's timeout, so the harness never kills it first.
const hookTimeout = shellTimeout + 5*time.Second
