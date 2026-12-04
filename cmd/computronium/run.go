package main

import (
	"bytes"
	"context"
	"encoding/json"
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

// productionURL is the guide to running Computronium in containers.
// TODO: the published guide's URL.
const productionURL = "https://computronium.example/docs/production"

// personalUse says what this launcher is for; it opens every run and the help.
var personalUse = "Note: this runs Computronium in the foreground, for personal use and trials.\n" +
	"For production, run it in containers: " + productionURL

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
	// The first run, or one an earlier first run did not finish, asks only for what is not saved yet.
	first := env[keySetupDone] == ""
	a := answers{username: "", password: "", listen: env[keyListen]}
	if needAdmin := first && env[keyCompcToken] == ""; needAdmin || a.listen == "" {
		if err = onTerminal(ctx, func() {}, func() error { return ask(&a, a.listen == "", needAdmin) }); err != nil {
			return err
		}
		env[keyListen] = a.listen
	}
	if err = generateSecrets(env); err != nil {
		return err
	}
	if err = writeEnv(secretsPath, env); err != nil {
		return err
	}
	if err = initPostgres(ctx, bundle, filepath.Join(dir, "postgres"), env[keyPGPassword], filepath.Join(logs, "postgres.log")); err != nil {
		return err
	}
	capacity, err := hostCapacity(dir)
	if err != nil {
		return err
	}

	defer deleteVMs(ctx, bundle, filepath.Join(dir, "sandbox", "home"))
	s := &supervisor{logs: logs, run: runDir, procs: nil, timing: defaultTiming}
	defer s.stop()
	if err = s.start(ctx, child{
		name: "postgres", addr: "127.0.0.1:" + strconv.Itoa(portPostgres), argv: []string{filepath.Join(bundle, "postgres", "bin", "postgres"), "-D", filepath.Join(dir, "postgres")},
		env: nil, ready: pgReady(env[keyPGPassword]), live: pgReady(env[keyPGPassword]),
	}); err != nil {
		return err
	}
	if err = ensureDatabases(ctx, env[keyPGPassword], map[string]string{"compc": env[keyCompcDB], "satchelfs": env[keyStoreDB]}); err != nil {
		return err
	}
	for _, c := range services(bundle, dir, env, capacity) {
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
	// Warnings: Computronium runs without them, and the next start pushes again. Templates refer to capabilities, so those go first.
	tok := env[keyCompcToken]
	_ = push(ctx, bundle, tok, setupLog, "capabilities", "capabilities/*", "capabilities", "push", "--platform") //nolint:errcheck // printed on its progress line.
	_ = push(ctx, bundle, tok, setupLog, "integration templates", "integrations/*.json",                         //nolint:errcheck // printed on its progress line.
		"integrations", "templates", "push", "--platform")
	printReady(env[keyListen], dir, secretsPath, first)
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

// services are satchelfs and sandbox, then compc, which needs both.
func services(bundle, dir string, env map[string]string, c capacity) []child {
	bin := func(name string) string { return filepath.Join(bundle, "bin", name) }
	addr := func(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }
	return []child{
		{name: "satchelfs_service", addr: addr(portSatchelfs), argv: []string{bin("satchelfs_service")}, ready: httpReady("http://" + addr(portSatchelfs) + "/readyz"), live: httpReady("http://" + addr(portSatchelfs) + "/livez"), env: []string{
			"DATABASE_URL=" + pgURL("satchelfs", env[keyStoreDB], "satchelfs"), "SATCHELFS_LISTEN_ADDR=" + addr(portSatchelfs),
			"SATCHELFS_DATA_DIR=" + filepath.Join(dir, "satchelfs"), "SATCHELFS_ADMIN_TOKEN=" + env[keyStoreToken],
		}},
		// Its own HOME keeps smolvm's machine registry and pack extractions in the state dir; virtio-net gives VMs the gateway.
		{name: "sandbox_service", addr: addr(portSandbox), argv: []string{bin("sandbox_service")}, ready: httpReady("http://" + addr(portSandbox) + "/readyz"), live: httpReady("http://" + addr(portSandbox) + "/livez"), env: []string{
			"HOME=" + filepath.Join(dir, "sandbox", "home"),
			"SANDBOX_LISTEN_ADDR=" + addr(portSandbox), "SANDBOX_DATA_DIR=" + filepath.Join(dir, "sandbox", "data"),
			"SANDBOX_ADMIN_TOKEN=" + env[keySandboxToken], "SANDBOX_SMOLVM_BIN=" + filepath.Join(bundle, "smolvm", "smolvm"),
			"SANDBOX_AGENT_BIN=" + filepath.Join(bundle, "guest", "sandbox_agent"), "SANDBOX_SMOLVM_NET_BACKEND=virtio-net",
			"SANDBOX_CAPACITY_CPU=" + strconv.FormatInt(c.cpu, 10), "SANDBOX_CAPACITY_MEMORY_MIB=" + strconv.FormatInt(c.memoryMiB, 10),
			"SANDBOX_CAPACITY_DISK_GIB=" + strconv.FormatInt(c.diskGiB, 10),
		}},
		// Guests get compc's and satchelfs' loopback URLs with the gateway as host.
		{name: "compc_service", addr: net.JoinHostPort(env[keyListen], strconv.Itoa(portCompc)), argv: []string{bin("compc_service")}, ready: httpReady(compcURL + "/readyz"), live: httpReady(compcURL + "/livez"), env: []string{
			"DATABASE_URL=" + pgURL("compc", env[keyCompcDB], "compc"), "COMPC_LISTEN_ADDR=" + net.JoinHostPort(env[keyListen], strconv.Itoa(portCompc)),
			"COMPC_INSECURE_COOKIES=true", "COMPC_ENCRYPTION_KEY=" + env[keyEncryption], "COMPC_PUBLIC_URL=" + compcURL,
			"COMPC_GUEST_GATEWAY=" + guestGateway, "COMPC_RUNTIME_DIR=" + filepath.Join(bundle, "runtime_dir"),
		}},
	}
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
	out, err := smolvm("machine", "ls", "--json")
	var machines []struct {
		Name string `json:"name"`
	}
	if err == nil && len(bytes.TrimSpace(out)) > 0 {
		err = json.Unmarshal(out, &machines)
	}
	for _, m := range machines {
		if strings.HasPrefix(m.Name, "sbx-") && err == nil {
			_, err = smolvm("machine", "delete", "-f", "--name", m.Name)
		}
	}
	if err != nil {
		say("warning: delete the VMs: %v", err)
	}
}

// hostCapacity sizes sandbox_service from this host and the state dir's disk.
func hostCapacity(dir string) (capacity, error) {
	memory, err := memoryBytes()
	if err != nil {
		return capacity{}, err
	}
	var st syscall.Statfs_t
	if err = syscall.Statfs(dir, &st); err != nil {
		return capacity{}, fmt.Errorf("statfs %s: %w", dir, err)
	}
	return halfOf(runtime.NumCPU(), memory, st.Bavail*uint64(st.Bsize)), nil // #nosec G115 -- block size is positive.
}

// printReady says where the UI, logs and CLI credentials are, and after the first run where a model's key and provider go.
func printReady(listen, dir, secretsPath string, first bool) {
	urls := []string{compcURL}
	if listen == "0.0.0.0" {
		addrs, err := net.InterfaceAddrs()
		for _, a := range addrs {
			if ip, ok := a.(*net.IPNet); ok && err == nil && ip.IP.To4() != nil && !ip.IP.IsLoopback() {
				urls = append(urls, "http://"+net.JoinHostPort(ip.IP.String(), strconv.Itoa(portCompc)))
			}
		}
	}
	say("\nComputronium is running; Ctrl-C stops it.")
	for _, u := range urls {
		say("  UI    %s", u)
	}
	say("  logs  %s\n  CLI   COMPC_URL=%s and COMPC_TOKEN from %s", filepath.Join(dir, "logs"), compcURL, secretsPath)
	if first {
		say("  Add a model provider with its key (%s/develop/models/new) before creating a worker.", compcURL)
	}
	say("")
}
