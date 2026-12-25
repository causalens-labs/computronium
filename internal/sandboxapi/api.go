package sandboxapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	"github.com/causalens-labs/computronium/internal/sandboxagent"
	"github.com/causalens-labs/computronium/internal/sandboxdb"
	"github.com/causalens-labs/computronium/internal/sandboxdb/gen"
	"github.com/causalens-labs/computronium/internal/webserver"
)

// AdminPrefix starts every admin token.
const AdminPrefix = "sba_"

const (
	mib = 1 << 20
	gib = 1 << 30
	// buildLogBytes is the tail of a build's output an image keeps.
	buildLogBytes = 64 << 10
	// maxBody bounds request bodies; env with secrets is the largest part.
	maxBody = 1 << 20
)

// Handler returns the API, every route behind an admin token.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	api := newAPI(mux)
	api.UseMiddleware(s.authenticate(api))
	registerRoutes(api, s)
	return webserver.RequestLog(s.cfg.Logger, mux)
}

// OpenAPI returns the contract as OpenAPI 3.0 YAML.
func OpenAPI() ([]byte, error) {
	api := newAPI(http.NewServeMux())
	registerRoutes(api, new(Service))
	spec, err := api.OpenAPI().DowngradeYAML()
	if err != nil {
		return nil, fmt.Errorf("render openapi: %w", err)
	}
	return spec, nil
}

func newAPI(mux *http.ServeMux) huma.API {
	config := huma.DefaultConfig("sandbox service", "1.0.0")
	// No $schema body fields or Link headers, so generated client models carry only real fields.
	config.CreateHooks = nil
	config.OpenAPIPath = "/api/openapi"
	config.DocsPath = "/api/docs"
	config.SchemasPath = "/api/schemas"
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{"admin": {
		Type: "http", Scheme: "bearer", Description: "Admin token, " + AdminPrefix + "...", Name: "", In: "", BearerFormat: "",
		Flows: nil, OpenIDConnectURL: "", Extensions: nil,
	}}
	config.Security = []map[string][]string{{"admin": {}}}
	return humago.New(mux, config)
}

// plainText declares a text/plain 200 instead of the JSON string Huma infers from a []byte body.
func plainText(o *huma.Operation) {
	schema, media, ok := new(huma.Schema), new(huma.MediaType), new(huma.Response)
	schema.Type, media.Schema = huma.TypeString, schema
	ok.Description, ok.Content = "OK", map[string]*huma.MediaType{"text/plain": media}
	o.Responses = map[string]*huma.Response{"200": ok}
}

func registerRoutes(api huma.API, s *Service) {
	op := func(id string, status int) func(*huma.Operation) {
		return func(o *huma.Operation) {
			o.OperationID, o.MaxBodyBytes = id, maxBody
			if status != 0 {
				o.DefaultStatus = status
			}
		}
	}
	huma.Post(api, "/api/admins", s.createAdmin, op("create-admin", http.StatusCreated))
	huma.Get(api, "/api/admins", s.listAdmins, op("list-admins", 0))
	huma.Delete(api, "/api/admins/{id}", s.deleteAdmin, op("delete-admin", http.StatusNoContent))

	huma.Get(api, "/api/capacity", s.getCapacity, op("get-capacity", 0))
	huma.Get(api, "/api/activity", s.getActivity, op("get-activity", 0))

	huma.Post(api, "/api/images", s.createImage, op("create-image", http.StatusCreated))
	huma.Get(api, "/api/images", s.listImages, op("list-images", 0))
	huma.Get(api, "/api/images/{id}", s.getImage, op("get-image", 0))
	huma.Get(api, "/api/images/{id}/build-log", s.getBuildLog, op("get-image-build-log", 0))
	huma.Put(api, "/api/images/{id}", s.updateImage, op("update-image", 0))
	huma.Post(api, "/api/images/{id}/build", s.buildImage, op("build-image", http.StatusAccepted))
	huma.Delete(api, "/api/images/{id}", s.deleteImage, op("delete-image", http.StatusAccepted))

	huma.Post(api, "/api/images/{id}/commands", s.createCommand, op("create-command", http.StatusCreated))
	huma.Get(api, "/api/images/{id}/commands", s.listCommands, op("list-commands", 0))
	huma.Get(api, "/api/commands/{id}", s.getCommand, op("get-command", 0))
	huma.Post(api, "/api/commands/{id}/cancel", s.postCancel, op("cancel-command", 0))
	huma.Get(api, "/api/commands/{id}/logs/{phase}/{stream}", s.getLog, op("get-command-log", 0), plainText)
	huma.Get(api, "/api/commands/{id}/connect", s.connectCommand, op("connect-command", http.StatusSwitchingProtocols), connectOp)

	huma.Get(api, "/api/vms", s.listVMs, op("list-vms", 0))
	huma.Get(api, "/api/sandboxes", s.listSandboxes, op("list-sandboxes", 0))
	huma.Delete(api, "/api/sandboxes/{id}", s.evictSandbox, op("evict-sandbox", http.StatusAccepted))
	huma.Post(api, "/api/sandboxes/{id}/stop", s.stopSandbox, op("stop-sandbox", http.StatusAccepted))
}

// errNoAdmin means the request carries no valid admin token.
var errNoAdmin = errors.New("missing or invalid admin token")

