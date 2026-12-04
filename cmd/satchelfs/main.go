// Command satchelfs is the satchelfs storage node CLI; see `satchelfs --help`.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/causalens-labs/computronium/internal/buildinfo"
	"github.com/causalens-labs/computronium/internal/satchelfscli"
)

//go:embed CHANGELOG.md
var changelog []byte

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := satchelfscli.NewRootCmd(satchelfscli.Env{
		Stdin:     os.Stdin,
		LookupEnv: os.LookupEnv, //nolint:forbidigo // injected so tests can fake the env
	}, buildinfo.String("satchelfs", changelog)).ExecuteContext(ctx)
	stop()
	if err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, "satchelfs:", err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
}
