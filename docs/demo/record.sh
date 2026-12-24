#!/usr/bin/env bash
# Records docs/demo.gif and docs/sidebar.png from the real tade UI with stand-in agents (bin/).
# Needs bash, tmux, Go, Node with Playwright + Chromium, ffmpeg.   sh docs/demo/record.sh
[ -n "${BASH_VERSION:-}" ] || exec bash "$0" "$@"
set -eu
here=$(cd "$(dirname "$0")" && pwd); repo=$(cd "$here/../.." && pwd)
work=$(mktemp -d /tmp/tade-demo.XXXXXX)
COLS=100 ROWS=26
(cd "$repo" && GOTOOLCHAIN=${GOTOOLCHAIN:-go1.24.7} go build -trimpath -ldflags "-s -w" -o "$work/bin/tade" .)
mkdir -p "$work/home/code/webapp" "$work/home/code/api" "$work/cue" "$work/frames" "$work/tmux"
# nothing of the recording machine reaches the demo: empty environment, own HOME, own tmux socket folder
clean=(env -i HOME="$work/home" PATH="$here/bin:$work/bin:/usr/local/bin:/usr/bin:/bin" SHELL=/bin/sh
  TERM=xterm-256color LANG=C.UTF-8 LC_ALL=C.UTF-8 TMUX_TMPDIR="$work/tmux"
  TADE_SOCKET=tadedemo TADE_HOME="$work/home/.tade" DEMO="$work/cue")
tm() { "${clean[@]}" tmux -L tadedemo "$@"; }
outer() { "${clean[@]}" tmux -L demoouter -f /dev/null "$@"; }
cleanup() { outer kill-server 2>/dev/null || true; tm kill-server 2>/dev/null || true; rm -rf "$work"; }
trap cleanup EXIT

mkdir -p "$work/home/.tade"; echo '{"sidebar_width": 40}' > "$work/home/.tade/config.json" # wide enough that no row is cut
cd "$work/home"
"${clean[@]}" tade up >/dev/null
for a in "claude frontend webapp" "codex backend api" "claude tests api" "gemini docs webapp" "claude review webapp"; do
  set -- $a
  "${clean[@]}" tade new "$1" --name "$2" --dir "$work/home/code/$3" >/dev/null
done
"${clean[@]}" tade show frontend >/dev/null
outer new-session -d -s o -x $COLS -y $ROWS "env -u TMUX tmux -L tadedemo attach -t _ui"
sleep 4

# one frame every 0.2 s, named by its time in ms
( start=$(date +%s%3N); while [ ! -e "$work/stop" ]; do
    outer capture-pane -p -e -N -t o > "$work/frames/$(printf %07d $(($(date +%s%3N) - start))).ans"; sleep 0.18; done ) &
rec=$!
key() { outer send-keys -t o "$@"; }
sleep 2.5; : > "$work/cue/ask"   # frontend asks backend
sleep 5.5; key M-s               # back to the sidebar
sleep 1.2; key a                 # jump to the agent that needs you
sleep 2.0; key Enter             # go into it
sleep 1.2; key y
sleep 0.5; key Enter             # answer the question
sleep 2.2; : > "$work/cue/finish"; key M-s
sleep 2.0; : > "$work/stop"; wait $rec

NODE_PATH=${NODE_PATH:-$(npm root -g)} node "$here/render.js" "$work/frames" "$work/png" $COLS $ROWS "$repo/docs/sidebar.png"
ffmpeg -v error -y -f concat -safe 0 -i "$work/png/list.txt" -filter_complex \
  "split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle" \
  -fps_mode vfr -loop 0 "$repo/docs/demo.gif"
[ -z "${KEEP_FRAMES:-}" ] || cp -R "$work" "$KEEP_FRAMES" # for looking at single frames
ls -l "$repo/docs/demo.gif" "$repo/docs/sidebar.png"
