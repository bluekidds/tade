package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	rcBusyBridge = "session_01TESTbusy00000000000000"
	rcBusyTitle  = "修正登入頁面載入慢的問題"
	rcBusySID    = "00000001-aaaa-5bbb-8ccc-000000000001"
)

// Four sample session files of one host.
func rcMiniFiles() []string {
	f := func(pid int, sid, bridge, name, status string, upd int64) string {
		return fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":"/Users/dev/site-team-hq","kind":"interactive","entrypoint":"sdk-cli","tmux":"site-team-hq:@7.%%7","name":%q,"nameSource":"derived","bridgeSessionId":%q,"updatedAt":%d,"status":%q}`,
			pid, sid, name, bridge, upd, status)
	}
	return []string{
		f(35053, rcBusySID, rcBusyBridge, "site-team-hq-f0", "busy", 1797943706137),
		f(4969, "00000002-aaaa-5bbb-8ccc-000000000002", "session_01TESTsite00000000000000", "新增匯出功能和說明文件", "idle", 1797943700000),
		f(11502, "00000003-aaaa-5bbb-8ccc-000000000003", "session_01TESTnews00000000000000", "查看昨天的建置結果", "idle", 1797943800000),
		f(3163, "00000004-aaaa-5bbb-8ccc-000000000004", "session_01TESTidle00000000000000", "devs-box-mac-mini-refactored-valley", "idle", 1797943600000),
	}
}

func rcAlive(files []string) string {
	var b strings.Builder
	for _, f := range files {
		b.WriteString("alive|" + f + "\n")
	}
	return b.String()
}

func rcLink(bridge, title, term string) string {
	return "\x1b]8;;https://claude.ai/code/" + bridge + "?from=cli" + term + title + "\x1b]8;;" + term
}

func TestRCMiniFixtures(t *testing.T) {
	es := parseLooseOutput(rcAlive(rcMiniFiles()))
	rows := buildRemote("", es)
	if len(rows) != 4 {
		t.Fatalf("rows: %+v", rows)
	}
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%d:%s", r.Pid, r.Status))
	}
	if want := "35053:busy 11502:idle 4969:idle 3163:idle"; strings.Join(got, " ") != want {
		t.Errorf("order: %v", got)
	}
	r := rows[0]
	if r.Ref != "local/00000001" || r.URL != "https://claude.ai/code/"+rcBusyBridge || r.Parent != "site-team-hq" || r.pane != "%7" || r.Name != "site-team-hq-f0" {
		t.Errorf("row: %+v", r)
	}
	if l := buildLoose("", es, time.Now(), nil); len(l) != 0 {
		t.Errorf("loose must stay empty: %+v", l)
	}
	if err := checkProtectable(es[0].sf, "", nil); err == nil {
		t.Error("protect must refuse a remote session")
	}
}

func TestRCNotListed(t *testing.T) {
	good := parseLooseOutput(rcAlive(rcMiniFiles()[:1]))[0]
	mod := func(f func(*sessEntry)) sessEntry { e := good; f(&e); return e }
	bad := map[string]sessEntry{
		"dead":       mod(func(e *sessEntry) { e.alive = false }),
		"cli":        mod(func(e *sessEntry) { e.sf.Entrypoint = "cli" }),
		"background": mod(func(e *sessEntry) { e.sf.Kind = "background" }),
		"no bridge":  mod(func(e *sessEntry) { e.sf.BridgeSessionID = "" }),
		"short":      mod(func(e *sessEntry) { e.sf.BridgeSessionID = "session_abc" }),
		"hostile":    mod(func(e *sessEntry) { e.sf.BridgeSessionID = "session_abcdefgh;rm -rf /" }),
		"prefix":     mod(func(e *sessEntry) { e.sf.BridgeSessionID = "cse_01TESTbusy00000000000000" }),
		"bad sid":    mod(func(e *sessEntry) { e.sf.SessionID = "../x" }),
	}
	for name, e := range bad {
		if rows := buildRemote("", []sessEntry{e}); len(rows) != 0 {
			t.Errorf("%s listed: %+v", name, rows)
		}
	}
}

