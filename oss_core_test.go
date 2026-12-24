package main

// AC-OSS 1–8: no lost work, messages reach the right agent and question, honest permissions.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// ossIO runs fn with os.Stdout and os.Stderr captured.
func ossIO(t *testing.T, fn func()) (string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	var got [2]string
	var wg sync.WaitGroup
	var ws [2]*os.File
	for i := range ws {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		ws[i] = w
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			b, _ := io.ReadAll(r)
			got[i] = string(b)
		}(i)
	}
	os.Stdout, os.Stderr = ws[0], ws[1]
	func() {
		defer func() {
			os.Stdout, os.Stderr = oldOut, oldErr
			_, _ = ws[0].Close(), ws[1].Close()
		}()
		fn()
	}()
	wg.Wait()
	return got[0], got[1]
}

// ossServer is a private tmux server with just enough of tade's layout for spawn().
func ossServer(t *testing.T) {
	t.Helper()
	needTmux(t)
	privateTmux(t, "oss")
	t.Setenv("TADE_NAME", "")
	if out, err := tmux("new-session", "-d", "-s", uiSession, "sleep", "300"); err != nil {
		t.Fatal(out, err)
	}
}

func ossSpawn(t *testing.T, name, dir, project, tree string, argv ...string) Pane {
	t.Helper()
	if len(argv) == 0 {
		argv = []string{"sleep", "300"}
	}
	if _, err := spawn(SpawnOpts{Name: name, Kind: "claude", Dir: dir, Project: project, Tree: tree, Mode: "interactive", Argv: argv, NoWrap: true}); err != nil {
		t.Fatal(err)
	}
	p, ok := findAgent(name)
	if !ok {
		t.Fatal("no pane", name)
	}
	return p
}

func ossGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return out
}

func ossWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func ossExists(path string) bool { _, err := os.Stat(path); return err == nil }

// ossConfig makes claude a shell script, so headless runs need no real CLI.
func ossConfig(t *testing.T, script string, yoloFlags []string) Config {
	t.Helper()
	t.Setenv("TADE_VAULT", "file")
	c := defaultConfig()
	d := c.Agents["claude"]
	d.Headless, d.ModelFlag, d.Yolo = []string{"sh", "-c", script, "x", "{prompt}"}, "", yoloFlags
	c.Agents["claude"] = d
	b, _ := json.Marshal(c)
	_ = os.MkdirAll(homeDir(), 0o700)
	ossWrite(t, configPath(), string(b))
	return loadConfig()
}

// ---- OSS-1 ----

func TestOSS1_KillKeepsDirtyWorktree(t *testing.T) {
	ossServer(t)
	repo := gitRepoWith(t, map[string]string{"a.txt": "a\n"})
	mk := func(name string) string {
		tree, err := makeWorktree(repo, name, "tade/"+name)
		if err != nil {
			t.Fatal(err)
		}
		ossSpawn(t, name, tree, repo, tree)
		return tree
	}
	dirty, untracked, clean := mk("dirty"), mk("untracked"), mk("clean")
	ossWrite(t, filepath.Join(dirty, "a.txt"), "unsaved\n")
	ossWrite(t, filepath.Join(untracked, "new.txt"), "new\n")
	ossGit(t, repo, "config", "status.showUntrackedFiles", "no") // must not turn into data loss

	_, errOut := ossIO(t, func() { run([]string{"kill", "dirty", "untracked", "clean"}) })
	for _, f := range []string{filepath.Join(dirty, "a.txt"), filepath.Join(untracked, "new.txt")} {
		if !ossExists(f) {
			t.Fatalf("work destroyed: %s", f)
		}
	}
	for _, tree := range []string{dirty, untracked} {
		if !strings.Contains(errOut, tree) {
			t.Errorf("stderr does not say where the work is (%s): %q", tree, errOut)
		}
	}
	if ossExists(clean) || strings.Contains(errOut, clean) {
		t.Errorf("clean worktree should be removed silently: %q", errOut)
	}
}

