package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/causalens-labs/computronium/internal/proctree"
	"github.com/causalens-labs/computronium/internal/webclient"
)

// child is a process the supervisor keeps running.
type child struct {
	name string
	// addr is where it listens, for its progress line.
	addr string
	argv []string
	env  []string
	// ready reports whether the child serves; it is polled after each start.
	ready func(context.Context) bool
	// live reports whether the child still runs well; watch restarts it when this fails for unready.
	live func(context.Context) bool
	// drain, when set, is how long the child's own graceful stop may take, which the supervisor waits plus timing's
	// grace; the child stops before the others, which its draining work needs: sandbox_service's runs save their
	// sessions to compc and satchelfs while it drains.
	drain time.Duration
}

// proc is a running child; keep owns cmd after the first start.
type proc struct {
	child
	mu    sync.Mutex
	cmd   *exec.Cmd
	ready bool
	// alive is false from just after keep reaps cmd until the next spawn, so watch skips exited children.
	alive    bool
	lastExit error
	exited   chan struct{}
	stopping bool
}

// timing is how long the supervisor waits; tests shorten it.
type timing struct {
	// startup is how long a child, new or restarted, has to become ready.
	startup time.Duration
	// probe is how often watch polls a ready child.
	probe time.Duration
	// unready is how long a ready child may fail its liveness probe before it is restarted.
	unready time.Duration
	// grace is how long a stopping child has between SIGINT and SIGKILL.
	grace time.Duration
}

var defaultTiming = timing{startup: 2 * time.Minute, probe: 10 * time.Second, unready: 40 * time.Second, grace: 30 * time.Second}

// supervisor starts children in order, restarts crashed or unready ones and stops them in reverse.
type supervisor struct {
	logs, run string
	procs     []*proc
	timing
}

// start runs c and waits until it is ready, on one progress line.
func (s *supervisor) start(ctx context.Context, c child) error {
	log := filepath.Join(s.logs, c.name+".log")
	begin(label(c.name), "starting on %s", c.addr)
	offset := logSize(log)
	p := &proc{child: c, mu: sync.Mutex{}, cmd: nil, ready: false, alive: false, lastExit: nil, exited: make(chan struct{}), stopping: false}
	if err := s.spawn(p); err != nil {
		return finish("", err, log)
	}
	s.procs = append(s.procs, p)
	go s.keep(p)
	for deadline := time.Now().Add(s.startup); ; {
		up := c.ready(ctx)
		p.mu.Lock()
		exited := p.lastExit
		p.ready = up && exited == nil
		p.mu.Unlock()
		if exited != nil {
			return finish("", fmt.Errorf("exited (%w)", exited), log)
		}
		if up {
			break
		}
		if time.Now().After(deadline) {
			return finish("", fmt.Errorf("not ready after %s", s.startup), log)
		}
		select {
		case <-ctx.Done():
			return finish("", ctx.Err(), log)
		case <-time.After(300 * time.Millisecond):
		}
	}
	say("ready")
	for _, line := range migrationLines(appliedMigrations(log, offset)) {
		say("%s", line)
	}
	go s.watch(ctx, p)
	return nil
}

// watch probes p's liveness until it stops and kills its process group when that keeps failing, so keep restarts it.
func (s *supervisor) watch(ctx context.Context, p *proc) {
	// start just saw p ready, so a failing first probe gets unready, not startup.
	p.mu.Lock()
	pid, deadline := p.cmd.Process.Pid, time.Now().Add(s.unready)
	p.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.exited:
			return
		case <-time.After(s.probe):
		}
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		up := p.live(probeCtx)
		cancel()
		p.mu.Lock()
		switch {
		case p.stopping || !p.alive || ctx.Err() != nil:
		case up:
			pid, deadline = p.cmd.Process.Pid, time.Now().Add(s.unready)
		case p.cmd.Process.Pid != pid:
			// A restarted child gets the startup time to come up.
			pid, deadline = p.cmd.Process.Pid, time.Now().Add(s.startup)
		case time.Now().After(deadline):
			say("%s: not responding for %s, restarting, see %s", label(p.name), s.unready, filepath.Join(s.logs, p.name+".log"))
			killGroup(pid) // keep sees the exit and restarts it.
		}
		p.mu.Unlock()
	}
}

// label is a child's name for progress lines; compc_service is the Computronium server.
func label(name string) string {
	if name == "compc_service" {
		return "server"
	}
	return strings.TrimSuffix(name, "_service")
}

