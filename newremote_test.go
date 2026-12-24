package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const idleClaude = `● Done. I updated the parser.

  Do you want to keep going with the refactor next?

╭──────────────────────────────────────────────────────────────╮
│ ❯                                                            │
╰──────────────────────────────────────────────────────────────╯
  Context 23% $1.42 · Weekly 41%
  ⏵⏵ auto mode on (shift+tab to cycle)`

const permClaude = `● Bash(rm -rf build)

╭──────────────────────────────────────────────────────────────╮
│ Bash command                                                 │
│   rm -rf build                                               │
│ Do you want to proceed?                                      │
│ ❯ 1. Yes                                                     │
│   2. Yes, and don't ask again for rm commands                │
│   3. No, and tell Claude what to do differently (esc)        │
╰──────────────────────────────────────────────────────────────╯
  Context 23% $1.42 · Weekly 41%`

func TestClaudeIdleNotWaiting(t *testing.T) {
	def := AgentDef{}
	if st := classifyAt(idleClaude, def, false, curInfo{}); st == Waiting {
		t.Fatalf("idle screen without cursor classified waiting")
	}
	// cursor on the input box line (index 5 of the capture)
	if st := classifyAt(idleClaude, def, false, curInfo{Known: true, Idx: 5}); st == Waiting {
		t.Fatalf("idle screen with cursor classified waiting")
	}
}

func TestClaudePermissionWaiting(t *testing.T) {
	def := AgentDef{}
	if st := classifyAt(permClaude, def, false, curInfo{}); st != Waiting {
		t.Fatalf("permission menu without cursor not waiting")
	}
	if st := classifyAt(permClaude, def, false, curInfo{Known: true, Idx: 5}); st != Waiting {
		t.Fatalf("permission menu with cursor not waiting")
	}
}

func TestRemoteCaptureMeta(t *testing.T) {
	out := capMark + "h|/s|%1" + sep + "5" + sep + "3" + sep + "9" + sep + "\n" + "a\nb\nc\nd\ne\nf\ng\nh\ni\n" + capMark + "END\n"
	m, metas := splitCaptureMeta(out)
	if m["h|/s|%1"] == "" || !metas["h|/s|%1"].Known {
		t.Fatalf("meta not parsed: %v %v", m, metas)
	}
}

func TestRemoteNewScript(t *testing.T) {
	s := remoteNewScript("~/my proj/it's", "claude-x", "'claude' '--model' 'o p'")
	for _, w := range []string{`d='~/my proj/it'\''s'`, `[ -d "$d" ]`, `new-session -d -P -F '#{pane_id}' -s 'claude-x' -c "$d" -x 200 -y 50 `, `-L tade-remote`, `'\''claude'\''`} {
		if !strings.Contains(s, w) {
			t.Errorf("script lacks %q:\n%s", w, s)
		}
	}
	// run the dir check part for real: missing dir -> exit 3 + message
	out, err := exec.Command("sh", "-c", remoteNewScript("/nonexistent/zz", "x", "true")).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "no such directory") {
		t.Fatalf("want clear error, got %q %v", out, err)
	}
}

func TestRemoteNewRunsWithFakeTmux(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\necho %7\n"), 0o755)
	dir := filepath.Join(t.TempDir(), "my proj")
	os.MkdirAll(dir, 0o755)
	c := exec.Command("sh", "-c", remoteNewScript(dir, "claude-proj", "'claude'"))
	c.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := c.Output()
	if err != nil || strings.TrimSpace(string(out)) != "%7" {
		t.Fatalf("out=%q err=%v", out, err)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "-c "+dir) || !strings.Contains(string(b), "@tade_owned 1") {
		t.Fatalf("tmux calls: %s", b)
	}
}

func TestNameUniqueness(t *testing.T) {
	if n := defaultSessionName("claude", "~/a/My Proj/"); n != "claude-My-Proj" {
		t.Fatal(n)
	}
	if n := defaultSessionName("claude", "~"); n != "claude-home" {
		t.Fatal(n)
	}
	if n := uniqueIn("claude-x", []string{"claude-x", "claude-x-2"}); n != "claude-x-3" {
		t.Fatal(n)
	}
	if n := uniqueIn("claude-x", nil); n != "claude-x" {
		t.Fatal(n)
	}
}

