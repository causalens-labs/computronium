package sandboxapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/causalens-labs/computronium/internal/sandboxagent"
	"github.com/causalens-labs/computronium/internal/sandboxdb"
	"github.com/causalens-labs/computronium/internal/webserver"
)

// maxConnections caps a command's concurrent connections.
const maxConnections = 4

// connCloseWait is how long a closed session's exec has to exit on its stdin's EOF before it is killed.
const connCloseWait = 5 * time.Second

// reasonCommandEnded closes a connection whose command phase ended.
const reasonCommandEnded = "the command ended"

// maxControlBytes bounds a websocket message from the client.
const maxControlBytes = 64 << 10

// StatusNoCommandPhase closes a connection whose command runs but is not in its command phase.
const StatusNoCommandPhase websocket.StatusCode = 4409

// StatusNoDisplay closes a vnc connection while no VNC server listens in the sandbox, its reason saying whether the
// sandbox has the display capability.
const StatusNoDisplay websocket.StatusCode = 4404

const connectDoc = `Upgrades to a websocket on a session of kind in the running command's command phase; it never stops or takes
over the command. terminal is an interactive shell as the command's user, with its env and cwd, on a PTY. vnc is raw
RFB to the sandbox's VNC server (e.g. for noVNC).

Binary messages carry the session's bytes both ways: terminal bytes or RFB. Text messages from the client are JSON
control: {"type":"resize","rows":N,"cols":N}, ignored by vnc. The server closes with 1000 when the session exits
(reason "session exited with code N") or the command ends (reason "the command ended"), 1001 when it shuts down, 4409 when no command phase runs
(setup or teardown), 4404 when vnc finds no VNC server running (reason "no display is running", or "the sandbox has no display capability"
when its image lacks one), and 1011 when the
sandbox fails. The server pings every 5s; a client that stops answering ends the session and everything
it started.
At most 4 connections per command; 409 beyond, and when the command is not running.`

type connectIn struct {
	ID string `path:"id"`
	// Kind's enum is sandboxagent.ConnectKinds.
	Kind string `query:"kind" enum:"terminal,vnc" required:"true" doc:"Session kind"`
}

// connectOp declares the 101 the upgrade answers instead of the 200 Huma infers.
func connectOp(o *huma.Operation) {
	o.Summary, o.Description = "Connect to a running command", connectDoc
	o.Responses = map[string]*huma.Response{"101": {Description: "Switching to a websocket"}} //nolint:exhaustruct_v5 // only a description.
}

// connectCommand checks the command runs and takes a connection slot before upgrading, so refusals are plain HTTP.
func (s *Service) connectCommand(ctx context.Context, in *connectIn) (*huma.StreamResponse, error) {
	c, err := s.q.GetCommand(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "command"))
	}
	if c.State != sandboxdb.CommandRunning {
		return nil, huma.Error409Conflict("command is " + c.State + ", not running")
	}
	s.mu.Lock()
	run, ok := s.running[in.ID]
	switch {
	case !ok:
		s.mu.Unlock()
		return nil, huma.Error409Conflict("command is not running")
	case run.conns >= maxConnections:
		s.mu.Unlock()
		return nil, huma.Error409Conflict(fmt.Sprintf("command has %d connections already", maxConnections))
	}
	run.conns++
	s.mu.Unlock()
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		defer func() {
			s.mu.Lock()
			run.conns--
			s.mu.Unlock()
		}()
		r, w := humago.Unwrap(hctx)
		s.serveConnect(r, w, run.sandbox, in.Kind, run.done)
	}}, nil
}