// authenticate requires an admin token on every operation.
func (s *Service) authenticate(api huma.API) func(huma.Context, func(huma.Context)) {
	return func(hctx huma.Context, next func(huma.Context)) {
		r, w := humago.Unwrap(hctx)
		a, err := s.admin(r)
		switch {
		case errors.Is(err, errNoAdmin):
			if werr := huma.WriteErr(api, hctx, http.StatusUnauthorized, "missing or invalid admin token"); werr != nil {
				s.cfg.Logger.Error("write auth error", "error", werr)
			}
		case err != nil:
			s.cfg.Logger.Error("look up admin", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			webserver.SetPrincipal(r, "admin:"+a.Name)
			next(hctx)
		}
	}
}

// admin resolves the request's bearer token; tokens are random, so a hash lookup needs no slow KDF.
func (s *Service) admin(r *http.Request) (gen.Admin, error) {
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(secret, AdminPrefix) {
		return gen.Admin{}, errNoAdmin
	}
	a, err := s.q.GetAdminByHash(r.Context(), hashSecret(secret))
	if errors.Is(err, sql.ErrNoRows) {
		return gen.Admin{}, errNoAdmin
	}
	if err != nil {
		return gen.Admin{}, fmt.Errorf("look up admin: %w", err)
	}
	return a, nil
}

func hashSecret(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// NewAdminToken returns a random admin token.
func NewAdminToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return AdminPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// Bootstrap makes sure an admin can authenticate: it creates or re-keys the bootstrap admin when token is set, else it
// requires an admin to exist, so the bootstrap token can be dropped from config once real admins are made.
func Bootstrap(ctx context.Context, db *sql.DB, token string) error {
	if token != "" {
		return EnsureAdmin(ctx, db, "bootstrap", token)
	}
	n, err := gen.New(db).CountAdmins(ctx)
	if err != nil {
		return fmt.Errorf("count admins: %w", err)
	}
	if n == 0 {
		return errors.New("no admins yet: set the bootstrap admin token")
	}
	return nil
}

// EnsureAdmin creates or re-keys the named admin with token, for the bootstrap admin from config.
func EnsureAdmin(ctx context.Context, db *sql.DB, name, token string) error {
	if !strings.HasPrefix(token, AdminPrefix) || len(token) < 32 {
		return fmt.Errorf("admin token must start with %s and be 32 or more characters", AdminPrefix)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("new admin id: %w", err)
	}
	if err := gen.New(db).UpsertAdmin(ctx, gen.UpsertAdminParams{ID: id.String(), Name: name, TokenHash: hashSecret(token), CreatedAt: sandboxdb.Timestamp(time.Now())}); err != nil {
		return fmt.Errorf("ensure admin %s: %w", name, err)
	}
	return nil
}

// fail returns status errors as is; anything else is logged and becomes a generic 500.
func fail(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if status, ok := errors.AsType[huma.StatusError](err); ok {
		return status
	}
	return webserver.InternalError(ctx, "internal error", err)
}

func notFound(what string) error { return huma.Error404NotFound("no such " + what) }

// found maps a missing row to a 404 naming what.
func found(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return notFound(what)
	}
	return err
}

func parseTime(s string) time.Time {
	t, err := sandboxdb.ParseTimestamp(s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func parseNullTime(s sql.NullString) *time.Time {
	if !s.Valid {
		return nil
	}
	t := parseTime(s.String)
	return &t
}

// PageIn is keyset paging of growing lists (ADR 0010); ids are UUIDv7, so id order is creation order.
type PageIn struct {
	Limit  int64  `query:"limit" default:"100" minimum:"1" maximum:"1000" doc:"Page size"`
	Cursor string `query:"cursor" doc:"next_cursor of the previous page"`
}

// Page is one page of a growing list; NextCursor is empty on the last page.
type Page[T any] struct {
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
}

func pageOf[R, T any](rows []R, limit int64, id func(R) string, view func(R) T) Page[T] {
	next := ""
	if int64(len(rows)) > limit {
		rows = rows[:limit]
		next = id(rows[len(rows)-1])
	}
	items := make([]T, len(rows))
	for i, r := range rows {
		items[i] = view(r)
	}
	return Page[T]{Items: items, NextCursor: next}
}

// Admins

// Admin is a holder of an admin token.
type Admin struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type createAdminIn struct {
	Body struct {
		Name string `json:"name" minLength:"1" maxLength:"100"`
	}
}

type createAdminOut struct {
	Body struct {
		Admin
		Token string `json:"token" doc:"Shown once; only its hash is stored"`
	}
}

func (s *Service) createAdmin(ctx context.Context, in *createAdminIn) (*createAdminOut, error) {
	token, err := NewAdminToken()
	if err != nil {
		return nil, fail(ctx, err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("new admin id: %w", err))
	}
	a, err := s.q.InsertAdmin(ctx, gen.InsertAdminParams{ID: id.String(), Name: in.Body.Name, TokenHash: hashSecret(token), CreatedAt: sandboxdb.Timestamp(time.Now())})
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: admins.name") {
		return nil, huma.Error409Conflict("an admin with this name exists")
	}
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("insert admin: %w", err))
	}
	out := new(createAdminOut)
	out.Body.Admin = Admin{ID: a.ID, Name: a.Name, CreatedAt: parseTime(a.CreatedAt)}
	out.Body.Token = token
	return out, nil
}

// adminList is small, so it is not paginated (ADR 0010).
type adminList struct {
	Items []Admin `json:"items"`
}

func (s *Service) listAdmins(ctx context.Context, _ *struct{}) (*struct{ Body adminList }, error) {
	rows, err := s.q.ListAdmins(ctx)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list admins: %w", err))
	}
	items := make([]Admin, len(rows))
	for i, a := range rows {
		items[i] = Admin{ID: a.ID, Name: a.Name, CreatedAt: parseTime(a.CreatedAt)}
	}
	return &struct{ Body adminList }{adminList{Items: items}}, nil
}

type idIn struct {
	ID string `path:"id"`
}

