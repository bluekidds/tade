package main

// AC-RCTERM: `tade follow` and `tade takeover`. Every test uses temp session/project folders.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func ftLine(typ string, content any, extra ...string) string {
	b, _ := json.Marshal(content)
	e := ""
	if len(extra) > 0 {
		e = "," + strings.Join(extra, ",")
	}
	return `{"type":"` + typ + `","message":{"content":` + string(b) + `}` + e + `}`
}

func ftText(s string) []any { return []any{map[string]any{"type": "text", "text": s}} }

func ftTool(name string, input map[string]any) []any {
	return []any{map[string]any{"type": "tool_use", "name": name, "input": input}}
}

func ftRender(width int, lines ...string) string {
	st := &viewState{width: width}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(renderLine([]byte(l), st))
	}
	return b.String()
}

func TestRCTermRenderKinds(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"person", ftLine("user", "hello there"), "❯ hello there\n"},
		{"lines kept", ftLine("user", "one\ntwo"), "❯ one\n  two\n"},
		{"project wake", ftLine("user", "<wake reason=\"mention\">\n <message from=\"human\" id=\"c\">check &lt;this&gt;\nplease</message>\n</wake>"), "❯ check <this>\n  please\n"},
		{"wake without person", ftLine("user", `<wake reason="x"><message from="agent">machine</message></wake>`), ""},
		{"relay cited", ftLine("user", `<relay from="a"><cited author="user">from the card</cited></relay>`), "❯ from the card\n"},
		{"reminder removed", ftLine("user", []any{map[string]any{"type": "text", "text": "<system-reminder id=\"1\">secret</system-reminder id=\"1\">"}, map[string]any{"type": "text", "text": "real"}}), "❯ real\n"},
		{"peer", ftLine("user", "Another Claude session sent a message:\n<cross-session-message from-session=\"s\">\n do it &amp; report\n</cross-session-message>\n\nIMPORTANT: boilerplate", `"isMeta":true`), "↪ from Claude: do it & report\n"},
		{"meta", ftLine("user", "Caveat: hidden", `"isMeta":true`), ""},
		{"command", ftLine("user", "<command-name>/x</command-name>"), ""},
		{"compact summary", ftLine("user", "summary of it all", `"isCompactSummary":true`), ""},
		{"assistant", ftLine("assistant", ftText("done")), "⏺ done\n"},
		{"thinking", ftLine("assistant", []any{map[string]any{"type": "thinking", "thinking": "hmm"}}), ""},
		{"side chain", ftLine("assistant", ftText("sub"), `"isSidechain":true`), ""},
		{"tool", ftLine("assistant", ftTool("Bash", map[string]any{"description": "List", "command": "ls\n-la"})), "⏺ Bash(ls -la)\n"},
		{"tool no args", ftLine("assistant", ftTool("Now", nil)), "⏺ Now\n"},
		{"tool ok", ftLine("user", []any{map[string]any{"type": "tool_result", "content": "OUTPUT"}}), ""},
		{"tool error", ftLine("user", []any{map[string]any{"type": "tool_result", "is_error": true, "content": ftText("<tool_use_error>boom\nbad</tool_use_error>")}}), "  ⎿ boom bad\n"},
		{"post_message", ftLine("assistant", ftTool("mcp__hearthbot__post_message", map[string]any{"text": "All done.\nSee it.", "update_type": "result"})), "⏺ All done.\n  See it.\n"},
		{"request_decision", ftLine("assistant", ftTool("mcp__x__request_decision", map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "Red"}, map[string]any{"label": "Green"}}})), "⏺ Which?\n  • Red\n  • Green\n"},
		{"wrap_up", ftLine("assistant", ftTool("mcp__x__wrap_up", map[string]any{"recap": "Finished", "ask": "More?", "actions": []any{map[string]any{"label": "Yes"}, map[string]any{"label": "No"}}})), "⏺ Finished\n  More?\n  • Yes\n  • No\n"},
		{"unknown type", `{"type":"file-history-snapshot"}`, ""},
		{"malformed", `{"type":"user","message":{"con`, ""},
		{"not an object", `[1,2]`, ""},
		{"odd content", `{"type":"user","message":{"content":17}}`, ""},
	}
	for _, c := range cases {
		if got := ftRender(80, c.in); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	got := ftRender(80, ftLine("user", "a"), ftLine("assistant", ftTool("Read", map[string]any{"file_path": "/x"})),
		ftLine("user", []any{map[string]any{"type": "tool_result", "is_error": true, "content": "no"}}), ftLine("assistant", ftText("b")))
	if want := "❯ a\n\n⏺ Read(/x)\n  ⎿ no\n\n⏺ b\n"; got != want {
		t.Errorf("spacing: %q", got)
	}
}