func TestOSS1_SidebarFlashFitsTheLine(t *testing.T) {
	t.Setenv("HOME", "/h/u")
	got := keptFlash("/h/u/.tade/wt/a-rather-long-repository-name/dev-2", 34)
	if !strings.HasPrefix(got, "✗ kept …") || !strings.HasSuffix(got, "/dev-2") || displayWidth(got) > 33 {
		t.Errorf("flash = %q", got)
	}
	if got := keptFlash("/h/u/.tade/wt/r/dev", 80); got != "✗ kept ~/.tade/wt/r/dev" {
		t.Errorf("flash = %q", got)
	}
}

// ---- OSS-2 ----

// ossFan builds a finished two-run fanout: run 1 committed a change, run 2 has nothing yet.
func ossFan(t *testing.T) (repo string, m *fanMeta) {
	t.Helper()
	needTmux(t)
	t.Setenv("TADE_HOME", t.TempDir())
	repo = gitRepoWith(t, map[string]string{"a.txt": "a\n"})
	m = &fanMeta{ID: "o", Project: repo, Base: ossGit(t, repo, "rev-parse", "HEAD")}
	for i, n := range []string{"r1", "r2"} {
		tree, err := makeWorktree(repo, n, "tade/"+n)
		if err != nil {
			t.Fatal(err)
		}
		m.Runs = append(m.Runs, fanRun{N: i + 1, Agent: "claude", Branch: "tade/" + n, Tree: tree, State: "done"})
	}
	ossWrite(t, filepath.Join(m.Runs[0].Tree, "a.txt"), "run one\n")
	if err := commitRun(m.Runs[0].Tree, "run 1"); err != nil {
		t.Fatal(err)
	}
	m.save()
	return repo, m
}

