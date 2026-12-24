#!/bin/sh
# tade build helper.   sh build.sh          → ./tade for this machine
#                      sh build.sh dist     → dist/tade-{darwin,linux}-{arm64,amd64} + tade-net-… (static, stripped)
# VERSION=x.y.z stamps that version into the binaries. GOTOOLCHAIN overrides the pinned toolchain
# (a newer Go makes binaries about 0.5 MB bigger and breaks a memory test).
set -e
cd "$(dirname "$0")"
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.24.7}"
ldflags="-s -w"
[ -z "${VERSION:-}" ] || ldflags="$ldflags -X main.version=$VERSION"
case "${1:-local}" in
  local) go build -trimpath -ldflags "$ldflags" -o tade .
         go build -trimpath -tags tadenet -ldflags "$ldflags" -o tade-net . ;;
  dist)
    mkdir -p dist
    for t in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
      os=${t%/*}; arch=${t#*/}
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "dist/tade-$os-$arch" .
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -tags tadenet -ldflags "$ldflags" -o "dist/tade-net-$os-$arch" .
      echo "dist/tade-$os-$arch  $(wc -c < "dist/tade-$os-$arch") bytes   tade-net-$os-$arch  $(wc -c < "dist/tade-net-$os-$arch") bytes"
    done ;;
  *) echo "usage: sh build.sh [local|dist]" >&2; exit 2 ;;
esac
