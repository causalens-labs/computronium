package harness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/causalens-labs/computronium/internal/harnessdb"
	"github.com/causalens-labs/computronium/internal/harnessdb/gen"
)

// Store keeps SQLite sessions and turns, with a lock file per session directory.
type Store struct {
	Dir string
}

// canonical validates a session ID, which also keeps it from escaping the store directory.
func canonical(id string) (string, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return "", fmt.Errorf("%w %q", ErrUnknownSession, id)
	}
	return parsed.String(), nil
}

func (s Store) sessionDir(id string) string { return filepath.Join(s.Dir, id) }

// lock takes an exclusive lock on the session, waiting up to ten seconds; a turn holds it from its start to its end.
func (s Store) lock(id string) (func() error, error) {
	return s.acquire(id, 10*time.Second)
}

// tryLock takes the session's lock without waiting, so a second run of a session fails with ErrBusy.
func (s Store) tryLock(id string) (func() error, error) {
	unlock, err := s.acquire(id, 0)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("%w %s", ErrBusy, id)
	}
	return unlock, err
}

func (s Store) acquire(id string, wait time.Duration) (func() error, error) {
	f, err := os.OpenFile(filepath.Join(s.sessionDir(id), "lock"), os.O_RDWR, 0) // #nosec G304 -- id is a parsed UUID.
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w %s", ErrUnknownSession, id)
	}
	if err != nil {
		return nil, fmt.Errorf("open session lock: %w", err)
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(10 * time.Millisecond) {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) // #nosec G115 -- fds fit in int.
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return nil, errors.Join(fmt.Errorf("lock session: %w", err), f.Close())
		}
	}
	// An explicit unlock frees the lock even if a concurrently forked child still holds a copy of the fd.
	return func() error {
		return errors.Join(syscall.Flock(int(f.Fd()), syscall.LOCK_UN), f.Close()) // #nosec G115 -- fds fit in int.
	}, nil
}

