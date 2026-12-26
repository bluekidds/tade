package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as a fake Claude process whose argv0 basename is "claude" (a #!/bin/sh script would
// show up in ps as "/bin/sh script"). TADE_TEST_FAKE_CLAUDE=term exits on SIGTERM; =ignore never does.
func init() {
	switch os.Getenv("TADE_TEST_FAKE_CLAUDE") {
	case "term":
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM)
		<-ch
		os.Exit(0)
	case "ignore":
		signal.Ignore(syscall.SIGTERM)
		select {}
	}
}

// fakeClaudeBin copies the test binary to <dir>/claude.
func fakeClaudeBin(t *testing.T, dir string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "claude")
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func sfx(pid int, sid, tmux, kind, ep string, upd time.Time) sessFile {
	return sessFile{Pid: pid, SessionID: sid, Cwd: "/Users/x/proj", Kind: kind, Entrypoint: ep, Tmux: tmux, Status: "idle", UpdatedAt: upd.UnixMilli()}
}

const sidA = "0a1b2c3d-1111-4222-8333-444455556666"

func TestLooseFilter(t *testing.T) {
	now := time.Now()
	es := []sessEntry{
		{sfx(1, sidA, "", "interactive", "cli", now), true},                                                       // kept
		{sfx(2, "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", "work:@6.%6", "interactive", "cli", now), true},           // tmux: dropped
		{sfx(3, "cccccccc-cccc-cccc-cccc-cccccccccccc", "", "interactive", "sdk-cli", now), true},                 // sdk-cli: dropped
		{sfx(4, "dddddddd-dddd-dddd-dddd-dddddddddddd", "", "background", "cli", now), true},                      // not interactive
		{sfx(5, "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee", "", "interactive", "cli", now.Add(-2*time.Hour)), false},  // ended, recent: kept
		{sfx(6, "ffffffff-ffff-ffff-ffff-ffffffffffff", "", "interactive", "cli", now.Add(-25*time.Hour)), false}, // ended, too old
		{sfx(7, "11111111-1111-1111-1111-111111111111", "", "interactive", "claude-desktop", now), true},          // desktop
		{sfx(8, sidA, "", "interactive", "cli", now.Add(-time.Hour)), false},                                      // stale file of a live conversation: dropped
		{sfx(9, "99999999-9999-9999-9999-999999999999", "", "interactive", "cli", now.Add(-3*time.Hour)), false},  // ended dup (older)
		{sfx(10, "99999999-9999-9999-9999-999999999999", "", "interactive", "cli", now.Add(-1*time.Hour)), false}, // ended dup (newest wins)
		{sfx(11, "22222222-2222-2222-2222-222222222222", "", "interactive", "cli", now), true},                    // self
	}
	rows := buildLoose("", es, now, map[int]bool{11: true})
	got := map[int]looseRow{}
	for _, r := range rows {
		got[r.Pid] = r
	}
	for _, want := range []int{1, 5, 7, 10, 11} {
		if _, ok := got[want]; !ok {
			t.Errorf("pid %d missing from %v", want, rows)
		}
	}
	for _, no := range []int{2, 3, 4, 6, 8, 9} {
		if _, ok := got[no]; ok {
			t.Errorf("pid %d should be filtered out", no)
		}
	}
	if len(rows) != 5 {
		t.Errorf("want 5 rows, got %d", len(rows))
	}
	if !got[11].Self || got[1].Self {
		t.Errorf("self flag wrong: %+v %+v", got[11], got[1])
	}
	if rows[len(rows)-1].Alive || !rows[0].Alive {
		t.Errorf("alive rows must sort first: %+v", rows)
	}
}

func TestLooseRiskMapping(t *testing.T) {
	now := time.Now()
	cases := []struct {
		host, ep string
		alive    bool
		want     string
	}{
		{"mini", "cli", true, "ssh"},
		{"", "cli", true, "window"},
		{"", "claude-desktop", true, "desktop"},
		{"mini", "cli", false, "ended"},
		{"", "cli", false, "ended"},
	}
	for _, c := range cases {
		if got := looseRisk(c.host, sessEntry{sfx(1, sidA, "", "interactive", c.ep, now), c.alive}); got != c.want {
			t.Errorf("%+v: got %s", c, got)
		}
	}
	for r, want := range map[string]string{"ssh": "ssh drop kills it", "window": "window close kills it", "desktop": "desktop app", "ended": "ended · resume"} {
		if got := looseReason(looseRow{Risk: r}); got != want {
			t.Errorf("reason %s: %s", r, got)
		}
	}
}

func TestLooseRefAndName(t *testing.T) {
	now := time.Now()
	sf := sfx(1, sidA, "", "interactive", "cli", now)
	r := buildLoose("dev@mac-mini.tailnet", []sessEntry{{sf, true}}, now, nil)[0]
	if r.Ref != "mac-mini/0a1b2c3d" || r.Host != "mac-mini" || r.Name != "proj" || r.Risk != "ssh" {
		t.Errorf("row: %+v", r)
	}
	sf.Name = "測試工作區"
	if r := buildLoose("", []sessEntry{{sf, true}}, now, nil)[0]; r.Name != "測試工作區" || r.Ref != "local/0a1b2c3d" {
		t.Errorf("row: %+v", r)
	}
	b, _ := json.Marshal(r)
	for _, k := range []string{`"ref"`, `"host"`, `"pid"`, `"session_id"`, `"cwd"`, `"name"`, `"status"`, `"entrypoint"`, `"alive"`, `"updated_at"`, `"risk"`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("json lacks %s: %s", k, b)
		}
	}
}

