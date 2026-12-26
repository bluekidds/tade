#!/bin/bash
# Binary sizes, memory and idle CPU of tade with 0, 5, 20 and 50 stand-in agents. Linux only (reads /proc).
#   bash docs/bench/memory.sh          takes a few minutes
# Everything runs in a temp dir with its own HOME, TADE_HOME, TMUX_TMPDIR and tmux socket; no other tmux
# server is touched. The agents are idle shell scripts named "claude", not real AI CLIs.
set -eu
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.24.7}"
repo=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
client=
sock=tadebench$$
cleanup() {
  TMUX_TMPDIR=$tmp/tmux tmux -L "$sock" kill-server 2>/dev/null || true
  [ -z "$client" ] || { kill "$client" 2>/dev/null; wait "$client" 2>/dev/null; } || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

echo "== binary sizes (bytes)"
for t in darwin/arm64 linux/amd64; do
  os=${t%/*}; arch=${t#*/}
  (cd "$repo" && CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "$tmp/tade-$os-$arch" . &&
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -tags tadenet -ldflags "-s -w" -o "$tmp/tade-net-$os-$arch" .)
  echo "$t  tade $(wc -c < "$tmp/tade-$os-$arch")  tade-net $(wc -c < "$tmp/tade-net-$os-$arch")"
done
case $(uname -m) in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; *) echo "unsupported CPU" >&2; exit 1 ;; esac
bin=$tmp/tade-linux-$arch
[ -x "$bin" ] || (cd "$repo" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$bin" .)

mkdir -p "$tmp/bin" "$tmp/home" "$tmp/th" "$tmp/tmux" "$tmp/work"
mkfifo "$tmp/keys"
exec 3<>"$tmp/keys" # the client's keyboard: stays open, nothing is typed
printf '#!/bin/sh\necho ready\nwhile read -r x; do :; done\n' > "$tmp/bin/claude"
chmod +x "$tmp/bin/claude"
export HOME="$tmp/home" TADE_HOME="$tmp/th" TADE_SOCKET="$sock" TMUX_TMPDIR="$tmp/tmux" TADE_BIN="$bin"
export PATH="$tmp/bin:$PATH" TERM=xterm-256color LANG=C.UTF-8
unset TMUX

t() { tmux -L "$sock" "$@"; }
rss() { awk '/^VmRSS:/{print $2}' "/proc/$1/status"; }
pss() { awk '/^Pss:/{print $2}' "/proc/$1/smaps_rollup"; }
# CPU ticks of a process including the children it has reaped (the sidebar runs tmux commands)
ticks() { sed 's/.*) //' "/proc/$1/stat" | awk '{print $12+$13+$14+$15}'; }
# median (min-max) of three numbers
med() { printf '%s\n' "$@" | sort -g | awk '{v[NR]=$1} END{printf "%s (%s-%s)", v[2], v[1], v[3]}'; }

hz=$(getconf CLK_TCK)
echo "== memory in KB, median (min-max) of 3 fresh servers"
echo "N | sidebar RSS | sidebar Pss | tmux server RSS | tmux server Pss | control clients | their RSS (summed) | their Pss | total Pss | wrappers left"
for n in 0 5 20 50; do
  a=() b=() c=() d=() w=() e=() f=() g=() total=() cpu=() cs=() ct=() cc=()
  for run in 1 2 3; do
    (cd "$tmp/work" && "$bin" new claude --name a1 >/dev/null) && first=1 || first=0
    [ "$first" = 1 ] || { echo "could not start tade" >&2; exit 1; }
    # "new" boots the server; for N=0 that first agent is removed again
    if [ "$n" = 0 ]; then "$bin" kill a1 >/dev/null; fi
    i=2
    while [ "$i" -le "$n" ]; do (cd "$tmp/work" && "$bin" new claude --name "a$i" >/dev/null); i=$((i+1)); done
    # an attached 200x50 client, so that the sidebar is drawn as in use
    script -qfc "stty cols 200 rows 50; exec tmux -L $sock attach -t _ui" /dev/null <&3 >/dev/null 2>&1 &
    client=$!
    sleep 10
    # the sidebar's own control-mode clients are not the person
    [ "$(t list-clients -F '#{client_control_mode}' | grep -c '^0')" -ge 1 ] || { echo "client did not attach" >&2; exit 1; }
    ctl=$(t list-clients -F '#{client_control_mode} #{client_pid}' | awk '$1==1{print $2}')
    agents=0 wrap=0
    # the sidebar's watch session shows the agents' windows a second time, and has a pane without a process
    for p in $(t list-panes -a -F '#{session_name} #{pane_pid}' | awk '$1 !~ /^_tadeterm_/{print $2}'); do
      cmd=$(tr '\0' ' ' < "/proc/$p/cmdline")
      case "$cmd" in *"$tmp/bin/claude"*) agents=$((agents+1)) ;; esac
      case "$cmd" in *" _exec "*) wrap=$((wrap+1)) ;; esac
    done
    [ "$agents" = "$n" ] || { echo "want $n stand-ins, found $agents" >&2; exit 1; }
    sb=$(t display-message -p -t "$(t show-options -gqv @tade_sidebar)" '#{pane_pid}')
    srv=$(t display-message -p '#{pid}')
    a+=("$(rss "$sb")"); b+=("$(pss "$sb")"); c+=("$(rss "$srv")"); d+=("$(pss "$srv")"); w+=("$wrap")
    cr=0 cp=0 cn=0
    for p in $ctl; do cr=$((cr+$(rss "$p"))); cp=$((cp+$(pss "$p"))); cn=$((cn+1)); done
    e+=("$cr"); f+=("$cp"); g+=("$cn")
    total+=("$(($(pss "$sb")+$(pss "$srv")+cp))")
    if [ "$n" = 50 ]; then
      # the control clients are live children of the sidebar, so its ticks do not include them
      cticks() { local sum=0 p; for p in $ctl; do sum=$((sum+$(ticks "$p"))); done; echo "$sum"; }
      s0=$(ticks "$sb"); v0=$(ticks "$srv"); k0=$(cticks); t0=$(date +%s.%N)
      sleep 30
      s1=$(ticks "$sb"); v1=$(ticks "$srv"); k1=$(cticks); t1=$(date +%s.%N)
      pct() { awk -v d="$1" -v hz="$hz" -v a="$t0" -v b="$t1" 'BEGIN{printf "%.2f", 100*d/hz/(b-a)}'; }
      cs+=("$(pct $((s1-s0)))"); ct+=("$(pct $((v1-v0)))"); cc+=("$(pct $((k1-k0)))"); cpu+=("$(pct $((s1-s0+v1-v0+k1-k0)))")
    fi
    t kill-server 2>/dev/null || true
    kill "$client" 2>/dev/null || true
    wait "$client" 2>/dev/null || true
    client=
    sleep 1
    rm -rf "$tmp/th" "$tmp/work"; mkdir -p "$tmp/th" "$tmp/work"
  done
  echo "$n | $(med "${a[@]}") | $(med "${b[@]}") | $(med "${c[@]}") | $(med "${d[@]}") | $(med "${g[@]}") | $(med "${e[@]}") | $(med "${f[@]}") | $(med "${total[@]}") | $(med "${w[@]}")"
  if [ "$n" = 50 ]; then
    echo "== idle CPU over 30 s at N=50, % of one core: sidebar $(med "${cs[@]}") | tmux server $(med "${ct[@]}") | control clients $(med "${cc[@]}") | all $(med "${cpu[@]}")"
  fi
done
