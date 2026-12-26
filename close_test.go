package main

// AC-CLOSE. Real throwaway tmux sockets and the fake claude; HOME, the projects folder and the Trash are all
// inside a test folder. Only processes started here are ever ended.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// closeClaude says what Claude Code says about itself: a session file, and a conversation once it has one.
// Arguments: SAID writes a conversation, the screen words BUSY / ASK / NOFILE choose the state.
const closeClaude = `#!/bin/sh
all="$*"; sid=; while [ $# -gt 0 ]; do case $1 in --resume|--session-id) sid=$2; shift;; esac; shift; done
[ -n "$sid" ] || sid=$(printf '%08d-1111-4222-8333-444455556666' $$)
st=idle; case "$all" in *BUSY*) st=busy;; *ASK*) st=waiting;; esac
case "$all" in *NOFILE*) ;; *)
printf '{"pid":%d,"sessionId":"%s","cwd":"%s","kind":"interactive","entrypoint":"cli","tmux":"a:@1.%%1","status":"%s","updatedAt":%s000}' $$ "$sid" "$PWD" $st $(date +%s) > "$TADE_CLAUDE_SESSIONS/$$.json";; esac
case "$all" in *SAID*)
  mkdir -p "$TADE_CLAUDE_PROJECTS/-enc"
  [ -f "$TADE_CLAUDE_PROJECTS/-enc/$sid.jsonl" ] || printf '{"type":"user","cwd":"%s","message":{"content":"hello"}}\n' "$PWD" > "$TADE_CLAUDE_PROJECTS/-enc/$sid.jsonl";; esac
printf '\033]2;✳ Claude Code\007'
echo "claude ready ($all)"
while IFS= read -r l; do echo "got: $l"; done
`

type closeEnv struct {
	*linkEnv
	projects, trash, work string
}

func newCloseEnv(t *testing.T) *closeEnv {
	e := &closeEnv{linkEnv: newLinkEnv(t)}
	bin := filepath.Dir(e.bin)
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(closeClaude), 0o755); err != nil {
		t.Fatal(err)
	}
	e.projects, e.trash = filepath.Join(e.dir, "projects"), filepath.Join(e.dir, "Trash")
	e.work = ewDir(t, e.linkEnv, "work")
	_ = os.MkdirAll(e.projects, 0o700)
	e.vars = append(e.vars, "TADE_TRASH="+e.trash)
	e.boot()
	return e
}

func (e *closeEnv) sidOf(name string) string {
	e.t.Helper()
	var sid string
	eventually(e.t, "conversation of "+name, func() bool {
		var a closeAnswer
		out := e.run("close", name, "--json")
		_ = json.Unmarshal([]byte(out), &a)
		sid = a.SessionID
		return sid != ""
	})
	return sid
}

// agent starts a claude agent and waits until it is up.
func (e *closeEnv) agent(name string, args ...string) {
	e.t.Helper()
	cfg := fmt.Sprintf(`{"agents":{"claude":{"cmd":["claude"%s]}}}`, strings.Join(append([]string{""}, quoted(args)...), ","))
	_ = os.MkdirAll(e.home, 0o700)
	_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(cfg), 0o600)
	if out := e.run("new", "claude", "--name", name, "--dir", e.work); !strings.Contains(out, name) {
		e.t.Fatalf("new: %s", out)
	}
	eventually(e.t, name+" ready", func() bool {
		return strings.Contains(e.tmux("capture-pane", "-p", "-t", paneOf(e.env, name)), "claude ready")
	})
}

func quoted(ss []string) (out []string) {
	for _, s := range ss {
		out = append(out, strconv.Quote(s))
	}
	return out
}

type closeAnswer struct {
	Ref, Question, Host, Name, Title string
	PID                              int
	Ask, Undo, Done                  bool
	SessionID                        string `json:"session_id"`
	Message                          string
}

func (e *closeEnv) answer(args ...string) closeAnswer {
	e.t.Helper()
	out, code := e.code(args...)
	var a closeAnswer
	if i := strings.IndexByte(out, '{'); code != 0 || i < 0 || json.Unmarshal([]byte(out[i:]), &a) != nil {
		e.t.Fatalf("%v: %d %s", args, code, out)
	}
	return a
}

func (e *closeEnv) refused(want string, args ...string) {
	e.t.Helper()
	if out, code := e.code(args...); code == 0 || !strings.Contains(out, want) {
		e.t.Fatalf("%v: want refusal with %q, got %d %s", args, want, code, out)
	}
}

