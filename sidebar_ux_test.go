package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

const claudeMenu = `╭──────────────────────────────╮
│ Bash command                  │
│ Do you want to proceed?       │
│ ❯ 1. Yes                      │
│   2. Yes, and don't ask again │
│   3. No                       │
╰──────────────────────────────╯
 Esc to cancel`

func TestUX_FooterHintsKeepWinningKeys(t *testing.T) {
	for _, c := range []hintCtx{{}, {Agent: true}, {Agent: true, Ext: true}, {Group: true}, {Agent: true, Filter: true}} {
		for _, w := range []int{80, 34, 30} {
			h := footerHints(c, w)
			if displayWidth(" "+h) > w {
				t.Fatalf("%+v w=%d: %q is %d wide", c, w, h, displayWidth(h))
			}
			for _, k := range []string{"a next", "/ filter", "n new"} {
				if !strings.Contains(h, k) {
					t.Fatalf("%+v w=%d: %q lacks %q", c, w, h, k)
				}
			}
			if !c.Group && !strings.Contains(h, "␣ reply") {
				t.Fatalf("%+v w=%d: %q lacks reply", c, w, h)
			}
		}
	}
	if h := footerHints(hintCtx{Agent: true}, 80); !strings.Contains(h, "x close") || strings.Contains(h, "x kill") {
		t.Fatalf("agent hint: %q", h)
	}
	if h := footerHints(hintCtx{Agent: true, Ext: true}, 80); !strings.Contains(h, "x close") {
		t.Fatalf("linked agent hint: %q", h)
	}
	if h := footerHints(hintCtx{Group: true}, 80); !strings.Contains(h, "↵ fold") {
		t.Fatalf("group hint: %q", h)
	}
	if h := footerHints(hintCtx{Agent: true, Filter: true}, 80); !strings.Contains(h, "esc clear") {
		t.Fatalf("filter hint: %q", h)
	}
}

func TestUX_GroupHeaderSymbolsAndWords(t *testing.T) {
	got := groupHeaderText("mini", 12, 3, 4, 1)
	for _, w := range []string{"mini · 12", "◆3 waiting", "●4 working", "✗1 error"} {
		if !strings.Contains(got, w) {
			t.Fatalf("%q lacks %q", got, w)
		}
	}
	if got := groupHeaderText("mini", 12, 0, 0, 0); got != "mini · 12" {
		t.Fatalf("calm group: %q", got)
	}
}

func TestUX_ParsePromptOptions(t *testing.T) {
	o := parsePromptOptions(claudeMenu)
	if len(o) != 3 || o[0].Key != "1" || o[1].Key != "2" || o[2].Key != "3" || o[2].Label != "No" || o[0].Enter {
		t.Fatalf("claude menu: %+v", o)
	}
	for _, in := range []string{"Overwrite file? [y/n]", "continue (Y/n)?", "Apply? (y/N)"} {
		o := parsePromptOptions("some output\n" + in)
		if len(o) != 2 || o[0].Key != "y" || o[1].Key != "n" || !o[0].Enter {
			t.Fatalf("%q: %+v", in, o)
		}
	}
	for _, in := range []string{"just working…\n$ ", "1. only one item\nok", ""} {
		if o := parsePromptOptions(in); o != nil {
			t.Fatalf("%q must offer nothing: %+v", in, o)
		}
	}
}

func TestUX_PromptLine(t *testing.T) {
	if got := promptLine(claudeMenu); got != "Do you want to proceed?" {
		t.Fatalf("claude: %q", got)
	}
	if got := promptLine("building…\nOverwrite? [y/n]\n"); got != "Overwrite? [y/n]" {
		t.Fatalf("yn: %q", got)
	}
	if got := promptLine("a\n\n  last line   here \n\n"); got != "last line here" {
		t.Fatalf("fallback: %q", got)
	}
	if promptLine("") != "" {
		t.Fatal("empty")
	}
}

func TestUX_WelcomeFits80(t *testing.T) {
	for _, w := range []int{80, 45, 38} {
		for _, l := range strings.Split(welcomeText(w), "\n") {
			if displayWidth(l) > w {
				t.Fatalf("w=%d: %q is %d wide", w, l, displayWidth(l))
			}
		}
	}
}

// 50 agents, 3 waiting (with prompts), at 80x40: at least 30 agents must be visible without scrolling.
func visibleAgents(s *Sidebar) int {
	body := s.h - 2
	n := 0
	for i := 0; i < body && i < len(s.rows); i++ {
		if s.rows[i].kind == rAgent {
			n++
		}
	}
	return n
}