func TestKeepFlags(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"claude", nil},
		{"claude --model opus --effort high --dangerously-skip-permissions", []string{"--model", "opus", "--effort", "high"}},
		{"claude --model opus --continue -p hi --resume abc --effort high", []string{"--model", "opus"}}, // stops at positional "hi"
		{"node /x/claude --permission-mode plan --add-dir /a --model m", nil},                            // "plan" is positional: stop
		{"claude --remote-control --model m", []string{"--remote-control", "--model", "m"}},
		{"claude --remote-control Demo --model m", []string{"--remote-control", "Demo", "--model", "m"}},
		{"claude --model opus --remote-control api-2", []string{"--model", "opus", "--remote-control", "api-2"}},
		{"claude --remote-control fix", []string{"--remote-control", "fix"}},
		{"claude --remote-control --effort low", []string{"--remote-control", "--effort", "low"}},
		{"claude --remote-control=api-2 --model=opus", []string{"--remote-control=api-2", "--model=opus"}},
		{"claude --remote-control=a/b", []string{"--remote-control"}},
		{"claude --model=op$us --effort=high", []string{"--effort=high"}},
		{"claude --model --continue", nil},
		{"claude --model opus fix the bug --dangerously-skip-permissions", []string{"--model", "opus"}},
		{"claude fix --add-dir / --permission-mode bypassPermissions --dangerously-skip-permissions", nil},
		{"claude --model opus -- --dangerously-skip-permissions --model evil", []string{"--model", "opus"}},
		{"claude --model a;rm", nil},
		{"/Users/x/Library/Application Support/Claude/claude-code/2.1/claude.app/Contents/MacOS/claude --model opus", []string{"--model", "opus"}},
		{"/Users/x/.claude/remote/ccd-cli/2.1.353-486e --effort max", []string{"--effort", "max"}},
		{"/Users/x/.local/share/claude/versions/2.1.356 --print --model m", []string{"--model", "m"}},
		{"/Users/x/.local/share/claude/versions/2.1.356 --model m --effort high", []string{"--model", "m", "--effort", "high"}},
		{"/Users/Dev Two/.local/share/claude/versions/2.1.356 --effort max", []string{"--effort", "max"}},
		{"claude --model", nil},
		{"claude --verbose --mcp-config x.json --model m", nil},
	}
	for _, c := range cases {
		if got := keepFlags(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %v want %v", c.in, got, c.want)
		}
	}
	if got := resumeArgv(sidA, []string{"--model", "X"}); !reflect.DeepEqual(got, []string{"claude", "--resume", sidA, "--model", "X"}) {
		t.Errorf("resumeArgv %v", got)
	}
	if got := shellJoin([]string{"claude", "--add-dir", "/a b", "it's"}); got != `'claude' '--add-dir' '/a b' 'it'\''s'` {
		t.Errorf("shellJoin %s", got)
	}
}

func TestParseLooseOutput(t *testing.T) {
	out := "Welcome banner\nalive|{\"pid\":10,\"sessionId\":\"s1\",\"kind\":\"interactive\"}\ndead|{\"pid\":11,\"sessionId\":\"s2\"}\nalive|not json\nalive|{\"pid\":0}\n"
	es := parseLooseOutput(out)
	if len(es) != 2 || !es[0].alive || es[0].sf.Pid != 10 || es[1].alive || es[1].sf.SessionID != "s2" {
		t.Fatalf("%+v", es)
	}
}

