package main

// AC-LINKSTOP. Fake agents live on throwaway tmux sockets in a private TMUX_TMPDIR; only processes started
// here are ever stopped.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TADE_TEST_FAKE_SERVER=<n>:<file> makes the test binary a fake `claude remote-control`: it starts n fake
// sdk-cli children, writes their pids to file and ends them when it gets SIGTERM.
func init() {
	n, file, ok := strings.Cut(os.Getenv("TADE_TEST_FAKE_SERVER"), ":")
	if !ok || os.Getenv("TADE_TEST_FAKE_CLAUDE") != "" {
		return
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	self, _ := os.Executable()
	var kids []*exec.Cmd
	var pids []string
	count, _ := strconv.Atoi(n)
	for i := 0; i < count; i++ {
		c := exec.Command(self)
		c.Args = []string{"claude", "--print", "--sdk-url", "x"}
		c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
		if c.Start() == nil {
			kids = append(kids, c)
			pids = append(pids, strconv.Itoa(c.Process.Pid))
		}
	}
	_ = os.WriteFile(file+".tmp", []byte(strings.Join(pids, " ")), 0o600)
	_ = os.Rename(file+".tmp", file)
	<-ch
	for _, c := range kids {
		_ = c.Process.Signal(syscall.SIGTERM)
		_ = c.Wait()
	}
	os.Exit(0)
}

type linkEnv struct {
	*env
	dir, sess, claude string
}

// newLinkEnv: a tade binary, a private tmux dir and session dir, and a fake claude.
func newLinkEnv(t *testing.T) *linkEnv {
	e := setup(t)
	dir, err := os.MkdirTemp("", "ls") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	// runs before the cleanup of setup, which then could no longer find the server: stop it here first
	t.Cleanup(func() { e.run("kill-server"); os.RemoveAll(dir) })
	sess := filepath.Join(dir, "sessions")
	_ = os.MkdirAll(sess, 0o700)
	e.vars = append(e.vars, "TMUX_TMPDIR="+dir, "TADE_TMUX_DIR="+filepath.Join(dir, "tmux-"+strconv.Itoa(os.Getuid())), "HOME="+dir, "CLAUDE_CONFIG_DIR="+filepath.Join(dir, "cfg"),
		"TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+filepath.Join(dir, "projects"))
	return &linkEnv{env: e, dir: dir, sess: sess, claude: fakeClaudeBin(t, dir)}
}

func (e *linkEnv) ext(sock string, args ...string) string {
	c := exec.Command("tmux", append([]string{"-L", sock}, args...)...)
	c.Env = e.vars
	out, _ := c.CombinedOutput()
	return strings.TrimSpace(string(out))
}

// start runs a shell in session name of its own tmux server; in it, the fake agent with the given env and args,
// and after it a shell that stays.
func (e *linkEnv) start(sock, name, envs, args string) {
	e.t.Helper()
	e.ext(sock, "new-session", "-d", "-x", "100", "-y", "30", "-s", name, "sh", "-c",
		envs+" "+e.claude+" "+args+"; echo back-in-shell; exec cat")
	e.ext(sock, "select-pane", "-t", name, "-T", "✳ Claude Code")
	e.t.Cleanup(func() { e.ext(sock, "kill-server") })
}

func (e *linkEnv) server(sock, name string, names ...string) []int {
	e.t.Helper()
	file := filepath.Join(e.dir, sock+".pids")
	e.start(sock, name, fmt.Sprintf("TADE_TEST_FAKE_SERVER=%d:%s", len(names), file), "remote-control")
	var pids []int
	eventually(e.t, "fake server up", func() bool {
		b, err := os.ReadFile(file)
		if err != nil {
			return false
		}
		for _, f := range strings.Fields(string(b)) {
			n, _ := strconv.Atoi(f)
			pids = append(pids, n)
		}
		return true
	})
	pane := e.ext(sock, "list-panes", "-t", name, "-F", "#{pane_id}")
	for i, pid := range pids {
		b, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": fmt.Sprintf("%08d-1111-4222-8333-%012d", pid, pid),
			"cwd": "/work/app", "name": names[i], "kind": "interactive", "entrypoint": "sdk-cli", "status": "busy",
			"bridgeSessionId": fmt.Sprintf("session_fake%08d", pid), "tmux": name + ":@0." + pane, "updatedAt": time.Now().UnixMilli()})
		_ = os.WriteFile(filepath.Join(e.sess, strconv.Itoa(pid)+".json"), b, 0o600)
	}
	return pids
}

