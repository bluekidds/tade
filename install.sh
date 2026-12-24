#!/bin/sh
# Installs tade into /usr/local/bin (or ~/.local/bin) on macOS or Linux.
#   sh install.sh                        from a checkout: uses dist/, else builds with Go, else downloads a release
#   curl -fsSL <url>/install.sh | sh     without a checkout: downloads a release
# TADE_PREFIX=<dir>      install into <dir>/bin
# TADE_VERSION=<x.y.z>   download this release instead of the newest one
# TADE_RELEASE_BASE=<u>  download from another releases URL (used by the tests)
set -e

# Everything is inside functions and main is called on the last line, so a
# download that is cut off in `curl | sh` runs nothing.

die() { echo "$*" >&2; exit 1; }

# true when a Go of version 1.24 or newer is on PATH
have_go() {
  command -v go >/dev/null 2>&1 || return 1
  v=$(cd / && GOTOOLCHAIN=local go version 2>/dev/null) || return 1
  v=${v#go version go}
  major=${v%%.*}; minor=${v#*.}; minor=${minor%%[!0-9]*}
  case "$major" in ''|*[!0-9]*) return 1 ;; esac
  [ -n "$minor" ] || return 1
  [ "$major" -gt 1 ] || { [ "$major" -eq 1 ] && [ "$minor" -ge 24 ]; }
}

mktmp() {
  tmp=$(mktemp -d "${TMPDIR:-/tmp}/tade-install.XXXXXX")
  trap 'rm -rf "$tmp"' EXIT
  trap 'exit 1' HUP INT TERM
}

# same flags as build.sh
build_from_source() {
  echo "building tade from source…"
  mktmp
  ldflags="-s -w"
  [ -z "${VERSION:-}" ] || ldflags="$ldflags -X main.version=$VERSION"
  GOTOOLCHAIN=${GOTOOLCHAIN:-go1.24.7}; export GOTOOLCHAIN
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "$tmp/tade-$os-$arch" .
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -tags tadenet -ldflags "$ldflags" -o "$tmp/tade-net-$os-$arch" .
  bin=$tmp/tade-$os-$arch
  netbin=$tmp/tade-net-$os-$arch
}

fetch() { # url file
  curl -fsSL --proto "$proto" -o "$2" "$1" || die "download failed: $1"
}

download_release() {
  command -v curl >/dev/null 2>&1 || die "curl is required to download tade"
  if command -v sha256sum >/dev/null 2>&1; then shacmd=sha256sum
  elif command -v shasum >/dev/null 2>&1; then shacmd="shasum -a 256"
  else die "sha256sum or shasum is required to verify the download"; fi
  if [ -n "${TADE_RELEASE_BASE:-}" ]; then base=${TADE_RELEASE_BASE%/}; proto="=https,http,file"
  else base=https://github.com/bluekidds/tade/releases; proto="=https"; fi
  mktmp
  ver=${TADE_VERSION:-}; ver=${ver#v}
  case "$ver" in *[!0-9A-Za-z.+-]*) die "bad TADE_VERSION: $TADE_VERSION" ;; esac
  if [ -n "$ver" ]; then
    fetch "$base/download/v$ver/SHA256SUMS" "$tmp/SHA256SUMS"
  else
    # the newest release: its SHA256SUMS names the version
    fetch "$base/latest/download/SHA256SUMS" "$tmp/SHA256SUMS"
    ver=$(sed -n "s/^[0-9a-fA-F]*[ *]*tade-\([0-9A-Za-z.+-]*\)-$os-$arch\.tar\.gz\$/\1/p" "$tmp/SHA256SUMS" | sed -n 1p)
    [ -n "$ver" ] || die "no release for $os-$arch in SHA256SUMS; nothing installed"
  fi
  asset=tade-$ver-$os-$arch.tar.gz
  want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/SHA256SUMS")
  [ -n "$want" ] || die "no checksum for $asset in SHA256SUMS; nothing installed"
  echo "downloading $asset…"
  fetch "$base/download/v$ver/$asset" "$tmp/$asset"
  got=$($shacmd "$tmp/$asset" | awk '{ print $1 }')
  [ "$got" = "$want" ] || die "checksum mismatch for $asset (expected $want, got $got); nothing installed"
  tar -C "$tmp" -xzf "$tmp/$asset" "tade-$os-$arch" "tade-net-$os-$arch" || die "cannot unpack $asset; nothing installed"
  bin=$tmp/tade-$os-$arch
  netbin=$tmp/tade-net-$os-$arch
  for f in "$bin" "$netbin"; do
    if [ ! -f "$f" ] || [ -L "$f" ]; then die "$asset does not hold the expected files; nothing installed"; fi
  done
}

main() {
  start=$(pwd)
  # a checkout only when this script runs as a file: piped, $0 is the shell
  src=
  case "$0" in
    install.sh|*/install.sh) if [ -f "$0" ]; then cd "$(dirname "$0")"; src=1; fi ;;
  esac
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) echo "unsupported CPU: $(uname -m)"; exit 1 ;; esac
  case "$os" in darwin|linux) ;; *) echo "unsupported OS: $os (macOS and Linux only)"; exit 1 ;; esac
  bin=dist/tade-$os-$arch
  netbin=dist/tade-net-$os-$arch
  if [ -n "$src" ] && { [ -f "$bin" ] || [ -f "$netbin" ]; }; then
    [ -f "$netbin" ] || { echo "$netbin not found — run: sh build.sh dist"; exit 1; }
    [ -f "$bin" ] || { echo "$bin not found — run: sh build.sh dist   (needs Go 1.24+)"; exit 1; }
  elif [ -n "$src" ] && [ -f go.mod ] && [ -f main.go ] && have_go; then
    build_from_source
  else
    download_release
  fi
  if ! command -v tmux >/dev/null; then
    if [ "$os" = darwin ]; then echo "installing tmux…"; brew install tmux </dev/null
    elif command -v apt-get >/dev/null; then echo "tmux is required:  sudo apt-get install -y tmux"; exit 1
    elif command -v dnf >/dev/null; then echo "tmux is required:  sudo dnf install -y tmux"; exit 1
    elif command -v pacman >/dev/null; then echo "tmux is required:  sudo pacman -S tmux"; exit 1
    else echo "tmux is required: install it with your package manager"; exit 1; fi
  fi
  if [ -n "${TADE_PREFIX:-}" ]; then
    case "$TADE_PREFIX" in /*) dest=$TADE_PREFIX/bin ;; *) dest=$start/$TADE_PREFIX/bin ;; esac
  else
    dest=/usr/local/bin; [ -w "$dest" ] || dest="$HOME/.local/bin"
  fi
  mkdir -p "$dest"
  install -m 755 "$bin" "$dest/tade"
  install -m 755 "$netbin" "$dest/tade-net"   # used by `tade web` / `tade bridge` (keeps the main binary small)
  [ "$os" = darwin ] && xattr -d com.apple.quarantine "$dest/tade" "$dest/tade-net" 2>/dev/null || true
  echo "installed $dest/tade"; "$dest/tade" doctor || true
  case ":$PATH:" in *":$dest:"*) ;; *) echo "add to PATH:  export PATH=\"$dest:\$PATH\"";; esac
  # a tade tmux server keeps running the binary it was started with: tell the user if it is stale
  sock="${TADE_SOCKET:-tade}"
  if tmux -L "$sock" has-session -t _ui 2>/dev/null; then
    new=$("$dest/tade" buildid 2>/dev/null || true)
    old=$(tmux -L "$sock" show-option -gv @tade_buildid 2>/dev/null || true)
    if [ "$old" != "$new" ]; then
      echo
      echo "note: tade server is still running the old version; run \`tade reload\` (preferred: restarts only the sidebar, agents keep running)"
      echo "      or \`tade kill-server && tade\` to restart everything (this stops only tade-started agents, never your own tmux sessions)"
    fi
  fi
}

main "$@"