func TestRemoteAgentCmdQuoting(t *testing.T) {
	cfg := defaultConfig()
	s := remoteAgentCmd(cfg, "claude", "", false)
	if !strings.HasPrefix(s, "'claude'") {
		t.Fatal(s)
	}
}

func TestDirsJSONLocal(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"b", "A", ".hid", "sp ace"} {
		os.Mkdir(filepath.Join(d, n), 0o755)
	}
	os.WriteFile(filepath.Join(d, "file"), nil, 0o644)
	r, err := listDirs("", d, false)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	var m map[string]any
	json.Unmarshal(b, &m)
	if m["path"] != d {
		t.Fatalf("path %v", m["path"])
	}
	if got := strings.Join(r.Dirs, ","); got != "A,b,sp ace" {
		t.Fatalf("dirs %s", got)
	}
	r, _ = listDirs("local", d, true)
	if got := strings.Join(r.Dirs, ","); got != ".hid,A,b,sp ace" {
		t.Fatalf("all dirs %s", got)
	}
	if _, err := listDirs("", filepath.Join(d, "nope"), false); err == nil {
		t.Fatal("want error")
	}
}

func TestDirsLimitAndRemoteScript(t *testing.T) {
	var names []string
	for i := 0; i < 600; i++ {
		names = append(names, "d"+string(rune('a'+i%26))+strings.Repeat("x", i/26))
	}
	r := buildDirs("/p", names, false)
	if len(r.Dirs) != 500 || !r.Truncated {
		t.Fatal(len(r.Dirs))
	}
	d := t.TempDir()
	os.Mkdir(filepath.Join(d, "q'z"), 0o755)
	os.Mkdir(filepath.Join(d, ".h"), 0o755)
	out, err := exec.Command("sh", "-c", remoteDirsScript(d)).Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if lines[0] != d || len(lines) != 3 {
		t.Fatalf("%q", lines)
	}
}

func TestMergeRecent(t *testing.T) {
	log := []recentEntry{{"", "/a", 1}, {"", "/b", 3}, {"mini", "/m", 2}}
	got := mergeRecent("", log, []string{"/a", "/c", ""})
	if strings.Join(got, ",") != "/b,/a,/c" {
		t.Fatal(got)
	}
	if got := mergeRecent("mini", log, nil); strings.Join(got, ",") != "/m" {
		t.Fatal(got)
	}
}

func TestInternalSessionsHidden(t *testing.T) {
	line := func(sess, id string) string {
		return strings.Join([]string{"/tmp/tmux-1/default", id, sess, "0", "0", "claude", "t", "/x", "", "0", "1"}, sep)
	}
	out := line("_tadeterm_123", "%1") + "\n" + line("_ui", "%2") + "\n" + line("_pool", "%3") + "\n" + line("work", "%4")
	r := parseScan("mini", out, true)
	if len(r.Panes) != 1 || r.Panes[0].Session != "work" {
		t.Fatalf("%+v", r.Panes)
	}
}

func TestOwnedRemote(t *testing.T) {
	l := strings.Join([]string{"/tmp/tmux-1/tade-remote", "%1", "claude-x", "0", "0", "claude", "t", "/x", "", "0", "1"}, sep) + "\n" +
		strings.Join([]string{"/tmp/tmux-1/default", "%2", "mine", "0", "0", "claude", "t", "/x", "", "0", "2"}, sep)
	r := parseScan("mini", l, true)
	if len(r.Panes) != 2 || !r.Panes[0].Owned && !r.Panes[1].Owned {
		t.Fatalf("%+v", r.Panes)
	}
	for _, p := range r.Panes {
		if p.Owned != (p.Session == "claude-x") {
			t.Fatalf("owned wrong for %s", p.Session)
		}
	}
}
