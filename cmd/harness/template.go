package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/causalens-labs/computronium/internal/harness"
)

const (
	templateTimeout   = 60 * time.Second
	templateOutputCap = 128 << 10
	templateStderrCap = 4 << 10
)

// promptedAtEnv names the env var holding the resumed session's last prompt time, empty for a new session.
const promptedAtEnv = "HARNESS_PREVIOUS_PROMPT_AT"

// expandRequest expands the system prompt, then the message, in the request's cwd (the current directory when unset), and
// records when as the request's PromptedAt.
func expandRequest(ctx context.Context, request *harness.Request) error {
	now := time.Now().UTC()
	request.PromptedAt = &now
	previous := ""
	if request.ResumedPromptedAt != nil {
		previous = request.ResumedPromptedAt.UTC().Format(time.RFC3339Nano)
	}
	env := []string{promptedAtEnv + "=" + previous}
	for _, text := range []*string{&request.SystemPrompt, &request.Message} {
		expanded, err := expandTemplate(ctx, *text, request.Cwd, env)
		if err != nil {
			return err
		}
		*text = expanded
	}
	return nil
}

// expandTemplate replaces each {{sh: CMD}} in text with CMD's stdout and each {{{{ with {{; any other {{ is an error.
// Commands run in order with /bin/sh -c in dir, with env over the process's own; their output is not expanded again.
func expandTemplate(ctx context.Context, text, dir string, env []string) (string, error) {
	var out strings.Builder
	for {
		before, rest, found := strings.Cut(text, "{{")
		out.WriteString(before)
		if !found {
			return out.String(), nil
		}
		if after, ok := strings.CutPrefix(rest, "{{"); ok {
			out.WriteString("{{")
			text = after
			continue
		}
		body, ok := strings.CutPrefix(rest, "sh:")
		if !ok {
			return "", fmt.Errorf("template: {{ must start {{sh: CMD}} or be escaped as {{{{, at %q", clip(rest))
		}
		command, after, closed := strings.Cut(body, "}}")
		command = strings.TrimSpace(command)
		if !closed {
			return "", fmt.Errorf("template: unclosed {{sh: at %q", clip(body))
		}
		if command == "" {
			return "", errors.New("template: empty {{sh: }}")
		}
		output, err := runTemplateCommand(ctx, command, dir, env)
		if err != nil {
			return "", err
		}
		out.WriteString(output)
		text = after
	}
}

// runTemplateCommand returns command's stdout without trailing newlines, cut at templateOutputCap with a note for the agent;
// a failed command becomes a note telling the agent to say so, so a broken command never fails the run.
func runTemplateCommand(ctx context.Context, command, dir string, env []string) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, templateTimeout, fmt.Errorf("timed out after %s", templateTimeout))
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command) // #nosec G204 -- the caller's own template command.
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	// Its own process group, so a timeout also kills what the command started.
	cmd.SysProcAttr = new(syscall.SysProcAttr)
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	stdout := &capWriter{max: templateOutputCap, buf: nil, total: 0}
	stderr := &capWriter{max: templateStderrCap, buf: nil, total: 0}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			if errors.Is(context.Cause(ctx), context.Canceled) { // the run itself was cancelled
				return "", fmt.Errorf("template command %q: %w", command, ctx.Err())
			}
			err = context.Cause(ctx)
		}
		detail := err.Error()
		if tail := strings.TrimSpace(string(stderr.buf)); tail != "" {
			detail += ": " + tail
		}
		return fmt.Sprintf("[harness: command `%s` failed (%s): this part is missing; tell the user it failed]", command, detail), nil
	}
	if stdout.total <= templateOutputCap {
		return strings.TrimRight(string(stdout.buf), "\n"), nil
	}
	kept := stdout.buf
	// Drop a rune the cap split, at most 3 bytes.
	for range utf8.UTFMax - 1 {
		if r, size := utf8.DecodeLastRune(kept); r != utf8.RuneError || size != 1 {
			break
		}
		kept = kept[:len(kept)-1]
	}
	return fmt.Sprintf("%s\n[harness: output of `%s` trimmed to its first %d KiB of %d bytes]",
		kept, command, templateOutputCap>>10, stdout.total), nil
}

// capWriter keeps the first max bytes written and counts the rest.
type capWriter struct {
	buf   []byte
	max   int
	total int
}

func (w *capWriter) Write(b []byte) (int, error) {
	if room := w.max - len(w.buf); room > 0 {
		w.buf = append(w.buf, b[:min(room, len(b))]...)
	}
	w.total += len(b)
	return len(b), nil
}

func clip(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
