package main

// AC-ELSEWHERE, engine. Fake programs run on private tmux sockets; only processes started here are ever
// stopped. All ids and texts are made up.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	ewChan   = "chan_fakeProject01"
	ewThread = "cmsg_fakeThread001"
	ewRoot   = "cmsg_fakeRoot00002"
	ewMsg    = "cmsg_fakeQuoted003"
)

func ewLine(v map[string]any) string {
	b, _ := json.Marshal(v)
	// Claude Code writes "<" as it is; Go escapes it
	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(string(b)) + "\n"
}

func ewUser(text string, extra map[string]any) string {
	v := map[string]any{"type": "user", "projectsSession": true, "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}}}
	for k, x := range extra {
		v[k] = x
	}
	return ewLine(v)
}

func ewRelay(note, thread string) string {
	n := ""
	if note != "" {
		n = "<note>" + note + "</note>"
	}
	extra := map[string]any{"isMeta": true}
	if thread != "" {
		extra["hearthRelayThreadTs"] = thread
	}
	return ewUser(`<relay from="coordinator" session="session_x"><cited author="user" id="`+ewMsg+`"><note>quoted note</note> an old quoted text</cited>`+n+`</relay>`, extra)
}

func ewWake(msg string) string {
	return ewUser(`<wake reason="x"><project id="`+ewChan+`" type="project"><message from="agent">machine</message><message trigger="true" from="human" id="`+ewMsg+`">`+msg+`</message></project></wake>`, nil)
}

func ewLink(chanID, thread string) string {
	return ewLine(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "prompt_snapshot",
		"text": strings.Repeat("x", 200<<10) + " see https://claude.ai/code/project/" + chanID + "?thread=" + thread + " and more"}})
}