// tree lists the files under dir, relative.
func tree(dir string) (out []string) {
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			r, _ := filepath.Rel(dir, p)
			out = append(out, r)
		}
		return nil
	})
	slices.Sort(out)
	return out
}

func (e *closeEnv) put(rel, text string) {
	e.t.Helper()
	p := filepath.Join(e.projects, rel)
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func TestCloseIdleAndUndo(t *testing.T) {
	e := newCloseEnv(t)
	e.agent("api", "SAID")
	sid := e.sidOf("api")
	e.tmux("set-option", "-p", "-t", paneOf(e.env, "api"), "@tade_phone", "1")

	a := e.answer("close", "api", "--json")
	if a.Ask || !a.Undo || a.SessionID != sid || a.Host != "local" || a.Name != "api" || a.Ref != "api" || a.PID <= 0 {
		t.Fatalf("plan: %+v", a)
	}
	if paneOf(e.env, "api") == "" {
		t.Fatal("closed without --yes")
	}
	e.refused("changed", "close", "api", "--yes", "--pid", "1")
	a = e.answer("close", "api", "--yes", "--json")
	if !a.Done || !a.Undo || a.Message != "Closed “api”. It is in Past conversations." || paneOf(e.env, "api") != "" {
		t.Fatalf("close: %+v", a)
	}
	b, _ := os.ReadFile(filepath.Join(e.home, "hidden.json"))
	if !strings.Contains(string(b), `"closed":true`) || !strings.Contains(string(b), sid) {
		t.Fatalf("hidden.json: %s", b)
	}
	if out := e.run("hide", "--list"); !strings.Contains(out, "nothing hidden") {
		t.Fatalf("closed is not hidden: %s", out)
	}
	if out := e.run("elsewhere", "--json"); strings.Contains(out, sid) {
		t.Fatalf("closed is gone from Elsewhere: %s", out)
	}
	if out := e.run("history"); !strings.Contains(out, "hello") {
		t.Fatalf("history: %s", out)
	}
	// Undo, within the minute in which history resume would otherwise warn
	if out := e.run("history", "resume", sid, "--name", "api"); strings.TrimSpace(out) != "api" {
		t.Fatalf("undo: %s", out)
	}
	eventually(t, "resumed", func() bool {
		s := e.tmux("display-message", "-p", "-t", paneOf(e.env, "api"), "#{pane_start_command}")
		return strings.Contains(s, "--resume "+sid) && strings.Contains(s, "--remote-control api")
	})
	if b, _ := os.ReadFile(filepath.Join(e.home, "hidden.json")); strings.Contains(string(b), sid) {
		t.Fatalf("running again: the entry goes: %s", b)
	}

	e.agent("fresh")
	fsid := e.sidOf("fresh")
	a = e.answer("close", "fresh", "--yes", "--json")
	if a.Undo || a.SessionID != fsid || a.Message != "Closed “fresh”. Nothing had been said in it." {
		t.Fatalf("nothing said: %+v", a)
	}
}

func TestCloseAsks(t *testing.T) {
	e := newCloseEnv(t)
	for _, c := range []struct{ name, arg, want string }{
		{"busy", "BUSY", "“busy” is working. Close it anyway?"},
		{"asks", "ASK", "“asks” is waiting for you. Close it anyway?"},
		{"blind", "NOFILE", "tade can not tell what “blind” is doing. Close it anyway?"},
	} {
		e.agent(c.name, c.arg)
		a := e.answer("close", c.name, "--json")
		if !a.Ask || a.Question != c.want {
			t.Fatalf("%s: %+v", c.name, a)
		}
		e.refused(c.want, "close", c.name, "--yes") // a reason to ask that nobody has seen
		if paneOf(e.env, c.name) == "" {
			t.Fatal("closed")
		}
		if a = e.answer("close", c.name, "--yes", "--json", "--pid", strconv.Itoa(a.PID)); !a.Done {
			t.Fatalf("%+v", a)
		}
	}
	// other kinds
	if out := e.run("new", "codex", "--name", "cx"); !strings.Contains(out, "cx") {
		t.Fatal(out)
	}
	a := e.answer("close", "cx", "--json")
	if !a.Ask || a.Undo || !strings.Contains(a.Question, noReopen) {
		t.Fatalf("codex: %+v", a)
	}
	e.refused("only delete Claude", "delete", "cx")
	// a worktree with changes
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", e.work}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s", out)
		}
	}
	_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"agents":{"claude":{"cmd":["claude","SAID"]}}}`), 0o600)
	if out := e.run("new", "claude", "--name", "wt", "--dir", e.work, "--worktree"); !strings.Contains(out, "wt") {
		t.Fatal(out)
	}
	e.sidOf("wt")
	if a = e.answer("close", "wt", "--json"); a.Ask || a.Undo {
		t.Fatalf("a clean worktree goes with the agent: %+v", a)
	}
	dir := filepath.Join(e.home, "wt", "work", "wt")
	_ = os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o600)
	a = e.answer("close", "wt", "--json")
	if want := "Close “wt”? Its folder with uncommitted changes stays: " + dir + "."; !a.Ask || !a.Undo || a.Question != want {
		t.Fatalf("dirty: %+v", a)
	}
	a = e.answer("close", "wt", "--yes", "--json", "--pid", strconv.Itoa(a.PID))
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); err != nil || !strings.Contains(a.Message, "stays: "+dir) {
		t.Fatalf("worktree: %+v %v", a, err)
	}
}

func TestCloseLinkedAndElsewhere(t *testing.T) {
	e := newCloseEnv(t)
	sock := "cla" + strconv.Itoa(os.Getpid())
	e.start(sock, "far", "TADE_TEST_FAKE_CLAUDE=term", "")
	e.listed("local/far")
	var a closeAnswer
	eventually(t, "linked plan", func() bool {
		out, code := e.code("close", "local/far", "--json")
		return code == 0 && json.Unmarshal([]byte(out), &a) == nil
	})
	if !a.Ask || !strings.Contains(a.Question, "tade did not start it. The copy in the other window ends.") {
		t.Fatalf("linked: %+v", a)
	}
	e.refused("tade did not start it", "close", "local/far", "--yes")
	if a = e.answer("close", "local/far", "--yes", "--pid", strconv.Itoa(a.PID), "--json"); !a.Done {
		t.Fatalf("%+v", a)
	}
	eventually(t, "shell is back", func() bool { return strings.Contains(e.ext(sock, "capture-pane", "-p", "-t", "far"), "back-in-shell") })

	// Elsewhere: an ended one is put away without a question, and comes back only when it runs again
	const sid = "0a1b2c3d-1111-4222-8333-444455556666"
	e.put("-enc/"+sid+".jsonl", ftLine("user", "old talk")+"\n")
	sf := sfx(99999999, sid, "", "interactive", "cli", time.Now())
	writeSessFile(t, e.sess, sf)
	a = e.answer("close", "local/0a1b2c3d", "--json")
	if a.Ask || a.Undo {
		t.Fatalf("ended: %+v", a)
	}
	e.answer("close", "local/0a1b2c3d", "--yes", "--json")
	if out := e.run("elsewhere", "--json"); strings.Contains(out, sid) {
		t.Fatalf("gone: %s", out)
	}
	c := exec.Command(e.claude)
	c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = c.Wait() }()
	t.Cleanup(func() { _ = c.Process.Kill() })
	_ = os.Remove(filepath.Join(e.sess, "99999999.json"))
	sf.Pid = c.Process.Pid
	writeSessFile(t, e.sess, sf)
	if out := e.run("elsewhere", "--json"); !strings.Contains(out, sid) {
		t.Fatalf("runs again: %s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(e.home, "hidden.json")); strings.Contains(string(b), sid) {
		t.Fatalf("entry stays: %s", b)
	}
	a = e.answer("close", "local/0a1b2c3d", "--json")
	if !a.Ask || !strings.Contains(a.Question, "Past conversations") {
		t.Fatalf("live: %+v", a)
	}
}

func TestCloseListRules(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	addClosed(hiddenEnt{SID: "s1", PID: 5})
	_ = saveHidden(append(loadHidden(), hiddenEnt{Closed: true, SID: "old", At: time.Now().Add(-closedKeep - time.Hour).UnixMilli()}))
	if _, ok := loadHidden().closed("", "old"); ok {
		t.Fatal("30 days")
	}
	items := []elseItem{{SessionID: "s1", Place: placeEnded, pid: 9}, {SessionID: "s1", Place: placeWindow, pid: 5},
		{SessionID: "s1", Place: placeWindow, pid: 6}, {SessionID: "s1", Place: placeEnded, rawHost: "mini"}}
	got := dropClosed(items, loadHidden())
	if len(got) != 2 || got[0].pid != 6 || got[1].rawHost != "mini" {
		t.Fatalf("%+v", got)
	}
	if n, _ := unhide("", true); n != 0 {
		t.Fatal("unhide --all must leave closed ones")
	}
	addClosed(hiddenEnt{SID: "s2"})
	if b, _ := os.ReadFile(hiddenPath()); strings.Contains(string(b), `"old"`) {
		t.Fatalf("expired entries are dropped: %s", b)
	}
}

func TestDeleteMovesOnlyThatConversation(t *testing.T) {
	e := newCloseEnv(t)
	const sid, other = "0a1b2c3d-1111-4222-8333-444455556666", "0a1b2c3d-9999-4222-8333-444455556666"
	talk := `{"type":"user","cwd":"/work/app","message":{"content":"修正 the \"login\" page's 中文 bug"}}` + "\n"
	for rel, text := range map[string]string{"-enc/" + sid + ".jsonl": talk, "-enc/" + sid + "/tool/a b.txt": "r",
		"-two words/" + sid + ".jsonl": talk, "-enc/" + other + ".jsonl": talk, "-enc/agent-1.jsonl": "x", "-enc/memory/m.md": "m"} {
		e.put(rel, text)
	}
	before := tree(e.projects)
	// a box of that name is there already: nothing in it is touched
	_ = os.MkdirAll(filepath.Join(e.trash, "Claude conversation 0a1b2c3d", "keep"), 0o700)

	a := e.answer("delete", sid, "--json")
	title := `修正 the "login" page's 中文 bug`
	if !a.Ask || a.PID != 0 || a.Title != title || a.SessionID != sid ||
		a.Question != "Delete the conversation “"+title+"”? The conversation moves to the Trash on "+stopHost("")+"." {
		t.Fatalf("plan: %+v", a)
	}
	if !slices.Equal(tree(e.projects), before) {
		t.Fatal("moved without --yes")
	}
	// changed since the question
	e.put("-enc/"+sid+".jsonl", talk+talk)
	e.refused("changed since the question", "delete", sid, "--yes", "--pid", "0")
	e.refused("changed", "delete", sid, "--yes", "--pid", "7")
	e.answer("delete", sid, "--json")
	a = e.answer("delete", sid, "--yes", "--pid", "0", "--json")
	if !a.Done || a.Undo || a.Message != "Moved “"+title+"” to the Trash on "+stopHost("")+"." {
		t.Fatalf("done: %+v", a)
	}
	if got, want := tree(e.projects), []string{"-enc/" + other + ".jsonl", "-enc/agent-1.jsonl", "-enc/memory/m.md"}; !slices.Equal(got, want) {
		t.Fatalf("left: %q", got)
	}
	box := filepath.Join(e.trash, "Claude conversation 0a1b2c3d 2")
	want := []string{"-enc/" + sid + ".jsonl", "-enc/" + sid + "/tool/a b.txt", "-two words/" + sid + ".jsonl", "Where it was.txt"}
	if got := tree(box); !slices.Equal(got, want) {
		t.Fatalf("box: %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(box, "Where it was.txt")); !strings.Contains(string(b), filepath.Join(e.projects, "-two words", sid+".jsonl")) {
		t.Fatalf("note: %s", b)
	}
	e.refused("not found", "delete", sid)

	// the Trash can not be written: ~/.tade/trash
	_ = os.Rename(e.trash, e.trash+".kept")
	_ = os.WriteFile(e.trash, nil, 0o600)
	a = e.answer("delete", other, "--yes", "--json")
	fb := filepath.Join(e.home, "trash", "Claude conversation 0a1b2c3d")
	if !strings.Contains(a.Message, fb) || !strings.Contains(a.Message, "Trash could not be written") || len(tree(fb)) != 2 {
		t.Fatalf("fallback: %+v", a)
	}
}

