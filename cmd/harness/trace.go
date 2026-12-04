package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// warnLine writes a {"code","error"} diagnostic to stderr; it never changes the exit status.
func warnLine(stderr io.Writer, code string, err error) {
	data, encodeErr := json.Marshal(map[string]string{"code": code, "error": err.Error()})
	if encodeErr == nil {
		_, _ = fmt.Fprintln(stderr, string(data)) //nolint:errcheck // best-effort diagnostic.
	}
}

func writeFile(path string, write func(io.Writer) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) // #nosec G304 -- the caller's own output file.
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	return errors.Join(write(f), f.Close())
}
