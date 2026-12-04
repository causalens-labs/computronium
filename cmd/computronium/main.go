// Command computronium runs all of Computronium on one machine; see `computronium --help`.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/buildinfo"
)

//go:embed CHANGELOG.md
var changelog []byte

const long = `Run Computronium on this machine: its server, its satchelfs storage node and its sandbox infra node
(smolvm VMs), with a bundled PostgreSQL, all from the package this binary sits in.

The first run creates the state dir, initializes PostgreSQL, generates the encryption key and node tokens into
secrets.env (0600), and asks for the admin's username and password and whether to listen on localhost or every
interface. It then creates the admin, registers both nodes and pushes the bundled capabilities and integration
templates. A first run that stopped part way resumes: steps an earlier run did are skipped, and an existing admin is
logged in as instead. Later runs start everything again and push changed capabilities and templates.

Children run in the order PostgreSQL, satchelfs and sandbox, the server (compc_service). Each is restarted when it crashes
or fails its liveness probe for 40s, and stopped in reverse on Ctrl-C or SIGTERM. Logs are in <dir>/logs. Delete <dir> to start over.`

func main() {
	var dir string
	root := &cobra.Command{
		Use: "computronium", Short: "Run Computronium on this machine", Long: long + "\n\n" + personalUse, Args: cobra.NoArgs,
		Version: buildinfo.String("computronium", changelog), SilenceErrors: true, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Geteuid() == 0 {
				return errors.New("refusing to run as root: PostgreSQL and smolvm run as a normal user, so run it without sudo")
			}
			if dir == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					return fmt.Errorf("find home dir: %w", err)
				}
				dir = filepath.Join(home, "computronium")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// A second signal kills the default way, cutting the shutdown short.
			context.AfterFunc(ctx, stop)
			return run(ctx, dir)
		},
	}
	root.Flags().StringVar(&dir, "dir", "", "State dir: PostgreSQL data, node data, logs and secrets.env (default ~/computronium)")
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetVersionTemplate("{{.Version}}\n")
	if err := root.ExecuteContext(context.Background()); err != nil {
		if errors.As(err, new(shownError)) {
			os.Exit(1)
		}
		if _, printErr := fmt.Fprintln(os.Stderr, "computronium:", err); printErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}
