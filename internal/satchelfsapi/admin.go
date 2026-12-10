package satchelfsapi

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/causalens-labs/computronium/internal/satchelfsdb/gen"
)

// Limits are a group's limits; the bucket_ ones apply to each bucket in it.
type Limits struct {
	MaxBytes              int64    `json:"max_bytes" required:"false" minimum:"1" default:"10737418240" doc:"Bytes of the whole group, versions included"`
	MaxBuckets            int32    `json:"max_buckets" required:"false" minimum:"1" default:"10000"`
	BucketMaxLatestBytes  int64    `json:"bucket_max_latest_bytes" required:"false" minimum:"1" default:"1073741824" doc:"Bytes of latest files per bucket"`
	BucketMaxVersionBytes int64    `json:"bucket_max_version_bytes" required:"false" minimum:"0" default:"2147483648" doc:"Bytes of version storage per bucket"`
	BucketMaxFiles        int32    `json:"bucket_max_files" required:"false" minimum:"1" default:"100000" doc:"Files and directories per bucket"`
	BucketMaxFileSize     int64    `json:"bucket_max_file_size" required:"false" minimum:"1" default:"268435456"`
	BucketMaxVersions     int32    `json:"bucket_max_versions" required:"false" minimum:"1" default:"10" doc:"Versions kept per file, latest included; older ones are thinned to log-spaced ages"`
	BucketMaxDepth        int32    `json:"bucket_max_depth" required:"false" minimum:"1" default:"32" doc:"Path segments"`
	Eviction              string   `json:"eviction" required:"false" enum:"refuse,prune,purge,lru" default:"refuse" doc:"What gives room when a limit is hit: refuse deletes nothing; prune evicts a bucket's oldest garbage versions for a write past bucket_max_version_bytes and when the group is full; purge also empties least recently used buckets; lru instead deletes the group's least recently used files whole, for buckets whose files each stand alone (caches)"`
	AllowPatterns         []string `json:"allow_patterns" required:"false" doc:"If set, a path must match one (globs: * within a segment, ** across segments)"`
	ForbidPatterns        []string `json:"forbid_patterns" required:"false" doc:"Paths matching any are refused, e.g. .git/** or **/node_modules/**"`
}

// Group is a bucket group with its limits.
type Group struct {
	Name      string    `json:"name"`
	TenantID  string    `json:"tenant_id" doc:"Opaque to the node; minting tokens must present the same value"`
	CreatedAt time.Time `json:"created_at"`
	Limits
}

func toGroup(g gen.BucketGroup) Group {
	var out Group
	copyFields(&out, g)
	out.TenantID = g.TenantID.String()
	out.AllowPatterns, out.ForbidPatterns = nonNil(g.AllowPatterns), nonNil(g.ForbidPatterns)
	return out
}

// copyFields sets dst's fields from the same-named, same-typed fields of src; it keeps the group's limits in one struct.
func copyFields(dst, src any) {
	d, s := reflect.ValueOf(dst).Elem(), reflect.ValueOf(src)
	for _, f := range reflect.VisibleFields(s.Type()) {
		if df := d.FieldByName(f.Name); !f.Anonymous && df.IsValid() && df.Type() == f.Type {
			df.Set(s.FieldByIndex(f.Index))
		}
	}
}

