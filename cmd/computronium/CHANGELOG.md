# computronium changelog

## 2026.12.08

### Added

- `compose.yaml` for production: runs the installed package in stock images, with per-service secrets and `/dev/kvm`
  instead of a privileged container; `install.sh --no-start` installs without starting.
- Production installation docs, with the sandbox service running on the host under systemd.
- Every runtime dir carries the compc CLI and skill downloads, built once per install.
- Slugs may contain dashes.

### Changed

- Database migrations: compc 00011–00017 and harness 003 run on start.
- Platform worker defaults come only from the deployed runtime dir's `defaults` and are held in memory; workers
  inherit the platform's default SOP files.

### Fixed

- Fails fast with a hint when a port it needs is taken, and rechecks the address compc picked.
- Says how to start it again after it stops.

## 2026.12.07

### Added

- Initial release.
