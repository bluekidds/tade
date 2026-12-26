package main

// Black-box acceptance tests: build the real binary, boot a private tmux server,
// and drive it with fake claude/codex/grok/agy/muse CLIs. Requires tmux and git.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fakeAgent = `#!/bin/sh
# fake AI CLI: headless prints argv+env; interactive echoes and auto-replies to tade asks
me=$(basename "$0")
case " $* " in
  *" -p "*|*" exec "*)
    case "$*" in *"git commit message"*) echo "feat: fake commit from $me"; exit 0;; esac
    case "$*" in *FANOUT*) echo "$me" > "out-$me.txt";; esac
    echo "FAKE $me ARGV: $*"
    echo "ENV ANTHROPIC=${ANTHROPIC_API_KEY:-none} XAI=${XAI_API_KEY:-none} PASS=${TADE_VAULT_PASS:-none}"
    case "$*" in *FAIL*) exit 3;; esac
    exit 0;;
esac
echo "$me ready ($*)"
case "$*" in *ASKPERM*) echo "Do you want to proceed? (y/n)";; esac
case "$*" in *STATUSLINE*) echo "Context 29% \$42.12 … Session 0% … Weekly 68% (resets Tue 5am)";; esac
while IFS= read -r line; do
  echo "got: $line"
  case "$line" in
    *"reply with: tade send "*)
      to=$(printf '%s' "$line" | sed -n 's/.*reply with: tade send \([^ ]*\).*/\1/p')
      tade send "$to" "pong from $TADE_NAME";;
  esac
