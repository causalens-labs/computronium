package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/causalens-labs/computronium/internal/migrationlog"
)

// maxMigrationLines is how many migrations a start lists one per line; more are summed up in one.
const maxMigrationLines = 10

// logSize is the size of the log at path, where a start's new lines begin; 0 when it cannot tell.
func logSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// appliedMigrations reads the migrations a service logged applying in its log at path from offset on. Best effort: it
// never fails a start, so it returns what it read before any error, and nothing on a panic.
func appliedMigrations(path string, offset int64) (names []string) {
	defer func() {
		if recover() != nil {
			names = nil
		}
	}()
	f, err := os.Open(path) // #nosec G304 -- the state dir's log.
	if err != nil {
		return nil
	}
	defer f.Close() //nolint:errcheck // read only.
	if _, err = f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	sc := bufio.NewScanner(io.LimitReader(f, 16<<20))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var rec map[string]any
		if json.Unmarshal(line, &rec) != nil || rec["msg"] != migrationlog.Message {
			continue
		}
		if name, ok := rec[migrationlog.Key].(string); ok && name != "" {
			names = append(names, strings.TrimSuffix(name, ".sql"))
		}
	}
	return names
}

// migrationLines are the progress lines for names: one each, or one sum when there are many.
func migrationLines(names []string) []string {
	switch {
	case len(names) == 0:
		return nil
	case len(names) > maxMigrationLines:
		return []string{fmt.Sprintf("  applied %d migrations, %s to %s", len(names), names[0], names[len(names)-1])}
	}
	lines := make([]string, 0, len(names))
	for _, n := range names {
		lines = append(lines, "  applied migration "+n)
	}
	return lines
}
