// Package sandboxapi is the sandbox service: images built into VM packs, and one-shot commands of them, each run
// by the agent in a fresh VM once the host has its (cpu, memory, disk) free, or in the idle VM an earlier command of the
// same key kept. It knows nothing of its callers: admins hold the only credential.
package sandboxapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/causalens-labs/computronium/internal/sandboxagent"
	"github.com/causalens-labs/computronium/internal/sandboxdb"
	"github.com/causalens-labs/computronium/internal/sandboxdb/gen"
	"github.com/causalens-labs/computronium/internal/webclient"
)

// Capacity is an amount of host resources.
type Capacity struct {
	CPU         int64
	MemoryBytes int64
	DiskBytes   int64
}

func (c Capacity) add(o Capacity) Capacity {
	return Capacity{CPU: c.CPU + o.CPU, MemoryBytes: c.MemoryBytes + o.MemoryBytes, DiskBytes: c.DiskBytes + o.DiskBytes}
}

func (c Capacity) sub(o Capacity) Capacity {
	return Capacity{CPU: c.CPU - o.CPU, MemoryBytes: c.MemoryBytes - o.MemoryBytes, DiskBytes: c.DiskBytes - o.DiskBytes}
}

func (c Capacity) within(limit Capacity) bool {
	return c.CPU <= limit.CPU && c.MemoryBytes <= limit.MemoryBytes && c.DiskBytes <= limit.DiskBytes
}

// Config holds the service's dependencies and limits.
type Config struct {
	DB       *sql.DB
	Launcher Launcher
	Logger   *slog.Logger
	// DataDir holds each command's copied logs, under commands/<id>.
	DataDir string
	// Capacity bounds what running builds and commands and idle kept sandboxes use together; an image's (cpu, memory, disk) x replicas must fit in it.
	Capacity Capacity
	// LogLimitBytes caps each of a command's log files.
	LogLimitBytes int64
	// Retention is how long an ended command's record and logs are kept.
	Retention time.Duration
	// BootMargin is added to a command's phase timeouts and kill graces for its deadline, after which its VM is removed.
	BootMargin time.Duration
}

// Service owns the queue: it builds images and runs their commands through the launcher.
type Service struct {
	cfg Config
	q   *gen.Queries
	// bg tracks the queue and every build and command, which never return errors.
	bg errgroup.Group

	wake  chan struct{}
	sweep chan struct{}

	// enqueueMu serializes command creates, so one id is looked up and inserted at a time.
	enqueueMu sync.Mutex

	mu sync.Mutex
	// inputs holds queued commands' env and credentials (secrets), which are never stored.
	inputs map[string]commandInput
	// onEnd holds open commands' end hooks (secrets), which are never stored.
	onEnd map[string]hook
	// builds holds queued images' build env and layers (secrets), which are never stored.
	builds map[string]buildInput
	// running holds each running command's cancel channel, sandbox and connections.
	running map[string]*runningCommand
	// buildLogs holds building images' output so far, which the build log answers until the build records it.
	buildLogs map[string]*tailBuffer

	// waits is why each queued command did not start in the dispatcher's last pass, and since when it waits.
	waits map[string]commandWait

	// hooks sends on_end requests.
	hooks *http.Client
	// bindKey keys kept sandboxes' bindings; it dies with the process, as do the sandboxes.
	bindKey []byte
	// draining is set by Drain: nothing new starts or is accepted.
	draining atomic.Bool
}

// Why a queued command waits, as the API's queued_reason.
const (
	waitImage    = "image_building"
	waitReplica  = "slots_busy"
	waitRoom     = "no_room"
	waitStopping = "vm_stopping"
)

// commandWait is a queued command's wait: why, and since when.
type commandWait struct {
	reason string
	since  time.Time
}

// runningCommand is a running command's live state.
type runningCommand struct {
	// cancel is closed by a cancel.
	cancel chan struct{}
	// done is closed once the command's end is recorded, ending its connections.
	done    chan struct{}
	sandbox string
	// conns counts its open connections.
	conns int
}

// commandInput is what a create hands its command besides the stored spec.
type commandInput struct {
	env         map[string]string
	credentials []Credential
	escalation  []Credential
}

// hook is a request a command's or build's end triggers: a POST to url with headers (secrets).
type hook struct {
	url     string
	headers map[string]string
}

// sweepRetry is how often the sweeper retries removing packs that failed to go.
const sweepRetry = time.Minute

// buildMargin is added to an image's build timeout for the steps around the build command (create, install, pack).
const buildMargin = 15 * time.Minute

// shutdownWrite bounds a record written after the service's context ended.
const shutdownWrite = 10 * time.Second

// Start reconciles what an earlier run left and starts the queue, which runs until ctx ends; then call Wait.
func Start(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.DB == nil || cfg.Launcher == nil || cfg.Logger == nil || cfg.DataDir == "" || cfg.LogLimitBytes <= 0 || cfg.BootMargin <= 0 || cfg.Retention <= 0 {
		return nil, errors.New("db, launcher, logger, data dir, log limit, boot margin and retention are required")
	}
	s := &Service{
		cfg: cfg, q: gen.New(cfg.DB), bg: errgroup.Group{},
		wake: make(chan struct{}, 1), sweep: make(chan struct{}, 1),
		enqueueMu: sync.Mutex{}, mu: sync.Mutex{}, inputs: map[string]commandInput{}, onEnd: map[string]hook{}, builds: map[string]buildInput{}, running: map[string]*runningCommand{}, waits: map[string]commandWait{},
		buildLogs: map[string]*tailBuffer{},
		hooks:     noRedirects(webclient.New(webclient.WithTimeout(5*time.Second), webclient.WithRetry(2, time.Second, webclient.RetryWrites()))),
		bindKey:   make([]byte, 32), draining: atomic.Bool{},
	}
	if _, err := rand.Read(s.bindKey); err != nil {
		return nil, fmt.Errorf("generate binding key: %w", err)
	}
	if err := s.reconcile(ctx); err != nil {
		return nil, err
	}
	s.bg.Go(func() error {
		s.dispatch(ctx)
		return nil
	})
	s.bg.Go(func() error {
		s.sweeper(ctx)
		return nil
	})
	return s, nil
}