func TestRCScreenTitles(t *testing.T) {
	text := "  banner\n" +
		"    " + rcLink("session_bbbbbbbbbbbb", "second title with  spaces", "\x07") + "\n" +
		"    \x1b[0m" + rcLink(rcBusyBridge, rcBusyTitle, "\x1b\\") + "\n" +
		rcLink("session_cccccccccccc", "\x1b[1mbold\x1b[0m part\x1b[38;5;4m!", "\x1b\\") + " trailing\n" +
		"plain https://claude.ai/code/session_dddddddddddd text\n"
	got := parseLinkTitles(text)
	want := map[string]string{rcBusyBridge: rcBusyTitle, "session_bbbbbbbbbbbb": "second title with spaces", "session_cccccccccccc": "bold part!"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("titles: %q", got)
	}
}

// rcTmuxServer starts a throwaway tmux server (session "site-team-hq") whose only pane shows screen, and
// returns its socket directory and pane id.
func rcTmuxServer(t *testing.T, screen string) (dir, pane string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	dir, err := os.MkdirTemp("", "rc")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s")
	file := filepath.Join(dir, "screen")
	if err := os.WriteFile(file, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		c := exec.Command("tmux", append([]string{"-u", "-S", sock}, args...)...)
		c.Env = append(cleanTmuxEnv(), "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		_ = exec.Command("tmux", "-S", sock, "kill-server").Run()
		_ = os.RemoveAll(dir)
	})
	run("-f", "/dev/null", "new-session", "-d", "-s", "site-team-hq", "-x", "120", "-y", "20", "cat "+shellQuote(file)+"; sleep 120")
	pane = run("list-panes", "-a", "-F", "#{pane_id}")
	for i := 0; i < 100; i++ {
		if strings.Contains(run("capture-pane", "-p", "-t", pane), "END-OF-SCREEN") {
			return dir, pane
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("screen never appeared")
	return "", ""
}

func rcScreen() string {
	return "SECRET-TRANSCRIPT-LINE\n    " + rcLink(rcBusyBridge, rcBusyTitle, "\x1b\\") + "  SECRET-SAME-LINE\n" +
		"    " + rcLink("session_bbbbbbbbbbbb", "second one", "\x07") + "\nEND-OF-SCREEN\n"
}

func TestRCPaneNeedsSessionNameAndID(t *testing.T) {
	dir, pane := rcTmuxServer(t, rcScreen())
	t.Setenv("TADE_TMUX_DIR", dir)
	e := parseLooseOutput(rcAlive(rcMiniFiles()[:1]))[0]
	e.sf.Tmux = "other-session:@0." + pane
	if got := localScreenTitles([]sessEntry{e}); len(got) != 0 {
		t.Errorf("wrong session name must be ignored: %q", got)
	}
	e.sf.Tmux = "site-team-hq:@0." + pane
	if got := localScreenTitles([]sessEntry{e}); got[rcBusyBridge] != rcBusyTitle || got["session_bbbbbbbbbbbb"] != "second one" {
		t.Errorf("titles: %q", got)
	}
}

func TestRCRemoteScriptForReal(t *testing.T) {
	dir, pane := rcTmuxServer(t, rcScreen())
	sess := t.TempDir()
	js := strings.Replace(rcMiniFiles()[0], `"site-team-hq:@7.%7"`, `"site-team-hq:@0.`+pane+`"`, 1)
	js = strings.Replace(js, `"pid":35053`, `"pid":`+strconv.Itoa(os.Getpid()), 1)
	if err := os.WriteFile(filepath.Join(sess, strconv.Itoa(os.Getpid())+".json"), []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func() string {
		c := exec.Command("sh", "-c", pathFix+remoteFeedScript)
		c.Env = append(cleanTmuxEnv(), "TADE_CLAUDE_SESSIONS="+sess, "TADE_TMUX_DIR="+dir)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("script: %v", err)
		}
		return string(out)
	}
	out := run()
	if strings.Contains(out, "SECRET") || strings.Contains(out, "END-OF-SCREEN") {
		t.Errorf("screen text left the host: %q", out)
	}
	if got := parseRemoteLinks(out); got[rcBusyBridge] != rcBusyTitle || got["session_bbbbbbbbbbbb"] != "second one" {
		t.Errorf("titles: %q from %q", got, out)
	}
	if es := parseLooseOutput(out); len(es) != 1 || es[0].sf.BridgeSessionID != rcBusyBridge {
		t.Errorf("sessions: %+v", es)
	}
	// wrong session name: nothing captured
	js = strings.Replace(js, "site-team-hq:@0.", "nope:@0.", 1)
	_ = os.WriteFile(filepath.Join(sess, strconv.Itoa(os.Getpid())+".json"), []byte(js), 0o600)
	if out := run(); strings.Contains(out, rcLinkMark) {
		t.Errorf("wrong session captured: %q", out)
	}
}

func TestRCFeedKeepsTitle(t *testing.T) {
	old := rcRunOn
	defer func() { rcRunOn = old }()
	files := rcMiniFiles()
	link := rcLinkMark + rcLink(rcBusyBridge, rcBusyTitle, "\x07") + "\n"
	out := rcAlive(files) + link
	calls := 0
	rcRunOn = func(string, string) (string, error) { calls++; return out, nil }
	lf := &looseFeed{}
	name := func() string {
		if err := lf.fetch("mini", time.Now()); err != nil {
			t.Fatal(err)
		}
		for _, r := range lf.remoteSnapshot() {
			if r.BridgeID == rcBusyBridge {
				return r.Name
			}
		}
		return ""
	}
	if n := name(); n != rcBusyTitle || calls != 1 {
		t.Fatalf("name %q calls %d", n, calls)
	}
	out = rcAlive(files) // capture failed
	if n := name(); n != rcBusyTitle {
		t.Errorf("title must be kept: %q", n)
	}
	out = rcAlive(files[1:]) // session gone
	if n := name(); n != "" {
		t.Errorf("row must be gone: %q", n)
	}
	out = rcAlive(files)
	if n := name(); n != "site-team-hq-f0" {
		t.Errorf("title must be dropped with its session: %q", n)
	}
	lf.prune(nil, time.Now())
	if rows := lf.remoteSnapshot(); len(rows) != 0 {
		t.Errorf("removed host still listed: %+v", rows)
	}
}

func rcUserLine(content string) string {
	b, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	return string(b) + "\n"
}

func TestRCTranscriptFallback(t *testing.T) {
	wake := "<wake reason=\"mention\" at=\"x\">\n  <project id=\"p\" type=\"project\">\n" +
		"    <message trigger=\"false\" from=\"agent\" id=\"a\">not me</message>\n" +
		"    <message trigger=\"true\" from=\"human\" trust=\"principal\" id=\"b\" mention=\"true\"></message>\n" +
		"    <message trigger=\"true\" from=\"human\" trust=\"principal\" id=\"c\" mention=\"true\">匯出 &lt;很慢&gt; &amp; 卡住</message>\n  </project>\n</wake>\n"
	relay := "<coordinator-relay>\n  <cited id=\"1\" author=\"agent\" name=\"c\">skip</cited>\n" +
		"  <cited id=\"2\" author=\"user\" name=\"Sam\" at=\"t\" where=\"timeline\">\n      查看昨天的建置結果\n  </cited>\n</coordinator-relay>"
	cases := map[string]struct{ lines, want string }{
		"plain": {rcUserLine("<system-reminder>x</system-reminder>") + rcUserLine("fix the\n  bug"), "fix the bug"},
		"wake":  {`{"type":"queue-operation"}` + "\n" + rcUserLine(wake), "匯出 <很慢> & 卡住"},
		"relay": {rcUserLine(relay), "查看昨天的建置結果"},
		"long":  {rcUserLine(strings.Repeat("字", 200)), strings.Repeat("字", histTitleMax) + "…"},
	}
	for name, c := range cases {
		if got := firstHumanMessage([]byte(c.lines)); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	// through the feed, on this Mac, with no screen to read
	sess, proj := t.TempDir(), t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", sess)
	t.Setenv("TADE_CLAUDE_PROJECTS", proj)
	t.Setenv("TADE_TMUX_DIR", t.TempDir())
	js := strings.Replace(rcMiniFiles()[0], `"pid":35053`, `"pid":`+strconv.Itoa(os.Getpid()), 1)
	_ = os.WriteFile(filepath.Join(sess, strconv.Itoa(os.Getpid())+".json"), []byte(js), 0o600)
	lf := &looseFeed{}
	name := func() string {
		if err := lf.fetch("", time.Now()); err != nil {
			t.Fatal(err)
		}
		rows := lf.remoteSnapshot()
		if len(rows) != 1 {
			t.Fatalf("rows: %+v", rows)
		}
		return rows[0].Name
	}
	if n := name(); n != "site-team-hq-f0" {
		t.Errorf("no transcript yet: %q", n)
	}
	_ = os.MkdirAll(filepath.Join(proj, "enc"), 0o755)
	tr := filepath.Join(proj, "enc", rcBusySID+".jsonl")
	_ = os.WriteFile(tr, []byte(rcUserLine(wake)), 0o600)
	if n := name(); n != "匯出 <很慢> & 卡住" {
		t.Errorf("transcript title: %q", n)
	}
	_ = os.WriteFile(tr, []byte(rcUserLine("changed")), 0o600)
	if n := name(); n != "匯出 <很慢> & 卡住" {
		t.Errorf("read once per session: %q", n)
	}
}

func TestRCParentState(t *testing.T) {
	rows := buildRemote("", parseLooseOutput(rcAlive(rcMiniFiles())))
	busy := busyParents(rows)
	p := Pane{Session: "site-team-hq", ID: "%7", Ext: true}
	if got := parentState(p, Idle, busy); got != Working {
		t.Errorf("idle parent: %v", got)
	}
	for _, st := range []State{Waiting, Errored, Done, Working} {
		if got := parentState(p, st, busy); got != st {
			t.Errorf("%v overridden: %v", st, got)
		}
	}
	for _, o := range []Pane{{Host: "mini", Session: "site-team-hq", ID: "%7"}, {Session: "site-team-hq", ID: "%8"}, {Session: "other", ID: "%7"}} {
		if got := parentState(o, Idle, busy); got != Idle {
			t.Errorf("%+v: %v", o, got)
		}
	}
	if got := parentState(p, Idle, busyParents(rows[1:])); got != Idle {
		t.Errorf("no busy session: %v", got)
	}
}

func TestRCWatchHasRemote(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "tade")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Skipf("build: %v %s", err, out)
	}
	sess := filepath.Join(root, "sessions")
	_ = os.MkdirAll(sess, 0o755)
	js := strings.Replace(rcMiniFiles()[0], `"pid":35053`, `"pid":`+strconv.Itoa(os.Getpid()), 1)
	_ = os.WriteFile(filepath.Join(sess, strconv.Itoa(os.Getpid())+".json"), []byte(js), 0o600)
	env := append(cleanTmuxEnv(), "TADE_HOME="+filepath.Join(root, "home"), "TADE_SOCKET=taderc"+strconv.Itoa(os.Getpid()),
		"TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+root, "TADE_TMUX_DIR="+root, "TMUX_TMPDIR="+root)
	c := exec.Command(bin, "watch", "--interval", "1")
	c.Env = env
	stdout, _ := c.StdoutPipe()
	stdin, _ := c.StdinPipe()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stdin.Close(); _ = c.Process.Kill(); _ = c.Wait() }()
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("no snapshot: %v", err)
	}
	var snap struct {
		Loose  []looseRow  `json:"loose"`
		Remote []remoteRow `json:"remote"`
	}
	if err := json.Unmarshal([]byte(line), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Loose) != 0 || len(snap.Remote) != 1 || snap.Remote[0].BridgeID != rcBusyBridge {
		t.Fatalf("snapshot: %s", line)
	}
	for _, k := range []string{`"ref"`, `"host"`, `"pid"`, `"session_id"`, `"bridge_id"`, `"url"`, `"cwd"`, `"name"`, `"status"`, `"updated_at"`, `"parent"`} {
		if !strings.Contains(line, k) {
			t.Errorf("remote row lacks %s", k)
		}
	}
	for args, want := range map[string]string{"rc": rcBusyBridge, "rc --json": `"bridge_id":"` + rcBusyBridge, "loose": "(no Claude sessions outside tmux)"} {
		cmd := exec.Command(bin, strings.Fields(args)...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("tade %s: %v %s", args, err, out)
		}
	}
	cmd := exec.Command(bin, "rc")
	cmd.Env = append(env, "TADE_CLAUDE_SESSIONS="+t.TempDir())
	if out, _ := cmd.CombinedOutput(); !strings.Contains(string(out), "(no sessions started from Claude)") {
		t.Errorf("empty list: %s", out)
	}
}