// serveConnect upgrades to a websocket and bridges it to a session until either side ends or the command does.
func (s *Service) serveConnect(r *http.Request, w http.ResponseWriter, sandbox, kind string, done <-chan struct{}) {
	ctx := r.Context()
	logger := webserver.LoggerFrom(ctx)
	// The session outlives the server's read and write timeouts; heartbeats notice a client that is gone.
	webserver.SetDeadlines(ctx, w, time.Time{})
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		logger.WarnContext(ctx, "accept websocket", "error", err)
		return
	}
	ws.SetReadLimit(maxControlBytes)
	conn, err := s.cfg.Launcher.Connect(ctx, sandbox, kind)
	if err != nil {
		logger.ErrorContext(ctx, "connect to sandbox", "sandbox", sandbox, "error", err)
		closeSocket(ctx, ws, websocket.StatusInternalError, "connecting to the sandbox failed")
		return
	}
	end := bridge(ctx, ws, conn, done)
	if end.err != nil {
		logger.WarnContext(ctx, "connection to sandbox", "sandbox", sandbox, "error", end.err)
	}
	if err = conn.Close(); err != nil {
		logger.WarnContext(ctx, "close sandbox session", "sandbox", sandbox, "error", err)
	}
	closeSocket(ctx, ws, end.code, end.reason)
}

func closeSocket(ctx context.Context, ws *websocket.Conn, code websocket.StatusCode, reason string) {
	if err := ws.Close(code, reason); err != nil {
		webserver.LoggerFrom(ctx).DebugContext(ctx, "close websocket", "error", err)
	}
}

// connEnd is why a connection ended: the close code and reason the client gets, and an error for the log.
type connEnd struct {
	code   websocket.StatusCode
	reason string
	err    error
}

// bridge pumps both ways and passes the client's liveness on as heartbeats until a side ends, the command ends or the
// server drains.
func bridge(ctx context.Context, ws *websocket.Conn, conn io.ReadWriter, done <-chan struct{}) connEnd {
	// Not a cancelled context: the websocket would drop without the close frame; closing it and conn ends the pumps.
	stop := make(chan struct{})
	defer close(stop)
	fw := sandboxagent.NewFrameWriter(conn)
	ended := make(chan connEnd, 3)
	go func() { ended <- guestToSocket(ctx, ws, conn) }()
	go func() { ended <- socketToGuest(ctx, ws, fw) }()
	go func() { ended <- keepAlive(ctx, ws, fw, stop) }()
	select {
	case e := <-ended:
		return e
	case <-done:
		return connEnd{code: websocket.StatusNormalClosure, reason: reasonCommandEnded, err: nil}
	case <-webserver.Draining(ctx):
		return connEnd{code: websocket.StatusGoingAway, reason: "the service is shutting down", err: nil}
	}
}

// keepAlive pings the client and sends the guest a heartbeat per pong, so a client gone silent ends the session too.
func keepAlive(ctx context.Context, ws *websocket.Conn, fw *sandboxagent.FrameWriter, stop <-chan struct{}) connEnd {
	tick := time.NewTicker(sandboxagent.HeartbeatInterval)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return connEnd{code: websocket.StatusNormalClosure, reason: "", err: nil}
		case <-tick.C:
		}
		pctx, cancel := context.WithTimeout(ctx, sandboxagent.HeartbeatTimeout-sandboxagent.HeartbeatInterval)
		err := ws.Ping(pctx)
		cancel()
		if err != nil {
			return connEnd{code: websocket.StatusGoingAway, reason: "the client stopped answering pings", err: nil}
		}
		if err = fw.Write(sandboxagent.FrameHeartbeat, nil); err != nil {
			return connFailed(err)
		}
	}
}

func connFailed(err error) connEnd {
	return connEnd{code: websocket.StatusInternalError, reason: "the connection to the sandbox failed", err: err}
}

func guestToSocket(ctx context.Context, ws *websocket.Conn, conn io.Reader) connEnd {
	for {
		typ, payload, err := sandboxagent.ReadFrame(conn)
		switch {
		case errors.Is(err, io.EOF):
			return connEnd{code: websocket.StatusNormalClosure, reason: "the session ended", err: nil}
		case errors.Is(err, sandboxagent.ErrNoCommandPhase):
			return connEnd{code: StatusNoCommandPhase, reason: sandboxagent.ErrNoCommandPhase.Error(), err: nil}
		case errors.Is(err, sandboxagent.ErrNoDisplay):
			return connEnd{code: StatusNoDisplay, reason: sandboxagent.ErrNoDisplay.Error(), err: nil}
		case errors.Is(err, sandboxagent.ErrNoDisplayCapability):
			return connEnd{code: StatusNoDisplay, reason: sandboxagent.ErrNoDisplayCapability.Error(), err: nil}
		case err != nil:
			return connFailed(err)
		}
		switch typ {
		case sandboxagent.FrameData:
			if err = ws.Write(ctx, websocket.MessageBinary, payload); err != nil {
				return connEnd{code: websocket.StatusNormalClosure, reason: "", err: nil}
			}
		case sandboxagent.FrameExit:
			code, parseErr := sandboxagent.ParseExit(payload)
			if parseErr != nil {
				return connFailed(parseErr)
			}
			return connEnd{code: websocket.StatusNormalClosure, reason: fmt.Sprintf("session exited with code %d", code), err: nil}
		case sandboxagent.FrameCommandEnded:
			// The guest saw the command phase end first; done closes only after teardown and the end's record.
			return connEnd{code: websocket.StatusNormalClosure, reason: reasonCommandEnded, err: nil}
		}
	}
}

