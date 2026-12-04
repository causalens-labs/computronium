// Command openapigen writes satchelfs's OpenAPI contract to openapi.yaml; run it with go generate ./internal/satchelfsapi.
package main

import (
	"os"

	"github.com/causalens-labs/computronium/internal/openapigen"
	"github.com/causalens-labs/computronium/internal/satchelfsapi"
)

func main() {
	if openapigen.Command("satchelfs", satchelfsapi.OpenAPI).Execute() != nil {
		os.Exit(1)
	}
}