func TestElsewhereProjectTitleAndIDs(t *testing.T) {
	long := strings.Repeat("長", 120)
	cases := []struct {
		name, transcript, title, project, thread string
	}{
		{"note", ewRelay("Fix the login page. Then tell me.", ewThread) + ewWake("old words"), "Fix the login page", ewChan, ewThread},
		{"note with entities and lines", ewRelay("\n  修正 &lt;登入&gt; 頁面。然後回報\nmore", ""), "修正 <登入> 頁面", "", ""},
		{"long note is cut", ewRelay(long, ""), strings.Repeat("長", 79) + "…", "", ""},
		{"no note: the wake's message", ewRelay("", "") + ewWake("please check the build"), "please check the build", ewChan, ""},
		{"link in an attachment", ewRelay("Do it", "") + ewWake("q") + ewLink("chan_otherProject9", ewThread) + ewLink(ewChan, ewRoot), "Do it", ewChan, ewRoot},
		{"cut attachment line", ewRelay("Do it", "") + ewWake("q") + strings.TrimSuffix(ewLink(ewChan, ewRoot), "}}\n"), "Do it", ewChan, ewRoot},
		{"neither", ewRelay("", ""), "Task in app", "", ""},
		{"wrong shapes", ewRelay("Do it", "../../evil") + ewUser(`<wake><project id="proj-1"><message from="human">m</message></project></wake>`, nil) +
			ewLink("proj-1", ewThread), "Do it", "", ""},
	}
	sess, projects := t.TempDir(), t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", sess)
	t.Setenv("TADE_CLAUDE_PROJECTS", projects)
	_ = os.MkdirAll(filepath.Join(projects, "-enc"), 0o700)
	sid := func(i int) string { return fmt.Sprintf("%08d-1111-4222-8333-444455556666", i) }
	var pids []*exec.Cmd
	for i, c := range cases {
		_ = os.WriteFile(filepath.Join(projects, "-enc", sid(i)+".jsonl"), []byte(c.transcript), 0o600)
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		pids = append(pids, cmd)
		writeSessFile(t, sess, sessFile{Pid: cmd.Process.Pid, SessionID: sid(i), Cwd: "/work/app", Name: "app-1", NameSource: "derived", Kind: "interactive",
			Entrypoint: "sdk-cli", BridgeSessionID: fmt.Sprintf("session_fake%08d", i), Status: "idle"})
	}
	// this Mac reads the file, a host sends the same through the script
	old := rcRunOn
	defer func() { rcRunOn = old }()
	for _, awk := range []string{"awk", "mawk", "gawk"} {
		bin, err := exec.LookPath(awk)
		if err != nil {
			continue
		}
		dir := t.TempDir()
		_ = os.Symlink(bin, filepath.Join(dir, "awk"))
		rcRunOn = func(_, script string) (string, error) {
			c := exec.Command("sh", "-c", script)
			c.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
			out, err := c.Output()
			return string(out), err
		}
		for _, host := range []string{"", "mini"} {
			lf := &looseFeed{}
			if err := lf.fetch(host, time.Now()); err != nil {
				t.Fatal(err)
			}
			got := map[string]elseItem{}
			for _, it := range lf.elsewhere(nil) {
				got[it.SessionID] = it
			}
			for i, c := range cases {
				it := got[sid(i)]
				url := ""
				if c.project != "" {
					url = "https://claude.ai/code/project/" + c.project
					if c.thread != "" {
						url += "?thread=" + c.thread
					}
				}
				if it.Project == nil || !*it.Project || it.Name != c.title || it.ProjectID != c.project || it.ThreadID != c.thread || it.ProjectURL != url || it.Why != whyProject {
					t.Errorf("%s %q %s: name %q project %q thread %q url %q why %q", awk, host, c.name, it.Name, it.ProjectID, it.ThreadID, it.ProjectURL, it.Why)
				}
			}
		}
	}
	// a person's own session is none of this
	own := ftLine("user", "hello") + "\n"
	_ = os.WriteFile(filepath.Join(projects, "-enc", sid(0)+".jsonl"), []byte(own), 0o600)
	if m := loadMarks(sid(0)); m != "h" || *sessionProject(m, true) {
		t.Errorf("own session: %q", m)
	}
	// the relay alone marks a project's session, before any wake
	_ = os.WriteFile(filepath.Join(projects, "-enc", sid(0)+".jsonl"), []byte(ewRelay("x", "")), 0o600)
	if m := loadMarks(sid(0)); !strings.Contains(m, "j") {
		t.Errorf("relay: %q", m)
	}
	if sessionProject("-", true) != nil || sessionProject("", true) != nil || *sessionProject("-", false) {
		t.Error("unknown")
	}
}

