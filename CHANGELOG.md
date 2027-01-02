# Changelog

All notable changes to Loop are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and Loop uses [semantic versioning](https://semver.org/).

## [Unreleased]

## [0.1.5] - 2027-01-01

### Changed
- Maintenance release; no functional changes since 0.1.4.

## [0.1.4] - 2027-01-01

### Added
- Native Windows support (amd64 and arm64): LockFileEx locks, reparse-point-safe file opens, Windows ACL ownership checks, Job Object process trees for timeouts/interrupts, `cmd.exe`/PowerShell shell support, per-user Task Scheduler service (`LoopDaemon`), `scripts/install.ps1`, PowerShell completion, zip releases and Windows self-upgrade.
- Declarative `enabled: true|false` in job YAML as the source of truth; `loop enable`/`disable` edit the YAML in place, and the daemon picks up YAML edits on its reload scan.
- `needs:` dependency chains with cycle and unknown-job detection in `loop status` and the daemon, plus automatic runs after dependencies succeed.
- `scripts/install.sh` curl installer with SHA-256 verification against `SHA256SUMS`.
- `loop upgrade [--check] [--force]` self-update with checksum verification of the release archive.
- `loop man` command, generated `man/loop.1`, and shell completions packaged in deb, rpm and apk releases.

### Fixed
- Disabling or reloading a job now cancels retry backoff promptly using a per-worker context, while a running command still finishes.
- Pending-run recovery fails closed when the saved or current boot ID is empty, instead of treating an old PID as live.
- Catch-up runs that collide with an active run record `skipped` with `previous run still active`.
- `loop import` no longer maps `@reboot` to `on: [login]`; it is marked for manual review until a real boot trigger exists.
- Documented that retrying jobs keep their run lock during backoff.

### Removed
- The Homebrew cask from releases. Install with `go install` or a release archive for now.

## [0.1.2] - 2026-12-31

### Added
- `loop enable` and `loop disable` as shortcuts for `loop schedule enable` and `loop schedule disable`.
- `loop --version` and `loop -v`.
- "Did you mean" suggestions for mistyped commands.
- A summary line after `loop once` in a terminal, with the result, duration and where the output is kept.
- `loop ls --json`.
- Fuller help for every command, with flags and examples.
- `loop logs --run` accepts the short run ID shown in the list.

### Changed
- `loop status` explains when enabled jobs can't run because no runner is active, and `loop enable` says so too.
- `loop add -- echo hi` writes `run: echo hi` instead of quoting every word.
- `loop add` and `loop edit` explain the next step. `loop edit` prefers nano over vi when no editor is set, and says which one it opens.
- `loop enable`, `loop run` and `loop next` refuse on-demand jobs with a clear message instead of enabling nothing.
- `every:` accepts an optional leading "every", as in `every 5 minutes`.
- `loop import crontab` prints an aligned preview with a next step, and says so when there is nothing to import.
- `loop logs` shows short run IDs, says when a job hasn't run yet, and marks empty output as `(empty)`.
- `loop service status` prints a labeled list and says how to install the service.
- `loop status --json` leaves out zero timestamps for a stopped daemon.
- On-demand jobs show `-` in the STATE column instead of repeating "on demand".
- Clearer messages for duplicate job IDs and for previewing jobs that run on events.

## [0.1.1] - 2026-12-31

### Added
- Color in `status`, `ls`, `schedule list` and `logs`. It is turned off for pipes, `NO_COLOR` and `TERM=dumb`.
- Relative times in `loop status`, such as "(5m ago)" and "(in 2h)".
- A version line on the help screen.
- A CI workflow: formatting, vet, race tests, staticcheck, govulncheck and a smoke test on Linux and macOS.

### Changed
- The module path is now `github.com/mazen160/loop`, so `go install github.com/mazen160/loop/cmd/loop@latest` works.
- The README was rewritten. The full reference moved to `docs/reference.md`, and cron migration moved to `docs/migrate-from-cron.md`.
- Error messages start with a highlighted `loop:` on terminals.
- CI and releases build with the latest stable Go to pick up standard-library security fixes.

## [0.1.0]

First release.

[Unreleased]: https://github.com/mazen160/loop/compare/v0.1.5...HEAD
[0.1.5]: https://github.com/mazen160/loop/compare/v0.1.4...v0.1.5
[0.1.4]: https://github.com/mazen160/loop/compare/v0.1.3...v0.1.4
[0.1.3]: https://github.com/mazen160/loop/compare/v0.1.2...v0.1.3
[0.1.2]: https://github.com/mazen160/loop/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/mazen160/loop/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/mazen160/loop/releases/tag/v0.1.0
