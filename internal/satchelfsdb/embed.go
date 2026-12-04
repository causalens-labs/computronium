// Package satchelfsdb owns the satchelfs PostgreSQL migrations and generated sqlc queries.
package satchelfsdb

import "embed"

// Files holds the migrations, available to the service without filesystem paths.
//
//go:embed migrations/*.sql
var Files embed.FS
