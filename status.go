package main

import (
	"hash/fnv"
	"regexp"
	"strings"
	"sync"
	"time"
)

type State int

const (
	Idle State = iota
	Working
	Waiting
	Done
	Errored
)

func (s State) String() string {
	return [...]string{"idle", "working", "waiting", "done", "error"}[s]
}

func (s State) Glyph() string {
	return [...]string{"\x1b[38;5;245m◌", "\x1b[38;5;39m●", "\x1b[38;5;214m◆", "\x1b[38;5;71m✓", "\x1b[38;5;203m✗"}[s] + "\x1b[0m"
}

// compiled on first use (see lazyRe)
var waitingRes = sync.OnceValue(func() []*regexp.Regexp {
	return compileAll([]string{
		`(?i)\(y/n\)`, `\[[Yy]/[Nn]\]`, `(?i)do you want to`, `(?i)\ballow\b.*\?`, `(?i)\bapprove\b`,
		`❯\s*1\.\s*Yes`, `(?i)press enter to`, `(?i)waiting for (your )?(input|approval|confirmation)`,
		`(?i)do you trust`, `(?i)permission required`,
		// login / auth prompts (agy: "You are currently not signed in … Select login method")
		`(?i)not (currently )?(signed|logged) ?in`, `(?i)please (sign|log) ?in`, `(?i)(sign|log) ?in (to continue|required)`,
		`(?i)\blogin method\b`, `(?i)\bselect (a |the |your )?[\w ]{0,20} method\b`,
	})
})

// compiled keeps the patterns of the agent definitions: they are asked for on every capture.
var compiled sync.Map // pattern -> *regexp.Regexp, nil if it does not compile

func compileAll(ps []string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, p := range ps {
		v, ok := compiled.Load(p)
		if !ok {
			r, err := regexp.Compile(p)
			if err != nil {
				r = nil
			}
			v, _ = compiled.LoadOrStore(p, r)
		}
		if r := v.(*regexp.Regexp); r != nil {
			out = append(out, r)
		}
	}
	return out
}

// waitingSeen remembers whether a screen line matches a built-in waiting pattern. Most lines of a busy screen
// (rules, box, footer) are the same from one capture to the next, and trying every pattern on them was the
// largest part of reading a screen.
var waitingSeen = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

const waitingSeenMax = 512

func builtinWaiting(line string) bool {
	waitingSeen.Lock()
	defer waitingSeen.Unlock()
	hit, ok := waitingSeen.m[line]
	if !ok {
		for _, r := range waitingRes() {
			if r.MatchString(line) {
				hit = true
				break
			}
		}
		if len(waitingSeen.m) >= waitingSeenMax {
			clear(waitingSeen.m)
		}
		waitingSeen.m[strings.Clone(line)] = hit // not a slice that keeps the whole capture alive
	}
	return hit
}

func tail(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n "), "\n")
	var keep []string
	for i := len(lines) - 1; i >= 0 && len(keep) < n; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			keep = append(keep, lines[i])
		}
	}
	for i, j := 0, len(keep)-1; i < j; i, j = i+1, j-1 {
		keep[i], keep[j] = keep[j], keep[i]
	}
	return strings.Join(keep, "\n")
}

// ynInlineRe is an inline yes/no marker; whatever follows it on the line is the typed answer.
var ynInlineRe = lazyRe(`(?i)\(y/n\)|\[y/n\]`)

// curInfo is where the pane's cursor sits in the capture text (index into strings.Split(text, "\n")).
type curInfo struct {
	Known bool
	Idx   int
}

// shellPromptRe is a bare shell / readline prompt: a stale prompt line above it is history, not a question.
var shellPromptRe = lazyRe(`^\s*[❯›>$%#]\s*$|([A-Za-z_.~/@:)\]-]\s*|\d\s+)[$%#]\s*$`)

// menuishRe: a line that can sit inside or under an open menu / permission box.
var menuishRe = lazyRe(`^(\s|[│┃║╭╮╰╯┌┐└┘├┤─❯›>▶•·*-])`)

// emptyPromptRe is an empty input box / prompt line: "❯", "│ ❯            │", ">". An idle Claude Code
// screen ends with one; a permission menu never has one below its question.
var emptyPromptRe = lazyRe(`^[\s│┃║]*[❯›>]\s*[│┃║]?\s*$`)