func TestRCSidebar(t *testing.T) {
	var opened []string
	old := openURL
	openURL = func(u string) error { opened = append(opened, u); return nil }
	defer func() { openURL = old }()

	s := &Sidebar{cfg: loadConfig(), w: 80, h: 30, states: map[string]State{}, ctxs: map[string]Ctx{}, collapsed: map[string]bool{}}
	s.build()
	for _, r := range s.rows {
		if strings.Contains(r.text, "VIEW ONLY") {
			t.Fatal("group must be hidden when empty")
		}
	}
	s.loose = []looseRow{{Ref: "local/aaaaaaaa", Name: "proj", Host: "local", Risk: "window", Alive: true, Project: new(bool)}}
	s.remote = buildRemote("", parseLooseOutput(rcAlive(rcMiniFiles())))
	yes := true
	for i := range s.remote {
		s.remote[i].Project = &yes
	}
	parent := Pane{Name: "local/site-team-hq", Session: "site-team-hq", ID: "%7", Ext: true, Sock: "/x", Project: "local · tmux"}
	s.ext = []Pane{parent}
	s.states[parent.key()] = Idle
	s.collapsed["projects"] = false
	s.build()
	hdr, loose, first := -1, -1, -1
	for i, r := range s.rows {
		if strings.Contains(r.text, "PROJECTS · VIEW ONLY (4)") {
			hdr = i
		}
		if strings.Contains(r.text, "ELSEWHERE (1)") {
			loose = i
		}
		if r.kind == rView && first < 0 {
			first = i
		}
		if r.kind == rAgent && r.state != Working {
			t.Errorf("parent pane state: %v", r.state)
		}
	}
	if loose < 0 || hdr <= loose || first != hdr+1 {
		t.Fatalf("loose=%d hdr=%d first=%d", loose, hdr, first)
	}
	if r := s.rows[first]; r.state != Working || !strings.Contains(r.text, "claude · Claude app · local") || !strings.Contains(r.text, "site-team-hq-f0") {
		t.Errorf("row: %v %q", r.state, r.text)
	}
	s.cur = first
	s.onSelect(false)
	s.build()
	if s.cur != first {
		t.Errorf("selection lost: %d", s.cur)
	}
	s.handle("T")
	if s.pr != nil || len(opened) != 0 {
		t.Fatal("T must do nothing on a view-only row")
	}
	s.handle("enter")
	if len(opened) != 1 || opened[0] != "https://claude.ai/code/"+rcBusyBridge || s.pr != nil {
		t.Fatalf("opened: %v", opened)
	}
	if h := footerHints(hintCtx{Remote: true}, 80); !strings.Contains(h, "↵ open") || strings.Contains(h, "reply") {
		t.Errorf("hint: %q", h)
	}
	s.toggleGroup("projects", true)
	for _, r := range s.rows {
		if r.kind == rView {
			t.Fatal("collapsed group still shows rows")
		}
	}
}