func TestRCTermWrapAndStrip(t *testing.T) {
	got := ftRender(20, ftLine("assistant", ftText("alpha beta gamma delta epsilon")))
	if want := "⏺ alpha beta gamma\n  delta epsilon\n"; got != want {
		t.Errorf("words: %q", got)
	}
	got = ftRender(20, ftLine("user", strings.Repeat("中", 20)))
	if want := "❯ " + strings.Repeat("中", 9) + "\n  " + strings.Repeat("中", 9) + "\n  中中\n"; got != want {
		t.Errorf("cjk: %q", got)
	}
	got = ftRender(30, ftLine("user", strings.Repeat("x", 100)+" 中文 end"), ftLine("assistant", ftTool("Bash", map[string]any{"command": strings.Repeat("長", 50)})))
	for _, l := range strings.Split(got, "\n") {
		if cellWidth(l) > 30 {
			t.Errorf("too wide (%d): %q", cellWidth(l), l)
		}
	}
	if strings.Count(got, "x") != 100 || !strings.Contains(got, "…") {
		t.Errorf("content: %q", got)
	}
	evil := "a\x1b[31mred\x1b[0m \x1b]0;title\x07b\x1b]8;;http://x\x1b\\c\x1bPq\x1b\\d\x9b2J\re\x00\x07\x1bc"
	for _, l := range []string{ftLine("user", evil), ftLine("assistant", ftText(evil)), ftLine("assistant", ftTool(evil, map[string]any{"command": evil})),
		ftLine("user", []any{map[string]any{"type": "tool_result", "is_error": true, "content": evil}}),
		ftLine("assistant", ftTool("mcp__a__post_message", map[string]any{"text": evil}))} {
		out := ftRender(80, l)
		for _, r := range out {
			if r != '\n' && (r < 0x20 || r >= 0x7f && r < 0xa0) {
				t.Fatalf("control %U left in %q", r, out)
			}
		}
		if strings.Contains(out, "[31m") || strings.Contains(out, "title") || !strings.Contains(out, "red") {
			t.Errorf("escapes: %q", out)
		}
	}
}