// optionLineRe is a numbered menu option: "❯ 1. Yes", "  2. Yes, and don't ask again", "3) No".
var optionLineRe = lazyRe(`^[\s│┃║]*[❯›>▶]?\s*\d+[.)]\s+\S`)

// questionOnlyRe: patterns that are a bare question (prose can contain them), so without a cursor they
// must be followed by an option list to count as a menu.
var questionOnlyRe = lazyRe(`(?i)do you want to|\ballow\b.*\?|\bapprove\b|do you trust`)

// classify decides the state of a live pane from its visible text (cursor position unknown).
func classify(text string, def AgentDef, recentlyChanged bool) State {
	return classifyAt(text, def, recentlyChanged, curInfo{})
}

// waitingAt reports whether the pane is really asking something right now. A waiting pattern only counts at
// the live input position: either the line is the last non-empty line of the pane with the cursor on it
// (inline prompts such as `read -p "Allow? [y/n] "`), or it heads a menu/box that runs down to the bottom of
// the pane with the cursor inside it (Claude Code's permission menu). A stale `[y/n]` line with anything
// after it (the answer, the next shell prompt, new output) no longer matches.
func waitingAt(text string, def AgentDef, cur curInfo) bool {
	lines := strings.Split(text, "\n")
	last := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			last = i
			break
		}
	}
	if last < 0 {
		return false
	}
	res := compileAll(def.Waiting)
	seen := 0
	for m := last; m >= 0 && seen < 12; m-- {
		if strings.TrimSpace(lines[m]) == "" {
			continue
		}
		seen++
		hit := builtinWaiting(lines[m])
		for i := 0; !hit && i < len(res); i++ {
			hit = res[i].MatchString(lines[m])
		}
		if !hit {
			continue
		}
		if m == last {
			// An answered [y/n] keeps its line: "Allow? [y/n] y" is history, not a question.
			if loc := ynInlineRe().FindStringIndex(lines[m]); loc != nil && strings.Trim(lines[m][loc[1]:], " \t:?") != "" {
				continue
			}
			// Live input position: the cursor sits on the prompt line (read -p) or on the empty line right
			// below it (a question printed with a newline, then the program waits).
			if !cur.Known || cur.Idx >= m {
				return true
			}
			continue
		}
		// menu / box: everything below the match is menu-like, and the cursor is inside or below it
		ok := !cur.Known || cur.Idx >= m
		opts := false
		for j := m + 1; ok && j <= last; j++ {
			l := lines[j]
			if strings.TrimSpace(l) == "" {
				continue
			}
			// an empty input box below the question = the agent is idle at its prompt (the question is history)
			if shellPromptRe().MatchString(l) || emptyPromptRe().MatchString(l) || !menuishRe().MatchString(l) {
				ok = false
			}
			if optionLineRe().MatchString(l) {
				opts = true
			}
		}
		if ok && !cur.Known && !opts && questionOnlyRe().MatchString(lines[m]) && !ynInlineRe().MatchString(lines[m]) {
			ok = false // no cursor to confirm, no options: prose that merely contains "do you want to"
		}
		if ok {
			return true
		}
	}
	return false
}

// ruleMark starts the full-width lines above and below Claude Code's input box.
const ruleMark = "──────────"

// spinnerRe is the start of Claude Code's spinner line ("✽ Architecting… (3m)") and of its finished
// summary ("✻ Worked for 26s"), which has no "…".
var spinnerRe = lazyRe(`^[·✢✳✶✻✽*] `)

// claudeBox finds Claude Code's input box by layout: the indexes of the rules above and below it. Lines
// before top are the transcript, lines after bottom the footer.
func claudeBox(lines []string) (top, bottom int, ok bool) {
	for bottom = len(lines) - 1; bottom >= 0 && !strings.HasPrefix(lines[bottom], ruleMark); bottom-- {
	}
	for top = bottom - 1; top >= 0 && top >= bottom-30; top-- {
		if strings.HasPrefix(lines[top], ruleMark) && strings.HasPrefix(lines[top+1], "❯") {
			return top, bottom, true
		}
	}
	return 0, 0, false
}

