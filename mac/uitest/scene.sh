#!/bin/sh
# Builds the made-up world of the Mac UI test under one directory: tade, a fake claude, its own tade home,
# tmux sockets, Claude session files and transcripts. Nothing outside the directory is read or written.
#   sh scene.sh up <dir>     create it and start its processes; writes <dir>/env
#   sh scene.sh down <dir>   stop what "up" started
set -e
repo=$(cd "$(dirname "$0")/../.." && pwd)

down() {
  [ -f "$1/env" ] || return 0
  ( . "$1/env"
    "$TADE_BIN" kill-server >/dev/null 2>&1 || true
    tmux -L tade-uitest-phone kill-server >/dev/null 2>&1 || true
    [ -f "$1/pids" ] && kill $(cat "$1/pids") 2>/dev/null || true )
}

up() {
  mkdir -p "$1"
  d=$(cd "$1" && pwd -P)
  mkdir -p "$d/bin" "$d/home" "$d/tade" "$d/sessions" "$d/projects/-made-up" "$d/tmux" "$d/work"
  for w in shop billing docs reports garden recipes photos travel bikes library; do mkdir -p "$d/work/$w"; done
  if [ -n "$TADE_PREBUILT" ]; then # a Mac without Go: a built tade and the Swift fake claude
    cp "$TADE_PREBUILT" "$d/bin/tade"
    swiftc -O -o "$d/bin/claude" "$repo/mac/uitest/inproc/fakeclaude.swift"
  else
    (cd "$repo" && go build -o "$d/bin/tade" . && go build -o "$d/bin/claude" ./mac/uitest/fakeclaude)
  fi
  : > "$d/pids"
  mkdir -p "$d/trash" # "Delete conversation" moves files here, never to the real Trash
  cat > "$d/env" <<ENV
export HOME="$d/home"
export TADE_HOME="$d/tade"
export TADE_SOCKET=tadetest-ui
export TADE_VAULT=file
export TADE_VAULT_PASS=made-up
export TADE_CLAUDE_SESSIONS="$d/sessions"
export TADE_CLAUDE_PROJECTS="$d/projects"
export TADE_TRASH="$d/trash"
export TMUX_TMPDIR="$d/tmux"
export TADE_TMUX_DIR="$d/tmux/tmux-$(id -u)"
export TADE_BIN="$d/bin/tade"
export PATH="$d/bin:$PATH"
export CLAUDE_CONFIG_DIR="$d/home/.claude"
unset TMUX
ENV
  . "$d/env"
  printf '{"agents":{"claude":{"cmd":["%s"]}}}\n' "$d/bin/claude" > "$d/tade/config.json"

  # three agents of tade; the one in "billing" asks for permission
  for a in shop-checkout:shop billing-export:billing docs-site:docs; do
    "$d/bin/tade" new claude --name "${a%:*}" --dir "$d/work/${a#*:}" >/dev/null
  done

  now=$(($(date +%s) * 1000))
  # sid <n>: a made-up session id
  sid() { printf '%08d-1111-4222-8333-444455556666' "$1"; }
  line_user() { printf '{"type":"user","message":{"role":"user","content":"%s"}}\n' "$1"; }
  line_claude() { printf '{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"%s"}],"stop_reason":"end_turn"}}\n' "$1"; }
  # talk <n> <question> <answer>
  talk() { { line_user "$2"; line_claude "$3"; } > "$d/projects/-made-up/$(sid "$1").jsonl"; }
  # session <n> <pid> <folder> <name> <entrypoint> <status> <extra json> <age in s>
  session() {
    printf '{"pid":%s,"sessionId":"%s","cwd":"%s","name":"%s","nameSource":"user","kind":"interactive","entrypoint":"%s","status":"%s","updatedAt":%s%s}\n' \
      "$2" "$(sid "$1")" "$d/work/$3" "$4" "$5" "$6" "$((now - $8 * 1000))" "$7" > "$d/sessions/$2.json"
  }
  idle() { TADE_FAKE_IDLE=1 "$d/bin/claude" </dev/null >/dev/null 2>&1 & echo $! >> "$d/pids"; last=$!; }

  # a connection: `claude remote-control` in a tmux of its own, with two conversations from the Claude app
  tmux -L tade-uitest-phone new-session -d -x 100 -y 30 -s phone -c "$d/work" \
    "TADE_FAKE_CHILDREN=2 TADE_FAKE_PIDS=$d/server.pids $d/bin/claude remote-control; exec sleep 3600"
  tmux -L tade-uitest-phone select-pane -t phone -T "✳ Claude Code"
  i=0
  while [ ! -f "$d/server.pids" ]; do sleep 0.2; i=$((i + 1)); [ $i -lt 50 ] || { echo "no fake server" >&2; exit 1; }; done
  pane=$(tmux -L tade-uitest-phone list-panes -t phone -F '#{pane_id}')
  set -- $(cat "$d/server.pids")
  talk 1 "Plan the herb beds for spring" "Three beds: basil and chives by the door, mint in its own pot."
  session 1 "$1" garden "Plan the herb beds" sdk-cli idle ",\"bridgeSessionId\":\"session_fake00000001\",\"tmux\":\"phone:@0.$pane\"" 60
  # still working: its last line is a question without an answer yet
  { line_user "整理發票匯出的欄位"; line_claude "好的，我先列出目前的欄位。"; line_user "再建議要保留哪些欄位"; } > "$d/projects/-made-up/$(sid 2).jsonl"
  session 2 "$2" recipes "整理發票匯出的欄位" sdk-cli busy ",\"bridgeSessionId\":\"session_fake00000002\",\"tmux\":\"phone:@0.$pane\"" 120

  idle; talk 3 "Sort the holiday photos by trip" "I grouped them into four trips. Want the folders created?"
  session 3 "$last" photos "Sort holiday photos" claude-desktop idle "" 180
  idle; talk 4 "Compare the two train routes" "The night train is slower but saves a hotel night."
  session 4 "$last" travel "Compare train routes" cli idle "" 240
  # ended an hour ago
  talk 5 "List the spare parts for the bike" "Two brake pads, one chain, a tube."
  session 5 99999999 bikes "Bike spare parts" cli idle "" 3600

  # two conversations a Claude project runs; titles come from the task, never from the quoted old message
  relay() { # <n> <note> <thread>
    printf '{"type":"user","projectsSession":true,"isMeta":true,"hearthRelayThreadTs":"%s","message":{"role":"user","content":[{"type":"text","text":"<relay from=\\"coordinator\\" session=\\"session_x\\"><cited author=\\"user\\" id=\\"cmsg_fakeQuoted003\\">OLD QUOTED MESSAGE do not use as title</cited><note>%s</note></relay>"}]}}\n' "$3" "$2"
  }
  wake() { printf '{"type":"user","projectsSession":true,"message":{"role":"user","content":[{"type":"text","text":"<wake reason=\\"x\\"><project id=\\"chan_fakeProject01\\" type=\\"project\\"><message from=\\"human\\" id=\\"cmsg_fakeQuoted003\\">%s</message></project></wake>"}]}}\n' "$1"; }
  idle
  { relay 6 "Check the overdue library loans. Then report back." cmsg_fakeThread001; wake "an older message"; line_claude "Looking at the loan table now."; } > "$d/projects/-made-up/$(sid 6).jsonl"
  session 6 "$last" library "app-1" sdk-cli idle ",\"bridgeSessionId\":\"session_fake00000006\"" 300
  sed 's/"nameSource":"user"/"nameSource":"derived"/' "$d/sessions/$last.json" > "$d/tmp.json" && mv "$d/tmp.json" "$d/sessions/$last.json"
  idle
  { wake "Draft the weekly newsletter"; line_claude "Here is a first draft."; } > "$d/projects/-made-up/$(sid 7).jsonl"
  session 7 "$last" docs "app-2" sdk-cli idle ",\"bridgeSessionId\":\"session_fake00000007\"" 360
  sed 's/"nameSource":"user"/"nameSource":"derived"/' "$d/sessions/$last.json" > "$d/tmp.json" && mv "$d/tmp.json" "$d/sessions/$last.json"

  # two conversations the Claude app named after this computer, and an agent in the folder one of them will join
  mkdir -p "$d/work/website"
  "$d/bin/tade" new claude --name site-notes --dir "$d/work/website" >/dev/null
  computer=$(hostname | cut -d. -f1 | tr '[:upper:]' '[:lower:]' | sed 's/[^a-z0-9][^a-z0-9]*/-/g; s/^-//; s/-$//')
  idle
  # it says which folder it belongs to, so that a closed one can be opened again (Undo)
  { printf '{"type":"user","cwd":"%s","message":{"role":"user","content":"%s"}}\n' "$d/work/website" "整理 storefront 的版面"; line_claude "Two columns, with the prices on the right."; } > "$d/projects/-made-up/$(sid 8).jsonl"
  session 8 "$last" website "$computer-refactored-valley" sdk-cli idle ",\"bridgeSessionId\":\"session_fake00000008\"" 420
  idle; talk 9 "清理舊的下載檔案" "There are forty of them."
  session 9 "$last" recipes "$computer-quiet-harbor" sdk-cli idle ",\"bridgeSessionId\":\"session_fake00000009\"" 480
}

case "$1" in
  up) up "$2" ;;
  down) down "$2" ;;
  *) echo "usage: sh scene.sh up|down <dir>" >&2; exit 2 ;;
esac
