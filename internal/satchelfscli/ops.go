package satchelfscli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	sc "github.com/causalens-labs/computronium/internal/satchelfsclient"
)

func entryLine(w io.Writer, e sc.Entry) {
	kind := string(e.Type)
	if e.Deleted {
		kind = "deleted"
	}
	sha := "-"
	if e.Sha256 != nil {
		sha = *e.Sha256
	}
	fmt.Fprintf(w, "%s\t%d\tv%d\t%s\t%s\t%s\n", kind, e.Size, e.Version, sha, e.ModifiedAt.Format(time.RFC3339), e.Path) //nolint:errcheck // text output
}

// fileOp builds a command taking one GROUP/BUCKET:PATH argument.
func (c *cli) fileOp(use, short string, run func(ctx context.Context, r ref) error) *cobra.Command {
	return c.leaf(use+" GROUP/BUCKET:PATH", short, cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		r, err := parseRef(a[0], true, true)
		if err != nil {
			return err
		}
		return run(ctx, r)
	})
}

func (c *cli) putCmd() *cobra.Command {
	var ifMatch string
	var ifNone bool
	cmd := c.leaf("put GROUP/BUCKET:PATH [FILE]", "Store FILE (default or -: stdin) as a new version.", cobra.RangeArgs(1, 2), func(ctx context.Context, a []string) error {
		r, err := parseRef(a[0], true, true)
		if err != nil {
			return err
		}
		src := c.env.Stdin
		if len(a) == 2 && a[1] != "-" {
			f, openErr := os.Open(a[1])
			if openErr != nil {
				return fmt.Errorf("open %s: %w", a[1], openErr)
			}
			defer f.Close() //nolint:errcheck // read-only
			src = f
		}
		e, err := c.client.Put(ctx, r.group, r.bucket, r.path, src, sc.PutOptions{IfMatch: ifMatch, IfNoneMatch: ifNone})
		if err != nil {
			return err
		}
		return c.print(e, func(w io.Writer) { entryLine(w, e) })
	})
	cmd.Flags().StringVar(&ifMatch, "if-match", "", "Only write if the file's current sha256 is this (412 otherwise)")
	cmd.Flags().BoolVar(&ifNone, "if-none-match", false, "Only write if the file does not exist (412 otherwise)")
	cmd.MarkFlagsMutuallyExclusive("if-match", "if-none-match")
	return cmd
}

func (c *cli) getCmd() *cobra.Command {
	var outPath string
	var opts sc.GetOptions
	var version int32
	cmd := c.fileOp("get", "Write a file's bytes to stdout or -o.", func(ctx context.Context, r ref) (err error) {
		opts.Version = version
		d, err := c.client.Get(ctx, r.group, r.bucket, r.path, opts)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, d.Close()) }()
		dst := c.out
		if outPath != "" && outPath != "-" {
			f, ferr := os.Create(outPath) // #nosec G304 -- the user's own -o path.
			if ferr != nil {
				return fmt.Errorf("create %s: %w", outPath, ferr)
			}
			defer func() { err = errors.Join(err, f.Close()) }()
			dst = f
		}
		if _, err = io.Copy(dst, d); err != nil {
			return fmt.Errorf("download: %w", err)
		}
		return nil
	})
	cmd.Flags().StringVarP(&outPath, "output", "o", "", "Write to this file instead of stdout")
	cmd.Flags().Int32Var(&version, "version", 0, "Read this older version")
	cmd.Flags().Int64Var(&opts.Offset, "offset", 0, "First byte to read")
	cmd.Flags().Int64Var(&opts.Length, "length", 0, "Bytes to read (default: to the end)")
	cmd.Flags().BoolVar(&opts.NoTouch, "no-touch", false, "Do not mark the file used, e.g. for backups (lru eviction deletes least recently used files first)")
	return cmd
}