func TestElsewhereList(t *testing.T) {
	old := focusGOOS
	focusGOOS = "darwin"
	defer func() { focusGOOS = old }()
	yes, no := true, false
	remote := []remoteRow{
		{Ref: "local/aaaaaaaa", Host: "local", Name: "phone one", Entrypoint: "sdk-cli", Status: "busy", SessionID: "a", Project: &no, URL: "https://claude.ai/code/session_fake00000001"},
		{Ref: "local/bbbbbbbb", Host: "local", Name: "desk one", Entrypoint: "claude-desktop", Status: "idle", SessionID: "b", Project: &yes, projectID: ewChan, thread: ewThread},
		{Ref: "local/cccccccc", Host: "local", Name: "unread", Entrypoint: "sdk-cli", SessionID: "c"},
	}
	loose := []looseRow{
		{Ref: "local/bbbbbbbb", Host: "local", SessionID: "b", Alive: true, Entrypoint: "claude-desktop", Project: &yes},
		{Ref: "mini/dddddddd", Host: "mini", rawHost: "mini", SessionID: "d", Alive: true, Status: "waiting", waitingFor: "permission prompt", Project: &no},
		{Ref: "local/eeeeeeee", Host: "local", SessionID: "e", Alive: false, Status: "busy", Project: &no},
		{Ref: "local/ffffffff", Host: "local", SessionID: "f", Alive: true, Self: true, Project: &no},
		{Ref: "local/gggggggg", Host: "local", SessionID: "g", Alive: true, Entrypoint: "claude-desktop", Project: &no},
	}
	hidden := hiddenList{{SID: "e", Name: "local/eeeeeeee"}}
	var got []string
	for _, it := range buildElsewhere(loose, remote, hidden) {
		got = append(got, fmt.Sprintf("%s %s risk=%s work=%v group=%v old=%v focus=%v hidden=%v why=%v", it.Ref, it.Place, it.Risk, it.Working, it.projectsGroup(), it.OldEntry, it.CanFocus, it.Hidden, it.Why != ""))
	}
	want := []string{
		"mini/dddddddd window risk=ssh work=false group=false old=false focus=false hidden=false why=false",
		"local/aaaaaaaa app risk= work=true group=false old=true focus=false hidden=false why=false",
		"local/bbbbbbbb desktop risk= work=false group=true old=true focus=false hidden=false why=true",
		"local/cccccccc app risk= work=false group=true old=true focus=false hidden=false why=true",
		"local/gggggggg desktop risk= work=false group=false old=false focus=false hidden=false why=false",
		"local/eeeeeeee ended risk= work=false group=false old=false focus=false hidden=true why=false",
	}
	if !slices.Equal(got, want) {
		t.Errorf("list:\n%s", strings.Join(got, "\n"))
	}
	b, _ := json.Marshal(buildElsewhere(loose, remote, nil))
	for _, k := range strings.Fields("ref kind place host name cwd status waiting_for working risk project project_id thread_id project_url url session_id can_view can_focus old_entry hidden why") {
		if !strings.Contains(string(b), `"`+k+`":`) {
			t.Errorf("json lacks %s", k)
		}
	}
	q := func(it elseItem) string { return continueQuestion(it) }
	if s := q(elseItem{Kind: "claude", OldEntry: true, Place: placeApp}); !strings.Contains(s, "archive the old one there") {
		t.Error(s)
	}
	if s := q(elseItem{Kind: "claude", Place: placeWindow, Working: true}); !strings.Contains(s, "The copy in the other window stops.") || !strings.Contains(s, "current work is interrupted") {
		t.Error(s)
	}
	if got := draftText("a\x1b[31mb\x03c\r\nd\te\n\n"); got != "abc\nd    e" {
		t.Errorf("draft: %q", got)
	}
}

func ewAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && !strings.Contains(string(b), ") Z ")
}

func (e *linkEnv) elsewhere() map[string]elseItem {
	e.t.Helper()
	out := e.run("elsewhere", "--json")
	var items []elseItem
	if i := strings.IndexByte(out, '['); i < 0 || json.Unmarshal([]byte(out[i:]), &items) != nil {
		e.t.Fatalf("elsewhere --json: %s", out)
	}
	m := map[string]elseItem{}
	for _, it := range items {
		m[it.Ref] = it
	}
	return m
}

func (e *linkEnv) continued(ref string, args ...string) continueResult {
	e.t.Helper()
	out := e.run(append([]string{"continue", ref, "--yes", "--json"}, args...)...)
	var r continueResult
	if i := strings.IndexByte(out, '{'); i < 0 || json.Unmarshal([]byte(out[i:]), &r) != nil {
		e.t.Fatalf("continue: %s", out)
	}
	return r
}

