// Package satchelfsapi implements the satchelfs HTTP API: versioned buckets with enforced limits over a bytes backend.
package satchelfsapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
	"github.com/causalens-labs/computronium/internal/webserver"
)

// Config holds the dependencies of the API.
type Config struct {
	Pool    *pgxpool.Pool
	Backend Backend
	Logger  *slog.Logger
	// DefaultTokenTTL is the lifetime of bucket tokens minted without ttl_seconds.
	DefaultTokenTTL time.Duration
}

type server struct {
	pool       *pgxpool.Pool
	q          *gen.Queries
	backend    Backend
	logger     *slog.Logger
	defaultTTL time.Duration
}

// New returns the API handler.
func New(cfg Config) (http.Handler, error) {
	if cfg.Pool == nil || cfg.Backend == nil || cfg.Logger == nil || cfg.DefaultTokenTTL <= 0 {
		return nil, errors.New("pool, backend, logger and a positive default token TTL are required")
	}
	s := &server{pool: cfg.Pool, q: gen.New(cfg.Pool), backend: cfg.Backend, logger: cfg.Logger, defaultTTL: cfg.DefaultTokenTTL}
	mux := http.NewServeMux()
	registerRoutes(newAPI(mux), s)
	mux.HandleFunc("GET "+bucketBase+"/files", s.getFile)
	mux.HandleFunc("PUT "+bucketBase+"/files", s.putFile)
	return webserver.RequestLog(cfg.Logger, mux), nil
}

// OpenAPI returns the Huma contract as OpenAPI 3.0 YAML; the raw file routes (GET and PUT .../files) are not in it.
func OpenAPI() ([]byte, error) {
	api := newAPI(http.NewServeMux())
	registerRoutes(api, new(server))
	spec, err := api.OpenAPI().DowngradeYAML()
	if err != nil {
		return nil, fmt.Errorf("render openapi: %w", err)
	}
	return spec, nil
}

func newAPI(mux *http.ServeMux) huma.API {
	config := huma.DefaultConfig("satchelfs service", "1.0.0")
	// No $schema body fields or Link headers, so generated client models carry only real fields.
	config.CreateHooks = nil
	config.OpenAPIPath = "/api/openapi"
	config.DocsPath = "/api/docs"
	config.SchemasPath = "/api/schemas"
	return humago.New(mux, config)
}

const (
	groupBase  = "/api/groups/{group}"
	bucketBase = groupBase + "/buckets/{bucket}"
)

// registerRoutes registers every Huma operation; operation IDs select the client's generated models.
func registerRoutes(api huma.API, s *server) {
	id := func(operationID string, opts ...func(*huma.Operation)) func(*huma.Operation) {
		return func(op *huma.Operation) {
			op.OperationID = operationID
			for _, opt := range opts {
				opt(op)
			}
		}
	}
	created := func(op *huma.Operation) { op.DefaultStatus = http.StatusCreated }
	noContent := func(op *huma.Operation) { op.DefaultStatus = http.StatusNoContent }

	huma.Post(api, "/api/admins", admin(s, s.createAdmin), id("create-admin", created))
	huma.Get(api, "/api/admins", admin(s, s.listAdmins), id("list-admins"))
	huma.Delete(api, "/api/admins/{id}", admin(s, s.deleteAdmin), id("delete-admin", noContent))

	huma.Post(api, "/api/groups", admin(s, s.createGroup), id("create-group", created))
	huma.Get(api, "/api/groups", admin(s, s.listGroups), id("list-groups"))
	huma.Get(api, groupBase, member(s, s.getGroup), id("get-group"))
	huma.Patch(api, groupBase, admin(s, s.patchGroup), id("patch-group"))
	huma.Delete(api, groupBase, admin(s, s.deleteGroup), id("delete-group", noContent))
	huma.Get(api, groupBase+"/usage", reach(s, false, s.groupUsage), id("get-group-usage"))
	huma.Post(api, groupBase+"/buckets", admin(s, s.createBucket), id("create-bucket", created))
	huma.Get(api, groupBase+"/buckets", reach(s, false, s.listBuckets), id("list-buckets"))
	huma.Delete(api, bucketBase, admin(s, s.deleteBucket), id("delete-bucket", noContent))
	huma.Get(api, bucketBase+"/usage", reach(s, false, s.bucketUsage), id("get-bucket-usage"))

	huma.Post(api, "/api/tokens", admin(s, s.mintToken), id("mint-token", created))
	huma.Delete(api, "/api/tokens/{id}", admin(s, s.revokeToken), id("revoke-token", noContent))
	huma.Get(api, groupBase+"/tokens", admin(s, s.listTokens), id("list-tokens"))

	huma.Get(api, bucketBase+"/entry", reach(s, false, s.statEntry), id("get-entry"))
	huma.Delete(api, bucketBase+"/entry", reach(s, true, s.deleteEntry), id("delete-entry", noContent))
	huma.Get(api, bucketBase+"/entries", reach(s, false, s.listEntries), id("list-entries"))
	huma.Post(api, bucketBase+"/dirs", reach(s, true, s.makeDir), id("make-dir"))
	huma.Post(api, bucketBase+"/rename", reach(s, true, s.renameEntry), id("rename-entry"))
	huma.Post(api, bucketBase+"/copy", reach(s, true, s.copyFile), id("copy-file"))
	huma.Get(api, bucketBase+"/versions", reach(s, false, s.listVersions), id("list-versions"))
	huma.Post(api, bucketBase+"/restore", reach(s, true, s.restoreFile), id("restore-file"))
	huma.Post(api, bucketBase+"/prune", reach(s, true, s.prune), id("prune"))
	huma.Post(api, bucketBase+"/touch", reach(s, true, s.touchBucket), id("touch-bucket", noContent))
	huma.Post(api, bucketBase+"/purge", reach(s, true, s.purge), id("purge", noContent))
	huma.Get(api, bucketBase+"/changes", reach(s, false, s.listChanges), id("list-changes"))
}

