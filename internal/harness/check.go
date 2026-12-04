package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Check is a run's done-gate (harness run --check): after a successful turn with no updates pending, Cmd exiting 0 ends the
// run, else its output is the message of another turn, at most MaxTurns more; then Failed, when set, runs once. Exit
// checkBroken means the check itself cannot work: its output is the message of one more turn, and no check follows.
type Check struct {
	Cmd      string
	MaxTurns int
	Failed   string
}

// CheckResult is how a run's check ended: Turns is the extra turns it caused, Output its last failing output, Broken
// whether it exited checkBroken.
type CheckResult struct {
	Passed bool   `json:"passed"`
	Broken bool   `json:"broken,omitempty"`
	Turns  int    `json:"turns"`
	Output string `json:"output,omitempty"`
}

// checkBroken is the exit status of a check that cannot work, e.g. misconfigured; sh also exits 2 on a syntax error.
const checkBroken = 2

// checkTimeout bounds one run of a --check command, which may run tests.
const checkTimeout = 5 * time.Minute

// checkOutputLimit caps the check output a turn gets, keeping its end, where test runners summarize.
const checkOutputLimit = 8 << 10

// doneCheck runs the check after a successful turn, records it in session.Check and returns the next turn's message: empty
// when the check passed, ctx ended, or it failed after MaxTurns check turns, which runs Failed.
func (m Manager) doneCheck(ctx context.Context, session *Session, check Check) string {
	result := session.Check
	if result == nil {
		result = &CheckResult{Passed: false, Broken: false, Turns: 0, Output: ""}
		session.Check = result
	}
	if result.Broken {
		return ""
	}
	passed, broken, out := runCheck(ctx, check.Cmd, session.Cwd)
	if ctx.Err() != nil {
		return ""
	}
	result.Passed, result.Broken, result.Output = passed, broken, out
	if passed {
		return ""
	}
	if broken {
		m.Logger.Warn("check cannot work", "session_id", session.ID, "output", out)
		result.Turns++
		return out
	}
	if result.Turns < check.MaxTurns {
		result.Turns++
		return out
	}
	m.Logger.Warn("check never passed", "session_id", session.ID, "check_turns", result.Turns)
	if check.Failed == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, shellTimeout)
	defer cancel()
	c := shellCommand(ctx, check.Failed, session.Cwd)
	c.Stdin, c.Stdout, c.Stderr = strings.NewReader(out), os.Stderr, os.Stderr
	c.Env = append(os.Environ(), "HARNESS_SESSION_ID="+session.ID, "HARNESS_CHECK_TURNS="+strconv.Itoa(result.Turns))
	if err := c.Run(); err != nil {
		m.Logger.Warn("check-failed command failed", "session_id", session.ID, "error", errors.Join(err, context.Cause(ctx)))
	}
	return ""
}

// runCheck runs cmd for at most checkTimeout and reports whether it exited 0 or checkBroken, else its trimmed, capped
// combined output or, when it printed nothing or timed out, a message saying how it failed.
func runCheck(ctx context.Context, cmd, dir string) (passed, broken bool, out string) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	b, err := shellCommand(ctx, cmd, dir).CombinedOutput()
	if err == nil {
		return true, false, ""
	}
	out = strings.TrimSpace(string(b))
	if len(out) > checkOutputLimit {
		out = "[earlier output cut]\n" + strings.ToValidUTF8(out[len(out)-checkOutputLimit:], "")
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return false, false, strings.TrimSpace(fmt.Sprintf("The done check `%s` timed out after %s.\n\n%s", cmd, checkTimeout, out))
	}
	var exit *exec.ExitError
	broken = errors.As(err, &exit) && exit.ExitCode() == checkBroken
	if out != "" {
		return false, broken, out
	}
	if broken {
		return false, true, fmt.Sprintf("The done check `%s` cannot work (exit status %d). Tell the user, so a developer fixes it.", cmd, checkBroken)
	}
	// err is the exit status, e.g. "exit status 7", or why it could not run.
	return false, false, fmt.Sprintf("The done check `%s` failed (%s) without output.", cmd, err)
}