func TestDeleteRefuses(t *testing.T) {
	e := newCloseEnv(t)
	sid := func(n int) string { return fmt.Sprintf("%08d-1111-4222-8333-444455556666", n) }
	talk := ftLine("user", "hi") + "\n"
	e.put("-enc/"+sid(1)+".jsonl", ewRelay("Ship it", ewThread)+ewWake("q"))
	e.put("-enc/"+sid(2)+".jsonl", talk)
	e.put("-enc/"+sid(3)+".jsonl", talk)
	outside := filepath.Join(e.dir, "outside")
	_ = os.MkdirAll(outside, 0o700)
	_ = os.WriteFile(filepath.Join(outside, "precious"), []byte("p"), 0o600)
	if err := os.Symlink(outside, filepath.Join(e.projects, "-enc", sid(3))); err != nil {
		t.Fatal(err)
	}
	// open in a process tade can not close (no session file; only its command line says so)
	c := exec.Command(e.claude, "--resume", sid(2))
	c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = c.Wait() }()
	t.Cleanup(func() { _ = c.Process.Kill() })
	before := tree(e.projects)

	e.refused("a Claude project runs this one", "delete", sid(1), "--yes")
	e.refused("can not close", "delete", sid(2), "--yes")
	e.refused("link", "delete", sid(3), "--yes")
	e.refused("not a conversation id", "delete", "../../x", "--yes")
	if !slices.Equal(tree(e.projects), before) || len(tree(outside)) != 1 || len(tree(e.trash)) != 0 {
		t.Fatalf("something moved: %q %q", tree(e.projects), tree(e.trash))
	}
	// the session that runs tade
	e.agent("me", "SAID")
	msid := e.sidOf("me")
	t.Setenv("TADE_HOME", e.home)
	p := e.inProcess("me")
	p.PID = os.Getpid()
	if _, err := planOwn(defaultConfig(), p); err != errCloseSelf {
		t.Fatalf("self: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.projects, "-enc", msid+".jsonl")); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteRunningAgent(t *testing.T) {
	e := newCloseEnv(t)
	e.agent("api", "SAID")
	sid := e.sidOf("api")
	a := e.answer("delete", "api", "--json")
	if !a.Ask || a.PID <= 0 || !strings.Contains(a.Question, "The agent closes and the conversation moves to the Trash on ") {
		t.Fatalf("plan: %+v", a)
	}
	if paneOf(e.env, "api") == "" || len(tree(e.trash)) != 0 {
		t.Fatal("did something without --yes")
	}
	a = e.answer("delete", "api", "--yes", "--pid", strconv.Itoa(a.PID), "--json")
	if !a.Done || paneOf(e.env, "api") != "" || len(tree(e.trash)) != 2 || a.SessionID != sid {
		t.Fatalf("done: %+v %q", a, tree(e.trash))
	}
	// by session id while it runs, as Past conversations asks
	e.agent("web", "SAID")
	sid = e.sidOf("web")
	a = e.answer("delete", sid, "--json")
	if a.Ref != "web" || a.PID <= 0 {
		t.Fatalf("by id: %+v", a)
	}
	if a = e.answer("delete", sid, "--yes", "--pid", strconv.Itoa(a.PID), "--json"); !a.Done || paneOf(e.env, "web") != "" {
		t.Fatalf("by id done: %+v", a)
	}
}

// A process that ignores SIGTERM keeps its files.
func TestDeleteStubbornKeepsFiles(t *testing.T) {
	e := newCloseEnv(t)
	sock := "clb" + strconv.Itoa(os.Getpid())
	e.start(sock, "stubborn", "TADE_TEST_FAKE_CLAUDE=ignore", "")
	for _, v := range e.vars {
		if k, val, _ := strings.Cut(v, "="); k == "TADE_TRASH" || k == "PATH" {
			t.Setenv(k, val)
		}
	}
	p := e.inProcess("local/stubborn")
	var pl *stopPlan
	eventually(t, "agent process found", func() bool {
		var err error
		pl, err = prepareStop(p)
		return err == nil
	})
	t.Cleanup(func() { _ = syscall.Kill(pl.proc.pid, syscall.SIGKILL) }) // our own fake
	const sid = "0a1b2c3d-1111-4222-8333-444455556666"
	e.put("-enc/"+sid+".jsonl", ftLine("user", "hi")+"\n")
	writeSessFile(t, e.sess, sfx(pl.proc.pid, sid, "x:@1.%1", "interactive", "cli", time.Now()))
	oldW, oldP := protWait, protPoll
	protWait, protPoll = 400*time.Millisecond, 50*time.Millisecond
	defer func() { protWait, protPoll = oldW, oldP }()
	d, err := planDelete(defaultConfig(), "local/stubborn", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.run(); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("run: %v", err)
	}
	if !pidAlive(pl.proc.pid) || len(tree(e.projects)) != 1 || len(tree(e.trash)) != 0 {
		t.Fatal("it and its files must be left alone")
	}
}

func TestCloseAndDeleteOverSSH(t *testing.T) {
	e := newCloseEnv(t)
	_ = os.WriteFile(filepath.Join(filepath.Dir(e.bin), "ssh"), []byte(fakeSSHScript), 0o755)
	sock := "clc" + strconv.Itoa(os.Getpid())
	if out := e.run("hosts", "add", "mac-mini"); !strings.Contains(out, "added") {
		t.Fatal(out)
	}
	e.start(sock, "far", "TADE_TEST_FAKE_CLAUDE=term", "")
	e.listed("mac-mini/far")
	var a closeAnswer
	eventually(t, "plan over ssh", func() bool {
		out, code := e.code("close", "mac-mini/far", "--json")
		return code == 0 && json.Unmarshal([]byte(out), &a) == nil
	})
	if a.Host != "mac-mini" || !a.Ask {
		t.Fatalf("%+v", a)
	}

	const sid = "0a1b2c3d-1111-4222-8333-444455556666"
	title := `it's "quoted" 中文 title`
	line, _ := json.Marshal(map[string]any{"type": "user", "cwd": e.work, "message": map[string]any{"content": title}})
	e.put("-sp ace's 中/"+sid+".jsonl", string(line)+"\n")
	e.put("-sp ace's 中/"+sid+"/x y", "r")
	a = e.answer("delete", sid, "--host", "mac-mini", "--json")
	if a.Host != "mac-mini" || a.Title != title {
		t.Fatalf("plan: %+v", a)
	}
	a = e.answer("delete", sid, "--host", "mac-mini", "--yes", "--pid", "0", "--json")
	if a.Message != "Moved “"+title+"” to the Trash on mac-mini." || len(tree(e.projects)) != 0 || len(tree(e.trash)) != 3 {
		t.Fatalf("done: %+v %q %q", a, tree(e.projects), tree(e.trash))
	}
}

// ssh runs the script with the login shell: zsh on macOS.
func TestDeleteScriptShells(t *testing.T) {
	for _, shell := range []string{"sh", "zsh", "bash", "dash"} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("%s not installed", shell)
			continue
		}
		dir := t.TempDir()
		const sid = "0a1b2c3d-1111-4222-8333-444455556666"
		p := filepath.Join(dir, "projects", "-a 'b' 中", sid+".jsonl")
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte("{}\n"), 0o600)
		env := append(os.Environ(), "HOME="+dir, "TADE_HOME="+filepath.Join(dir, "tade"), "TADE_TRASH="+filepath.Join(dir, "Trash"),
			"TADE_CLAUDE_PROJECTS="+filepath.Join(dir, "projects"), "TADE_CLAUDE_SESSIONS="+filepath.Join(dir, "none"))
		run := func(mode string) string {
			c := exec.Command(shell, "-c", pathFix+convScript(sid, mode, ""))
			c.Env = env
			out, err := c.Output() // a missing locale warns on stderr
			if err != nil {
				t.Fatalf("%s %s: %v %s", shell, mode, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		if out := run("look"); !strings.HasPrefix(out, "S|3:") && !strings.Contains(out, ":3,") {
			t.Fatalf("%s look: %q", shell, out)
		}
		if out := run("move"); !strings.HasPrefix(out, "OK|0|") || len(tree(filepath.Join(dir, "Trash"))) != 2 {
			t.Fatalf("%s move: %q", shell, out)
		}
		if out := run("move"); out != "E|none" {
			t.Fatalf("%s again: %q", shell, out)
		}
	}
}

// An agent tade started on a host: close, Undo under the same name, delete.
func TestCloseRemoteOwned(t *testing.T) {
	e := newCloseEnv(t)
	bin := filepath.Dir(e.bin)
	_ = os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeSSHScript), 0o755)
	t.Cleanup(func() { e.ext(remoteSocket, "kill-server") })
	if out := e.run("hosts", "add", "mac-mini"); !strings.Contains(out, "added") {
		t.Fatal(out)
	}
	_ = os.MkdirAll(e.home, 0o700)
	_ = os.WriteFile(filepath.Join(e.home, "config.json"), []byte(`{"agents":{"claude":{"cmd":["claude","SAID"]}}}`), 0o600)
	if out := e.run("new", "claude", "--host", "mac-mini", "--name", "far", "--dir", e.work); !strings.Contains(out, "mac-mini/far") {
		t.Fatal(out)
	}
	e.listed("mac-mini/far")
	sid := e.sidOf("mac-mini/far")
	a := e.answer("close", "mac-mini/far", "--json")
	if a.Ask || !a.Undo || a.Name != "far" || a.Host != "mac-mini" {
		t.Fatalf("plan: %+v", a)
	}
	a = e.answer("close", "mac-mini/far", "--yes", "--json")
	if a.Message != "Closed “far”. It is in Past conversations." || e.ext(remoteSocket, "list-sessions", "-F", "#{session_name}") == "far" {
		t.Fatalf("close: %+v", a)
	}
	if out := e.run("history", "resume", sid, "--host", "mac-mini", "--name", "far"); !strings.Contains(out, "mac-mini/far") {
		t.Fatalf("undo: %s", out)
	}
	e.listed("mac-mini/far")
	e.sidOf("mac-mini/far")
	a = e.answer("delete", "mac-mini/far", "--json")
	a = e.answer("delete", "mac-mini/far", "--yes", "--pid", strconv.Itoa(a.PID), "--json")
	if !a.Done || len(tree(e.projects)) != 0 || len(tree(e.trash)) != 2 {
		t.Fatalf("delete: %+v %q", a, tree(e.trash))
	}
}