func (c *cli) lsCmd() *cobra.Command {
	var deleted bool
	cmd := c.leaf("ls GROUP/BUCKET[:DIR]", "List a directory.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		r, err := parseRef(a[0], true, false)
		if err != nil {
			return err
		}
		items, err := sc.All(func(p sc.Page) (*[]sc.Entry, *string, error) {
			pg, lerr := c.client.ListEntries(ctx, r.group, r.bucket, r.path, deleted, p)
			return pg.Items, pg.NextCursor, lerr
		})
		if err != nil {
			return err
		}
		return c.print(items, func(w io.Writer) {
			for _, e := range items {
				entryLine(w, e)
			}
		})
	})
	cmd.Flags().BoolVar(&deleted, "deleted", false, "Also list deleted files")
	return cmd
}

func (c *cli) statCmd() *cobra.Command {
	return c.fileOp("stat", "Show one entry.", func(ctx context.Context, r ref) error {
		e, err := c.client.GetEntry(ctx, r.group, r.bucket, r.path)
		if err != nil {
			return err
		}
		return c.print(e, func(w io.Writer) { entryLine(w, e) })
	})
}

func (c *cli) mkdirCmd() *cobra.Command {
	return c.fileOp("mkdir", "Create a directory.", func(ctx context.Context, r ref) error {
		e, err := c.client.MakeDir(ctx, r.group, r.bucket, r.path)
		if err != nil {
			return err
		}
		return c.print(e, func(w io.Writer) { entryLine(w, e) })
	})
}

func (c *cli) rmCmd() *cobra.Command {
	return c.fileOp("rm", "Delete a file (restorable) or an empty directory.", func(ctx context.Context, r ref) error {
		return c.client.DeleteEntry(ctx, r.group, r.bucket, r.path)
	})
}

// move builds mv and cp: both take two paths in one bucket.
func (c *cli) move(use, short string, run func(ctx context.Context, r ref, to string) (sc.Entry, error)) *cobra.Command {
	return c.leaf(use+" GROUP/BUCKET:FROM GROUP/BUCKET:TO", short, cobra.ExactArgs(2), func(ctx context.Context, a []string) error {
		from, err := parseRef(a[0], true, true)
		if err != nil {
			return err
		}
		to, err := parseRef(a[1], true, true)
		if err != nil {
			return err
		}
		if from.group != to.group || from.bucket != to.bucket {
			return errors.New("both paths must be in the same bucket")
		}
		e, err := run(ctx, from, to.path)
		if err != nil {
			return err
		}
		return c.print(e, func(w io.Writer) { entryLine(w, e) })
	})
}

func (c *cli) mvCmd() *cobra.Command {
	var overwrite bool
	cmd := c.move("mv", "Rename a file or directory, keeping its history.", func(ctx context.Context, r ref, to string) (sc.Entry, error) {
		return c.client.Rename(ctx, r.group, r.bucket, r.path, to, overwrite)
	})
	cmd.Flags().BoolVarP(&overwrite, "overwrite", "f", false, "Replace an existing file at the destination, dropping its history")
	return cmd
}

func (c *cli) cpCmd() *cobra.Command {
	return c.move("cp", "Copy a file as a new version at the destination.", func(ctx context.Context, r ref, to string) (sc.Entry, error) {
		return c.client.Copy(ctx, r.group, r.bucket, r.path, to)
	})
}

func (c *cli) versionsCmd() *cobra.Command {
	return c.fileOp("versions", "List a file's versions, newest first.", func(ctx context.Context, r ref) error {
		items, err := sc.All(func(p sc.Page) (*[]sc.VersionInfo, *string, error) {
			pg, err := c.client.ListVersions(ctx, r.group, r.bucket, r.path, p)
			return pg.Items, pg.NextCursor, err
		})
		if err != nil {
			return err
		}
		return c.print(items, func(w io.Writer) {
			for _, v := range items {
				sha := "-"
				if v.Sha256 != nil {
					sha = *v.Sha256
				}
				fmt.Fprintf(w, "v%d\t%d\t%s\t%s\n", v.Version, v.Size, sha, v.CreatedAt.Format(time.RFC3339)) //nolint:errcheck // text output
			}
		})
	})
}