// benchSidebar is the review's bench: 50 agents in one project, 3 of them waiting on a prompt.
func benchSidebar(w, h int) *Sidebar {
	s := &Sidebar{cfg: defaultConfig(), states: map[string]State{}, ctxs: map[string]Ctx{}, tr: newTracker(), collapsed: map[string]bool{}, w: w, h: h}
	for i := 0; i < 50; i++ {
		p := Pane{ID: "%" + strconv.Itoa(i), Name: fmt.Sprintf("bench%02d", i), Project: "/w/work", Dir: "/w/work", Kind: "claude"}
		s.panes = append(s.panes, p)
		st := Idle
		switch {
		case i == 7 || i == 23 || i == 41:
			st = Waiting
			s.setTails(map[string]string{p.key(): claudeMenu})
		case i%3 == 0:
			st = Working
		}
		s.states[p.key()] = st
		s.ctxs[p.key()] = Ctx{Pct: 40, Cost: -1}
	}
	s.build()
	return s
}

func TestUX_Layout50At80x40(t *testing.T) {
	s := benchSidebar(80, 40)
	n := visibleAgents(s)
	t.Logf("bench (50 agents, 1 project, 3 waiting) at 80x40: %d agents visible, menu closed", n)
	if n < 30 {
		t.Fatalf("only %d of 50 agents visible at 80x40", n)
	}
	prompts := 0
	for _, r := range s.rows {
		if r.kind == rAgent && needsYou(r.state) && strings.Contains(r.text, "Do you want to proceed?") {
			prompts++
		}
	}
	if prompts != 3 {
		t.Fatalf("Needs-you rows with a prompt line: %d, want 3", prompts)
	}
	s.menuOpen = true
	s.build()
	t.Logf("menu open: %d visible", visibleAgents(s))
	if visibleAgents(s) >= n {
		t.Fatal("the menu must cost rows only while open")
	}
	// narrow sidebar (34 cols): the prompt becomes a second line
	s = benchSidebar(34, 40)
	sub := 0
	for _, r := range s.rows {
		if r.kind == rSub {
			sub++
		}
	}
	if sub != 3 {
		t.Fatalf("narrow prompt rows: %d", sub)
	}
	s.dense = true
	s.build()
	for _, r := range s.rows {
		if r.kind == rSub {
			t.Fatal("dense mode has no prompt lines")
		}
	}
	// mixed 50 agents over many groups: log only
	m := syntheticSidebar(50)
	m.w, m.h = 80, 40
	m.build()
	t.Logf("synthetic 50 agents over 2 hosts / 10 projects: %d visible", visibleAgents(m))
}

func TestUX_HideIdleAndReplyKeys(t *testing.T) {
	t.Setenv("TADE_SOCKET", "tade-nonexistent-ux")
	s := syntheticSidebar(50)
	s.build()
	all := 0
	for _, r := range s.rows {
		if r.kind == rAgent {
			all++
		}
	}
	s.handle("H")
	hid, idle := 0, 0
	for _, r := range s.rows {
		if r.kind == rAgent {
			hid++
			if attnRank(r.state) == 2 && !r.pane.Pinned {
				idle++
			}
		}
	}
	if hid >= all || idle != 0 {
		t.Fatalf("hide idle: %d of %d rows, %d idle left", hid, all, idle)
	}
	s.handle("H")
	s.handle("?")
	if !s.menuOpen {
		t.Fatal("? opens the menu")
	}
	s.handle("?")
	if s.menuOpen {
		t.Fatal("? closes the menu")
	}
	// space on a waiting agent with a numbered menu opens inline options instead of a text prompt
	s.cur = s.firstSel()
	s.jumpAttention(1)
	p, ok := s.selected()
	if !ok {
		t.Fatal("no waiting agent selected")
	}
	if s.states[p.key()] == Waiting {
		s.setTails(map[string]string{p.key(): claudeMenu})
		s.handle(" ")
		if s.rp == nil || len(s.rp.opts) != 3 || s.pr != nil {
			t.Fatalf("inline reply not opened: rp=%v pr=%v", s.rp, s.pr)
		}
		s.handle("esc")
		if s.rp != nil {
			t.Fatal("esc cancels the inline reply")
		}
	}
	// no options: the free-text prompt
	s.setTails(map[string]string{p.key(): "thinking"})
	s.handle(" ")
	if s.rp != nil || s.pr == nil {
		t.Fatal("plain agent: text prompt expected")
	}
}
