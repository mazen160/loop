#!/usr/bin/env bash
# Regenerate the man page and shell completions packaged with releases.
set -euo pipefail
bin=${1:-./bin/loop}
if [[ ! -x $bin ]]; then
  go build -o "$bin" ./cmd/loop
fi
mkdir -p man completions
"$bin" man > man/loop.1
"$bin" completion bash > completions/loop.bash
"$bin" completion zsh > completions/_loop
"$bin" completion fish > completions/loop.fish
"$bin" completion powershell > completions/loop.ps1