func (s *Service) deleteAdmin(ctx context.Context, in *idIn) (*struct{}, error) {
	n, err := s.q.DeleteAdmin(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("delete admin: %w", err))
	}
	if n == 0 {
		return nil, notFound("admin")
	}
	return &struct{}{}, nil
}

// Capacity

// Resources is an amount of host resources in API units.
type Resources struct {
	CPU       int64 `json:"cpu"`
	MemoryMiB int64 `json:"memory_mib"`
	DiskGiB   int64 `json:"disk_gib"`
}

func resources(c Capacity) Resources {
	return Resources{CPU: c.CPU, MemoryMiB: c.MemoryBytes / mib, DiskGiB: c.DiskBytes / gib}
}

type capacityOut struct {
	Body struct {
		Total Resources `json:"total"`
		InUse Resources `json:"in_use" doc:"Held by running builds and commands, one VM of their image each, and by kept VMs: all of it while they run, only their disk once stopped"`
		Free  Resources `json:"free"`
	}
}

func (s *Service) inUse(ctx context.Context) (Capacity, error) {
	r, err := s.q.InUse(ctx)
	if err != nil {
		return Capacity{}, fmt.Errorf("sum capacity in use: %w", err)
	}
	return Capacity{CPU: r.Cpu, MemoryBytes: r.MemoryBytes, DiskBytes: r.DiskBytes}, nil
}

func (s *Service) getCapacity(ctx context.Context, _ *struct{}) (*capacityOut, error) {
	used, err := s.inUse(ctx)
	if err != nil {
		return nil, fail(ctx, err)
	}
	out := new(capacityOut)
	out.Body.Total, out.Body.InUse, out.Body.Free = resources(s.cfg.Capacity), resources(used), resources(s.cfg.Capacity.sub(used))
	return out, nil
}

// Images

// BuildIn is an image's build command.
type BuildIn struct {
	Argv           []string `json:"argv" minItems:"1" maxItems:"1000" doc:"Run as root in the build VM, e.g. [\"sh\", \"-c\", \"apt-get install -y python3\"]"`
	TimeoutSeconds int64    `json:"timeout_seconds,omitempty" required:"false" default:"1800" minimum:"1" maximum:"21600"`
}

// ImageSpecIn is what an image is built from and the size of its VMs.
type ImageSpecIn struct {
	BaseImage string  `json:"base_image" minLength:"1" maxLength:"1000" doc:"OCI image the pack starts from, e.g. ubuntu:24.04"`
	Build     BuildIn `json:"build"`
	CPU       int64   `json:"cpu" minimum:"1" maximum:"64" doc:"vCPUs of each VM"`
	MemoryMiB int64   `json:"memory_mib" minimum:"128" maximum:"1048576" doc:"Memory of each VM"`
	DiskGiB   int64   `json:"disk_gib" minimum:"1" maximum:"4096" doc:"Storage disk of each VM"`
	Replicas  int64   `json:"replicas" minimum:"1" maximum:"1000" doc:"VMs that may run at once; its resources times this must fit the host's capacity"`
}

// check validates the spec and returns its build argv as stored.
func (b ImageSpecIn) check(total Capacity) (string, error) {
	if err := validArgv(b.Build.Argv); err != nil {
		return "", huma.Error422UnprocessableEntity("invalid image", err)
	}
	// Images do not reserve: this only checks that all replicas could run at once on an idle host.
	if want := (Capacity{CPU: b.CPU * b.Replicas, MemoryBytes: b.MemoryMiB * mib * b.Replicas, DiskBytes: b.DiskGiB * gib * b.Replicas}); !want.within(total) {
		return "", huma.Error409Conflict("(cpu, memory, disk) x replicas exceeds the host's capacity; see GET /api/capacity")
	}
	argv, err := json.Marshal(b.Build.Argv)
	if err != nil {
		return "", fmt.Errorf("encode build argv: %w", err)
	}
	return string(argv), nil
}

type createImageIn struct {
	Body struct {
		ID string `json:"id,omitempty" required:"false" format:"uuid" doc:"Caller-chosen id, so a retry is idempotent: the same id and spec answer the existing image with 200, a different spec 409. Generated when omitted"`
		ImageSpecIn
	}
}