// create makes the session directory and lock file, failing if the session exists.
func (s Store) create(id string) error {
	db, err := s.database()
	if err != nil {
		return err
	}
	if err = db.Close(); err != nil {
		return fmt.Errorf("close harness SQLite: %w", err)
	}
	dir := s.sessionDir(id)
	if err = os.Mkdir(dir, 0o750); err != nil {
		return fmt.Errorf("create session dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600) // #nosec G304 -- id is a parsed UUID.
	if err != nil {
		return fmt.Errorf("create session lock: %w", err)
	}
	return wrap("close session lock", f.Close())
}

// migrate brings the schema up to date under the store initialization lock.
func (s Store) migrate(db *sql.DB) error {
	if err := os.MkdirAll(filepath.Join(s.Dir, "init"), 0o750); err != nil {
		return fmt.Errorf("create store dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, "init", "lock"), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- store-owned path.
	if err != nil {
		return fmt.Errorf("create init lock: %w", err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("close init lock: %w", err)
	}
	unlock, err := s.lock("init")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(harnessdb.Migrate(ctx, db), unlock())
}

// database opens a short-lived connection, first migrating a new store or one an older harness created.
// No SQLite transaction spans harness execution or polling.
func (s Store) database() (*sql.DB, error) {
	for attempt := 0; ; attempt++ {
		db, err := s.open()
		if err == nil || attempt == 5 || !harnessdb.Busy(err) {
			return db, err
		}
		time.Sleep(time.Duration(25<<attempt) * time.Millisecond)
	}
}

func (s Store) open() (*sql.DB, error) {
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return nil, fmt.Errorf("create harness dir: %w", err)
	}
	var databaseURL url.URL
	databaseURL.Scheme, databaseURL.Path = "file", filepath.Join(s.Dir, "harness.sqlite")
	db, err := harnessdb.Open(databaseURL.String())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// A failed check is retried by Migrate, which reports the real problem.
	if pending, pendingErr := harnessdb.Pending(ctx, db); pendingErr == nil && !pending {
		return db, nil
	}
	if err = s.migrate(db); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

func (s Store) read(id string) (Session, error) {
	db, err := s.database()
	if err != nil {
		return Session{}, err
	}
	defer db.Close() //nolint:errcheck // the read transaction is released before returning.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, rows, err := readRows(ctx, db, id)
	if err != nil {
		return Session{}, err
	}
	created, err := time.Parse(time.RFC3339Nano, record.CreatedAt)
	if err != nil {
		return Session{}, fmt.Errorf("decode session creation time: %w", err)
	}
	session := Session{
		MaxTokens: 0, NoTools: false,
		ID: record.ID, Harness: record.Harness, Model: record.Model, SystemPrompt: record.SystemPrompt,
		Cwd: record.Cwd, Status: "", HarnessSessionID: record.HarnessSessionID, CreatedAt: created, PromptedAt: nil,
		Turns: make([]Turn, 0, len(rows)), Error: nil, Skills: nil, Lean: record.Lean, Effort: record.Effort, ModelConfig: nil, MCPServers: nil, Updates: nil, Check: nil,
	}
	if session.PromptedAt, err = parseOptionalTime(record.PromptedAt); err != nil {
		return Session{}, fmt.Errorf("decode session %s prompt time: %w", id, err)
	}
	if err = json.Unmarshal(record.Skills, &session.Skills); err != nil {
		return Session{}, fmt.Errorf("decode session %s skills: %w", id, err)
	}
	if session.ModelConfig, err = s.readModel(id); err != nil {
		return Session{}, err
	}
	if session.MCPServers, err = s.readMCPServers(id); err != nil {
		return Session{}, err
	}
	for _, row := range rows {
		turn, err := decodeTurn(row)
		if err != nil {
			return Session{}, fmt.Errorf("decode session %s turn %d: %w", id, row.TurnIndex, err)
		}
		session.Turns = append(session.Turns, turn)
	}
	if len(session.Turns) == 0 {
		return Session{}, fmt.Errorf("session %s has no turns", id)
	}
	latest := session.Turns[len(session.Turns)-1]
	session.Status, session.Error = latest.Status, latest.Error
	return session, nil
}

// readRows reads session metadata and ordered turns from the same SQLite snapshot.
func readRows(ctx context.Context, db *sql.DB, id string) (gen.Session, []gen.Turn, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return gen.Session{}, nil, fmt.Errorf("begin session read: %w", err)
	}
	queries := gen.New(tx)
	record, err := queries.GetSession(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("%w %s", ErrUnknownSession, id)
	}
	if err != nil {
		return gen.Session{}, nil, errors.Join(fmt.Errorf("read session: %w", err), tx.Rollback())
	}
	rows, err := queries.GetTurns(ctx, id)
	if err != nil {
		return gen.Session{}, nil, errors.Join(fmt.Errorf("read turns: %w", err), tx.Rollback())
	}
	return record, rows, wrap("commit session read", tx.Commit())
}

// write commits session metadata and only its latest turn under the lifecycle lock.
func (s Store) write(session Session) error {
	if len(session.Turns) == 0 {
		return errors.New("cannot persist a session without a turn")
	}
	turn, err := encodeTurn(session.ID, len(session.Turns)-1, session.Turns[len(session.Turns)-1])
	if err != nil {
		return err
	}
	skills, err := jsonArray(session.Skills)
	if err != nil {
		return fmt.Errorf("encode session skills: %w", err)
	}
	db, err := s.database()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(writeRows(ctx, db, session, skills, turn), db.Close())
}

// jsonArray encodes a nil slice as [], which the column's check requires.
func jsonArray[T any](s []T) ([]byte, error) {
	if s == nil {
		s = []T{}
	}
	data, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("encode json array: %w", err)
	}
	return data, nil
}

func writeRows(ctx context.Context, db *sql.DB, session Session, skills []byte, turn gen.PutTurnParams) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin session write: %w", err)
	}
	queries := gen.New(tx)
	err = queries.PutSession(ctx, gen.PutSessionParams{
		ID: session.ID, Harness: session.Harness, Model: session.Model, SystemPrompt: session.SystemPrompt,
		Cwd: session.Cwd, HarnessSessionID: session.HarnessSessionID, CreatedAt: session.CreatedAt.UTC().Format(time.RFC3339Nano),
		Skills: skills, Lean: session.Lean, Effort: session.Effort, PromptedAt: optionalTime(session.PromptedAt),
	})
	if err == nil {
		err = queries.PutTurn(ctx, turn)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("write session turn: %w", err), tx.Rollback())
	}
	return wrap("commit session turn", tx.Commit())
}

