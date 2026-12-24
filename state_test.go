package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var stateRule = strings.Repeat("─", 120)

const (
	stateDone   = "⏺ 好的，這項工作已經完成了。\n\n✻ Worked for 26s · done 10:21 pm"
	stateMode   = "  ⏵⏵ auto mode on (shift+tab to cycle)"
	stateSpin   = "✽ Architecting… (3m 12s · ↓ 96.5k tokens)"
	stateAgents = "  ⏵⏵ auto mode on (shift+tab to cycle) · esc to stop · ↓ to manage\n  ◯ main\n  ⏺ ▸ local_agent · Sonnet · ━───── 10% · 10m"
)

func stateStatus(weekly int, tick string) string {
	return fmt.Sprintf("  Session ──────────── 0%% | Weekly ━─────────── %d%% R:Tue 5am | Context ━━━━──────── 33%% | cache 100%% | $15.58 | +480 -13 | Opus 5.5 | Effort: Medium%s   ", weekly, tick)
}

func stateFooter(weekly int, age string) string {
	return stateStatus(weekly, "") + "\n  ⏵⏵ auto mode on · 1 shell · ↓ to manage\n  ⏺ main\n  ◯ ✓ local_agent · Sonnet · ━───── 13% · " + age
}

func stateScreen(trans, input, footer string) string {
	return trans + "\n\n" + stateRule + "\n" + input + "\n" + stateRule + "\n" + footer
}

// statePane drives one Tracker with explicit times; at is seconds since the start.
type statePane struct {
	tr   *Tracker
	cfg  Config
	t0   time.Time
	meta capMeta
}

func newStatePane() *statePane {
	return &statePane{tr: newTracker(), cfg: defaultConfig(), t0: time.Unix(1_800_000_000, 0), meta: capMeta{Known: true, W: 120, H: 40}}
}

func (s *statePane) want(t *testing.T, at float64, text string, want State) {
	t.Helper()
	meta := s.meta
	meta.CurIdx = strings.Count(text, "\n")
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "❯") {
			meta.CurIdx = i
		}
	}
	now := s.t0.Add(time.Duration(at * float64(time.Second)))
	if got := s.tr.updateText(Pane{ID: "%1", Kind: "claude"}, s.cfg, now, text, meta); got != want {
		t.Fatalf("at %vs: got %v want %v\n%s", at, got, want, text)
	}
}

func TestStateIdleRedraws(t *testing.T) {
	s := newStatePane()
	for i := 0; i < 100; i++ {
		text := stateScreen(stateDone, "❯\u00a0", stateFooter(6+(i/3)%2, fmt.Sprintf("36h %dm", i/4)))
		s.want(t, float64(i), text, Idle)
	}
	named := strings.Replace(stateScreen(stateDone, "❯ ", stateStatus(7, "")), stateRule, "──────────────── 示範專案🍄工作區 ─", 1)
	s.want(t, 101, named, Idle)
	s.want(t, 102, named+" x", Idle)
}

func TestStateTyping(t *testing.T) {
	s := newStatePane()
	var hist []string
	for i := 0; i < 60; i++ {
		hist = append(hist, fmt.Sprintf("  line %d", i))
	}
	inputs := []string{"❯ ", "❯ h", "❯ hello", "❯ hello\n  two", "❯ hello\n  two\n  three", "❯ hello\n  two\n  three\n  four", "❯ "}
	for i, in := range inputs {
		// the capture window slides down as the box grows: its first rows drop off
		trans := strings.Join(hist[strings.Count(in, "\n"):], "\n") + "\n" + stateDone
		s.want(t, float64(i), stateScreen(trans, in, stateMode), Idle)
	}
}

func TestStateSpinner(t *testing.T) {
	for _, above := range []string{
		stateSpin,
		"· Cultivating…",
		stateSpin + "\n  ⎿  ☒ read the spec\n     ☐ write the code\n     ☐ run the tests",
		stateSpin + "\n  ⎿  Tip: use /clear to start fresh",
	} {
		s := newStatePane()
		text := stateScreen("⏺ Bash(go test)\n\n"+above, "❯ ", stateStatus(7, "")+"\n"+stateMode)
		for i := 0; i < 20; i++ {
			s.want(t, float64(i), text, Working)
		}
	}
	for _, footer := range []string{stateAgents, "  esc to interrupt"} {
		s := newStatePane()
		s.want(t, 0, stateScreen(stateDone, "❯ ", footer), Working)
		s.want(t, 10, stateScreen(stateDone, "❯ ", footer), Working)
	}
}

func TestStateNotSpinner(t *testing.T) {
	for _, trans := range []string{
		stateDone,
		stateSpin + "\n\n⏺ That was the spinner line.",
		stateSpin + "\n❯ what was that?",
		stateSpin + "\n\n✻ Worked for 3s",
		"⏺ Quoted:\n  " + stateSpin,
		stateSpin + strings.Repeat("\n  more", 15),
	} {
		s := newStatePane()
		s.want(t, 0, stateScreen(trans, "❯ ", stateMode), Idle)
		s.want(t, 10, stateScreen(trans, "❯ ", stateMode), Idle)
	}
}

