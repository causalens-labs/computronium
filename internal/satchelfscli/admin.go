package satchelfscli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	sc "github.com/causalens-labs/computronium/internal/satchelfsclient"
)

func (c *cli) adminCmd() *cobra.Command {
	return parent("admin", "Manage admin credentials.",
		c.leaf("list", "List admins.", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			l, err := c.client.ListAdmins(ctx)
			if err != nil {
				return err
			}
			return c.print(l, func(w io.Writer) {
				for _, a := range deref(l.Items) {
					fmt.Fprintf(w, "%s\t%s\t%s\n", a.Id, a.Name, a.CreatedAt.Format(time.RFC3339)) //nolint:errcheck // text output
				}
			})
		}),
		c.leaf("add NAME", "Create an admin; its credential is shown once.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
			n, err := c.client.CreateAdmin(ctx, a[0])
			if err != nil {
				return err
			}
			return c.print(n, func(w io.Writer) { fmt.Fprintf(w, "%s\t%s\t%s\n", n.Id, n.Name, n.Token) }) //nolint:errcheck // text output
		}),
		c.leaf("rm ID", "Delete an admin.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
			return c.client.DeleteAdmin(ctx, a[0])
		}),
	)
}

// must panics on a programming error in flag setup.
func must(err error) {
	if err != nil {
		panic(err)
	}
}

func deref[T any](p *[]T) []T {
	if p == nil {
		return nil
	}
	return *p
}

// limits are the group flags shared by create and set; only flags the user passed are sent.
type limits struct {
	maxBytes, latest, versionBytes, fileSize int64
	maxBuckets, files, versions, depth       int32
	eviction                                 string
	allow, forbid                            []string
}

func (l *limits) bind(cmd *cobra.Command) {
	f := cmd.Flags()
	f.Int64Var(&l.maxBytes, "max-bytes", 0, "Group max bytes, versions included")
	f.Int32Var(&l.maxBuckets, "max-buckets", 0, "Group max buckets")
	f.Int64Var(&l.latest, "bucket-max-latest-bytes", 0, "Per bucket: max bytes of latest files")
	f.Int64Var(&l.versionBytes, "bucket-max-version-bytes", 0, "Per bucket: max bytes of version storage")
	f.Int32Var(&l.files, "bucket-max-files", 0, "Per bucket: max files and directories")
	f.Int64Var(&l.fileSize, "bucket-max-file-size", 0, "Per bucket: max file size in bytes")
	f.Int32Var(&l.versions, "bucket-max-versions", 0, "Per bucket: max versions per file (older ones are thinned)")
	f.Int32Var(&l.depth, "bucket-max-depth", 0, "Per bucket: max nesting depth")
	f.StringVar(&l.eviction, "eviction", "", "What gives room at a limit: refuse (default, delete nothing), prune (evict a bucket's oldest garbage versions for a write past bucket-max-version-bytes) purge (also empty least recently used buckets) or lru (instead delete least recently used files whole, for buckets of standalone files such as caches)")
	f.StringSliceVar(&l.allow, "allow", nil, "Allow name patterns, e.g. 'docs/**' (repeatable)")
	f.StringSliceVar(&l.forbid, "forbid", nil, "Forbid name patterns, e.g. '**/node_modules/**' (repeatable)")
}

// set returns v when the flag was passed, else nil.
func set[T any](cmd *cobra.Command, name string, v T) *T {
	if cmd.Flags().Changed(name) {
		return &v
	}
	return nil
}