// `x` in the terminal sidebar closes an idle agent at once and asks about a working one.
func TestCloseSidebarX(t *testing.T) {
	e := newCloseEnv(t)
	e.agent("idle", "SAID")
	e.agent("busy", "BUSY")
	for _, v := range e.vars {
		switch k, val, _ := strings.Cut(v, "="); k {
		case "TMUX_TMPDIR", "TADE_TMUX_DIR", "TADE_HOME", "TADE_SOCKET", "HOME", "PATH", "TADE_CLAUDE_SESSIONS", "TADE_CLAUDE_PROJECTS", "TADE_TRASH":
			t.Setenv(k, val)
		}
	}
	for name, asks := range map[string]bool{"idle": false, "busy": true} {
		p, ok := findAgent(name)
		if !ok {
			t.Fatal(name)
		}
		s := &Sidebar{cfg: defaultConfig(), w: 40, h: 30, states: map[string]State{}, ctxs: map[string]Ctx{}, tr: newTracker(),
			collapsed: map[string]bool{}, panes: []Pane{p}, curID: p.key(), linkCh: make(chan linkEvent, 1)}
		s.build()
		s.handle("x")
		s.linked(<-s.linkCh)
		if asks {
			if q := strings.Join(s.questionLines(80, 20), " "); !strings.Contains(q, "is working. Close it anyway?") || !strings.Contains(q, "close it?  y/N") {
				t.Fatalf("question: %q", q)
			}
			s.handle("y")
		}
		s.linked(<-s.linkCh)
		if _, there := findAgent(name); there || !strings.Contains(s.msg, "Closed “"+name+"”") {
			t.Fatalf("%s: %q", name, s.msg)
		}
	}
}

