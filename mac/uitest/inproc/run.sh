#!/bin/sh
# run.sh without permissions: the app is built with the driver of mac/Sources/Tade/UITestDriver.swift inside and
# drives itself (also on a Mac with a locked screen, and without Go).
#   sh mac/uitest/inproc/run.sh <work folder, short> [built tade]
# Pictures and log end up in <work folder>/out, the build in <work folder>/build.
set -e
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$1"
work=$(cd "$1" && pwd -P)
export TADE_PREBUILT=${2:-$TADE_PREBUILT}
rm -rf "$work/out" "$work/scene"
mkdir -p "$work/out"
suite=
cleanup() {
  [ -n "${app:-}" ] && kill "$app" 2>/dev/null || true
  box sh "$here/../scene.sh" down "$work/scene" || true
  [ -n "$suite" ] && defaults delete "$suite" >/dev/null 2>&1 || true
}
# The engine lists the AI sessions of every tmux server of this user. The made-up world must not see (or show in a
# picture) the real ones, so it runs in a sandbox that can not reach their sockets. The same sandbox refuses the
# sound services, so that nothing the test app does can be heard.
real=/private/tmp/tmux-$(id -u)
trash=$HOME/.Trash # the real one (the scene has its own HOME and TADE_TRASH): nothing may be written there
box() {
  sandbox-exec -p "(version 1)(allow default)(allow process-exec (with no-sandbox) (literal \"/bin/ps\"))(deny file-read* file-write* (subpath \"$real\"))(deny file-write* (subpath \"$trash\"))(deny network-outbound (remote unix-socket (subpath \"$real\")))(deny mach-lookup (global-name \"com.apple.audio.SystemSoundServer-OSX\") (global-name \"com.apple.audio.coreaudiod\") (global-name \"com.apple.audio.audiohald\"))" "$@"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

pkg="--package-path $here/../.. --scratch-path $work/build --cache-path $work/cache -c release -Xswiftc -DUITEST"
swift build $pkg
bin=$(swift build $pkg --show-bin-path)/Tade

box sh "$here/../scene.sh" up "$work/scene"
. "$work/scene/env"
box "$TADE_BIN" elsewhere > "$work/out/scene.txt"
box "$TADE_BIN" agents > "$work/out/agents.txt"
# a suite of the test instance (AppDefaults): no system notifications from a test
suite=dev.tade.instance.$(printf '%s' "$TADE_HOME|$TADE_SOCKET" | LC_ALL=C sed 's/[^A-Za-z0-9]/-/g')
defaults write "$suite" notify -bool false

# only the made-up agents may be listed, or no picture is taken
if box "$TADE_BIN" agents --json | grep -o '"dir": *"[^"]*"' | grep -qv "$work/"; then
  echo "agents from outside the made-up world are listed" >&2
  exit 1
fi
export TADE_UITEST="$work/out" TADE_DEBUG_OPEN=none
box "$bin" > "$work/out/app.log" 2>&1 &
app=$!
n=0
while kill -0 "$app" 2>/dev/null; do
  sleep 2
  n=$((n + 2))
  [ $n -lt 600 ] || { echo "timed out" >&2; kill "$app"; break; }
done
status=0
wait "$app" || status=$?
app=
cat "$work/out/log.txt" 2>/dev/null | sed -n '/== result/,$p'
exit $status