// Wait blocks until the queue and every build and command stopped, after the context given to Start ended.
func (s *Service) Wait() {
	if err := s.bg.Wait(); err != nil {
		s.cfg.Logger.Error("background work", "error", err)
	}
}

// Drain readies a stop: it starts and accepts nothing more, cancels every running command so its teardown runs, and
// waits until they all ended or ctx ends. Queued commands stay queued, for the next start to mark lost.
func (s *Service) Drain(ctx context.Context) {
	s.mu.Lock()
	s.draining.Store(true)
	ids, done := make([]string, 0, len(s.running)), make([]chan struct{}, 0, len(s.running))
	for id, r := range s.running {
		ids, done = append(ids, id), append(done, r.done)
	}
	s.mu.Unlock()
	s.cfg.Logger.InfoContext(ctx, "draining: cancelling running commands", "count", len(ids))
	for _, id := range ids {
		if err := s.cancelCommand(ctx, id); err != nil {
			s.cfg.Logger.ErrorContext(ctx, "cancel command to drain", "command", id, "error", err)
		}
	}
	for i, ch := range done {
		select {
		case <-ch:
		case <-ctx.Done():
			s.cfg.Logger.WarnContext(ctx, "drain timed out; the stop aborts the commands left", "left", len(done)-i)
			return
		}
	}
}

// reconcile ends what a restart interrupted: nothing outlives the process that ran it (no restart survival by design).
func (s *Service) reconcile(ctx context.Context) error {
	now := sandboxdb.Timestamp(time.Now())
	if err := s.q.LoseOpenCommands(ctx, gen.LoseOpenCommandsParams{Error: "service restarted", Now: nullable(now)}); err != nil {
		return fmt.Errorf("lose open commands: %w", err)
	}
	if err := s.q.FailInterruptedBuilds(ctx, gen.FailInterruptedBuildsParams{Error: "service restarted, losing the build; build it again", UpdatedAt: now}); err != nil {
		return fmt.Errorf("fail interrupted builds: %w", err)
	}
	if err := s.q.DeleteAllSandboxes(ctx); err != nil {
		return fmt.Errorf("forget kept sandboxes: %w", err)
	}
	if err := s.cfg.Launcher.Cleanup(ctx); err != nil {
		return fmt.Errorf("remove leftover sandboxes: %w", err)
	}
	return nil
}

func (s *Service) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// dispatch starts queued builds, then queued commands, oldest first, while the host has capacity for their VM.
func (s *Service) dispatch(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := s.dispatchOnce(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.ErrorContext(ctx, "dispatch commands", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		}
	}
}

// dispatchOnce starts what it can, then keeps why each command left queued waits.
func (s *Service) dispatchOnce(ctx context.Context) error {
	if s.draining.Load() {
		return nil
	}
	waits := map[string]string{}
	err := s.startQueued(ctx, waits)
	if errors.Is(err, errIdleGone) {
		// The next pass plans the command again, keeping it first in line; until then the last pass's waits stand.
		s.poke()
		return nil
	}
	if err != nil {
		return err
	}
	s.setWaits(ctx, waits)
	return nil
}

// startQueued is the only place builds and commands start, so the capacity it sums cannot grow under it. It fills waits with
// why each command it leaves queued waits; those behind the first in line wait for what that one does.
func (s *Service) startQueued(ctx context.Context, waits map[string]string) error {
	hold := func(cmds []gen.Command, reason string) {
		for _, c := range cmds {
			waits[c.ID] = reason
		}
	}
	builds, err := s.q.QueuedImages(ctx)
	if err != nil {
		return fmt.Errorf("list queued images: %w", err)
	}
	queued, err := s.q.QueuedCommands(ctx)
	if err != nil {
		return fmt.Errorf("list queued commands: %w", err)
	}
	if len(builds) == 0 && len(queued) == 0 {
		return nil
	}
	r, err := s.readReleases(ctx)
	if err != nil {
		return err
	}
	used, running := r.used, r.running
	for _, img := range builds {
		need := Capacity{CPU: img.Cpu, MemoryBytes: img.MemoryBytes, DiskBytes: img.DiskBytes}
		if !used.add(need).within(s.cfg.Capacity) {
			// A build that does not fit holds back the commands too, so it is never starved.
			stopping, roomErr := s.makeRoom(ctx, need, "")
			hold(queued, roomWait(stopping))
			return roomErr
		}
		started, startErr := s.startBuild(ctx, img)
		if startErr != nil {
			return startErr
		}
		if started {
			used = used.add(need)
		}
	}
	// claimed counts the commands of this pass waiting on a replica, free or in release, per image.
	images, claimed := map[string]gen.Image{}, map[string]int64{}
	for i, c := range queued {
		img, ok := images[c.ImageID]
		if !ok {
			if img, err = s.q.GetImage(ctx, c.ImageID); err != nil {
				return fmt.Errorf("load image %s: %w", c.ImageID, err)
			}
			images[c.ImageID] = img
		}
		switch img.State {
		case sandboxdb.ImageUnbuilt, sandboxdb.ImageQueued, sandboxdb.ImageBuilding:
			waits[c.ID] = waitImage
			continue
		case sandboxdb.ImageFailed, sandboxdb.ImageDeleting:
			s.end(ctx, c.ID, sandboxdb.CommandFailed, nil, "image "+img.State)
			continue
		}
		if cs, ok := decodeSpec(c.Spec); ok && cs.Escalation != nil && !time.Now().Before(cs.Escalation.Until) {
			// It waited in the queue past its escalation's end: it never runs escalated, and compc's next run is on the base.
			s.end(ctx, c.ID, sandboxdb.CommandFailed, nil, "escalation ended before the command started")
			continue
		}
		sb, err := s.plan(ctx, img, c)
		if errors.Is(err, errIdleStopping) {
			// The sweeper pokes the queue once the stop ends, and the command stays first in line meanwhile.
			hold(queued[i:], waitStopping)
			return nil
		}
		if err != nil {
			return err
		}
		// A reused standby already holds its replica and capacity, which pass to the command; a stopped one holds its disk.
		holds := sb.reused && !sb.stopped
		need := Capacity{CPU: img.Cpu, MemoryBytes: img.MemoryBytes, DiskBytes: img.DiskBytes}
		if sb.stopped {
			need.DiskBytes = 0
		}
		if !holds && running[img.ID]+claimed[img.ID] >= img.Replicas {
			stopping, freeErr := s.freeReplica(ctx, img, claimed[img.ID])
			if freeErr != nil {
				return freeErr
			}
			waits[c.ID] = waitReplica
			if stopping {
				waits[c.ID] = waitStopping
			}
			// This command claims the free replica or release in flight, so the image's next blocked command frees another.
			claimed[img.ID]++
			continue
		}
		if !holds && !used.add(need).within(s.cfg.Capacity) {
			// The oldest command that does not fit waits first, so smaller later ones never starve it.
			stopping, roomErr := s.makeRoom(ctx, need, sb.protect())
			hold(queued[i:], roomWait(stopping))
			return roomErr
		}
		started, err := s.start(ctx, img, c, sb)
		if err != nil {
			return err
		}
		if started && !holds {
			running[img.ID]++
			used = used.add(need)
		}
	}
	return nil
}

