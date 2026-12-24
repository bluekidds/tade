#!/bin/sh
# Builds release tarballs + sha256 and fills the Homebrew formula.  sh packaging/release.sh 0.3.0
# Output: dist/release/tade-<ver>-<os>-<arch>.tar.gz, dist/release/SHA256SUMS, dist/release/tade.rb
# It only writes files under dist/release/: creating the repo release and uploading is a manual step.
set -e
cd "$(dirname "$0")/.."
ver=${1:?usage: sh packaging/release.sh <version>  (e.g. 0.3.0)}
ver=${ver#v}
VERSION="$ver" sh build.sh dist >/dev/null
out=dist/release; rm -rf "$out"; mkdir -p "$out"
sha() { if command -v sha256sum >/dev/null; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi; }
sed "s/__VERSION__/$ver/" packaging/homebrew/tade.rb > "$out/tade.rb"
: > "$out/SHA256SUMS"
for t in darwin-arm64 darwin-amd64 linux-arm64 linux-amd64; do
  tmp=$(mktemp -d); cp "dist/tade-$t" "$tmp/tade-$t"; cp "dist/tade-net-$t" "$tmp/tade-net-$t"; chmod 755 "$tmp"/tade-*
  cp LICENSE NOTICE "$tmp/"
  tar -C "$tmp" -czf "$out/tade-$ver-$t.tar.gz" "tade-$t" "tade-net-$t" LICENSE NOTICE; rm -rf "$tmp"
  s=$(sha "$out/tade-$ver-$t.tar.gz")
  echo "$s  tade-$ver-$t.tar.gz" >> "$out/SHA256SUMS"
  key=$(echo "$t" | tr 'a-z-' 'A-Z_')
  sed "s/__SHA_${key}__/$s/" "$out/tade.rb" > "$out/tade.rb.new" && mv "$out/tade.rb.new" "$out/tade.rb"
done
echo "release files in $out/ (formula: $out/tade.rb)"
