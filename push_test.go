package main

// AC-PUSH: the sidebar reacts to tmux control-mode output instead of polling.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pushAgent is a stand-in CLI that does what each line typed into it says. It prints nothing by itself.
const pushAgent = `#!/bin/sh
echo ready
while IFS= read -r line; do
  set -- $line
  case "$1" in
    q) printf '\033[2J\033[H'; printf 'Q%s proceed? (y/n)\n' "$2" ;;
    c) printf '\033[2J\033[Hidle\n' ;;
    say) echo "said $2" ;;
    spin) ( while :; do printf '\r. working %s' x; sleep 0.1; printf '\r: working %s' y; sleep 0.1; done ) & sp=$!
          IFS= read -r line; set -- $line; kill $sp; wait $sp 2>/dev/null
          printf '\033[2J\033[H'; printf 'Q%s proceed? (y/n)\n' "$2" ;;
    flood) while :; do echo tick; sleep 0.02; done ;;
    claude) ( r='────────────────────────────────────────'
               while :; do for f in '·' '✢' '✳' '✶' '✻' '✽'; do
                 printf '\033[H⏺ Read 3 files\n\n%s Architecting… (12s · ↓ 1.2k tokens · esc to interrupt)\n%s\n❯ \n%s\n' "$f" "$r" "$r"
                 printf '  ⏵⏵ accept edits on (shift+tab to cycle) · esc to interrupt     ? for shortcuts\033[K\n'
                 sleep 0.1
               done; done ) & sp=$!
          IFS= read -r line; set -- $line; kill $sp; wait $sp 2>/dev/null
          printf '\033[2J\033[H Bash command\n   touch x\n Q%s Do you want to proceed?\n \342\235\257 1. Yes\n   2. No\n Esc to cancel\n' "$2" ;;
    hintflood) while :; do echo 'about to proceed'; sleep 0.02; done ;;
    torrent) seq 100000000000 ;; # numbered: a screen of equal lines looks unchanged from one look to the next
    quiet) stty -echo ;;
    die) exit 3 ;;
  esac
done
`

type pushEnv struct {
	*env
	log, calls, noControl string
	sb                    string
}

// setupPush is a private server with a tmux wrapper on PATH that records every tmux process.
func setupPush(t *testing.T, extra ...string) *pushEnv {
	t.Helper()
	e := setup(t)
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed") // skip-ok: no tmux here; ci.sh test refuses to run without it
	}
	dir, err := os.MkdirTemp(shortTmp(), "tp") // it holds tmux sockets
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	p := &pushEnv{env: e, log: filepath.Join(dir, "push.log"), calls: filepath.Join(dir, "tmux.log"), noControl: filepath.Join(dir, "nocontrol")}
	// cleanups run last first: the server has to go while its socket directory is still there
	t.Cleanup(func() { e.run("kill-server") })
	bindir := filepath.Dir(e.bin)
	wrapper := "#!/bin/sh\necho \"$*\" >> " + p.calls + "\n" +
		"if [ -f " + p.noControl + " ]; then case \" $* \" in *\" -C \"*) exit 1;; esac; fi\n" +
		"exec " + realTmux + " \"$@\"\n"
	must(t, os.WriteFile(filepath.Join(bindir, "tmux"), []byte(wrapper), 0o755))
	for _, a := range []string{"claude", "codex"} {
		must(t, os.WriteFile(filepath.Join(bindir, a), []byte(pushAgent), 0o755))
	}
	e.vars = append(e.vars, "TADE_PUSH_LOG="+p.log, "TMUX_TMPDIR="+dir, "TADE_TMUX_DIR="+socketDir(dir), "TADE_REDUCED_MOTION=1")
	e.vars = append(e.vars, extra...)
	return p
}