type linkRow struct {
	Name, State, Attention string
	Server, Hidden         bool
	Children               *int
}

func (e *linkEnv) rows() map[string]linkRow {
	e.t.Helper()
	out := e.run("agents", "--json")
	var rows []linkRow
	if i := strings.IndexByte(out, '['); i < 0 || json.Unmarshal([]byte(out[i:]), &rows) != nil {
		e.t.Fatalf("agents --json: %s", out)
	}
	m := map[string]linkRow{}
	for _, r := range rows {
		m[r.Name] = r
	}
	return m
}

func (e *linkEnv) listed(name string) {
	e.t.Helper()
	eventually(e.t, name+" listed", func() bool { return strings.Contains(e.run("link"), name) })
}

func TestLinkStopServerAndKill(t *testing.T) {
	e := newLinkEnv(t)
	a, b := "lsa"+strconv.Itoa(os.Getpid()), "lsb"+strconv.Itoa(os.Getpid())
	kids := e.server(a, "work", "Fix login", "Add search")
	e.server(b, "work", "Third")
	first, second := "local/work:0.0", "local/work:0.0@"+b
	e.listed(second)

	rows := e.rows()
	for name, want := range map[string]int{first: 2, second: 1} {
		r := rows[name]
		if !r.Server || r.Children == nil || *r.Children != want || r.State != "idle" || r.Attention != "idle" {
			t.Fatalf("%s: %+v children=%v", name, r, r.Children)
		}
	}
	if out := e.run("agents"); !strings.Contains(out, "Connection · 2 conversations") {
		t.Fatalf("table: %s", out)
	}
	pid := func() string { return e.ext(a, "list-panes", "-t", "work", "-F", "#{pane_pid}") }
	shell := pid()

	if out := e.run("kill", first); !strings.Contains(out, "not killing") || !strings.Contains(out, "tade close "+first) {
		t.Fatalf("plain kill: %s", out)
	}
	ask := e.run("kill", "--linked", first)
	for _, want := range []string{`Stop the connection "work:0.0" on `, "2 conversations running through it stop too: Add search, Fix login.",
		"can not start new ones there until `claude remote-control` runs again.", "Nothing was stopped"} {
		if !strings.Contains(ask, want) {
			t.Fatalf("question lacks %q: %s", want, ask)
		}
	}
	if out := e.run("kill", "--linked", first, second, "--yes"); !strings.Contains(out, "one agent at a time") {
		t.Fatalf("two at once: %s", out)
	}
	if out := e.run("kill", "--linked", first, "--yes", "--pid", "1"); !strings.Contains(out, "nothing changed") {
		t.Fatalf("another pid than asked about: %s", out)
	}
	if !pidAlive(kids[0]) || e.ext(a, "capture-pane", "-p", "-t", "work") != "" {
		t.Fatal("something was stopped before --yes")
	}
	var j struct {
		Question string
		Pid      int
	}
	if err := json.Unmarshal([]byte(e.run("kill", "--linked", "--json", first)), &j); err != nil || j.Pid <= 0 || j.Question == "" {
		t.Fatalf("json question: %v %+v", err, j)
	}
	if out := e.run("kill", "--linked", first, "--yes", "--pid", strconv.Itoa(j.Pid)); !strings.Contains(out, "stopped "+first) {
		t.Fatalf("stop: %s", out)
	}
	eventually(t, "shell is back", func() bool { return strings.Contains(e.ext(a, "capture-pane", "-p", "-t", "work"), "back-in-shell") })
	if pidAlive(j.Pid) || pid() != shell || !strings.Contains(e.ext(a, "ls"), "work") {
		t.Fatal("only the agent's process may end; shell and session stay")
	}
}

// inProcess finds a discovered pane from this process, with the test's environment.
func (e *linkEnv) inProcess(name string) Pane {
	e.t.Helper()
	for _, v := range e.vars {
		k, val, _ := strings.Cut(v, "=")
		switch k {
		case "TMUX_TMPDIR", "TADE_TMUX_DIR", "TADE_HOME", "TADE_SOCKET", "HOME", "CLAUDE_CONFIG_DIR", "TADE_CLAUDE_SESSIONS", "TADE_CLAUDE_PROJECTS":
			e.t.Setenv(k, val)
		}
	}
	var p Pane
	eventually(e.t, name+" found", func() bool {
		var ok bool
		p, ok = findAgent(name)
		return ok
	})
	return p
}