func writeSessFile(t *testing.T, dir string, sf sessFile) {
	t.Helper()
	b, _ := json.Marshal(sf)
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(sf.Pid)+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteLooseScript(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", dir)
	now := time.Now()
	writeSessFile(t, dir, sfx(os.Getpid(), sidA, "", "interactive", "cli", now))
	writeSessFile(t, dir, sfx(99999999, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", "", "interactive", "cli", now))
	_ = os.WriteFile(filepath.Join(dir, "123.abc.key"), []byte("secret"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "notes.json"), []byte("{}"), 0o644)
	out, err := exec.Command("sh", "-c", remoteLooseScript).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if strings.Contains(string(out), "secret") {
		t.Fatalf(".key leaked: %s", out)
	}
	es := parseLooseOutput(string(out))
	if len(es) != 2 {
		t.Fatalf("want 2 entries: %q", out)
	}
	rows := buildLoose("mini", es, now, nil)
	if len(rows) != 2 || rows[0].Risk != "ssh" || rows[1].Risk != "ended" || rows[0].Pid != os.Getpid() {
		t.Fatalf("%+v", rows)
	}
	one, err := exec.Command("sh", "-c", remoteSessionScript(os.Getpid())).CombinedOutput()
	if es := parseLooseOutput(string(one)); err != nil || len(es) != 1 || !es[0].alive {
		t.Fatalf("one-pid script: %v %q", err, one)
	}
	if _, err := exec.Command("sh", "-c", remoteSessionScript(12345678)).CombinedOutput(); err == nil {
		t.Fatal("missing file must fail")
	}
}

func TestReadLocalSessionsIgnoresNonJSON(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", dir)
	writeSessFile(t, dir, sfx(os.Getpid(), sidA, "", "interactive", "cli", time.Now()))
	_ = os.WriteFile(filepath.Join(dir, "2823.deadbeef.key"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "7.json"), []byte("{broken"), 0o600)
	es := readLocalSessions()
	if len(es) != 1 || !es[0].alive {
		t.Fatalf("%+v", es)
	}
}

func TestCheckProtectable(t *testing.T) {
	now := time.Now()
	ok := sfx(50, sidA, "", "interactive", "cli", now)
	if err := checkProtectable(ok, sidA, nil); err != nil {
		t.Fatal(err)
	}
	if err := checkProtectable(ok, "", map[int]bool{1: true}); err != nil {
		t.Fatal(err)
	}
	bad := map[string]error{
		"mismatch": checkProtectable(ok, "other-id", nil),
		"tmux":     checkProtectable(sfx(50, sidA, "work:@6.%6", "interactive", "cli", now), sidA, nil),
		"sdk":      checkProtectable(sfx(50, sidA, "", "interactive", "sdk-cli", now), sidA, nil),
		"kind":     checkProtectable(sfx(50, sidA, "", "background", "cli", now), sidA, nil),
		"ancestor": checkProtectable(ok, sidA, map[int]bool{50: true}),
	}
	for k, err := range bad {
		if err == nil {
			t.Errorf("%s: not refused", k)
		}
	}
	if err := bad["ancestor"]; err == nil || !strings.Contains(err.Error(), "cannot protect the session that runs this command") {
		t.Errorf("ancestor message: %v", err)
	}
}

func TestRunProtectRefusals(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir()) // never read the real hosts file
	dir := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", dir)
	now := time.Now()
	writeSessFile(t, dir, sfx(4242, sidA, "work:@6.%6", "interactive", "cli", now))
	writeSessFile(t, dir, sfx(os.Getpid(), "22222222-2222-2222-2222-222222222222", "", "interactive", "cli", now))
	if pp := os.Getppid(); pp > 1 {
		writeSessFile(t, dir, sfx(pp, "33333333-3333-3333-3333-333333333333", "", "interactive", "cli", now))
	}
	if _, err := runProtect(Config{}, "4242", "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "tmux") {
		t.Errorf("tmux session not refused: %v", err)
	}
	if _, err := runProtect(Config{}, strconv.Itoa(os.Getpid()), "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "runs this command") {
		t.Errorf("own pid not refused: %v", err)
	}
	if pp := os.Getppid(); pp > 1 {
		if _, err := runProtect(Config{}, strconv.Itoa(pp), "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "runs this command") {
			t.Errorf("ancestor pid not refused: %v", err)
		}
	}
	if _, err := runProtect(Config{}, "local/00000000", "", true, io.Discard); err == nil {
		t.Errorf("unknown ref accepted")
	}
}

func TestRunProtectNeedsYes(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	dir := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", dir)
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go c.Wait()
	t.Cleanup(func() { _ = c.Process.Signal(syscall.SIGTERM) })
	sf := sfx(c.Process.Pid, sidA, "", "interactive", "cli", time.Now())
	sf.Entrypoint = "claude-desktop"
	writeSessFile(t, dir, sf)
	var sb strings.Builder
	res, err := runProtect(Config{}, "local/0a1b2c3d", "", false, &sb)
	if err != nil || res.Code != 2 {
		t.Fatalf("want exit 2, got %+v %v", res, err)
	}
	if !strings.Contains(sb.String(), "original process will stop") || !strings.Contains(sb.String(), "Claude desktop may restart this session") {
		t.Errorf("confirmation text: %q", sb.String())
	}
	if !pidAlive(c.Process.Pid) {
		t.Fatal("process was touched without --yes")
	}
}

func TestLooseFeedKeepsFailedHostThenDrops(t *testing.T) {
	now := time.Now()
	lf := &looseFeed{hosts: map[string]hostRows{
		"mini": {[]looseRow{{Ref: "mini/aaaaaaaa", Pid: 1, Alive: true}}, now.Add(-30 * time.Second)},
		"old":  {[]looseRow{{Ref: "old/bbbbbbbb", Pid: 2, Alive: true}}, now.Add(-61 * time.Second)},
		"gone": {[]looseRow{{Ref: "gone/cccccccc", Pid: 3}}, now},
	}}
	lf.prune([]string{"", "mini", "old"}, now)
	snap := lf.snapshot()
	if len(snap) != 1 || snap[0].Ref != "mini/aaaaaaaa" {
		t.Fatalf("%+v", snap)
	}
	if got := (&looseFeed{}).snapshot(); got == nil {
		t.Fatal("snapshot must be [] not null")
	}
}

func TestWatchSnapshotHasLoose(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "tade")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Skipf("build: %v %s", err, out)
	}
	sess := filepath.Join(root, "sessions")
	_ = os.MkdirAll(sess, 0o755)
	writeSessFile(t, sess, sfx(os.Getpid(), sidA, "", "interactive", "cli", time.Now()))
	c := exec.Command(bin, "watch", "--interval", "1")
	c.Env = append(cleanTmuxEnv(), "TADE_HOME="+filepath.Join(root, "home"), "TADE_SOCKET=tadeprotwatch"+strconv.Itoa(os.Getpid()), "TADE_CLAUDE_SESSIONS="+sess)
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
		Loose []looseRow `json:"loose"`
	}
	if err := json.Unmarshal([]byte(line), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Loose == nil || len(snap.Loose) != 1 || snap.Loose[0].Ref != "local/0a1b2c3d" {
		t.Fatalf("loose key: %s", line)
	}
}

