package sandboxagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/causalens-labs/computronium/internal/proctree"
)

// Guest paths of services: specs come with the image, state and logs live across runs, never under DefaultLogDir.
const (
	DefaultServicesDir       = "/etc/sandbox/services.d"
	DefaultServicesStatePath = "/run/sandbox-services.json"
	DefaultServicesLogDir    = "/var/log/sandbox-services"
	DefaultServicesCgroupDir = "/sys/fs/cgroup/sandbox-services"
	DefaultServicesRunDir    = "/run"
)

// Service states.
const (
	// ServiceStarting: up, its ready check not passed yet.
	ServiceStarting = "starting"
	// ServiceRunning: up and ready, or up with no ready check.
	ServiceRunning = "running"
	// ServiceRestarting: exited, waiting its backoff; ExitCode and LogTail say how it ended.
	ServiceRestarting = "restarting"
	// ServiceInvalid: its spec could not be parsed or its user does not exist; never started.
	ServiceInvalid = "invalid"
)

// Supervision timings.
const (
	serviceMinBackoff  = time.Second
	serviceMaxBackoff  = 30 * time.Second
	serviceResetAfter  = 60 * time.Second
	serviceReadyEvery  = time.Second
	serviceReadyLimit  = 10 * time.Second
	serviceStopGrace   = 8 * time.Second
	serviceCheckLimit  = 120 * time.Second
	serviceCheckUpTime = 3 * time.Second
)

// serviceLogLimit is the size past which a service's log moves to <name>.log.1.
const serviceLogLimit = 1 << 20

var serviceName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ServiceSpec is /etc/sandbox/services.d/<name>.json.
type ServiceSpec struct {
	User    string   `json:"user"`
	Command []string `json:"command"`
	// Env is added to the service's base env (PATH, HOME, USER, LOGNAME), never to a job's.
	Env map[string]string `json:"env,omitempty"`
	// Ready, run as User, passes once it exits 0.
	Ready []string `json:"ready,omitempty"`
	// Export is merged into every phase's env, under the job's env.
	Export map[string]string `json:"export,omitempty"`
	// RuntimeDir, relative to the run dir (/run), is created owned by User, mode 0755, before every start.
	RuntimeDir string `json:"runtime_dir,omitempty"`
}

// ServiceStatus is one service in the state file.
type ServiceStatus struct {
	Name     string    `json:"name"`
	State    string    `json:"state"`
	PID      int       `json:"pid,omitempty"`
	Restarts int       `json:"restarts"`
	Since    time.Time `json:"since"`
	ExitCode *int      `json:"exit_code,omitempty"`
	Error    string    `json:"error,omitempty"`
	// LogTail is the last 3 non-empty lines of the log of a service that exited.
	LogTail []string `json:"log_tail,omitempty"`
}

// ServicesState is the state file, and the output of `services status --json`.
type ServicesState struct {
	Services []ServiceStatus `json:"services"`
}

// ServicesConfig is where services are declared, reported, logged and grouped.
type ServicesConfig struct {
	Dir       string
	StatePath string
	LogDir    string
	// CgroupDir parents each service's cgroup v2 group; empty or not on cgroup v2 kills its process group instead.
	CgroupDir string
	// RunDir parents the services' runtime dirs; the VM wipes it on boot.
	RunDir string
}