// The pane of the agent asked about holds another process by the time of the yes: that one is left alone.
func TestSidebarCloseAnswerAfterRespawn(t *testing.T) {
	e := newCloseEnv(t)
	e.agent("busy", "BUSY")
	for _, v := range e.vars {
		switch k, val, _ := strings.Cut(v, "="); k {
		case "TMUX_TMPDIR", "TADE_TMUX_DIR", "TADE_HOME", "TADE_SOCKET", "HOME", "PATH", "TADE_CLAUDE_SESSIONS", "TADE_CLAUDE_PROJECTS", "TADE_TRASH":
			t.Setenv(k, val)
		}
	}
	p, ok := findAgent("busy")
	if !ok {
		t.Fatal("busy")
	}
	s := &Sidebar{cfg: defaultConfig(), w: 40, h: 30, states: map[string]State{}, ctxs: map[string]Ctx{}, tr: newTracker(),
		collapsed: map[string]bool{}, panes: []Pane{p}, curID: p.key(), linkCh: make(chan linkEvent, 1)}
	s.build()
	s.handle("x")
	s.linked(<-s.linkCh)
	if s.confirm == nil {
		t.Fatalf("no question: %q", s.msg)
	}
	e.tmux("respawn-pane", "-k", "-t", p.ID, "exec sleep 300")
	pid, err := strconv.Atoi(strings.TrimSpace(e.tmux("display-message", "-p", "-t", p.ID, "#{pane_pid}")))
	if err != nil || pid == p.PID {
		t.Fatalf("respawn: %d %v", pid, err)
	}
	s.handle("y")
	s.linked(<-s.linkCh)
	if _, there := findAgent("busy"); !there || syscall.Kill(pid, 0) != nil {
		t.Fatalf("the new process was ended: %q", s.msg)
	}
	if !strings.Contains(s.msg, "changed since the question; nothing changed") {
		t.Fatalf("message: %q", s.msg)
	}
}