func TestRCTermLineSplitter(t *testing.T) {
	var got []string
	ls := &lineSplitter{emit: func(l []byte) { got = append(got, string(l)) }}
	ls.reset(true)
	_, _ = ls.Write([]byte("cut off\nfir"))
	_, _ = ls.Write([]byte("st\n"))
	big := bytes.Repeat([]byte("p"), 1<<20)
	for i := 0; i < 6; i++ {
		_, _ = ls.Write(big)
		if len(ls.buf) > followLineMax {
			t.Fatalf("buffer grew to %d", len(ls.buf))
		}
	}
	_, _ = ls.Write([]byte("\nafter\npartial"))
	if !reflect.DeepEqual(got, []string{"first", "after"}) {
		t.Fatalf("lines: %d %.80q", len(got), got)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func ftProject(t *testing.T, content string) (root, path string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", root)
	_ = os.MkdirAll(filepath.Join(root, "-enc"), 0o755)
	path = filepath.Join(root, "-enc", sidA+".jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func ftAppend(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	_, _ = f.WriteString(s)
}

// ftFollow runs a follower until the test ends.
func ftFollow(t *testing.T, host string) (*syncBuf, func()) {
	t.Helper()
	out, stop, done := &syncBuf{}, make(chan struct{}), make(chan error, 1)
	fw := &follower{out: out, width: func() int { return 80 }, stop: stop}
	go func() { done <- fw.run(host, sidA) }()
	var once sync.Once
	end := func() {
		once.Do(func() {
			close(stop)
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("follow: %v", err)
				}
			case <-time.After(6 * time.Second):
				t.Error("follow did not end")
			}
		})
	}
	t.Cleanup(end)
	return out, end
}

func TestRCTermFollowLocal(t *testing.T) {
	old := followPoll
	followPoll = 20 * time.Millisecond
	t.Cleanup(func() { followPoll = old })
	// more than the window: the start is left out and the cut line is dropped
	var b strings.Builder
	b.WriteString(ftLine("user", "VERY-FIRST") + "\n")
	for i := 0; i < 1200; i++ {
		b.WriteString(ftLine("assistant", ftText(fmt.Sprintf("n%03d %s", i, strings.Repeat("y", 1000)))) + "\n")
	}
	_, path := ftProject(t, b.String())
	out, _ := ftFollow(t, "")
	eventually(t, "tail shown", func() bool { return strings.Contains(out.String(), "n1199") })
	if s := out.String(); strings.Contains(s, "VERY-FIRST") || strings.Contains(s, "n000") || !strings.HasPrefix(s, "⏺ n") {
		t.Errorf("window: %.200q", s)
	}
	l := ftLine("user", "appended later")
	ftAppend(t, path, l[:20])
	time.Sleep(80 * time.Millisecond)
	ftAppend(t, path, l[20:]+"\n")
	eventually(t, "appended", func() bool { return strings.Contains(out.String(), "❯ appended later") })
	// shortened: go on from the new end
	if err := os.WriteFile(path, []byte(ftLine("user", "old after rewrite")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	ftAppend(t, path, ftLine("user", "after truncation")+"\n")
	eventually(t, "after truncation", func() bool { return strings.Contains(out.String(), "after truncation") })
	// replaced
	tmp := path + ".new"
	_ = os.WriteFile(tmp, []byte(ftLine("user", "replacement history")+"\n"), 0o600)
	_ = os.Rename(tmp, path)
	time.Sleep(150 * time.Millisecond)
	ftAppend(t, path, ftLine("user", "after replace")+"\n")
	eventually(t, "after replace", func() bool { return strings.Contains(out.String(), "after replace") })
	if s := out.String(); strings.Contains(s, "old after rewrite") || strings.Contains(s, "replacement history") || strings.Count(s, "appended later") != 1 {
		t.Errorf("history repeated: %q", s[len(s)-300:])
	}
}

// ftGroupGone: nothing of the process group the script ran in is left.
func ftGroupGone(c *exec.Cmd) bool { return syscall.Kill(-c.Process.Pid, 0) == syscall.ESRCH }

// The remote script for real, under sh and (when present) zsh, through the follower that reads it over ssh.
func TestRCTermFollowRemoteScript(t *testing.T) {
	for _, shell := range []string{"sh", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skip(shell + " not installed")
			}
			root, path := ftProject(t, ftLine("user", "from the host")+"\n")
			var child *exec.Cmd
			old := followSSH
			followSSH = func(_, script string) *exec.Cmd {
				child = exec.Command(shell, "-c", pathFix+script)
				child.Env = append(os.Environ(), "TADE_CLAUDE_PROJECTS="+root)
				child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				return child
			}
			t.Cleanup(func() { followSSH = old })
			out, end := ftFollow(t, "mini")
			eventually(t, "first", func() bool { return strings.Contains(out.String(), "❯ from the host") })
			ftAppend(t, path, ftLine("assistant", ftText("appended on the host"))+"\n")
			eventually(t, "appended", func() bool { return strings.Contains(out.String(), "appended on the host") })
			_ = os.WriteFile(path, []byte(ftLine("user", "rewritten")+"\n"), 0o600)
			time.Sleep(2500 * time.Millisecond)
			ftAppend(t, path, ftLine("user", "after truncation")+"\n")
			eventually(t, "after truncation", func() bool { return strings.Contains(out.String(), "after truncation") })
			if s := out.String(); strings.Contains(s, "rewritten") || strings.Count(s, "from the host") != 1 {
				t.Errorf("history repeated: %q", s)
			}
			end() // closes the script's stdin
			if child.ProcessState == nil || !child.ProcessState.Success() {
				t.Errorf("script did not end by itself: %v", child.ProcessState)
			}
			eventually(t, "nothing left behind", func() bool { return ftGroupGone(child) })
		})
	}
}

// Stdin closing at once (the viewer killed during start-up) leaves nothing behind either.
func TestRCTermRemoteScriptEOF(t *testing.T) {
	root, _ := ftProject(t, "{}\n")
	c := exec.Command("sh", "-c", pathFix+remoteFollowScript(sidA))
	c.Env = append(os.Environ(), "TADE_CLAUDE_PROJECTS="+root)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, _ := c.StdinPipe()
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = c.Process.Kill()
		t.Fatal("script still running after end of file")
	}
	eventually(t, "nothing left behind", func() bool { return ftGroupGone(c) })
}

func TestRCTermFollowRefusals(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_CLAUDE_SESSIONS", t.TempDir())
	root := t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", root)
	fw := &follower{out: io.Discard, width: func() int { return 80 }, stop: make(chan struct{})}
	for _, bad := range []string{"", "x", "*", "a'; rm -rf /; '", sidA + ";x", "../" + sidA} {
		if err := fw.run("mini", bad); err == nil || !strings.Contains(err.Error(), "bad session id") {
			t.Errorf("%q: %v", bad, err)
		}
		if got := cmdFollow(parse([]string{"--", bad})); got != 1 {
			t.Errorf("follow %q: exit %d", bad, got)
		}
	}
	if err := fw.run("", sidA); err != errNoTranscript {
		t.Errorf("missing: %v", err)
	}
	old := followSSH
	followSSH = func(_, script string) *exec.Cmd {
		c := exec.Command("sh", "-c", pathFix+script)
		c.Env = append(os.Environ(), "TADE_CLAUDE_PROJECTS="+root)
		return c
	}
	defer func() { followSSH = old }()
	if err := fw.run("mini", sidA); err != errNoTranscript {
		t.Errorf("missing on host: %v", err)
	}
}

// ---- takeover ---------------------------------------------------------------------------------------

const ftBridge = "session_0123456789abcdef"