// Image is a VM image commands run copies of.
type Image struct {
	ID                  string    `json:"id"`
	BaseImage           string    `json:"base_image"`
	BuildArgv           []string  `json:"build_argv"`
	BuildTimeoutSeconds int64     `json:"build_timeout_seconds"`
	CPU                 int64     `json:"cpu"`
	MemoryMiB           int64     `json:"memory_mib"`
	DiskGiB             int64     `json:"disk_gib"`
	Replicas            int64     `json:"replicas"`
	State               string    `json:"state" enum:"unbuilt,queued,building,ready,failed,deleting" doc:"unbuilt until a build is requested, queued until it fits the host. Commands run only on ready images and wait while it is unbuilt, queued or building. deleting: its pack is being removed, then it is gone"`
	Build               int64     `json:"build" doc:"Builds started, so the number of the latest; 0 until the first"`
	Error               string    `json:"error,omitempty"`
	PackBytes           int64     `json:"pack_bytes"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func imageView(i gen.Image) Image {
	var argv []string
	if err := json.Unmarshal([]byte(i.BuildArgv), &argv); err != nil {
		argv = nil
	}
	return Image{
		ID: i.ID, BaseImage: i.BaseImage, BuildArgv: argv, BuildTimeoutSeconds: i.BuildTimeoutMs / 1000,
		CPU: i.Cpu, MemoryMiB: i.MemoryBytes / mib, DiskGiB: i.DiskBytes / gib, Replicas: i.Replicas,
		State: i.State, Build: i.Build, Error: i.Error, PackBytes: i.PackBytes, CreatedAt: parseTime(i.CreatedAt), UpdatedAt: parseTime(i.UpdatedAt),
	}
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func validEnv(env map[string]string) error {
	for k := range env {
		if !envName.MatchString(k) {
			return huma.Error422UnprocessableEntity("env names must match " + envName.String())
		}
	}
	return nil
}

func validArgv(argv []string) error {
	if len(argv) == 0 || argv[0] == "" || slices.ContainsFunc(argv, func(a string) bool { return strings.ContainsRune(a, 0) }) {
		return huma.Error422UnprocessableEntity("argv needs a program and no NUL bytes")
	}
	return nil
}

type createImageOut struct {
	Status int
	Body   Image
}

func (s *Service) createImage(ctx context.Context, in *createImageIn) (*createImageOut, error) {
	b := in.Body
	argv, err := b.check(s.cfg.Capacity)
	if err != nil {
		return nil, fail(ctx, err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("new image id: %w", err))
	}
	if b.ID != "" {
		if id, err = uuid.Parse(b.ID); err != nil {
			return nil, huma.Error422UnprocessableEntity("invalid image id", err)
		}
	}
	// One connection serializes transactions, so the lookup and the insert see no concurrent create.
	tx, err := s.cfg.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("begin: %w", err))
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			s.cfg.Logger.ErrorContext(ctx, "roll back image create", "error", rbErr)
		}
	}()
	q := s.q.WithTx(tx)
	switch old, getErr := q.GetImage(ctx, id.String()); {
	case getErr == nil:
		if old.BaseImage != b.BaseImage || old.BuildArgv != argv || old.BuildTimeoutMs != b.Build.TimeoutSeconds*1000 ||
			old.Cpu != b.CPU || old.MemoryBytes != b.MemoryMiB*mib || old.DiskBytes != b.DiskGiB*gib || old.Replicas != b.Replicas {
			return nil, huma.Error409Conflict("an image with this id exists with a different spec")
		}
		return &createImageOut{Status: http.StatusOK, Body: imageView(old)}, nil
	case !errors.Is(getErr, sql.ErrNoRows):
		return nil, fail(ctx, fmt.Errorf("get image %s: %w", id, getErr))
	}
	img, err := q.InsertImage(ctx, gen.InsertImageParams{
		ID: id.String(), BaseImage: b.BaseImage, BuildArgv: argv, BuildTimeoutMs: b.Build.TimeoutSeconds * 1000,
		Cpu: b.CPU, MemoryBytes: b.MemoryMiB * mib, DiskBytes: b.DiskGiB * gib, Replicas: b.Replicas, Now: sandboxdb.Timestamp(time.Now()),
	})
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("insert image: %w", err))
	}
	if err := tx.Commit(); err != nil {
		return nil, fail(ctx, fmt.Errorf("commit image: %w", err))
	}
	return &createImageOut{Status: http.StatusCreated, Body: imageView(img)}, nil
}

type updateImageIn struct {
	ID   string `path:"id"`
	Body ImageSpecIn
}

// updateImage replaces an unbuilt, ready or failed image's spec. A base image or build argv change resets it to unbuilt, so queued
// commands wait for its next build, which replaces the pack; a build timeout or sizing change (cpu, memory, disk, replicas) keeps
// its state and pack, and the sweep removes its idle kept sandboxes of the old size. It is refused while a build is queued or
// running or a command runs.
func (s *Service) updateImage(ctx context.Context, in *updateImageIn) (*struct{ Body Image }, error) {
	b := in.Body
	argv, err := b.check(s.cfg.Capacity)
	if err != nil {
		return nil, fail(ctx, err)
	}
	n, err := s.q.UpdateImageSpec(ctx, gen.UpdateImageSpecParams{
		BaseImage: b.BaseImage, BuildArgv: argv, BuildTimeoutMs: b.Build.TimeoutSeconds * 1000,
		Cpu: b.CPU, MemoryBytes: b.MemoryMiB * mib, DiskBytes: b.DiskGiB * gib, Replicas: b.Replicas, Now: sandboxdb.Timestamp(time.Now()), ID: in.ID,
	})
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("update image: %w", err))
	}
	img, err := s.q.GetImage(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "image"))
	}
	if n == 0 {
		return nil, imageBusy(img)
	}
	// Its idle kept VMs are off a ready build or of the old size now, which the sweep retires.
	s.sweepSoon()
	return &struct{ Body Image }{imageView(img)}, nil
}

// LayerIn is a tar.gz fetched with its headers: its root/ is extracted over / in the build VM, the rest into Dir.
type LayerIn struct {
	URL     string            `json:"url" maxLength:"4096" doc:"http(s) URL of a tar.gz"`
	Headers map[string]string `json:"headers,omitempty" required:"false" doc:"Sent with its GET, e.g. a token"`
	Dir     string            `json:"dir" maxLength:"4096" doc:"Clean absolute path, not /, that does not exist yet: the layer's entries outside root/ go there"`
}

type buildImageIn struct {
	ID   string `path:"id"`
	Body *struct {
		Env          map[string]string `json:"env,omitempty" required:"false" doc:"Extra env of the build command; never stored"`
		Layers       []LayerIn         `json:"layers,omitempty" required:"false" maxItems:"64" doc:"Extracted in order after the agent is installed, before the build command, each root/ over / and the rest into its own dir; a failed fetch or extract fails the build. Never stored"`
		EgressHosts  []string          `json:"egress_hosts,omitempty" required:"false" maxItems:"256" doc:"Limits the build VM's egress, as a command's egress_hosts; it must cover the layers' hosts. Empty or absent allows all egress. Never stored"`
		FromPrevious bool              `json:"from_previous,omitempty" required:"false" doc:"Start from the image's pack of its last build instead of its base image, so the build only adds to it; without that pack the build fails. A layer's dir may then exist, when empty. Never stored"`
		OnEnd        *OnEndIn          `json:"on_end,omitempty" required:"false" doc:"POSTed once the build ended, ready or failed, and its end is recorded; never stored, and lost if the service restarts first"`
	} `required:"false"`
}

// headerName is an HTTP field name (RFC 9110 token).
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,256}$")

// validRequest checks a URL and headers the service sends a request to on a caller's behalf.
func validRequest(rawURL string, headers map[string]string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("url must be http(s) with a host")
	}
	for k, v := range headers {
		if !headerName.MatchString(k) || strings.ContainsAny(v, "\r\n\x00") {
			return errors.New("header names must be HTTP tokens and values one line")
		}
	}
	return nil
}

// validLayers checks layers' URLs and headers and returns them as the agent takes them.
func validLayers(in []LayerIn) ([]sandboxagent.Layer, error) {
	out := make([]sandboxagent.Layer, 0, len(in))
	dirs := make(map[string]bool, len(in))
	for i, l := range in {
		if !sandboxagent.ValidDir(l.Dir) || dirs[l.Dir] {
			return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("layer %d: dir must be a clean absolute path other than /, one per layer", i))
		}
		dirs[l.Dir] = true
		if err := validRequest(l.URL, l.Headers); err != nil {
			return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("layer %d: %v", i, err))
		}
		out = append(out, sandboxagent.Layer{URL: l.URL, Headers: l.Headers, Dir: l.Dir})
	}
	return out, nil
}

// buildImage queues an unbuilt, failed or ready image's build, which starts once its VM fits the host; a ready one's only while
// no command runs, and its queued commands wait for the new build.
func (s *Service) buildImage(ctx context.Context, in *buildImageIn) (*struct{ Body Image }, error) {
	var (
		env     map[string]string
		layers  []LayerIn
		allowed []string
		from    bool
		onEnd   *hook
	)
	if in.Body != nil {
		env, layers, allowed, from = in.Body.Env, in.Body.Layers, in.Body.EgressHosts, in.Body.FromPrevious
		if o := in.Body.OnEnd; o != nil {
			if err := validRequest(o.URL, o.Headers); err != nil {
				return nil, huma.Error422UnprocessableEntity("on_end: " + err.Error())
			}
			onEnd = &hook{url: o.URL, headers: o.Headers}
		}
	}
	if err := validEnv(env); err != nil {
		return nil, err
	}
	if _, err := validEgress(allowed, nil, nil); err != nil {
		return nil, huma.Error422UnprocessableEntity("invalid build", err)
	}
	agentLayers, err := validLayers(layers)
	if err != nil {
		return nil, err
	}
	ok, err := s.requestBuild(ctx, in.ID, buildInput{env: env, layers: agentLayers, egressHosts: allowed, fromPrevious: from, onEnd: onEnd})
	if err != nil {
		return nil, fail(ctx, err)
	}
	img, err := s.q.GetImage(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "image"))
	}
	if !ok {
		return nil, imageBusy(img)
	}
	// A ready image's idle kept VMs are off a ready build now, which the sweep retires so the build can start.
	s.sweepSoon()
	return &struct{ Body Image }{imageView(img)}, nil
}

// imageBusy says why an image cannot change now.
func imageBusy(img gen.Image) error {
	switch img.State {
	case sandboxdb.ImageQueued, sandboxdb.ImageBuilding:
		return huma.Error409Conflict("image is building; change it once the build ended")
	case sandboxdb.ImageDeleting:
		return huma.Error409Conflict("image is being deleted")
	}
	return huma.Error409Conflict("image has running commands; wait for them or cancel them first")
}

// imageList is small, as a host holds few images, so it is not paginated (ADR 0010).
type imageList struct {
	Items []Image `json:"items"`
}

func (s *Service) listImages(ctx context.Context, _ *struct{}) (*struct{ Body imageList }, error) {
	rows, err := s.q.ListImages(ctx)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list images: %w", err))
	}
	items := make([]Image, len(rows))
	for i, r := range rows {
		items[i] = imageView(r)
	}
	return &struct{ Body imageList }{imageList{Items: items}}, nil
}

func (s *Service) getImage(ctx context.Context, in *idIn) (*struct{ Body Image }, error) {
	img, err := s.q.GetImage(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "image"))
	}
	return &struct{ Body Image }{imageView(img)}, nil
}

type buildLogOut struct {
	Body struct {
		Log string `json:"log" doc:"Tail of the build's output, so far while it builds"`
	}
}

func (s *Service) getBuildLog(ctx context.Context, in *idIn) (*buildLogOut, error) {
	// The live log is read before the row, so a build ending in between still yields its recorded log.
	s.mu.Lock()
	live := s.buildLogs[in.ID]
	s.mu.Unlock()
	img, err := s.q.GetImage(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "image"))
	}
	out := new(buildLogOut)
	out.Body.Log = img.BuildLog
	if live != nil {
		out.Body.Log = live.String()
	}
	return out, nil
}

// deleteImage marks the image deleting and leaves removing its pack to the sweeper; it is refused while
// the image builds or has open commands. Deleting an image being deleted answers the same.
func (s *Service) deleteImage(ctx context.Context, in *idIn) (*struct{ Body Image }, error) {
	n, err := s.q.MarkImageDeleting(ctx, gen.MarkImageDeletingParams{Now: sandboxdb.Timestamp(time.Now()), ID: in.ID})
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("mark image deleting: %w", err))
	}
	img, err := s.q.GetImage(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "image"))
	}
	switch {
	case n > 0 || img.State == sandboxdb.ImageDeleting:
		s.sweepSoon()
		return &struct{ Body Image }{imageView(img)}, nil
	case img.State == sandboxdb.ImageQueued || img.State == sandboxdb.ImageBuilding:
		return nil, huma.Error409Conflict("image is building; delete it once the build ended")
	}
	return nil, huma.Error409Conflict("image has queued or running commands; cancel them first")
}

// Commands

// StepIn is one phase of a command.
type StepIn struct {
	Argv           []string `json:"argv" minItems:"1" maxItems:"1000"`
	TimeoutSeconds int64    `json:"timeout_seconds,omitempty" required:"false" default:"600" minimum:"1" maximum:"86400"`
}

type createCommandIn struct {
	ID   string `path:"id" doc:"Image id"`
	Body struct {
		ID               string            `json:"id,omitempty" required:"false" format:"uuid" doc:"Caller-chosen id, so a retry is idempotent: the same id, image and spec answer the existing command with 200 and ignore env, another image or spec 409, until the ended command is past retention. Generated when omitted"`
		Setup            *StepIn           `json:"setup,omitempty" required:"false" doc:"Runs as root before the command; a failure skips the command"`
		Command          StepIn            `json:"command" doc:"Runs as worker in ~worker"`
		Teardown         *StepIn           `json:"teardown,omitempty" required:"false" doc:"Runs as root after the command, also after a failure, timeout or cancel"`
		Env              map[string]string `json:"env,omitempty" required:"false" doc:"Extra env of every phase, e.g. the caller's token; never stored"`
		KillGraceSeconds int64             `json:"kill_grace_seconds,omitempty" required:"false" default:"10" minimum:"1" maximum:"300" doc:"Between SIGTERM and SIGKILL of a timed out or cancelled phase"`
		OnEnd            *OnEndIn          `json:"on_end,omitempty" required:"false" doc:"POSTed once the command ended and its end is recorded; never stored, and a retry answering an existing command ignores it"`
		EgressHosts      []string          `json:"egress_hosts,omitempty" required:"false" maxItems:"256" doc:"Limits the VM's egress to these: a hostname, *.domain (its subdomains, not domain itself), an IP or a CIDR. Empty or absent allows all egress. Part of the spec"`
		Credentials      []CredentialIn    `json:"credentials,omitempty" required:"false" maxItems:"100" doc:"Secrets the guest only sees as placeholders; never stored, and a retry answering an existing command ignores them"`
		Keep             *Keep             `json:"keep,omitempty" required:"false" doc:"Keeps the VM idle after the command, for the next command of the same key; part of the spec"`
		Escalation       *EscalationIn     `json:"escalation,omitempty" required:"false" doc:"Extra egress and credentials until a time; its hosts and until are part of the spec"`
	}
}

// EscalationIn is temporary extra access: a kept VM of the key differing only in it is rebound in place, keeping its disk.
type EscalationIn struct {
	EgressHosts []string       `json:"egress_hosts,omitempty" required:"false" maxItems:"256" doc:"Added to egress_hosts; ignored when egress is open"`
	Credentials []CredentialIn `json:"credentials,omitempty" required:"false" maxItems:"100" doc:"Added to credentials, as theirs; never stored"`
	Until       time.Time      `json:"until" doc:"When it ends: the command is cancelled then, and an idle VM bound to it is stopped"`
}

// Keep has a command leave its VM idle for ttl_seconds after it finished or was cancelled, holding its capacity and
// replica until queued work stops or removes it. The next command of the key, image build, egress_hosts and credentials
// runs in it, booting it again only if stopped, and rebinding it first if its escalation differs; any other retires it.
type Keep struct {
	Key        string `json:"key" minLength:"1" maxLength:"200" doc:"Commands of one key share its idle VM; a command whose key's VM is busy boots another"`
	TTLSeconds int64  `json:"ttl_seconds" minimum:"1" maximum:"86400" doc:"Idle time after which the VM is removed, within a minute"`
	// Fingerprint is in the binding, so a changed one retires the key's idle VM as changed egress does.
	Fingerprint string `json:"fingerprint,omitempty" required:"false" maxLength:"200" doc:"Caller-defined: the key's idle VM serves only a command of the same fingerprint, and one of another removes it"`
}

// CredentialIn is a secret the host swaps in for a placeholder on the guest's HTTPS requests to its hosts.
type CredentialIn struct {
	Env   string   `json:"env" doc:"Env var of every phase holding the placeholder, never the value; not also in env"`
	Value string   `json:"value" maxLength:"65536" doc:"Substituted for the placeholder in request headers (not bodies) of HTTPS (port 443) requests to hosts only"`
	Hosts []string `json:"hosts" minItems:"1" maxItems:"64" doc:"Hostnames or *.domain wildcards; with egress_hosts, each must be covered by it"`
}

// OnEndIn is a request the service sends, best effort, when a command or build ends: a POST with an empty body and its headers.
type OnEndIn struct {
	URL     string            `json:"url" maxLength:"4096" doc:"http(s) URL"`
	Headers map[string]string `json:"headers,omitempty" required:"false" doc:"Sent with its POST, e.g. a token"`
}

// Step is one phase of a command, with its result once it ended.
type Step struct {
	Argv           []string             `json:"argv"`
	TimeoutSeconds int64                `json:"timeout_seconds"`
	Result         *sandboxagent.Result `json:"result,omitempty"`
}

// Command is a VM of an image running setup, command and teardown once: a fresh VM, or a kept one of its key.
type Command struct {
	ID              string      `json:"id"`
	ImageID         string      `json:"image_id"`
	State           string      `json:"state" enum:"queued,running,finished,cancelled,failed,lost" doc:"finished: the agent ran every phase (see each result); failed and lost: the sandbox itself failed (see error)"`
	QueuedReason    string      `json:"queued_reason,omitempty" enum:"image_building,slots_busy,no_room,vm_stopping" doc:"While queued: its image is not built yet, commands use all the image's replicas, the node has no room for its VM, or an idle VM is stopping to free either; one behind another in line waits for what that one does; absent until the queue looked at it"`
	ExitCode        *int        `json:"exit_code,omitempty" doc:"Of the command phase, when it exited"`
	CancelRequested bool        `json:"cancel_requested"`
	Error           string      `json:"error,omitempty"`
	Setup           *Step       `json:"setup,omitempty"`
	Command         *Step       `json:"command,omitempty"`
	Teardown        *Step       `json:"teardown,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
	StartedAt       *time.Time  `json:"started_at,omitempty"`
	Build           *int64      `json:"build,omitempty" doc:"The image's build it ran on, set once it started"`
	EndedAt         *time.Time  `json:"ended_at,omitempty"`
	EgressHosts     []string    `json:"egress_hosts,omitempty" doc:"Egress allow list; absent when egress is open"`
	Keep            *Keep       `json:"keep,omitempty"`
	Escalation      *Escalation `json:"escalation,omitempty" doc:"Its escalation's hosts and end, without credentials"`
	SandboxID       string      `json:"sandbox_id,omitempty" doc:"The VM it runs in, set once it started; commands that share it reused a kept VM"`
}

