# Contributing to Loop

Thanks for helping. Bug reports, fixes, docs and new examples are all welcome.

## Before you start

- **Bugs:** open an issue with your OS, `loop version` output, the job file (with secrets removed) and what `loop status` and `loop logs <job> --last` show.
- **Features:** open an issue first so we can agree on the shape before you write code. Loop stays small on purpose.
- **Security issues:** don't open an issue. See [SECURITY.md](SECURITY.md).

## Develop

You need Go 1.26 or later.

```sh
go build -o bin/loop ./cmd/loop   # build
go test -race ./...               # test
go vet ./...                      # vet
gofmt -l .                        # should print nothing
bash scripts/demo.sh              # run the quickstart in a throwaway home
```

Tests never touch your real `~/.loop`. If you change the help screen, refresh its golden file with `go test ./internal/loop -run TestHelpGolden -update` and review the diff.

## Conventions

- Keep the dependency list short. The standard library comes first.
- Output must stay readable when piped. Color goes through the `style` helper in `internal/loop/style.go`, which turns itself off for pipes, `NO_COLOR` and `TERM=dumb`.
- Error messages start with `loop:` and say what to do next.
- A user-visible change updates the README or `docs/` and gets a line in `CHANGELOG.md`.
- New example jobs go in `examples/`, load as-is, store no secrets, and are listed in `examples/README.md`.

## Pull requests

Keep each PR to one change, explain why it's needed, and make sure CI passes. Small PRs get reviewed faster.

## Releases

Maintainers push a `vX.Y.Z` tag. The release workflow runs GoReleaser, which publishes macOS and Linux archives for amd64 and arm64, `SHA256SUMS`, and the Homebrew cask in `mazen160/homebrew-tap` (it needs the `HOMEBREW_TAP_GITHUB_TOKEN` secret). To try a release locally, run `goreleaser release --snapshot --clean`.