// shortTmp is where directories with unix sockets go: their paths are limited to about 100 bytes,
// which the usual temporary directory of a Mac nearly fills. ci/test.go gives each process its own.
func shortTmp() string {
	if d := os.Getenv("TADE_TEST_TMP"); d != "" {
		return d
	}
	return "/tmp"
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (p *pushEnv) agent(name, kind string) string {
	p.t.Helper()
	if out := p.run("new", kind, "--name", name); paneOf(p.env, name) == "" {
		p.t.Fatalf("new %s: %s", name, out)
	}
	if p.sb == "" {
		p.sb = strings.TrimSpace(p.tmux("show-option", "-gv", "@tade_sidebar"))
	}
	return paneOf(p.env, name)
}

func (p *pushEnv) screen() string { return p.tmux("capture-pane", "-p", "-t", p.sb) }

// row is the sidebar line of an agent.
func (p *pushEnv) row(name string) string {
	for _, l := range strings.Split(p.screen(), "\n") {
		if f := strings.Fields(strings.TrimLeft(l, "▌ ")); len(f) >= 2 && f[1] == name {
			return f[0]
		}
	}
	return ""
}

func (p *pushEnv) say(pane, line string) { p.tmux("send-keys", "-t", pane, line, "Enter") }

func (p *pushEnv) within(d time.Duration, what string, ok func() bool) time.Duration {
	p.t.Helper()
	t0 := time.Now()
	for {
		if ok() {
			return time.Since(t0)
		}
		if time.Since(t0) > d {
			p.t.Fatalf("not within %v: %s\n%s\npush log:\n%s", d, what, p.screen(), tailFile(p.log, 30))
		}
		time.Sleep(3 * time.Millisecond)
	}
}

func tailFile(path string, n int) string {
	b, _ := os.ReadFile(path)
	l := strings.Split(string(b), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

func fileLines(path string) []string {
	b, _ := os.ReadFile(path)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// logged counts the push log lines after line number `from` that contain every part.
func (p *pushEnv) logged(from int, parts ...string) int {
	n := 0
	for i, l := range fileLines(p.log) {
		if i < from {
			continue
		}
		all := true
		for _, s := range parts {
			all = all && strings.Contains(l+" ", s)
		}
		if all {
			n++
		}
	}
	return n
}

func (p *pushEnv) logLen() int { return len(fileLines(p.log)) }

func (p *pushEnv) connected() {
	p.t.Helper()
	p.within(5*time.Second, "control connection", func() bool { return p.logged(0, " connect ") > 0 })
	time.Sleep(500 * time.Millisecond)
}

func median(ds []time.Duration) time.Duration {
	s := append([]time.Duration{}, ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return (s[len(s)/2] + s[(len(s)-1)/2]) / 2
}

// questionLatency asks ten times and measures from the keystroke until the sidebar shows the question.
func (p *pushEnv) questionLatency(pane string, spinning bool) []time.Duration {
	p.t.Helper()
	var ds []time.Duration
	for i := 0; i < 10; i++ {
		tag := fmt.Sprintf("Q%d proceed", i)
		if spinning {
			p.say(pane, "spin")
			time.Sleep(900 * time.Millisecond)
		} else {
			time.Sleep(time.Duration(450+i*37) * time.Millisecond) // not in step with any timer
		}
		t0 := time.Now()
		p.say(pane, fmt.Sprintf("q %d", i))
		p.within(5*time.Second, tag, func() bool { return strings.Contains(p.screen(), tag) })
		ds = append(ds, time.Since(t0))
		p.say(pane, "c")
		p.within(5*time.Second, tag+" gone", func() bool { return !strings.Contains(p.screen(), tag) })
		if spinning {
			time.Sleep(200 * time.Millisecond)
		}
	}
	return ds
}

// AC-PUSH1: a question of an idle agent is on screen in under 60 ms, also for the agent on the stage.
func TestPushQuestionOfIdleAgent(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "claude")
	p.agent("beta", "claude")
	p.connected()
	for _, stage := range []bool{false, true} {
		if stage {
			p.run("show", "alpha")
			time.Sleep(3500 * time.Millisecond) // the earlier work has settled
		} else {
			time.Sleep(3500 * time.Millisecond)
		}
		ds := p.questionLatency(a, false)
		t.Logf("question to screen, idle agent (on stage: %v): median %v, all %v", stage, median(ds), ds)
		if m := median(ds); m >= 60*time.Millisecond {
			t.Errorf("on stage %v: median %v, want < 60ms", stage, m)
		}
	}
	if out := p.tmux("list-panes", "-t", "_ui:0", "-F", "#{@tade_name}"); !strings.Contains(out, "alpha") {
		t.Fatalf("alpha was not on the stage: %q", out)
	}
}

// AC-PUSH2: the same while the agent was printing a spinner every 100 ms until then.
func TestPushQuestionAfterSpinner(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "claude")
	p.connected()
	ds := p.questionLatency(a, true)
	t.Logf("question to screen after a spinner: median %v, all %v", median(ds), ds)
	if m := median(ds); m >= 200*time.Millisecond {
		t.Errorf("median %v, want < 200ms", m)
	}
}

// AC-PUSH3: 50 silent agents cost no capture and no tmux process.
func TestPushSilentAgentsCostNothing(t *testing.T) {
	p := setupPush(t)
	for i := 0; i < 50; i++ {
		p.run("new", "claude", "--name", fmt.Sprintf("s%02d", i))
	}
	p.sb = strings.TrimSpace(p.tmux("show-option", "-gv", "@tade_sidebar"))
	p.connected()
	time.Sleep(5 * time.Second)
	sock := ""
	for _, v := range p.vars {
		if s, ok := strings.CutPrefix(v, "TADE_SOCKET="); ok {
			sock = s
		}
	}
	calls, lines := len(fileLines(p.calls)), p.logLen()
	time.Sleep(10 * time.Second)
	var ours []string
	for _, l := range fileLines(p.calls)[calls:] {
		if strings.Contains(l, "-L "+sock) || strings.Contains(l, "capture-pane") {
			ours = append(ours, l)
		}
	}
	if len(ours) > 0 {
		t.Errorf("%d tmux processes in 10 s, e.g. %q", len(ours), ours[:min(len(ours), 5)])
	}
	if n := p.logged(lines, " capture "); n > 0 {
		t.Errorf("%d captures over the connection in 10 s of silence:\n%s", n, tailFile(p.log, 10))
	}
}

// AC-PUSH4: a pane that prints without pause is read about once per 2 s, unless it looks like a question.
func TestPushBusyPaneIsReadRarely(t *testing.T) {
	p := setupPush(t)
	a := p.agent("plain", "claude")
	b := p.agent("hinting", "claude")
	c := p.agent("torrent", "claude")
	p.connected()
	p.say(a, "flood")
	p.say(b, "hintflood")
	p.say(c, "torrent")
	time.Sleep(2 * time.Second)
	n := p.logLen()
	time.Sleep(6 * time.Second)
	plain, hinting, torrent := p.logged(n, " capture "+a+" "), p.logged(n, " capture "+b+" "), p.logged(n, " capture "+c+" ")
	t.Logf("captures in 6 s: printing %d, printing a question word %d, flooding %d", plain, hinting, torrent)
	if plain < 2 || plain > 5 {
		t.Errorf("printing pane captured %d times in 6 s, want about 3", plain)
	}
	if hinting <= 8 || hinting > 33 {
		t.Errorf("hinting pane captured %d times in 6 s, want up to about 5 per second", hinting)
	}
	if torrent < 2 || torrent > 12 {
		t.Errorf("flooding pane captured %d times in 6 s", torrent)
	}
	if s := p.row("torrent"); s != "●" {
		t.Errorf("flooding agent shows %q, want working", s)
	}
}

// AC-PUSH10: a working Claude screen redraws its input box ("❯") with every spinner frame; that is no question.
func TestPushWorkingClaudeScreenIsReadRarely(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "claude")
	p.connected()
	p.say(a, "quiet") // the line that ends the spinner must not be echoed into its screen
	p.say(a, "claude")
	time.Sleep(2 * time.Second)
	if !strings.Contains(p.tmux("capture-pane", "-p", "-t", a), "Architecting") {
		t.Fatal("the stand-in does not show a working screen")
	}
	n := p.logLen()
	time.Sleep(6 * time.Second)
	all, hinted := p.logged(n, " capture "+a+" "), p.logged(n, " capture "+a+" alpha hint")
	t.Logf("captures of a working Claude screen in 6 s: %d, %d of them for a hint", all, hinted)
	if all < 2 || all > 5 || hinted != 0 {
		t.Errorf("captured %d times (%d for a hint) in 6 s, want about 3 and none for a hint", all, hinted)
	}
	n = p.logLen()
	t0 := time.Now()
	p.say(a, "q 7")
	p.within(2*time.Second, "the permission prompt", func() bool { return strings.Contains(p.screen(), "Q7 Do you want") })
	t.Logf("permission prompt on screen after %v", time.Since(t0))
	if p.logged(n, " capture "+a+" alpha hint") == 0 {
		t.Errorf("the permission prompt gave no hint:\n%s", tailFile(p.log, 10))
	}
}

// AC-PUSH5: time rules still apply without output; changes of the set of agents show within 2 s.
func TestPushTimeRulesAndAgentSet(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "codex")
	p.connected()
	p.within(8*time.Second, "alpha idle", func() bool { return p.row("alpha") == "○" })

	t0 := time.Now()
	p.say(a, "say hi")
	p.within(time.Second, "working", func() bool { return p.row("alpha") == "●" })
	p.within(6*time.Second, "idle again", func() bool { return p.row("alpha") == "○" })
	if d := time.Since(t0); d < activeFor-200*time.Millisecond || d > activeFor+900*time.Millisecond {
		t.Errorf("working lasted %v, want about %v", d, activeFor)
	}

	p.say(a, "quiet") // from now on input is not echoed, so the screen stays as it is
	p.within(8*time.Second, "idle", func() bool { return p.row("alpha") == "○" })
	t0 = time.Now()
	p.run("key", "alpha", "Enter")
	p.within(2*time.Second, "working after a reply", func() bool { return p.row("alpha") == "●" })
	p.within(9*time.Second, "idle after a reply", func() bool { return p.row("alpha") == "○" })
	if d := time.Since(t0); d < replySuppress-300*time.Millisecond || d > replySuppress+1500*time.Millisecond {
		t.Errorf("a reply kept it working for %v, want about %v", d, replySuppress)
	}

	p.run("new", "claude", "--name", "gamma")
	d1 := p.within(2*time.Second, "added", func() bool { return p.row("gamma") != "" })
	g := paneOf(p.env, "gamma")
	p.tmux("set-option", "-p", "-t", g, "@tade_name", "delta")
	d2 := p.within(2*time.Second, "renamed", func() bool { return p.row("delta") != "" && p.row("gamma") == "" })
	p.say(g, "die")
	d3 := p.within(2*time.Second, "dead", func() bool { return p.row("delta") == "✗" })
	p.tmux("kill-pane", "-t", g)
	d4 := p.within(2*time.Second, "killed", func() bool { return p.row("delta") == "" })
	t.Logf("added %v, renamed %v, dead %v, killed %v", d1, d2, d3, d4)
}

func (p *pushEnv) controlPids() []string {
	var out []string
	for _, l := range strings.Split(p.tmux("list-clients", "-F", "#{client_control_mode} #{client_pid}"), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "1" {
			out = append(out, f[1])
		}
	}
	return out
}

// AC-PUSH5: an agent gets its name a moment after its window appears; what it printed by then must show.
func TestPushAgentNamedLate(t *testing.T) {
	p := setupPush(t)
	p.agent("alpha", "claude")
	p.connected()
	id := strings.TrimSpace(p.tmux("new-window", "-d", "-P", "-F", "#{pane_id}", "-t", "_pool:",
		"printf 'QL proceed? (y/n)\\n'; sleep 60"))
	time.Sleep(700 * time.Millisecond) // listed without a name, so not reported
	p.tmux("set-option", "-p", "-t", id, "@tade_kind", "claude")
	p.tmux("set-option", "-p", "-t", id, "@tade_name", "late")
	p.within(2*time.Second, "the late agent's question", func() bool { return strings.Contains(p.screen(), "QL proceed") })
}

// AC-PUSH6: a broken connection falls back to polling and is made again.
func TestPushConnectionBreaks(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "claude")
	p.connected()
	pids := p.controlPids()
	if len(pids) == 0 {
		t.Fatal("no control client")
	}
	must(t, os.WriteFile(p.noControl, nil, 0o600)) // and it cannot be made again
	n := p.logLen()
	for _, s := range pids {
		pid, _ := strconv.Atoi(s)
		pr, _ := os.FindProcess(pid)
		_ = pr.Kill()
	}
	p.say(a, "q 1")
	d := p.within(2500*time.Millisecond, "polling shows the question", func() bool { return strings.Contains(p.screen(), "Q1 proceed") })
	t.Logf("question shown %v after the connection broke", d)
	time.Sleep(9 * time.Second)
	var waits []int
	for _, l := range fileLines(p.log)[n:] {
		if f := strings.Fields(l); len(f) == 3 && f[1] == "retry-in" {
			ms, _ := strconv.Atoi(f[2])
			waits = append(waits, ms)
		}
	}
	t.Logf("retry pauses (ms): %v", waits)
	if len(waits) < 3 || len(waits) > 7 {
		t.Fatalf("retries: %v", waits)
	}
	for i := 1; i < len(waits); i++ {
		if waits[i] <= waits[i-1] && waits[i] < int(backoffMax.Milliseconds()) {
			t.Fatalf("pauses do not grow: %v", waits)
		}
	}
	must(t, os.Remove(p.noControl))
	p.within(20*time.Second, "reconnected", func() bool { return p.logged(n, " connect ") > 0 })
	p.say(a, "c")
	p.within(2*time.Second, "cleared", func() bool { return !strings.Contains(p.screen(), "Q1 proceed") })
	p.say(a, "q 2")
	p.within(time.Second, "question over the new connection", func() bool { return strings.Contains(p.screen(), "Q2 proceed") })
}