func TestFooterHintsLoose(t *testing.T) {
	if h := footerHints(hintCtx{Loose: true}, 80); !strings.Contains(h, "↵ continue") || strings.Contains(h, "reply") {
		t.Errorf("hint: %q", h)
	}
}

func TestSidebarLooseSection(t *testing.T) {
	s := &Sidebar{cfg: loadConfig(), w: 60, h: 30, states: map[string]State{}, ctxs: map[string]Ctx{}, collapsed: map[string]bool{}}
	s.build()
	for _, r := range s.rows {
		if strings.Contains(r.text, "ELSEWHERE") {
			t.Fatal("section must be hidden when N = 0")
		}
	}
	s.loose = []looseRow{{Ref: "local/aaaaaaaa", Name: "proj", Host: "local", Risk: "window", Alive: true, Project: new(bool)}}
	s.build()
	hdr, rows := -1, 0
	for i, r := range s.rows {
		if strings.Contains(r.text, "ELSEWHERE (1)") {
			hdr = i
		}
		if r.kind == rElse {
			rows++
			if !strings.Contains(r.text, "claude · Terminal window · local") || r.item.Risk != "window" {
				t.Errorf("row text: %q", r.text)
			}
		}
	}
	if hdr < 0 || rows != 1 {
		t.Fatalf("hdr=%d rows=%d", hdr, rows)
	}
	s.collapsed["elsewhere"] = true
	s.build()
	for _, r := range s.rows {
		if r.kind == rElse {
			t.Fatal("collapsed section still shows rows")
		}
	}
}

// ---- end to end: throwaway tmux server, fake claude, fake "original" process ---------------------------

func (e *env) code(args ...string) (string, int) {
	c := exec.Command(e.bin, args...)
	c.Env = e.vars
	out, err := c.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	}
	return string(out), code
}

func TestProtectEndToEnd(t *testing.T) {
	e := setup(t)
	root := t.TempDir()
	sess := filepath.Join(root, "sessions")
	work := filepath.Join(root, "work")
	for _, d := range []string{sess, work, filepath.Join(root, "orig")} {
		_ = os.MkdirAll(d, 0o755)
	}
	argvOut := filepath.Join(root, "argv.txt")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(argvOut) + "\nexec sleep 300\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.bin), "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	projs := filepath.Join(root, "projects")
	_ = os.MkdirAll(filepath.Join(projs, "-enc-cwd"), 0o755)
	if err := os.WriteFile(filepath.Join(projs, "-enc-cwd", sidA+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.vars = append(e.vars, "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+projs)
	e.boot()
	time.Sleep(400 * time.Millisecond)
	_ = os.Remove(argvOut) // the boot agent was the fake claude too

	orig := filepath.Join(root, "orig", "claude")
	fakeClaudeBin(t, filepath.Dir(orig))
	oc := exec.Command(orig, "--model", "X", "--continue", "-p", "hi")
	oc.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
	if err := oc.Start(); err != nil {
		t.Fatal(err)
	}
	pid := oc.Process.Pid
	go oc.Wait() // reap, so kill(pid,0) fails once it is gone
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGTERM) })
	time.Sleep(300 * time.Millisecond) // let the shell install its trap
	sf := sfx(pid, sidA, "", "interactive", "cli", time.Now())
	sf.Cwd, sf.Name = work, "fake-orig"
	writeSessFile(t, sess, sf)

	out, code := e.code("loose", "--json")
	var rows []looseRow
	if code != 0 || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || rows[0].Ref != "local/0a1b2c3d" || rows[0].Risk != "window" {
		t.Fatalf("loose --json: code=%d %s", code, out)
	}

	if out, code := e.code("protect", "local/0a1b2c3d"); code != 2 || !strings.Contains(out, "original process will stop") {
		t.Fatalf("without --yes: code=%d %s", code, out)
	}
	if !pidAlive(pid) {
		t.Fatal("original stopped without --yes")
	}

	out, code = e.code("protect", "--yes", "local/0a1b2c3d")
	if code != 0 || !strings.Contains(out, "fake-orig") {
		t.Fatalf("protect --yes: code=%d %s", code, out)
	}
	if pidAlive(pid) {
		t.Fatal("original still alive after protect")
	}
	eventually(t, "fake claude got argv", func() bool { b, _ := os.ReadFile(argvOut); return strings.Contains(string(b), "--resume") })
	b, _ := os.ReadFile(argvOut)
	got := strings.Fields(string(b))
	if !reflect.DeepEqual(got, []string{"--resume", sidA, "--model", "X"}) {
		t.Fatalf("new claude argv = %v", got)
	}
	if paneOf(e, "fake-orig") == "" {
		t.Fatalf("no tade agent named fake-orig; panes: %s", e.tmux("list-panes", "-a", "-F", "#{pane_id} #{@tade_name}"))
	}
	if out := e.run("agents", "--json"); !strings.Contains(out, `"fake-orig"`) {
		t.Fatalf("agents: %s", out)
	}
	// the session file is now stale: shows as ended, never as a second live row
	out, _ = e.code("loose", "--json")
	rows = nil
	_ = json.Unmarshal([]byte(out), &rows)
	if len(rows) != 1 || rows[0].Alive || rows[0].Risk != "ended" {
		t.Fatalf("after protect: %s", out)
	}
}

