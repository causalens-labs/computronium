package sandboxagent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Frame types of a connect session's stdio: 1 type byte, a 4-byte big-endian payload length, then the payload.
const (
	// FrameData carries session bytes, both ways.
	FrameData byte = 1
	// FrameResize, host to agent, carries rows and cols as two big-endian uint16.
	FrameResize byte = 2
	// FrameHeartbeat, host to agent, is empty; a session without any frame for HeartbeatTimeout ends.
	FrameHeartbeat byte = 3
	// FrameExit, agent to host, carries the session's exit code as a big-endian int32 and is the last frame unless FrameCommandEnded replaces it.
	FrameExit byte = 4
	// FrameCommandEnded, agent to host, is empty and replaces FrameExit as the last frame when the command phase ended.
	FrameCommandEnded byte = 5
)

// MaxFramePayload bounds a frame's payload, so a corrupt length cannot allocate much.
const MaxFramePayload = 1 << 20

// FrameWriter writes whole frames, safe for concurrent use.
type FrameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// NewFrameWriter returns a FrameWriter on w.
func NewFrameWriter(w io.Writer) *FrameWriter { return &FrameWriter{mu: sync.Mutex{}, w: w} }

// Write writes one frame in a single write.
func (f *FrameWriter) Write(typ byte, payload []byte) error {
	if len(payload) > MaxFramePayload {
		return fmt.Errorf("frame payload of %d bytes over %d", len(payload), MaxFramePayload)
	}
	buf := make([]byte, 5, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:], uint32(len(payload))) // #nosec G115 -- bounded by MaxFramePayload.
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.w.Write(append(buf, payload...)); err != nil {
		return fmt.Errorf("write frame: %w", err)
	}
	return nil
}

// ReadFrame reads one frame; a clean end between frames is io.EOF.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return 0, nil, fmt.Errorf("read frame header: %w", err)
		}
		return 0, nil, err //nolint:wrapcheck // io.EOF must stay unwrapped for callers comparing it.
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n > MaxFramePayload {
		return 0, nil, fmt.Errorf("frame payload of %d bytes over %d", n, MaxFramePayload)
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, fmt.Errorf("read frame payload: %w", err)
	}
	return head[0], payload, nil
}

// ResizePayload encodes a FrameResize payload.
func ResizePayload(rows, cols uint16) []byte {
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(nil, rows), cols)
}

// ParseResize decodes a FrameResize payload.
func ParseResize(p []byte) (rows, cols uint16, err error) {
	if len(p) != 4 {
		return 0, 0, fmt.Errorf("resize payload of %d bytes, want 4", len(p))
	}
	return binary.BigEndian.Uint16(p), binary.BigEndian.Uint16(p[2:]), nil
}

// ExitPayload encodes a FrameExit payload.
func ExitPayload(code int) []byte {
	return binary.BigEndian.AppendUint32(nil, uint32(int32(code))) // #nosec G115 -- exit codes fit.
}

// ParseExit decodes a FrameExit payload.
func ParseExit(p []byte) (int, error) {
	if len(p) != 4 {
		return 0, fmt.Errorf("exit payload of %d bytes, want 4", len(p))
	}
	return int(int32(binary.BigEndian.Uint32(p))), nil // #nosec G115 -- the sign round-trips.
}
