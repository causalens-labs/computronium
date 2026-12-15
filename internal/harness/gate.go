package harness

import (
	"context"
	"time"
)

// Gate decides, before a run's first turn, whether the harness runs at all (harness run --rejection-check): a non-nil
// Rejection is recorded as that turn instead, so the model never sees the message. It gets the session as it stands (no
// turn yet when new) and the run's message, and must handle its own errors.
type Gate func(ctx context.Context, session Session, message string) *Rejection

// Rejection is a run a Gate turned down: Reply is its turn's assistant message and Note its system message, saying why.
// Failed marks a check that could not decide and so failed closed, rather than a verdict.
type Rejection struct {
	Reply  string
	Note   string
	Failed bool
}

// rejectTurn records a succeeded turn of the message, r's note and r's reply without running the harness; the caller
// holds the session lock. The harness's own conversation never gets it, so a later turn's model does not see it either.
// It is the only succeeded turn without an exit code, which is how --resume-latest passes over a session with only these.
func (m Manager) rejectTurn(session Session, message string, r Rejection, hooks Hooks) (Session, error) {
	now := time.Now().UTC()
	limits := DefaultLimits()
	if m.Limits != nil {
		limits = *m.Limits
	}
	item := func(kind, text string) Item {
		return Item{Type: kind, At: now, Text: text, Tool: nil, Usage: nil, Error: nil, Truncated: nil, Parent: ""}
	}
	t := Turn{
		InactivityLimit: limits.Inactivity, RuntimeLimit: limits.Runtime, Status: StatusRunning, StartedAt: now, EndedAt: nil,
		ExitCode: nil, Items: []Item{item(ItemUser, message), item(ItemSystem, r.Note), item(ItemAssistant, r.Reply)},
		Result: r.Reply, Usage: nil, ContextTokens: nil, Error: nil,
	}
	session.Turns = append(session.Turns, t)
	session = m.finish(session, t, StatusSucceeded, nil)
	m.Logger.Info("session", "session_id", session.ID)
	if hooks.Events != nil {
		for _, it := range t.Items[1:] {
			hooks.Events(it)
		}
	}
	return session, m.Store.write(session)
}