func ewDir(t *testing.T, e *linkEnv, name string) string {
	d := filepath.Join(e.dir, name)
	_ = os.MkdirAll(d, 0o700)
	r, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A draft with several lines arrives as one bracketed paste, without a key that sends it.
func TestElsewhereDraftLines(t *testing.T) {
	e := newLinkEnv(t)
	got := filepath.Join(e.dir, "typed")
	e.run("new", "claude", "--name", "boot")
	t.Setenv("TMUX_TMPDIR", e.dir)
	for _, v := range e.vars {
		if s, ok := strings.CutPrefix(v, "TADE_SOCKET="); ok {
			t.Setenv("TADE_SOCKET", s)
		}
	}
	e.tmux("new-window", "-d", "-n", "raw", "sh", "-c", `stty raw -echo; printf '\033[?2004hUP'; exec cat > `+got)
	id := strings.TrimSpace(e.tmux("display-message", "-p", "-t", "raw", "#{pane_id}"))
	if ready, asks := screenReady("", id, AgentDef{}); !ready || asks {
		t.Fatal("not ready")
	}
	if err := pasteDraft("", id, draftText("one\r\ntwo;")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "pasted", func() bool {
		b, _ := os.ReadFile(got)
		return string(b) == "\x1b[200~one\ntwo;\x1b[201~"
	})
}

func TestElsewhereClaude(t *testing.T) {
	e := newLinkEnv(t)
	// a fake claude that reports itself as Claude Code does
	_ = os.WriteFile(filepath.Join(filepath.Dir(e.bin), "claude"), []byte("#!/bin/sh\n"+
		`sid=; case "$1" in --resume) sid=$2;; esac; [ -n "$sid" ] && printf '{"pid":%d,"sessionId":"%s","kind":"interactive","entrypoint":"cli","tmux":"a:@1.%%1","status":"idle"}' $$ "$sid" > "$TADE_CLAUDE_SESSIONS/$$.json"`+
		"\necho \"claude ready ($*)\"\nwhile IFS= read -r l; do echo \"got: $l\"; done\n"), 0o755)
	dir := ewDir(t, e, "app")
	projects := filepath.Join(e.dir, "projects", "-enc")
	_ = os.MkdirAll(projects, 0o700)
	start := func(sid, transcript string) *exec.Cmd {
		c := exec.Command(e.claude)
		c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = c.Wait(); close(done) }()
		t.Cleanup(func() { _ = c.Process.Kill(); <-done })
		writeSessFile(t, e.sess, sessFile{Pid: c.Process.Pid, SessionID: sid, Cwd: dir, Name: "desk", Kind: "interactive", Entrypoint: "claude-desktop", Status: "idle", UpdatedAt: time.Now().UnixMilli()})
		if transcript != "" {
			_ = os.WriteFile(filepath.Join(projects, sid+".jsonl"), []byte(transcript), 0o600)
		}
		return c
	}
	const own, proj, unknown = "11111111-1111-4222-8333-444455556666", "22222222-1111-4222-8333-444455556666", "33333333-1111-4222-8333-444455556666"
	mine := start(own, ftLine("user", "hello")+"\n")
	theirs := start(proj, ewRelay("Ship it", ewThread)+ewWake("q"))
	quiet := start(unknown, "")

	var loose []looseRow
	out := e.run("loose", "--json")
	if err := json.Unmarshal([]byte(out[strings.IndexByte(out, '['):]), &loose); err != nil {
		t.Fatal(out)
	}
	for _, l := range loose {
		switch {
		case l.SessionID == own && (l.Project == nil || *l.Project), l.SessionID == proj && (l.Project == nil || !*l.Project), l.SessionID == unknown && l.Project != nil:
			t.Errorf("loose project: %s %v", l.SessionID, l.Project)
		}
	}
	for ref, c := range map[string]*exec.Cmd{"local/" + proj[:8]: theirs, "local/" + unknown[:8]: quiet} {
		for _, args := range [][]string{{"continue", ref, "--yes"}, {"kill", "--linked", ref, "--yes"}, {"takeover", ref, "--yes"}} {
			if out := e.run(args...); !strings.Contains(out, "project") && !strings.Contains(out, "no messages") || !ewAlive(c.Process.Pid) {
				t.Errorf("%v: %s", args, out)
			}
		}
	}
	if it := e.elsewhere()["local/"+proj[:8]]; it.Name != "Ship it" || it.ProjectURL != "https://claude.ai/code/project/"+ewChan+"?thread="+ewThread {
		t.Errorf("project row: %+v", it)
	}

	// hidden by session id: it stays hidden when the process restarts
	ref := "local/" + own[:8]
	if out := e.run("hide", ref); !strings.Contains(out, "hidden") {
		t.Fatal(out)
	}
	_ = mine.Process.Kill()
	_ = os.Remove(filepath.Join(e.sess, strconv.Itoa(mine.Process.Pid)+".json"))
	mine = start(own, "")
	if !e.elsewhere()[ref].Hidden || !strings.Contains(e.run("elsewhere"), "1 hidden (tade hide --list)") {
		t.Fatal("not hidden after a restart")
	}
	if out := e.run("unhide", ref); !strings.Contains(out, "shown again: 1") {
		t.Fatal(out)
	}

	// desktop-hosted without an entry in the Claude app
	if it := e.elsewhere()[ref]; it.Place != placeDesktop || it.OldEntry || !it.CanView || it.Why != "" {
		t.Fatalf("row: %+v", it)
	}
	if out := e.run("takeover", ref); !strings.Contains(out, "re-run with --yes") || !strings.Contains(out, "(claude --resume "+own[:8]+")") || !ewAlive(mine.Process.Pid) {
		t.Fatalf("question: %s", out)
	}
	r := e.continued(ref, "--draft", "carry on")
	if !r.Ready || !r.Drafted || ewAlive(mine.Process.Pid) {
		t.Fatalf("%+v", r)
	}
	eventually(t, "resumed without remote control", func() bool {
		s := e.tmux("capture-pane", "-p", "-J", "-t", paneOf(e.env, r.Name))
		return strings.Contains(s, "claude ready (--resume "+own+")") && strings.Contains(s, "carry on") && !strings.Contains(s, "got:")
	})
}

