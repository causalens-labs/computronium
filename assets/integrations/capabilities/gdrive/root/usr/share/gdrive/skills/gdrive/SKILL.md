---
name: gdrive
description: Read, and when allowed write, one Google Drive folder with rclone through a gdrive_* compc secret (a GCP service account shared on that folder). Load when a task names a Drive folder, a gdrive_* secret, or Google Docs/Sheets to fetch. Setting up a new folder: the google_drive integration template.
---

# gdrive

A connection is one Computronium secret, `gdrive_<name>`, scoped to one folder. rclone reads all of it from env:

| Key | Value |
|---|---|
| `RCLONE_DRIVE_SERVICE_ACCOUNT_CREDENTIALS` | the service account's JSON key |
| `RCLONE_DRIVE_ROOT_FOLDER_ID` | the folder: `:drive:` is its root, paths are relative to it |
| `RCLONE_DRIVE_SCOPE` | `drive.readonly`, or `drive` for a writable connection |

## 1. Check access first

```sh
compc secrets list                    # pick the gdrive_* bundle the task names
gdrive-check gdrive_finance           # keys set, service account email, folder link, then OK / EMPTY / FAIL + what to do
```

OK: go on. EMPTY or FAIL: stop and report its lines (they hold no secret) to whoever asked; you cannot fix sharing,
keys or the GCP project from here. A 404 from Computronium means the secret does not exist or is not granted to you: say
which secret you need.

## 2. Use it

Always through `compc secrets exec SECRET -- rclone ...`: the key stays in that process's env.

```sh
S=gdrive_finance X="--drive-export-formats md,xlsx,pdf"   # put $X on every command
compc secrets exec $S -- rclone lsf -R --max-depth 2 $X :drive:          # tree
compc secrets exec $S -- rclone lsjson -R $X :drive: > ~/work/tree.json  # + IDs, mime types, sizes, times
compc secrets exec $S -- rclone cat $X ":drive:Reports/Q3 plan.md"       # a Google Doc, as Markdown
compc secrets exec $S -- rclone copy $X :drive:Reports ~/work/drive      # then read the local files
compc secrets exec $S -- rclone copy ~/work/out ":drive:From agent"      # writable connections only
```

- Native Docs/Sheets/Slides (`Size` -1) have no bytes: rclone exports them as the first of `--drive-export-formats`
  that fits and names them after it, so with `$X` the Doc `X.docx` is `X.md`, read directly; never unzip a `.docx`.
  Sheets: `xlsx` keeps every sheet (`csv` only the first). Keep `$X` the same on `lsf` and `cat`/`copy`.
- Don't hide stderr (`2>/dev/null`): `Failed to cat: directory not found` (exit 3) means the name did not match.
- Narrow big folders: `--max-depth`, `--include "*.pdf"`, `--max-age 7d`. Drive allows a few files per second.
- Names may repeat in Drive (`NOTICE: Duplicate object found`): tell copies apart by `ID` in `lsjson`.
- Never `secrets get`/`secrets env` the key, print it, write it to a file or pass `--drive-scope`/`--drive-root-folder-id`.

## Errors

| rclone says | Meaning |
|---|---|
| `403 ... insufficient authentication scopes`, `insufficientFilePermissions` | read-only connection or Viewer share: do not retry |
| `403 storageQuotaExceeded` on upload | folder is in a My Drive; service accounts own no files there, uploads need a shared drive (the google_drive integration template) |
| `403 ... cannotDownloadFile` on one file while listing works | its owner blocked downloads for viewers: report the file |
| `403 ... rateLimitExceeded` | throttled: rclone retries; add `--tpslimit 2` |
| `directory not found` | path under the folder is wrong: `lsf` its parent |
| anything else, or auth errors | run `gdrive-check SECRET` for the cause |