// ReadServiceSpec parses a spec strictly: unknown fields, trailing data and missing user or command are errors.
func ReadServiceSpec(path string) (ServiceSpec, error) {
	var spec ServiceSpec
	data, err := os.ReadFile(path) // #nosec G304 -- a spec in the services dir.
	if err != nil {
		return spec, fmt.Errorf("read spec: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&spec); err != nil {
		return spec, fmt.Errorf("parse spec: %w", err)
	}
	if dec.More() {
		return spec, errors.New("parse spec: data after the object")
	}
	switch {
	case spec.User == "":
		return spec, errors.New("spec has no user")
	case len(spec.Command) == 0 || spec.Command[0] == "":
		return spec, errors.New("spec has no command")
	case spec.Ready != nil && (len(spec.Ready) == 0 || spec.Ready[0] == ""):
		return spec, errors.New("spec has an empty ready")
	case spec.RuntimeDir != "" && !filepath.IsLocal(spec.RuntimeDir):
		return spec, errors.New("spec's runtime_dir must be a relative path inside the run dir")
	}
	return spec, nil
}

// makeRuntimeDir creates svc's runtime dir under runDir, owned by its user, unless it has none.
func (svc *service) makeRuntimeDir(runDir string) error {
	if svc.spec.RuntimeDir == "" {
		return nil
	}
	dir := filepath.Join(runDir, svc.spec.RuntimeDir)
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- clients of the service reach its sockets here.
		return fmt.Errorf("create runtime dir: %w", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- as above; MkdirAll leaves an existing dir's mode.
		return fmt.Errorf("chmod runtime dir: %w", err)
	}
	if c := svc.user.credential; c != nil {
		if err := os.Chown(dir, int(c.Uid), int(c.Gid)); err != nil {
			return fmt.Errorf("chown runtime dir: %w", err)
		}
	}
	return nil
}

// service is one declared service and its supervision state, guarded by Services.mu.
type service struct {
	spec   ServiceSpec
	user   runAs
	status ServiceStatus
	log    *serviceLog
	cg     *cgroup
}

// loadServices reads every spec in dir, sorted by name; a missing dir declares none. Invalid ones come back as such.
func loadServices(dir string) ([]*service, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read services dir: %w", err)
	}
	var list []*service
	now := time.Now().UTC()
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() {
			continue
		}
		svc := &service{
			spec: ServiceSpec{User: "", Command: nil, Env: nil, Ready: nil, Export: nil, RuntimeDir: ""}, user: runAs{name: "", home: "", credential: nil},
			status: ServiceStatus{Name: name, State: ServiceStarting, PID: 0, Restarts: 0, Since: now, ExitCode: nil, Error: "", LogTail: nil},
			log:    nil, cg: nil,
		}
		if !serviceName.MatchString(name) {
			err = fmt.Errorf("name must match %s", serviceName)
		} else if svc.spec, err = ReadServiceSpec(filepath.Join(dir, e.Name())); err == nil {
			svc.user, err = lookupUser(svc.spec.User)
		}
		if err != nil {
			svc.status.State, svc.status.Error = ServiceInvalid, err.Error()
		}
		list = append(list, svc)
	}
	slices.SortFunc(list, func(a, b *service) int { return strings.Compare(a.status.Name, b.status.Name) })
	return list, nil
}

// ServiceExports merges the export maps of dir's valid specs, in name order; unreadable dirs and invalid specs add nothing.
func ServiceExports(dir string) map[string]string {
	list, _ := loadServices(dir) //nolint:errcheck // a phase runs without exports rather than not at all.
	env := map[string]string{}
	for _, svc := range list {
		if svc.status.State != ServiceInvalid {
			maps.Copy(env, svc.spec.Export)
		}
	}
	return env
}

// ReadServicesState reads the state file; a missing one lists no services.
func ReadServicesState(path string) (ServicesState, error) {
	st := ServicesState{Services: []ServiceStatus{}}
	data, err := os.ReadFile(path) // #nosec G304 -- the state file.
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("read services state: %w", err)
	}
	if err = json.Unmarshal(data, &st); err != nil {
		return st, fmt.Errorf("parse services state: %w", err)
	}
	return st, nil
}

// Services supervises the declared services until Stop.
type Services struct {
	cfg      ServicesConfig
	list     []*service
	mu       sync.Mutex
	stopping chan struct{}
	stopOnce sync.Once
	group    errgroup.Group
}

// errStopping means the services are stopping, so nothing starts.
var errStopping = errors.New("services are stopping")

// StartServices starts every valid service in cfg.Dir, each in its own goroutine, and writes the state file. Services
// outlive ctx: only Stop ends them.
func StartServices(ctx context.Context, cfg ServicesConfig) (*Services, error) {
	list, err := loadServices(cfg.Dir)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{cfg.LogDir, filepath.Dir(cfg.StatePath)} {
		if err = os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- service logs and state are readable by all.
			return nil, fmt.Errorf("create services dir: %w", err)
		}
	}
	s := &Services{cfg: cfg, list: list, mu: sync.Mutex{}, stopping: make(chan struct{}), stopOnce: sync.Once{}, group: errgroup.Group{}}
	s.mu.Lock()
	err = s.writeState()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	for _, svc := range list {
		if svc.status.State != ServiceInvalid {
			s.group.Go(func() error {
				s.supervise(context.WithoutCancel(ctx), svc)
				return nil
			})
		}
	}
	return s, nil
}

