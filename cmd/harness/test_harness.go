package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// testModes are the test harness's models; child is its own subprocess.
var testModes = []string{"normal", "active", "stall", "silent", "fail", "fail-retriable", "long", "oversize", "tools", "echo"}

func testHarnessCommand() *cobra.Command {
	var mode string
	cmd := &cobra.Command{
		Use: "test-harness --mode " + strings.Join(testModes, "|"), Args: cobra.NoArgs,
		Short: "Emit irregular test messages, run continuously, stall after or before output, or fail",
		Long: `Emit test messages in codex's format, reading the turn's message on stdin:
  normal          eight messages at irregular intervals, then succeed
  active          messages until killed
  stall, silent   stall after one message, or before any
  fail            fail the turn, not retriable
  fail-retriable  fail the turn, retriable
  long            at once, a session sized like half an hour of agent work: 400 shell calls (3.5 MB output) and 60 messages
  oversize        at once, one shell call with 33 MiB of output, for testing size limits
  tools           a message, a shell call started then finished, a message, then succeed
  echo            the message as the reply, then succeed`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !slices.Contains(testModes, mode) && mode != "child" {
				return fmt.Errorf("mode must be one of %s", strings.Join(testModes, ", "))
			}
			if mode == "child" {
				for {
					time.Sleep(time.Hour)
				}
			}
			self, err := os.Executable()
			if err != nil {
				return fmt.Errorf("locate test harness: %w", err)
			}
			childCtx, cancel := context.WithCancel(cmd.Context())
			defer cancel()
			child := exec.CommandContext(childCtx, self, "test-harness", "--mode", "child") // #nosec G204 -- this executable's test subprocess.
			child.SysProcAttr = new(syscall.SysProcAttr)
			child.SysProcAttr.Setsid = true
			if err = child.Start(); err != nil {
				return fmt.Errorf("start test child: %w", err)
			}
			defer func() { cancel(); _ = child.Wait() }() //nolint:errcheck // the test child is intentionally killed on normal completion.
			enc := json.NewEncoder(cmd.OutOrStdout())
			if mode == "silent" {
				for {
					time.Sleep(time.Hour)
				}
			}
			if err = enc.Encode(map[string]any{"type": "thread.started", "thread_id": fmt.Sprintf("test-%d", os.Getpid())}); err != nil {
				return err
			}
			switch mode {
			case "long", "oversize":
				if err = emitWork(enc, mode); err != nil {
					return err
				}
				return enc.Encode(map[string]any{"type": "turn.completed"})
			case "tools":
				return emitTools(enc)
			case "echo":
				message, readErr := io.ReadAll(cmd.InOrStdin())
				if readErr != nil {
					return fmt.Errorf("read message: %w", readErr)
				}
				if err = enc.Encode(map[string]any{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": string(message)}}); err != nil {
					return err
				}
				return enc.Encode(map[string]any{"type": "turn.completed"})
			case "fail", "fail-retriable":
				message := "test harness failure"
				if mode == "fail-retriable" {
					message += ": rate limit"
				}
				return enc.Encode(map[string]any{"type": "turn.failed", "error": map[string]any{"message": message}})
			}
			for i := 0; ; i++ {
				time.Sleep([]time.Duration{70 * time.Millisecond, 130 * time.Millisecond, 90 * time.Millisecond}[i%3])
				if err = enc.Encode(map[string]any{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": fmt.Sprintf("message %d", i)}}); err != nil {
					return err
				}
				if mode == "stall" {
					for {
						time.Sleep(time.Hour)
					}
				}
				if mode == "normal" && i == 7 {
					return enc.Encode(map[string]any{"type": "turn.completed"})
				}
			}
		},
	}
	cmd.Flags().StringVar(&mode, "mode", "normal", strings.Join(testModes, ", "))
	return cmd
}

// Shapes of the long mode, from the active half hours of local Claude Code transcripts:
// 106 tool calls at the median and 387 at most, outputs 757 bytes at the median, 8.7 KB at p90 and 241 KB at p99.
const (
	longCalls    = 400
	longMessages = 60
)

// emitWork emits shell calls and messages as fast as it can, so a benchmark gets a big trace without waiting for it.
func emitWork(enc *json.Encoder, mode string) error {
	calls, messages := longCalls, longMessages
	if mode == "oversize" {
		calls, messages = 1, 1
	}
	// A fixed seed keeps every run's trace the same.
	words := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- test filler, not secrets.
	for i := range calls {
		size := 800
		switch {
		case mode == "oversize":
			size = 33 << 20
		case i%100 < 3:
			size = 240_000
		case i%10 == 5:
			size = 9_000
		}
		id := fmt.Sprintf("call_%d", i)
		command := fmt.Sprintf("rg -n 'pattern%d' src/ | head -%d", i, size/80)
		started := map[string]any{"id": id, "type": "command_execution", "command": command, "status": "in_progress"}
		if err := enc.Encode(map[string]any{"type": "item.started", "item": started}); err != nil {
			return err
		}
		completed := map[string]any{
			"id": id, "type": "command_execution", "command": command, "status": "completed", "exit_code": 0, "aggregated_output": filler(words, size),
		}
		if err := enc.Encode(map[string]any{"type": "item.completed", "item": completed}); err != nil {
			return err
		}
		// Messages spread evenly between the calls.
		if (i+1)*messages/calls > i*messages/calls {
			text := fmt.Sprintf("Step %d: %s", i, filler(words, 400+i%5*400))
			if err := enc.Encode(map[string]any{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": text}}); err != nil {
				return err
			}
		}
	}
	return nil
}

// emitTools emits a message, one shell call in two events and a message, then completes the turn.
func emitTools(enc *json.Encoder) error {
	call := map[string]any{"id": "call_1", "type": "command_execution", "command": "echo hi", "status": "in_progress"}
	done := map[string]any{"id": "call_1", "type": "command_execution", "command": "echo hi", "status": "completed", "exit_code": 0, "aggregated_output": "hi\n"}
	for _, event := range []map[string]any{
		{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": "Let me look."}},
		{"type": "item.started", "item": call},
		{"type": "item.completed", "item": done},
		{"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": "Done."}},
		{"type": "turn.completed"},
	} {
		if err := enc.Encode(event); err != nil {
			return err
		}
	}
	return nil
}

// filler is size bytes of word-like lines, less compressible than repeated text, like real tool output.
func filler(words *rand.Rand, size int) string {
	var b strings.Builder
	b.Grow(size)
	for b.Len() < size {
		for range 3 + words.IntN(8) {
			b.WriteString(strconv.FormatUint(uint64(words.Uint32()), 16))
			b.WriteByte(' ')
		}
		b.WriteByte('\n')
	}
	return b.String()[:size]
}
