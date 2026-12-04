package sandboxagent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// logFiles maps each LogName to its log.
type logFiles map[string]*chunkedLog

// openLogs starts all six logs, so each has a final file for the host to copy even when its phase never ran.
func openLogs(dir string, limit int64) (logFiles, error) {
	logs := logFiles{}
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- logs are meant to be read in the guest.
		return logs, fmt.Errorf("create log dir: %w", err)
	}
	for _, phase := range Phases {
		for _, stream := range []string{StreamStdout, StreamStderr} {
			name := LogName(phase, stream)
			l := &chunkedLog{dir: dir, name: name, chunk: max(1, limit/4), capped: limit > 0, seq: 0, f: nil, size: 0, dropped: 0, truncated: false}
			if err := l.open(); err != nil {
				return logs, err
			}
			logs[name] = l
		}
	}
	return logs, nil
}

// close joins every log into its final file.
func (l logFiles) close() {
	for _, f := range l {
		f.finish()
	}
}

// chunkedLog writes a stream in chunks of limit/4 bytes and, past four, deletes the middle ones: it keeps chunks 1, 2,
// N-1 and N, so both the start and the end of a long output survive within limit bytes.
type chunkedLog struct {
	dir, name string
	chunk     int64
	capped    bool
	seq       int
	f         *os.File
	size      int64
	// dropped counts the bytes of deleted chunks.
	dropped   int64
	truncated bool
}

var _ io.Writer = (*chunkedLog)(nil)

// chunkPath names a chunk so that name order is write order.
func chunkPath(dir, name string, seq int) string {
	return filepath.Join(dir, fmt.Sprintf("%s.%06d", name, seq))
}

func (l *chunkedLog) open() error {
	f, err := os.OpenFile(chunkPath(l.dir, l.name, l.seq), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) // #nosec G302 G304 -- fixed names in the agent's log dir.
	if err != nil {
		return fmt.Errorf("create log %s: %w", l.name, err)
	}
	l.f, l.size = f, 0
	return nil
}

// rotate starts the next chunk and deletes the one that just left the last two, once the first two are full.
func (l *chunkedLog) rotate() error {
	if err := l.f.Close(); err != nil {
		return fmt.Errorf("close log chunk: %w", err)
	}
	l.seq++
	if l.seq >= 4 {
		old := chunkPath(l.dir, l.name, l.seq-2)
		if info, err := os.Stat(old); err == nil {
			l.dropped += info.Size()
		}
		if err := os.Remove(old); err != nil {
			return fmt.Errorf("drop log chunk: %w", err)
		}
		l.truncated = true
	}
	return l.open()
}

// Write always reports the whole of p written, so the process's output copy never fails on the cap.
func (l *chunkedLog) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if l.capped && l.size == l.chunk {
			if err := l.rotate(); err != nil {
				return n - len(p), err
			}
		}
		part := p
		if l.capped {
			part = p[:min(int64(len(p)), l.chunk-l.size)]
		}
		w, err := l.f.Write(part)
		l.size += int64(w)
		if err != nil {
			return n - len(p) + w, fmt.Errorf("write log: %w", err)
		}
		p = p[w:]
	}
	return n, nil
}

// note appends an agent message line.
func (l *chunkedLog) note(line string) {
	_, _ = l.Write([]byte(line + "\n")) //nolint:errcheck // a note is best effort; the result carries the error too.
}

// finish joins the kept chunks into the final file, with a marker where the middle was dropped, then removes them.
func (l *chunkedLog) finish() {
	_ = l.f.Close() //nolint:errcheck // writes are unbuffered, so a close error loses nothing.
	chunks := l.chunks()
	tmp := filepath.Join(l.dir, l.name+".tmp")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) // #nosec G302 G304 -- fixed names in the agent's log dir.
	if err != nil {
		return
	}
	for i, c := range chunks {
		if i == 2 && l.dropped > 0 {
			_, _ = fmt.Fprintf(out, "\n[sandbox-agent: %d bytes dropped]\n", l.dropped) //nolint:errcheck // checked by the close below.
		}
		if in, err := os.Open(c); err == nil { // #nosec G304 -- a chunk in the agent's log dir.
			_, _ = io.Copy(out, in) //nolint:errcheck // checked by the close below.
			_ = in.Close()          //nolint:errcheck // read only.
		}
	}
	if out.Close() == nil && os.Rename(tmp, filepath.Join(l.dir, l.name)) == nil {
		for _, c := range chunks {
			_ = os.Remove(c) //nolint:errcheck // a leftover chunk only takes space until the VM goes.
		}
	}
}

func (l *chunkedLog) chunks() []string {
	found, err := filepath.Glob(filepath.Join(l.dir, l.name+".[0-9]*"))
	if err != nil {
		return nil
	}
	slices.Sort(found)
	return found
}

// ReadLog reads the last tail bytes of a log as it is now: its final file once the phase ended, else its kept chunks in
// order, so a running phase can be followed too.
func ReadLog(dir, name string, tail int64) (b []byte, err error) {
	paths := []string{filepath.Join(dir, name)}
	if _, statErr := os.Stat(paths[0]); errors.Is(statErr, os.ErrNotExist) {
		l := chunkedLog{dir: dir, name: name} //nolint:exhaustruct_v5 // only dir and name find the chunks.
		paths = l.chunks()
	}
	var files []*os.File
	defer func() {
		for _, f := range files {
			err = errors.Join(err, f.Close())
		}
	}()
	readers := make([]io.Reader, 0, len(paths))
	var total int64
	for _, p := range paths {
		f, openErr := os.Open(p) // #nosec G304 -- a log in the given log dir.
		if errors.Is(openErr, os.ErrNotExist) {
			continue
		}
		if openErr != nil {
			return nil, fmt.Errorf("open log: %w", openErr)
		}
		files, readers = append(files, f), append(readers, f)
		if info, statErr := f.Stat(); statErr == nil {
			total += info.Size()
		}
	}
	r := io.MultiReader(readers...)
	if _, err = io.CopyN(io.Discard, r, max(0, total-tail)); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("skip to the tail: %w", err)
	}
	// A log that grew since the sizes were taken still yields at most tail bytes.
	if b, err = io.ReadAll(io.LimitReader(r, tail)); err != nil {
		return nil, fmt.Errorf("read log: %w", err)
	}
	return b, nil
}