func (c *cli) restoreCmd() *cobra.Command {
	var version int32
	cmd := c.fileOp("restore", "Make an old or deleted version the latest again.", func(ctx context.Context, r ref) error {
		e, err := c.client.Restore(ctx, r.group, r.bucket, r.path, version)
		if err != nil {
			return err
		}
		return c.print(e, func(w io.Writer) { entryLine(w, e) })
	})
	cmd.Flags().Int32Var(&version, "version", 0, "Version to restore (default: the newest with bytes)")
	return cmd
}

func (c *cli) pruneCmd() *cobra.Command {
	var keep int32
	var older string
	cmd := c.leaf("prune GROUP/BUCKET[:PATH]", "Thin or drop versions of one file, or of the whole bucket; a file's latest version is never dropped, but --older-than also removes files deleted before it.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		r, err := parseRef(a[0], true, false)
		if err != nil {
			return err
		}
		var in sc.PruneInBody
		if r.path != "" {
			in.Path = &r.path
		}
		if keep > 0 {
			in.KeepLatest = &keep
		}
		if older != "" {
			t, perr := time.Parse(time.RFC3339, older)
			if perr != nil {
				return fmt.Errorf("--older-than: %w", perr)
			}
			in.OlderThan = &t
		}
		res, err := c.client.Prune(ctx, r.group, r.bucket, in)
		if err != nil {
			return err
		}
		return c.print(res, func(w io.Writer) {
			fmt.Fprintf(w, "dropped %d versions, freed %d bytes\n", res.VersionsDropped, res.BytesFreed) //nolint:errcheck // text output
		})
	})
	cmd.Flags().Int32Var(&keep, "keep-latest", 0, "Keep this many versions per file, thinned to log-spaced ages")
	cmd.Flags().StringVar(&older, "older-than", "", "Drop versions created before this RFC 3339 time, never a latest; removes files deleted before it")
	return cmd
}

func (c *cli) purgeCmd() *cobra.Command {
	return c.leaf("purge GROUP/BUCKET[:PATH]", "Remove a file, directory or the whole bucket content with all versions.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		r, err := parseRef(a[0], true, false)
		if err != nil {
			return err
		}
		return c.client.Purge(ctx, r.group, r.bucket, r.path)
	})
}

func (c *cli) touchCmd() *cobra.Command {
	return c.leaf("touch GROUP/BUCKET", "Mark a bucket as just used, so purge eviction empties it last.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		r, err := parseRef(a[0], true, false)
		if err != nil {
			return err
		}
		return c.client.Touch(ctx, r.group, r.bucket)
	})
}

func (c *cli) usageCmd() *cobra.Command {
	return c.leaf("usage GROUP[/BUCKET]", "Show bytes and counts for a group or a bucket.", cobra.ExactArgs(1), func(ctx context.Context, a []string) error {
		r, err := parseRef(a[0], false, false)
		if err != nil {
			return err
		}
		if r.bucket == "" {
			u, gerr := c.client.GetGroupUsage(ctx, r.group)
			if gerr != nil {
				return gerr
			}
			return c.print(u, func(w io.Writer) { fmt.Fprintf(w, "bytes %d\nbuckets %d\n", u.Bytes, u.Buckets) }) //nolint:errcheck // text output
		}
		u, err := c.client.GetBucketUsage(ctx, r.group, r.bucket)
		if err != nil {
			return err
		}
		return c.print(u, func(w io.Writer) {
			fmt.Fprintf(w, "latest_bytes %d\nversion_bytes %d\nfiles %d\n", u.LatestBytes, u.VersionBytes, u.Files) //nolint:errcheck // text output
		})
	})
}