func TestOSS2_PickLeavesAMergeInProgressAlone(t *testing.T) {
	repo, _ := ossFan(t)
	ossGit(t, repo, "checkout", "-q", "-b", "other")
	ossWrite(t, filepath.Join(repo, "a.txt"), "other\n")
	ossGit(t, repo, "commit", "-qam", "other")
	ossGit(t, repo, "checkout", "-q", "-")
	ossWrite(t, filepath.Join(repo, "a.txt"), "mine\n")
	ossGit(t, repo, "commit", "-qam", "mine")
	if _, err := git(repo, "merge", "other"); err == nil {
		t.Fatal("expected a conflict")
	}
	ossWrite(t, filepath.Join(repo, "a.txt"), "resolved by hand\n")

	code := 0
	_, errOut := ossIO(t, func() { code = cmdPick(parse([]string{"o", "1"})) })
	if code == 0 || !strings.Contains(errOut, "already in progress") {
		t.Errorf("code %d, stderr %q", code, errOut)
	}
	ossGit(t, repo, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "resolved by hand\n" {
		t.Errorf("hand resolution lost: %q", b)
	}
}

func TestOSS2_PickAbortsOnlyItsOwnFailedMerge(t *testing.T) {
	repo, _ := ossFan(t)
	ossWrite(t, filepath.Join(repo, "a.txt"), "conflicting\n")
	ossGit(t, repo, "commit", "-qam", "mine")
	code := 0
	ossIO(t, func() { code = cmdPick(parse([]string{"o", "1"})) })
	if code == 0 {
		t.Fatal("conflict expected")
	}
	if _, err := git(repo, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		t.Error("pick left its own merge behind")
	}
}

func TestOSS2_PickKeepsDirtyWorktrees(t *testing.T) {
	_, m := ossFan(t)
	left := filepath.Join(m.Runs[1].Tree, "left.txt")
	ossWrite(t, left, "not committed\n")
	code := 0
	out, errOut := ossIO(t, func() { code = cmdPick(parse([]string{"o", "1"})) })
	if code != 0 {
		t.Fatal(errOut)
	}
	if !ossExists(left) || !strings.Contains(out, m.Runs[1].Tree) {
		t.Errorf("dirty worktree removed or not reported: %q", out)
	}
	if ossExists(m.Runs[0].Tree) {
		t.Error("clean worktree should be removed")
	}
}

func TestOSS2_FailedSnapshotIsReportedAndKept(t *testing.T) {
	needTmux(t)
	t.Setenv("TADE_HOME", t.TempDir())
	cfg := ossConfig(t, `echo work > made.txt`, nil)
	repo := gitRepoWith(t, map[string]string{"a.txt": "a\n"})
	ossWrite(t, filepath.Join(repo, ".git", "hooks", "pre-commit"), "#!/bin/sh\necho hook says no >&2\nexit 1\n")
	out, errOut := ossIO(t, func() {
		cmdFanout(cfg, parse([]string{"task", "--agents", "claude", "--dir", repo, "--id", "h"}))
	})
	m, err := loadFan("h")
	if err != nil {
		t.Fatal(err, errOut)
	}
	tree := m.Runs[0].Tree
	if !strings.Contains(out, "snapshot commit failed") || !strings.Contains(out, "hook says no") || !strings.Contains(out, tree) || m.Runs[0].State != "error" {
		t.Errorf("failure not reported (state %s): %s", m.Runs[0].State, out)
	}
	ossIO(t, func() { cmdPick(parse([]string{"h", "1"})) })
	if !ossExists(filepath.Join(tree, "made.txt")) {
		t.Error("work of the failed snapshot destroyed")
	}
}

// ---- OSS-3 ----

func TestOSS3_EveryPasteUsesItsOwnBuffer(t *testing.T) {
	needTmux(t)
	privateTmux(t, "oss3")
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	// fake tmux and ssh only record their arguments
	ossWrite(t, filepath.Join(bin, "tmux"), "#!/bin/sh\nprintf '%s ' \"$@\" >> "+shellQuote(log)+"\necho >> "+shellQuote(log)+"\n")
	ossWrite(t, filepath.Join(bin, "ssh"), "#!/bin/sh\nprintf '%s ' \"$@\" >> "+shellQuote(log)+"\necho >> "+shellQuote(log)+"\n")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	re := regexp.MustCompile(`set-buffer'? '?-b'? '?([A-Za-z0-9_]+)`)
	names := func(send func()) []string {
		_ = os.Remove(log)
		send()
		send()
		b, _ := os.ReadFile(log)
		var out []string
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			out = append(out, m[1])
		}
		return out
	}
	for what, send := range map[string]func(){
		"send":       func() { _ = sendText("%1", "hi") },
		"raw local":  func() { _ = sendRaw(Pane{ID: "%1"}, "a\nb") },
		"raw remote": func() { _ = sendRaw(Pane{ID: "%1", Ext: true, Host: "h", Sock: "/s"}, "a\nb") },
	} {
		if n := names(send); len(n) != 2 || n[0] == n[1] {
			t.Errorf("%s: buffer names %v", what, n)
		}
	}
}

// ---- OSS-4 ----

func TestOSS4_AnswerGoesToItsQuestion(t *testing.T) {
	ossServer(t)
	ossSpawn(t, "peer", t.TempDir(), "", "")
	question := func() string { // the question as the peer got it
		for i := 0; i < 100; i++ {
			if ms, _ := readInbox("peer"); len(ms) > 0 {
				last := ms[len(ms)-1]
				if !strings.Contains(last.Body, `(reply with: tade send you --re `+last.ID+` "<answer>")`) {
					t.Errorf("hint: %q", last.Body)
				}
				return last.ID
			}
			time.Sleep(50 * time.Millisecond)
		}
		return ""
	}
	ask := func(replies func(id string)) string {
		_ = os.RemoveAll(busDir())
		done := make(chan string, 1)
		go func() {
			out, _ := ossIO(t, func() { run([]string{"ask", "peer", "q?", "--timeout", "8"}) })
			done <- out
		}()
		id := question()
		time.Sleep(100 * time.Millisecond)
		replies(id)
		return strings.TrimSpace(<-done)
	}
	reply := func(body, re string) {
		_ = appendMsg(Msg{TS: time.Now(), From: "peer", To: "you", Body: body, ID: msgID(), Re: re})
	}
	if got := ask(func(id string) {
		reply("to another question", "12345")
		time.Sleep(600 * time.Millisecond)
		reply("right", id)
	}); got != "right" {
		t.Errorf("got %q", got)
	}
	if got := ask(func(string) { reply("forgot --re", "") }); got != "forgot --re" {
		t.Errorf("got %q", got)
	}
}