// AC-PUSH6: a tmux whose control mode does not work (too old): polling from the start, nothing lost.
func TestPushWithoutControlMode(t *testing.T) {
	p := setupPush(t)
	must(t, os.WriteFile(p.noControl, nil, 0o600))
	a := p.agent("alpha", "claude")
	b := p.agent("beta", "claude")
	p.run("show", "beta")
	p.within(3*time.Second, "both listed", func() bool { return p.row("alpha") != "" && p.row("beta") != "" })
	for i, pane := range []string{a, b} {
		p.say(pane, fmt.Sprintf("q %d", i))
		tag := fmt.Sprintf("Q%d proceed", i)
		p.within(2500*time.Millisecond, tag, func() bool { return strings.Contains(p.screen(), tag) })
	}
	if n := p.logged(0, " connect "); n != 0 {
		t.Fatalf("connected %d times", n)
	}
	if p.logged(0, " retry-in ") == 0 {
		t.Fatalf("never tried:\n%s", tailFile(p.log, 10))
	}
}

// AC-PUSH7: no resizing, not the user, gone with the sidebar, no report of its own output.
func TestPushConnectionHasNoSideEffects(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "claude")
	sizes := func() string {
		return p.tmux("list-windows", "-a", "-F", "#{session_name} #{window_id} #{window_width}x#{window_height}")
	}
	p.connected()
	p.run("show", "alpha")
	p.within(3*time.Second, "the connection", func() bool { return len(p.controlPids()) == 1 })
	time.Sleep(500 * time.Millisecond)
	before := sizes()
	if !strings.Contains(before, "220x55") {
		t.Fatalf("sizes: %s", before)
	}

	// a person attaches, with a smaller terminal
	drv := fmt.Sprintf("drv%d", os.Getpid())
	sock := ""
	for _, v := range p.vars {
		if s, ok := strings.CutPrefix(v, "TADE_SOCKET="); ok {
			sock = s
		}
	}
	driver := func(args ...string) string {
		c := exec.Command("tmux", append([]string{"-L", drv}, args...)...)
		c.Env = p.vars
		out, _ := c.CombinedOutput()
		return string(out)
	}
	t.Cleanup(func() { driver("kill-server") })
	driver("new-session", "-d", "-s", "d", "-x", "150", "-y", "40", "env -u TMUX tmux -L "+sock+" attach -t _ui; sleep 60")
	people := func() int {
		n := 0
		for _, l := range strings.Split(p.tmux("list-clients", "-F", "#{client_control_mode}"), "\n") {
			if l == "0" {
				n++
			}
		}
		return n
	}
	p.within(3*time.Second, "person attached", func() bool { return people() == 1 })
	p.within(3*time.Second, "the window follows the person's terminal", func() bool {
		return strings.Contains(p.tmux("list-windows", "-t", "_ui", "-F", "#{window_width}x#{window_height}"), "150x39")
	})

	p.within(3*time.Second, "sidebar redrawn", func() bool { return strings.Contains(p.screen(), "alpha") })

	// the sidebar's popup and `q` must use the person's terminal, not a control connection
	p.tmux("send-keys", "-t", p.sb, "K")
	p.within(4*time.Second, "help popup on the person's terminal", func() bool { return strings.Contains(driver("capture-pane", "-p", "-t", "d"), "multi-agent ADE") })
	driver("send-keys", "-t", "d", "q")
	time.Sleep(700 * time.Millisecond)
	p.tmux("send-keys", "-t", p.sb, "q")
	p.within(3*time.Second, "q detaches the person", func() bool { return people() == 0 })
	if n := len(p.controlPids()); n != 1 {
		t.Fatalf("control clients after q: %d", n)
	}

	// its own drawing is not reported to it
	n := p.logLen()
	p.say(a, "q 1")
	p.within(2*time.Second, "redraw", func() bool { return strings.Contains(p.screen(), "Q1 proceed") })
	time.Sleep(time.Second)
	if c := p.logged(n, " own-output "); c != 0 {
		t.Errorf("%d reports of the sidebar's own output", c)
	}

	// gone with the sidebar
	old := p.controlPids()
	p.run("reload")
	p.within(3*time.Second, "old connections closed", func() bool {
		now := " " + strings.Join(p.controlPids(), " ") + " "
		for _, id := range old {
			if strings.Contains(now, " "+id+" ") {
				return false
			}
		}
		return true
	})
	// and with no agent left there is nothing to watch
	p.run("kill", "alpha")
	p.within(3*time.Second, "no connection without agents", func() bool { return len(p.controlPids()) == 0 })
}

