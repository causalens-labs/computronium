package sandboxagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// vncDialTimeout bounds the dial to the VM-local VNC server.
const vncDialTimeout = 5 * time.Second

// VNCStartWait bounds how long a session waits for a VNC server whose service is still starting, as the command phase
// starts without waiting for services; vncStartPoll is how often it redials meanwhile.
const (
	VNCStartWait = 10 * time.Second
	vncStartPoll = 250 * time.Millisecond
)

// vncService is the display capability's service spec in a ServicesDir, whose presence says a VNC server is coming.
const vncService = "vnc.json"

// vnc relays raw RFB between data frames and the VNC server at vncAddr; RFB resizes in-band, so resize frames are
// ignored. The session exits with code 0 when the server closes.
func vnc(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	pid, err := commandPID(cfg.CommandPIDPath)
	if err != nil {
		return err
	}
	conn, err := dialVNC(ctx, cfg.ServicesDir)
	if err != nil {
		return err
	}
	fw := NewFrameWriter(out)
	exited := make(chan int, 1)
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, readErr := conn.Read(buf)
			// A host gone mid-session ends it too: unlike a shell, the server has nothing left to run.
			if (n > 0 && fw.Write(FrameData, buf[:n]) != nil) || readErr != nil {
				exited <- 0
				return
			}
		}
	}()
	beat, inputDone := make(chan struct{}, 1), make(chan error, 1)
	go func() { inputDone <- vncInput(in, conn, beat) }()
	// Writes to a server not reading block the input, so no heartbeat lands and the watchdog ends the session.
	var stalled atomic.Bool
	_, serverClosed := watch(ctx, cfg, pid, exited, inputDone, beat, &stalled)
	err = conn.Close()
	if !serverClosed {
		<-exited
	}
	writeEnd(fw, cfg, pid, 0)
	if err != nil {
		return fmt.Errorf("close vnc connection: %w", err)
	}
	return nil
}

// dialVNC dials the VNC server. When that fails and servicesDir has no vnc service, the image lacks the display
// capability; with one, it redials for up to VNCStartWait, so a session opened right as the run starts finds the server
// its service is still starting. An empty servicesDir is unknown: one dial. Any dial error counts, not only a refusal, as
// a VM's loopback may not refuse.
func dialVNC(ctx context.Context, servicesDir string) (net.Conn, error) {
	d := net.Dialer{Timeout: vncDialTimeout} //nolint:exhaustruct_v5 // only the timeout matters.
	conn, err := d.DialContext(ctx, "tcp", vncAddr)
	if err == nil {
		return conn, nil
	}
	if servicesDir == "" {
		return nil, fmt.Errorf("%w at %s: %w", ErrNoDisplay, vncAddr, err)
	}
	if _, statErr := os.Stat(filepath.Join(servicesDir, vncService)); errors.Is(statErr, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w (no %s in %s): %w", ErrNoDisplayCapability, vncService, servicesDir, err)
	}
	deadline := time.Now().Add(VNCStartWait)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for vnc server: %w", ctx.Err())
		case <-time.After(vncStartPoll):
		}
		if conn, err = d.DialContext(ctx, "tcp", vncAddr); err == nil {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("%w at %s: %w", ErrNoDisplay, vncAddr, err)
}

// vncInput writes data frames to conn, signalling beat on every frame, until in ends or a write fails.
func vncInput(in io.Reader, conn net.Conn, beat chan<- struct{}) error {
	for {
		typ, payload, err := ReadFrame(in)
		if err != nil {
			return err
		}
		select {
		case beat <- struct{}{}:
		default:
		}
		switch typ {
		case FrameData:
			if _, err = conn.Write(payload); err != nil {
				return fmt.Errorf("write to vnc server: %w", err)
			}
		case FrameResize, FrameHeartbeat:
		default:
			return fmt.Errorf("unexpected frame type %d", typ)
		}
	}
}