// Escalation is a command's stored escalation: its extra egress and its end.
type Escalation struct {
	EgressHosts []string  `json:"egress_hosts,omitempty"`
	Until       time.Time `json:"until"`
}

// commandSpec is a command's stored spec: the agent's job, without env, flattened with the command's egress allow list
// and keep.
type commandSpec struct {
	sandboxagent.Job
	EgressHosts []string    `json:"egress_hosts,omitempty"`
	Keep        *Keep       `json:"keep,omitempty"`
	Escalation  *Escalation `json:"escalation,omitempty"`
}

func (s *Service) commandView(c gen.Command) Command {
	out := Command{
		ID: c.ID, ImageID: c.ImageID, State: c.State, QueuedReason: "", ExitCode: nil, CancelRequested: c.CancelRequested == 1, Error: c.Error,
		Setup: nil, Command: nil, Teardown: nil,
		CreatedAt: parseTime(c.CreatedAt), StartedAt: parseNullTime(c.StartedAt), EndedAt: parseNullTime(c.EndedAt), Build: nil,
		EgressHosts: nil, Keep: nil, Escalation: nil, SandboxID: c.SandboxID.String,
	}
	if c.State == sandboxdb.CommandQueued {
		s.mu.Lock()
		out.QueuedReason = s.waits[c.ID].reason
		s.mu.Unlock()
	}
	if c.Build.Valid {
		out.Build = &c.Build.Int64
	}
	var spec commandSpec
	if err := json.Unmarshal([]byte(c.Spec), &spec); err != nil {
		return out
	}
	job := spec.Job
	out.EgressHosts, out.Keep, out.Escalation = spec.EgressHosts, spec.Keep, spec.Escalation
	var status *sandboxagent.Status
	if c.Status.Valid {
		status = new(sandboxagent.Status)
		if err := json.Unmarshal([]byte(c.Status.String), status); err != nil {
			status = nil
		}
	}
	steps := map[string]**Step{sandboxagent.PhaseSetup: &out.Setup, sandboxagent.PhaseCommand: &out.Command, sandboxagent.PhaseTeardown: &out.Teardown}
	for phase, dst := range steps {
		step := job.Step(phase)
		if step == nil {
			continue
		}
		view := &Step{Argv: step.Argv, TimeoutSeconds: int64(step.Timeout / time.Second), Result: nil}
		if status != nil {
			view.Result = status.Result(phase)
		}
		*dst = view
	}
	if status != nil && status.Command.State == sandboxagent.StateExited {
		out.ExitCode = status.Command.ExitCode
	}
	return out
}

