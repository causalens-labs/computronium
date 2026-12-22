package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/harness"
)

// subAgentEnv marks the env of a sub-agent's harness, so a sub-agent cannot start sub-agents of its own.
const subAgentEnv = "HARNESS_SUB_AGENT"

// subAgentFlags are refused with --sub-agent: they act on the parent's lane or session store, or relink its skills.
var subAgentFlags = []string{"resume-latest", "updates", "rejection-check", "rejection-context", "skills", "capability-skills", "upload-to-compc"}

// setUpSubAgent makes this run a sub-agent's: its sessions in HARNESS_DIR/subagents, the harnesses' skills dirs left to the
// parent, --models defaulting to the worker's, and the turn uploaded under a subagent tool call when COMPC_TOKEN is set.
func setUpSubAgent(cmd *cobra.Command, manager *harness.Manager, cfg config, models *string, request harness.Request) (*uploader, error) {
	if cfg.SubAgent {
		return nil, errors.New("--sub-agent cannot run within a sub-agent")
	}
	for _, name := range subAgentFlags {
		if cmd.Flags().Changed(name) {
			return nil, fmt.Errorf("--%s cannot be combined with --sub-agent", name)
		}
	}
	if *models == "" && request.Resume == "" && cfg.SOPDir != "" {
		*models = filepath.Join(cfg.SOPDir, "models.json")
	}
	if *models != "" && request.Resume == "" && request.Effort != "" {
		return nil, fmt.Errorf("--effort cannot be combined with --sub-agent: pick a --model key of %s with that effort", *models)
	}
	if err := loadModelProviderSecrets(cfg); err != nil {
		return nil, err
	}
	if err := os.Setenv(subAgentEnv, "1"); err != nil {
		return nil, fmt.Errorf("set %s: %w", subAgentEnv, err)
	}
	manager.Store.Dir, manager.SkillLinks = filepath.Join(cfg.Dir, "subagents"), nil
	if cfg.CompcURL == "" || cfg.CompcToken == "" {
		return nil, nil //nolint:nilnil // no lane run to upload to.
	}
	up, err := newUploader(cfg)
	if err != nil {
		return nil, err
	}
	up.parent = "subagent_" + uuid.Must(uuid.NewV7()).String()
	return up, nil
}

// secretsLoadedEnv marks a run that loadModelProviderSecrets already re-ran under compc secrets exec.
const secretsLoadedEnv = "HARNESS_SUB_AGENT_SECRETS" //nolint:gosec // an env var name, no credential.

// execProcess replaces this process; a var so tests can catch the call.
var execProcess = syscall.Exec

// loadModelProviderSecrets re-runs this command under compc secrets exec --model-providers in a lane run, once: the
// parent agent's shell lacks some provider keys (claude removes its own credential from its tools' env), and the
// sub-agent's harness needs its model's. The agent could run the same command itself, so nothing new is exposed.
func loadModelProviderSecrets(cfg config) error {
	if cfg.CompcURL == "" || cfg.CompcToken == "" || cfg.SubAgentSecrets {
		return nil
	}
	compc, err := exec.LookPath("compc")
	if err != nil {
		return nil //nolint:nilerr // no compc: run with the env as is.
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find own executable: %w", err)
	}
	argv := append([]string{"compc", "secrets", "exec", "--model-providers", "--", self}, os.Args[1:]...)
	if err := execProcess(compc, argv, append(os.Environ(), secretsLoadedEnv+"=1")); err != nil {
		return fmt.Errorf("run under compc secrets exec --model-providers: %w", err)
	}
	return nil
}

// startSubAgent queues the subagent tool call the turn's elements nest under, before they arrive.
func (u *uploader) startSubAgent(request harness.Request) {
	input, err := json.Marshal(map[string]string{"harness": request.Harness, "model": request.Model, "resume": request.Resume, "message": request.Message})
	if err != nil {
		input = nil
	}
	call := harness.ToolCall{ID: u.parent, Name: "subagent", Input: input, Output: "", IsError: false, EndedAt: time.Time{}}
	u.event(harness.Item{Type: harness.ItemTool, At: time.Now().UTC(), Text: "", Tool: &call, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
}

// endSubAgent adds the sub-agent's reply, or its error, to its tool call as the result.
func (u *uploader) endSubAgent(session harness.Session, outcome error) {
	output, failed := lastResult(session), outcome != nil
	if failed {
		output = outcome.Error()
	}
	call := harness.ToolCall{ID: u.parent, Name: "subagent", Input: nil, Output: output, IsError: failed, EndedAt: time.Now().UTC()}
	u.event(harness.Item{Type: harness.ItemTool, At: call.EndedAt, Text: "", Tool: &call, Usage: nil, Error: nil, Truncated: nil, Parent: ""})
}

// lastResult is the final reply of the session's last turn.
func lastResult(session harness.Session) string {
	if len(session.Turns) == 0 {
		return ""
	}
	return session.Turns[len(session.Turns)-1].Result
}

// printSubAgent writes the final reply alone to stdout, if any, and the session id with this run's usage as a JSON line to stderr.
func printSubAgent(stdout, stderr io.Writer, session harness.Session, since time.Time) error {
	var usage harness.Usage
	cost, costed := 0.0, false
	for _, turn := range session.Turns {
		if turn.Usage == nil || turn.StartedAt.Before(since) {
			continue
		}
		usage.InputTokens += turn.Usage.InputTokens
		usage.OutputTokens += turn.Usage.OutputTokens
		if turn.Usage.CostUSD != nil {
			cost, costed = cost+*turn.Usage.CostUSD, true
		}
	}
	// Only claude reports a cost.
	if costed {
		usage.CostUSD = &cost
	}
	if line, err := json.Marshal(map[string]any{"msg": "sub-agent ended", "session_id": session.ID, "usage": usage}); err == nil {
		_, _ = fmt.Fprintln(stderr, string(line)) //nolint:errcheck // best-effort diagnostic.
	}
	result := lastResult(session)
	if result == "" {
		return nil
	}
	if _, err := fmt.Fprintln(stdout, result); err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	return nil
}