// AC-PUSH7: an agent keeps being reported while it moves between the stage and the pool, and what a
// pane printed elsewhere does not pile up in the tmux server.
func TestPushSwappedPanes(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "claude")
	p.agent("beta", "claude")
	p.connected()
	for i := 0; i < 6; i++ {
		p.run("show", []string{"alpha", "beta"}[i%2])
		time.Sleep(250 * time.Millisecond)
		tag := fmt.Sprintf("Q%d proceed", i)
		p.say(a, fmt.Sprintf("q %d", i))
		p.within(400*time.Millisecond, tag, func() bool { return strings.Contains(p.screen(), tag) })
	}
	srv := func() int {
		return vmRSSKB(strings.TrimSpace(p.tmux("display-message", "-p", "#{pid}")))
	}
	p.run("show", "alpha")
	time.Sleep(time.Second)
	p.run("show", "beta") // alpha leaves the stage
	time.Sleep(time.Second)
	before := srv()
	p.say(a, "torrent")
	time.Sleep(4 * time.Second)
	p.tmux("send-keys", "-t", a, "C-c")
	if runtime.GOOS == "linux" {
		after := srv()
		t.Logf("tmux server: %d KB before, %d KB after 4 s of flood", before, after)
		if after-before > 25*1024 { // without releasing the pane it grows by hundreds of MB
			t.Errorf("server grew by %d KB", after-before)
		}
	}
}

