package harness

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/causalens-labs/computronium/internal/harnessdb/gen"
)

// ResolveResume applies a request's ResumeLatest policy: it returns the request to run, either a resume of the latest
// session the policy allows (Resume set, new-session fields cleared, ResumeMessage as the message when set) or the
// request unchanged for a new session. It logs which happened.
func (m Manager) ResolveResume(request Request) (Request, error) {
	if !request.ResumeLatest {
		return request, nil
	}
	request.ResumeLatest = false
	head, reason, err := m.latestResumable(request)
	if err != nil {
		return request, err
	}
	id := head.id
	if id == "" {
		m.Logger.Info("starting new session", "reason", reason)
		return request, nil
	}
	m.Logger.Info("resuming session", "session_id", id)
	if request.ResumeMessage != "" {
		request.Message = request.ResumeMessage
	}
	// The session keeps its own, except the effort: the run's applies, as every harness takes one on a resume.
	request.Resume, request.ResumedPromptedAt, request.Harness, request.Model, request.ModelConfig = id, head.promptedAt, "", "", nil
	request.SystemPrompt, request.Cwd, request.Skills, request.CapabilitySkills, request.CapabilityMCP = "", "", nil, false, false
	request.Lean, request.MCPServers = false, nil
	return request, nil
}

// latestResumable is the newest session matching the request's harness and model that the limits allow, or the
// reason there is none.
func (m Manager) latestResumable(request Request) (head sessionHead, reason string, err error) {
	h, found, err := m.Store.latestSession(request)
	if err != nil {
		return head, "", err
	}
	var config *ModelConfig
	var servers []MCPServer
	wanted, err := m.mcpServers(request)
	if err != nil {
		return head, "", err
	}
	if found {
		if config, err = m.Store.readModel(h.id); err != nil {
			return head, "", err
		}
		if servers, err = m.Store.readMCPServers(h.id); err != nil {
			return head, "", err
		}
	}
	switch {
	case !found:
		return head, "none found", nil
	case !sameJSON(config, request.ModelConfig):
		return head, "started from another model", nil
	// Lean changes the prompt and tools the conversation runs with, which a resume would keep.
	case h.lean != request.Lean:
		return head, "lean changed", nil
	// A server added or gone needs a new session to reach the model.
	case (request.CapabilityMCP || len(request.MCPServers) > 0) && !sameJSON(servers, wanted):
		return head, "mcp servers changed", nil
	case !h.hasConversation():
		return head, "no harness conversation", nil
	case drivers[h.harness].transcriptMissing(m, h):
		return head, "transcript missing", nil
	// Its conversation holds a placeholder the harness cannot remove, so every turn it runs is refused again.
	case h.placeholderStuck:
		return head, "credential placeholder in its context", nil
	case request.ResumeMaxContext > 0 && h.contextTokens != nil && *h.contextTokens > request.ResumeMaxContext:
		return head, fmt.Sprintf("too large: %d context tokens, max %d", *h.contextTokens, request.ResumeMaxContext), nil
	case request.ResumeMaxAge > 0 && time.Since(h.lastActive) > request.ResumeMaxAge:
		return head, fmt.Sprintf("too old: latest turn ended %s ago, max %s", time.Since(h.lastActive).Round(time.Second), request.ResumeMaxAge), nil
	}
	return h, "", nil
}

// sessionHead is a session with its last turn's facts.
type sessionHead struct {
	id, harness, cwd, harnessSessionID string
	lean                               bool
	lastActive                         time.Time
	promptedAt                         *time.Time
	contextTokens                      *int64
	// placeholderStuck: its last turn failed for a credential placeholder in its context, which a retry does not remove
	// (placeholderError: every harness but pi).
	placeholderStuck bool
}

// hasConversation mirrors resume: a harness that owns its conversation ID can retry a first turn that died before reporting it.
func (h sessionHead) hasConversation() bool {
	return h.harnessSessionID != "" || drivers[h.harness].ownsConversationID()
}

// latestSession is the newest session matching the request's harness and model (those it sets).
func (s Store) latestSession(request Request) (head sessionHead, found bool, err error) {
	db, err := s.database()
	if err != nil {
		return head, false, err
	}
	defer db.Close() //nolint:errcheck // read only.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	row, err := gen.New(db).LatestSession(ctx, gen.LatestSessionParams{
		Harness: nonEmpty(request.Harness), Model: nonEmpty(request.Model),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return head, false, nil
	}
	if err != nil {
		return head, false, fmt.Errorf("find latest session: %w", err)
	}
	head = sessionHead{id: row.ID, harness: row.Harness, cwd: row.Cwd, harnessSessionID: row.HarnessSessionID, lean: row.Lean, lastActive: time.Time{}, promptedAt: nil, contextTokens: nil, placeholderStuck: false}
	head.placeholderStuck = !row.ErrorRetriable && row.ErrorMessage.Valid && strings.HasPrefix(row.ErrorMessage.String, PlaceholderMessage)
	ended := row.StartedAt
	if row.EndedAt.Valid {
		ended = row.EndedAt.String
	}
	if head.lastActive, err = time.Parse(time.RFC3339Nano, ended); err != nil {
		return head, false, fmt.Errorf("decode session %s last turn time: %w", row.ID, err)
	}
	if head.promptedAt, err = parseOptionalTime(row.PromptedAt); err != nil {
		return head, false, fmt.Errorf("decode session %s prompt time: %w", row.ID, err)
	}
	if row.ContextTokens.Valid {
		head.contextTokens = &row.ContextTokens.Int64
	}
	return head, true, nil
}

// nonEmpty is a query's optional filter: nil when unset.
func nonEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}
