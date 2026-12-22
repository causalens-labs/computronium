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
interface. It then creates the admin and registers both nodes. A first run that stopped part way resumes: steps an
earlier run did are skipped, and an existing admin is logged in as instead. Every run, the first too, then pushes the
bundled compc skill capability (it documents this release's compc CLI; --force, so it is always the bundle's) and imports
agora's new and updated capabilities and integration templates, as Admin > Updates' "Import all" does, which leaves the
compc skill out; when agora is unreachable or off (COMPC_AGORA_URL empty in secrets.env), or a row fails, it warns and
Computronium starts anyway. The first start of a new version warns, before any service starts, that worker images may
need a rebuild (Develop's "Build all necessary images").

Children run in the order PostgreSQL, satchelfs and sandbox, the server (compc_service). Each is restarted when it crashes
or fails its liveness probe for 40s. On Ctrl-C, SIGTERM or a closed terminal (SIGHUP), sandbox stops first, giving
running workers up to 3 minutes to save their work, then the others in reverse, then the sandbox VMs are deleted; a
second Ctrl-C or kill -9 leaves them running until the next start. Logs are in <dir>/logs.
Delete <dir> to start over.`

func main() {
	var dir string
	root := &cobra.Command{
		Use: "computronium", Short: "Run Computronium on this machine", Long: long + "\n\n" + personalUse, Args: cobra.NoArgs,
		Version: buildinfo.String("computronium", changelog), SilenceErrors: true, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkNotAdmin(); err != nil {
				return err
			}
			if dir == "" {
				home, err := os.UserHomeDir()
				if err != nil {
					return fmt.Errorf("find home dir: %w", err)
				}
				dir = filepath.Join(home, "computronium")
			}
			// A closed terminal (SIGHUP) stops it the same way, deleting the VMs, unless it runs under nohup.
			sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
			if !signal.Ignored(syscall.SIGHUP) {
				sigs = append(sigs, syscall.SIGHUP)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), sigs...)
			defer stop()
			// A second signal kills the default way, cutting the shutdown short; a closing terminal's second SIGHUP must
			// not, so SIGHUP is ignored from then on.
			context.AfterFunc(ctx, func() {
				signal.Ignore(syscall.SIGHUP)
				stop()
			})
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
