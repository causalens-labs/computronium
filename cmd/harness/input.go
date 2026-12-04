package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/harness"
)

// startInput reads the message and system prompt from the file and argument; optional allows no message, for a run whose
// resume message is given.
func startInput(cmd *cobra.Command, args []string, path string, optional bool, request *harness.Request) error {
	fields := map[string]string{}
	if path != "" {
		var err error
		fields, err = readInput(path)
		if err != nil {
			return err
		}
	}
	if message, ok := fields["message"]; ok {
		if len(args) != 0 {
			return errors.New("message supplied both in --file and as an argument")
		}
		request.Message = message
	} else if len(args) > 0 || !optional {
		if len(args) == 0 {
			return errors.New("message is required in --file or as an argument")
		}
		message, err := readMessage(cmd.InOrStdin(), args[0])
		if err != nil {
			return err
		}
		request.Message = message
	}
	if prompt, ok := fields["system_prompt"]; ok {
		if cmd.Flags().Changed("system-prompt") {
			return errors.New("system_prompt supplied both in --file and --system-prompt")
		}
		request.SystemPrompt = prompt
	}
	return nil
}

func readInput(path string) (map[string]string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- input path is explicitly supplied by the caller.
	if err != nil {
		return nil, fmt.Errorf("open input: %w", err)
	}
	defer f.Close() //nolint:errcheck // read-only input.
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat input: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("input must be a regular file")
	}
	dec := json.NewDecoder(f)
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("input must be a JSON object")
	}
	fields := map[string]string{}
	for dec.More() {
		key, keyErr := dec.Token()
		if keyErr != nil {
			return nil, fmt.Errorf("read input field: %w", keyErr)
		}
		name, ok := key.(string)
		if !ok || (name != "message" && name != "system_prompt") {
			return nil, fmt.Errorf("unknown input field %q", key)
		}
		if _, exists := fields[name]; exists {
			return nil, fmt.Errorf("repeated input field %q", name)
		}
		var value *string
		if err = dec.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode input %s: %w", name, err)
		}
		if value == nil {
			return nil, fmt.Errorf("input %s must be a string", name)
		}
		fields[name] = *value
	}
	if _, err = dec.Token(); err != nil {
		return nil, fmt.Errorf("close input object: %w", err)
	}
	if _, err = dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after input object")
	}
	return fields, nil
}

func cleanupInput(stderr io.Writer, path string) {
	if err := os.Remove(path); err != nil {
		// Cleanup diagnostics never replace the completed session's result.
		data, encodeErr := json.Marshal(map[string]string{"code": "cleanup_failed", "error": err.Error()})
		if encodeErr == nil {
			_, _ = fmt.Fprintln(stderr, string(data)) //nolint:errcheck // best-effort diagnostic.
		}
	}
}
