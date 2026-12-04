package satchelfscli

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/causalens-labs/computronium/internal/satchelfsmount"
)

const mountHelp = `Mounts one bucket at MOUNTPOINT (an existing directory) until interrupted or unmounted.
Reads fetch on open into WORK/latest/<path>, refetching only when the hash changed. Writes go to an edit in WORK/tmp,
which a close renames into latest/ and uploads as one new version, conditional on the hash the file was opened at;
an upload that hits a storage blip is tried again for a few seconds, and one that still fails fails the close and keeps the copy.
Remounting with the same --work-dir uploads closed edits left pending by a crash, in the background; one the node
refuses (it changed meanwhile) is moved to WORK/failed/<path>. A work dir serves one mount and one bucket at a time.
Forbidden names and depth give EACCES, size and byte limits EDQUOT, count limits ENOSPC, an expired token EACCES (remount with a new one).
Files appear as 0600 and directories as 0700, owned by --uid/--gid (default the mounting user); chmod and chown are ignored.
Use --allow-other so other users can reach the mount, and --uid/--gid to make one of them its owner.
--presync (needs --work-dir) copies the whole bucket into WORK/latest in the background, then follows the node's change feed
every 15 minutes, so opens of unchanged files need no download; it yields to the mount's own requests and never replaces a pending edit.
--sync is --presync that keeps reading while the node is unreachable: lookups, listings and opens are served from WORK,
a file with no local copy fails with EIO, and writes, creates, renames and removals fail with EROFS until a probe every 10s reaches the node.
--read-only mounts read-only: opening for write, create, mkdir, rename, unlink and truncate fail with EROFS.
Failures that reach the tool as a bare errno are logged to stderr with the path and the server's error (redirect it to keep a log).
Hard links, symlinks, special files, xattrs and locks are unsupported.`

type mountFlags struct {
	workDir    string
	debounce   time.Duration
	onUpload   string
	allowOther bool
	readOnly   bool
	presync    bool
	sync       bool
	logLevel   string
	uid, gid   uint32
}

func (c *cli) mountCmd() *cobra.Command {
	var f mountFlags
	cmd := c.leaf("mount GROUP/BUCKET MOUNTPOINT", "Mount a bucket as a directory (FUSE).", cobra.ExactArgs(2), func(ctx context.Context, args []string) error {
		r, err := parseRef(args[0], true, false)
		if err != nil {
			return err
		}
		var level slog.Level
		if err := level.UnmarshalText([]byte(f.logLevel)); err != nil {
			return fmt.Errorf("--log-level: %w", err)
		}
		logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{AddSource: false, Level: level, ReplaceAttr: nil}))
		return satchelfsmount.Run(ctx, satchelfsmount.Config{
			Client: c.client, Group: r.group, Bucket: r.bucket, Dir: args[1], WorkDir: f.workDir, Debounce: f.debounce,
			OnUpload: f.onUpload, AllowOther: f.allowOther, UID: f.uid, GID: f.gid, ReadOnly: f.readOnly, Presync: f.presync,
			PresyncInterval: 0, Sync: f.sync, ProbeInterval: 0, Logger: logger,
		})
	})
	cmd.Long = cmd.Short + "\n\n" + mountHelp + "\n\nServer: --server, else $SATCHELFS_URL. Token (bucket token or admin credential) only from $SATCHELFS_TOKEN."
	cmd.Flags().StringVar(&f.workDir, "work-dir", "", "Directory for state.db, latest/ and tmp/, kept across mounts (default: a temp dir removed on clean unmount)")
	cmd.Flags().DurationVar(&f.debounce, "debounce", 0, "Quiet period after a close before uploading, so a burst of saves is one version (0: upload on close)")
	cmd.Flags().StringVar(&f.onUpload, "on-upload", "", "Command run via sh -c after each upload, with $SATCHELFS_KEY, $SATCHELFS_VERSION and $SATCHELFS_HASH")
	cmd.Flags().BoolVar(&f.allowOther, "allow-other", false, "Let other users access the mount (root, or user_allow_other in /etc/fuse.conf)")
	cmd.Flags().Uint32Var(&f.uid, "uid", 0, "Owner uid every entry shows (0: the mounting user's, with --gid 0)")
	cmd.Flags().Uint32Var(&f.gid, "gid", 0, "Owner gid every entry shows (0: the mounting user's, with --uid 0)")
	cmd.Flags().BoolVar(&f.readOnly, "read-only", false, "Mount read-only, so every write fails with EROFS at once")
	cmd.Flags().BoolVar(&f.presync, "presync", false, "Keep a full copy of the bucket in WORK/latest, updated from the change feed every 15 minutes (needs --work-dir)")
	cmd.Flags().BoolVar(&f.sync, "sync", false, "--presync, and serve reads from WORK while the node is unreachable, with writes failing EROFS (needs --work-dir)")
	cmd.Flags().StringVar(&f.logLevel, "log-level", "warn", "Log level on stderr: debug, info, warn or error. Warn logs every failed operation with its full error")
	return cmd
}