// ftOriginal starts a fake claude (exits on SIGTERM) and returns its session file as a project session.
func ftOriginal(t *testing.T, work string, args ...string) sessFile {
	t.Helper()
	c := exec.Command(fakeClaudeBin(t, t.TempDir()), args...)
	c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go c.Wait()
	t.Cleanup(func() { _ = c.Process.Signal(syscall.SIGTERM) })
	time.Sleep(300 * time.Millisecond)
	sf := sfx(c.Process.Pid, sidA, "", "interactive", "sdk-cli", time.Now())
	sf.Cwd, sf.Name, sf.BridgeSessionID = work, "fake-remote", ftBridge
	return sf
}

func ftTakeoverEnv(t *testing.T) (sess, work string) {
	t.Helper()
	sess, work = t.TempDir(), t.TempDir()
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_CLAUDE_SESSIONS", sess)
	t.Setenv("TADE_TMUX_DIR", t.TempDir())
	ftProject(t, ftLine("user", "hi")+"\n") // a person's own conversation, no Claude project
	bin := t.TempDir()
	fakeClaudeBin(t, bin)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return sess, work
}

func TestRCTermTakeoverConfirm(t *testing.T) {
	sess, work := ftTakeoverEnv(t)
	sf := ftOriginal(t, work)
	writeSessFile(t, sess, sf)
	run := func() string {
		var sb strings.Builder
		res, err := runTakeover(Config{}, "local/0a1b2c3d", "", false, &sb)
		if err != nil || res.Code != 2 {
			t.Fatalf("%+v %v", res, err)
		}
		return sb.String()
	}
	got := run()
	for _, w := range []string{"the background copy stops", "Messages from the Claude project", "very likely no longer arrive, although they look sent", "permission flags are not carried over", "default on that machine, which may ask less or more than before", "--yes"} {
		if !strings.Contains(got, w) {
			t.Errorf("text lacks %q: %s", w, got)
		}
	}
	if strings.Contains(got, "interrupted") || strings.Contains(got, "tmux") {
		t.Errorf("idle text: %s", got)
	}
	for _, status := range []string{"busy", "shell"} {
		sf.Status = status
		writeSessFile(t, sess, sf)
		if got := run(); !strings.Contains(got, "background jobs included, is interrupted") {
			t.Errorf("%s: %s", status, got)
		}
	}
	if !pidAlive(sf.Pid) {
		t.Fatal("stopped without --yes")
	}
	// protect still refuses the same session
	if _, err := runProtect(Config{}, strconv.Itoa(sf.Pid), "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "sdk-cli") {
		t.Errorf("protect: %v", err)
	}
	// no transcript: refused
	t.Setenv("TADE_CLAUDE_PROJECTS", t.TempDir())
	if _, err := runTakeover(Config{}, "local/0a1b2c3d", "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "has no messages") {
		t.Errorf("no transcript: %v", err)
	}
	// a loose session not started from Claude is not a row of `tade rc`
	sf.Entrypoint, sf.BridgeSessionID = "cli", ""
	writeSessFile(t, sess, sf)
	if _, err := runTakeover(Config{}, "local/0a1b2c3d", "", true, io.Discard); err == nil || !strings.Contains(err.Error(), "started from Claude") {
		t.Errorf("loose: %v", err)
	}
	if !pidAlive(sf.Pid) {
		t.Fatal("a refused takeover stopped the process")
	}
}