func TestLinkStopChecksAndStubborn(t *testing.T) {
	e := newLinkEnv(t)
	sock := "lsc" + strconv.Itoa(os.Getpid())
	e.start(sock, "stubborn", "TADE_TEST_FAKE_CLAUDE=ignore", "")
	p := e.inProcess("local/stubborn")
	var pl *stopPlan
	eventually(t, "agent process found", func() bool {
		var err error
		pl, err = prepareStop(p)
		return err == nil
	})
	t.Cleanup(func() { _ = syscall.Kill(pl.proc.pid, syscall.SIGKILL) }) // our own fake: it ignores SIGTERM
	if !strings.Contains(pl.Question, "tade did not start it") || !strings.Contains(pl.Question, "Past conversations") {
		t.Fatalf("claude question: %s", pl.Question)
	}

	for what, change := range map[string]func(*stopPlan){
		"start time": func(c *stopPlan) { c.lstart = "Mon Jan 1 00:00:00 2001" },
		"pane":       func(c *stopPlan) { c.panePID++ },
		"pid":        func(c *stopPlan) { c.proc.pid = os.Getpid() },
	} {
		c := *pl
		change(&c)
		if err := runStop(&c); err == nil || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// the session file names another start time: the process is not the one it describes
	sf := sfx(pl.proc.pid, sidA, "", "interactive", "cli", time.Now())
	sf.ProcStart = "Mon Jan 1 00:00:00 2001"
	writeSessFile(t, e.sess, sf)
	if err := runStop(pl); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("session file start: %v", err)
	}
	_ = os.Remove(filepath.Join(e.sess, strconv.Itoa(pl.proc.pid)+".json"))

	oldW, oldP := protWait, protPoll
	protWait, protPoll = 400*time.Millisecond, 50*time.Millisecond
	defer func() { protWait, protPoll = oldW, oldP }()
	if err := runStop(pl); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("stubborn: %v", err)
	}
	if !pidAlive(pl.proc.pid) {
		t.Fatal("a process that ignores SIGTERM must be left alone")
	}
}

// The etime table (cost runs: watch, sidebar) must not disturb the list of pids under a server.
func TestLinkStopServerPidsInCostRun(t *testing.T) {
	ps := "    1     0 -zsh\n  100     1 -zsh\n  101   100 claude remote-control\n  102   101 claude --print --sdk-url x\n" +
		"  103   102 bash -c ls\n  104   101 claude --print --sdk-url y"
	_, meta := runCtxScriptWithPS(t, t.TempDir(), ps, []ctxReq{{0, "claude", "/w", 100}})
	if meta[0].How != "remote-control" || meta[0].RCPids != "102 104" {
		t.Fatalf("%+v", meta[0])
	}
}

func TestLinkStopPickAndWords(t *testing.T) {
	pp := parsePaneProcs("U|501\nP|%1|100\nP|%2|200\n100 1 501 -zsh\n101 100 501 claude\n102 101 501 claude -p sub\n"+
		"200 1 501 -zsh\n201 200 501 node /usr/lib/node_modules/@google/gemini-cli/dist/index.js\n202 201 501 sh -c gemini --help", "%2")
	if pp.uid != 501 || pp.panePID != 200 {
		t.Fatalf("%+v", pp)
	}
	if p, _, ok := agentProc("gemini", pp); !ok || p.pid != 201 {
		t.Fatalf("node CLI: %+v %v", p, ok)
	}
	pp.panePID = 100
	if p, tree, ok := agentProc("claude", pp); !ok || p.pid != 101 || len(tree) != 2 {
		t.Fatalf("topmost: %+v %v", p, ok)
	}
	two := parsePaneProcs("U|1\nP|%1|100\n100 1 1 -zsh\n101 100 1 codex\n102 100 1 codex", "%1")
	if _, _, ok := agentProc("codex", two); ok {
		t.Fatal("two agents in one pane can not be told apart")
	}
	if q := stopQuestion("codex", "w", "mini", false, nil, false); !strings.HasPrefix(q, `Stop "w" on mini? tade did not start it.`) || !strings.Contains(q, "whether codex can continue it later") {
		t.Fatal(q)
	}
	if q := stopQuestion("claude", "w", "mini", true, nil, false); !strings.Contains(q, "Conversations running through it stop too.") {
		t.Fatal(q)
	}
	srv := Ctx{Source: "remote-control", RCPids: "7 8"}
	rows := []remoteRow{{Pid: 7}, {Pid: 8, rawHost: "mini"}, {Pid: 9}}
	if n := childCount(Pane{}, srv, rows, map[string]bool{"": true}); n == nil || *n != 1 {
		t.Fatalf("children: %v", n)
	}
	if n := childCount(Pane{Host: "mini"}, srv, rows, map[string]bool{"": true}); n != nil {
		t.Fatalf("unread host must be unknown, got %d", *n)
	}
	if connWords(nil) != "Connection" || connShort(nil) != "link" {
		t.Fatal("unknown words")
	}
	if st := toRow(Pane{}, Waiting, srv); st.State != "idle" || st.Attention != "idle" || !st.Server || st.Ctx.RCPids != "" {
		t.Fatalf("a connection never needs you: %+v", st)
	}
}