// AC-PUSH8: AC2's budget with the connections' tmux clients counted.
//
//ci:serial counts PSS, which other running tmux servers lower by sharing their pages: alone, or the budget is weaker
func TestPushMemoryBudget(t *testing.T) {
	p := setupPush(t)
	for i := 0; i < 12; i++ {
		p.run("new", "claude", "--name", fmt.Sprintf("m%02d", i))
	}
	p.sb = strings.TrimSpace(p.tmux("show-option", "-gv", "@tade_sidebar"))
	p.connected()
	p.run("show", "m01")
	p.within(3*time.Second, "the connection", func() bool { return len(p.controlPids()) == 1 })
	time.Sleep(4 * time.Second)
	if n := len(p.controlPids()); n != 1 {
		t.Fatalf("control clients with an agent on the stage: %d", n)
	}
	rss := func(pid string) int {
		out, _ := exec.Command("ps", "-o", "rss=", "-p", strings.TrimSpace(pid)).Output()
		n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
		return n
	}
	sbPid := p.tmux("display-message", "-p", "-t", p.sb, "#{pane_pid}")
	sb := rss(sbPid)
	if sb == 0 || sb > 12*1024 {
		t.Fatalf("sidebar RSS %d KB, budget 12 MB", sb)
	}
	if runtime.GOOS != "linux" {
		t.Logf("sidebar RSS %d KB; the total is counted as PSS, which only Linux has", sb)
		return
	}
	pids := append([]string{sbPid, p.tmux("display-message", "-p", "#{pid}")}, p.controlPids()...)
	var each []int
	total := 0
	for _, pid := range pids {
		n := pssKB(t, strings.TrimSpace(pid))
		each = append(each, n)
		total += n
	}
	t.Logf("sidebar RSS %d KB; PSS KB: sidebar, tmux server, control clients %v, total %d", sb, each, total)
	if total > 20*1024 {
		t.Fatalf("AC-PUSH8: %d KB PSS exceeds 20 MB", total)
	}
}

func pssKB(t *testing.T, pid string) int {
	t.Helper()
	b, err := os.ReadFile("/proc/" + pid + "/smaps_rollup")
	must(t, err)
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "Pss:" {
			n, _ := strconv.Atoi(f[1])
			return n
		}
	}
	t.Fatalf("no Pss for %s", pid)
	return 0
}

// AC-PUSH9: a pane without output since its last scan is not scanned again.
func TestPushCtxScanSkipsSilentAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	tr := newTracker()
	pane := Pane{ID: "%1", Name: "x", Kind: "claude", Dir: home}
	cfg := defaultConfig()
	screen := func(at time.Time, text string) { tr.updateText(pane, cfg, at, text, capMeta{}) }
	scans := func() bool {
		tr.cm.mu.Lock()
		tr.cm.last = map[string]time.Time{} // ctxEvery has passed
		tr.cm.mu.Unlock()
		tr.RefreshCtx([]Pane{pane}, time.Now(), true)
		tr.cm.mu.Lock()
		defer tr.cm.mu.Unlock()
		return !tr.cm.last[""].IsZero()
	}
	screen(time.Now().Add(-time.Minute), "hello")
	if !scans() {
		t.Fatal("never scanned agent was skipped")
	}
	screen(time.Now(), "hello") // the same screen: no output
	if scans() {
		t.Fatal("agent without output since its last scan was scanned again")
	}
	screen(time.Now(), "hello\nworld")
	if !scans() {
		t.Fatal("agent with new output was skipped")
	}
	if !scans() {
		t.Fatal("a scan right after the output may have missed the transcript line: scan once more")
	}
}

// AC-PUSH9: looking for sessions tade did not start slows down while there are none.
func TestPushExternalScanSlowsDown(t *testing.T) {
	if extWait(0) != 10*time.Second || extWait(1) != 3*time.Second {
		t.Fatal(extWait(0), extWait(1))
	}
	p := setupPush(t)
	p.agent("alpha", "claude")
	stamps := func(found string) []int64 {
		var out []int64
		for _, l := range fileLines(p.log) {
			if f := strings.Fields(l); len(f) == 3 && f[1] == "extscan" && (found == "") == (f[2] == "0") {
				ms, _ := strconv.ParseInt(f[0], 10, 64)
				out = append(out, ms)
			}
		}
		return out
	}
	p.within(14*time.Second, "two scans", func() bool { return len(stamps("")) >= 2 })
	s := stamps("")
	if gap := s[1] - s[0]; gap < 9500 || gap > 12000 {
		t.Errorf("gap with nothing found: %d ms", gap)
	}
	c := exec.Command("tmux", "-L", "outside", "new-session", "-d", "-s", "mine", filepath.Join(filepath.Dir(p.bin), "claude"))
	c.Env = p.vars
	must(t, c.Run())
	t.Cleanup(func() {
		k := exec.Command("tmux", "-L", "outside", "kill-server")
		k.Env = p.vars
		_ = k.Run()
	})
	// the fake runs under sh, so give the pane the title a CLI would set
	title := exec.Command("tmux", "-L", "outside", "select-pane", "-t", "mine", "-T", "claude")
	title.Env = p.vars
	must(t, title.Run())
	p.within(20*time.Second, "two scans that find it", func() bool { return len(stamps("found")) >= 2 })
	s = stamps("found")
	if gap := s[1] - s[0]; gap < 2500 || gap > 5000 {
		t.Errorf("gap with one found: %d ms", gap)
	}
}

