package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Songmu/prompter"
	"golang.org/x/term"

	"github.com/causalens-labs/computronium/internal/webclient"
)

// tenant is the one tenant setup creates; usernames sign in without it.
const tenant = "home"

// answers are the first run's prompts; username and password stay empty when an earlier run saved the admin's token.
type answers struct{ username, password, listen string }

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func validUsername(s string) error {
	if !usernamePattern.MatchString(s) {
		return errors.New("lowercase letters, digits, _ and -, starting with a letter or digit")
	}
	return nil
}

func validPassword(s string) error {
	if len(s) < 12 {
		return errors.New("12 or more characters")
	}
	return nil
}

// onTerminal runs prompts in fn; prompter's reads cannot be cancelled, so a signal restores echo, runs cleanup and exits.
func onTerminal(ctx context.Context, cleanup func(), fn func() error) error {
	fd := int(os.Stdin.Fd())
	// prompter answers every prompt with its default when not on a terminal or when this is set.
	if err := os.Unsetenv("GO_PROMPTER_USE_DEFAULT"); err != nil {
		return fmt.Errorf("unset GO_PROMPTER_USE_DEFAULT: %w", err)
	}
	if !term.IsTerminal(fd) || !term.IsTerminal(int(os.Stderr.Fd())) {
		return errors.New("first run asks for the admin: run computronium in a terminal")
	}
	state, err := term.GetState(fd)
	if err != nil {
		return fmt.Errorf("read terminal state: %w", err)
	}
	stop := context.AfterFunc(ctx, func() {
		_ = term.Restore(fd, state) //nolint:errcheck // exiting either way.
		cleanup()
		os.Exit(130) //nolint:revive // the blocked read never sees ctx.
	})
	defer stop()
	return fn()
}

// ask prompts for what the first run still needs: the listen address unless saved, and the admin unless its token is.
func ask(a *answers, needListen, needAdmin bool) error {
	if needAdmin {
		if err := askAdmin(a, "Admin", true); err != nil {
			return err
		}
	}
	if !needListen {
		return nil
	}
	listen, err := choose("Listen on", "localhost: only this machine reaches the UI",
		"0.0.0.0: every interface, so your network reaches the UI over plain http")
	a.listen = []string{"127.0.0.1", "0.0.0.0"}[max(listen, 0)]
	return err
}

// askAdmin asks for a username and password; a new one's password is typed twice.
func askAdmin(a *answers, who string, isNew bool) (err error) {
	if a.username, err = prompt(who+" username", false, nil, validUsername); err != nil {
		return err
	}
	if !isNew {
		a.password, err = prompt(who+" password", true, nil, nil)
		return err
	}
	// A mismatch asks for both again, in case the first was the typo.
	for again := "-"; again != a.password; {
		if a.password, err = prompt(who+" password (12 or more characters)", true, nil, validPassword); err != nil {
			return err
		}
		if again, err = prompt("Password again", true, nil, nil); err != nil {
			return err
		}
		if again != a.password {
			say("  passwords differ")
		}
	}
	return nil
}

// prompt asks until valid (when set) accepts the answer, defaulting to the first of choices; EOF or a read error aborts setup.
func prompt(message string, noEcho bool, choices []string, valid func(string) error) (string, error) {
	p := prompter.Prompter{Message: message, Choices: choices, IgnoreCase: true, Default: "", Regexp: nil, NoEcho: noEcho, UseDefault: false}
	if len(choices) > 0 {
		p.Default = choices[0]
	}
	for {
		s, err := p.PromptWithError()
		if err != nil {
			return "", fmt.Errorf("prompt %q: %w", message, err)
		}
		if valid == nil {
			return s, nil
		}
		if err = valid(s); err == nil {
			return s, nil
		}
		say("  %v", err)
	}
}

// choose lists options and returns the index of the one picked.
func choose(title string, options ...string) (int, error) {
	say("%s:", title)
	choices := make([]string, len(options))
	for i, o := range options {
		choices[i] = strconv.Itoa(i + 1)
		say("  %d) %s", i+1, o)
	}
	picked, err := prompt("Choice", false, choices, nil)
	return slices.Index(choices, picked), err
}

// errHasAdmin is /api/setup's 409: an earlier run created the admin.
var errHasAdmin = errors.New("this Computronium already has an admin")

// errConflict marks a compc CLI call that answered 409, such as registering a node an earlier run registered.
var errConflict = errors.New("already exists")