const fakeSSHScript = "#!/bin/sh\nwhile [ $# -gt 1 ]; do case $1 in -o) shift 2;; -t) shift;; *) host=$1; shift; break;; esac; done\n" +
	"[ -f \"$(dirname \"$0\")/down\" ] && exit 255\nexec sh -c \"$*\"\n"

func TestLinkStopRemoteAndHide(t *testing.T) {
	e := newLinkEnv(t)
	bindir := filepath.Dir(e.bin)
	_ = os.WriteFile(filepath.Join(bindir, "ssh"), []byte(fakeSSHScript), 0o755)
	sock := "lsd" + strconv.Itoa(os.Getpid())
	e.start(sock, "far", "TADE_TEST_FAKE_CLAUDE=term", "")
	if out := e.run("hosts", "add", "mac-mini"); !strings.Contains(out, "added") {
		t.Fatal(out)
	}
	e.listed("mac-mini/far")

	// hide: by host, socket, pane and first pid; nothing is stopped
	if out := e.run("hide", "mac-mini/far"); !strings.Contains(out, "hidden mac-mini/far") {
		t.Fatal(out)
	}
	hfile := filepath.Join(e.home, "hidden.json")
	if fi, err := os.Stat(hfile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("hidden.json: %v", err)
	}
	if out := e.run("agents"); strings.Contains(out, "mac-mini/far") || !strings.Contains(out, "1 hidden (tade hide --list)") || !strings.Contains(out, "local/far") {
		t.Fatalf("table: %s", out)
	}
	if r := e.rows()["mac-mini/far"]; !r.Hidden {
		t.Fatalf("json keeps it, marked: %+v", r)
	}
	if out := e.run("hide", "--list"); !strings.Contains(out, "mac-mini/far") {
		t.Fatal(out)
	}
	before, _ := os.ReadFile(hfile)
	st, _ := os.Stat(hfile)
	_ = os.WriteFile(filepath.Join(bindir, "down"), nil, 0o600) // unreachable host
	e.run("agents")
	if after, _ := os.ReadFile(hfile); string(after) != string(before) {
		t.Fatalf("an unreachable host keeps its entries: %s", after)
	}
	_ = os.Remove(filepath.Join(bindir, "down"))
	e.run("agents")
	if st2, _ := os.Stat(hfile); !st2.ModTime().Equal(st.ModTime()) {
		t.Fatal("hidden.json rewritten without a change")
	}
	if out := e.run("unhide", "mac-mini/far"); !strings.Contains(out, "shown again: 1") {
		t.Fatal(out)
	}
	e.run("hide", "mac-mini/far")
	if out := e.run("unhide", "--all"); !strings.Contains(out, "shown again: 1") {
		t.Fatal(out)
	}

	// stop over ssh
	eventually(t, "stopped over ssh", func() bool {
		return strings.Contains(e.run("kill", "--linked", "mac-mini/far", "--yes"), "stopped mac-mini/far")
	})
	eventually(t, "shell is back", func() bool { return strings.Contains(e.ext(sock, "capture-pane", "-p", "-t", "far"), "back-in-shell") })

	// a new first process in the same pane is not hidden, and the old entry goes
	e.run("hide", "mac-mini/far")
	old := e.ext(sock, "list-panes", "-t", "far", "-F", "#{pane_pid}")
	e.ext(sock, "respawn-pane", "-k", "-t", "far", "sh", "-c", "TADE_TEST_FAKE_CLAUDE=term "+e.claude+"; exec cat")
	eventually(t, "old entry dropped", func() bool {
		r := e.rows()["mac-mini/far"]
		b, _ := os.ReadFile(hfile)
		return r.Name != "" && !r.Hidden && !strings.Contains(string(b), `"pid":`+old+`,`)
	})
}