// roomWait is why a command that does not fit waits, stopping being whether an idle VM stops to make it fit.
func roomWait(stopping bool) string {
	if stopping {
		return waitStopping
	}
	return waitRoom
}

// setWaits replaces why each queued command waits, logging those that began or stopped waiting.
func (s *Service) setWaits(ctx context.Context, reasons map[string]string) {
	now, waits := time.Now(), make(map[string]commandWait, len(reasons))
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, reason := range reasons {
		w, ok := s.waits[id]
		if !ok {
			w.since = now
			s.cfg.Logger.InfoContext(ctx, "command waits", "command", id, "reason", reason)
		}
		w.reason = reason
		waits[id] = w
	}
	for id, w := range s.waits {
		if _, ok := waits[id]; !ok {
			s.cfg.Logger.InfoContext(ctx, "command stopped waiting", "command", id, "waited", now.Sub(w.since).Round(time.Millisecond))
		}
	}
	s.waits = waits
}

// sandboxRun is the sandbox a command runs in: a fresh one unless reused, kept afterwards when keep is set.
type sandboxRun struct {
	id     string
	reused bool
	// stopped is a reused sandbox that was stopped, so it boots again and needs a replica, cpu and memory.
	stopped bool
	keep    *Keep
	binding []byte
	// rebind is a reused sandbox bound to another escalation, which it takes before the command runs.
	rebind bool
	// escalation is the binding's escalation part, nil without one, which ends at until.
	escalation []byte
	until      sql.NullString
}

// protect is the sandbox that making room for the command must not evict: its reused stopped one.
func (sb sandboxRun) protect() string {
	if sb.stopped {
		return sb.id
	}
	return ""
}

// errIdleStopping is a command whose key's idle sandbox could serve it once its stop ends.
var errIdleStopping = errors.New("idle sandbox of the key is stopping")

// plan picks a command's sandbox: its key's idle one when it can serve the command, else retires that and picks a fresh one.
func (s *Service) plan(ctx context.Context, img gen.Image, c gen.Command) (sandboxRun, error) {
	fresh := sandboxRun{id: c.ID, reused: false, stopped: false, keep: nil, binding: nil, rebind: false, escalation: nil, until: sql.NullString{String: "", Valid: false}}
	cs, ok := decodeSpec(c.Spec)
	// run reports an invalid spec.
	if !ok || cs.Keep == nil {
		return fresh, nil
	}
	s.mu.Lock()
	in := s.inputs[c.ID]
	s.mu.Unlock()
	binding, err := s.binding(cs.EgressHosts, in.credentials, cs.Keep.Fingerprint)
	if err != nil {
		return fresh, err
	}
	escalation, until, err := s.escalationBinding(cs.Escalation, in.escalation)
	if err != nil {
		return fresh, err
	}
	idle, err := s.q.IdleByKey(ctx, cs.Keep.Key)
	if err != nil {
		return fresh, fmt.Errorf("find idle sandbox of command %s: %w", c.ID, err)
	}
	now, stopping := sandboxdb.Timestamp(time.Now()), false
	for _, sb := range idle {
		fits := sb.ImageID == img.ID && sb.Build == img.Build && sb.Cpu == img.Cpu && sb.MemoryBytes == img.MemoryBytes &&
			sb.DiskBytes == img.DiskBytes && hmac.Equal(sb.Binding, binding) && sb.ExpiresAt.String > now
		switch {
		case fits && sb.State == sandboxdb.SandboxStopping:
			stopping = true
		case fits:
			// Another escalation rebinds it in place rather than retire it, so its disk survives escalating and ending.
			return sandboxRun{
				id: sb.ID, reused: true, stopped: sb.State == sandboxdb.SandboxStopped, keep: cs.Keep, binding: binding,
				rebind: !hmac.Equal(sb.Escalation, escalation), escalation: escalation, until: until,
			}, nil
		case sb.State != sandboxdb.SandboxStopping:
			if _, err = s.q.RetireIdle(ctx, sb.ID); err != nil {
				return fresh, fmt.Errorf("retire sandbox %s: %w", sb.ID, err)
			}
			s.sweepSoon()
		}
	}
	if stopping {
		return fresh, errIdleStopping
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fresh, fmt.Errorf("new sandbox id: %w", err)
	}
	return sandboxRun{id: id.String(), reused: false, stopped: false, keep: cs.Keep, binding: binding, rebind: false, escalation: escalation, until: until}, nil
}

