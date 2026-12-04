// Package openapigen backs each internal/<service>api/openapigen command, which go generate runs to write the
// service's OpenAPI contract to openapi.yaml; scripts/go_generate.py orders them after the clients each API imports.
package openapigen

import (
	"os"

	"github.com/spf13/cobra"
)

// Command writes spec() to openapi.yaml in the working directory, the API package's directory under go generate.
func Command(service string, spec func() ([]byte, error)) *cobra.Command {
	root := &cobra.Command{
		Use:   "openapigen",
		Short: "Write " + service + "'s OpenAPI 3.0 contract to openapi.yaml; run via go generate ./internal/" + service + "api",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			data, err := spec()
			if err != nil {
				return err
			}
			return os.WriteFile("openapi.yaml", data, 0o644) // #nosec G306 -- a generated source file, as readable as the rest of the tree.
		},
	}
	root.SilenceUsage = true
	root.CompletionOptions.DisableDefaultCmd = true
	return root
}
