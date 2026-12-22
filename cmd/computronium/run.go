package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/causalens-labs/computronium/internal/buildinfo"
)

// Ports on 127.0.0.1, except compc's, which listens where the first run chose.
const (
	portCompc     = 7300
	portSatchelfs = 7301
	portSandbox   = 7302
	portPostgres  = 7303
)

var compcURL = "http://127.0.0.1:" + strconv.Itoa(portCompc)

// guestGateway is where smolvm's virtio-net guests reach the host's loopback; TSI, its default for --net, has no gateway.
const guestGateway = "100.96.0.1"

// personalUse says what this launcher is for and where production setup is; it opens every run and the help.
var personalUse = "Note: this runs Computronium in the foreground, for personal use and trials." + productionNote

// rebuildWarning opens the first start of a new version: worker images built with the old runtime keep running on it
// until rebuilt, and nothing rebuilds them by itself.
const rebuildWarning = `
################################################################################
#                                                                              #
#   WARNING: COMPUTRONIUM WAS UPGRADED. WORKER IMAGES MAY NEED A REBUILD.      #
#                                                                              #
#   Workers keep running on images built with the old version until you        #
#   rebuild them. Once Computronium is running, open Develop and click         #
#   "Build all necessary images" to rebuild every image that needs it.         #
#                                                                              #
################################################################################
`

// upgraded says whether a start runs another version than the last one that started: never on the first run, which has
// no images yet, and always for an install from before versions were saved.
func upgraded(first bool, saved, version string) bool {
	return !first && saved != version
}

// childNames are the children's names, as their pid files and logs are named.
var childNames = []string{"postgres", "satchelfs_service", "sandbox_service", "compc_service"}