done
`

type env struct {
	t    *testing.T
	bin  string
	home string
	vars []string
}

func setup(t *testing.T) *env {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	root := t.TempDir()
	bindir := filepath.Join(root, "bin")
	_ = os.MkdirAll(bindir, 0o755)
	bin := filepath.Join(bindir, "tade")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	for _, a := range []string{"claude", "codex", "grok", "agy", "muse"} {
		_ = os.WriteFile(filepath.Join(bindir, a), []byte(fakeAgent), 0o755)
	}
	home := filepath.Join(root, "home")
	e := &env{t: t, bin: bin, home: home}
	e.vars = append(cleanTmuxEnv(), "PATH="+bindir+":"+os.Getenv("PATH"), "TADE_HOME="+home,
		"TADE_SOCKET=tadetest"+strconv.Itoa(os.Getpid()), "TADE_VAULT=file", "TADE_VAULT_PASS=testpass",
		"ANTHROPIC_API_KEY=", "XAI_API_KEY=")
	// look for outside sessions only where this test's tmux puts its sockets, never at the person's own
	e.vars = append(e.vars, "TADE_TMUX_DIR="+socketDir(envOr("TMUX_TMPDIR", "/tmp")))
	t.Cleanup(func() { e.run("kill-server") })
	return e
}

// socketDir is where tmux keeps its sockets under TMUX_TMPDIR=tmp.
func socketDir(tmp string) string { return filepath.Join(tmp, "tmux-"+strconv.Itoa(os.Getuid())) }

func (e *env) run(args ...string) string {
	c := exec.Command(e.bin, args...)
	c.Env = e.vars
	out, _ := c.CombinedOutput()
	return string(out)
}

func (e *env) runIn(stdin string, args ...string) string {
	c := exec.Command(e.bin, args...)
	c.Env = e.vars
	c.Stdin = strings.NewReader(stdin)
	out, _ := c.CombinedOutput()
	return string(out)
}

func (e *env) tmux(args ...string) string {
	sock := ""
	for _, v := range e.vars {
		if strings.HasPrefix(v, "TADE_SOCKET=") {
			sock = v[12:]
		}
	}
	c := exec.Command("tmux", append([]string{"-L", sock}, args...)...)
	c.Env = e.vars
	out, _ := c.CombinedOutput()
	return string(out)
}

func (e *env) boot() {
	// start the server without attaching (tests have no terminal)
	c := exec.Command(e.bin, "new", "claude", "--name", "boot")
	c.Env = e.vars
	if out, err := c.CombinedOutput(); err != nil {
		e.t.Fatalf("boot: %v %s", err, out)
	}
	e.run("kill", "boot")
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 60; i++ {
		if f() {
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func paneOf(e *env, name string) string {
	for _, l := range strings.Split(e.tmux("list-panes", "-a", "-F", "#{pane_id} #{@tade_name}"), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && f[1] == name {
			return f[0]
		}
	}
	return ""
}

func TestAcceptance(t *testing.T) {
	e := setup(t)
	e.boot()

	t.Run("AC3_layout_and_detached_survival", func(t *testing.T) {
		out := e.tmux("list-panes", "-a", "-F", "#{@tade_kind}")
		for _, k := range []string{"sidebar", "welcome"} {
			if !strings.Contains(out, k) {
				t.Fatalf("missing %s pane: %s", k, out)
			}
		}
		if c := e.tmux("list-clients"); strings.TrimSpace(c) != "" {
			t.Fatalf("expected no clients, got %s", c)
		}
	})

	t.Run("AC10_sidebar_renders_like_claude_app", func(t *testing.T) {
		e.run("new", "dev", "--name", "alpha")
		e.run("new", "grok", "--name", "beta")
		sb := strings.TrimSpace(e.tmux("show-option", "-gv", "@tade_sidebar"))
		e.tmux("send-keys", "-t", sb, "?") // the action menu is collapsed to the footer hint until `?`
		eventually(t, "sidebar shows menu + agents", func() bool {
			s := e.tmux("capture-pane", "-p", "-t", sb)
			return strings.Contains(s, "New agent") && strings.Contains(s, "Search") && strings.Contains(s, "Projects") &&
				strings.Contains(s, "Inbox") && strings.Contains(s, "alpha") && strings.Contains(s, "beta")
		})
		ls := e.run("agents")
		if !strings.Contains(ls, "alpha") || !strings.Contains(ls, "sonnet") || !strings.Contains(ls, "dev") {
			t.Fatalf("agents: %s", ls)
		}
	})

	t.Run("AC5_bus_send_inbox_and_live_injection", func(t *testing.T) {
		e.run("send", "beta", "hello 你好 beta")
		p := paneOf(e, "beta")
		eventually(t, "message typed into pane", func() bool {
			return strings.Contains(e.tmux("capture-pane", "-p", "-t", p), "got: [tade from you] hello 你好 beta")
		})
		if in := e.run("inbox", "beta"); !strings.Contains(in, "you → beta: hello 你好 beta") {
			t.Fatalf("inbox: %s", in)
		}
	})

	t.Run("AC5_agent_to_agent_ask_roundtrip", func(t *testing.T) {
		start := time.Now()
		out := e.run("ask", "beta", "ping?", "--timeout", "15")
		if !strings.Contains(out, "pong from beta") {
			t.Fatalf("ask: %s", out)
		}
		t.Logf("ask round-trip %v", time.Since(start))
	})

	t.Run("AC4_headless_uniform_all_agents", func(t *testing.T) {
		for _, a := range []string{"claude", "codex", "grok", "agy", "muse"} {
			out := e.run("-p", "say hi", "--agent", a, "--json")
			if !strings.Contains(out, "FAKE "+a+" ARGV:") || !strings.Contains(out, "say hi") {
				t.Fatalf("%s: %s", a, out)
			}
		}
		if out := e.run("-p", "plan it", "--role", "planner"); !strings.Contains(out, "--model opus") {
			t.Fatalf("planner: %s", out)
		}
		if out := e.runIn("from stdin", "-p", "--role", "ops"); !strings.Contains(out, "from stdin") || !strings.Contains(out, "--model haiku") {
			t.Fatalf("stdin prompt: %s", out)
		}
		c := exec.Command(e.bin, "-p", "FAIL", "--agent", "codex")
		c.Env = e.vars
		if err := c.Run(); err == nil || c.ProcessState.ExitCode() != 3 {
			t.Fatalf("exit code must propagate, got %v", err)
		}
	})

	t.Run("AC7_status_waiting_done_error", func(t *testing.T) {
		e.run("new", "claude", "--name", "perm", "--model", "ASKPERM")
		eventually(t, "waiting detected", func() bool { return strings.Contains(e.run("agents"), "waiting") })
		e.run("-p", "ok", "--agent", "grok", "--bg")
		e.run("-p", "FAIL", "--agent", "grok", "--bg")
		var last string
		defer func() {
			if t.Failed() {
				t.Log(last)
				t.Log(e.tmux("list-panes", "-a", "-F", "#{pane_id} #{@tade_name} dead=#{pane_dead} st=#{pane_dead_status} sig=#{pane_dead_signal} #{pane_start_command}"))
			}
		}()
		eventually(t, "done + error detected", func() bool {
			s := e.run("agents")
			last = s
			return strings.Contains(s, "done") && strings.Contains(s, "error")
		})
	})

	t.Run("AC6_flow_opus_sonnet_haiku", func(t *testing.T) {
		out := e.run("flow", "build a todo app", "--fg")
		i1, i2, i3 := strings.Index(out, "▶ planner"), strings.Index(out, "▶ dev"), strings.Index(out, "▶ ops")
		if i1 < 0 || i2 < i1 || i3 < i2 {
			t.Fatalf("stage order wrong:\n%s", out)
		}
		if !strings.Contains(out[i1:i2], "--model opus") || !strings.Contains(out[i2:i3], "--model sonnet") || !strings.Contains(out[i3:], "--model haiku") {
			t.Fatalf("models wrong:\n%s", out)
		}
		if !strings.Contains(out[i2:i3], "Implement the following spec") {
			t.Fatalf("spec not handed to dev")
		}
		if in := e.run("inbox", "--all"); !strings.Contains(in, "planner → dev") || !strings.Contains(in, "ops → you") {
			t.Fatalf("hand-offs not on bus: %s", in)
		}
	})

	t.Run("AC8_vault_scoped_injection", func(t *testing.T) {
		if out := e.runIn("sk-ant-TOPSECRET", "vault", "set", "anth", "--env", "ANTHROPIC_API_KEY", "--agents", "claude"); !strings.Contains(out, "stored") {
			t.Fatal(out)
		}
		e.runIn("xai-TOPSECRET", "vault", "set", "xai", "--env", "XAI_API_KEY", "--agents", "grok")
		out := e.run("-p", "x", "--agent", "claude")
		if !strings.Contains(out, "ANTHROPIC=sk-ant-TOPSECRET XAI=none PASS=none") {
			t.Fatalf("claude env: %s", out)
		}
		out = e.run("-p", "x", "--agent", "grok")
		if !strings.Contains(out, "ANTHROPIC=none XAI=xai-TOPSECRET") {
			t.Fatalf("grok env: %s", out)
		}
		if out := e.run("-p", "x", "--agent", "codex"); !strings.Contains(out, "ANTHROPIC=none XAI=none") {
			t.Fatalf("codex must get nothing: %s", out)
		}
		// interactive pane gets it too, but the secret never appears in tmux env or argv
		e.run("new", "claude", "--name", "vaulted")
		eventually(t, "vaulted up", func() bool { return paneOf(e, "vaulted") != "" })
		if s := e.tmux("show-environment", "-g"); strings.Contains(s, "TOPSECRET") {
			t.Fatal("secret leaked into tmux global env")
		}
		if s := e.tmux("list-panes", "-a", "-F", "#{pane_start_command}"); strings.Contains(s, "TOPSECRET") {
			t.Fatal("secret leaked into pane command")
		}
		ps, _ := exec.Command("ps", "-A", "-o", "args=").Output()
		if strings.Contains(string(ps), "TOPSECRET") {
			t.Fatal("secret visible in ps")
		}
		if ls := e.run("vault", "ls"); strings.Contains(ls, "TOPSECRET") || !strings.Contains(ls, "agents=claude") {
			t.Fatalf("ls: %s", ls)
		}
		if ck := e.run("vault", "check", "grok"); !strings.Contains(ck, "DENY  anth") || !strings.Contains(ck, "GRANT xai") {
			t.Fatalf("check: %s", ck)
		}
	})

	t.Run("AC9_worktree_isolation", func(t *testing.T) {
		repo := t.TempDir()
		for _, c := range [][]string{{"init", "-q"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"}} {
			if out, err := exec.Command("git", append([]string{"-C", repo}, c...)...).CombinedOutput(); err != nil {
				t.Fatalf("git: %v %s", err, out)
			}
		}
		e.run("new", "codex", "--name", "iso", "--dir", repo, "--worktree")
		wt := filepath.Join(e.home, "wt", filepath.Base(repo), "iso")
		eventually(t, "worktree exists", func() bool { _, err := os.Stat(filepath.Join(wt, ".git")); return err == nil })
		br, _ := exec.Command("git", "-C", wt, "branch", "--show-current").Output()
		if !strings.HasPrefix(string(br), "tade/iso-") {
			t.Fatalf("branch %q", br)
		}
		e.run("kill", "iso")
		eventually(t, "worktree removed", func() bool { _, err := os.Stat(wt); return os.IsNotExist(err) })
	})

	t.Run("AC3_show_swaps_into_stage", func(t *testing.T) {
		e.run("show", "alpha")
		out := e.tmux("list-panes", "-t", "_ui:0", "-F", "#{@tade_name}")
		if !strings.Contains(out, "alpha") {
			t.Fatalf("stage: %q", out)
		}
		e.run("show", "beta")
		out = e.tmux("list-panes", "-t", "_ui:0", "-F", "#{@tade_name}")
		if !strings.Contains(out, "beta") || strings.Contains(out, "alpha") {
			t.Fatalf("stage after swap: %q", out)
		}
		if paneOf(e, "alpha") == "" {
			t.Fatal("alpha lost after swap")
		}
	})

	t.Run("AC2_memory_budget", func(t *testing.T) {
		for i := 0; i < 8; i++ {
			e.run("new", "claude", "--name", fmt.Sprintf("load%d", i))
		}
		time.Sleep(3 * time.Second) // let the sidebar poll a few times with ~12 agents
		sbPid := strings.TrimSpace(e.tmux("display-message", "-p", "-t", strings.TrimSpace(e.tmux("show-option", "-gv", "@tade_sidebar")), "#{pane_pid}"))
		srvPid := strings.TrimSpace(e.tmux("display-message", "-p", "#{pid}"))
		rss := func(pid string) int {
			out, _ := exec.Command("ps", "-o", "rss=", "-p", pid).Output()
			n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
			return n
		}
		sb, srv := rss(sbPid), rss(srvPid)
		t.Logf("sidebar RSS %.1f MB, tmux server RSS %.1f MB (%s)", float64(sb)/1024, float64(srv)/1024, runtime.GOOS)
		if sb == 0 || sb > 12*1024 {
			t.Fatalf("sidebar RSS %d KB exceeds 12 MB budget", sb)
		}
		if sb+srv > 20*1024 {
			t.Fatalf("ADE overhead %d KB exceeds 20 MB budget", sb+srv)
		}
		fi, _ := os.Stat(e.bin)
		t.Logf("binary size %.1f MB", float64(fi.Size())/1e6)
		if !strings.Contains(e.run("stats"), "ADE total") {
			t.Fatal("stats output")
		}
	})

	t.Run("AC11_sidebar_keyboard_new_agent_and_preview", func(t *testing.T) {
		sb := strings.TrimSpace(e.tmux("show-option", "-gv", "@tade_sidebar"))
		keys := func(k ...string) {
			e.tmux(append([]string{"send-keys", "-t", sb}, k...)...)
			time.Sleep(150 * time.Millisecond)
		}
		keys("n")
		keys("C-u")
		keys("-l", "muse")
		keys("Enter")
		keys("Enter")
		keys("-l", "kbd")
		keys("Enter")
		keys("Enter")
		eventually(t, "agent created from sidebar", func() bool { return paneOf(e, "kbd") != "" })
		eventually(t, "new agent previewed in stage", func() bool {
			return strings.Contains(e.tmux("list-panes", "-t", "_ui:0", "-F", "#{@tade_name}"), "kbd")
		})
		keys("k")
		keys("k")
		eventually(t, "arrow keys move the preview", func() bool {
			return !strings.Contains(e.tmux("list-panes", "-t", "_ui:0", "-F", "#{@tade_name}"), "kbd")
		})
	})

	t.Run("AC12_link_existing_tmux_sessions_local_and_ssh", func(t *testing.T) {
		// a tmux server tade did not start, like the user's own `tmux new -s work` running claude
		ext := "extsrv" + strconv.Itoa(os.Getpid())
		bindir := filepath.Dir(e.bin)
		run := func(args ...string) string {
			c := exec.Command("tmux", append([]string{"-L", ext}, args...)...)
			c.Env = e.vars
			out, _ := c.CombinedOutput()
			return string(out)
		}
		run("new-session", "-d", "-s", "work", filepath.Join(bindir, "claude"))
		run("select-pane", "-t", "work", "-T", "✳ Claude Code") // what Claude Code sets as the terminal title
		run("new-session", "-d", "-s", "notes", "sh")
		t.Cleanup(func() { run("kill-server") })
		eventually(t, "local/work discovered", func() bool { return strings.Contains(e.run("link"), "local/work") })
		if out := e.run("link"); strings.Contains(out, "local/notes") {
			t.Fatalf("plain shells must not be listed without --all: %s", out)
		}
		if out := e.run("link", "--all"); !strings.Contains(out, "local/notes") {
			t.Fatalf("--all should list shells: %s", out)
		}
		if out := e.run("agents"); !strings.Contains(out, "local/work") {
			t.Fatalf("agents must include linked sessions: %s", out)
		}
		// a tade agent messages the user's own session through the bus
		e.run("send", "local/work", "hello from tade")
		eventually(t, "message reached external pane", func() bool {
			return strings.Contains(run("capture-pane", "-p", "-t", "work"), "got: [tade from you] hello from tade")
		})
		// ask works even though that claude knows nothing about tade (screen diff)
		if out := e.run("ask", "local/work", "ping-42", "--timeout", "20"); !strings.Contains(out, "got: ping-42") {
			t.Fatalf("screen ask: %q", out)
		}
		// open it in the stage: nested attach, the session survives closing the viewer
		e.run("show", "local/work")
		eventually(t, "viewer in stage", func() bool {
			return strings.Contains(e.tmux("list-panes", "-t", "_ui:0", "-F", "#{@tade_link}"), "local/work")
		})
		e.run("kill", "local/work")
		if !strings.Contains(run("ls"), "work") {
			t.Fatal("tade must never kill the user's own session")
		}
		// a second machine over SSH (fake ssh runs the remote command locally)
		fakeSSH := "#!/bin/sh\nwhile [ $# -gt 1 ]; do case $1 in -o) shift 2;; -t) shift;; *) host=$1; shift; break;; esac; done\nexec sh -c \"$*\"\n"
		_ = os.WriteFile(filepath.Join(bindir, "ssh"), []byte(fakeSSH), 0o755)
		if out := e.run("hosts", "add", "mac-mini"); !strings.Contains(out, "added mac-mini") {
			t.Fatalf("hosts add: %s", out)
		}
		if out := e.run("hosts", "test", "mac-mini"); !strings.Contains(out, "✓ ssh login works") || !strings.Contains(out, "running an AI CLI") {
			t.Fatalf("hosts test: %s", out)
		}
		if out := e.run("hosts", "inspect", "ssh mac-mini", "--json"); !strings.Contains(out, `"session": "work"`) || !strings.Contains(out, `"agent": "claude"`) {
			t.Fatalf("hosts inspect: %s", out)
		}
		eventually(t, "remote sessions discovered", func() bool { return strings.Contains(e.run("link"), "mac-mini/work") })
		e.run("send", "mac-mini/work", "hi over ssh")
		eventually(t, "message over ssh", func() bool {
			return strings.Contains(run("capture-pane", "-p", "-t", "work"), "got: [tade from you] hi over ssh")
		})
		sb := strings.TrimSpace(e.tmux("show-option", "-gv", "@tade_sidebar"))
		eventually(t, "sidebar groups linked sessions by machine", func() bool {
			s := e.tmux("capture-pane", "-p", "-t", sb)
			return strings.Contains(s, "LOCAL") && strings.Contains(s, "MAC-MINI · PROTECTED")
		})
	})

	t.Run("AC13_gui_feed_watch_capture_type_key", func(t *testing.T) {
		c := exec.Command(e.bin, "watch")
		c.Env = e.vars
		out, _ := c.StdoutPipe()
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1<<20)
		n, _ := io.ReadAtLeast(out, buf, 50)
		_ = c.Process.Kill()
		_ = c.Wait()
		line := strings.SplitN(string(buf[:n]), "\n", 2)[0]
		var snap struct {
			Server bool `json:"server"`
			Agents []struct {
				Name, Agent, State, Project string
				Ext                         bool
			} `json:"agents"`
		}
		if err := json.Unmarshal([]byte(line), &snap); err != nil || !snap.Server || len(snap.Agents) == 0 {
			t.Fatalf("watch json: %v %q", err, line)
		}
		e.run("type", "beta", "typed from the app")
		eventually(t, "type reached pane", func() bool { return strings.Contains(e.run("capture", "beta"), "got: typed from the app") })
		if a := e.run("capture", "beta", "--ansi", "--lines", "5"); !strings.Contains(a, "typed from the app") {
			t.Fatalf("ansi capture: %q", a)
		}
		e.run("type", "beta", "--raw", "--", "-raw 你好")
		eventually(t, "raw text echoed without Enter", func() bool {
			c := e.run("capture", "beta")
			return strings.Contains(c, "-raw 你好") && !strings.Contains(c, "got: -raw")
		})
		e.run("key", "beta", "Enter")
		eventually(t, "raw text submitted by key", func() bool { return strings.Contains(e.run("capture", "beta"), "got: -raw 你好") })
		e.run("key", "beta", "y", "Enter")
		eventually(t, "key reached pane", func() bool { return strings.Contains(e.run("capture", "beta"), "got: y") })
		e.run("pin", "beta")
		if !strings.Contains(e.run("agents", "--json"), `"pinned": true`) {
			t.Fatal("pin")
		}
	})

	t.Run("AC3_agents_survive_ui_crash", func(t *testing.T) {
		sb := strings.TrimSpace(e.tmux("show-option", "-gv", "@tade_sidebar"))
		pid := strings.TrimSpace(e.tmux("display-message", "-p", "-t", sb, "#{pane_pid}"))
		_ = exec.Command("kill", pid).Run()
		time.Sleep(300 * time.Millisecond)
		if !strings.Contains(e.run("agents"), "alpha") {
			t.Fatal("agents died with the UI")
		}
		e.tmux("respawn-pane", "-k", "-t", sb, e.bin, "_sidebar")
	})
}

// ---- v2 (AC14–AC19) ----

func gitRepoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	for k, v := range files {
		_ = os.WriteFile(filepath.Join(repo, k), []byte(v), 0o644)
	}
	for _, c := range [][]string{{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}, {"add", "-A"}, {"commit", "-q", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, c...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", c, err, out)
		}
	}
	return repo
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestAcceptanceV2(t *testing.T) {
	e := setup(t)
	e.boot()
	bindir := filepath.Dir(e.bin)

	// a tmux server tade did not start, running a claude that is already waiting
	ext := "extsrv2" + strconv.Itoa(os.Getpid())
	extRun := func(args ...string) string {
		c := exec.Command("tmux", append([]string{"-L", ext}, args...)...)
		c.Env = e.vars
		out, _ := c.CombinedOutput()
		return string(out)
	}
	t.Cleanup(func() { extRun("kill-server") })

	t.Run("AC22_title_and_reload", func(t *testing.T) {
		extRun("new-session", "-d", "-s", "titled", filepath.Join(bindir, "claude"), "X")
		extRun("select-pane", "-t", "titled", "-T", "✳ Claude Code · Fix login bug")
		eventually(t, "title in link table", func() bool {
			o := e.run("link")
			return strings.Contains(o, "TITLE") && strings.Contains(o, "Fix login bug") && !strings.Contains(o, "✳")
		})
		if !strings.Contains(e.run("agents", "--json"), `"title": "Claude Code · Fix login bug"`) {
			t.Fatal("agents --json has no title")
		}
		if !strings.Contains(e.run("hosts", "inspect", "--json"), `"title": "Claude Code · Fix login bug"`) {
			t.Fatal("hosts inspect --json has no title")
		}
		if !strings.Contains(e.run("stats"), "linked: ") {
			t.Fatal("stats has no linked section")
		}
		e.run("new", "claude", "--name", "survivor")
		sb := strings.TrimSpace(e.tmux("show-option", "-gv", "@tade_sidebar"))
		before := strings.TrimSpace(e.tmux("display-message", "-p", "-t", sb, "#{pane_pid}"))
		agentPid := strings.TrimSpace(e.tmux("display-message", "-p", "-t", paneOf(e, "survivor"), "#{pane_pid}"))
		if out := e.run("reload"); !strings.Contains(out, "reloaded") {
			t.Fatalf("reload: %s", out)
		}
		eventually(t, "sidebar restarted", func() bool {
			now := strings.TrimSpace(e.tmux("display-message", "-p", "-t", sb, "#{pane_pid}"))
			return now != "" && now != before
		})
		if !strings.Contains(e.run("agents"), "survivor") {
			t.Fatal("agent lost on reload")
		}
		if now := strings.TrimSpace(e.tmux("display-message", "-p", "-t", paneOf(e, "survivor"), "#{pane_pid}")); now != agentPid {
			t.Fatalf("agent process restarted: %s -> %s", agentPid, now)
		}
		e.run("kill", "survivor")
	})

	t.Run("AC23_context_monitor", func(t *testing.T) {
		extRun("new-session", "-d", "-s", "ctxline", filepath.Join(bindir, "claude"), "STATUSLINE")
		extRun("select-pane", "-t", "ctxline", "-T", "✳ Claude Code")
		eventually(t, "ctx in agents --json", func() bool {
			o := e.run("agents", "--json")
			return strings.Contains(o, `"pct": 29`) && strings.Contains(o, `"cost": 42.12`) && strings.Contains(o, `"source": "statusline"`) && strings.Contains(o, `"weekly": 68`)
		})
		o := e.run("ctx")
		if !strings.Contains(o, "local/ctxline") || !strings.Contains(o, "29%") || !strings.Contains(o, "$42.12") || !strings.Contains(o, "statusline") || !strings.Contains(o, "total cost: $42.12") {
			t.Fatalf("tade ctx: %s", o)
		}
		if j := e.run("ctx", "--json"); !strings.Contains(j, `"pct":29`) {
			t.Fatalf("tade ctx --json: %s", j)
		}
		extRun("kill-session", "-t", "ctxline")
	})

	t.Run("AC14_alerts", func(t *testing.T) {
		extRun("new-session", "-d", "-s", "linkedwait", filepath.Join(bindir, "claude"), "ASKPERM")
		extRun("select-pane", "-t", "linkedwait", "-T", "✳ Claude Code")
		eventually(t, "linked discovered", func() bool { return strings.Contains(e.run("link"), "local/linkedwait") })
		e.run("new", "claude", "--name", "calm")
		out := filepath.Join(t.TempDir(), "alerts.txt")
		c := exec.Command(e.bin, "alerts", "--interval", "300ms", "--cmd", `echo "$TADE_AGENT $TADE_STATE $TADE_HOST" >> `+out)
		c.Env = e.vars
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		stop := func() { _ = c.Process.Kill(); _ = c.Wait() }
		defer stop()
		time.Sleep(1500 * time.Millisecond) // baseline: existing waiting linked session must stay silent
		e.run("new", "claude", "--name", "needy", "--model", "ASKPERM")
		e.run("-p", "ok", "--agent", "grok", "--bg")
		e.run("-p", "FAIL", "--agent", "grok", "--bg")
		read := func() string { b, _ := os.ReadFile(out); return string(b) }
		eventually(t, "waiting + done + error alerts", func() bool {
			s := read()
			return strings.Contains(s, "needy waiting local") && strings.Contains(s, " done local") && strings.Contains(s, " error local")
		})
		time.Sleep(2 * time.Second) // many polls later: still exactly once each
		got := lines(read())
		if len(got) != 3 {
			t.Fatalf("want exactly 3 alerts (waiting, done, error), got %q", got)
		}
		if strings.Contains(read(), "linkedwait") || strings.Contains(read(), "calm") {
			t.Fatalf("unchanged states must not alert: %q", got)
		}
		stop()
		time.Sleep(300 * time.Millisecond) // let an in-flight --cmd finish before the temp dir goes away
		// --once exits by itself after the first transition
		done := make(chan string, 1)
		go func() { done <- e.run("alerts", "--once", "--interval", "200ms", "--timeout", "30", "--cmd", "true") }()
		time.Sleep(1200 * time.Millisecond)
		e.run("new", "codex", "--name", "needy2", "--model", "ASKPERM")
		select {
		case o := <-done:
			if !strings.Contains(o, "needy2 waiting") {
				t.Fatalf("--once output: %q", o)
			}
		case <-time.After(25 * time.Second):
			t.Fatal("alerts --once did not exit")
		}
	})

	t.Run("AC15_wall", func(t *testing.T) {
		rows := func() []map[string]any {
			var r []map[string]any
			_ = json.Unmarshal([]byte(e.run("agents", "--json")), &r)
			return r
		}
		want := len(rows())
		if want < 4 {
			t.Fatalf("need agents for the wall, have %d", want)
		}
		if out := e.run("wall"); !strings.Contains(out, "wall: "+strconv.Itoa(want)+" panes") {
			t.Fatalf("wall output %q (want %d)", out, want)
		}
		ps := lines(e.tmux("list-panes", "-t", "_wall:wall", "-F", "#{pane_title}|#{pane_start_command}"))
		if len(ps) != want {
			t.Fatalf("wall has %d panes, want %d: %q", len(ps), want, ps)
		}
		found := false
		for _, p := range ps {
			if strings.HasPrefix(p, "local/linkedwait|") {
				found = true
				if !strings.Contains(p, "'attach' '-r'") {
					t.Fatalf("linked pane must attach read-only: %s", p)
				}
			}
		}
		if !found {
			t.Fatalf("linked session missing from wall: %q", ps)
		}
		if n := len(lines(e.tmux("list-windows", "-t", "_wall"))); n != 1 {
			t.Fatalf("wall must be one window, got %d", n)
		}
		if !strings.Contains(extRun("ls"), "linkedwait") {
			t.Fatal("wall must not touch the linked session")
		}
		if out := e.run("wall", "--host", "local"); !strings.Contains(out, "wall:") {
			t.Fatalf("wall --host local: %s", out)
		}
	})

	t.Run("AC16_restore", func(t *testing.T) {
		repo := gitRepoWith(t, map[string]string{"a.txt": "1\n"})
		e.run("new", "claude", "--name", "r-main", "--dir", repo)
		e.run("new", "dev", "--name", "r-tree", "--dir", repo, "--worktree")
		e.run("new", "grok", "--name", "r-grok", "--dir", t.TempDir())
		e.run("pin", "r-grok")
		if out := e.run("save"); !strings.Contains(out, "saved") {
			t.Fatalf("save: %s", out)
		}
		type row struct {
			Name, Agent, Model, Dir, Worktree string
			Pinned                            bool
		}
		snapshot := func() map[string]row {
			var rs []row
			_ = json.Unmarshal([]byte(e.run("agents", "--json")), &rs)
			m := map[string]row{}
			for _, r := range rs {
				if strings.HasPrefix(r.Name, "r-") {
					m[r.Name] = r
				}
			}
			return m
		}
		before := snapshot()
		if len(before) != 3 {
			t.Fatalf("before: %v", before)
		}
		e.run("kill-server")
		time.Sleep(500 * time.Millisecond)
		if out := e.run("restore"); !strings.Contains(out, "restored") {
			t.Fatalf("restore: %s", out)
		}
		after := snapshot()
		for n, b := range before {
			if a, ok := after[n]; !ok || a != b {
				t.Fatalf("%s: before %+v after %+v", n, b, after[n])
			}
		}
		eventually(t, "claude resumes with --continue", func() bool {
			return strings.Contains(e.run("capture", "r-main"), "--continue")
		})
		if strings.Contains(e.run("capture", "r-grok"), "--continue") {
			t.Fatal("--continue is claude-only")
		}
	})

	t.Run("AC17_fanout", func(t *testing.T) {
		repo := gitRepoWith(t, map[string]string{"a.txt": "1\n"})
		out := e.run("fanout", "FANOUT make a file", "--agents", "claude,codex,grok", "--dir", repo)
		m := regexp.MustCompile(`fanout (\S+): 3 runs`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("fanout output: %s", out)
		}
		id := m[1]
		wts, _ := filepath.Glob(filepath.Join(e.home, "wt", filepath.Base(repo), "fan-"+id+"-*"))
		if len(wts) != 3 {
			t.Fatalf("want 3 worktrees, got %v\n%s", wts, out)
		}
		br, _ := exec.Command("git", "-C", repo, "branch", "--list", "tade/fan-"+id+"-*").Output()
		if len(lines(string(br))) != 3 {
			t.Fatalf("want 3 branches: %s", br)
		}
		cmp := e.run("compare", id)
		for _, f := range []string{"out-claude.txt", "out-codex.txt", "out-grok.txt"} {
			if !strings.Contains(cmp, f) {
				t.Fatalf("compare lacks %s:\n%s", f, cmp)
			}
		}
		var js struct {
			Runs []struct {
				Run      int
				Agent    string
				Exit     int
				Seconds  float64
				Files    int
				State    string
				Diffstat string
			}
		}
		if err := json.Unmarshal([]byte(e.run("compare", id, "--json")), &js); err != nil || len(js.Runs) != 3 {
			t.Fatalf("compare --json: %v", err)
		}
		for _, r := range js.Runs {
			if r.Files != 1 || r.State != "done" || r.Exit != 0 {
				t.Fatalf("run %+v", r)
			}
		}
		if out := e.run("pick", id, "2"); !strings.Contains(out, "merged tade/fan-"+id+"-2") {
			t.Fatalf("pick: %s", out)
		}
		if _, err := os.Stat(filepath.Join(repo, "out-codex.txt")); err != nil {
			t.Fatal("picked run 2 (codex) must be merged into the repo")
		}
		if _, err := os.Stat(filepath.Join(repo, "out-claude.txt")); err == nil {
			t.Fatal("unpicked run leaked into the repo")
		}
		// --n: more runs than agents wraps around
		out = e.run("fanout", "FANOUT again", "--agents", "claude", "--n", "2", "--dir", repo)
		if !strings.Contains(out, ": 2 runs") {
			t.Fatalf("--n: %s", out)
		}
	})

	t.Run("AC18_review", func(t *testing.T) {
		repo := gitRepoWith(t, map[string]string{"a.txt": "one\ntwo\nthree\n"})
		e.run("new", "dev", "--name", "rv", "--dir", repo, "--worktree")
		wt := filepath.Join(e.home, "wt", filepath.Base(repo), "rv")
		_ = os.WriteFile(filepath.Join(wt, "a.txt"), []byte("one\nTWO\nthree\n"), 0o644)
		_ = os.WriteFile(filepath.Join(wt, "new.txt"), []byte("x\ny\n"), 0o644)
		txt := e.run("review", "rv")
		if !strings.Contains(txt, "    2 - two") || !strings.Contains(txt, "    2 + TWO") || !strings.Contains(txt, "    1 + x") {
			t.Fatalf("review text:\n%s", txt)
		}
		var js struct {
			Files []struct {
				File  string
				Lines []struct {
					N    int
					Kind string
					Text string
				}
			}
		}
		if err := json.Unmarshal([]byte(e.run("review", "rv", "--json")), &js); err != nil || len(js.Files) != 2 {
			t.Fatalf("review --json: %v", err)
		}
		ok := false
		for _, f := range js.Files {
			for _, l := range f.Lines {
				ok = ok || (f.File == "a.txt" && l.N == 2 && l.Kind == "+" && l.Text == "TWO")
			}
		}
		if !ok {
			t.Fatalf("json lines: %+v", js)
		}
		e.run("note", "rv", "a.txt:2", "use a named constant")
		if in := e.run("inbox", "rv"); !strings.Contains(in, "REVIEW a.txt:2 use a named constant") {
			t.Fatalf("inbox: %s", in)
		}
		eventually(t, "note typed into pane", func() bool {
			return strings.Contains(e.run("capture", "rv"), "got: [tade from you] REVIEW a.txt:2 use a named constant")
		})
		if out := e.run("note", "rv", "nolocation", "x"); !strings.Contains(out, "tade:") {
			t.Fatalf("bad location must be rejected: %s", out)
		}
	})

	t.Run("AC19_commit", func(t *testing.T) {
		repo := gitRepoWith(t, map[string]string{"a.txt": "1\n"})
		e.run("new", "dev", "--name", "cm", "--dir", repo, "--worktree")
		wt := filepath.Join(e.home, "wt", filepath.Base(repo), "cm")
		if out := e.run("commit", "cm"); !strings.Contains(out, "nothing to commit") {
			t.Fatalf("clean tree: %s", out)
		}
		_ = os.WriteFile(filepath.Join(wt, "b.txt"), []byte("new\n"), 0o644)
		out := e.run("commit", "cm", "--push=false")
		if !strings.Contains(out, "feat: fake commit from claude") || !strings.Contains(out, "not pushed") {
			t.Fatalf("commit: %s", out)
		}
		if subj, _ := exec.Command("git", "-C", wt, "log", "-1", "--format=%s").Output(); strings.TrimSpace(string(subj)) != "feat: fake commit from claude" {
			t.Fatalf("subject %q", subj)
		}
		if st, _ := exec.Command("git", "-C", wt, "status", "--porcelain").Output(); strings.TrimSpace(string(st)) != "" {
			t.Fatalf("tree not clean: %s", st)
		}
		if n, _ := exec.Command("git", "-C", wt, "rev-list", "--count", "HEAD").Output(); strings.TrimSpace(string(n)) != "2" {
			t.Fatalf("commit count %s", n)
		}
		if r, _ := exec.Command("git", "-C", wt, "remote").Output(); strings.TrimSpace(string(r)) != "" {
			t.Fatal("no remote expected")
		}
		// linked sessions are never committed into
		if out := e.run("commit", "local/linkedwait"); !strings.Contains(out, "read-only") {
			t.Fatalf("linked commit must be refused: %s", out)
		}
	})
}
