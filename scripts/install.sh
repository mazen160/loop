#!/bin/sh
# Install the latest Loop release and verify its SHA-256 checksum.
set -eu

repo=mazen160/loop
api=${LOOP_API_URL:-https://api.github.com/repos/$repo/releases/latest}
base=${LOOP_RELEASES_URL:-https://github.com/$repo/releases/download}
version=${LOOP_VERSION:-}

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "install.sh: unsupported OS $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo "install.sh: unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

if [ -z "$version" ]; then
  if ! command -v curl >/dev/null 2>&1; then
    echo "install.sh: curl is required" >&2; exit 1
  fi
  version=$(curl -fsSL "$api" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
  if [ -z "$version" ]; then
    echo "install.sh: could not determine the latest release; set LOOP_VERSION" >&2; exit 1
  fi
fi
case "$version" in
  v*) tag=$version ;;
  *) tag=v$version ;;
esac
ver=${tag#v}
archive="loop_${ver}_${os}_${arch}.tar.gz"

if [ -z "${LOOP_INSTALL_DIR:-}" ]; then
  if [ "$(id -u)" -eq 0 ]; then
    install_dir=/usr/local/bin
  else
    install_dir="$HOME/.local/bin"
  fi
else
  install_dir=$LOOP_INSTALL_DIR
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
curl -fsSL "$base/$tag/SHA256SUMS" -o "$tmp/SHA256SUMS"
curl -fsSL "$base/$tag/$archive" -o "$tmp/$archive"

expected=$(awk -v name="$archive" '{file=$2; sub(/^\*/, "", file); if (file == name) {print $1; exit}}' "$tmp/SHA256SUMS")
if [ -z "$expected" ]; then
  echo "install.sh: SHA256SUMS has no entry for $archive" >&2; exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "$tmp/$archive" | awk '{print $1}')
elif command -v shasum >/dev/null 2>&1; then
  actual=$(shasum -a 256 "$tmp/$archive" | awk '{print $1}')
else
  echo "install.sh: need sha256sum or shasum to verify the download" >&2; exit 1
fi
if [ "$actual" != "$expected" ]; then
  echo "install.sh: checksum mismatch for $archive" >&2; exit 1
fi

tar -xzf "$tmp/$archive" -C "$tmp" loop
mkdir -p "$install_dir"
tmp_target="$install_dir/.loop.$$"
install -m 0755 "$tmp/loop" "$tmp_target"
mv -f "$tmp_target" "$install_dir/loop"
echo "Installed loop $tag to $install_dir/loop"
case ":$PATH:" in
  *":$install_dir:"*) ;;
  *) echo "Add $install_dir to PATH to run loop." >&2 ;;
esac
