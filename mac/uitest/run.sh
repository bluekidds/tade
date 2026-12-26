#!/bin/sh
# Clicks and types through the Mac app in a real window, against a made-up world (scene.sh), and saves a
# picture of each step. Meant for CI ("Mac UI" in ci.yml); it takes over keyboard and mouse while it runs.
#   sh mac/uitest/run.sh [picture folder]
# The terminal that runs it needs Accessibility and Screen Recording. Nothing is installed, the running
# Tade (if any) and its sessions are not touched: the app under test has its own home, socket and tade.
set -e
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-$here/out}
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d /tmp/tade-ui.XXXXXX) # short: unix socket paths are limited
trap 'sh "$here/scene.sh" down "$work/scene" || true; rm -rf "$work"' EXIT
trap 'exit 1' HUP INT TERM

echo "== build the app"
(cd "$here/.." && swift build -c release)
app="$work/Tade.app/Contents"
mkdir -p "$app/MacOS"
cp "$(cd "$here/.." && swift build -c release --show-bin-path)/Tade" "$app/MacOS/Tade"
cp "$here/../Info.plist" "$app/Info.plist"
codesign --force --deep -s - "$work/Tade.app"
swiftc -O -o "$work/drive" "$here/drive.swift"

echo "== input methods: the field's marked text"
swiftc -parse-as-library -o "$work/marked" "$here/marked.swift" "$here/../Sources/Tade/DraftField.swift"
marked=0
"$work/marked" | tee "$out/marked.txt" || true
grep -q '^marked text: PASS' "$out/marked.txt" || marked=1

echo "== scene"
sh "$here/scene.sh" up "$work/scene"
. "$work/scene/env"
"$TADE_BIN" elsewhere | tee "$out/scene.txt"

echo "== drive"
status=0
"$work/drive" "$app/MacOS/Tade" "$out" || status=$?
[ "$marked" = 0 ] || status=1
exit $status
