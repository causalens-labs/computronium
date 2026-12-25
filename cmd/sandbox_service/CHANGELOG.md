# sandbox_service changelog

## 2026.12.25

### Changed

- Image builds start from a local smolvm pack of their base image, refreshed after a week and kept in use while the
  registry fails or rate-limits.
- A queued command reports why it waits, and the log says when it starts and stops waiting.

### Fixed

- Builds that start together no longer fail with "changed while it was being verified".

## 2026.12.22

### Added

- VMs keep one ID across runs, and report their boot time and run counts.

### Changed

- Migrations 00003 and 00004 run on start.
- A stop drains running commands first: VMs outlive the stop signal, so runs save their session. A service manager must
  signal only the main process and allow about 4 minutes (`KillMode=mixed`, `TimeoutStopSec=4min`).
- Unpacked images are freed with `smolvm pack prune --artifact`.

## 2026.12.17

### Changed

- `POST /api/sandboxes/{id}/stop` stops a standby sandbox; a stopping kept VM reports as stopping, not idle.

## 2026.12.16

### Changed

- Base image layers are cached by digest; a cached image is used for 7 days without the registry, then refreshed and
  pruned.

## 2026.12.15

### Changed

- No user-visible changes; released with Computronium 2026.12.15.

## 2026.12.14

### Changed

- No user-visible changes; released with Computronium 2026.12.14.

## 2026.12.12

### Changed

- Applied migrations are logged at start.

## 2026.12.10

### Changed

- No user-visible changes; released with Computronium 2026.12.10.

## 2026.12.09

### Added

- A kept VM that differs only in its escalation (extra egress hosts and credentials until a time) is rebound in place,
  keeping its disk; access ends with the window.

### Changed

- Migration 00002 (sandbox escalation) runs on start.

## 2026.12.08

### Changed

- No user-visible changes; released with Computronium 2026.12.08.

## 2026.12.07

### Added

- Initial release.