func TestProtectRefusesWhenSIGTERMIgnored(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", dir)
	stubborn := fakeClaudeBin(t, dir)
	c := exec.Command(stubborn)
	c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=ignore")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go c.Wait()
	t.Cleanup(func() { _ = c.Process.Kill() }) // test cleanup only; protect itself never SIGKILLs
	time.Sleep(300 * time.Millisecond)
	work := t.TempDir()
	sf := sfx(c.Process.Pid, sidA, "", "interactive", "cli", time.Now())
	sf.Cwd = work
	writeSessFile(t, dir, sf)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")) // preflight finds "claude"
	oldW, oldP := protWait, protPoll
	protWait, protPoll = 700*time.Millisecond, 50*time.Millisecond
	defer func() { protWait, protPoll = oldW, oldP }()
	_, err := runProtect(Config{}, strconv.Itoa(c.Process.Pid), "", true, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "still running or unreachable; nothing started") {
		t.Fatalf("err = %v", err)
	}
	if !pidAlive(c.Process.Pid) {
		t.Fatal("process was force-killed")
	}
}

func TestIsClaudeCmdline(t *testing.T) {
	for in, want := range map[string]bool{
		"claude --model x": true, "/usr/local/bin/claude": true, "/a/claude.exe": true,
		"/Users/x/.claude/remote/ccd-cli/2.1.353-486e --foo":                                           true,
		"/Users/x/Library/Application Support/Claude/claude-code/2.1/claude.app/Contents/MacOS/claude": true,
		"node /opt/claude/cli.js": true, "/opt/homebrew/bin/bun /x/claude-code/cli.js": true,
		"sleep 30": false, "/bin/sleep claude": false, "node server.js": false, "/bin/sh -c claude": false, "vim claude.go": false, "": false,
	} {
		if got := isClaudeCmdline(in); got != want {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
}

func TestProcStartHelpers(t *testing.T) {
	if !procStartMatches("Sun Dec 20 09:47:39 2026", "Sun Dec  20  09:47:39 2026") {
		t.Error("whitespace must be normalised")
	}
	if procStartMatches("Sun Dec 20 09:47:39 2026", "Sun Dec 20 09:47:40 2026") || procStartMatches("x", "") {
		t.Error("mismatch accepted")
	}
	pi, err := parseProcInfo("banner\npsok\nL|Sun Dec 20  9:47:39 2026\nC|/usr/bin/claude --model x\n")
	if err != nil || pi.gone || pi.lstart != "Sun Dec 20 9:47:39 2026" || pi.cmdline != "/usr/bin/claude --model x" {
		t.Fatalf("%+v %v", pi, err)
	}
	if pi, err := parseProcInfo("psok\ngone\n"); err != nil || !pi.gone {
		t.Fatalf("%+v %v", pi, err)
	}
	if _, err := parseProcInfo("banner only\n"); err == nil {
		t.Error("reply without psok must be an error")
	}
}

func fakeRun(t *testing.T, f func(host, script string) (string, error)) {
	t.Helper()
	old := protRunOn
	protRunOn = f
	t.Cleanup(func() { protRunOn = old })
}

func TestTransportErrorsAbort(t *testing.T) {
	fakeRun(t, func(string, string) (string, error) { return "", io.ErrUnexpectedEOF })
	if _, _, err := verifyOriginal("mini", sessFile{Pid: 5}); err == nil || !strings.Contains(err.Error(), "could not reach mini") || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("err = %v", err)
	}
	if _, err := procInfoOn("mini", 5); err == nil {
		t.Fatal("transport error treated as gone")
	}
	if alive, err := aliveOn("mini", 5); err == nil || alive {
		t.Fatalf("aliveOn: %v %v", alive, err)
	}
	// wait loop: errors never count as gone
	oldW, oldP := protWait, protPoll
	protWait, protPoll = 200*time.Millisecond, 20*time.Millisecond
	defer func() { protWait, protPoll = oldW, oldP }()
	if err := waitGone("mini", 5); err == nil || !strings.Contains(err.Error(), "still running or unreachable; nothing started") {
		t.Fatalf("waitGone: %v", err)
	}
	// explicit gone after a few errors is fine
	n := 0
	fakeRun(t, func(string, string) (string, error) {
		n++
		if n < 3 {
			return "", io.ErrUnexpectedEOF
		}
		return "gone\n", nil
	})
	if err := waitGone("mini", 5); err != nil {
		t.Fatalf("waitGone after recovery: %v", err)
	}
	fakeRun(t, func(string, string) (string, error) { return "alive\n", nil })
	if err := waitGone("mini", 5); err == nil {
		t.Fatal("alive process reported gone")
	}
}

func TestVerifyOriginalRemoteIdentity(t *testing.T) {
	fakeRun(t, func(string, string) (string, error) {
		return "psok\nL|Sun Dec 20 09:47:39 2026\nC|/usr/bin/claude --model opus fix\n", nil
	})
	alive, kept, err := verifyOriginal("mini", sessFile{Pid: 5, ProcStart: "Sun Dec 20 09:47:39 2026"})
	if err != nil || !alive || !reflect.DeepEqual(kept, []string{"--model", "opus"}) {
		t.Fatalf("%v %v %v", alive, kept, err)
	}
	if _, _, err := verifyOriginal("mini", sessFile{Pid: 5, ProcStart: "Sun Dec 20 08:00:00 2026"}); err == nil || !strings.Contains(err.Error(), "is a different process now; nothing changed") {
		t.Fatalf("mismatch: %v", err)
	}
	fakeRun(t, func(string, string) (string, error) { return "psok\ngone\n", nil })
	if alive, _, err := verifyOriginal("mini", sessFile{Pid: 5}); err != nil || alive {
		t.Fatalf("gone: %v %v", alive, err)
	}
}

// a live non-claude pid whose session file carries a wrong procStart must be refused and left running.
func TestRunProtectRefusesPidReuse(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	dir := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", dir)
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go c.Wait()
	t.Cleanup(func() { _ = c.Process.Signal(syscall.SIGTERM) })
	sf := sfx(c.Process.Pid, sidA, "", "interactive", "cli", time.Now())
	sf.Cwd, sf.ProcStart = t.TempDir(), "Mon Jan  1 00:00:00 2001"
	writeSessFile(t, dir, sf)
	_, err := runProtect(Config{}, strconv.Itoa(c.Process.Pid), "", true, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "is a different process now; nothing changed") {
		t.Fatalf("err = %v", err)
	}
	if !pidAlive(c.Process.Pid) {
		t.Fatal("process was signalled")
	}
	// local ps parsing against the real process
	pi, err := procInfoOn("", c.Process.Pid)
	if err != nil || pi.gone || !strings.Contains(pi.cmdline, "sleep") || pi.lstart == "" {
		t.Fatalf("procInfoOn: %+v %v", pi, err)
	}
	// right procStart but not a claude process: still refused
	sf.ProcStart = pi.lstart
	writeSessFile(t, dir, sf)
	if _, err := runProtect(Config{}, strconv.Itoa(c.Process.Pid), "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "not a claude process") {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionIDValidation(t *testing.T) {
	now := time.Now()
	bad := sfx(1, "../../etc/passwd", "", "interactive", "cli", now)
	if rows := buildLoose("", []sessEntry{{bad, true}}, now, nil); len(rows) != 0 {
		t.Fatalf("bad sid listed: %+v", rows)
	}
	if err := checkProtectable(bad, "", nil); err == nil {
		t.Fatal("bad sid accepted")
	}
	if err := checkProtectable(sfx(1, sidA, "", "interactive", "cli", now), "", nil); err != nil {
		t.Fatal(err)
	}
}

func TestHasTranscriptOn(t *testing.T) {
	projs := t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", projs)
	if ok, err := hasTranscriptOn("", sidA); err != nil || ok {
		t.Fatalf("absent: %v %v", ok, err)
	}
	_ = os.MkdirAll(filepath.Join(projs, "-enc"), 0o755)
	_ = os.WriteFile(filepath.Join(projs, "-enc", sidA+".jsonl"), []byte("{}\n"), 0o644)
	if ok, err := hasTranscriptOn("", sidA); err != nil || !ok {
		t.Fatalf("present: %v %v", ok, err)
	}
	if _, err := hasTranscriptOn("", "../x"); err == nil {
		t.Fatal("bad sid accepted")
	}
	fakeRun(t, func(string, string) (string, error) { return "has\n", nil })
	if ok, err := hasTranscriptOn("mini", sidA); err != nil || !ok {
		t.Fatalf("remote has: %v %v", ok, err)
	}
	fakeRun(t, func(string, string) (string, error) { return "none\n", nil })
	if ok, err := hasTranscriptOn("mini", sidA); err != nil || ok {
		t.Fatalf("remote none: %v %v", ok, err)
	}
	fakeRun(t, func(string, string) (string, error) { return "", io.ErrUnexpectedEOF })
	if _, err := hasTranscriptOn("mini", sidA); err == nil {
		t.Fatal("transport error treated as absent")
	}
}

// no transcript yet: confirmation says a new empty session starts; ended + no transcript is refused;
// a transport error while checking changes nothing.
func TestProtectNoTranscript(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	dir := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", dir)
	t.Setenv("TADE_CLAUDE_PROJECTS", t.TempDir())
	c := exec.Command("sleep", "30")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go c.Wait()
	t.Cleanup(func() { _ = c.Process.Signal(syscall.SIGTERM) })
	writeSessFile(t, dir, sfx(c.Process.Pid, sidA, "", "interactive", "cli", time.Now()))
	var sb strings.Builder
	res, err := runProtect(Config{}, "local/0a1b2c3d", "", false, &sb)
	if err != nil || res.Code != 2 || !strings.Contains(sb.String(), "no messages yet: a new empty session starts in its place") || strings.Contains(sb.String(), "claude --resume") {
		t.Fatalf("alive+absent: %+v %v %q", res, err, sb.String())
	}
	if !pidAlive(c.Process.Pid) {
		t.Fatal("process touched")
	}
	// transcript present: resume wording
	_ = os.MkdirAll(filepath.Join(os.Getenv("TADE_CLAUDE_PROJECTS"), "-enc"), 0o755)
	_ = os.WriteFile(filepath.Join(os.Getenv("TADE_CLAUDE_PROJECTS"), "-enc", sidA+".jsonl"), []byte("{}\n"), 0o644)
	sb.Reset()
	if res, err := runProtect(Config{}, "local/0a1b2c3d", "", false, &sb); err != nil || res.Code != 2 || !strings.Contains(sb.String(), "claude --resume") {
		t.Fatalf("alive+present: %+v %v %q", res, err, sb.String())
	}
	// ended + absent: refused
	os.Remove(filepath.Join(os.Getenv("TADE_CLAUDE_PROJECTS"), "-enc", sidA+".jsonl"))
	sf := sfx(99999999, sidA, "", "interactive", "cli", time.Now().Add(-time.Hour))
	_ = os.Remove(filepath.Join(dir, strconv.Itoa(c.Process.Pid)+".json"))
	writeSessFile(t, dir, sf)
	if _, err := runProtect(Config{}, "99999999", "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "nothing to resume: session "+sidA+" has no messages") {
		t.Fatalf("ended+absent err = %v", err)
	}
}

// A native install runs a file named after its version.
func TestIsClaudeNativeInstall(t *testing.T) {
	for cmd, want := range map[string]bool{
		"/Users/x/.local/share/claude/versions/2.1.356 --print --sdk-url u": true,
		"/Users/Dev Two/.local/share/claude/versions/2.1.356 --print":       true,
		"/x/versions/2.1.3":             false,
		"/x/claude/2.1.3":               false,
		"/x/claude/versions/evil":       false,
		"/x/claude/versions/2.1.3-evil": false,
		"/x/claude/versions/2":          false,
		"/x/claude/other/2.1.3":         false,
	} {
		if got := isClaudeCmdline(cmd); got != want {
			t.Errorf("%q: %v", cmd, got)
		}
	}
}

// A process that has ended but was not collected by its parent (a zombie) counts as gone, though kill -0 succeeds.
// A process collected between `kill -0` and `ps` leaves ps without a state: it is gone, not alive.
func TestCollectedMeanwhileCountsAsGone(t *testing.T) {
	realPS, err := exec.LookPath("ps")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for k, v := range map[string]string{"TADE_CLAUDE_PROJECTS": "projects", "TADE_CLAUDE_SESSIONS": "sessions", "TADE_TRASH": "Trash", "TADE_HOME": "home"} {
		t.Setenv(k, filepath.Join(dir, v))
	}
	_ = os.MkdirAll(filepath.Join(dir, "projects", "-enc"), 0o700)
	_ = os.MkdirAll(filepath.Join(dir, "sessions"), 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	fakeRun(t, func(_, script string) (string, error) {
		out, err := exec.Command("sh", "-c", script).Output()
		return string(out), err
	})
	// ending: a process that the fake ps ends, and waits for its collection, when asked for its state
	ending := func() int {
		c := exec.Command("sleep", "60")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = c.Wait(); close(done) }()
		t.Cleanup(func() { _ = c.Process.Kill(); <-done })
		p := strconv.Itoa(c.Process.Pid)
		fake := "#!/bin/sh\nif [ \"$*\" = '-o stat= -p " + p + "' ]; then kill -9 " + p + "; while kill -0 " + p +
			" 2>/dev/null; do sleep 0.01; done; exit 1; fi\nexec " + realPS + " \"$@\"\n"
		if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		return c.Process.Pid
	}
	for _, host := range []string{"", "mini"} {
		if alive, err := aliveOn(host, ending()); err != nil || alive {
			t.Errorf("aliveOn(%q): %v %v", host, alive, err)
		}
	}
	// Delete: the session file names it
	if err := os.WriteFile(filepath.Join(dir, "projects", "-enc", sidA+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSessFile(t, filepath.Join(dir, "sessions"), sfx(ending(), sidA, "", "interactive", "cli", time.Now()))
	if _, _, _, err := runConv("", sidA, "move", ""); err != nil {
		t.Errorf("move: %v", err)
	}
}

func TestZombieCountsAsGone(t *testing.T) {
	c := exec.Command("true")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Wait() }) // until then it stays a zombie
	pid := c.Process.Pid
	eventually(t, "zombie", func() bool {
		out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		return strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
	})
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("kill -0: %v", err)
	}
	// the remote lines run in a local sh
	fakeRun(t, func(_, script string) (string, error) {
		out, err := exec.Command("sh", "-c", script).Output()
		return string(out), err
	})
	oldW, oldP := protWait, protPoll
	protWait, protPoll = 500*time.Millisecond, 20*time.Millisecond
	defer func() { protWait, protPoll = oldW, oldP }()
	for _, host := range []string{"", "mini"} {
		if alive, err := aliveOn(host, pid); err != nil || alive {
			t.Errorf("aliveOn(%q): %v %v", host, alive, err)
		}
		if err := waitGone(host, pid); err != nil {
			t.Errorf("waitGone(%q): %v", host, err)
		}
		if pi, err := procInfoOn(host, pid); err != nil || !pi.gone {
			t.Errorf("procInfoOn(%q): %+v %v", host, pi, err)
		}
		if alive, err := aliveOn(host, os.Getpid()); err != nil || !alive {
			t.Errorf("aliveOn(%q) of a running process: %v %v", host, alive, err)
		}
	}

	// Delete moves the files of a conversation whose session file names the zombie
	dir := t.TempDir()
	for k, v := range map[string]string{"TADE_CLAUDE_PROJECTS": "projects", "TADE_CLAUDE_SESSIONS": "sessions", "TADE_TRASH": "Trash", "TADE_HOME": "home"} {
		t.Setenv(k, filepath.Join(dir, v))
	}
	transcript := filepath.Join(dir, "projects", "-enc", sidA+".jsonl")
	_ = os.MkdirAll(filepath.Dir(transcript), 0o700)
	_ = os.MkdirAll(filepath.Join(dir, "sessions"), 0o700)
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSessFile(t, filepath.Join(dir, "sessions"), sfx(pid, sidA, "", "interactive", "cli", time.Now()))
	if _, _, _, err := runConv("", sidA, "move", ""); err != nil {
		t.Fatalf("move: %v", err)
	}
	if _, err := os.Stat(transcript); !os.IsNotExist(err) {
		t.Errorf("transcript still there: %v", err)
	}

	// its session file still there: resume and delete by session id do not call the conversation open
	for _, k := range []string{"TMUX_TMPDIR", "TADE_TMUX_DIR"} {
		t.Setenv(k, dir)
	}
	t.Setenv("TADE_SOCKET", "zombie"+strconv.Itoa(os.Getpid()))
	oldH, oldT := histRunOn, histLocalTade
	defer func() { histRunOn, histLocalTade = oldH, oldT }()
	histRunOn = protRunOn // the remote line, in a local sh
	histLocalTade = func() histTade { return histTade{} }
	if err := os.WriteFile(transcript, []byte(`{"type":"user","cwd":"/tmp","message":{"content":"hi"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const sidB = "bbbbbbbb-1111-4222-8333-444455556666"
	running := filepath.Join(dir, "projects", "-enc", sidB+".jsonl")
	if err := os.WriteFile(running, []byte(`{"type":"user","cwd":"/tmp","message":{"content":"hi"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSessFile(t, filepath.Join(dir, "sessions"), sfx(os.Getpid(), sidB, "", "interactive", "cli", time.Now()))
	// a relative --cwd ends the resume right after the "is it open" checks, so nothing is started
	o := histResumeOpts{Force: true, Cwd: "relative"}
	for _, host := range []string{"local", "mini"} {
		var out, errw strings.Builder
		code, err := runHistoryResumeOpts(Config{}, sidA, host, o, &out, &errw)
		if code != 1 || err == nil || !strings.Contains(err.Error(), "which folder") {
			t.Errorf("resume(%s) of an ended one: %d %v %q", host, code, err, errw.String())
		}
		if d, err := deleteRow(Config{}, sidA, host); err != nil || d.row != nil {
			t.Errorf("delete(%s) of an ended one: %+v %v", host, d, err)
		}
		if code, err := runHistoryResumeOpts(Config{}, sidB, host, o, &out, &errw); code != histExitAlive || err != nil {
			t.Errorf("resume(%s) of a running one: %d %v", host, code, err)
		}
	}
	// takeover's "Claude started it again" check
	if got, err := sessionHolder("", sidA); err != nil || got != 0 {
		t.Errorf("sessionHolder of an ended one: %d %v", got, err)
	}
	// when the host can not be asked, it stays open
	it := histItem{Alive: true, rawHost: "mini", procs: []histProc{{pid: pid, ref: "mini/x"}}}
	fakeRun(t, func(string, string) (string, error) { return "", io.ErrUnexpectedEOF })
	if it.confirmAlive(); !it.Alive {
		t.Error("an unreachable host counted as gone")
	}
}