func toStep(in *StepIn) *sandboxagent.Step {
	if in == nil {
		return nil
	}
	return &sandboxagent.Step{Argv: in.Argv, Timeout: time.Duration(in.TimeoutSeconds) * time.Second}
}

type createCommandOut struct {
	Status int
	Body   Command
}

func (s *Service) createCommand(ctx context.Context, in *createCommandIn) (*createCommandOut, error) {
	b := in.Body
	checks := []error{validArgv(b.Command.Argv), validEnv(b.Env)}
	for _, step := range []*StepIn{b.Setup, b.Teardown} {
		if step != nil {
			checks = append(checks, validArgv(step.Argv))
		}
	}
	var onEnd *hook
	if b.OnEnd != nil {
		if err := validRequest(b.OnEnd.URL, b.OnEnd.Headers); err != nil {
			checks = append(checks, fmt.Errorf("on_end: %w", err))
		}
		onEnd = &hook{url: b.OnEnd.URL, headers: b.OnEnd.Headers}
	}
	var extra EscalationIn
	if b.Escalation != nil {
		extra = *b.Escalation
	}
	creds, egressErr := validEgress(escalatedEgress(b.EgressHosts, extra.EgressHosts), slices.Concat(b.Credentials, extra.Credentials), b.Env)
	var esc *Escalation
	var escCreds []Credential
	if b.Escalation != nil {
		esc = &Escalation{EgressHosts: extra.EgressHosts, Until: extra.Until.UTC()}
		creds, escCreds = creds[:len(b.Credentials)], creds[len(b.Credentials):]
		checks = append(checks, validEscalation(*esc, escCreds, time.Now()))
	}
	if err := errors.Join(append(checks, egressErr)...); err != nil {
		return nil, huma.Error422UnprocessableEntity("invalid command", err)
	}
	if s.draining.Load() {
		return nil, huma.Error503ServiceUnavailable("the service is stopping; retry once it is back")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("new command id: %w", err))
	}
	if b.ID != "" {
		if id, err = uuid.Parse(b.ID); err != nil {
			return nil, huma.Error422UnprocessableEntity("invalid command id", err)
		}
	}
	img, err := s.q.GetImage(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "image"))
	}
	if img.State == sandboxdb.ImageFailed || img.State == sandboxdb.ImageDeleting {
		return nil, huma.Error409Conflict("image " + img.State + "; build or update it first")
	}
	spec := commandSpec{Job: sandboxagent.Job{
		Setup: toStep(b.Setup), Command: toStep(&b.Command), Teardown: toStep(b.Teardown), Env: nil, PassEnv: nil,
		KillGrace: time.Duration(b.KillGraceSeconds) * time.Second, LogLimitBytes: s.cfg.LogLimitBytes,
	}, EgressHosts: b.EgressHosts, Keep: b.Keep, Escalation: esc}
	c, created, err := s.enqueue(ctx, id.String(), img.ID, spec, commandInput{env: b.Env, credentials: creds, escalation: escCreds}, onEnd)
	if errors.Is(err, errCommandIDTaken) {
		return nil, huma.Error409Conflict(err.Error())
	}
	if err != nil {
		return nil, fail(ctx, err)
	}
	if !created {
		return &createCommandOut{Status: http.StatusOK, Body: s.commandView(c)}, nil
	}
	return &createCommandOut{Status: http.StatusCreated, Body: s.commandView(c)}, nil
}

