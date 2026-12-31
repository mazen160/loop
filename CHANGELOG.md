# Changelog

All notable changes to Loop are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and Loop uses [semantic versioning](https://semver.org/).

## [Unreleased]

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

[Unreleased]: https://github.com/mazen160/loop/compare/v0.1.1...HEAD
[0.1.1]: https://github.com/mazen160/loop/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/mazen160/loop/releases/tag/v0.1.0