// adminToken creates the tenant and its admin and returns the admin's token; when an earlier run created them, it offers
// to log in instead, as the answered admin or else as one asked for.
func adminToken(ctx context.Context, a *answers, terminal func(func() error) error) (string, error) {
	begin("setup", "creating admin %s", a.username)
	token, err := setupCompc(ctx, *a)
	if !errors.Is(err, errHasAdmin) {
		return token, finish("", err, "")
	}
	say("Computronium already has an admin")
	err = terminal(func() error {
		skip, ynErr := prompt("Skip creating one and log in as it?", false, []string{"y", "n"}, nil)
		if ynErr != nil || !strings.EqualFold(skip, "y") {
			return cmp.Or(ynErr, errors.New("only one setup is allowed; delete the state dir to start over"))
		}
		for token, ynErr = login(ctx, *a); errors.Is(ynErr, errBadLogin); token, ynErr = login(ctx, *a) {
			say("  %v", ynErr)
			if ynErr = askAdmin(a, "Existing admin", false); ynErr != nil {
				return ynErr
			}
		}
		if ynErr == nil {
			say("setup: logged in as %s", a.username)
		}
		return ynErr
	})
	return token, err
}

var errBadLogin = errors.New("invalid username or password")

// login starts a session as a and makes it a personal token for the CLI.
func login(ctx context.Context, a answers) (string, error) {
	resp, err := call(ctx, "/api/auth/login", map[string]string{"username": a.username, "password": a.password}, nil)
	if err != nil {
		return "", err
	}
	if resp.code == http.StatusUnauthorized {
		return "", errBadLogin
	}
	if resp.code == http.StatusForbidden {
		return "", errors.New("password login is off for the admin's tenant, which signs in with SSO: get a recovery link " +
			"(compc_service recovery-link) and turn password login back on, see https://computronium.causalens.com/docs/single-sign-on.html")
	}
	if resp.code != http.StatusNoContent {
		return "", fmt.Errorf("login: %d: %s", resp.code, resp.body)
	}
	// Token names are unique per user; a timestamp keeps a rerun's from clashing.
	name := "computronium " + time.Now().UTC().Format(time.RFC3339)
	if resp, err = call(ctx, "/api/me/tokens", map[string]string{"name": name}, resp.cookies); err != nil {
		return "", err
	}
	if resp.code != http.StatusCreated {
		return "", fmt.Errorf("create token: %d: %s", resp.code, resp.body)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(resp.body, &out); err != nil {
		return "", fmt.Errorf("decode token: %w", err)
	}
	return out.Token, nil
}

type response struct {
	code    int
	body    []byte
	cookies []*http.Cookie
}

// call POSTs body as JSON to compc's path with cookies.
func call(ctx context.Context, path string, body any, cookies []*http.Cookie) (response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return response{}, fmt.Errorf("encode %s: %w", path, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, compcURL+path, bytes.NewReader(data))
	if err != nil {
		return response{}, fmt.Errorf("%s request: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := webclient.New(webclient.WithTimeout(time.Minute)).Do(req) // #nosec G704 -- compc on loopback.
	if err != nil {
		return response{}, fmt.Errorf("%s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response.
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return response{}, fmt.Errorf("read %s response: %w", path, err)
	}
	return response{code: resp.StatusCode, body: out, cookies: resp.Cookies()}, nil
}

// setupCompc creates the tenant and its admin and returns the admin's token.
func setupCompc(ctx context.Context, a answers) (string, error) {
	var body struct {
		Tenant struct {
			Slug string `json:"slug"`
			Name string `json:"name"`
		} `json:"tenant"`
		User struct {
			Username string `json:"username"`
			Name     string `json:"name"`
			Password string `json:"password"`
		} `json:"user"`
	}
	body.Tenant.Slug, body.Tenant.Name = tenant, "Home"
	body.User.Username, body.User.Name, body.User.Password = a.username, a.username, a.password
	resp, err := call(ctx, "/api/setup", body, nil)
	if err != nil {
		return "", err
	}
	if resp.code == http.StatusConflict {
		return "", errHasAdmin
	}
	if resp.code != http.StatusCreated {
		return "", fmt.Errorf("setup: %d: %s", resp.code, resp.body)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(resp.body, &result); err != nil {
		return "", fmt.Errorf("decode setup response: %w", err)
	}
	return result.Token, nil
}

// compcCLI runs the bundled compc CLI as the admin, its output appended to log; a 409 answer wraps errConflict.
func compcCLI(ctx context.Context, bundle, token string, log io.Writer, stdin string, args ...string) error {
	_, err := compcOutput(ctx, bundle, token, log, stdin, args...)
	return err
}

// compcOutput is compcCLI that also returns the CLI's stdout.
func compcOutput(ctx context.Context, bundle, token string, log io.Writer, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, filepath.Join(bundle, "bin", "compc"), args...) // #nosec G204 -- the bundled CLI.
	cmd.Env = append(baseEnv(), "COMPC_URL="+compcURL, "COMPC_TOKEN="+token)
	// exec copies stdout and stderr in two goroutines; both write out and log, so one lock serializes them.
	var out, stdout bytes.Buffer
	var mu sync.Mutex
	cmd.Stdin = bytes.NewBufferString(stdin)
	cmd.Stdout = lockedWriter{&mu, io.MultiWriter(log, &out, &stdout)}
	cmd.Stderr = lockedWriter{&mu, io.MultiWriter(log, &out)}
	if err := cmd.Run(); err != nil {
		last := lastLine(out.String())
		if strings.Contains(last, "returned 409 ") {
			err = errConflict
		}
		return stdout.String(), fmt.Errorf("compc %s %s: %w (%s)", args[0], args[1], err, last)
	}
	return stdout.String(), nil
}

// lockedWriter writes to w holding mu.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p) //nolint:wrapcheck // a pass-through writer.
}

// lastLine is s's last non-empty line, such as the CLI's error.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

// seed registers and connects both nodes and makes the storage node the blob store; what an earlier run did is skipped.
func seed(ctx context.Context, bundle string, env map[string]string, log *os.File) error {
	steps := []struct {
		what string
		cmds [][]string
	}{
		{"registering nodes", [][]string{
			{env[keyStoreToken], "nodes", "register", "store", "--kind", "storage", "--url", "http://127.0.0.1:" + strconv.Itoa(portSatchelfs)},
			{env[keySandboxToken], "nodes", "register", "box", "--kind", "infra", "--url", "http://127.0.0.1:" + strconv.Itoa(portSandbox)},
		}},
		{"connecting nodes to tenant " + tenant, [][]string{{"", "nodes", "connect", "store", tenant}, {"", "nodes", "connect", "box", tenant}}},
		{"setting the blob store", [][]string{{"", "platform", "config", "set-blob-store", "--node", "store", "--group", "capabilities"}}},
	}
	for _, s := range steps {
		begin("setup", "%s", s.what)
		var skipped []string
		for _, c := range s.cmds {
			err := compcCLI(ctx, bundle, env[keyCompcToken], log, c[0], c[1:]...)
			if errors.Is(err, errConflict) {
				skipped = append(skipped, c[3])
				continue
			}
			if err != nil {
				return finish("", err, log.Name())
			}
		}
		note := ""
		if len(skipped) > 0 {
			note = "already done for " + strings.Join(skipped, ", ")
		}
		_ = finish(note, nil, "") //nolint:errcheck // nil in, nil out.
	}
	return nil
}

// pushCompcSkill pushes the bundled compc skill capability, which documents this release's compc CLI, as the platform's
// latest. --force: the bundle owns its version, so another payload at it (a dev build) replaces it.
func pushCompcSkill(ctx context.Context, bundle, token string, log *os.File) error {
	begin("setup", "pushing the compc skill")
	err := compcCLI(ctx, bundle, token, log, "", "capabilities", "push", "--platform", "--force", filepath.Join(bundle, "capabilities", "compc"))
	return finish("", err, log.Name())
}

// importLater says where a platform admin imports what a start did not.
const importLater = "a platform admin imports them later from Admin > Updates (or compc platform updates import)"

// importFromAgora imports agora's new and updated capabilities and integration templates as Admin > Updates' "Import
// all" does, on every start. Agora off or unreachable, or a row failing, is a warning, so the start goes on; only a stop
// (ctx done) fails.
func importFromAgora(ctx context.Context, bundle string, env map[string]string, log *os.File) error {
	begin("setup", "importing capabilities and integration templates")
	if url, set := env["COMPC_AGORA_URL"]; set && url == "" {
		say("skipped (COMPC_AGORA_URL is empty)")
		say("warning: no capabilities or integration templates were imported; %s", importLater)
		return nil
	}
	out, err := compcOutput(ctx, bundle, env[keyCompcToken], log, "", "platform", "updates", "import")
	if ctx.Err() != nil {
		return finish("", errors.Join(err, ctx.Err()), log.Name())
	}
	if err != nil {
		_ = finish("", err, log.Name()) //nolint:errcheck // a warning: setup goes on.
		say("warning: not every capability and integration template was imported; the next start tries again, or %s", importLater)
		return nil
	}
	return finish(importedCounts(out), nil, "")
}

// importedCounts counts the capabilities and templates in compc platform updates import's output lines, such as
// "capability gh@2 imported" and "template github imported".
func importedCounts(out string) string {
	n := map[string]int{}
	for line := range strings.Lines(out) {
		if fields := strings.Fields(line); len(fields) == 3 && fields[2] == "imported" {
			n[fields[0]]++
		}
	}
	return fmt.Sprintf("%d capabilities, %d integration templates imported", n["capability"], n["template"])
}