// spawn starts p's process in its own process group, its output appended to its log, and records its pid.
func (s *supervisor) spawn(p *proc) error {
	log, err := os.OpenFile(filepath.Join(s.logs, p.name+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open %s log: %w", p.name, err)
	}
	defer log.Close() //nolint:errcheck // the child holds its own copy of the descriptor.
	// Not CommandContext: the supervisor, not a context, ends children, in order.
	cmd := exec.Command(p.argv[0], p.argv[1:]...) //nolint:noctx,gosec // binaries of this package.
	cmd.Env = append(baseEnv(), p.env...)
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = log, log, childAttr()
	if err = proctree.Start(cmd); err != nil {
		return fmt.Errorf("start %s: %w", p.name, err)
	}
	p.cmd, p.alive = cmd, true
	if err = os.WriteFile(s.pidFile(p.name), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		return fmt.Errorf("write %s pid: %w", p.name, err)
	}
	return nil
}

func (s *supervisor) pidFile(name string) string { return filepath.Join(s.run, name+".pid") }

// keep restarts p whenever it exits until it is stopped, backing off while it keeps crashing.
func (s *supervisor) keep(p *proc) {
	defer close(p.exited)
	delay := time.Second
	for {
		p.mu.Lock()
		cmd := p.cmd
		p.mu.Unlock()
		started := time.Now()
		err := cmp.Or(cmd.Wait(), errors.New("exit status 0"))
		p.mu.Lock()
		stopping, ready := p.stopping, p.ready
		p.lastExit, p.alive = err, false
		p.mu.Unlock()
		// Before it is ready, start reports the exit and fails.
		if stopping || !ready {
			return
		}
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		say("%s: exited (%v), restarting in %s, see %s", label(p.name), err, delay, filepath.Join(s.logs, p.name+".log"))
		time.Sleep(delay)
		delay = min(2*delay, 30*time.Second)
		// Held across spawn so stop never signals the old pid of a new process.
		p.mu.Lock()
		stopping, err = p.stopping, nil
		if !stopping {
			err = s.spawn(p)
		}
		p.mu.Unlock()
		if err != nil {
			say("%s: %v", label(p.name), err)
		}
		if stopping || err != nil {
			return
		}
	}
}

// stop stops a draining child first, then the others in reverse start order; a second call, such as run's deferred one
// after a prompt's, does nothing.
func (s *supervisor) stop() {
	order := slices.Clone(s.procs)
	slices.Reverse(order)
	slices.SortStableFunc(order, func(a, b *proc) int { return cmp.Compare(b.drain, a.drain) })
	for _, p := range order {
		p.mu.Lock()
		stopped := p.stopping
		p.stopping = true
		pid := p.cmd.Process.Pid
		p.mu.Unlock()
		if stopped {
			continue
		}
		grace := s.grace
		if p.drain > 0 {
			grace += p.drain
			begin(label(p.name), "stopping, giving running workers up to %.0f minutes to save their work", p.drain.Minutes())
		} else {
			begin(label(p.name), "stopping")
		}
		stopGroup(pid, p.exited, grace)
		say("stopped")
		_ = os.Remove(s.pidFile(p.name)) //nolint:errcheck // a stale pid file is checked against the process name.
	}
}

// stopGroup interrupts a process group (PostgreSQL's fast shutdown, the services' graceful one), then kills it after grace.
func stopGroup(pid int, exited <-chan struct{}, grace time.Duration) {
	interruptGroup(pid)
	select {
	case <-exited:
	case <-time.After(grace):
		killGroup(pid)
		<-exited
	}
}

// baseEnv is the part of this process's environment children get, so a dev shell's service config never reaches them.
func baseEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return !passedEnv(k) && !strings.HasPrefix(k, "LC_")
	})
}

// killStale stops the children a previous computronium left running from bundle, by its pid files; macOS has no Pdeathsig.
func killStale(ctx context.Context, run, bundle string, names []string, grace time.Duration) {
	for _, name := range names {
		path := filepath.Join(run, name+".pid")
		data, err := os.ReadFile(path) // #nosec G304 -- the state dir's pid files.
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		var command string
		var psErr error
		if err == nil {
			command, psErr = processCommand(ctx, pid)
		}
		if err == nil && psErr == nil && strings.Contains(command, name) && strings.Contains(pathKey(command), pathKey(bundle)) {
			say("%s: stopping pid %d left by an earlier run", label(name), pid)
			gone := make(chan struct{})
			go func() {
				for processAlive(pid) {
					time.Sleep(200 * time.Millisecond)
				}
				close(gone)
			}()
			stopStale(pid, gone, grace)
		}
		_ = os.Remove(path) //nolint:errcheck // rewritten at the next start.
	}
}

// httpReady polls url for a 200.
func httpReady(url string) func(context.Context) bool {
	client := webclient.New(webclient.WithTimeout(2 * time.Second))
	return func(ctx context.Context) bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			return false
		}
		resp, err := client.Do(req) // #nosec G704 -- a loopback URL of a child.
		if err != nil {
			return false
		}
		_ = resp.Body.Close() //nolint:errcheck // only the status matters.
		return resp.StatusCode == http.StatusOK
	}
}

// begin starts a progress line that finish ends.
func begin(who, format string, a ...any) {
	fmt.Fprintf(os.Stderr, who+": "+format+"... ", a...) //nolint:errcheck // nowhere to report a failed status line.
}

// shownError is an error a progress line already printed.
type shownError struct{ error }

func (e shownError) Unwrap() error { return e.error }

// finish ends a progress line with done (note) or with err and the log to read, and returns err as shown.
func finish(note string, err error, log string) error {
	switch {
	case err != nil && log != "":
		say("failed: %v, see %s", err, log)
	case err != nil:
		say("failed: %v", err)
	case note != "":
		say("done (%s)", note)
	default:
		say("done")
	}
	if err != nil {
		return shownError{err}
	}
	return nil
}

// say prints a status line for the user.
func say(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...) //nolint:errcheck // nowhere to report a failed status line.
}

// lock takes the state dir's lock, held until the returned lock is closed. Closing unlocks before it closes the file:
// a child forked meanwhile holds a copy of the descriptor until it execs, and closing alone would leave the lock held
// through that copy.
func lock(run string) (*flock.Flock, error) {
	l := flock.New(filepath.Join(run, "computronium.lock"))
	ok, err := l.TryLock()
	switch {
	case err != nil:
		return nil, fmt.Errorf("lock the state dir: %w", err)
	case !ok:
		return nil, errors.New("another computronium is running on this state dir")
	}
	return l, nil
}
