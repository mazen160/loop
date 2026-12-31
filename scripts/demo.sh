#!/usr/bin/env bash
# Runs the README quickstart in a throwaway home so the demo touches nothing real.
set -euo pipefail
bin=${1:-./bin/loop}
if [[ ! -x $bin ]]; then
  go build -o "$bin" ./cmd/loop
fi
home=$(mktemp -d)
trap 'rm -rf "$home"' EXIT
export HOME=$home

run() { printf '\n$ %s\n' "$*"; "$@"; }

run "$bin" once list-home
run "$bin" add hello --every "1 min" --name "Say hello" -- 'printf "%s\n" hello'
run "$bin" once hello
run "$bin" logs hello --last
run "$bin" add oops --every "1 min" -- 'echo broken >&2; exit 1'
run "$bin" once oops || true
run "$bin" logs oops --last
run "$bin" schedule enable hello
run "$bin" status hello || true