func ptrOr[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func validPatterns(lists ...[]string) error {
	for _, list := range lists {
		for _, p := range list {
			if p == "" || len(p) > maxPathBytes {
				return invalid("patterns must be 1 to 4096 bytes")
			}
		}
	}
	return nil
}

type groupOut struct{ Body Group }

type createGroupIn struct {
	AuthIn
	Body struct {
		Name     string `json:"name" pattern:"^[a-z0-9][a-z0-9._-]{0,62}$"`
		TenantID string `json:"tenant_id" format:"uuid"`
		Limits
	}
}

func (s *server) createGroup(ctx context.Context, in *createGroupIn) (*groupOut, error) {
	b := in.Body
	tenant, err := parseUUID(b.TenantID)
	if err == nil {
		err = validPatterns(b.AllowPatterns, b.ForbidPatterns)
	}
	id, idErr := uuid.NewV7()
	if err != nil || idErr != nil {
		return nil, errors.Join(err, idErr)
	}
	var p gen.InsertGroupParams
	copyFields(&p, b)
	p.ID, p.TenantID = id, tenant
	p.AllowPatterns, p.ForbidPatterns = nonNil(b.AllowPatterns), nonNil(b.ForbidPatterns)
	g, err := s.q.InsertGroup(ctx, p)
	if isUnique(err) {
		return nil, conflict("group name exists")
	}
	if err != nil {
		return nil, fmt.Errorf("insert group: %w", err)
	}
	return &groupOut{Body: toGroup(g)}, nil
}

type listGroupsIn struct {
	AuthIn
	PageIn
}

func (s *server) listGroups(ctx context.Context, in *listGroupsIn) (*pageOut[Group], error) {
	rows, err := s.q.ListGroups(ctx, gen.ListGroupsParams{After: in.Cursor, PageLimit: in.Limit + 1})
	if err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}
	return listPage(rows, in.Limit, func(g gen.BucketGroup) string { return g.Name }, toGroup), nil
}

// group loads a group by name, or 404.
func (s *server) group(ctx context.Context, name string) (gen.BucketGroup, error) {
	g, err := s.q.GetGroup(ctx, name)
	return g, found(err, "group")
}

// lockGroupByName loads a group by name and takes its row lock; it is 404 when missing.
func lockGroupByName(ctx context.Context, q *gen.Queries, name string) (gen.BucketGroup, error) {
	g, err := q.GetGroup(ctx, name)
	if err != nil {
		return g, found(err, "group")
	}
	return q.LockGroup(ctx, g.ID)
}

func (s *server) getGroup(ctx context.Context, in *GroupIn) (*groupOut, error) {
	g, err := s.group(ctx, in.Group)
	if err != nil {
		return nil, err
	}
	return &groupOut{Body: toGroup(g)}, nil
}

type patchGroupIn struct {
	GroupIn
	Body struct {
		MaxBytes              *int64   `json:"max_bytes,omitempty" minimum:"1"`
		MaxBuckets            *int32   `json:"max_buckets,omitempty" minimum:"1"`
		BucketMaxLatestBytes  *int64   `json:"bucket_max_latest_bytes,omitempty" minimum:"1"`
		BucketMaxVersionBytes *int64   `json:"bucket_max_version_bytes,omitempty" minimum:"0"`
		BucketMaxFiles        *int32   `json:"bucket_max_files,omitempty" minimum:"1"`
		BucketMaxFileSize     *int64   `json:"bucket_max_file_size,omitempty" minimum:"1"`
		BucketMaxVersions     *int32   `json:"bucket_max_versions,omitempty" minimum:"1"`
		BucketMaxDepth        *int32   `json:"bucket_max_depth,omitempty" minimum:"1"`
		Eviction              *string  `json:"eviction,omitempty" enum:"refuse,prune,purge,lru"`
		AllowPatterns         []string `json:"allow_patterns,omitempty" doc:"Replaces the list; send [] to clear"`
		ForbidPatterns        []string `json:"forbid_patterns,omitempty" doc:"Replaces the list; send [] to clear"`
	}
}

