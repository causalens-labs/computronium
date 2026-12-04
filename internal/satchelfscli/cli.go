// Package satchelfscli implements the satchelfs command line: one subcommand per satchelfs_service operation.
package satchelfscli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/satchelfsclient"
	"github.com/causalens-labs/computronium/internal/webclient"
)

// Env is everything the CLI reads outside its arguments, injected for tests.
type Env struct {
	Stdin     io.Reader
	LookupEnv func(string) (string, bool)
}

const rootHelp = `Server: --server, else $SATCHELFS_URL. Credential, an admin credential or a bucket token, only from $SATCHELFS_TOKEN.

Paths are written GROUP/BUCKET:PATH, e.g. acme/docs:notes/todo.txt. Directory arguments may omit ":PATH" for the bucket root.
--json prints the raw API result instead of text.`

type cli struct {
	env    Env
	out    io.Writer
	server string
	asJSON bool
	client *satchelfsclient.Client
}

// NewRootCmd builds the satchelfs command tree; the client is only built when a leaf command runs.
func NewRootCmd(env Env, version string) *cobra.Command {
	c := &cli{env: env, out: io.Discard, server: "", asJSON: false, client: nil}
	root := &cobra.Command{
		Use: "satchelfs", Short: "Client for a satchelfs_service storage node.", Long: "Client for a satchelfs_service storage node.\n\n" + rootHelp,
		Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
		Version: version, SilenceErrors: true, SilenceUsage: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetVersionTemplate("{{.Version}}\n")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		c.out = cmd.OutOrStdout()
		if cmd.HasSubCommands() {
			return nil
		}
		return c.connect()
	}
	root.PersistentFlags().StringVar(&c.server, "server", "", "satchelfs_service base URL (default $SATCHELFS_URL)")
	root.PersistentFlags().BoolVar(&c.asJSON, "json", false, "Print the raw API result as JSON")
	root.AddCommand(c.adminCmd(), c.groupCmd(), c.bucketCmd(), c.tokenCmd(),
		c.putCmd(), c.getCmd(), c.lsCmd(), c.statCmd(), c.mkdirCmd(), c.rmCmd(), c.mvCmd(), c.cpCmd(),
		c.versionsCmd(), c.restoreCmd(), c.pruneCmd(), c.purgeCmd(), c.touchCmd(), c.usageCmd(), c.mountCmd())
	return root
}

func (c *cli) connect() error {
	if c.server == "" {
		c.server, _ = c.env.LookupEnv("SATCHELFS_URL")
	}
	parsed, err := url.Parse(c.server)
	if c.server == "" || err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return errors.New("no server: pass --server or set SATCHELFS_URL to an http(s) base URL")
	}
	token, _ := c.env.LookupEnv("SATCHELFS_TOKEN")
	if token == "" {
		return errors.New("no credential: set SATCHELFS_TOKEN to an admin credential or bucket token")
	}
	// Transfers may be large, so the per-attempt timeout is generous and bodies are uncapped; only reads retry here (a mount retries its own uploads).
	c.client = satchelfsclient.New(webclient.New(webclient.WithTimeout(30*time.Minute), webclient.WithMaxBody(math.MaxInt64-1), webclient.WithRetry(3, 100*time.Millisecond)), c.server, token)
	return nil
}

// leaf is a runnable command; connect has already built the client.
func (c *cli) leaf(use, short string, args cobra.PositionalArgs, run func(ctx context.Context, args []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: args, RunE: func(cmd *cobra.Command, a []string) error { return run(cmd.Context(), a) }}
}

// parent groups subcommands; run bare it prints its help.
func parent(use, short string, children ...*cobra.Command) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	cmd.AddCommand(children...)
	return cmd
}

// print writes v as JSON with --json, else the text form.
func (c *cli) print(v any, text func(w io.Writer)) error {
	if c.asJSON {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	text(c.out)
	return nil
}

// ref is a parsed GROUP[/BUCKET][:PATH] argument.
type ref struct{ group, bucket, path string }

func parseRef(arg string, needBucket, needPath bool) (ref, error) {
	head, path, hasPath := strings.Cut(arg, ":")
	group, bucket, _ := strings.Cut(head, "/")
	r := ref{group: group, bucket: bucket, path: strings.Trim(path, "/")}
	switch {
	case group == "" || (needBucket && bucket == ""):
		return r, fmt.Errorf("%q: want GROUP/BUCKET[:PATH]", arg)
	case needPath && (!hasPath || r.path == ""):
		return r, fmt.Errorf("%q: want GROUP/BUCKET:PATH", arg)
	}
	return r, nil
}