func decodeSpec(spec string) (commandSpec, bool) {
	var cs commandSpec
	return cs, json.Unmarshal([]byte(spec), &cs) == nil
}

// binding is a sandbox's egress, credentials and keep fingerprint, fixed when it boots, as an HMAC under this process's key.
func (s *Service) binding(egressHosts []string, creds []Credential, fingerprint string) ([]byte, error) {
	return s.mac(struct {
		EgressHosts []string     `json:"egress_hosts"`
		Credentials []Credential `json:"credentials"`
		Fingerprint string       `json:"fingerprint"`
	}{egressHosts, creds, fingerprint})
}

// escalationBinding is an escalation's HMAC as binding's, with its end; nil and null without one.
func (s *Service) escalationBinding(e *Escalation, creds []Credential) ([]byte, sql.NullString, error) {
	none := sql.NullString{String: "", Valid: false}
	if e == nil {
		return nil, none, nil
	}
	mac, err := s.mac(struct {
		Escalation
		Credentials []Credential `json:"credentials"`
	}{*e, creds})
	if err != nil {
		return nil, none, err
	}
	return mac, nullable(sandboxdb.Timestamp(e.Until)), nil
}

// mac is v's JSON as an HMAC under this process's key.
func (s *Service) mac(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode sandbox binding: %w", err)
	}
	mac := hmac.New(sha256.New, s.bindKey)
	if _, err = mac.Write(b); err != nil {
		return nil, fmt.Errorf("hash sandbox binding: %w", err)
	}
	return mac.Sum(nil), nil
}

// errIdleGone is a planned reuse whose sandbox expired or retired before the command claimed it.
var errIdleGone = errors.New("idle sandbox gone before its claim")

// start marks a queued command running in its planned sandbox and runs it in the background; false when it was no
// longer queued.
func (s *Service) start(ctx context.Context, img gen.Image, c gen.Command, sb sandboxRun) (bool, error) {
	// The cancel channel exists before the row is running, so a cancel that sees it running finds the channel.
	cancel := make(chan struct{})
	s.mu.Lock()
	// Checked under mu, so Drain sees every command that starts.
	if s.draining.Load() {
		s.mu.Unlock()
		return false, nil
	}
	s.running[c.ID] = &runningCommand{cancel: cancel, done: make(chan struct{}), sandbox: sb.id, conns: 0}
	s.mu.Unlock()
	started, err := s.startCommand(ctx, c, sb)
	if err != nil || !started {
		s.forget(c.ID)
		return false, err
	}
	s.bg.Go(func() error {
		s.run(ctx, img, c, sb, cancel)
		return nil
	})
	return true, nil
}

// startCommand marks the command running in sb, which it claims when reused and records when kept, in one transaction.
func (s *Service) startCommand(ctx context.Context, c gen.Command, sb sandboxRun) (bool, error) {
	tx, err := s.cfg.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin start of command %s: %w", c.ID, err)
	}
	defer s.rollback(ctx, tx)
	q := s.q.WithTx(tx)
	now := sandboxdb.Timestamp(time.Now())
	switch {
	case sb.reused:
		from := sandboxdb.SandboxStandby
		if sb.stopped {
			from = sandboxdb.SandboxStopped
		}
		// runSandbox boots a stopped one again and restarts one it rebinds.
		booted := sql.NullString{String: "", Valid: false}
		if sb.stopped || sb.rebind {
			booted = nullable(now)
		}
		n, claimErr := q.ClaimIdle(ctx, gen.ClaimIdleParams{Now: now, BootedAt: booted, Escalation: sb.escalation, EscalatedUntil: sb.until, ID: sb.id, State: from})
		if claimErr != nil {
			return false, fmt.Errorf("claim sandbox %s: %w", sb.id, claimErr)
		}
		if n == 0 {
			return false, errIdleGone
		}
	case sb.keep != nil:
		err = q.InsertBusySandbox(ctx, gen.InsertBusySandboxParams{
			ID: sb.id, Key: sb.keep.Key, Binding: sb.binding, Escalation: sb.escalation, EscalatedUntil: sb.until, Now: now, ImageID: c.ImageID,
		})
		if err != nil {
			return false, fmt.Errorf("record sandbox of command %s: %w", c.ID, err)
		}
	}
	n, err := q.StartCommand(ctx, gen.StartCommandParams{ID: c.ID, SandboxID: nullable(sb.id), Now: nullable(now)})
	if err != nil {
		return false, fmt.Errorf("start command %s: %w", c.ID, err)
	}
	if n == 0 {
		return false, nil
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("commit start of command %s: %w", c.ID, err)
	}
	return true, nil
}

func (s *Service) rollback(ctx context.Context, tx *sql.Tx) {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		s.cfg.Logger.ErrorContext(ctx, "roll back", "error", err)
	}
}