func (s *server) patchGroup(ctx context.Context, in *patchGroupIn) (*groupOut, error) {
	b := in.Body
	if err := validPatterns(b.AllowPatterns, b.ForbidPatterns); err != nil {
		return nil, err
	}
	var out gen.BucketGroup
	// The row lock orders the update against bucket creation and group deletion.
	err := inTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		g, err := lockGroupByName(ctx, q, in.Group)
		if err != nil {
			return err
		}
		var p gen.UpdateGroupParams
		copyFields(&p, b)
		p.ID = g.ID
		out, err = q.UpdateGroup(ctx, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &groupOut{Body: toGroup(out)}, nil
}

func (s *server) deleteGroup(ctx context.Context, in *GroupIn) (*struct{}, error) {
	var gid uuid.UUID
	err := inTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		g, err := lockGroupByName(ctx, q, in.Group)
		if err != nil {
			return err
		}
		gid = g.ID
		n, err := q.CountBuckets(ctx, g.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict("group still has buckets; delete them first")
		}
		return q.DeleteGroup(ctx, g.ID)
	})
	if err != nil {
		return nil, err
	}
	s.removeEmpty(ctx, gid, uuid.Nil)
	return &struct{}{}, nil
}

// removeEmpty tidies backend directories after a delete; failures only leave empty dirs behind.
func (s *server) removeEmpty(ctx context.Context, group, bucket uuid.UUID) {
	if err := s.backend.RemoveEmpty(context.WithoutCancel(ctx), group, bucket); err != nil {
		s.logger.WarnContext(ctx, "remove empty dirs", "group", group, "bucket", bucket, "error", err)
	}
}

// Bucket is a bucket's name.
type Bucket struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type createBucketIn struct {
	GroupIn
	Body struct {
		Name string `json:"name" pattern:"^[a-z0-9][a-z0-9._-]{0,62}$"`
	}
}

func (s *server) createBucket(ctx context.Context, in *createBucketIn) (*struct{ Body Bucket }, error) {
	var out gen.Bucket
	err := inTx(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		g, err := lockGroupByName(ctx, q, in.Group)
		if err != nil {
			return err
		}
		n, err := q.CountBuckets(ctx, g.ID)
		if err != nil {
			return err
		}
		if n >= int64(g.MaxBuckets) {
			return limitErr("max_buckets", fmt.Sprintf("group already has %d buckets", n))
		}
		bucketID, rootID := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
		if out, err = q.InsertBucket(ctx, gen.InsertBucketParams{ID: bucketID, GroupID: g.ID, Name: in.Body.Name}); err != nil {
			return err
		}
		_, err = q.InsertEntry(ctx, gen.InsertEntryParams{ID: rootID, BucketID: bucketID, GroupID: g.ID, ParentID: nil, Name: "", IsDir: true})
		return err
	})
	if isUnique(err) {
		return nil, conflict("bucket name exists")
	}
	if err != nil {
		return nil, err
	}
	return &struct{ Body Bucket }{Bucket{Name: out.Name, CreatedAt: out.CreatedAt}}, nil
}

type listBucketsIn struct {
	GroupIn
	PageIn
}

func (s *server) listBuckets(ctx context.Context, in *listBucketsIn) (*pageOut[Bucket], error) {
	g, err := s.group(ctx, in.Group)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.ListBuckets(ctx, gen.ListBucketsParams{GroupID: g.ID, After: in.Cursor, PageLimit: in.Limit + 1})
	if err != nil {
		return nil, fmt.Errorf("list buckets: %w", err)
	}
	return listPage(rows, in.Limit, func(b gen.Bucket) string { return b.Name }, func(b gen.Bucket) Bucket {
		return Bucket{Name: b.Name, CreatedAt: b.CreatedAt}
	}), nil
}

// touchBucket marks the bucket as just used, so purge eviction empties it last.
func (s *server) touchBucket(ctx context.Context, in *BucketIn) (*struct{}, error) {
	w, err := s.view(ctx, in.Group, in.Bucket)
	if err != nil {
		return nil, err
	}
	return nil, s.q.TouchBucket(ctx, w.b.ID)
}

