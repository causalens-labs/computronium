// Package compcclient calls compc with models generated from its OpenAPI contract and hand-written calls.
package compcclient

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.8.0 -config oapi-codegen.yaml -o models.gen.go ../compcapi/openapi.yaml