// claudeBusy: a live spinner line directly above the box, or a footer that offers to stop the work.
func claudeBusy(lines []string, top, bottom int) bool {
	for _, l := range lines[bottom+1:] {
		if strings.Contains(l, "esc to interrupt") || strings.Contains(l, "esc to stop") {
			return true
		}
	}
	for i, seen := top-1, 0; i >= 0 && seen < 15; i-- {
		l := lines[i]
		if strings.TrimSpace(l) == "" {
			continue
		}
		seen++
		if strings.HasPrefix(l, "⏺") || strings.HasPrefix(l, "❯") {
			return false
		}
		if spinnerRe().MatchString(l) {
			return strings.Contains(l, "…")
		}
	}
	return false
}

// classifyAt decides the state of a live pane from its visible text and cursor. recentlyChanged means the
// screen changed (on a Claude screen: the transcript kept changing, see Tracker.updateText).
func classifyAt(text string, def AgentDef, recentlyChanged bool, cur curInfo) State {
	if waitingAt(text, def, cur) {
		return Waiting
	}
	if recentlyChanged {
		return Working
	}
	lines := strings.Split(text, "\n")
	if top, bottom, ok := claudeBox(lines); ok {
		if claudeBusy(lines, top, bottom) {
			return Working
		}
		return Idle // the box and footer redraw on their own; agent patterns are for other screens
	}
	for _, r := range compileAll(def.Working) {
		if r.MatchString(tail(text, 4)) {
			return Working
		}
	}
	return Idle
}

// Tracker remembers pane content hashes to detect activity between polls.
type Tracker struct {
	last   map[string]uint64
	change map[string]time.Time
	state  map[string]State
	sc     map[string]Ctx    // context parsed from the last capture
	tl     map[string]string // last non-empty lines of the last capture (prompt line for Needs-you rows)
	cm     *ctxMgr
	repAt  map[string]int64  // last reply stamp seen per pane
	repOld map[string]uint64 // screen hash right before that reply
	act    map[string]activity
	memo   map[string]screenMemo // the last screen evaluated per pane (AC-PUSH)
	// samePaint > 0 (the sidebar while it captures on output): transcript changes closer than this are one
	// change, as they were to the 1.2 s polling.
	samePaint time.Duration

	cacheOnce sync.Once
}

// newTracker is cheap: the persistent cost cache is loaded on first use (AC29 lazy init).
func newTracker() *Tracker {
	return &Tracker{last: map[string]uint64{}, change: map[string]time.Time{}, state: map[string]State{}, sc: map[string]Ctx{}, tl: map[string]string{}, cm: newCtxMgr(), repAt: map[string]int64{}, repOld: map[string]uint64{}, act: map[string]activity{}, memo: map[string]screenMemo{}}
}

// Tail is the last few non-empty lines seen in the pane at the last Poll.
func (t *Tracker) Tail(p Pane) string { return t.tl[p.key()] }

func (t *Tracker) ensureCache() {
	t.cacheOnce.Do(func() { t.cm.usePersistentCache(ctxCachePath()) })
}

func (t *Tracker) Update(p Pane, cfg Config, now time.Time) State {
	if p.Dead {
		delete(t.sc, p.key())
		delete(t.memo, p.key())
		if p.Exit == 0 {
			return Done
		}
		return Errored
	}
	texts, metas := captureBatchMeta([]Pane{p}, 40) // one tmux call: text + cursor + reply stamp
	return t.updateText(p, cfg, now, texts[p.key()], metas[p.key()])
}

// Poll updates every pane with ONE batched capture per host (not one tmux/ssh call per agent).
func (t *Tracker) Poll(ps []Pane, cfg Config, now time.Time) []State {
	texts, metas := captureBatchMeta(ps, 40)
	out := make([]State, len(ps))
	for i, p := range ps {
		if p.Dead {
			out[i] = t.Update(p, cfg, now)
			continue
		}
		out[i] = t.updateText(p, cfg, now, texts[p.key()], metas[p.key()])
	}
	return out
}

// replySuppress is how long a pane counts as "working" after tade sent it input, unless its screen changes first.
const replySuppress = 5 * time.Second

// activity is what the tracker keeps per pane to tell work from redraws.
type activity struct {
	w, h    int       // last known pane size
	resized time.Time // last size change
	claude  bool      // the last capture was a Claude screen
	trans   string    // its transcript tail
	changed time.Time // last transcript change
	burst   time.Time // last transcript change that came within burstGap of the one before
}

const (
	activeFor = 3 * time.Second // how long a change counts as work
	burstGap  = 5 * time.Second // two transcript changes this close are work, one alone is not
	// transLines is how much of the transcript is compared. Only its end: the capture starts a fixed number
	// of rows above the screen, so its first lines shift when the input box grows.
	transLines = 20
)