type listCommandsIn struct {
	ID string `path:"id" doc:"Image id"`
	PageIn
}

func (s *Service) listCommands(ctx context.Context, in *listCommandsIn) (*struct{ Body Page[Command] }, error) {
	if _, err := s.q.GetImage(ctx, in.ID); err != nil {
		return nil, fail(ctx, found(err, "image"))
	}
	rows, err := s.q.ListImageCommands(ctx, gen.ListImageCommandsParams{ImageID: in.ID, After: in.Cursor, Lim: in.Limit + 1})
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list commands: %w", err))
	}
	return &struct{ Body Page[Command] }{pageOf(rows, in.Limit, func(c gen.Command) string { return c.ID }, s.commandView)}, nil
}

func (s *Service) getCommand(ctx context.Context, in *idIn) (*struct{ Body Command }, error) {
	c, err := s.q.GetCommand(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "command"))
	}
	return &struct{ Body Command }{s.commandView(c)}, nil
}

func (s *Service) postCancel(ctx context.Context, in *idIn) (*struct{ Body Command }, error) {
	if err := s.cancelCommand(ctx, in.ID); err != nil {
		return nil, fail(ctx, err)
	}
	c, err := s.q.GetCommand(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "command"))
	}
	return &struct{ Body Command }{s.commandView(c)}, nil
}