func TestLinkStopHiddenNeverAlerts(t *testing.T) {
	e := newLinkEnv(t)
	sock := "lse" + strconv.Itoa(os.Getpid())
	e.ext(sock, "new-session", "-d", "-x", "100", "-y", "30", "-s", "quiet", "sh", "-c", "read x; echo 'Continue? (y/n)'; exec cat")
	e.ext(sock, "select-pane", "-t", "quiet", "-T", "✳ Claude Code")
	t.Cleanup(func() { e.ext(sock, "kill-server") })
	e.run("new", "claude", "--name", "boot") // alerts needs tade's own server
	e.listed("local/quiet")
	if out := e.run("hide", "local/quiet"); !strings.Contains(out, "hidden") {
		t.Fatal(out)
	}
	c := exec.Command(e.bin, "alerts", "--once", "--interval", "200ms", "--timeout", "4", "--cmd", "true")
	c.Env = e.vars
	var out strings.Builder
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	e.ext(sock, "send-keys", "-t", "quiet", "Enter")
	_ = c.Wait()
	if strings.Contains(out.String(), "local/quiet") {
		t.Fatalf("a hidden agent alerted: %s", out.String())
	}
}

func TestLinkStopSidebar(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	p := Pane{Ext: true, Name: "mini/work", Kind: "claude", ID: "%1", Sock: "/x/default", Host: "mini", PID: 9, Dir: "/work/app"}
	s := &Sidebar{w: 40, h: 30, states: map[string]State{p.key(): Waiting}, ctxs: map[string]Ctx{}, tr: newTracker(),
		collapsed: map[string]bool{}, ext: []Pane{p}, read: map[string]bool{"mini": true}, curID: p.key()}
	text := func() string {
		var b strings.Builder
		for _, r := range s.rows {
			b.WriteString(r.text + " " + r.key + "\n")
		}
		return b.String()
	}
	s.ctxs[p.key()] = Ctx{Source: "remote-control", Pct: -1, Cost: -1}
	s.build()
	if got := text(); !strings.Contains(got, "link 0") || strings.Contains(got, "NEEDS YOU") {
		t.Fatalf("connection row: %s", got)
	}
	s.handle("x")
	q := strings.Join(s.questionLines(40, 20), "\n")
	if s.askX == nil || !strings.Contains(q, "work was not started by tade:") || !strings.Contains(q, "v close viewer · h remove · c close") {
		t.Fatalf("x: %q", q)
	}
	s.handle("h")
	if !strings.Contains(text(), "1 hidden") || strings.Contains(text(), "link 0") || len(s.all()) != 0 {
		t.Fatalf("after hide: %s", text())
	}
	for i, r := range s.rows {
		if r.gkey == "hidden" {
			s.cur = i
		}
	}
	s.handle("enter")
	for i, r := range s.rows {
		if r.kind == rHidden {
			s.cur = i
		}
	}
	if !strings.Contains(text(), "Show") {
		t.Fatalf("names: %s", text())
	}
	s.handle("enter")
	if len(loadHidden()) != 0 || len(s.all()) != 1 {
		t.Fatal("Show must unhide")
	}
	s.confirm = &closePlan{typ: rowLinked, pane: p, ask: true, question: stopQuestion("claude", "work", "mini", false, nil, false)}
	lines := s.questionLines(34, 20)
	if len(lines) < 3 || !strings.Contains(lines[len(lines)-1], "y/N") {
		t.Fatalf("question: %q", lines)
	}
	for _, l := range lines {
		if displayWidth(l) > 34 {
			t.Fatalf("too wide: %q", l)
		}
	}
	s.handle("enter") // anything but y is no
	if s.confirm != nil || !strings.Contains(s.msg, "nothing was closed") {
		t.Fatalf("enter must not stop: %q", s.msg)
	}
}

