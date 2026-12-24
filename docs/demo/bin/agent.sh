#!/usr/bin/env bash
# Stand-in for an AI CLI in the demo: prints generic output and reacts to what is typed into it.
# Installed as bin/claude, bin/codex and bin/gemini (links). The role comes from the agent's name,
# the timing from files that record.sh creates in $DEMO.
B=$'\e[1m' D=$'\e[2m' G=$'\e[32m' Y=$'\e[33m' C=$'\e[36m' R=$'\e[0m'
stty -echo 2>/dev/null
say() { printf '%s\n' "$@"; }
pause() { sleep "${1:-0.5}"; }
cue() { while [ ! -e "$DEMO/$1" ]; do sleep 0.1; done; }
# one line that keeps changing while the agent works; ends when the cue file appears
work() { # label cue
  local i=0 f='|/-\'
  while [ ! -e "$DEMO/$2" ]; do
    printf '\r%s %s %s(%ds · esc to interrupt)%s\e[K' "$Y${f:i%4:1}$R" "$1" "$D" $((i / 4)) "$R"
    i=$((i + 1)); sleep 0.25
  done
  printf '\r\e[K'
}
idle() { stty echo 2>/dev/null; while :; do printf '\n%s>%s ' "$B" "$R"; read -r _ || sleep 60; done; }
printf '\e[2J\e[H'

case "${TADE_NAME:-}" in
frontend)
  say "$C$B✳ claude$R ${D}· ~/code/webapp$R" "" "${B}> show the user list on the settings page$R" ""
  say "$G●$R Reading src/pages/Settings.tsx"; say "$G●$R Added src/components/UserList.tsx ${G}+48$R"
  work "Wiring up the data…" ask
  say "$G●$R I need the response shape. Asking the backend agent:" ""
  say "  ${C}\$ tade ask backend \"What does GET /v1/users return?\"$R"
  reply=$(tade ask backend "What does GET /v1/users return?" --timeout 60)
  say "  ${G}$reply$R" ""
  pause 0.6
  say "$G●$R Typed the response in src/api/users.ts ${G}+12$R"
  work "Building the list…" finish
  say "$G●$R Done. The settings page lists users."
  idle ;;
backend)
  say "$C$B>_ codex$R ${D}· ~/code/api$R" "" "${B}> add pagination to GET /v1/users$R" ""
  say "• Edited handlers/users.go ${G}+31$R -4"; say "• Ran go test ./handlers/..."
  stty echo 2>/dev/null
  printf '\n'
  i=0
  while :; do
    if IFS= read -r -t 0.25 line; then
      id=$(printf '%s' "$line" | sed -n 's/.*--re \([0-9]*\).*/\1/p')
      [ -n "$id" ] || continue
      printf '\r\e[K%s\n' "${C}[tade from frontend]$R What does GET /v1/users return?"
      pause 1.6
      a='{ users: [{id, name, email}], next_cursor }'
      say "• tade send frontend \"$a\""
      tade send frontend --re "$id" "$a" >/dev/null 2>&1
      say ""
    fi
    i=$((i + 1))
    printf '\r%s Working %s(%ds · esc to interrupt)%s\e[K' "$Y•$R" "$D" $((i / 4)) "$R"
  done ;;
tests)
  say "$C$B✳ claude$R ${D}· ~/code/api$R" "" "${B}> write tests for the pagination cursor$R" ""
  say "$G●$R Added handlers/users_test.go ${G}+64$R" "" "$Y$B  Bash command$R" "  go test ./handlers/ -run Pagination" ""
  stty echo 2>/dev/null
  read -r -p "Do you want to proceed? [y/n] " ans
  stty -echo 2>/dev/null
  say "" "$G●$R go test ./handlers/ -run Pagination" "  ${G}ok$R  api/handlers  0.41s" ""
  work "Adding edge cases…" never
  idle ;;
docs)
  say "$C$B✦ gemini$R ${D}· ~/code/webapp$R" "" "${B}> update the README for the new settings page$R" ""
  say "✓ README.md updated (+18 -2)" "✓ Done."
  exit 0 ;;
*)
  say "$C$B✳ claude$R ${D}· ~/code/webapp$R" "" "${D}Ready. What should I look at?$R"
  idle ;;
esac