func run(ctx context.Context, dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this binary: %w", err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return fmt.Errorf("resolve this binary: %w", err)
	}
	// The package root: this binary is its bin/computronium.
	bundle := filepath.Dir(filepath.Dir(exe))
	for _, d := range stateDirs(dir) {
		if err = os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	runDir, logs := filepath.Join(dir, "run"), filepath.Join(dir, "logs")
	lockFile, err := lock(runDir)
	if err != nil {
		return err
	}
	defer lockFile.Close() //nolint:errcheck // closing releases the lock; the process exits next.
	killChildrenOnExit()
	start := startCommand(exe, dir)
	// Deferred first, so it prints last: after every child has stopped.
	defer func() {
		if ctx.Err() != nil {
			say("\nComputronium stopped. Start it again with:\n  %s", start)
		}
	}()
	say("%s", personalUse)
	killStale(ctx, runDir, bundle, childNames, defaultTiming.grace)
	// A warning, not a failure: everything but VMs works without it, and the fix needs a new login.
	if err = checkHypervisor(); err != nil {
		say("warning: %v", err)
	}
	secretsPath := filepath.Join(dir, "secrets.env")
	env, err := readEnv(secretsPath)
	if err != nil {
		return err
	}
	// New secrets would not open the existing cluster or decrypt compc's stored secrets.
	if _, statErr := os.Stat(filepath.Join(dir, "postgres", "PG_VERSION")); len(env) == 0 && statErr == nil {
		return fmt.Errorf("%s is missing but %s has data: restore it, or delete %s to start over", secretsPath, dir, dir)
	}
	// Before the questions: a child on a taken port fails its start, or its probe reaches the other program and a service
	// migrates another stack's database.
	if err = portsFree(ctx, childAddrs(env[keyListen])); err != nil {
		return err
	}
	// The first run, or one an earlier first run did not finish, asks only for what is not saved yet.
	first := env[keySetupDone] == ""
	saved := env[keyListen]
	a := answers{username: "", password: "", listen: saved}
	if needAdmin := first && env[keyCompcToken] == ""; needAdmin || a.listen == "" {
		if err = onTerminal(ctx, func() {}, func() error { return ask(&a, a.listen == "", needAdmin) }); err != nil {
			return err
		}
		env[keyListen] = a.listen
	}
	if err = generateSecrets(env); err != nil {
		return err
	}
	// A first run has no images to rebuild, even when it stops before everything is up.
	version := buildinfo.Version(changelog)
	if first {
		env[keyVersion] = version
	}
	if err = writeEnv(secretsPath, env); err != nil {
		return err
	}
	// A first run learns compc's address only from the question, after the loopback check.
	if a.listen != saved {
		if err = portsFree(ctx, childAddrs(a.listen)); err != nil {
			return err
		}
	}
	if err = initPostgres(ctx, bundle, filepath.Join(dir, "postgres"), env[keyPGPassword], filepath.Join(logs, "postgres.log")); err != nil {
		return err
	}
	// Before any service starts, so it is seen before the progress lines; compc flags the images once it is up.
	if upgraded(first, env[keyVersion], version) {
		say("%s", rebuildWarning)
	}
	defer deleteVMs(ctx, bundle, filepath.Join(dir, "sandbox", "home"))
	s := &supervisor{logs: logs, run: runDir, procs: nil, timing: defaultTiming}
	defer s.stop()
	if err = s.start(ctx, child{
		name: "postgres", addr: "127.0.0.1:" + strconv.Itoa(portPostgres), argv: []string{filepath.Join(bundle, "postgres", "bin", "postgres"), "-D", filepath.Join(dir, "postgres")},
		env: nil, ready: pgReady(env[keyPGPassword]), live: pgReady(env[keyPGPassword]), drain: 0,
	}); err != nil {
		return err
	}
	if err = ensureDatabases(ctx, env[keyPGPassword], map[string]string{"compc": env[keyCompcDB], "satchelfs": env[keyStoreDB]}); err != nil {
		return err
	}
	for _, c := range services(bundle, dir, env) {
		if err = s.start(ctx, c); err != nil {
			return err
		}
	}

	setupLog, err := os.OpenFile(filepath.Join(logs, "setup.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- the state dir's log.
	if err != nil {
		return fmt.Errorf("open setup log: %w", err)
	}
	defer setupLog.Close() //nolint:errcheck // append-only log.
	if first {
		if err = firstSetup(ctx, bundle, env, &a, secretsPath, setupLog, s); err != nil {
			return err
		}
	}
	// A warning: the compc skill documents this release's compc, so it goes before agora's, whose import leaves it out.
	_ = pushCompcSkill(ctx, bundle, env[keyCompcToken], setupLog) //nolint:errcheck // printed on its progress line.
	if err = importFromAgora(ctx, bundle, env, setupLog); err != nil {
		return err
	}
	// Saved once everything started, so a start that failed part way warns again on the next one.
	if env[keyVersion] != version {
		env[keyVersion] = version
		if err = writeEnv(secretsPath, env); err != nil {
			return err
		}
	}
	printReady(env[keyListen], dir, secretsPath, start, first)
	<-ctx.Done()
	return nil
}

// firstSetup creates the admin, or logs in as the one an earlier run created, and seeds compc, saving progress in secrets.env.
func firstSetup(ctx context.Context, bundle string, env map[string]string, a *answers, secretsPath string, setupLog *os.File, s *supervisor) error {
	var err error
	if env[keyCompcToken] != "" {
		begin("setup", "creating admin")
		say("already done")
	} else {
		// A signal at a prompt exits from it, so the children are stopped first.
		terminal := func(fn func() error) error { return onTerminal(ctx, s.stop, fn) }
		if env[keyCompcToken], err = adminToken(ctx, a, terminal); err != nil {
			return err
		}
		if err = writeEnv(secretsPath, env); err != nil {
			return err
		}
	}
	if err = seed(ctx, bundle, env, setupLog); err != nil {
		return err
	}
	env[keySetupDone] = "1"
	return writeEnv(secretsPath, env)
}

// sandboxDrain is sandbox_service's SANDBOX_SHUTDOWN_GRACE: on a stop, how long its runs get to end and save.
const sandboxDrain = 3 * time.Minute

// services are satchelfs and sandbox, then compc, which needs both.
func services(bundle, dir string, env map[string]string) []child {
	bin := func(name string) string { return filepath.Join(bundle, "bin", name) }
	addr := func(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }
	return []child{
		{name: "satchelfs_service", addr: addr(portSatchelfs), argv: []string{bin("satchelfs_service")}, ready: httpReady("http://" + addr(portSatchelfs) + "/readyz"), live: httpReady("http://" + addr(portSatchelfs) + "/livez"), env: []string{
			"DATABASE_URL=" + pgURL("satchelfs", env[keyStoreDB], "satchelfs"), "SATCHELFS_LISTEN_ADDR=" + addr(portSatchelfs),
			"SATCHELFS_DATA_DIR=" + filepath.Join(dir, "satchelfs"), "SATCHELFS_ADMIN_TOKEN=" + env[keyStoreToken],
		}, drain: 0},
		// Its own HOME keeps smolvm's machine registry and pack extractions in the state dir; virtio-net gives VMs the gateway.
		{name: "sandbox_service", addr: addr(portSandbox), argv: []string{bin("sandbox_service")}, ready: httpReady("http://" + addr(portSandbox) + "/readyz"), live: httpReady("http://" + addr(portSandbox) + "/livez"), env: append([]string{
			"HOME=" + filepath.Join(dir, "sandbox", "home"),
			"SANDBOX_LISTEN_ADDR=" + addr(portSandbox), "SANDBOX_DATA_DIR=" + filepath.Join(dir, "sandbox", "data"),
			"SANDBOX_ADMIN_TOKEN=" + env[keySandboxToken], "SANDBOX_SMOLVM_BIN=" + filepath.Join(bundle, "smolvm", "smolvm"),
			"SANDBOX_AGENT_BIN=" + filepath.Join(bundle, "guest", "sandbox_agent"), "SANDBOX_SMOLVM_NET_BACKEND=virtio-net",
			"SANDBOX_SHUTDOWN_GRACE=" + sandboxDrain.String(),
		}, append(sandboxCapacity(env), launcherEnv(env)...)...), drain: sandboxDrain},
		// Guests get compc's and satchelfs' loopback URLs with the gateway as host.
		{name: "compc_service", addr: net.JoinHostPort(env[keyListen], strconv.Itoa(portCompc)), argv: []string{bin("compc_service")}, ready: httpReady(compcURL + "/readyz"), live: httpReady(compcURL + "/livez"), env: append([]string{
			"DATABASE_URL=" + pgURL("compc", env[keyCompcDB], "compc"), "COMPC_LISTEN_ADDR=" + net.JoinHostPort(env[keyListen], strconv.Itoa(portCompc)),
			"COMPC_INSECURE_COOKIES=true", "COMPC_ENCRYPTION_KEY=" + env[keyEncryption], "COMPC_APPROVAL_SIGNING_KEY=" + env[keyApproval],
			"COMPC_PUBLIC_URL=" + compcURL,
			"COMPC_RUNTIME_DIR=" + filepath.Join(bundle, "runtime_dir"),
		}, append(agoraEnv(env), gatewayEnv(env)...)...), drain: 0},
	}
}

// launcherEnv passes secrets.env's SANDBOX_LAUNCHER on when set: process runs workers unisolated on this host, for
// testing where smolvm cannot run, such as Windows in a cloud VM.
func launcherEnv(env map[string]string) []string {
	if v, ok := env["SANDBOX_LAUNCHER"]; ok {
		return []string{"SANDBOX_LAUNCHER=" + v}
	}
	return nil
}

// gatewayEnv is smolvm's gateway for compc; the process launcher's workers reach loopback directly.
func gatewayEnv(env map[string]string) []string {
	if env["SANDBOX_LAUNCHER"] == "process" {
		return nil
	}
	return []string{"COMPC_GUEST_GATEWAY=" + guestGateway}
}

// agoraEnv passes secrets.env's COMPC_AGORA_URL on when set; empty opts out of update checks.
func agoraEnv(env map[string]string) []string {
	if v, ok := env["COMPC_AGORA_URL"]; ok {
		return []string{"COMPC_AGORA_URL=" + v}
	}
	return nil
}

// childAddrs are where the children listen: loopback, which the probes use, and compc's saved address.
func childAddrs(listen string) []string {
	var addrs []string
	for _, port := range []int{portPostgres, portSatchelfs, portSandbox, portCompc} {
		addrs = append(addrs, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	}
	if listen != "" && listen != "127.0.0.1" {
		addrs = append(addrs, net.JoinHostPort(listen, strconv.Itoa(portCompc)))
	}
	return addrs
}

// portsFree fails, naming them, when another program holds any of addrs. It dials as well as binds: macOS lets a
// loopback bind share a port a wildcard listener holds.
func portsFree(ctx context.Context, addrs []string) error {
	var busy []string
	for _, addr := range addrs {
		l, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
		if err == nil {
			_ = l.Close() //nolint:errcheck // only whether it binds matters.
		}
		dialCtx, cancel := context.WithTimeout(ctx, time.Second)
		conn, dialErr := new(net.Dialer).DialContext(dialCtx, "tcp", addr)
		cancel()
		if dialErr == nil {
			_ = conn.Close() //nolint:errcheck // only whether it connects matters.
		}
		if errors.Is(err, syscall.EADDRINUSE) || dialErr == nil {
			busy = append(busy, addr)
		}
	}
	if len(busy) == 0 {
		return nil
	}
	return fmt.Errorf("another program is listening on %s, which Computronium needs: stop it and start again; "+
		"lsof -nP -iTCP:7300-7303 -sTCP:LISTEN (or ss -ltnp) shows what it is", strings.Join(busy, ", "))
}

// deleteVMs deletes the VMs a stopped sandbox_service leaves, such as idle kept ones, which it deletes itself only at its next start.
func deleteVMs(ctx context.Context, bundle, home string) {
	// Runs as computronium stops, after ctx is cancelled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	smolvm := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, filepath.Join(bundle, "smolvm", "smolvm"), args...) // #nosec G204 -- the bundled smolvm.
		cmd.Env = append(baseEnv(), "HOME="+home)
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("smolvm %s: %w", args[1], err)
		}
		return out, nil
	}
	begin("sandbox", "deleting VMs")
	out, err := smolvm("machine", "ls", "--json")
	var machines []struct {
		Name string `json:"name"`
	}
	if err == nil && len(bytes.TrimSpace(out)) > 0 {
		err = json.Unmarshal(out, &machines)
	}
	deleted := 0
	for _, m := range machines {
		if strings.HasPrefix(m.Name, "sbx-") && err == nil {
			if _, err = smolvm("machine", "delete", "-f", "--name", m.Name); err == nil {
				deleted++
			}
		}
	}
	_ = finish(strconv.Itoa(deleted), err, "") //nolint:errcheck // printed on its progress line; computronium is stopping anyway.
}

// printReady says where the UI, logs and CLI credentials are, and after the first run where a model's key and provider go.
func printReady(listen, dir, secretsPath, start string, first bool) {
	urls := []string{compcURL}
	if listen == "0.0.0.0" {
		addrs, err := net.InterfaceAddrs()
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && err == nil && ip.IP.To4() != nil && !ip.IP.IsLoopback() {
				urls = append(urls, "http://"+net.JoinHostPort(ip.IP.String(), strconv.Itoa(portCompc)))
			}
		}
	}
	say("\nComputronium is running; Ctrl-C stops it with its sandbox VMs, and %s starts it again.\n"+
		"Wait for \"Computronium stopped\": a second Ctrl-C or kill -9 leaves VMs running until its next start.", start)
	for _, u := range urls {
		say("  UI    %s", u)
	}
	say("  logs  %s\n  CLI   COMPC_URL=%s and COMPC_TOKEN from %s", filepath.Join(dir, "logs"), compcURL, secretsPath)
	if first {
		say("  Add a model provider with its key (%s/develop/models/new) before creating a worker.", compcURL)
	}
	say("")
}

// startCommand is the shell command that starts this install again: this binary, and --dir unless it is the default.
func startCommand(exe, dir string) string {
	cmd := shellQuote(exe)
	if home, err := os.UserHomeDir(); err != nil || dir != filepath.Join(home, "computronium") {
		cmd += " --dir " + shellQuote(dir)
	}
	if runtime.GOOS == "windows" && strings.HasPrefix(cmd, `"`) {
		// PowerShell runs a quoted path only after its call operator.
		cmd = "& " + cmd
	}
	return cmd
}

// shellQuote quotes s unless it is only characters a shell leaves alone: single quotes for sh, double for Windows.
func shellQuote(s string) string {
	safe := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+=:@,"
	if runtime.GOOS == "windows" {
		safe += `\`
	}
	if s != "" && strings.Trim(s, safe) == "" {
		return s
	}
	if runtime.GOOS == "windows" {
		return `"` + s + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