// run runs one command in its sandbox and records how it ended.
func (s *Service) run(svcCtx context.Context, img gen.Image, c gen.Command, sb sandboxRun, cancel chan struct{}) {
	defer s.forget(c.ID)
	logger := s.cfg.Logger.With("command", c.ID, "image", img.ID, "sandbox", sb.id)
	var cs commandSpec
	if err := json.Unmarshal([]byte(c.Spec), &cs); err != nil {
		logger.ErrorContext(svcCtx, "decode command spec", "error", err)
		s.drop(svcCtx, logger, sb)
		s.end(svcCtx, c.ID, sandboxdb.CommandFailed, nil, "invalid command spec")
		return
	}
	job := cs.Job
	s.mu.Lock()
	in := s.inputs[c.ID]
	delete(s.inputs, c.ID)
	s.mu.Unlock()
	job.Env = in.env
	logDir := s.logDir(c.ID)
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		logger.ErrorContext(svcCtx, "create log dir", "error", err)
		s.drop(svcCtx, logger, sb)
		s.end(svcCtx, c.ID, sandboxdb.CommandFailed, nil, sandboxFailed(err))
		return
	}
	ctx, stop := context.WithTimeout(svcCtx, s.deadline(job))
	defer stop()
	spec := SandboxSpec{
		ID: sb.id, ImageID: img.ID, CPU: img.Cpu, MemoryBytes: img.MemoryBytes, DiskBytes: img.DiskBytes, LogDir: logDir,
		EgressHosts: cs.EgressHosts, Credentials: in.credentials, EscalationHosts: nil, EscalationCredentials: in.escalation,
	}
	if cs.Escalation != nil {
		spec.EscalationHosts = cs.Escalation.EgressHosts
		// The escalation ends by cancelling the command (finished if only teardown was left), so its VM stays kept. Its teardown still runs, with the escalated
		// credentials and hosts, for up to the teardown timeout past until: an accepted gap. idle then stops
		// the VM at once.
		end := time.AfterFunc(time.Until(cs.Escalation.Until), func() {
			if err := s.cancelCommand(context.WithoutCancel(svcCtx), c.ID); err != nil {
				logger.ErrorContext(svcCtx, "cancel command at its escalation's end", "error", err)
			}
		})
		defer end.Stop()
	}
	status, err := s.runSandbox(ctx, logger, sb, spec, job, cancel)
	switch {
	case err == nil && status.Cancelled && s.draining.Load():
		s.end(svcCtx, c.ID, sandboxdb.CommandCancelled, &status, "service stopping")
	case err == nil && status.Cancelled:
		s.end(svcCtx, c.ID, sandboxdb.CommandCancelled, &status, "")
	case err == nil:
		s.end(svcCtx, c.ID, sandboxdb.CommandFinished, &status, "")
	case svcCtx.Err() != nil:
		s.end(svcCtx, c.ID, sandboxdb.CommandLost, nil, "service stopped")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		logger.WarnContext(svcCtx, "command passed its deadline", "error", err)
		s.end(svcCtx, c.ID, sandboxdb.CommandFailed, nil, "deadline exceeded: the sandbox did not end within its phase timeouts")
	default:
		logger.ErrorContext(svcCtx, "run sandbox", "error", err)
		s.end(svcCtx, c.ID, sandboxdb.CommandFailed, nil, sandboxFailed(err))
	}
}

// runSandbox boots the command's sandbox unless it reuses a standby and has it run job. Then it keeps the sandbox idle when the
// command keeps it and the job ran (finished or cancelled), else removes it.
func (s *Service) runSandbox(ctx context.Context, logger *slog.Logger, sb sandboxRun, spec SandboxSpec, job sandboxagent.Job, cancel <-chan struct{}) (status sandboxagent.Status, err error) {
	defer func() {
		if err == nil && sb.keep != nil {
			wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWrite)
			defer wcancel()
			idleErr := s.idle(wctx, sb.id, *sb.keep)
			if idleErr == nil {
				return
			}
			logger.ErrorContext(wctx, "keep sandbox", "error", idleErr)
		}
		s.drop(ctx, logger, sb)
	}()
	switch {
	case sb.rebind:
		err = s.cfg.Launcher.Rebind(ctx, spec)
	case !sb.reused || sb.stopped:
		err = s.cfg.Launcher.Boot(ctx, spec)
	}
	if err != nil {
		return status, err
	}
	return s.cfg.Launcher.Exec(ctx, spec, job, cancel)
}

// drop removes a command's sandbox and forgets it when kept; a sandbox left behind is removed at the next start (Cleanup).
func (s *Service) drop(ctx context.Context, logger *slog.Logger, sb sandboxRun) {
	if err := s.cfg.Launcher.Remove(ctx, sb.id); err != nil {
		logger.ErrorContext(ctx, "remove sandbox", "error", err)
	}
	if sb.keep == nil {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWrite)
	defer cancel()
	if err := s.q.DeleteSandbox(wctx, sb.id); err != nil {
		logger.ErrorContext(wctx, "forget sandbox", "error", err)
	}
}