func TestRCTermTakeoverRespawn(t *testing.T) {
	sess, work := ftTakeoverEnv(t)
	sf := ftOriginal(t, work)
	writeSessFile(t, sess, sf)
	old := takeoverSettle
	takeoverSettle = time.Second
	defer func() { takeoverSettle = old }()
	go func() { // Claude starts the conversation again
		for i := 0; i < 200 && pidAlive(sf.Pid); i++ {
			time.Sleep(20 * time.Millisecond)
		}
		again := sfx(os.Getpid(), sidA, "", "interactive", "sdk-cli", time.Now())
		b, _ := json.Marshal(again)
		_ = os.WriteFile(filepath.Join(sess, strconv.Itoa(again.Pid)+".json"), b, 0o600)
	}()
	res, err := runTakeover(Config{}, "local/0a1b2c3d", "", true, io.Discard)
	if err == nil || res.Code != 1 || res.Name != "" || !strings.Contains(err.Error(), "started it again") || !strings.Contains(err.Error(), "nothing started") {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestRCTermRemoteControlOnce(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "--remote-control",
		"--remote-control":             "--remote-control",
		"--model m --remote-control=a": "--model m --remote-control=a",
		"--remote-control A":           "--remote-control A",
		"--model m":                    "--model m --remote-control",
	} {
		if got := strings.Join(withRemoteControl(strings.Fields(in)), " "); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestRCTermTakeoverEndToEnd(t *testing.T) {
	e := setup(t)
	root := t.TempDir()
	sess, work, projs := filepath.Join(root, "sessions"), filepath.Join(root, "work"), filepath.Join(root, "projects")
	for _, d := range []string{sess, work, filepath.Join(projs, "-enc"), filepath.Join(root, "sock")} {
		_ = os.MkdirAll(d, 0o755)
	}
	argvOut := filepath.Join(root, "argv.txt")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(argvOut) + "\n" +
		`printf '{"pid":%d,"sessionId":"` + sidA + `","kind":"interactive","entrypoint":"cli","status":"idle"}' $$ > ` + shellQuote(sess) + `/$$.json` +
		"\nexec sleep 300\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.bin), "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(projs, "-enc", sidA+".jsonl"), []byte(ftLine("user", "hi")+"\n"), 0o600)
	e.vars = append(e.vars, "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+projs, "TADE_TMUX_DIR="+filepath.Join(root, "sock"))
	e.boot()
	time.Sleep(400 * time.Millisecond)
	_ = os.Remove(argvOut)
	sf := ftOriginal(t, work, "--model", "X", "--remote-control", "--dangerously-skip-permissions")
	writeSessFile(t, sess, sf)

	if out, code := e.code("takeover", "local/0a1b2c3d"); code != 2 || !pidAlive(sf.Pid) {
		t.Fatalf("without --yes: code=%d %s", code, out)
	}
	out, code := e.code("takeover", "--yes", "local/0a1b2c3d")
	if code != 0 || strings.TrimSpace(out) != "fake-remote" {
		t.Fatalf("takeover --yes: code=%d %q", code, out)
	}
	if pidAlive(sf.Pid) {
		t.Fatal("original still alive")
	}
	eventually(t, "argv", func() bool { b, _ := os.ReadFile(argvOut); return strings.Contains(string(b), "--resume") })
	b, _ := os.ReadFile(argvOut)
	if got := strings.Fields(string(b)); !reflect.DeepEqual(got, []string{"--resume", sidA, "--model", "X", "--remote-control"}) {
		t.Fatalf("argv = %v", got)
	}
	if paneOf(e, "fake-remote") == "" {
		t.Fatal("no tade agent named fake-remote")
	}
}

func TestRCTermRemoteTotals(t *testing.T) {
	got := withRemoteTotals(deckTotals{Agents: 1, Idle: 1}, []remoteRow{{Status: "busy"}, {Status: "waiting"}, {Status: "idle"}})
	if got.Agents != 1 || got.Working != 1 || got.Waiting != 1 || got.Idle != 1 {
		t.Errorf("%+v", got)
	}
}

// ---- state words ------------------------------------------------------------------------------------

// Lines shaped like Claude Code's own (fabricated content). Written by hand: key order and "<" as it writes them.
func stAsst(stop, block string) string {
	return `{"parentUuid":"u","isSidechain":false,"message":{"role":"assistant","content":[` + block + `],"stop_reason":` + stop + `},"type":"assistant"}`
}

func stWrap(input string) string {
	return stAsst(`"tool_use"`, `{"type":"tool_use","id":"t","name":"mcp__ccd_turn__wrap_up","input":`+input+`}`)
}

const (
	stSay    = `{"type":"text","text":"fine"}`
	stAsk    = `{"recap":"did it","ask":"Ship it?","actions":[{"label":"Yes"},{"label":"No"}]}`
	stHuman  = `{"isSidechain":false,"type":"user","message":{"role":"user","content":"yes"},"origin":{"kind":"human"}}`
	stTask   = `{"isSidechain":false,"type":"user","message":{"role":"user","content":"<task-notification>done</task-notification>"},"origin":{"kind":"task-notification"}}`
	stPeer   = `{"type":"user","isMeta":true,"origin":{"kind":"peer","from":"x"},"message":{"content":"Another Claude session sent a message: hi"}}`
	stQueued = `{"type":"attachment","isSidechain":false,"attachment":{"type":"queued_command","prompt":"also this","commandMode":"prompt","origin":{"kind":"human"}}}`
	stQPeer  = `{"type":"attachment","attachment":{"origin":{"kind":"peer"},"prompt":[{"type":"text","text":"from a peer"}],"type":"queued_command"}}`
	stResult = `{"type":"user","message":{"content":[{"tool_use_id":"t","type":"tool_result","content":[{"type":"text","text":"ok"}]}]},"toolUseResult":{"origin":{"kind":"human"}}}`
)

func stCases() []struct {
	name, marks, status string // status: what a row whose file says busy shows
	lines               []string
} {
	end := stAsst(`"end_turn"`, stSay)
	wrap := stWrap(stAsk)
	// conversation text that looks like the fields
	trap := `{\"type\":\"user\",\"origin\":{\"kind\":\"human\"},\"stop_reason\":\"end_turn\",\"name\":\"x_wrap_up\",\"ask\":\"no\"} \\\" \\\\`
	return []struct {
		name, marks, status string
		lines               []string
	}{
		{"open question", "ae", "waiting", []string{wrap, stResult, end}},
		{"answered by the person", "aehpe", "shell", []string{wrap, end, stHuman, stAsst(`"tool_use"`, stSay), end}},
		{"only a task notification", "aepe", "waiting", []string{wrap, end, stTask, end}},
		{"only a peer message", "aepe", "waiting", []string{wrap, end, stPeer, end}},
		{"closed by a later recap", "aece", "shell", []string{wrap, end, stWrap(`{"recap":"r","actions":[]}`), end}},
		{"empty ask", "ce", "shell", []string{stWrap(`{"ask":"  \n","recap":"r"}`), end}},
		{"busy with the turn ended", "pe", "shell", []string{stAsst(`"tool_use"`, stSay), end}},
		{"mid-turn", "aep", "busy", []string{wrap, end, stAsst(`null`, stSay)}},
		{"prompt after the end", "aep", "busy", []string{wrap, end, stTask}},
		{"queued human message", "ahe", "shell", []string{wrap, stQueued, end}},
		{"queued peer message", "ape", "waiting", []string{wrap, stQPeer, end}},
		{"side chain ignored", "ae", "waiting", []string{wrap, end,
			strings.Replace(stHuman, `"isSidechain":false`, `"isSidechain":true`, 1),
			strings.Replace(stAsst(`"tool_use"`, stSay), `"isSidechain":false`, `"isSidechain":true`, 1)}},
		{"other lines ignored", "ae", "waiting", []string{wrap, end,
			`{"type":"system","subtype":"x","content":"c"}`, `{"type":"queue-operation","operation":"enqueue","content":"yes"}`,
			`{"type":"last-prompt","lastPrompt":"yes"}`, `{"type":"mode","mode":"default"}`,
			`{"type":"user","isCompactSummary":true,"message":{"content":"summary"}}`, `{"type":"user","isMeta":true,"message":{"content":"meta"}}`,
			`{"type":"attachment","attachment":{"type":"file","content":{"type":"user"}}}`, stResult, `not json`, `{"type":"user","mess`}},
		{"older version, no origin", "aehe", "shell", []string{wrap, end, `{"type":"user","message":{"content":[{"type":"text","text":"sure"}]}}`, end}},
		{"text is not structure", "he", "shell", []string{
			`{"type":"user","message":{"content":"` + trap + `"}}`, stAsst(`"end_turn"`, `{"type":"text","text":"`+trap+`"}`)}},
		{"nested keys in a tool input", "pp", "busy", []string{
			stAsst(`"tool_use"`, `{"type":"tool_use","name":"Write","input":{"type":"user","origin":{"kind":"human"},"stop_reason":"end_turn","ask":"q","name":"wrap_up"}}`),
			stAsst(`"tool_use"`, `{"input":{"content":[{"type":"tool_use","name":"a_wrap_up","input":{"ask":"q"}}]},"name":"Write","type":"tool_use"}`)}},
		{"nothing relevant", "", "busy", []string{`{"type":"mode"}`}},
	}
}

// Both readers, the same transcripts: the Go one and the host script run for real by sh (and zsh).
func TestRCTermStateReaders(t *testing.T) {
	type tc struct {
		name, content, marks, status string
	}
	var cases []tc
	for _, c := range stCases() {
		cases = append(cases, tc{c.name, strings.Join(c.lines, "\n") + "\n", c.marks, c.status})
	}
	// cut first line: the question is before the window; the line straddling its start is dropped
	pad := stAsst(`"end_turn"`, `{"type":"text","text":"`+strings.Repeat("中", 1000)+`"}`) + "\n"
	long := stWrap(stAsk) + "\n" + strings.Repeat(pad, 400)
	cases = append(cases, tc{"cut first line", long, "", "shell"})
	exact := stWrap(stAsk) + "\n"
	exact += strings.Repeat("x", followWindow-1) + "\n" // the window starts right after a newline
	cases = append(cases, tc{"window starts at a line", exact, "", "busy"})

	for _, c := range cases {
		root, _ := ftProject(t, c.content)
		sess := t.TempDir()
		t.Setenv("TADE_CLAUDE_SESSIONS", sess)
		sf := sfx(os.Getpid(), sidA, "", "interactive", "claude-desktop", time.Now())
		sf.Status, sf.BridgeSessionID = "busy", ftBridge
		writeSessFile(t, sess, sf)
		local := transcriptMarks(sidA)
		if c.name == "cut first line" {
			if local == "" || strings.Trim(local, "e") != "" {
				t.Errorf("%s: %q", c.name, local)
			}
			c.marks = local
		}
		if local != c.marks {
			t.Errorf("%s: go %q want %q", c.name, local, c.marks)
		}
		rows := buildRemote("", []sessEntry{{sf, true}})
		applyState(rows, map[string]string{sidA: local})
		if len(rows) != 1 || rows[0].Status != c.status || (c.status == "waiting") != (rows[0].WaitingFor == yourAnswer) || rows[0].FileStatus != "busy" {
			t.Errorf("%s: rows %+v", c.name, rows)
		}
		for _, shell := range []string{"sh", "zsh"} {
			if _, err := exec.LookPath(shell); err != nil {
				continue
			}
			cmd := exec.Command(shell, "-c", pathFix+remoteFeedScript)
			cmd.Env = append(cleanTmuxEnv(), "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+root, "TADE_TMUX_DIR="+t.TempDir())
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s %s: %v", c.name, shell, err)
			}
			if got := parseRemoteMarks(string(out))[sidA]; got != c.marks {
				t.Errorf("%s: %s %q want %q", c.name, shell, got, c.marks)
			}
			// only letters leave the host
			for _, l := range strings.Split(string(out), "\n") {
				if s, ok := strings.CutPrefix(l, rcStateMark); ok {
					if _, m, _ := strings.Cut(s, "|"); strings.Trim(m, "hpeac") != "" {
						t.Errorf("%s: %s sent %q", c.name, shell, l)
					}
				} else if strings.Contains(l, "Ship it") {
					t.Errorf("%s: text left the host: %q", c.name, l)
				}
			}
		}
	}
}

func TestRCTermStateRows(t *testing.T) {
	rows := []remoteRow{{SessionID: "a", Status: "idle"}, {SessionID: "b", Status: "shell"}, {SessionID: "c", Status: "waiting", WaitingFor: "permission prompt"},
		{SessionID: "d", Status: "idle"}, {SessionID: "e", Status: "busy"}}
	applyState(rows, map[string]string{"a": "ae", "b": "ae", "c": "ae", "d": "e"})
	var got []string
	for _, r := range rows {
		got = append(got, r.Status+":"+r.WaitingFor)
	}
	if want := "waiting:your answer waiting:your answer waiting:permission prompt idle: busy:"; strings.Join(got, " ") != want {
		t.Errorf("%q", got)
	}
}

// Big bookkeeping lines must not push a short conversation out of the window, here or on a host.
func TestRCTermAttachmentHeavy(t *testing.T) {
	old := followPoll
	followPoll = 20 * time.Millisecond
	t.Cleanup(func() { followPoll = old })
	att := `{"type":"attachment","attachment":{"type":"prompt_snapshot","text":"` + strings.Repeat("s", 200<<10) + `"}}` + "\n"
	heavy := strings.Repeat(att, 3)
	talk := ftLine("user", "FIRST-WORDS") + "\n" + stWrap(stAsk) + "\n" + stAsst(`"end_turn"`, stSay) + "\n"
	for name, content := range map[string]string{"preceded": heavy + talk, "followed": talk + heavy} {
		root, _ := ftProject(t, content)
		sess := t.TempDir()
		t.Setenv("TADE_CLAUDE_SESSIONS", sess)
		sf := sfx(os.Getpid(), sidA, "", "interactive", "claude-desktop", time.Now())
		sf.Status, sf.BridgeSessionID = "busy", ftBridge
		writeSessFile(t, sess, sf)
		if m := transcriptMarks(sidA); m != "hae" {
			t.Errorf("%s: go %q", name, m)
		}
		oldSSH := followSSH
		followSSH = func(_, script string) *exec.Cmd {
			c := exec.Command("sh", "-c", pathFix+script)
			c.Env = append(os.Environ(), "TADE_CLAUDE_PROJECTS="+root)
			return c
		}
		for _, host := range []string{"", "mini"} {
			out, end := ftFollow(t, host)
			eventually(t, name+" "+host, func() bool { return strings.Contains(out.String(), "❯ FIRST-WORDS") })
			end()
		}
		followSSH = oldSSH
		cmd := exec.Command("sh", "-c", pathFix+remoteFeedScript)
		cmd.Env = append(cleanTmuxEnv(), "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+root, "TADE_TMUX_DIR="+t.TempDir())
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := parseRemoteMarks(string(out))[sidA]; got != "hae" {
			t.Errorf("%s: host %q", name, got)
		}
	}
}

// The corrected word reaches the feed, this Mac and a host, and the parent pane rule.
func TestRCTermStateFeed(t *testing.T) {
	js := rcMacFile(os.Getpid())
	lf := rcFeedLocal(t, js, stWrap(stAsk)+"\n"+stAsst(`"end_turn"`, stSay)+"\n")
	if rows := lf.remoteSnapshot(); len(rows) != 1 || rows[0].Status != "waiting" || rows[0].WaitingFor != yourAnswer {
		t.Fatalf("local: %+v", rows)
	}
	old := rcRunOn
	defer func() { rcRunOn = old }()
	calls := 0
	file := strings.Replace(rcMiniFiles()[0], `"status":"idle"`, `"status":"busy"`, 1)
	sid := parseLooseOutput(rcAlive([]string{file}))[0].sf.SessionID
	rcRunOn = func(string, string) (string, error) {
		calls++
		return rcAlive([]string{file}) + rcStateMark + sid + "|pe\n", nil
	}
	lf = &looseFeed{}
	if err := lf.fetch("mini", time.Now()); err != nil {
		t.Fatal(err)
	}
	rows := lf.remoteSnapshot()
	if calls != 1 || len(rows) != 1 || rows[0].Status != "shell" || rows[0].pane == "" || len(busyParents(rows)) != 0 {
		t.Errorf("host: calls %d rows %+v", calls, rows)
	}
}

// ---- queued messages, follow by id, desktop wording --------------------------------------------------

func TestRCTermRenderQueued(t *testing.T) {
	user := func(s string) string { return ftLine("user", s, `"origin":{"kind":"human"}`) }
	for _, c := range []struct {
		name, want string
		lines      []string
	}{
		{"person", "❯ also this\n", []string{stQueued}},
		{"peer", "↪ from Claude: from a peer\n", []string{stQPeer}},
		{"task notification hidden", "", []string{strings.Replace(stQueued, `"human"`, `"task-notification"`, 1)}},
		{"then as a user line", "❯ also this\n", []string{stQueued, user("also this")}},
		{"after the user line", "❯ also this\n", []string{user("also this"), stQueued}},
		{"said twice stays twice", "❯ ok\n\n❯ ok\n", []string{user("ok"), user("ok")}},
	} {
		if got := ftRender(80, c.lines...); got != c.want {
			t.Errorf("%s: %q want %q", c.name, got, c.want)
		}
	}
}

// `tade follow <session id> --host local` needs no list entry.
func TestRCTermFollowByID(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_CLAUDE_SESSIONS", t.TempDir()) // the session is not listed
	root, _ := ftProject(t, ftLine("user", "ended conversation")+"\n")
	bin := filepath.Join(t.TempDir(), "tade")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	out := &syncBuf{}
	c := exec.Command(bin, "follow", sidA, "--host", "local")
	c.Env = append(os.Environ(), "TADE_CLAUDE_PROJECTS="+root)
	c.Stdout, c.Stderr = out, out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Process.Signal(syscall.SIGTERM); _ = c.Wait() }()
	eventually(t, "shown", func() bool { return strings.Contains(out.String(), "❯ ended conversation") })
}

func TestRCTermTakeoverDesktop(t *testing.T) {
	sess, work := ftTakeoverEnv(t)
	sf := ftOriginal(t, work)
	const word = "desktop app may start its own copy again when it gets a new message"
	for _, ep := range []string{"sdk-cli", "claude-desktop"} {
		sf.Entrypoint = ep
		writeSessFile(t, sess, sf)
		var sb strings.Builder
		if res, err := runTakeover(Config{}, "local/0a1b2c3d", "", false, &sb); err != nil || res.Code != 2 {
			t.Fatalf("%+v %v", res, err)
		}
		if got := strings.Contains(sb.String(), word); got != (ep == "claude-desktop") {
			t.Errorf("%s: %s", ep, sb.String())
		}
	}
	rows := buildRemote("", []sessEntry{{sf, true}})
	if b, _ := json.Marshal(rows); !strings.Contains(string(b), `"entrypoint":"claude-desktop"`) || !strings.Contains(string(b), `"session_id":"`+sidA) {
		t.Errorf("json: %s", b)
	}
}

func TestRCTermSwiftSources(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile("mac/Sources/Tade/" + f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	engine, chat := read("Engine.swift"), read("RemoteChat.swift")
	for _, w := range []string{`sessionID = "session_id"`, "forKey: .entrypoint", `fileStatus = "file_status"`} {
		if !strings.Contains(engine, w) {
			t.Errorf("Engine.swift lacks %q", w)
		}
	}
	for _, w := range []string{`["follow", session.sessionID, "--host", host]`, `"local"`, `["takeover", "--yes", r.ref]`,
		`r.entrypoint == "claude-desktop"`, "desktop app may start its own copy again",
		"It starts in the default permission mode of that machine."} {
		if !strings.Contains(chat, w) {
			t.Errorf("RemoteChat.swift lacks %q", w)
		}
	}
}

// Package init must not compile regexes (AC29: every sidebar process pays for them): package-level
// variables use lazyRe.
func TestNoPackageLevelMustCompile(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v %v", files, err)
	}
	// "var x = regexp.MustCompile(" or "x = regexp.MustCompile(" inside a var ( ... ) block
	re := regexp.MustCompile(`(?m)^(?:var\s+|\t)\w+(?:\s+\S+)?\s*= regexp\.MustCompile\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAll(b, -1) {
			t.Errorf("%s: package-level %q: use lazyRe", f, m)
		}
	}
}