func encodeTurn(sessionID string, index int, turn Turn) (gen.PutTurnParams, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return gen.PutTurnParams{}, fmt.Errorf("generate turn id: %w", err)
	}
	items, err := json.Marshal(turn.Items)
	if err != nil {
		return gen.PutTurnParams{}, fmt.Errorf("encode turn items: %w", err)
	}
	row := gen.PutTurnParams{
		ID: id.String(), SessionID: sessionID, TurnIndex: int64(index), Status: string(turn.Status),
		StartedAt: turn.StartedAt.UTC().Format(time.RFC3339Nano), EndedAt: sql.NullString{String: "", Valid: false},
		ExitCode: sql.NullInt64{Int64: 0, Valid: false}, InactivityLimit: int64(turn.InactivityLimit), RuntimeLimit: int64(turn.RuntimeLimit),
		Items: items, Result: turn.Result, InputTokens: sql.NullInt64{Int64: 0, Valid: false}, OutputTokens: sql.NullInt64{Int64: 0, Valid: false},
		ContextTokens: sql.NullInt64{Int64: 0, Valid: false},
		CostUsd:       sql.NullFloat64{Float64: 0, Valid: false}, ErrorMessage: sql.NullString{String: "", Valid: false}, ErrorRetriable: false,
	}
	if turn.EndedAt != nil {
		row.EndedAt = sql.NullString{String: turn.EndedAt.UTC().Format(time.RFC3339Nano), Valid: true}
	}
	if turn.ExitCode != nil {
		row.ExitCode = sql.NullInt64{Int64: int64(*turn.ExitCode), Valid: true}
	}
	if turn.Usage != nil {
		row.InputTokens = sql.NullInt64{Int64: turn.Usage.InputTokens, Valid: true}
		row.OutputTokens = sql.NullInt64{Int64: turn.Usage.OutputTokens, Valid: true}
		if turn.Usage.CostUSD != nil {
			row.CostUsd = sql.NullFloat64{Float64: *turn.Usage.CostUSD, Valid: true}
		}
	}
	if turn.ContextTokens != nil {
		row.ContextTokens = sql.NullInt64{Int64: *turn.ContextTokens, Valid: true}
	}
	if turn.Error != nil {
		row.ErrorMessage = sql.NullString{String: turn.Error.Message, Valid: true}
		row.ErrorRetriable = turn.Error.Retriable
	}
	return row, nil
}

func decodeTurn(row gen.Turn) (Turn, error) {
	turn := Turn{
		InactivityLimit: time.Duration(row.InactivityLimit), RuntimeLimit: time.Duration(row.RuntimeLimit),
		Status: Status(row.Status), StartedAt: time.Time{}, EndedAt: nil, ExitCode: nil, Items: nil, Result: row.Result, Usage: nil, ContextTokens: nil, Error: nil,
	}
	var err error
	turn.StartedAt, err = time.Parse(time.RFC3339Nano, row.StartedAt)
	if err != nil {
		return Turn{}, fmt.Errorf("decode start time: %w", err)
	}
	if row.EndedAt.Valid {
		ended, endErr := time.Parse(time.RFC3339Nano, row.EndedAt.String)
		if endErr != nil {
			return Turn{}, fmt.Errorf("decode end time: %w", endErr)
		}
		turn.EndedAt = &ended
	}
	if row.ExitCode.Valid {
		code := int(row.ExitCode.Int64)
		turn.ExitCode = &code
	}
	if err = json.Unmarshal(row.Items, &turn.Items); err != nil {
		return Turn{}, fmt.Errorf("decode turn items: %w", err)
	}
	if row.InputTokens.Valid {
		turn.Usage = &Usage{InputTokens: row.InputTokens.Int64, OutputTokens: row.OutputTokens.Int64, CostUSD: nil}
		if row.CostUsd.Valid {
			cost := row.CostUsd.Float64
			turn.Usage.CostUSD = &cost
		}
	}
	if row.ContextTokens.Valid {
		tokens := row.ContextTokens.Int64
		turn.ContextTokens = &tokens
	}
	if row.ErrorMessage.Valid {
		turn.Error = &Error{Message: row.ErrorMessage.String, Retriable: row.ErrorRetriable}
	}
	return turn, nil
}

func wrap(what string, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// optionalTime encodes t for a nullable time column.
func optionalTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{String: "", Valid: false}
	}
	return sql.NullString{String: t.UTC().Format(time.RFC3339Nano), Valid: true}
}

// parseOptionalTime decodes a nullable time column.
func parseOptionalTime(s sql.NullString) (*time.Time, error) {
	if !s.Valid {
		return nil, nil //nolint:nilnil // NULL is no time and no error.
	}
	t, err := time.Parse(time.RFC3339Nano, s.String)
	if err != nil {
		return nil, fmt.Errorf("parse time %q: %w", s.String, err)
	}
	return &t, nil
}
