package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A realistic Claude Code permission prompt: the box sits at the bottom, the cursor is inside it.
const claudePermission = `● Bash(rm -rf build)

╭──────────────────────────────────────────────────────────╮
│ Bash command                                             │
│                                                          │
│   rm -rf build                                           │
│   Remove the build directory                             │
│                                                          │
│ Do you want to proceed?                                  │
│ ❯ 1. Yes                                                 │
│   2. Yes, and don't ask again for rm commands            │
│   3. No, and tell Claude what to do differently (esc)    │
│                                                          │
╰──────────────────────────────────────────────────────────╯`

func TestWaitingOnlyAtLiveInput(t *testing.T) {
	d := defaultConfig().Agents["claude"]
	lines := func(s string) int { return len(strings.Split(s, "\n")) - 1 }
	stale := "Allow? [y/n] y\nuser@mac ~ $ "
	cases := []struct {
		name string
		text string
		cur  curInfo
		want State
	}{
		{"live read -p, cursor on prompt", "$ ./ask.sh\nAllow? [y/n] ", curInfo{true, 1}, Waiting},
		{"live prompt, cursor unknown", "$ ./ask.sh\nAllow? [y/n] ", curInfo{}, Waiting},
		{"stale [y/n] then new shell prompt", stale, curInfo{true, 1}, Idle},
		{"stale [y/n] then shell prompt, cursor unknown", stale, curInfo{}, Idle},
		{"stale [y/n] then output", "Allow? [y/n] y\nok, deleting\nfinished", curInfo{true, 2}, Idle},
		{"stale [y/n] then blank cursor line", "Allow? [y/n] y", curInfo{true, 1}, Idle},
		{"question printed with newline, cursor on empty line below", "Do you want to proceed? (y/n)\n", curInfo{true, 1}, Waiting},
		{"answered y/n, cursor on empty line below", "Do you want to proceed? (y/n) y\n", curInfo{true, 1}, Idle},
		{"cursor not on the prompt line", "Allow? [y/n] \nstatus bar", curInfo{true, 1}, Idle},
		{"claude permission menu, cursor inside box", claudePermission, curInfo{true, lines(claudePermission) - 5}, Waiting},
		{"claude permission menu, cursor below box", claudePermission, curInfo{true, lines(claudePermission)}, Waiting},
		{"claude permission menu, cursor unknown", claudePermission, curInfo{}, Waiting},
		{"stale claude menu followed by shell prompt", claudePermission + "\n$ ", curInfo{true, lines(claudePermission) + 1}, Idle},
		{"stale claude menu followed by plain output", claudePermission + "\nDeleted build/", curInfo{true, lines(claudePermission) + 1}, Idle},
	}
	for _, c := range cases {
		if got := classifyAt(c.text, d, false, c.cur); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestReplySuppressesWaiting(t *testing.T) {
	cfg := defaultConfig()
	p := Pane{ID: "%1", Kind: "bash"}
	prompt := "Allow? [y/n] "
	tr := newTracker()
	t0 := time.Now()
	live := capMeta{Known: true, CurIdx: 0}
	if s := tr.updateText(p, cfg, t0, prompt, live); s != Waiting {
		t.Fatalf("live prompt: %v", s)
	}
	// the user replies through tade: stamped, screen not redrawn yet
	rep := live
	rep.RepliedM = t0.Add(time.Second).UnixMilli()
	if s := tr.updateText(p, cfg, t0.Add(1100*time.Millisecond), prompt, rep); s != Working {
		t.Fatalf("right after a reply: %v, want working", s)
	}
	if s := tr.updateText(p, cfg, t0.Add(3*time.Second), prompt, rep); s != Working {
		t.Fatalf("2 s after the reply, screen unchanged: %v", s)
	}
	if s := tr.updateText(p, cfg, t0.Add(7*time.Second), prompt, rep); s != Waiting {
		t.Fatalf("after 5 s the prompt is trusted again: %v", s)
	}
	// content changes inside the window: detection resumes at once (a new prompt IS a question)
	tr2 := newTracker()
	tr2.updateText(p, cfg, t0, prompt, live)
	rep2 := capMeta{Known: true, CurIdx: 2, RepliedM: t0.Add(time.Second).UnixMilli()}
	if s := tr2.updateText(p, cfg, t0.Add(1200*time.Millisecond), "Allow? [y/n] y\nsecond question\nContinue? [y/n] ", rep2); s != Waiting {
		t.Fatalf("new prompt after reply: %v", s)
	}
}

func TestSplitCaptureMeta(t *testing.T) {
	out := "@@TADE:%1|^|2|^|5|^|4|^|1700000000000\nl0\nl1\nprompt\n\n@@TADE:%2|^|0|^|0|^|2|^|\na\n\n@@TADE:END\n"
	txt, m := splitCaptureMeta(out)
	if txt["%1"] != "l0\nl1\nprompt" || txt["%2"] != "a" {
		t.Fatalf("texts: %q", txt)
	}
	if _, ok := txt["END"]; ok {
		t.Fatal("sentinel leaked")
	}
	if a := m["%1"]; !a.Known || a.CurIdx != 2 || a.CurX != 5 || a.RepliedM != 1700000000000 {
		t.Fatalf("%+v", a)
	}
	if b := m["%2"]; !b.Known || b.CurIdx != 0 || b.RepliedM != 0 {
		t.Fatalf("%+v", b)
	}
}

// End to end on a private tmux: bash asks, we answer through sendText, the pane must stop waiting and
// must not be called waiting again while the old [y/n] line is still on screen.
func TestBashPromptAnsweredLeavesWaiting(t *testing.T) {
	needTmux(t)
	sock := privateTmux(t, "bp")
	if _, err := tmux("new-session", "-d", "-s", "x", "-x", "100", "-y", "20", "bash --norc"); err != nil {
		t.Fatal(err)
	}
	id, _ := tmux("list-panes", "-t", "x", "-F", "#{pane_id}")
	_ = sock
	cfg := defaultConfig()
	p := Pane{ID: id, Kind: "bash"}
	_, _ = tmux("send-keys", "-t", id, `PS1='$ '; read -p "Allow? [y/n] " x`, "Enter")
	tr := newTracker()
	deadline := time.Now().Add(5 * time.Second)
	st := Idle
	for time.Now().Before(deadline) {
		st = tr.Poll([]Pane{p}, cfg, time.Now())[0]
		if st == Waiting {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st != Waiting {
		t.Fatalf("live prompt not detected: %v", st)
	}
	if err := sendText(id, "y"); err != nil {
		t.Fatal(err)
	}
	for _, wait := range []time.Duration{0, 400 * time.Millisecond, 6 * time.Second} {
		time.Sleep(wait)
		if st := tr.Poll([]Pane{p}, cfg, time.Now())[0]; st == Waiting {
			t.Fatalf("still waiting after the reply (+%v)\n%s", wait, capture(id, 20))
		}
	}
	if st := tr.Poll([]Pane{p}, cfg, time.Now().Add(10*time.Second))[0]; st == Waiting {
		t.Fatal("waiting again after the suppression window with the stale line on screen")
	}
}

// Resizing the outer window 200 -> 80 columns must never leave the sidebar squashed.
func TestSidebarSurvivesWindowShrink(t *testing.T) {
	needTmux(t)
	dir := t.TempDir()
	fake := filepath.Join(dir, "fakebin.sh") // stands in for the sidebar/welcome processes: the hook alone must fix the width
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec sleep 300\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TADE_BIN", fake)
	privateTmux(t, "rs")
	cfg := defaultConfig()
	if err := ensureServer(cfg, dir); err != nil {
		t.Fatal(err)
	}
	sid, _ := tmux("show-options", "-gv", "@tade_sidebar")
	width := func() int {
		out, _ := tmux("display-message", "-p", "-t", sid, "#{pane_width}")
		n, _ := strconv.Atoi(strings.TrimSpace(out))
		return n
	}
	for _, w := range []int{200, 80, 50, 200, 80} {
		if _, err := tmux("resize-window", "-t", uiSession, "-x", strconv.Itoa(w)); err != nil {
			t.Fatal(err)
		}
		want := sidebarCols(cfg.SidebarWidth, w)
		ok := false
		for i := 0; i < 50 && !ok; i++ { // the hook runs asynchronously (run-shell -b)
			ok = width() == want
			if !ok {
				time.Sleep(50 * time.Millisecond)
			}
		}
		if !ok {
			t.Fatalf("window %d cols: sidebar is %d cols, want %d (>=24)", w, width(), want)
		}
	}
}

func TestSidebarCols(t *testing.T) {
	for _, c := range [][3]int{{34, 200, 34}, {34, 80, 34}, {34, 50, 30}, {34, 40, 24}, {10, 200, 24}, {120, 100, 80}} {
		if got := sidebarCols(c[0], c[1]); got != c[2] {
			t.Errorf("sidebarCols(%d,%d)=%d want %d", c[0], c[1], got, c[2])
		}
	}
}

// Every tmux the TUI starts forces UTF-8, and the process sets a UTF-8 locale when the caller has none.
func TestUTF8Everywhere(t *testing.T) {
	for _, f := range []string{"tmux.go", "ext.go", "term.go", "main.go", "session.go"} {
		b, _ := os.ReadFile(f)
		for i, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, `"tmux",`) && !strings.Contains(l, `"-u"`) && !strings.Contains(l, `"-V"`) {
				t.Errorf("%s:%d tmux without -u: %s", f, i+1, strings.TrimSpace(l))
			}
		}
	}
	t.Setenv("LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_CTYPE", "")
	ensureUTF8Env()
	if !strings.Contains(strings.ToLower(os.Getenv("LC_ALL")), "utf-8") {
		t.Fatalf("LC_ALL=%q", os.Getenv("LC_ALL"))
	}
	t.Setenv("LANG", "zh_TW.UTF-8")
	t.Setenv("LC_ALL", "")
	ensureUTF8Env()
	if os.Getenv("LC_ALL") != "" {
		t.Fatal("must not override a UTF-8 locale")
	}
	_ = fmt.Sprint
	_ = exec.Command
}