// Stop TERMs every service's process, KILLs what is left of them after the grace, and removes the state file.
func (s *Services) Stop() error {
	s.stopOnce.Do(func() { close(s.stopping) })
	s.mu.Lock()
	for _, svc := range s.list {
		if svc.status.PID > 0 {
			signalProcess(svc.status.PID, syscall.SIGTERM)
		}
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() {
		_ = s.group.Wait() //nolint:errcheck // supervisors return no error.
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(serviceStopGrace):
		s.mu.Lock()
		for _, svc := range s.list {
			if svc.status.PID > 0 {
				signalGroup(svc.status.PID, syscall.SIGKILL)
				svc.cg.kill()
			}
		}
		s.mu.Unlock()
		<-done
	}
	for _, svc := range s.list {
		svc.cg.remove()
	}
	if err := os.Remove(s.cfg.StatePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove services state: %w", err)
	}
	return nil
}

func (s *Services) stopped() bool { return closed(s.stopping) }

// supervise starts svc and restarts it whenever it exits, with backoff, until Stop.
func (s *Services) supervise(ctx context.Context, svc *service) {
	backoff := serviceMinBackoff
	for {
		started := time.Now()
		cmd, err := s.start(ctx, svc)
		if errors.Is(err, errStopping) {
			return
		}
		var code *int
		if err == nil {
			code, err = s.watch(ctx, svc, cmd)
		}
		if s.stopped() {
			s.set(svc, func(st *ServiceStatus) { st.PID = 0 })
			return
		}
		if time.Since(started) >= serviceResetAfter {
			backoff = serviceMinBackoff
		}
		s.set(svc, func(st *ServiceStatus) {
			st.State, st.PID, st.ExitCode, st.LogTail = ServiceRestarting, 0, code, logTail(s.cfg.LogDir, svc.status.Name+".log", 3)
			if err != nil {
				st.Error = err.Error()
			}
		})
		select {
		case <-time.After(backoff):
		case <-s.stopping:
			return
		}
		backoff = min(2*backoff, serviceMaxBackoff)
	}
}

func (s *Services) logPath(name string) string { return filepath.Join(s.cfg.LogDir, name+".log") }

// start starts svc's process, unless the services are stopping.
func (s *Services) start(ctx context.Context, svc *service) (*exec.Cmd, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped() {
		return nil, errStopping
	}
	if svc.status.State == ServiceRestarting {
		svc.status.Restarts++
	}
	if svc.log == nil {
		l := &serviceLog{mu: sync.Mutex{}, path: s.logPath(svc.status.Name), f: nil, size: 0}
		if err := l.open(); err != nil {
			return nil, err
		}
		svc.log = l
	}
	svc.log.note("sandbox-agent: start " + time.Now().UTC().Format(time.RFC3339))
	if err := svc.makeRuntimeDir(s.cfg.RunDir); err != nil {
		svc.log.note("sandbox-agent: " + err.Error())
		return nil, err
	}
	cmd := svc.user.command(ctx, svc.spec.Command, svc.spec.Env)
	cmd.Stdout, cmd.Stderr = svc.log, svc.log
	svc.cg = serviceCgroup(s.cfg.CgroupDir, svc.status.Name)
	svc.cg.attach(cmd.SysProcAttr)
	err := proctree.Start(cmd)
	svc.cg.closeFD()
	if err != nil {
		svc.log.note("sandbox-agent: " + err.Error())
		return nil, fmt.Errorf("start: %w", err)
	}
	state := ServiceStarting
	if svc.spec.Ready == nil {
		state = ServiceRunning
	}
	s.setLocked(svc, func(st *ServiceStatus) {
		st.State, st.PID, st.ExitCode, st.Error, st.LogTail = state, cmd.Process.Pid, nil, "", nil
	})
	return cmd, nil
}

// watch waits for svc's process to exit, polling its ready check while it starts, and returns its exit code.
func (s *Services) watch(ctx context.Context, svc *service, cmd *exec.Cmd) (*int, error) {
	pid := cmd.Process.Pid
	exited := make(chan error, 1)
	go func() {
		// Killing what is left before the leader is reaped keeps the group id reserved, so only strays die.
		if waitExited(pid) {
			signalGroup(pid, syscall.SIGKILL)
		}
		svc.cg.kill()
		exited <- cmd.Wait()
	}()
	tick := time.NewTicker(serviceReadyEvery)
	defer tick.Stop()
	for svc.spec.Ready != nil && !s.stopped() {
		if svc.probe(ctx, s.stopping) {
			s.set(svc, func(st *ServiceStatus) { st.State = ServiceRunning })
			break
		}
		select {
		case err := <-exited:
			return exitResult(cmd, err)
		case <-tick.C:
		case <-s.stopping:
		}
	}
	return exitResult(cmd, <-exited)
}

func exitResult(cmd *exec.Cmd, err error) (*int, error) {
	if exitErr := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exitErr) {
		return nil, fmt.Errorf("wait: %w", err)
	}
	code, ok := exitCode(cmd.ProcessState, true)
	if !ok {
		return nil, errors.New("no exit status")
	}
	return &code, nil
}

// probe runs svc's ready check once, giving up after serviceReadyLimit or as the services stop.
func (svc *service) probe(ctx context.Context, stopping <-chan struct{}) bool {
	ctx, cancel := context.WithTimeout(ctx, serviceReadyLimit)
	defer cancel()
	go func() {
		select {
		case <-stopping:
			cancel()
		case <-ctx.Done():
		}
	}()
	return svc.user.command(ctx, svc.spec.Ready, svc.spec.Env).Run() == nil
}