// control is a text message from the client.
type control struct {
	Type string `json:"type"`
	Rows uint16 `json:"rows"`
	Cols uint16 `json:"cols"`
}

func socketToGuest(ctx context.Context, ws *websocket.Conn, fw *sandboxagent.FrameWriter) connEnd {
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			// The client left or broke the protocol; it gets no reason.
			return connEnd{code: websocket.StatusNormalClosure, reason: "", err: nil}
		}
		if typ == websocket.MessageText {
			var c control
			if err = json.Unmarshal(data, &c); err != nil || c.Type != "resize" || c.Rows == 0 || c.Cols == 0 {
				return connEnd{code: websocket.StatusPolicyViolation, reason: `want {"type":"resize","rows":N,"cols":N}`, err: nil}
			}
			err = fw.Write(sandboxagent.FrameResize, sandboxagent.ResizePayload(c.Rows, c.Cols))
		} else {
			err = fw.Write(sandboxagent.FrameData, data)
		}
		if err != nil {
			return connFailed(err)
		}
	}
}

// procConn is a launcher process's stdio as a session: Read is its stdout, Write its stdin.
type procConn struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Reader
	stderr *tailBuffer
	once   sync.Once
	err    error
}

// startConn starts cmd with its stdio as a session.
func startConn(cmd *exec.Cmd) (*procConn, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("session stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("session stdout: %w", err)
	}
	c := &procConn{cmd: cmd, stdin: stdin, stdout: stdout, stderr: newTailBuffer(2000), once: sync.Once{}, err: nil}
	cmd.Stderr = c.stderr
	if err = cmd.Start(); err != nil {
		return nil, fmt.Errorf("start session: %w", err)
	}
	return c, nil
}

// Read returns the process's failure, with its stderr, in place of io.EOF.
func (c *procConn) Read(p []byte) (int, error) {
	n, err := c.stdout.Read(p)
	if errors.Is(err, io.EOF) {
		if werr := c.wait(); werr != nil {
			return n, werr
		}
	}
	return n, err
}

func (c *procConn) Write(p []byte) (int, error) { return c.stdin.Write(p) } //nolint:wrapcheck // a pipe's io errors as is.

// Close ends the session by closing its stdin, killing the process when it does not exit in time.
func (c *procConn) Close() error {
	err := c.stdin.Close()
	kill := time.AfterFunc(connCloseWait, func() { _ = c.cmd.Process.Kill() }) //nolint:errcheck // gone is fine.
	defer kill.Stop()
	_ = c.wait() //nolint:errcheck // the session's outcome reached Read.
	// Wait closes stdin too, once the process exited.
	if err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("close session stdin: %w", err)
	}
	return nil
}

func (c *procConn) wait() error {
	c.once.Do(func() {
		err := c.cmd.Wait()
		if exitErr := (*exec.ExitError)(nil); errors.As(err, &exitErr) {
			switch exitErr.ExitCode() {
			case sandboxagent.ExitNoCommandPhase:
				err = sandboxagent.ErrNoCommandPhase
			case sandboxagent.ExitNoDisplay:
				err = sandboxagent.ErrNoDisplay
			case sandboxagent.ExitNoDisplayCapability:
				err = sandboxagent.ErrNoDisplayCapability
			}
		}
		if err != nil {
			c.err = fmt.Errorf("%s: %w", strings.TrimSpace(c.stderr.String()), err)
		}
	})
	return c.err
}