func TestLinkStopSwiftSource(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile("mac/Sources/Tade/" + f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	engine, side, views := read("Engine.swift"), read("Sidebar.swift"), read("Views.swift")
	for _, w := range []struct{ file, text string }{
		{side, `Button("Disconnect…", role: .destructive) { engine.close(agent) }`},
		{side, `Button("Show") { engine.unhide(agent) }`},
		{side, `title: "Hidden (\(hiddenCount))"`},
		{views, `Label("Disconnect…", systemImage: "xmark.circle")`},
		{views, `This lets your phone and Claude projects start conversations on \(place). The conversations are listed under Elsewhere and Claude projects.`},
		{engine, `let cancel = alert.addButton(withTitle: "Cancel")`},
		{engine, `cancel.keyEquivalent = "\r"`},
		{engine, `let next: [Agent] = listed.filter { $0.hidden != true }`},
		{engine, `["close", target.ref, "--yes", "--json"]`},
	} {
		if !strings.Contains(w.file, w.text) {
			t.Errorf("Swift sources lack %q", w.text)
		}
	}
	if strings.Index(engine, `addButton(withTitle: "Cancel")`) > strings.Index(engine, `addButton(withTitle: button)`) {
		t.Error("Cancel must be the first button")
	}
}

// A server is a server from the first snapshot that lists it: never an ordinary agent until the first read.
func TestLinkStopServerFromFirstSnapshot(t *testing.T) {
	e := newLinkEnv(t)
	sock := "lsf" + strconv.Itoa(os.Getpid())
	e.server(sock, "work", "Fix login")
	name := "local/work"
	e.listed(name)

	c := exec.Command(e.bin, "watch", "--interval", "0.5")
	c.Env = e.vars
	in, _ := c.StdinPipe()
	out, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); _ = c.Process.Kill(); _ = c.Wait() }()
	stop := time.AfterFunc(20*time.Second, func() { _ = c.Process.Kill() })
	defer stop.Stop()
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 1<<22)
	found := false
	for !found && sc.Scan() {
		var snap struct{ Agents []linkRow }
		if err := json.Unmarshal(sc.Bytes(), &snap); err != nil {
			t.Fatal(err)
		}
		for _, r := range snap.Agents {
			if r.Name != name {
				continue
			}
			if found = true; !r.Server || r.State != "idle" {
				t.Fatalf("watch, first snapshot with the pane: %+v", r)
			}
		}
	}
	if !found {
		t.Fatal("watch never listed the server")
	}

	// the terminal sidebar's feed, the same way
	p := e.inProcess(name)
	tr := newTracker()
	defer tr.cm.flush()
	// held back until its context is read, it still counts as found: the next look comes soon (AC-PUSH9)
	if _, found := pollExternalOnce(defaultConfig(), tr); found < 1 {
		t.Fatalf("found %d panes on the first look", found)
	}
	eventually(t, "server in the sidebar feed", func() bool {
		x, _ := pollExternalOnce(defaultConfig(), tr)
		for _, q := range x.panes {
			if q.key() == p.key() {
				if !isServer(q, x.ctxs[q.key()]) {
					t.Fatalf("sidebar, first snapshot with the pane: %+v", x.ctxs[q.key()])
				}
				return true
			}
		}
		return false
	})
}

// With TADE_TMUX_DIR set, only that socket directory is scanned on this machine.
func TestLinkStopDiscoverOnlyTmuxDir(t *testing.T) {
	e := newLinkEnv(t)
	sock := "lsd" + strconv.Itoa(os.Getpid())
	e.start(sock, "work", "TADE_TEST_FAKE_SERVER=0:"+filepath.Join(e.dir, "pids"), "remote-control")
	name := "local/work"
	e.listed(name)
	only, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", e.dir)
	t.Setenv("TADE_TMUX_DIR", only)
	if d := localSocketDirs(); len(d) != 1 || d[0] != only {
		t.Fatalf("socket dirs: %v, want only %s", d, only)
	}
	if out := discoverLocal(); out != "" {
		t.Fatalf("discovery looked outside TADE_TMUX_DIR: %s", out)
	}
	t.Setenv("TADE_TMUX_DIR", filepath.Join(e.dir, "tmux-"+strconv.Itoa(os.Getuid())))
	if out := discoverLocal(); !strings.Contains(out, "work") {
		t.Fatalf("the server in TADE_TMUX_DIR is not found: %q", out)
	}
}
