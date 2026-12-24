#!/bin/sh
# Builds Tade.app (native SwiftUI front-end for the tade engine). Needs Xcode or the Command Line Tools.
set -e
cd "$(dirname "$0")"
command -v tade >/dev/null 2>&1 || [ -x /usr/local/bin/tade ] || [ -x "$HOME/.local/bin/tade" ] || { echo "install the engine first: sh ../install.sh"; exit 1; }
swift build -c release
BIN="$(swift build -c release --show-bin-path)/Tade"
APP=build/Tade.app
# quit a running Tade first, otherwise the old process (whose binary is about to be deleted) keeps running
quit_tade() {
  pgrep -x Tade >/dev/null 2>&1 || { echo "no running Tade to quit"; return 0; }
  echo "quitting running Tade…"
  osascript -e 'quit app "Tade"' >/dev/null 2>&1 || true
  sleep 2
  if pgrep -x Tade >/dev/null 2>&1; then
    echo "still running after 2 s — pkill -x Tade"
    pkill -x Tade >/dev/null 2>&1 || true
    sleep 0.5
  else
    echo "Tade quit cleanly"
  fi
}
quit_tade
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$BIN" "$APP/Contents/MacOS/Tade"
cp Info.plist "$APP/Contents/Info.plist"
codesign --force --deep -s - "$APP" >/dev/null 2>&1 || true
echo "built $(pwd)/$APP  ($(du -sh "$APP" | cut -f1))"
if [ "$1" = "--install" ]; then
  rm -rf /Applications/Tade.app && cp -R "$APP" /Applications/ && echo "installed /Applications/Tade.app"
fi
[ "$1" = "--no-open" ] || open "$APP"