func TestOSS4_SendRecordsRe(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_SOCKET", "tadeoss4none")
	t.Setenv("TADE_NAME", "peer")
	ossIO(t, func() { run([]string{"send", "you", "--re", "77", "answer"}) })
	ms, _ := readInbox("you")
	if len(ms) != 1 || ms[0].Re != "77" || ms[0].Body != "answer" {
		t.Errorf("%+v", ms)
	}
}

// ---- OSS-5 ----

func TestOSS5_SendToNobodyWarns(t *testing.T) {
	ossServer(t)
	ossSpawn(t, "alive", t.TempDir(), "", "")
	for _, c := range []struct {
		to   string
		warn bool
	}{{"ghost", true}, {"alive", false}, {"you", false}} {
		code := 0
		_, errOut := ossIO(t, func() { code = run([]string{"send", c.to, "hello"}) })
		if code != 0 || strings.Contains(errOut, "no agent named") != c.warn || (c.warn && !strings.Contains(errOut, "waits in its inbox")) {
			t.Errorf("%s: code %d stderr %q", c.to, code, errOut)
		}
		if ms, _ := readInbox(c.to); len(ms) != 1 {
			t.Errorf("%s: stored %d messages", c.to, len(ms))
		}
	}
}

// ---- OSS-6 ----

func TestOSS6_DashTextIsText(t *testing.T) {
	for _, s := range []string{"- first item", "-1", "-> done", "-x y", "-\nmore"} {
		if f := parse([]string{"a", s}); len(f.pos) != 2 || f.pos[1] != s {
			t.Errorf("parse(%q) = %+v", s, f)
		}
	}
	f := parse([]string{"-w", "--model=a\nb", "--timeout", "-5", "--re", "- x", "--", "--json"})
	if !f.on("w") || f.get("model") != "a\nb" || f.get("timeout") != "-5" || f.get("re") != "- x" || len(f.pos) != 1 || f.pos[0] != "--json" {
		t.Errorf("flags changed: %+v", f)
	}

	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_SOCKET", "tadeoss6none")
	t.Setenv("TADE_NAME", "")
	ossConfig(t, `printf %s "$1"`, nil)
	ossIO(t, func() { run([]string{"send", "a", "- first item"}) })
	if ms, _ := readInbox("a"); len(ms) != 1 || ms[0].Body != "- first item" {
		t.Errorf("send: %+v", ms)
	}
	out, errOut := ossIO(t, func() { run([]string{"-p", "- fix this", "--agent", "claude"}) })
	if out != "- fix this" {
		t.Errorf("-p: out %q err %q", out, errOut)
	}
}

// ---- OSS-7 ----

func TestOSS7_CutsOnCharacterBoundaries(t *testing.T) {
	long := "a" + strings.Repeat("中", 3000)
	if got := firstLine(long); !utf8.ValidString(got) || len(got) > 60 || len(got) < 57 {
		t.Errorf("firstLine %q", got)
	}
	if got := cleanCommitMsg("ab" + long); !utf8.ValidString(got) || len(got) > 4000 || len(got) < 3997 {
		t.Errorf("cleanCommitMsg: %d bytes", len(got))
	}
	q := "a" + strings.Repeat("中", 30)
	if got := screenDelta("old", "old\n> "+q+"\nanswer 中", q); got != "answer 中" {
		t.Errorf("screenDelta %q", got)
	}
}