// idle leaves a kept sandbox standing by for its key's next command until its ttl passes or queued work evicts it,
// displacing the key's earlier idle sandbox.
func (s *Service) idle(ctx context.Context, id string, keep Keep) error {
	tx, err := s.cfg.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin idling sandbox %s: %w", id, err)
	}
	defer s.rollback(ctx, tx)
	q := s.q.WithTx(tx)
	displaced, err := q.DisplaceIdle(ctx, keep.Key)
	if err != nil {
		return fmt.Errorf("displace idle sandbox of key: %w", err)
	}
	now := time.Now()
	state, err := q.IdleSandbox(ctx, gen.IdleSandboxParams{
		Now: sandboxdb.Timestamp(now), ExpiresAt: nullable(sandboxdb.Timestamp(now.Add(time.Duration(keep.TTLSeconds) * time.Second))), ID: id,
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("idle sandbox %s: %w", id, err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit idling sandbox %s: %w", id, err)
	}
	// One whose escalation ended goes stopping, not standby: the sweeper stops it now, taking its credentials' values.
	if displaced > 0 || state == sandboxdb.SandboxStopping {
		s.sweepSoon()
	}
	return nil
}

// maxSandboxFailure caps a failed sandbox's error as its command's; the service log has it whole.
const maxSandboxFailure = 300

// sandboxFailed is a command's error for a sandbox that failed with err: its first line, cut in the middle to keep the
// cause at its end, e.g. "No space left on device".
func sandboxFailed(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	if r := []rune(line); len(r) > maxSandboxFailure {
		line = string(r[:maxSandboxFailure/3]) + " … " + string(r[len(r)-maxSandboxFailure*2/3:])
	}
	return "sandbox failed: " + line
}

// deadline is how long a command's sandbox may live: every phase at its timeout and kill grace, plus booting.
func (s *Service) deadline(job sandboxagent.Job) time.Duration {
	d := s.cfg.BootMargin
	for _, phase := range sandboxagent.Phases {
		if step := job.Step(phase); step != nil {
			d += step.Timeout + job.KillGrace
		}
	}
	return d
}

func (s *Service) forget(id string) {
	s.mu.Lock()
	if r, ok := s.running[id]; ok {
		close(r.done)
		delete(s.running, id)
	}
	s.mu.Unlock()
	s.poke()
}

// end records how an open command ended and wakes its waiters; a command that already ended is left as is.
func (s *Service) end(ctx context.Context, id, state string, status *sandboxagent.Status, reason string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWrite)
	defer cancel()
	var statusJSON sql.NullString
	if status != nil {
		b, err := json.Marshal(status)
		if err != nil {
			s.cfg.Logger.ErrorContext(ctx, "encode command status", "command", id, "error", err)
		} else {
			statusJSON = sql.NullString{String: string(b), Valid: true}
		}
	}
	if _, err := s.q.EndCommand(ctx, gen.EndCommandParams{State: state, Status: statusJSON, Error: reason, Now: nullable(sandboxdb.Timestamp(time.Now())), ID: id}); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "record command end", "command", id, "state", state, "error", err)
	}
	s.mu.Lock()
	delete(s.inputs, id)
	h, ok := s.onEnd[id]
	delete(s.onEnd, id)
	s.mu.Unlock()
	if ok {
		s.bg.Go(func() error {
			s.callHook(context.WithoutCancel(ctx), "command", id, h)
			return nil
		})
	}
}

// callHook POSTs the on_end of the command or image (kind) id, best effort; its errors are logged without the URL, which may hold secrets.
func (s *Service) callHook(ctx context.Context, kind, id string, h hook) {
	level := slog.LevelWarn
	err := func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.url, http.NoBody)
		if err != nil {
			// Its error would name the URL; create validated it, so this does not happen.
			return errors.New("invalid request")
		}
		for k, v := range h.headers {
			req.Header.Set(k, v)
		}
		resp, err := s.hooks.Do(req)
		if err != nil {
			if ue, isURL := errors.AsType[*url.Error](err); isURL {
				return ue.Err
			}
			return fmt.Errorf("post: %w", err)
		}
		if resp.StatusCode >= 300 {
			// A caller that no longer wants the call, e.g. one that revoked its token, is no fault.
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
				level = slog.LevelInfo
			}
			return errors.Join(fmt.Errorf("answered %d", resp.StatusCode), resp.Body.Close())
		}
		return resp.Body.Close()
	}()
	if err != nil {
		s.cfg.Logger.Log(ctx, level, "send on_end", kind, id, "error", err)
	}
}