func TestRCSwiftSources(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	engine, side := read("mac/Sources/Tade/Engine.swift"), read("mac/Sources/Tade/Sidebar.swift")
	// AC-ELSEWHERE: the app reads the merged list and no longer merges `remote` and `loose` itself.
	for _, w := range []string{"decodeIfPresent([ElsewhereSession].self, forKey: .elsewhere)"} {
		if !strings.Contains(engine, w) {
			t.Errorf("Engine.swift lacks %q", w)
		}
	}
	_, row, ok := strings.Cut(side, "struct ElsewhereRow")
	row, _, ok2 := strings.Cut(row, "struct ConnectionRow")
	if !ok || !ok2 {
		t.Fatal("no ElsewhereRow")
	}
	for _, w := range []string{"NSWorkspace", "Button("} {
		if strings.Contains(row, w) {
			t.Errorf("elsewhere row mentions %s", w)
		}
	}
	for _, w := range []string{"StateIcon", "accessibilityLabel", "contextMenu"} {
		if !strings.Contains(row, w) {
			t.Errorf("elsewhere row lacks %s", w)
		}
	}
}

// ---- AC-RCCHAT --------------------------------------------------------------------------------------

const (
	rcMacSID    = "00000005-aaaa-4bbb-8ccc-000000000005"
	rcMacBridge = "session_01TESTdesk00000000000000"
)