func (l *limits) create(cmd *cobra.Command, name, tenant string) sc.CreateGroupInBody {
	var eviction *sc.CreateGroupInBodyEviction
	if cmd.Flags().Changed("eviction") {
		eviction = new(sc.CreateGroupInBodyEviction(l.eviction))
	}
	return sc.CreateGroupInBody{
		Eviction: eviction,
		Name:     name, TenantId: tenant, MaxBytes: set(cmd, "max-bytes", l.maxBytes), MaxBuckets: set(cmd, "max-buckets", l.maxBuckets),
		BucketMaxLatestBytes: set(cmd, "bucket-max-latest-bytes", l.latest), BucketMaxVersionBytes: set(cmd, "bucket-max-version-bytes", l.versionBytes),
		BucketMaxFiles: set(cmd, "bucket-max-files", l.files), BucketMaxFileSize: set(cmd, "bucket-max-file-size", l.fileSize),
		BucketMaxVersions: set(cmd, "bucket-max-versions", l.versions), BucketMaxDepth: set(cmd, "bucket-max-depth", l.depth),
		AllowPatterns: set(cmd, "allow", l.allow), ForbidPatterns: set(cmd, "forbid", l.forbid),
	}
}

func (l *limits) patch(cmd *cobra.Command) sc.PatchGroupInBody {
	g := l.create(cmd, "", "")
	var eviction *sc.PatchGroupInBodyEviction
	if g.Eviction != nil {
		eviction = new(sc.PatchGroupInBodyEviction(*g.Eviction))
	}
	return sc.PatchGroupInBody{
		Eviction: eviction,
		MaxBytes: g.MaxBytes, MaxBuckets: g.MaxBuckets, BucketMaxLatestBytes: g.BucketMaxLatestBytes, BucketMaxVersionBytes: g.BucketMaxVersionBytes,
		BucketMaxFiles: g.BucketMaxFiles, BucketMaxFileSize: g.BucketMaxFileSize, BucketMaxVersions: g.BucketMaxVersions, BucketMaxDepth: g.BucketMaxDepth,
		AllowPatterns: g.AllowPatterns, ForbidPatterns: g.ForbidPatterns,
	}
}

func groupText(w io.Writer, g sc.Group) {
	fmt.Fprintf(w, "%s\ttenant %s\tmax_bytes %d\tmax_buckets %d\n", g.Name, g.TenantId, ptr(g.MaxBytes), ptr(g.MaxBuckets)) //nolint:errcheck // text output
}

func ptr[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func (c *cli) groupCmd() *cobra.Command {
	var createLimits, setLimits limits
	var tenant string
	create := &cobra.Command{Use: "create NAME", Short: "Create a bucket group.", Args: cobra.ExactArgs(1)}
	create.RunE = func(cmd *cobra.Command, a []string) error {
		g, err := c.client.CreateGroup(cmd.Context(), createLimits.create(cmd, a[0], tenant))
		if err != nil {
			return err
		}
		return c.print(g, func(w io.Writer) { groupText(w, g) })
	}
	create.Flags().StringVar(&tenant, "tenant", "", "Tenant UUID, opaque to the node, cross-checked when minting tokens")
	must(create.MarkFlagRequired("tenant"))
	createLimits.bind(create)
	setCmd := &cobra.Command{Use: "set NAME", Short: "Change a group's limits and name rules.", Args: cobra.ExactArgs(1)}
	setCmd.RunE = func(cmd *cobra.Command, a []string) error {
		g, err := c.client.PatchGroup(cmd.Context(), a[0], setLimits.patch(cmd))
		if err != nil {
			return err
		}
		return c.print(g, func(w io.Writer) { groupText(w, g) })
	}
	setLimits.bind(setCmd)
	return parent("group", "Manage bucket groups and their limits.",
		c.leaf("list", "List groups.", cobra.NoArgs, func(ctx context.Context, _ []string) error {
			items, err := sc.All(func(p sc.Page) (*[]sc.Group, *string, error) {
				pg, err := c.client.ListGroups(ctx, p)
				return pg.Items, pg.NextCursor, err
			})
			if err != nil {
				return err
			}
			return c.print(items, func(w io.Writer) {
				for _, g := range items {
					groupText(w, g)
				}
			})
		}),
		create,
		c.leaf("get NAME", "Show a group with its limits.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
			g, err := c.client.GetGroup(ctx, a[0])
			if err != nil {
				return err
			}
			// Text output is the JSON form, since a group carries many limits.
			c.asJSON = true
			return c.print(g, nil)
		}),
		setCmd,
		c.leaf("rm NAME", "Delete an empty group.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
			return c.client.DeleteGroup(ctx, a[0])
		}),
	)
}