func TestOSS7_CommitDiffCut(t *testing.T) {
	ossServer(t)
	prompt := filepath.Join(t.TempDir(), "prompt")
	cfg := ossConfig(t, `printf %s "$1" > `+shellQuote(prompt)+`; echo "test: big"`, nil)
	for pad := 0; pad < 3; pad++ { // whatever the header length, one of three offsets splits a 3-byte character
		repo := gitRepoWith(t, map[string]string{"a.txt": "a\n"})
		ossWrite(t, filepath.Join(repo, "a.txt"), strings.Repeat("x", pad)+strings.Repeat("中", 20000)+"\n")
		name := "c" + string(rune('0'+pad))
		ossSpawn(t, name, repo, repo, "")
		ossIO(t, func() { cmdCommit(cfg, parse([]string{name})) })
		b, _ := os.ReadFile(prompt)
		if !strings.Contains(string(b), "(truncated)") || !utf8.Valid(b) {
			t.Fatalf("pad %d: diff cut inside a character (%d bytes)", pad, len(b))
		}
	}
}

// ---- OSS-8 ----

func TestOSS8_SaysWhenPermissionsAreSkipped(t *testing.T) {
	needTmux(t)
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_SOCKET", "tadeoss8none")
	t.Setenv("TADE_NAME", "")
	ossConfig(t, `echo ran`, []string{"--yolo-flag"})
	const line = "tade: claude run without permission questions (%); see README › Permissions\n"
	repo := gitRepoWith(t, map[string]string{"a.txt": "a\n"})
	for _, c := range []struct {
		args []string
		why  string
	}{
		{[]string{"-p", "x", "--role", "ops"}, `role "ops"`},
		{[]string{"ask", "ops", "x"}, `role "ops"`},
		{[]string{"flow", "goal", "--fg", "--dir", repo}, "flow"},
		{[]string{"fanout", "task", "--agents", "claude,claude", "--dir", repo}, "fanout"},
		{[]string{"-p", "x", "--role", "planner"}, ""},
		{[]string{"-p", "x", "--agent", "claude"}, ""},
	} {
		out, errOut := ossIO(t, func() { run(c.args) })
		want := ""
		if c.why != "" {
			want = strings.Replace(line, "%", c.why, 1)
		}
		if strings.Count(errOut, "permission") != strings.Count(want, "permission") || !strings.Contains(errOut, want) {
			t.Errorf("%v: stderr %q", c.args, errOut)
		}
		if strings.Contains(out, "permission questions") {
			t.Errorf("%v: stdout changed: %q", c.args, out)
		}
	}
	// no auto-approve flags, nothing skipped
	ossConfig(t, `echo ran`, nil)
	if _, errOut := ossIO(t, func() { run([]string{"-p", "x", "--role", "ops"}) }); strings.Contains(errOut, "permission") {
		t.Errorf("no yolo flags: %q", errOut)
	}
}

func TestOSS8_BackgroundPaths(t *testing.T) {
	ossServer(t)
	t.Setenv("TADE_BIN", buildTadeBin(t))
	ossConfig(t, `echo ran`, []string{"--yolo-flag"})
	repo := gitRepoWith(t, map[string]string{"a.txt": "a\n"})
	for _, args := range [][]string{
		{"-p", "x", "--role", "ops", "--bg", "--dir", repo},
		{"flow", "goal", "--dir", repo},
		{"fanout", "task", "--agents", "claude", "--bg", "--dir", repo},
	} {
		code := 0
		_, errOut := ossIO(t, func() { code = run(args) })
		if code != 0 || strings.Count(errOut, "without permission questions") != 1 {
			t.Errorf("%v: code %d stderr %q", args, code, errOut)
		}
	}
	time.Sleep(time.Second) // let the background jobs leave the temp dirs
}