// noRedirects keeps a hook's headers from following a redirect to another host.
func noRedirects(c *http.Client) *http.Client {
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func nullable(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

func (s *Service) logDir(id string) string { return filepath.Join(s.cfg.DataDir, "commands", id) }

// errCommandIDTaken is a create whose id names a command of another image or spec.
var errCommandIDTaken = errors.New("a command with this id exists with a different image or spec")

// enqueue records a command and holds its input in memory until it starts, and its on_end until it ends; an existing
// command of the same id, image and spec is returned as is (created false), its input and on_end untouched.
func (s *Service) enqueue(ctx context.Context, id, imageID string, cs commandSpec, in commandInput, onEnd *hook) (c gen.Command, created bool, err error) {
	spec, err := json.Marshal(cs)
	if err != nil {
		return gen.Command{}, false, fmt.Errorf("encode command spec: %w", err)
	}
	// Serialized, so a retry never sees another create of its id between lookup and insert.
	s.enqueueMu.Lock()
	defer s.enqueueMu.Unlock()
	switch old, getErr := s.q.GetCommand(ctx, id); {
	case getErr == nil:
		if old.ImageID != imageID || old.Spec != string(spec) {
			return gen.Command{}, false, errCommandIDTaken
		}
		return old, false, nil
	case !errors.Is(getErr, sql.ErrNoRows):
		return gen.Command{}, false, fmt.Errorf("get command %s: %w", id, getErr)
	}
	// The input is in place before the row exists, so the queue never starts the command without it.
	s.mu.Lock()
	s.inputs[id] = commandInput{env: maps.Clone(in.env), credentials: slices.Clone(in.credentials), escalation: slices.Clone(in.escalation)}
	if onEnd != nil {
		s.onEnd[id] = hook{url: onEnd.url, headers: maps.Clone(onEnd.headers)}
	}
	s.mu.Unlock()
	c, err = s.q.InsertCommand(ctx, gen.InsertCommandParams{ID: id, ImageID: imageID, Spec: string(spec), CreatedAt: sandboxdb.Timestamp(time.Now())})
	if err != nil {
		s.mu.Lock()
		delete(s.inputs, id)
		delete(s.onEnd, id)
		s.mu.Unlock()
		return gen.Command{}, false, fmt.Errorf("insert command: %w", err)
	}
	s.poke()
	return c, true, nil
}

// cancelCommand ends a queued command at once, or asks a running one's agent to cancel; an ended command is left as is.
func (s *Service) cancelCommand(ctx context.Context, id string) error {
	n, err := s.q.CancelQueued(ctx, gen.CancelQueuedParams{ID: id, Now: nullable(sandboxdb.Timestamp(time.Now()))})
	if err != nil {
		return fmt.Errorf("cancel queued command: %w", err)
	}
	if n > 0 {
		s.end(ctx, id, sandboxdb.CommandCancelled, nil, "")
		return nil
	}
	if n, err = s.q.RequestCancel(ctx, id); err != nil {
		return fmt.Errorf("request cancel: %w", err)
	}
	if n == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.running[id]; ok {
		select {
		case <-r.cancel:
		default:
			close(r.cancel)
		}
	}
	return nil
}

// buildInput is what a build request hands its build besides the stored spec.
type buildInput struct {
	env          map[string]string
	layers       []sandboxagent.Layer
	egressHosts  []string
	fromPrevious bool
	onEnd        *hook
}

// requestBuild queues an unbuilt or failed image's build, holding its input in memory until the build starts (its on_end until it ends); false when
// the image was in another state.
func (s *Service) requestBuild(ctx context.Context, id string, in buildInput) (bool, error) {
	// Holding the lock across the queueing keeps startBuild from taking the env before it is in place.
	s.mu.Lock()
	n, err := s.q.RequestBuild(ctx, gen.RequestBuildParams{Now: sandboxdb.Timestamp(time.Now()), ID: id})
	if err == nil && n > 0 {
		b := buildInput{env: maps.Clone(in.env), layers: slices.Clone(in.layers), egressHosts: slices.Clone(in.egressHosts), fromPrevious: in.fromPrevious, onEnd: nil}
		if in.onEnd != nil {
			b.onEnd = &hook{url: in.onEnd.url, headers: maps.Clone(in.onEnd.headers)}
		}
		s.builds[id] = b
	}
	s.mu.Unlock()
	if err != nil {
		return false, fmt.Errorf("request build of image %s: %w", id, err)
	}
	if n == 0 {
		return false, nil
	}
	s.poke()
	return true, nil
}

// startBuild marks a queued image building and builds it in the background; false when it was no longer queued.
func (s *Service) startBuild(ctx context.Context, img gen.Image) (bool, error) {
	n, err := s.q.StartBuild(ctx, gen.StartBuildParams{Now: sandboxdb.Timestamp(time.Now()), ID: img.ID})
	if err != nil {
		return false, fmt.Errorf("mark image %s building: %w", img.ID, err)
	}
	if n == 0 {
		return false, nil
	}
	s.mu.Lock()
	in := s.builds[img.ID]
	delete(s.builds, img.ID)
	s.mu.Unlock()
	s.bg.Go(func() error {
		s.build(ctx, img, in)
		return nil
	})
	return true, nil
}

// build runs a building image's build and records how it ended.
func (s *Service) build(svcCtx context.Context, img gen.Image, in buildInput) {
	logger := s.cfg.Logger.With("image", img.ID)
	log := newTailBuffer(buildLogBytes)
	s.mu.Lock()
	s.buildLogs[img.ID] = log
	s.mu.Unlock()
	state, reason, size := sandboxdb.ImageFailed, "invalid build argv", int64(0)
	var argv []string
	if err := json.Unmarshal([]byte(img.BuildArgv), &argv); err != nil {
		logger.ErrorContext(svcCtx, "decode build argv", "error", err)
	} else {
		timeout := time.Duration(img.BuildTimeoutMs) * time.Millisecond
		ctx, cancel := context.WithTimeout(svcCtx, timeout+buildMargin)
		defer cancel()
		// A rebuild replaces the pack of the image's previous build, unless it builds on it.
		if !in.fromPrevious {
			if err = s.cfg.Launcher.RemoveImage(ctx, img.ID); err != nil {
				err = fmt.Errorf("remove the previous build's pack: %w", err)
			}
		}
		if err == nil {
			spec := ImageSpec{
				ID: img.ID, BaseImage: img.BaseImage, BuildArgv: argv, BuildEnv: in.env, Layers: in.layers, BuildTimeout: timeout, CPU: img.Cpu, MemoryBytes: img.MemoryBytes, DiskBytes: img.DiskBytes,
				EgressHosts: in.egressHosts, FromPrevious: in.fromPrevious,
			}
			size, err = s.cfg.Launcher.Build(ctx, spec, log)
		}
		state, reason = sandboxdb.ImageReady, ""
		if err != nil {
			logger.WarnContext(svcCtx, "build image", "error", err)
			state, reason = sandboxdb.ImageFailed, buildFailure(svcCtx, ctx, err)
			log.add(fmt.Appendf(nil, "\nbuild failed: %v\n", err))
		}
	}
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(svcCtx), shutdownWrite)
	defer wcancel()
	if err := s.q.FinishImageBuild(wctx, gen.FinishImageBuildParams{State: state, BuildLog: log.String(), Error: reason, PackBytes: size, UpdatedAt: sandboxdb.Timestamp(time.Now()), ID: img.ID}); err != nil {
		logger.ErrorContext(wctx, "record build", "error", err)
	}
	s.mu.Lock()
	delete(s.buildLogs, img.ID)
	s.mu.Unlock()
	s.poke()
	if in.onEnd != nil {
		s.callHook(context.WithoutCancel(svcCtx), "image", img.ID, *in.onEnd)
	}
}

// buildFailure is the error recorded on the image; the build log holds the launcher's error, which is the admin's own build output.
func buildFailure(service, build context.Context, err error) string {
	switch {
	case service.Err() != nil:
		return "service stopped during the build"
	case errors.Is(build.Err(), context.DeadlineExceeded):
		return "build timed out"
	case errors.Is(err, ErrBuildCommand):
		return "build command failed, see the build log"
	}
	return "build failed, see the build log"
}

// ErrBuildCommand marks a build that failed because its command did, not the launcher.
var ErrBuildCommand = errors.New("build command failed")

func (s *Service) sweepSoon() {
	select {
	case s.sweep <- struct{}{}:
	default:
	}
}

// sweeper tidies off the request path: it stops sandboxes marked stopping, removes idle sandboxes that expired or whose
// image moved on, deleting images with their pack and ended commands, fails running commands no run owns, and removes
// commands past their retention.
// Failures are retried on the next pass, also across restarts.
func (s *Service) sweeper(ctx context.Context) {
	ticker := time.NewTicker(sweepRetry)
	defer ticker.Stop()
	for {
		if err := s.sweepOnce(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.WarnContext(ctx, "sweep, will retry", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.sweep:
		case <-ticker.C:
		}
	}
}

func (s *Service) sweepOnce(ctx context.Context) error {
	images, err := s.q.DeletingImageIDs(ctx)
	if err != nil {
		return fmt.Errorf("list deleting images: %w", err)
	}
	// Each item fails alone, so one that keeps failing never holds up the rest.
	errs := []error{s.removeSandboxes(ctx)}
	for _, id := range images {
		errs = append(errs, s.removeImage(ctx, id))
	}
	errs = append(errs, s.endOrphans(ctx))
	expired, err := s.q.ExpiredCommandIDs(ctx, nullable(sandboxdb.Timestamp(time.Now().Add(-s.cfg.Retention))))
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list expired commands: %w", err))...)
	}
	for _, id := range expired {
		// Logs go first, so a failure leaves the row for the next pass to find them by.
		err := s.removeLogs([]string{id})
		if err == nil {
			if err = s.q.DeleteCommand(ctx, id); err != nil {
				err = fmt.Errorf("delete command %s: %w", id, err)
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// endOrphans fails running commands no run of this process owns, left when recording their end failed. A run owns its
// cancel channel from before its row is running until after its end was recorded, so this never races a live run.
func (s *Service) endOrphans(ctx context.Context) error {
	ids, err := s.q.RunningCommandIDs(ctx)
	if err != nil {
		return fmt.Errorf("list running commands: %w", err)
	}
	for _, id := range ids {
		s.mu.Lock()
		_, live := s.running[id]
		s.mu.Unlock()
		if !live {
			s.cfg.Logger.WarnContext(ctx, "end orphaned command", "command", id)
			s.end(ctx, id, sandboxdb.CommandFailed, nil, "the service lost track of the command")
			s.poke()
		}
	}
	return nil
}

// removeSandboxes retires idle sandboxes that expired or whose image is no longer ready at their build, and busy ones
// whose command ended without removing them, stops every stopping one and each standby whose escalation ended, then removes every retired one and its row.
func (s *Service) removeSandboxes(ctx context.Context) error {
	now := nullable(sandboxdb.Timestamp(time.Now()))
	if _, err := s.q.RetireSandboxes(ctx, now); err != nil {
		return fmt.Errorf("retire sandboxes: %w", err)
	}
	if _, err := s.q.StopEscalatedStandbys(ctx, now); err != nil {
		return fmt.Errorf("stop escalated standbys: %w", err)
	}
	stopping, err := s.q.StoppingSandboxIDs(ctx)
	if err != nil {
		return fmt.Errorf("list stopping sandboxes: %w", err)
	}
	var errs []error
	for _, id := range stopping {
		// FinishStop removes it instead when a later-ending sandbox of its key took its place meanwhile.
		record := s.q.FinishStop
		if err = s.cfg.Launcher.Stop(ctx, id); err != nil {
			s.cfg.Logger.WarnContext(ctx, "stop idle sandbox, removing it instead", "sandbox", id, "error", err)
			record = s.q.FailStop
		}
		if err = record(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("record stop of sandbox %s: %w", id, err))
		}
	}
	ids, err := s.q.RemovingSandboxIDs(ctx)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list retired sandboxes: %w", err))...)
	}
	for _, id := range ids {
		err := s.cfg.Launcher.Remove(ctx, id)
		if err == nil {
			err = s.q.DeleteSandbox(ctx, id)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("remove sandbox %s: %w", id, err))
		}
	}
	if len(stopping)+len(ids) > 0 {
		// Their capacity and replicas are free for queued commands and builds.
		s.poke()
	}
	return errors.Join(errs...)
}

// removeImage removes a deleting image's pack once its sandboxes are gone, then its ended commands with their logs, then
// its row.
func (s *Service) removeImage(ctx context.Context, id string) error {
	switch n, err := s.q.CountImageSandboxes(ctx, id); {
	case err != nil:
		return fmt.Errorf("count sandboxes of image %s: %w", id, err)
	case n > 0:
		return fmt.Errorf("image %s still has %d sandboxes", id, n)
	}
	if err := s.cfg.Launcher.RemoveImage(ctx, id); err != nil {
		return fmt.Errorf("remove pack of image %s: %w", id, err)
	}
	commands, err := s.q.EndedImageCommandIDs(ctx, id)
	if err != nil {
		return fmt.Errorf("list commands of image %s: %w", id, err)
	}
	if err = s.removeLogs(commands); err != nil {
		return err
	}
	if err = s.q.DeleteEndedImageCommands(ctx, id); err != nil {
		return fmt.Errorf("delete commands of image %s: %w", id, err)
	}
	if err = s.q.DeleteImage(ctx, id); err != nil {
		return fmt.Errorf("delete image %s: %w", id, err)
	}
	return nil
}

func (s *Service) removeLogs(commands []string) error {
	for _, id := range commands {
		if err := os.RemoveAll(s.logDir(id)); err != nil {
			return fmt.Errorf("remove logs of command %s: %w", id, err)
		}
	}
	return nil
}