// A sample session file of a session hosted by the Claude desktop app.
func rcMacFile(pid int) string {
	return fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":"/Users/x/workspace","kind":"interactive","entrypoint":"claude-desktop","name":"workspace-a0","nameSource":"derived","status":"busy","updatedAt":1797948420353,"bridgeSessionId":%q}`,
		pid, rcMacSID, rcMacBridge)
}

// rcFeedLocal fetches this Mac's sessions from temp dirs holding one session file and, optionally, its transcript.
func rcFeedLocal(t *testing.T, js, transcript string) *looseFeed {
	t.Helper()
	sess, proj := t.TempDir(), t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", sess)
	t.Setenv("TADE_CLAUDE_PROJECTS", proj)
	t.Setenv("TADE_TMUX_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(sess, strconv.Itoa(os.Getpid())+".json"), []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	if transcript != "" {
		_ = os.MkdirAll(filepath.Join(proj, "enc"), 0o755)
		if err := os.WriteFile(filepath.Join(proj, "enc", rcMacSID+".jsonl"), []byte(transcript), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lf := &looseFeed{}
	if err := lf.fetch("", time.Now()); err != nil {
		t.Fatal(err)
	}
	return lf
}

func rcMacWake() string {
	return rcUserLine("<wake reason=\"mention\">\n <message trigger=\"true\" from=\"human\" id=\"c\">檢查範例的對話</message>\n</wake>\n")
}

func TestRCChatDesktopListed(t *testing.T) {
	lf := rcFeedLocal(t, rcMacFile(os.Getpid()), rcMacWake())
	rows := lf.remoteSnapshot()
	if len(rows) != 1 || rows[0].Name != "檢查範例的對話" || rows[0].BridgeID != rcMacBridge || rows[0].Parent != "" || rows[0].pane != "" {
		t.Fatalf("rows: %+v", rows)
	}
	loose := lf.snapshot()
	if len(loose) != 1 || loose[0].Ref != rows[0].Ref || loose[0].Name != "workspace-a0" || loose[0].Risk != "desktop" {
		t.Errorf("must stay in loose: %+v", loose)
	}
	if v := buildElsewhere(loose, rows, nil); len(v) != 1 || v[0].Place != placeDesktop || !v[0].OldEntry {
		t.Errorf("one conversation, one row: %+v", v)
	}
	loose[0].Self = false // set when the tests run under Claude Code
	if v := buildElsewhere(loose, nil, nil); len(v) != 1 || v[0].Place != placeDesktop {
		t.Errorf("without a remote row it stays: %+v", v)
	}
	e := parseLooseOutput(rcAlive([]string{rcMacFile(1)}))[0]
	e.sf.BridgeSessionID = ""
	if rows := buildRemote("", []sessEntry{e}); len(rows) != 0 {
		t.Errorf("desktop without bridgeSessionId listed: %+v", rows)
	}
}

func TestRCChatNameOrder(t *testing.T) {
	derived := rcMacFile(os.Getpid())
	real := strings.Replace(derived, `"nameSource":"derived"`, `"nameSource":"user"`, 1)
	name := func(js, transcript string) string {
		rows := rcFeedLocal(t, js, transcript).remoteSnapshot()
		if len(rows) != 1 {
			t.Fatalf("rows: %+v", rows)
		}
		return rows[0].Name
	}
	if n := name(real, rcMacWake()); n != "workspace-a0" {
		t.Errorf("a real name beats the transcript: %q", n)
	}
	if n := name(derived, rcMacWake()); n != "檢查範例的對話" {
		t.Errorf("the transcript beats a derived name: %q", n)
	}
	if n := name(derived, ""); n != "workspace-a0" {
		t.Errorf("derived name before folder: %q", n)
	}
	if n := name(strings.Replace(derived, `"name":"workspace-a0",`, "", 1), ""); n != "workspace" {
		t.Errorf("folder: %q", n)
	}
	// the screen title still beats a real name
	old := rcRunOn
	defer func() { rcRunOn = old }()
	rcRunOn = func(string, string) (string, error) {
		return rcAlive([]string{real}) + rcLinkMark + rcLink(rcMacBridge, "screen title", "\x07") + "\n", nil
	}
	lf := &looseFeed{}
	if err := lf.fetch("mini", time.Now()); err != nil {
		t.Fatal(err)
	}
	if rows := lf.remoteSnapshot(); len(rows) != 1 || rows[0].Name != "screen title" {
		t.Errorf("screen: %+v", rows)
	}
}

func TestRCChatWaiting(t *testing.T) {
	files := rcMiniFiles()
	files[3] = strings.Replace(files[3], `"status":"idle"`, `"status":"waiting","waitingFor":"permission prompt"`, 1)
	rows := buildRemote("", parseLooseOutput(rcAlive(files)))
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%d:%s:%s", r.Pid, r.Status, r.WaitingFor))
	}
	if want := "3163:waiting:permission prompt 35053:busy: 11502:idle: 4969:idle:"; strings.Join(got, " ") != want {
		t.Errorf("order: %v", got)
	}
	if b, _ := json.Marshal(rows[0]); !strings.Contains(string(b), `"waiting_for":"permission prompt"`) {
		t.Errorf("json: %s", b)
	}
	// a waiting session alone leaves its parent pane as it is
	p := Pane{Session: "site-team-hq", ID: "%7", Ext: true}
	only := buildRemote("", parseLooseOutput(rcAlive(files[3:])))
	if st := parentState(p, Idle, busyParents(only)); st != Idle {
		t.Errorf("parent: %v", st)
	}
}

func TestRCChatSidebar(t *testing.T) {
	es := parseLooseOutput(rcAlive([]string{rcMacFile(os.Getpid())}))
	es[0].sf.Status, es[0].sf.WaitingFor = "waiting", "permission prompt"
	s := &Sidebar{cfg: loadConfig(), w: 80, h: 30, states: map[string]State{}, ctxs: map[string]Ctx{}, collapsed: map[string]bool{}}
	s.loose = buildLoose("", es, time.Now(), nil)
	s.remote = buildRemote("", es)
	if len(s.loose) != 1 || len(s.remote) != 1 {
		t.Fatalf("loose %+v remote %+v", s.loose, s.remote)
	}
	s.collapsed["projects"] = false
	s.build()
	n := 0
	for _, r := range s.rows {
		if r.kind == rElse || strings.Contains(r.text, "ELSEWHERE") {
			t.Errorf("duplicate desktop row: %q", r.text)
		}
		if r.kind == rView {
			n++
			if r.state != Waiting || !strings.Contains(r.text, "waiting for you") {
				t.Errorf("waiting row: %v %q", r.state, r.text)
			}
		}
	}
	if n != 1 {
		t.Errorf("remote rows: %d", n)
	}
}

// AC-RCTERM: a "From Claude" row is a terminal. (AC-ONEROW is checked in onerow_test.go.)
func TestRCChatSwiftSources(t *testing.T) {
	b, err := os.ReadFile("mac/Sources/Tade/ElsewhereViews.swift")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, w := range []string{"session.followArgs", "passive: true"} {
		if !strings.Contains(src, w) {
			t.Errorf("ElsewhereViews.swift lacks %q", w)
		}
	}
	// no user-visible "tmux": string literals only, comments may name it
	literal := regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	for _, l := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "//") {
			continue
		}
		for _, q := range literal.FindAllString(l, -1) {
			if strings.Contains(strings.ToLower(q), "tmux") {
				t.Errorf("user-visible tmux: %s", q)
			}
		}
	}
}