// ---- units ----

func TestPushHintScan(t *testing.T) {
	for _, s := range []string{
		"Do you want to proceed?", `\033[1mDo\033[1Cyou\033[1Cwant\033[0m`, "(Y/n)", "[y/N]", "\xe2\x9d\xaf 1. Yes",
		"Esc to\\033[3Ccancel", "\\033[36m\xe2\x9d\xaf\\033[1C\\033[2m1.\\033[0m Yes", "Enter to confirm", `\033]0;title\007pro\033[38;5;1mceed`,
	} {
		for cut := 0; cut <= len(s); cut++ { // split anywhere, as %output lines are
			var h hintScan
			a := h.feed([]byte(s[:cut]))
			if b := h.feed([]byte(s[cut:])); !a && !b {
				t.Errorf("no hint in %q cut at %d", s, cut)
				break
			}
		}
	}
	var h hintScan
	for _, s := range []string{"compiling 12 files", "\xe2\x9d\xaf ", "\xe2\x9d\xaf fix the bug",
		"esc to interrupt", "shift+tab to cycle", "? for shortcuts", `\033]0;proceed\007`, "working . . . (3s)"} {
		if h.feed([]byte(s)) {
			t.Errorf("hint in %q", s)
		}
	}
	h = hintScan{}
	h.feed([]byte("proceed"))
	if h.feed([]byte(" and more text")) {
		t.Error("an old hint counted twice")
	}
}

func TestPushCaptureSchedule(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(f *paneFeed) (time.Duration, string) {
		d, why := f.due()
		return d.Sub(t0), why
	}
	var f paneFeed
	if _, why := f.due(); why != "" {
		t.Fatal("nothing printed:", why)
	}
	f.output(t0, []byte("x"))
	if d, why := at(&f); why != "first" || d != coalesce {
		t.Fatal(d, why)
	}
	f.captured(t0.Add(coalesce), "first")
	if _, why := f.due(); why != "" {
		t.Fatal("captured, nothing new:", why)
	}
	f.output(t0.Add(20*time.Millisecond), []byte("y"))
	if d, why := at(&f); why != "settle" || d != 20*time.Millisecond+settleGap {
		t.Fatal(d, why)
	}
	f.captured(t0.Add(80*time.Millisecond), "settle")
	f.output(t0.Add(100*time.Millisecond), []byte("z"))
	if d, why := at(&f); why != "silent" || d != 100*time.Millisecond+silentGap {
		t.Fatal(d, why)
	}
	f.silent = t0 // a short silence has had its capture lately
	f.output(t0.Add(150*time.Millisecond), []byte("proceed"))
	if d, why := at(&f); why != "hint" || d != 150*time.Millisecond+hintDelay {
		t.Fatal(d, why)
	}
	f.captured(t0.Add(154*time.Millisecond), "hint")
	f.output(t0.Add(160*time.Millisecond), []byte("proceed"))
	if d, why := at(&f); why != "hint" || d != 154*time.Millisecond+hintEvery {
		t.Fatal("hint captures are not limited:", d, why)
	}
}