func (s *Services) set(svc *service, change func(*ServiceStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setLocked(svc, change)
}

// setLocked changes svc's status, stamps it and rewrites the state file; a failed write waits for the next change.
func (s *Services) setLocked(svc *service, change func(*ServiceStatus)) {
	change(&svc.status)
	svc.status.Since = time.Now().UTC()
	if err := s.writeState(); err != nil && svc.log != nil {
		svc.log.note("sandbox-agent: " + err.Error())
	}
}

// writeState replaces the state file atomically, readable by all; callers hold mu.
func (s *Services) writeState() error {
	st := ServicesState{Services: make([]ServiceStatus, 0, len(s.list))}
	for _, svc := range s.list {
		st.Services = append(st.Services, svc.status)
	}
	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode services state: %w", err)
	}
	f, err := os.CreateTemp(filepath.Dir(s.cfg.StatePath), ".sandbox-services-")
	if err != nil {
		return fmt.Errorf("write services state: %w", err)
	}
	_, err = f.Write(append(data, '\n'))
	err = errors.Join(err, f.Chmod(0o644), f.Close())
	if err == nil {
		err = os.Rename(f.Name(), s.cfg.StatePath)
	}
	if err != nil {
		_ = os.Remove(f.Name()) //nolint:errcheck // gone already when the rename worked.
		return fmt.Errorf("write services state: %w", err)
	}
	return nil
}

// CheckServices starts the services and waits until each passes its ready check, or is still up after
// serviceCheckUpTime without one, then stops them all. It fails naming every service that is invalid, exited or never got
// ready, with its log tail.
func CheckServices(ctx context.Context, cfg ServicesConfig, progress io.Writer) (err error) {
	s, err := StartServices(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Stop()) }()
	deadline := time.Now().Add(serviceCheckLimit)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		var failed []string
		pending := 0
		s.mu.Lock()
		for _, svc := range s.list {
			st := svc.status
			switch {
			case st.State == ServiceInvalid:
				failed = append(failed, st.Name+": invalid: "+st.Error)
			case st.State == ServiceRestarting:
				failed = append(failed, st.Name+": exited"+describeExit(st))
			case st.State == ServiceRunning && (svc.spec.Ready != nil || time.Since(st.Since) >= serviceCheckUpTime):
			case time.Now().After(deadline):
				failed = append(failed, st.Name+": not ready after "+serviceCheckLimit.String()+describeExit(st))
			default:
				pending++
			}
		}
		s.mu.Unlock()
		if len(failed) > 0 {
			return fmt.Errorf("services check failed:\n%s", strings.Join(failed, "\n"))
		}
		if pending == 0 {
			if _, err = fmt.Fprintf(progress, "sandbox-agent: %d services ready\n", len(s.list)); err != nil {
				return fmt.Errorf("write progress: %w", err)
			}
			return nil
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return fmt.Errorf("services check: %w", ctx.Err())
		}
	}
}

// describeExit says how a service ended and what its log says last.
func describeExit(st ServiceStatus) string {
	var b strings.Builder
	if st.ExitCode != nil {
		b.WriteString(" with code " + strconv.Itoa(*st.ExitCode))
	}
	if st.Error != "" {
		b.WriteString(": " + st.Error)
	}
	for _, line := range st.LogTail {
		b.WriteString("\n  | " + line)
	}
	return b.String()
}

// logTail is the last n non-empty lines of the log name in dir.
func logTail(dir, name string, n int) []string {
	b, err := ReadLog(dir, name, 8<<10)
	if err != nil {
		return nil
	}
	var lines []string
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines[max(0, len(lines)-n):]
}

// serviceLog is a service's log file, moved to <file>.1 when a write would take it past serviceLogLimit.
type serviceLog struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

func (l *serviceLog) open() error {
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644) // #nosec G302 G304 -- a service's log, readable by all.
	if err != nil {
		return fmt.Errorf("open service log: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		return errors.Join(fmt.Errorf("stat service log: %w", err), f.Close())
	}
	l.f, l.size = f, info.Size()
	return nil
}

func (l *serviceLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size > 0 && l.size+int64(len(p)) > serviceLogLimit {
		if err := errors.Join(l.f.Close(), os.Rename(l.path, l.path+".1"), l.open()); err != nil {
			return 0, err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err //nolint:wrapcheck // a file's io errors as is.
}

// note writes one line of the agent's own into the log.
func (l *serviceLog) note(line string) {
	_, _ = l.Write([]byte(line + "\n")) //nolint:errcheck // nowhere better to report it.
}