func TestCloseConnection(t *testing.T) {
	e := newCloseEnv(t)
	sock := "cld" + strconv.Itoa(os.Getpid())
	e.server(sock, "work", "Fix login", "Add search")
	e.listed("local/work")
	var a closeAnswer
	eventually(t, "server plan", func() bool {
		out, code := e.code("close", "local/work", "--json")
		return code == 0 && json.Unmarshal([]byte(out), &a) == nil
	})
	want := "Disconnect “work” on " + stopHost("") + "? 2 conversations running through it end too: Add search, Fix login. " +
		"Your phone and Claude projects can not start new ones there until `claude remote-control` runs again."
	if !a.Ask || a.Undo || a.Question != want {
		t.Fatalf("plan: %+v", a)
	}
	if a = e.answer("close", "local/work", "--yes", "--pid", strconv.Itoa(a.PID), "--json"); a.Message != "Disconnected “work”." {
		t.Fatalf("%+v", a)
	}
}

// The question names a row as the row does, and speaks of "the agent" only for one tade started.
func TestDeleteQuestionNamesTheRow(t *testing.T) {
	e := newCloseEnv(t)
	trash := " moves to the Trash on " + stopHost("") + "."
	ask := func(name, rest string) string { return "Delete the conversation “" + name + "”? " + rest + trash }
	elsewhere := "It closes where it is open now and"

	e.agent("api", "SAID")
	sid := e.sidOf("api")
	if a := e.answer("delete", "api", "--json"); a.Title != "api" || a.Question != ask("api", "The agent closes and the conversation") {
		t.Fatalf("own: %+v", a)
	}
	// by session id, as Past conversations asks: the title that list shows
	if a := e.answer("delete", sid, "--json"); a.Title != "hello" || a.Question != ask("hello", "The agent closes and the conversation") {
		t.Fatalf("own by id: %+v", a)
	}

	sock := "cld" + strconv.Itoa(os.Getpid())
	e.start(sock, "far", "TADE_TEST_FAKE_CLAUDE=term", "")
	e.listed("local/far")
	var a closeAnswer
	eventually(t, "linked plan", func() bool {
		out, code := e.code("close", "local/far", "--json")
		return code == 0 && json.Unmarshal([]byte(out), &a) == nil
	})
	const linked = "1a1b2c3d-1111-4222-8333-444455556666"
	e.put("-enc/"+linked+".jsonl", ftLine("user", "linked talk")+"\n")
	writeSessFile(t, e.sess, sfx(a.PID, linked, "", "interactive", "cli", time.Now()))
	if a = e.answer("delete", "local/far", "--json"); a.Question != ask("far", elsewhere) {
		t.Fatalf("linked: %+v", a)
	}

	// Elsewhere, with a name of the user's and with one Claude made up (the Mac app's row then shows the title)
	const other = "2a1b2c3d-1111-4222-8333-444455556666"
	e.put("-enc/"+other+".jsonl", ftLine("user", "trip photos")+"\n")
	c := exec.Command(e.claude)
	c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = c.Wait() }()
	t.Cleanup(func() { _ = c.Process.Kill() })
	host, _ := os.Hostname()
	for name, shown := range map[string]string{"Sort photos": "Sort photos", computerSlug(host) + "-red-fox": "trip photos"} {
		sf := sfx(c.Process.Pid, other, "", "interactive", "cli", time.Now())
		sf.Name = name
		writeSessFile(t, e.sess, sf)
		if a = e.answer("delete", "local/2a1b2c3d", "--json"); a.Title != shown || a.Question != ask(shown, elsewhere) {
			t.Fatalf("elsewhere %s: %+v", name, a)
		}
		if a = e.answer("delete", other, "--json"); a.Question != ask("trip photos", elsewhere) {
			t.Fatalf("elsewhere by id: %+v", a)
		}
		a = e.answer("close", "local/2a1b2c3d", "--json")
		if a.Name != shown || a.Ref != "local/2a1b2c3d" || !strings.HasPrefix(a.Question, "Close “"+shown+"” on ") {
			t.Fatalf("elsewhere close %s: %+v", name, a)
		}
	}
	// and the answer after closing names the auto-named row the same way
	sf := sfx(c.Process.Pid, other, "", "interactive", "cli", time.Now())
	sf.Name = computerSlug(host) + "-red-fox"
	writeSessFile(t, e.sess, sf)
	a = e.answer("close", "local/2a1b2c3d", "--yes", "--pid", strconv.Itoa(c.Process.Pid), "--json")
	if a.Message != "Closed “trip photos”. It is in Past conversations." {
		t.Fatalf("elsewhere closed: %+v", a)
	}
	// a row without a name: the folder, then the ref
	if n, r := elseName(elseItem{Ref: "local/x", Cwd: "/a/photos"}), elseName(elseItem{Ref: "local/x"}); n != "photos" || r != "local/x" {
		t.Fatalf("fallbacks: %q %q", n, r)
	}
}