func TestPushOutputLine(t *testing.T) {
	for in, want := range map[string]string{
		"%output %3 a b\n":                     "%3|a b\n",
		"%extended-output %12 40 : data : x\n": "%12|data : x\n",
		"%layout-change @1 x\n":                "",
	} {
		pane, data, ok := outputLine([]byte(in))
		got := ""
		if ok {
			got = pane + "|" + string(data)
		}
		if got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if q := ctlQuote("a'b #{x}"); q != `'a'"'"'b #{x}'` {
		t.Error(q)
	}
}

// AC-PUSH11: focus events are the same with the connection as without it. A program in a hidden pane hears
// nothing; the one on the stage hears the person look away, come back and detach.
func TestPushFocusEventsUnchanged(t *testing.T) {
	heard := map[string]string{}
	for _, mode := range []string{"1", "0"} {
		t.Run("push="+mode, func(t *testing.T) {
			p := setupPush(t, "TADE_PUSH="+mode)
			dir := t.TempDir()
			probe := filepath.Join(dir, "probe.sh")
			// asks for focus events and writes down every byte it is sent
			must(t, os.WriteFile(probe, []byte("#!/bin/sh\nprintf '\\033[?1004h'; stty raw -echo\necho ready\nexec cat -u -v > \"$1\"\n"), 0o755))
			p.agent("first", "claude") // boots the server
			start := func(name string) (pane, file string) {
				file = filepath.Join(dir, name)
				pane = strings.TrimSpace(p.tmux("new-window", "-d", "-P", "-F", "#{pane_id}", "-t", "_pool:", probe+" "+file))
				p.tmux("set-option", "-p", "-t", pane, "@tade_kind", "claude")
				p.tmux("set-option", "-p", "-t", pane, "@tade_name", name)
				return pane, file
			}
			stage, stageFile := start("staged")
			_, hiddenFile := start("hidden")
			if mode == "1" {
				p.connected()
			}
			time.Sleep(time.Second)
			got := func(f string) string { b, _ := os.ReadFile(f); return strings.ReplaceAll(string(b), "\x00", "") }

			drv := fmt.Sprintf("drvf%d%s", os.Getpid(), mode)
			sock := ""
			for _, v := range p.vars {
				if s, ok := strings.CutPrefix(v, "TADE_SOCKET="); ok {
					sock = s
				}
			}
			driver := func(args ...string) {
				c := exec.Command("tmux", append([]string{"-L", drv}, args...)...)
				c.Env = p.vars
				_ = c.Run()
			}
			t.Cleanup(func() { driver("kill-server") })
			driver("new-session", "-d", "-s", "d", "-x", "150", "-y", "40", "env -u TMUX tmux -L "+sock+" attach -t _ui; sleep 60")
			p.within(3*time.Second, "person attached", func() bool { return strings.Contains(p.tmux("list-clients", "-F", "#{client_control_mode}"), "0") })
			p.run("show", "staged")
			p.tmux("select-pane", "-t", stage)
			p.within(3*time.Second, "focus in", func() bool { return strings.Contains(got(stageFile), "^[[I") })
			time.Sleep(2 * time.Second) // a pass of the sidebar links what it has to
			driver("send-keys", "-t", "d", "-l", "\x1b[O")
			time.Sleep(500 * time.Millisecond)
			driver("send-keys", "-t", "d", "-l", "\x1b[I")
			time.Sleep(500 * time.Millisecond)
			p.tmux("detach-client", "-s", "_ui")
			time.Sleep(700 * time.Millisecond)
			heard[mode] = got(stageFile)
			t.Logf("on the stage: %q, hidden: %q", heard[mode], got(hiddenFile))
			if h := got(hiddenFile); h != "" {
				t.Errorf("the hidden agent was sent %q", h)
			}
			if !strings.HasSuffix(heard[mode], "^[[O") {
				t.Errorf("no focus out after the person detached: %q", heard[mode])
			}
		})
	}
	if heard["0"] != heard["1"] {
		t.Errorf("with the connection %q, without %q", heard["1"], heard["0"])
	}
}

func (p *pushEnv) sessions() string { return p.tmux("list-sessions", "-F", "#{session_name}") }

// AC-PUSH12: the connection's session is seen nowhere, ends with the sidebar and keeps no server alive.
func TestPushWatchSessionIsHidden(t *testing.T) {
	p := setupPush(t)
	a := p.agent("alpha", "claude")
	p.agent("beta", "claude")
	p.connected()
	linked := func() string { return p.tmux("list-panes", "-s", "-t", "="+watchSession, "-F", "#{@tade_name}") }
	p.within(3*time.Second, "both agents linked", func() bool {
		return strings.Contains(linked(), "alpha") && strings.Contains(linked(), "beta")
	})
	agents := p.run("agents", "--json")
	if n := strings.Count(agents, `"name": "alpha"`) + strings.Count(agents, `"name":"alpha"`); n != 1 {
		t.Errorf("alpha listed %d times:\n%s", n, agents)
	}
	for what, out := range map[string]string{"agents": agents, "link": p.run("link"), "stats": p.run("stats"), "sidebar": p.screen()} {
		if strings.Contains(out, watchSession) || strings.Contains(out, "_tadeterm") {
			t.Errorf("%s shows the watch session:\n%s", what, out)
		}
	}
	// `tade term` must not group its viewer with the watch session
	if cmd := p.run("term", "--print", "alpha"); !strings.Contains(cmd, "'"+strings.TrimSpace(p.tmux("display-message", "-p", "-t", "=_pool:", "#{session_id}"))+"'") {
		t.Errorf("term attaches elsewhere than the pool: %s (sessions %s)", cmd, p.tmux("list-sessions", "-F", "#{session_id} #{session_name}"))
	}
	p.run("show", "alpha")
	time.Sleep(500 * time.Millisecond)
	if out := p.run("save"); strings.Contains(out, watchSession) {
		t.Error(out)
	}
	if b, _ := os.ReadFile(p.log); strings.Contains(string(b), watchSession+" ") {
		t.Error("the watch session in the log")
	}
	// a window made without a target from inside an agent lands in the watch session: it moves to the pool
	stray := strings.TrimSpace(p.tmux("new-window", "-d", "-P", "-F", "#{pane_id}", "-t", "="+watchSession+":", "sleep 60"))
	p.within(3*time.Second, "stray window moved to the pool", func() bool {
		return strings.Contains(p.tmux("list-panes", "-s", "-t", "=_pool", "-F", "#{pane_id}")+"\n", stray+"\n")
	})
	p.tmux("kill-pane", "-t", stray)

	// killing and moving still work
	p.run("kill", "beta")
	p.within(3*time.Second, "beta gone", func() bool { return p.row("beta") == "" && !strings.Contains(linked(), "beta") })

	// the sidebar dies without a word: the session goes with it
	pid, _ := strconv.Atoi(strings.TrimSpace(p.tmux("display-message", "-p", "-t", p.sb, "#{pane_pid}")))
	pr, _ := os.FindProcess(pid)
	must(t, pr.Kill())
	p.within(3*time.Second, "watch session gone", func() bool { return !strings.Contains(p.sessions(), watchSession) })
	if !strings.Contains(p.tmux("list-panes", "-a", "-F", "#{pane_id}"), a) {
		t.Fatal("the agent did not survive the sidebar")
	}
	// a leftover of a sidebar that died before it could mark the session is used again
	p.tmux("new-session", "-d", "-s", watchSession, "exit 0")
	n := p.logLen()
	p.run("reload")
	p.within(5*time.Second, "connected again", func() bool { return p.logged(n, " connect ") > 0 })
	p.within(3*time.Second, "linked into the leftover", func() bool { return strings.Contains(linked(), "alpha") })
	if n := strings.Count(p.sessions(), watchSession); n != 1 {
		t.Fatalf("%d watch sessions", n)
	}
	// and when the last agent and the UI are gone, so is the server
	p.run("kill", "alpha")
	p.within(3*time.Second, "no watch session without agents", func() bool { return !strings.Contains(p.sessions(), watchSession) })
	p.run("new", "claude", "--name", "gamma")
	p.within(5*time.Second, "watched again", func() bool { return strings.Contains(p.sessions(), watchSession) })
	p.tmux("kill-pane", "-t", paneOf(p.env, "gamma"))
	p.tmux("kill-session", "-t", "=_ui")
	p.within(3*time.Second, "server gone", func() bool {
		c := exec.Command("tmux", "-L", p.socket(), "list-sessions")
		c.Env = p.vars
		return c.Run() != nil
	})
}

func (p *pushEnv) socket() string {
	for _, v := range p.vars {
		if s, ok := strings.CutPrefix(v, "TADE_SOCKET="); ok {
			return s
		}
	}
	return ""
}

// AC-PUSH13: an agent without a transcript or a cost is read again after growing pauses, not every 15 s.
func TestPushCtxScanPausesGrow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	tr := newTracker()
	pane := Pane{ID: "%1", Name: "x", Kind: "claude", Dir: t.TempDir()}
	now := time.Now()
	changed := now.Add(-time.Minute)
	read := func() time.Duration { // one read, however long ago the last one was; returns the pause it sets
		tr.cm.mu.Lock()
		tr.cm.last = map[string]time.Time{}
		tr.cm.mu.Unlock()
		tr.cm.refresh([]Pane{pane}, time.Now(), true)
		tr.cm.mu.Lock()
		defer tr.cm.mu.Unlock()
		return tr.cm.wait[pane.key()]
	}
	var waits []time.Duration
	for i := 0; i < 4; i++ {
		w := read()
		waits = append(waits, w)
		at := tr.cm.scanned[pane.key()]
		if !tr.cm.unchanged(pane, changed, at.Add(w-time.Second)) {
			t.Fatalf("read %d: read again before its pause of %v was over", i, w)
		}
		if tr.cm.unchanged(pane, changed, at.Add(w)) {
			t.Fatalf("read %d: not read again after %v", i, w)
		}
	}
	if fmt.Sprint(waits) != fmt.Sprint([]time.Duration{time.Minute, 2 * time.Minute, 2 * time.Minute, 2 * time.Minute}) {
		t.Fatal(waits)
	}
	// output: read at the usual rate again, and the pauses start over
	if tr.cm.unchanged(pane, time.Now(), time.Now()) || tr.cm.wait[pane.key()] != 0 {
		t.Fatal("new output did not reset the pause")
	}
	if w := read(); w != time.Minute {
		t.Fatal(w)
	}
}