func (c *cli) bucketCmd() *cobra.Command {
	return parent("bucket", "Manage buckets.",
		c.leaf("list GROUP", "List a group's buckets.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
			items, err := sc.All(func(p sc.Page) (*[]sc.Bucket, *string, error) {
				pg, err := c.client.ListBuckets(ctx, a[0], p)
				return pg.Items, pg.NextCursor, err
			})
			if err != nil {
				return err
			}
			return c.print(items, func(w io.Writer) {
				for _, b := range items {
					fmt.Fprintf(w, "%s\t%s\n", b.Name, b.CreatedAt.Format(time.RFC3339)) //nolint:errcheck // text output
				}
			})
		}),
		c.leaf("create GROUP BUCKET", "Create a bucket.", cobra.ExactArgs(2), func(ctx context.Context, a []string) error {
			b, err := c.client.CreateBucket(ctx, a[0], a[1])
			if err != nil {
				return err
			}
			return c.print(b, func(w io.Writer) { fmt.Fprintln(w, b.Name) }) //nolint:errcheck // text output
		}),
		c.leaf("rm GROUP BUCKET", "Delete a bucket with its files.", cobra.ExactArgs(2), func(ctx context.Context, a []string) error {
			return c.client.DeleteBucket(ctx, a[0], a[1])
		}),
	)
}

func (c *cli) tokenCmd() *cobra.Command {
	var tenant, bucket string
	var write bool
	var ttl time.Duration
	mint := c.leaf("mint GROUP", "Mint a bucket token for a group, or one bucket with --bucket; shown once.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		in := sc.MintInBody{Group: a[0], TenantId: tenant, Bucket: nil, TtlSeconds: nil, Write: &write}
		if bucket != "" {
			in.Bucket = &bucket
		}
		if ttl > 0 {
			secs := int64(ttl / time.Second)
			in.TtlSeconds = &secs
		}
		t, err := c.client.MintToken(ctx, in)
		if err != nil {
			return err
		}
		return c.print(t, func(w io.Writer) { fmt.Fprintf(w, "%s\t%s\t%s\n", t.Id, t.ExpiresAt.Format(time.RFC3339), t.Token) }) //nolint:errcheck // text output
	})
	mint.Flags().StringVar(&tenant, "tenant", "", "Tenant UUID; must match the group's")
	must(mint.MarkFlagRequired("tenant"))
	mint.Flags().StringVar(&bucket, "bucket", "", "Scope the token to this bucket (default: the whole group)")
	mint.Flags().BoolVar(&write, "write", false, "Allow writes (default: read-only)")
	mint.Flags().DurationVar(&ttl, "ttl", 0, "Lifetime (default: the server's)")
	return parent("token", "Mint, list and revoke bucket tokens.",
		mint,
		c.leaf("list GROUP", "List a group's tokens.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
			items, err := sc.All(func(p sc.Page) (*[]sc.TokenInfo, *string, error) {
				pg, err := c.client.ListTokens(ctx, a[0], p)
				return pg.Items, pg.NextCursor, err
			})
			if err != nil {
				return err
			}
			return c.print(items, func(w io.Writer) {
				for _, t := range items {
					fmt.Fprintf(w, "%s\tbucket %s\twrite %t\texpires %s\trevoked %t\n", t.Id, ptr(t.Bucket), t.Write, t.ExpiresAt.Format(time.RFC3339), t.RevokedAt != nil) //nolint:errcheck // text output
				}
			})
		}),
		c.leaf("revoke ID", "Revoke a token.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
			return c.client.RevokeToken(ctx, a[0])
		}),
	)
}