func (s *server) deleteBucket(ctx context.Context, in *BucketIn) (*struct{}, error) {
	var gid, bid uuid.UUID
	err := s.writeGrouped(ctx, in.Group, in.Bucket, true, func(w *wtx) error {
		gid, bid = w.g.ID, w.b.ID
		n, err := w.q.CountChildren(ctx, &w.root.ID)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict("bucket is not empty; purge it first")
		}
		if err = w.q.DeleteEntry(ctx, w.root.ID); err != nil {
			return err
		}
		return w.q.DeleteBucket(ctx, w.b.ID)
	})
	if err != nil {
		return nil, err
	}
	s.removeEmpty(ctx, gid, bid)
	return &struct{}{}, nil
}

// Admin is an admin credential's metadata.
type Admin struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type createAdminIn struct {
	AuthIn
	Body struct {
		Name string `json:"name" pattern:"^[a-z0-9][a-z0-9._-]{0,62}$"`
	}
}

// NewAdmin is a freshly created admin credential; Token is shown only here.
type NewAdmin struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Token string `json:"token" doc:"Shown once; only its hash is stored"`
}

func (s *server) createAdmin(ctx context.Context, in *createAdminIn) (*struct{ Body NewAdmin }, error) {
	token, hash, err := newSecret(adminPrefix)
	if err != nil {
		return nil, err
	}
	a, err := s.q.InsertAdmin(ctx, gen.InsertAdminParams{ID: uuid.Must(uuid.NewV7()), Name: in.Body.Name, TokenHash: hash})
	if isUnique(err) {
		return nil, conflict("admin name exists")
	}
	if err != nil {
		return nil, err
	}
	return &struct{ Body NewAdmin }{NewAdmin{ID: a.ID.String(), Name: a.Name, Token: token}}, nil
}

func (s *server) listAdmins(ctx context.Context, _ *AuthIn) (*struct{ Body adminList }, error) {
	rows, err := s.q.ListAdmins(ctx)
	if err != nil {
		return nil, fmt.Errorf("list admins: %w", err)
	}
	items := make([]Admin, len(rows))
	for i, a := range rows {
		items[i] = Admin{ID: a.ID.String(), Name: a.Name, CreatedAt: a.CreatedAt}
	}
	return &struct{ Body adminList }{adminList{Items: items}}, nil
}

// adminList is small, so it is not paginated (ADR 0010).
type adminList struct {
	Items []Admin `json:"items"`
}

type idIn struct {
	AuthIn
	ID string `path:"id"`
}

func (s *server) deleteAdmin(ctx context.Context, in *idIn) (*struct{}, error) {
	id, err := parseUUID(in.ID)
	if err != nil {
		return nil, err
	}
	n, err := s.q.DeleteAdmin(ctx, id)
	if err == nil && n == 0 {
		err = notFound("admin")
	}
	return nil, err
}

// Bootstrap makes sure an admin can authenticate: it creates or re-keys the bootstrap admin when token is set, else it
// requires an admin to exist, so the bootstrap token can be dropped from config once real admins are made.
func Bootstrap(ctx context.Context, pool gen.DBTX, token string) error {
	if token != "" {
		return EnsureAdmin(ctx, pool, "bootstrap", token)
	}
	n, err := gen.New(pool).CountAdmins(ctx)
	if err != nil {
		return fmt.Errorf("count admins: %w", err)
	}
	if n == 0 {
		return errors.New("no admins yet: set the bootstrap admin token")
	}
	return nil
}

// EnsureAdmin creates or re-keys the named admin credential from a provisioned token, for bootstrap.
func EnsureAdmin(ctx context.Context, pool gen.DBTX, name, token string) error {
	if !strings.HasPrefix(token, adminPrefix) || len(token) < 32 || len(token) > 200 {
		return fmt.Errorf("admin token must start with %s and have 32 to 200 characters", adminPrefix)
	}
	_, err := gen.New(pool).UpsertAdmin(ctx, gen.UpsertAdminParams{ID: uuid.Must(uuid.NewV7()), Name: name, TokenHash: hashSecret(token)})
	if err != nil {
		return fmt.Errorf("ensure admin %s: %w", name, err)
	}
	return nil
}

// Bucket tokens.