// AC-PUSH12: where `tade term` attaches its viewer: never the watch session or another viewer.
func TestPushPaneHome(t *testing.T) {
	watch, viewer := "%1|^|$5|^|@2|^|_tadeterm_watch", "%1|^|$7|^|@2|^|_tadeterm_77"
	pool, other := "%1|^|$1|^|@2|^|_pool", "%2|^|$2|^|@3|^|x"
	for _, c := range []struct {
		lines []string
		want  string
	}{
		{[]string{watch, viewer, pool, other}, "$1 @2"},
		{[]string{watch, viewer, other}, "$7 @2"}, // only a viewer holds it
		{[]string{watch, other}, " "},             // never the watch session
	} {
		s, w := paneHome(strings.Join(c.lines, "\n"), "%1")
		if got := s + " " + w; got != c.want {
			t.Errorf("%q: got %q, want %q", c.lines, got, c.want)
		}
	}
}

// AC-PUSH14: a spinner frame writes the spinner's cells and nothing else.
func TestPushSpinnerWritesOnlyItsCells(t *testing.T) {
	t.Setenv("TADE_REDUCED_MOTION", "")
	t.Setenv("NO_MOTION", "")
	output := func(f func()) string {
		old := os.Stdout
		r, w, err := os.Pipe()
		must(t, err)
		os.Stdout = w
		defer func() { os.Stdout = old }()
		f()
		_ = w.Close()
		b, _ := io.ReadAll(r)
		return string(b)
	}
	s := &Sidebar{w: 34, h: 8, tr: newTracker(), cur: 1, rows: []row{
		{text: "head"},
		{kind: rAgent, text: "busy", state: Working, sel: true},
		{kind: rAgent, text: "quiet", state: Idle, sel: true},
		{kind: rAgent, text: "busy2", state: Working, sel: true},
	}}
	output(s.draw)
	s.frame++
	want := "\x1b[2;2H" + bgSel + fgBlue + spinner[1] + reset + "\x1b[4;2H" + bgPanel + fgBlue + spinner[1] + reset
	if got := output(s.spin); got != want {
		t.Fatalf("frame wrote %q, want %q", got, want)
	}
}

// AC-PUSH9: a connection's screen need not change when a conversation starts or ends through it, so it is read
// again although it printed nothing.
func TestPushCtxScanRereadsConnections(t *testing.T) {
	m := newCtxMgr()
	p := Pane{ID: "%1", Kind: "claude", Name: "link"}
	now := time.Now()
	m.scanned[p.key()] = now
	for source, skip := range map[string]bool{"transcript": true, "remote-control": false} {
		m.tr[p.key()] = Ctx{Source: source}
		if got := m.unchanged(p, now.Add(-time.Minute), now.Add(ctxEvery)); got != skip {
			t.Errorf("%s: skipped %v, want %v", source, got, skip)
		}
	}
}

// AC-PUSH14: rows of conversations outside tade turn their spinner too.
func TestPushSpinnerTurnsElsewhereRows(t *testing.T) {
	t.Setenv("TADE_REDUCED_MOTION", "")
	t.Setenv("NO_MOTION", "")
	old := os.Stdout
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	must(t, err)
	os.Stdout = null
	defer func() { os.Stdout = old; _ = null.Close() }()
	s := &Sidebar{w: 34, h: 8, tr: newTracker(), cur: 1, rows: []row{
		{text: "head"},
		{kind: rElse, text: "busy", state: Working, sel: true},
		{kind: rView, text: "view", state: Working, sel: true},
		{kind: rElse, text: "quiet", state: Idle, sel: true},
	}}
	s.draw()
	if len(s.spins) != 2 || s.spins[0].row != 2 || s.spins[1].row != 3 {
		t.Fatalf("spinner cells %+v", s.spins)
	}
}