// AuthIn is embedded in every operation's input.
type AuthIn struct {
	Authorization string `header:"Authorization" doc:"Bearer <admin credential or bucket token>"`
}

func (a AuthIn) header() string { return a.Authorization }

// GroupIn addresses a group.
type GroupIn struct {
	AuthIn
	Group string `path:"group"`
}

// BucketIn addresses a bucket in a group.
type BucketIn struct {
	GroupIn
	Bucket string `path:"bucket"`
}

func (g GroupIn) scope() (group, bucket string) { return g.Group, "" }

func (b BucketIn) scope() (group, bucket string) { return b.Group, b.Bucket }

type authed interface{ header() string }

type scoped interface {
	authed
	scope() (group, bucket string)
}

// guard wraps a handler with its authorization check and error mapping, so handlers return plain errors.
func guard[I, O any](s *server, check func(context.Context, *I) error, fn func(context.Context, *I) (*O, error)) func(context.Context, *I) (*O, error) {
	return func(ctx context.Context, in *I) (*O, error) {
		if err := check(ctx, in); err != nil {
			return nil, s.fail(ctx, err)
		}
		out, err := fn(ctx, in)
		return out, s.fail(ctx, err)
	}
}

type adminIn[I any] interface {
	*I
	authed
}

type scopedIn[I any] interface {
	*I
	scoped
}

// admin requires an admin credential.
func admin[I, O any, P adminIn[I]](s *server, fn func(context.Context, *I) (*O, error)) func(context.Context, *I) (*O, error) {
	return guard(s, func(ctx context.Context, in *I) error { return s.adminOnly(ctx, P(in).header()) }, fn)
}

// member requires an admin or any token of the input's group, for reading what every bucket of the group shares.
func member[I, O any, P scopedIn[I]](s *server, fn func(context.Context, *I) (*O, error)) func(context.Context, *I) (*O, error) {
	return guard(s, func(ctx context.Context, in *I) error {
		group, _ := P(in).scope()
		return s.inGroup(ctx, P(in).header(), group)
	}, fn)
}

// reach requires the caller to reach the input's group or bucket, for writing or only reading.
func reach[I, O any, P scopedIn[I]](s *server, write bool, fn func(context.Context, *I) (*O, error)) func(context.Context, *I) (*O, error) {
	return guard(s, func(ctx context.Context, in *I) error {
		group, bucket := P(in).scope()
		return s.access(ctx, P(in).header(), group, bucket, write)
	}, fn)
}

// found maps a missing row to a 404 naming what.
func found(err error, what string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound(what)
	}
	return err
}

// listPage cuts a fetched page of limit+1 rows, maps the kept ones, and wraps them with the next cursor.
func listPage[R, T any](rows []R, limit int32, key func(R) string, view func(R) T) *pageOut[T] {
	rows, next := cut(rows, limit, key)
	items := make([]T, len(rows))
	for i, r := range rows {
		items[i] = view(r)
	}
	return pageOf(items, next)
}

// PageIn and page are the keyset paging of growing lists; NextCursor is empty on the last page.
type PageIn struct {
	Limit  int32  `query:"limit" default:"100" minimum:"1" maximum:"1000" doc:"Page size"`
	Cursor string `query:"cursor" doc:"next_cursor of the previous page"`
}

type page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// fail returns status errors as is; anything else is logged and becomes a generic 500.
func (s *server) fail(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if status, ok := errors.AsType[huma.StatusError](err); ok {
		return status
	}
	return webserver.InternalError(ctx, "internal error", err)
}

func conflict(msg string) error  { return huma.Error409Conflict(msg) }
func forbidden(msg string) error { return huma.Error403Forbidden(msg) }
func missing(msg string) error   { return huma.Error404NotFound(msg) }
func invalid(msg string) error   { return huma.Error422UnprocessableEntity(msg) }

// limitErr names the broken limit in both the message and the error location.
func limitErr(limit, detail string) error {
	return huma.NewError(http.StatusConflict, fmt.Sprintf("limit %s exceeded: %s", limit, detail),
		&huma.ErrorDetail{Message: detail, Location: "limit." + limit, Value: nil})
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func parseUUID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, invalid("invalid id")
	}
	return id, nil
}

// cut trims a fetched page of limit+1 rows and returns the cursor of the last kept row when more remain.
func cut[T any](rows []T, limit int32, key func(T) string) (items []T, next string) {
	if len(rows) > int(limit) {
		rows = rows[:limit]
		next = key(rows[limit-1])
	}
	return rows, next
}

// errOutcomeUnknown marks a failed COMMIT that may still have been applied.
var errOutcomeUnknown = errors.New("commit outcome unknown")

// commitRolledBack reports whether a COMMIT error proves Postgres rolled back; anything else is unknown.
func commitRolledBack(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) || errors.Is(err, pgx.ErrTxCommitRollback)
}

// inTx runs fn in a transaction; a COMMIT failure that may have applied wraps errOutcomeUnknown.
func inTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	committing := false
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		committing = true
		return nil
	})
	if err != nil {
		if committing && !commitRolledBack(err) {
			return fmt.Errorf("transaction: %w: %w", errOutcomeUnknown, err)
		}
		return fmt.Errorf("transaction: %w", err)
	}
	return nil
}

// pageOut is a list operation's response.
type pageOut[T any] struct{ Body page[T] }

func pageOf[T any](items []T, next string) *pageOut[T] {
	return &pageOut[T]{Body: page[T]{Items: items, NextCursor: next}}
}