func TestStateTranscriptChanges(t *testing.T) {
	scr := func(extra string) string { return stateScreen(stateDone+extra, "❯ ", stateMode) }
	s := newStatePane()
	s.want(t, 0, scr(""), Idle)
	s.want(t, 1, scr("\n  ✔ Update installed"), Idle)
	s.want(t, 2, scr("\n  ✔ Update installed"), Idle)
	s.want(t, 7, scr(""), Idle) // 6 s after the first change: still isolated
	s.want(t, 12, scr("\n  a"), Working)
	s.want(t, 14.9, scr("\n  a"), Working)
	s.want(t, 15, scr("\n  a"), Idle)
}

func TestStateNotice(t *testing.T) {
	scr := func(trans, notice string) string {
		if notice != "" {
			trans += "\n\n" + strings.Repeat(" ", 81) + notice
		}
		return stateScreen(trans, "❯ ", stateMode)
	}
	s := newStatePane()
	for i, n := range []string{"", "✔ Update installed · restart to apply", "✔ Update ready", "", "✔ Update installed", ""} {
		s.want(t, 1.5*float64(i), scr(stateDone, n), Idle)
	}
	// real transcript changes under a notice are still work
	const notice = "✔ Update installed · restart to apply"
	s.want(t, 9, scr(stateDone, notice), Idle)
	s.want(t, 10.5, scr(stateDone+"\n  a", notice), Idle)
	s.want(t, 12, scr(stateDone+"\n  b", notice), Working)
}

func TestStateResize(t *testing.T) {
	s := newStatePane()
	s.want(t, 0, stateScreen(stateDone, "❯ ", stateMode), Idle)
	s.meta.W = 80
	s.want(t, 10, stateScreen("⏺ rewrapped\n"+stateDone, "❯ ", stateMode), Idle)
	s.want(t, 11, stateScreen("⏺ rewrapped late\n"+stateDone, "❯ ", stateMode), Idle)
	s.want(t, 12, stateScreen("⏺ rewrapped later\n"+stateDone, "❯ ", stateMode), Idle)
	s.meta.H = 30
	s.want(t, 20, stateScreen(stateSpin, "❯ ", stateMode), Working)
	// unknown size is never a resize
	s.meta.W, s.meta.H = 0, 0
	s.want(t, 30, stateScreen(stateDone+"\n  a", "❯ ", stateMode), Idle)
	s.want(t, 31, stateScreen(stateDone+"\n  b", "❯ ", stateMode), Working)

	// other screens: a resize is not work either
	o := newStatePane()
	o.want(t, 0, "$ ls\na b", Idle)
	o.meta.W = 80
	o.want(t, 10, "$ ls\na\nb", Idle)
	o.want(t, 11, "$ ls\na\nb\n$ ", Idle)
}

func TestStateFailedCapture(t *testing.T) {
	for _, c := range []struct {
		footer string
		want   State
	}{{stateMode, Idle}, {stateAgents, Working}} {
		s := newStatePane()
		text := stateScreen(stateDone, "❯ ", c.footer)
		s.want(t, 0, text, c.want)
		ok := s.meta
		s.meta = capMeta{}
		now := s.t0.Add(10 * time.Second)
		if got := s.tr.updateText(Pane{ID: "%1", Kind: "claude"}, s.cfg, now, "", capMeta{}); got != c.want {
			t.Fatalf("failed capture: got %v want %v", got, c.want)
		}
		s.meta = ok
		s.want(t, 11, text, c.want)
	}
	if got := newTracker().updateText(Pane{ID: "%9"}, defaultConfig(), time.Unix(1, 0), "", capMeta{}); got != Idle {
		t.Fatalf("first capture failed: %v", got)
	}
	// non-Claude screen: recovering from a failed capture is not a change
	s := newStatePane()
	s.want(t, 0, "$ make\ndone", Idle)
	s.tr.updateText(Pane{ID: "%1", Kind: "claude"}, s.cfg, s.t0.Add(time.Second), "", capMeta{})
	s.want(t, 2, "$ make\ndone", Idle)
}

func TestStateOtherScreen(t *testing.T) {
	s := newStatePane()
	s.want(t, 0, "$ make", Idle)
	s.want(t, 1, "$ make\ncc main.c", Working)
	s.want(t, 4, "$ make\ncc main.c", Idle)
}

func TestStateWaitingStillWins(t *testing.T) {
	s := newStatePane()
	s.want(t, 0, claudePermission, Waiting)
	menu := stateScreen(stateSpin+"\n\nDo you want to proceed?", "❯ 1. Yes\n  2. No", "")
	if got := classifyAt(menu, s.cfg.Agents["claude"], false, curInfo{}); got != Waiting {
		t.Fatalf("menu in a box: %v", got)
	}
}

func TestStateSplitCaptureWidth(t *testing.T) {
	_, m := splitCaptureMeta("@@TADE:%1|^|0|^|0|^|2|^||^|132\na\nb\n@@TADE:%2|^|0|^|0|^|2|^|5\na\nb\n@@TADE:END\n")
	if a := m["%1"]; !a.Known || a.W != 132 || a.H != 2 {
		t.Fatalf("%+v", a)
	}
	if b := m["%2"]; !b.Known || b.W != 0 || b.H != 2 || b.RepliedM != 5 {
		t.Fatalf("%+v", b)
	}
}