func (t *Tracker) updateText(p Pane, cfg Config, now time.Time, text string, meta capMeta) State {
	k := p.key()
	if text == "" && !meta.Known {
		if _, ok := t.memo[k]; !ok && t.memo != nil {
			t.memo[k] = screenMemo{kind: p.Kind, changed: now} // a blank screen so far (ctx scans, AC-PUSH9)
		}
		return t.state[k] // failed capture: keep the state and the baseline
	}
	h := fnv.New64a()
	h.Write([]byte(text))
	sum := h.Sum64()
	m, seen := t.memo[k]
	if seen && m.sum == sum && m.kind == p.Kind && m.meta == meta && (m.due.IsZero() || now.Before(m.due)) {
		return t.state[k] // same screen, and no time rule is due: the same answer
	}
	if !seen || m.sum != sum {
		m.changed = now
	}
	m.sum, m.kind, m.meta, m.text = sum, p.Kind, meta, text
	t.sc[k] = parseScreenCtx(p.Kind, text)
	t.tl[k] = tail(text, 8) // reuses the batched capture: no extra tmux call
	old, had := t.last[k]
	t.last[k] = sum
	a := t.act[k]
	if meta.W > 0 && meta.H > 0 {
		if a.w > 0 && (a.w != meta.W || a.h != meta.H) {
			a.resized = now
		}
		a.w, a.h = meta.W, meta.H
	}
	redraw := !a.resized.IsZero() && now.Sub(a.resized) < activeFor
	if had && old != sum && !redraw {
		t.change[k] = now
	}
	lines := strings.Split(text, "\n")
	top, _, claude := claudeBox(lines)
	trans := ""
	if claude {
		above := lines[:top]
		// A right-aligned notice ("✔ Update installed · …") is not transcript.
		for i := len(above) - 1; i >= 0; i-- {
			if l := above[i]; strings.TrimSpace(l) != "" {
				if strings.HasPrefix(l, strings.Repeat(" ", 30)) {
					above = above[:i]
				}
				break
			}
		}
		trans = tail(strings.Join(above, "\n"), transLines)
		onePaint := t.samePaint > 0 && !a.changed.IsZero() && now.Sub(a.changed) < t.samePaint
		if a.claude && a.trans != trans && !redraw && !onePaint {
			if !a.changed.IsZero() && now.Sub(a.changed) <= burstGap {
				a.burst = now
			}
			a.changed = now
		}
	}
	a.claude, a.trans = claude, trans
	t.act[k] = a
	if meta.RepliedM > 0 && meta.RepliedM != t.repAt[k] {
		t.repAt[k] = meta.RepliedM
		if had {
			t.repOld[k] = old
		} else {
			t.repOld[k] = sum
		}
	}
	// A reply sent through tade: working at once, and no waiting detection until the screen changes or 5 s pass.
	if at := t.repAt[k]; at > 0 && now.UnixMilli()-at < replySuppress.Milliseconds() && now.UnixMilli() >= at && sum == t.repOld[k] {
		t.state[k] = Working
		m.due = nextDue(now, time.UnixMilli(at).Add(replySuppress), a.resized.Add(activeFor))
		t.memo[k] = m
		return Working
	}
	recent := now.Sub(t.change[k]) < activeFor
	if claude {
		recent = !a.burst.IsZero() && now.Sub(a.burst) < activeFor
	}
	s := classifyAt(text, cfg.Agents[p.Kind], recent, curInfo{Known: meta.Known, Idx: meta.CurIdx})
	t.state[k] = s
	m.due = nextDue(now, t.change[k].Add(activeFor), a.burst.Add(activeFor), a.resized.Add(activeFor))
	t.memo[k] = m
	return s
}

// screenMemo lets updateText skip a screen it has already judged.
type screenMemo struct {
	sum     uint64
	kind    string
	text    string
	meta    capMeta
	due     time.Time // when a time rule can change the state; zero = never
	changed time.Time // when the text last changed
}

// nextDue is the earliest of the times that are still ahead.
func nextDue(now time.Time, ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(now) && (out.IsZero() || t.Before(out)) {
			out = t
		}
	}
	return out
}

// due is when the state of a pane can change without its screen changing.
func (t *Tracker) due(key string) time.Time { return t.memo[key].due }