// inProcess makes this test process see what the built binary of e sees, so that a provider made up here runs
// through the real commands.
func (e *linkEnv) useEnv() {
	for _, v := range e.vars {
		k, val, _ := strings.Cut(v, "=")
		if k == "PATH" || k == "HOME" || k == "CLAUDE_CONFIG_DIR" || strings.HasPrefix(k, "TADE_") || strings.HasPrefix(k, "TMUX") {
			e.t.Setenv(k, val)
		}
	}
	e.t.Setenv("TADE_BIN", e.bin)
}

// madeUp is a provider the rest of tade knows nothing about.
type madeUp struct {
	dir     string
	stopped *int
}

func (madeUp) kind() string { return "madeup" }

func (m madeUp) find(*looseFeed) []elseItem {
	no := false
	return []elseItem{{Ref: "local/madeup-1", Kind: "madeup", Place: placeWindow, Host: "local", Name: "made one", Cwd: m.dir,
		Project: &no, SessionID: "madeup-0001", stop: func() error { *m.stopped++; return nil }}}
}

func (madeUp) question(elseItem) string { return "Continue the made-up one?" }

func (m madeUp) continueHere(cfg Config, it elseItem) (res continueResult, asks bool, err error) {
	if err := ensureServer(cfg, m.dir); err != nil {
		return res, false, err
	}
	id, err := spawn(SpawnOpts{Name: "moved", Kind: "madeup", Dir: it.Cwd, Project: it.Cwd, Mode: "interactive", Argv: []string{"codex", "moved", it.SessionID}})
	if err != nil {
		return res, false, err
	}
	res.Name, res.paneID = "moved", id
	res.Ready, asks = screenReady(it.rawHost, id, cfg.Agents["madeup"])
	return res, asks, nil
}

func (madeUp) resume(_ Config, a savedAgent, _ []string) ([]string, string, error) {
	return []string{"codex", "again", a.Name}, "", nil
}