type mintIn struct {
	AuthIn
	Body struct {
		Group    string `json:"group"`
		Bucket   string `json:"bucket,omitempty" doc:"Empty scopes the token to the whole group"`
		Write    bool   `json:"write" required:"false" doc:"Read and write; false is read only"`
		TenantID string `json:"tenant_id" format:"uuid" doc:"Must equal the group's tenant_id"`
		// The maximum keeps the lifetime within time.Duration.
		TTLSeconds int64 `json:"ttl_seconds,omitempty" minimum:"0" maximum:"9000000000" doc:"0 means the node's default; at most ~285 years"`
	}
}

// NewToken is a freshly minted bucket token; Token is shown only here.
type NewToken struct {
	ID        string    `json:"id"`
	Token     string    `json:"token" doc:"Shown once; only its hash is stored"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *server) mintToken(ctx context.Context, in *mintIn) (*struct{ Body NewToken }, error) {
	b := in.Body
	tenant, err := parseUUID(b.TenantID)
	if err != nil {
		return nil, err
	}
	g, err := s.group(ctx, b.Group)
	if err != nil {
		return nil, err
	}
	if g.TenantID != tenant {
		return nil, forbidden("tenant_id does not match the group's")
	}
	var bucketID *uuid.UUID
	if b.Bucket != "" {
		bk, bErr := s.q.GetBucket(ctx, gen.GetBucketParams{GroupID: g.ID, Name: b.Bucket})
		if bErr != nil {
			return nil, found(bErr, "bucket")
		}
		bucketID = &bk.ID
	}
	ttl := s.defaultTTL
	if b.TTLSeconds > 0 {
		ttl = time.Duration(b.TTLSeconds) * time.Second
	}
	secret, hash, err := newSecret(tokenPrefix)
	if err != nil {
		return nil, err
	}
	t, err := s.q.InsertToken(ctx, gen.InsertTokenParams{
		ID: uuid.Must(uuid.NewV7()), TokenHash: hash, GroupID: g.ID, BucketID: bucketID, CanWrite: b.Write, ExpiresAt: time.Now().Add(ttl).UTC(),
	})
	if err != nil {
		return nil, fmt.Errorf("insert token: %w", err)
	}
	return &struct{ Body NewToken }{NewToken{ID: t.ID.String(), Token: secret, ExpiresAt: t.ExpiresAt}}, nil
}

func (s *server) revokeToken(ctx context.Context, in *idIn) (*struct{}, error) {
	id, err := parseUUID(in.ID)
	if err != nil {
		return nil, err
	}
	n, err := s.q.RevokeToken(ctx, id)
	if err == nil && n == 0 {
		err = notFound("token")
	}
	return nil, err
}

// TokenInfo is a bucket token's metadata; the secret is never returned again.
type TokenInfo struct {
	ID        string     `json:"id"`
	Bucket    string     `json:"bucket,omitempty"`
	Write     bool       `json:"write"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

func (s *server) listTokens(ctx context.Context, in *listBucketsIn) (*pageOut[TokenInfo], error) {
	g, err := s.group(ctx, in.Group)
	if err != nil {
		return nil, err
	}
	after := uuid.Nil
	if in.Cursor != "" {
		if after, err = uuid.Parse(in.Cursor); err != nil {
			return nil, invalid("invalid cursor")
		}
	}
	rows, err := s.q.ListTokens(ctx, gen.ListTokensParams{GroupID: g.ID, After: after, PageLimit: in.Limit + 1})
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	return listPage(rows, in.Limit, func(t gen.ListTokensRow) string { return t.ID.String() }, func(t gen.ListTokensRow) TokenInfo {
		return TokenInfo{ID: t.ID.String(), Bucket: ptrOr(t.BucketName, ""), Write: t.CanWrite, ExpiresAt: t.ExpiresAt, RevokedAt: t.RevokedAt, CreatedAt: t.CreatedAt}
	}), nil
}