type getLogIn struct {
	ID     string `path:"id"`
	Phase  string `path:"phase" enum:"setup,command,teardown"`
	Stream string `path:"stream" enum:"stdout,stderr"`
	Tail   int64  `query:"tail" default:"65536" minimum:"1" maximum:"8388608" doc:"Bytes from the end of the log as it is now"`
}

type getLogOut struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// getLog reads the tail of a phase's log from the running sandbox, or from the copy taken when it ended.
func (s *Service) getLog(ctx context.Context, in *getLogIn) (*getLogOut, error) {
	c, err := s.q.GetCommand(ctx, in.ID)
	if err != nil {
		return nil, fail(ctx, found(err, "command"))
	}
	name := sandboxagent.LogName(in.Phase, in.Stream)
	if c.State == sandboxdb.CommandRunning && c.SandboxID.Valid {
		b, liveErr := s.cfg.Launcher.ReadLog(ctx, c.SandboxID.String, name, in.Tail)
		if liveErr == nil {
			return &getLogOut{ContentType: "text/plain; charset=utf-8", Body: b}, nil
		}
		// The sandbox may have ended since the read; its logs were copied out first.
		s.cfg.Logger.DebugContext(ctx, "read live log", "command", c.ID, "error", liveErr)
	}
	b, err := sandboxagent.ReadLog(s.logDir(c.ID), name, in.Tail)
	if err != nil {
		return nil, fail(ctx, err)
	}
	return &getLogOut{ContentType: "text/plain; charset=utf-8", Body: b}, nil
}

// Activity

type activityIn struct {
	EndedWithin int64 `query:"ended_within" default:"300" minimum:"0" maximum:"86400" doc:"Also list commands that ended this many seconds ago or less"`
}

// Activity is what a caller following the node reads in one call: every image, open commands and those ended lately.
type Activity struct {
	Images   []Image   `json:"images"`
	Commands []Command `json:"commands" doc:"Queued, running, and ended within ended_within seconds; an older ended one is only at GET /api/commands/{id}"`
}

func (s *Service) getActivity(ctx context.Context, in *activityIn) (*struct{ Body Activity }, error) {
	images, err := s.q.ListImages(ctx)
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list images: %w", err))
	}
	since := sandboxdb.Timestamp(time.Now().Add(-time.Duration(in.EndedWithin) * time.Second))
	cmds, err := s.q.ActiveCommands(ctx, nullable(since))
	if err != nil {
		return nil, fail(ctx, fmt.Errorf("list active commands: %w", err))
	}
	slices.SortFunc(cmds, func(a, b gen.Command) int { return strings.Compare(a.ID, b.ID) })
	out := Activity{Images: make([]Image, len(images)), Commands: make([]Command, len(cmds))}
	for i, img := range images {
		out.Images[i] = imageView(img)
	}
	for i, c := range cmds {
		out.Commands[i] = s.commandView(c)
	}
	return &struct{ Body Activity }{out}, nil
}