func TestElsewhereProvider(t *testing.T) {
	e := newLinkEnv(t)
	e.useEnv()
	dir := ewDir(t, e, "app")
	stopped := 0
	old := providers
	t.Cleanup(func() { providers = old })
	providers = append(slices.Clone(old), madeUp{dir, &stopped})
	_ = os.MkdirAll(e.home, 0o700)
	_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"agents":{"madeup":{"cmd":["codex"]}}}`), 0o600)
	cfg := loadConfig()
	run := func(code int, fn func() int) (string, string) {
		t.Helper()
		got := -1
		out, errOut := ossIO(t, func() { got = fn() })
		if got != code {
			t.Fatalf("exit %d, want %d: %s%s", got, code, out, errOut)
		}
		return out, errOut
	}
	const ref, footer = "local/madeup-1", "Not supported yet: codex, grok, agy, muse (see ROADMAP.md)."

	out, _ := run(0, func() int { return cmdElsewhere(parse(nil)) })
	if !strings.Contains(out, ref) || !strings.HasSuffix(strings.TrimSpace(out), footer) {
		t.Fatalf("list: %s", out)
	}
	out, _ = run(0, func() int { return cmdElsewhere(parse([]string{"--json"})) })
	var items []elseItem
	if err := json.Unmarshal([]byte(out), &items); err != nil || len(items) != 1 || items[0].Kind != "madeup" {
		t.Fatalf("json: %v %s", err, out)
	}
	out, _ = run(2, func() int { return cmdContinue(cfg, parse([]string{ref})) })
	if !strings.Contains(out, "Continue the made-up one?") || !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("question: %s", out)
	}
	out, _ = run(0, func() int {
		return cmdContinue(cfg, parse([]string{ref, "--yes", "--json", "--draft", "please go on"}))
	})
	var r continueResult
	if err := json.Unmarshal([]byte(out), &r); err != nil || !r.Ready || !r.Drafted || r.Name != "moved" {
		t.Fatalf("continue: %v %s", err, out)
	}
	screen := func(name string) string { return e.tmux("capture-pane", "-p", "-J", "-t", paneOf(e.env, name)) }
	eventually(t, "draft shown", func() bool { return strings.Contains(screen("moved"), "please go on") })
	time.Sleep(300 * time.Millisecond)
	if s := screen("moved"); !strings.Contains(s, "codex ready (moved madeup-0001)") || strings.Contains(s, "got:") {
		t.Fatalf("the draft must not be sent: %s", s)
	}

	run(0, func() int { return cmdKillLinked(parse([]string{ref})) })
	if stopped != 0 {
		t.Fatal("stopped without --yes")
	}
	run(0, func() int { return cmdKillLinked(parse([]string{ref, "--yes"})) })
	if stopped != 1 {
		t.Fatal("not stopped")
	}
	run(0, func() int { return cmdHide(parse([]string{ref})) })
	out, _ = run(0, func() int { return cmdElsewhere(parse(nil)) })
	if strings.Contains(out, ref) || !strings.Contains(out, "1 hidden") {
		t.Fatalf("hide: %s", out)
	}

	// restore: the made-up one comes back, the unsupported one starts fresh and says so
	saved := []savedAgent{
		{Name: "back", Agent: "madeup", Dir: dir, Project: dir},
		{Name: "anew", Agent: "codex", Dir: dir, Project: dir},
	}
	j, _ := json.Marshal(savedSession{Version: 1, Agents: saved})
	_ = os.WriteFile(filepath.Join(e.home, "session.json"), j, 0o600)
	out, errOut := run(0, func() int { return cmdRestore(cfg) })
	if !strings.Contains(out, "restored 2 agents") || errOut != "anew: tade can not resume codex yet, started a new conversation\n" {
		t.Fatalf("restore: %s / %q", out, errOut)
	}
	eventually(t, "resumed", func() bool { return strings.Contains(screen("back"), "codex ready (again back)") })
	eventually(t, "fresh", func() bool { return strings.Contains(screen("anew"), "codex ready ()") })
}

func TestElsewhereUnsupported(t *testing.T) {
	if got := unsupportedKinds(); !slices.Equal(got, []string{"codex", "grok", "agy", "muse"}) {
		t.Fatalf("unsupported: %v", got)
	}
	cfg := defaultConfig()
	for _, k := range unsupportedKinds() {
		p := providerFor(k)
		if len(p.find(&looseFeed{})) != 0 {
			t.Errorf("%s is listed", k)
		}
		if _, _, err := p.continueHere(cfg, elseItem{Kind: k}); err == nil || !strings.Contains(err.Error(), "can not continue "+k) {
			t.Errorf("%s: %v", k, err)
		}
		if _, _, err := p.resume(cfg, savedAgent{Agent: k}, nil); err != errNoResume {
			t.Errorf("%s: %v", k, err)
		}
	}
}
