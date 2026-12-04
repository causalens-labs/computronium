// Command openapigen writes the sandbox service's OpenAPI contract to openapi.yaml; run it with go generate ./internal/sandboxapi.
package main

import (
	"os"

	"github.com/causalens-labs/computronium/internal/openapigen"
	"github.com/causalens-labs/computronium/internal/sandboxapi"
)

func main() {
	if openapigen.Command("sandbox", sandboxapi.OpenAPI).Execute() != nil {
		os.Exit(1)
	}
}
