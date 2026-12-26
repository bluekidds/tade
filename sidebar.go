package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// ---- terminal helpers (no third-party TUI library: stty + ANSI) ----

func runeWidth(r rune) int {
	switch {
	case r == 0:
		return 0
	case r >= 0x1100 && r <= 0x115F, r >= 0x2E80 && r <= 0xA4CF, r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF, r >= 0xFE30 && r <= 0xFE4F, r >= 0xFF00 && r <= 0xFF60,
		r == 0x26A1, r == 0x2705, r == 0x274C, r == 0x2728, r == 0x2B50, r >= 0x231A && r <= 0x231B, r >= 0x23E9 && r <= 0x23EC,
		r >= 0xFFE0 && r <= 0xFFE6, r >= 0x1F300 && r <= 0x1FAFF, r >= 0x20000 && r <= 0x3FFFD:
		return 2
	}
	return 1
}

// fit pads/truncates s (which may contain ANSI escapes) to exactly w cells.
func fit(s string, w int) string {
	var b strings.Builder
	cells := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			j := i + 1
			if j < len(s) && s[j] == '[' {
				j++
				for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
					j++
				}
				j++
			}
			if j > len(s) {
				j = len(s)
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		rw := runeWidth(r)
		if cells+rw > w {
			if cells < w && w > 0 {
				// leave room for ellipsis
			}
			break
		}
		b.WriteRune(r)
		cells += rw
		i += sz
	}
	for ; cells < w; cells++ {
		b.WriteByte(' ')
	}
	b.WriteString("\x1b[0m")
	return b.String()
}

func termSize() (int, int) {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return 34, 40
	}
	defer tty.Close()
	f := strings.Fields(stty(tty, "size"))
	if len(f) == 2 {
		h, _ := strconv.Atoi(f[0])
		w, _ := strconv.Atoi(f[1])
		if w > 0 && h > 0 {
			return w, h
		}
	}
	return 34, 40
}

// ---- model ----

// Theme: a developer-tool palette (slate + run green) mapped to xterm-256.
// Muted text on the panel background stays above WCAG 4.5:1.
const (
	bgPanel = "\x1b[48;5;234m" // #1c1c1c ≈ slate-900
	bgSel   = "\x1b[48;5;237m" // #3a3a3a selection
	fgText  = "\x1b[38;5;255m" // #eeeeee
	fgMuted = "\x1b[38;5;248m" // #a8a8a8 (7.6:1 on panel)
	fgHint  = "\x1b[38;5;245m" // #8a8a8a (5.0:1 on panel)
	fgLine  = "\x1b[38;5;239m"
	fgBlue  = "\x1b[38;5;75m"
	fgGreen = "\x1b[38;5;78m"
	fgAmber = "\x1b[38;5;214m"
	fgRed   = "\x1b[38;5;203m"
	bold    = "\x1b[1m"
	reset   = "\x1b[0m"
)

const animEvery = 200 * time.Millisecond

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func reducedMotion() bool {
	return os.Getenv("TADE_REDUCED_MOTION") == "1" || os.Getenv("NO_MOTION") != ""
}

// glyph never relies on colour alone: every state has its own shape and word.
func glyph(st State, frame int) string {
	switch st {
	case Working:
		if reducedMotion() {
			return fgBlue + "●"
		}
		return fgBlue + spinner[frame%len(spinner)]
	case Waiting:
		return fgAmber + "◆"
	case Done:
		return fgGreen + "✓"
	case Errored:
		return fgRed + "✗"
	}
	return fgHint + "○"
}

type rowKind int

const (
	rText rowKind = iota
	rMenu
	rHeader
	rAgent
	rSub    // non-selectable second line under an agent (the prompt it is waiting on)
	rElse   // a conversation outside tade (AC-ELSEWHERE): enter asks and continues it
	rView   // one a Claude project runs: enter opens it in the browser
	rHidden // a hidden agent under "N hidden" (AC-LINKSTOP): enter shows it again
)

type row struct {
	gkey   string // collapsible group header: key of the group
	indent int
	kind   rowKind
	text   string
	key    string // menu hotkey
	pane   Pane
	state  State
	sel    bool
	action func()
	item   elseItem
}

// linkEvent is what an off-thread close reports: what was found (a question to ask, or close at once), or the
// outcome.
type linkEvent struct {
	plan, ran *closePlan
	done      string
	err       error
}

type prompt struct {
	label  string
	buf    []rune
	submit func(string)
	live   func(string) // called after every edit (live filter)
	cancel func()       // called on Esc
}

// maxPromptRows caps the prompt lines under Needs-you rows so a burst of waiting agents cannot push the list off screen.
const maxPromptRows = 5

// replyState is a prompt-aware reply: the options parsed from the pane, answered with one key.
type replyState struct {
	pane Pane
	opts []promptOpt
}

type extSnap struct {
	panes  []Pane
	states map[string]State
	ctxs   map[string]Ctx
	tails  map[string]string
}

type Sidebar struct {
	cfg      Config
	w, h     int
	panes    []Pane
	ext      []Pane
	states   map[string]State
	ctxs     map[string]Ctx
	tails    map[string]string // last lines per agent (prompt line, reply options)
	tr       *Tracker
	rows     []row
	cur      int
	curID    string // pane key of the selected agent
	scroll   int
	filter   string
	project  string
	pr       *prompt
	queue    []*prompt
	msg      string
	msgErr   bool
	msgUntil time.Time
	shown    string
	inbox    int
	quit     bool
	lastDir  string
	frame    int

	collapsed map[string]bool // group key → collapsed (AC30)
	curGroup  string          // selected group header, when no agent is selected
	deck      []deckRow       // last model (for n/N)
	menuOpen  bool            // `?` toggles the 8-row action menu (closed = one footer line)
	dense     bool            // `D`: no blank separators, no prompt lines
	hideIdle  bool            // `H`: list only agents that need you or work
	rp        *replyState     // inline y/n / numbered-menu reply in progress
	loose     []looseRow      // Claude sessions outside tmux (AC-PROTECT)
	curElse   string          // host and ref of the selected row outside tade
	protCh    chan protectDone
	remote    []remoteRow // sessions started from Claude (AC-RC)
	push      *push       // tmux control connections (AC-PUSH); nil or not live: polling
	painted   []string    // the lines on screen
	spins     []spinCell  // where draw put a spinner
	other     []elseItem  // AC-ELSEWHERE: the merged list, from the feed
	contAsk   *elseItem   // the continue question, waiting for y/N

	// AC-LINKSTOP
	read       map[string]bool // hosts whose session files the feed has read
	hidden     hiddenList
	showHidden bool           // the "N hidden" section is open
	curHidden  string         // key of the selected hidden row
	askX       *Pane          // x on an agent tade did not start: v / h / c
	confirm    *closePlan     // the close question, waiting for y/N
	linkCh     chan linkEvent // results of planning and closing
}

// spinCell is a screen cell that shows the spinner.
type spinCell struct {
	row int // 1-based
	bg  string
}

// spin redraws only the spinner cells: a frame changes nothing else, and laying out the whole sidebar
// several times a second is most of its own work while agents are busy.
func (s *Sidebar) spin() {
	var b strings.Builder
	for _, c := range s.spins {
		b.WriteString("\x1b[" + strconv.Itoa(c.row) + ";2H" + c.bg + glyph(Working, s.frame) + reset)
	}
	os.Stdout.WriteString(b.String())
}

type feedSnap struct {
	loose  []looseRow
	remote []remoteRow
	other  []elseItem
	read   map[string]bool
}

type protectDone struct {
	res protectResult
	err error
}

func runSidebar(cfg Config) int {
	// AC29: stay small — collect garbage early and keep a soft ceiling on the heap.
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(24 << 20)
	runtime.GOMAXPROCS(1) // one reader and one loop: more threads only spin up and go back to sleep
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return die(err)
	}
	saved := stty(tty, "-g")
	stty(tty, "raw", "-echo")
	out := os.Stdout
	fmt.Fprint(out, "\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h")
	defer func() {
		fmt.Fprint(out, "\x1b[?1000l\x1b[?1006l\x1b[?25h\x1b[?1049l")
		stty(tty, saved)
	}()

	s := &Sidebar{cfg: cfg, states: map[string]State{}, ctxs: map[string]Ctx{}, tr: newTracker(), lastDir: cwd(), collapsed: map[string]bool{"projects": true}}
	defer s.tr.cm.flush()
	// Register for SIGWINCH before reading the size: tmux resizes this pane right after start-up
	// (the split), and a resize between the read and the registration would leave a stale frame.
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	s.w, s.h = termSize()
	// AC29: first frame before any tmux scan, ssh discovery or ctx work.
	s.build()
	s.draw()
	keys := make(chan string, 64)
	go readKeys(tty, keys)
	tick := time.NewTicker(1200 * time.Millisecond)
	defer tick.Stop()
	anim := time.NewTicker(animEvery)
	defer anim.Stop()
	spinning := true // the spinner's timer runs only while something is working
	extCh := make(chan extSnap, 1)
	looseCh := make(chan feedSnap, 1)
	s.protCh = make(chan protectDone, 1)
	s.linkCh = make(chan linkEvent, 1)
	lf := &looseFeed{}
	go lf.loop(func() {
		select {
		case looseCh <- feedSnap{lf.snapshot(), lf.remoteSnapshot(), lf.elsewhere(nil), lf.readHosts()}:
		default:
		}
	})

	s.push = newPush(s)
	defer s.push.close()
	s.refresh()
	go pollExternal(cfg, extCh)
	s.draw()
	for !s.quit {
		select {
		case k, ok := <-keys:
			if !ok {
				return 0
			}
			s.handle(k)
		case <-winch:
			s.w, s.h = termSize()
			s.painted = nil
			if s.w < 24 { // squashed by a proportional shrink: do not rely on the hook alone
				healSidebarWidth(cfg.SidebarWidth)
			}
			s.build()
		case <-tick.C:
			if !s.push.tick() {
				s.refresh()
			} else if s.anyWorking() {
				s.build() // what a row says about time still moves while nothing is captured
			}
		case <-s.push.wake:
			s.push.run()
		case <-s.push.timer.C:
			s.push.run()
		case x := <-extCh:
			s.ext = x.panes
			for k, v := range x.states {
				s.states[k] = v
			}
			for k, v := range x.ctxs {
				s.ctxs[k] = v
			}
			s.setTails(x.tails)
			s.build()
		case l := <-looseCh:
			s.loose, s.remote, s.other, s.read = l.loose, l.remote, l.other, l.read
			s.build()
		case d := <-s.protCh:
			s.protected(d)
		case e := <-s.linkCh:
			s.linked(e)
		case <-anim.C:
			if reducedMotion() || !s.anyWorking() {
				anim.Stop()
				spinning = false
				continue
			}
			s.frame++
			if s.msg == "" || time.Now().Before(s.msgUntil) {
				s.spin()
				continue
			}
			s.msg = "" // the message has run out: draw it away
		}
		s.draw()
		if !spinning && !reducedMotion() && s.anyWorking() {
			anim.Reset(animEvery)
			spinning = true
		}
	}
	return 0
}

// pollExternal watches tmux sessions tade did not start (this Mac + SSH hosts) off the UI thread.
func pollExternal(cfg Config, ch chan<- extSnap) {
	tr := newTracker()
	for {
		x, found := pollExternalOnce(cfg, tr)
		select {
		case ch <- x:
		default:
		}
		pushLog("extscan %d", found)
		time.Sleep(extWait(found))
	}
}

// pollExternalOnce is one snapshot of the sessions tade did not start. found also counts those held back
// until their first context read, so that they are looked for again soon (AC-PUSH9, AC-LINKSTOP).
func pollExternalOnce(cfg Config, tr *Tracker) (snap extSnap, found int) {
	ps := discoverAll(false)
	found = len(ps)
	st := map[string]State{}
	cx := map[string]Ctx{}
	tl := map[string]string{}
	now := time.Now()
	for i, state := range tr.Poll(ps, cfg, now) {
		st[ps[i].key()] = state
	}
	tr.RefreshCtx(ps, now, false)
	ps = slices.DeleteFunc(ps, func(p Pane) bool { return !tr.Known(p) })
	for _, p := range ps {
		cx[p.key()] = tr.Ctx(p)
		tl[p.key()] = tr.Tail(p)
	}
	return extSnap{ps, st, cx, tl}, found
}

// stateOf is the shown state of a pane: a server pane with a busy session is Working (AC-RC).
func (s *Sidebar) stateOf(p Pane, busy map[string]bool) State {
	if isServer(p, s.ctxs[p.key()]) {
		return Idle // a connection never works and never needs you (AC-LINKSTOP)
	}
	return parentState(p, s.states[p.key()], busy)
}

func (s *Sidebar) anyWorking() bool {
	for _, r := range s.items() {
		if !r.Hidden && r.Status == "busy" {
			return true
		}
	}
	for _, st := range s.states {
		if st == Working {
			return true
		}
	}
	return false
}

// keptFlash names the folder a kill left behind. The flash line is one narrow row, so a long path loses
// its front, not the repo and agent name at its end.
func keptFlash(tree string, w int) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(tree, h+"/") {
		tree = "~" + tree[len(h):]
	}
	const prefix = "✗ kept "
	if room := w - 1 - displayWidth(prefix); w > 0 && displayWidth(tree) > room {
		for tree != "" && displayWidth(tree) > room-1 {
			_, sz := utf8.DecodeRuneInString(tree)
			tree = tree[sz:]
		}
		tree = "…" + tree
	}
	return prefix + tree
}

func (s *Sidebar) flash(m string) {
	s.msg, s.msgErr, s.msgUntil = m, strings.HasPrefix(m, "✗"), time.Now().Add(5*time.Second)
}

func (s *Sidebar) refresh() {
	if s.push.sync() {
		return
	}
	if ps, err := agents(); err == nil {
		s.panes = ps
	}
	now := time.Now()
	for i, state := range s.tr.Poll(s.panes, s.cfg, now) {
		s.states[s.panes[i].key()] = state
	}
	s.tr.RefreshCtx(s.panes, now, false)
	for _, p := range s.panes {
		s.ctxs[p.key()] = s.tr.Ctx(p)
	}
	tl := map[string]string{}
	for _, p := range s.panes {
		tl[p.key()] = s.tr.Tail(p)
	}
	s.setTails(tl)
	ms, _ := readInbox("you")
	s.inbox = len(ms)
	s.syncStage()
	s.build()
	s.push.maintain()
}

// setTails merges per-agent last lines (from the existing batched capture).
func (s *Sidebar) setTails(m map[string]string) {
	if s.tails == nil {
		s.tails = map[string]string{}
	}
	for k, v := range m {
		s.tails[k] = v
	}
}

// syncStage follows the stage when something else (e.g. `tade show`) changed it.
func (s *Sidebar) syncStage() {
	st := stagePane()
	if st == "" || st == s.shown {
		return
	}
	all, _ := listPanes()
	s.followStage(st, all)
}

// followStage selects the agent that is on the stage.
func (s *Sidebar) followStage(st string, all []Pane) {
	s.shown = st
	for _, v := range all {
		if v.ID != st {
			continue
		}
		if v.Name != "" {
			s.curID = v.key()
		}
		for _, e := range s.ext {
			if v.Link != "" && e.Name == v.Link {
				s.curID = e.key()
			}
		}
	}
}

// all are the listed agents: hidden ones are left out.
func (s *Sidebar) all() []Pane {
	out := append([]Pane{}, s.panes...)
	for _, p := range s.ext {
		if !s.hidden.has(p) {
			out = append(out, p)
		}
	}
	return out
}

func (s *Sidebar) projects() []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range s.all() {
		if !seen[p.Project] {
			seen[p.Project] = true
			out = append(out, p.Project)
		}
	}
	sortStrings(out)
	return out
}

func displayWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			j := i + 1
			if j < len(s) && s[j] == '[' {
				j++
				for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
					j++
				}
			}
			i = j + 1
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		w += runeWidth(r)
		i += sz
	}
	return w
}

// agentRow is one compact line: glyph, name (indented under its group), ctx bar · % · cost on the right.
func (s *Sidebar) agentRow(p Pane, indent int) row {
	st := s.stateOf(p, busyParents(s.remote))
	mark := ""
	switch p.Mode {
	case "headless":
		mark = fgHint + " »"
	case "flow":
		mark = fgHint + " ⇢"
	}
	if p.Tree != "" {
		mark += fgHint + " ⑂"
	}
	name := p.Name
	if p.Ext {
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name = name[i+1:]
		}
	}
	right := deckRight(s.ctxs[p.key()], s.w-4-1-10-2*indent)
	if c := s.ctxs[p.key()]; isServer(p, c) { // no context bar, no cost
		right = fgHint + connShort(childCount(p, c, s.remote, s.read))
	}
	return row{kind: rAgent, text: strings.Repeat("  ", indent) + name + mark, key: right, pane: p, state: st, sel: true, indent: indent}
}

func (s *Sidebar) deckItems() []deckAgent {
	all := s.all()
	items := make([]deckAgent, 0, len(all))
	busy := busyParents(s.remote)
	for _, p := range all {
		c, ok := s.ctxs[p.key()]
		if !ok {
			c = naCtx()
		}
		items = append(items, deckAgent{Pane: p, State: s.stateOf(p, busy), Ctx: c})
	}
	return items
}

func (s *Sidebar) build() {
	var rows []row
	s.hidden = loadHidden()
	items := s.deckItems()
	head := bold + fgText + " " + deckHeader(withElsewhereTotals(totalsOf(items), s.items()), s.w-2) + reset
	if s.hideIdle {
		head += fgHint + " · idle hidden"
	}
	rows = append(rows, row{text: head})
	if s.menuOpen {
		rows = append(rows, row{})
	}
	proj := "all"
	if s.project != "" {
		proj = filepath.Base(s.project)
	}
	search := "Search"
	if s.filter != "" {
		search = "Search: " + s.filter
	}
	inbox := "Inbox"
	if s.inbox > 0 {
		inbox = fmt.Sprintf("Inbox %s%d", fgBlue, s.inbox)
	}
	menu := []struct{ icon, label, key string }{
		{"+", "New agent", "n"}, {"»", "Headless -p", "h"}, {"⇢", "Flow  plan → code → git", "f"},
		{"⌕", search, "/"}, {"≡", "Projects: " + proj, "p"}, {"⇄", "Link sessions & hosts", "L"},
		{"◫", inbox, "i"}, {"◔", "Memory", "S"}, {"?", "Keys (full help)", "K"},
	}
	if !s.menuOpen {
		menu = nil
	}
	for _, m := range menu {
		k := m.key
		rows = append(rows, row{kind: rMenu, text: fgMuted + m.icon + "  " + fgText + m.label, key: k, sel: true, action: func() { s.handle(k) }})
	}
	s.deck = buildDeck(items, deckOpts{Filter: s.filter, Project: s.project, Collapsed: s.collapsed, HideIdle: s.hideIdle})
	subRows := 0
	var here, projects, hidElse []elseItem
	for _, it := range s.items() {
		switch {
		case it.Hidden:
			hidElse = append(hidElse, it)
		case it.projectsGroup():
			projects = append(projects, it)
		default:
			here = append(here, it)
		}
	}
	elseDone := len(here)+len(projects) == 0 || s.filter != ""
	addGroup := func(key, title string, list []elseItem, kind rowKind) {
		if len(list) == 0 {
			return
		}
		rows = append(rows, s.gap(len(rows) > 1)...)
		arrow := "▾ "
		if s.collapsed[key] {
			arrow = "▸ "
		}
		head := fgHint + arrow + fmt.Sprintf("%s (%d)", title, len(list))
		waiting := 0
		for _, it := range list {
			if it.Status == "waiting" {
				waiting++
			}
		}
		if waiting > 0 && s.collapsed[key] {
			head = fgAmber + arrow + fmt.Sprintf("%s (%d) %d waiting", title, len(list), waiting)
		}
		rows = append(rows, row{kind: rHeader, text: head, gkey: key, sel: true})
		if s.collapsed[key] {
			return
		}
		for _, it := range list {
			rows = append(rows, elseRow(it, kind))
		}
	}
	addElsewhere := func() {
		elseDone = true
		addGroup("elsewhere", "ELSEWHERE", here, rElse)
		addGroup("projects", "PROJECTS · VIEW ONLY", projects, rView)
	}
	for _, d := range s.deck {
		if !elseDone && (d.Kind == dkPin || d.Kind == dkHost || d.Kind == dkProj) {
			addElsewhere()
		}
		switch d.Kind {
		case dkNeeds:
			rows = append(rows, s.gap(len(rows) > 1)...)
			rows = append(rows, row{kind: rHeader, text: fgAmber + strings.ToUpper(d.Label)})
		case dkPin:
			rows = append(rows, s.gap(len(rows) > 1)...)
			rows = append(rows, row{kind: rHeader, text: fgHint + "PINNED"})
		case dkHost, dkProj:
			arrow := "▾ "
			if d.Collapsed {
				arrow = "▸ "
			}
			col := fgHint
			if d.Waiting > 0 || d.Errored > 0 {
				col = fgAmber
			}
			txt := strings.Repeat("  ", d.Indent) + arrow + strings.ToUpper(groupHeaderText(displayGroupLabel(d.Label), d.Count, d.Waiting, d.Working, d.Errored))
			if d.Kind == dkHost || d.Indent == 0 {
				rows = append(rows, s.gap(true)...)
			}
			rows = append(rows, row{kind: rHeader, text: col + txt, gkey: d.Key, sel: true})
		case dkAgent:
			ar := s.agentRow(d.Agent.Pane, d.Indent)
			rows = append(rows, ar)
			if !s.dense && needsYou(ar.state) {
				if pl := promptLine(s.tails[ar.pane.key()]); pl != "" {
					c := fgAmber
					if ar.state == Errored {
						c = fgRed
					}
					if s.w >= 60 { // wide: the prompt rides on the agent's own row
						rows[len(rows)-1].text += "  " + c + "› " + fgMuted + pl
					} else if subRows < maxPromptRows { // narrow: a second line, capped
						subRows++
						rows = append(rows, row{kind: rSub, text: c + strings.Repeat("  ", d.Indent) + "↳ " + fgMuted + pl})
					}
				}
			}
		}
	}
	if !elseDone {
		addElsewhere()
	}
	if len(items) == 0 && len(here)+len(projects) == 0 {
		rows = append(rows, row{}, row{text: fgHint + "  No agents yet. Press n to start one,"}, row{text: fgHint + "  or L to link your running sessions."})
	} else if len(s.deck) == 0 {
		rows = append(rows, row{}, row{text: fgHint + "  No agent matches the filter."})
	}
	var hid []Pane
	for _, p := range s.ext {
		if s.hidden.has(p) {
			hid = append(hid, p)
		}
	}
	if n := len(hid) + len(hidElse); n > 0 {
		rows = append(rows, s.gap(true)...)
		arrow := "▸ "
		if s.showHidden {
			arrow = "▾ "
		}
		rows = append(rows, row{kind: rHeader, text: fgHint + arrow + fmt.Sprintf("%d hidden", n), gkey: "hidden", sel: true})
		if s.showHidden {
			for _, p := range hid {
				rows = append(rows, row{kind: rHidden, text: fgMuted + p.Name + "  " + fgHint + "↵ Show", pane: p, sel: true})
			}
			for _, it := range hidElse {
				rows = append(rows, row{kind: rHidden, text: fgMuted + it.Name + "  " + fgHint + "↵ Show", item: it, sel: true})
			}
		}
	}
	if len(rows) > s.h-2 { // overflowing: spend the blank separator rows on agents instead
		kept := rows[:0:0]
		for _, r := range rows {
			if r.kind == rText && r.text == "" {
				continue
			}
			kept = append(kept, r)
		}
		rows = kept
	}
	s.rows = rows
	idx := -1
	for i, r := range rows {
		switch {
		case r.kind == rAgent && s.curID != "" && r.pane.key() == s.curID:
			idx = i
		case r.kind == rHeader && r.gkey != "" && s.curID == "" && s.curElse == "" && s.curGroup != "" && r.gkey == s.curGroup:
			idx = i
		case (r.kind == rElse || r.kind == rView) && s.curID == "" && s.curElse != "" && elseKey(r.item) == s.curElse:
			idx = i
		case r.kind == rHidden && s.curID == "" && s.curHidden != "" && hiddenRowKey(r) == s.curHidden:
			idx = i
		}
	}
	if idx < 0 {
		if s.cur >= len(rows) || s.cur < 0 || !rows[s.cur].sel {
			idx = s.firstSel()
		} else {
			idx = s.cur
		}
	}
	s.cur = idx
}

// gap is the blank separator row between sections (none in dense mode).
func (s *Sidebar) gap(want bool) []row {
	if s.dense || !want {
		return nil
	}
	return []row{{}}
}

func (s *Sidebar) firstSel() int {
	for i, r := range s.rows {
		if r.sel {
			return i
		}
	}
	return 0
}

func (s *Sidebar) move(d int) {
	for i := s.cur + d; i >= 0 && i < len(s.rows); i += d {
		if s.rows[i].sel {
			s.cur = i
			break
		}
	}
	s.onSelect(false)
}

// onSelect previews the agent in the stage (like clicking a chat in the Claude app).
// External sessions are attached only on Enter/click (open=true), to avoid stray clients.
func (s *Sidebar) onSelect(open bool) {
	if s.cur < 0 || s.cur >= len(s.rows) {
		return
	}
	r := s.rows[s.cur]
	s.curElse, s.curHidden = "", ""
	if r.kind == rHidden {
		s.curID, s.curGroup, s.curHidden = "", "", hiddenRowKey(r)
		return
	}
	if r.kind == rElse || r.kind == rView {
		s.curID, s.curGroup, s.curElse = "", "", elseKey(r.item)
		return
	}
	if r.kind != rAgent {
		s.curID, s.curGroup = "", r.gkey
		return
	}
	s.curID, s.curGroup = r.pane.key(), ""
	id := r.pane.ID
	if r.pane.Ext {
		if !open {
			if v := viewerFor(r.pane); v != "" {
				id = v
			} else {
				return
			}
		} else {
			v, err := ensureViewer(r.pane)
			if err != nil {
				s.flash("✗ " + err.Error())
				return
			}
			id = v
		}
	}
	if s.shown != id {
		if err := show(id, false); err == nil {
			s.shown = id
		}
	}
}

func viewerFor(p Pane) string {
	ps, _ := listPanes()
	for _, v := range ps {
		if v.Kind == "link" && v.Link == p.Name && !v.Dead {
			return v.ID
		}
	}
	return ""
}

func (s *Sidebar) selected() (Pane, bool) {
	if s.cur >= 0 && s.cur < len(s.rows) && s.rows[s.cur].kind == rAgent {
		return s.rows[s.cur].pane, true
	}
	return Pane{}, false
}

func (s *Sidebar) ask(label, def string, submit func(string)) {
	p := &prompt{label: label, buf: []rune(def), submit: submit}
	if s.pr == nil {
		s.pr = p
	} else {
		s.queue = append(s.queue, p)
	}
}

func (s *Sidebar) popup(cmd, dir string) {
	args := []string{"display-popup", "-E", "-w", "92%", "-h", "88%"}
	if dir != "" {
		args = append(args, "-d", dir)
	}
	args = append(args, cmd)
	if c := userClient(uiSession); c != "" {
		args = append([]string{args[0], "-c", c}, args[1:]...)
	}
	if _, err := tmux(args...); err != nil {
		s.flash("✗ popup: " + err.Error())
	}
}

func (s *Sidebar) started(id, what string, err error) {
	if err != nil {
		s.flash("✗ " + err.Error())
		return
	}
	s.flash("✓ " + what)
	s.refresh()
	for _, p := range s.panes {
		if p.ID == id {
			s.curID = p.key()
		}
	}
	s.build()
	s.onSelect(false)
}

func (s *Sidebar) handle(k string) {
	if s.pr != nil {
		s.handlePrompt(k)
		return
	}
	if strings.HasPrefix(k, "mouse:") {
		s.handleMouse(k[6:])
		return
	}
	if s.rp != nil {
		s.handleReply(k)
		return
	}
	if s.askX != nil {
		s.handleLinkedX(k)
		return
	}
	if s.confirm != nil {
		s.handleConfirm(k)
		return
	}
	if s.contAsk != nil {
		s.handleContinue(k)
		return
	}
	self := shellQuote(selfPath())
	switch k {
	case "j", "down":
		s.move(1)
	case "k", "up":
		s.move(-1)
	case "g", "home":
		s.cur = s.firstSel()
		s.onSelect(false)
	case "enter", "right", "l":
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rMenu {
			s.rows[s.cur].action()
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rHeader && s.rows[s.cur].gkey == "hidden" {
			s.showHidden = !s.showHidden
			s.curID, s.curGroup = "", "hidden"
			s.build()
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rHidden && s.rows[s.cur].item.Ref != "" {
			it := s.rows[s.cur].item
			if _, err := unhide(it.Ref, false); err != nil {
				s.flash("✗ " + err.Error())
				return
			}
			s.curHidden, s.curElse = "", elseKey(it)
			s.build()
			s.flash("✓ showing " + it.Name)
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rHidden {
			p := s.rows[s.cur].pane
			if _, err := unhide(p.Name, false); err != nil {
				s.flash("✗ " + err.Error())
				return
			}
			s.curHidden, s.curID = "", p.key()
			s.build()
			s.flash("✓ showing " + p.Name)
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rHeader && s.rows[s.cur].gkey != "" {
			s.toggleGroup(s.rows[s.cur].gkey, !s.collapsed[s.rows[s.cur].gkey])
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rElse {
			s.askContinue(s.rows[s.cur].item)
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rView {
			s.openView(s.rows[s.cur].item)
			return
		}
		if _, ok := s.selected(); ok {
			s.onSelect(true)
			if s.shown != "" {
				_ = show(s.shown, true)
			}
		}
	case "T":
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rElse {
			s.askContinue(s.rows[s.cur].item)
		}
	case "a", "tab": // next agent that needs you (n is "new agent"; see SPEC AC30)
		s.jumpAttention(1)
	case "A":
		s.jumpAttention(-1)
	case "left":
		s.collapseHere()
	case "z":
		s.toggleAll()
	case "n":
		s.ask("agent or role  (claude codex grok agy muse gemini opencode copilot cursor kimi crush · planner dev ops)", "dev", func(t string) {
			s.ask("directory", s.lastDir, func(dir string) {
				s.ask("name  (blank = auto)", "", func(name string) {
					s.ask("own git worktree?  y/N", "", func(wt string) {
						s.lastDir = absDir(dir)
						id, n, err := newAgent(s.cfg, strings.TrimSpace(t), name, dir, "", strings.HasPrefix(strings.ToLower(wt), "y"), false)
						s.started(id, "started "+n, err)
					})
				})
			})
		})
	case "h":
		s.ask("headless agent or role", "ops", func(t string) {
			s.ask("prompt", "", func(pr string) {
				if strings.TrimSpace(pr) == "" {
					return
				}
				id, n, err := headlessBG(s.cfg, strings.TrimSpace(t), pr, s.lastDir, "", false, false)
				s.started(id, "job "+n, err)
			})
		})
	case "f":
		s.ask("flow goal  (opus spec → sonnet code → haiku commit)", "", func(goal string) {
			if strings.TrimSpace(goal) == "" {
				return
			}
			s.ask("directory", s.lastDir, func(dir string) {
				id, n, err := flowBG(s.cfg, goal, dir)
				s.started(id, "flow "+n, err)
			})
		})
	case "L":
		s.ask("add SSH host to link  (blank = rescan, e.g. mac-mini)", "", func(h string) {
			h = strings.TrimSpace(h)
			if h == "" {
				s.flash("✓ rescanning sessions…")
				return
			}
			if _, err := runOn(h, "tmux -V"); err != nil {
				s.flash("✗ " + h + ": ssh failed or session tool missing")
				return
			}
			_ = saveHosts(dedupe(append(loadHosts(), h)))
			s.flash("✓ linked " + h + " — sessions appear in a few seconds")
		})
	case " ":
		if p, ok := s.selected(); ok {
			if opts := s.replyOptions(p); len(opts) > 0 {
				s.rp = &replyState{pane: p, opts: opts}
				return
			}
			s.askReply(p)
		}
	case "esc":
		if s.filter != "" {
			s.filter = ""
			s.build()
		}
	case "D":
		s.dense = !s.dense
		s.build()
		s.flash(map[bool]string{true: "✓ dense: no blank rows, no prompt lines", false: "✓ comfortable: prompt lines shown"}[s.dense])
	case "H":
		s.hideIdle = !s.hideIdle
		s.build()
		s.flash(map[bool]string{true: "✓ idle agents hidden (H shows them)", false: "✓ showing idle agents"}[s.hideIdle])
	case "m":
		if p, ok := s.selected(); ok {
			s.ask("bus message to "+p.Name, "", func(t string) {
				if _, err := send("you", p.Name, t); err != nil {
					s.flash("✗ " + err.Error())
				} else {
					s.flash("✓ message → " + p.Name)
				}
			})
		}
	case "/":
		prev := s.filter
		s.ask("filter  (name · project · kind · host)", s.filter, func(t string) { s.filter = t; s.build() })
		if s.pr != nil {
			s.pr.live = func(t string) { s.filter = t; s.build() }
			s.pr.cancel = func() { s.filter = prev; s.build() }
		}
	case "p":
		ps := s.projects()
		next := ""
		if s.project == "" && len(ps) > 0 {
			next = ps[0]
		} else {
			for i, p := range ps {
				if p == s.project && i+1 < len(ps) {
					next = ps[i+1]
				}
			}
		}
		s.project = next
		s.build()
	case "P":
		if p, ok := s.selected(); ok && !p.Ext {
			if p.Pinned {
				_, _ = tmux("set-option", "-p", "-u", "-t", p.ID, "@tade_pin")
			} else {
				setPaneOpt(p.ID, "pin", "1")
			}
			s.refresh()
		}
	case "R":
		if p, ok := s.selected(); ok && !p.Ext {
			s.ask("rename "+p.Name, p.Name, func(n string) {
				if n = cleanName(n); n != "" {
					setPaneOpt(p.ID, "name", uniqueName(n))
					s.refresh()
				}
			})
		}
	case "x":
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rElse {
			it := s.rows[s.cur].item
			s.startClose(it.Name, func() (*closePlan, error) { return planElse(it) })
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rView {
			it := s.rows[s.cur].item
			if err := hideElsewhere(it); err != nil {
				s.flash("✗ " + err.Error())
				return
			}
			s.build()
			s.flash("✓ removed " + it.Name + " from the list — it keeps running")
			return
		}
		if p, ok := s.selected(); ok {
			if p.Ext && !p.Owned {
				s.askX = &p
				return
			}
			cfg := s.cfg
			s.startClose(p.Name, func() (*closePlan, error) { return planOwn(cfg, p) })
		}
	case "d":
		dir := s.lastDir
		if p, ok := s.selected(); ok {
			dir = p.Dir
		}
		s.popup("git -c color.ui=always diff HEAD --stat -p | less -R", dir)
	case "i":
		s.popup(self+" inbox --all | less -R +G", "")
	case "S":
		s.popup(self+" stats | less -R", "")
	case "?":
		s.menuOpen = !s.menuOpen
		s.build()
	case "K":
		s.popup(self+" help | less", "")
	case "q", "ctrl-c":
		if c := userClient(uiSession); c != "" {
			_, _ = tmux("detach-client", "-t", c)
		}
	}
}

func (s *Sidebar) closeViewer(p Pane) {
	if v := viewerFor(p); v != "" {
		if s.shown == v {
			if w := welcomePane(); w != "" {
				_ = show(w, false)
			}
			s.shown = ""
		}
		_, _ = tmux("kill-pane", "-t", v)
	}
	s.flash("✓ closed viewer — your session " + p.Name + " keeps running")
}

// startClose finds out off the screen's loop what closing a row would do.
func (s *Sidebar) startClose(name string, plan func() (*closePlan, error)) {
	s.flash("… looking at " + name)
	ch := s.linkCh
	go func() {
		c, err := plan()
		ch <- linkEvent{plan: c, err: err}
	}()
}

func (s *Sidebar) runClose(c *closePlan) {
	s.flash("… closing " + c.name)
	ch := s.linkCh
	go func() {
		msg, err := c.run()
		ch <- linkEvent{ran: c, done: msg, err: err}
	}()
}

// runAnswered closes after a yes. What was asked about may be gone by now (its pane taken by a resumed
// agent, say), so the row is planned again and only that fresh plan is run.
func (s *Sidebar) runAnswered(c *closePlan) {
	s.flash("… closing " + c.name)
	ch, cfg := s.linkCh, s.cfg
	go func() {
		now, err := planClose(cfg, c.ref, "")
		if err == nil && !c.covers(now) {
			err = changedSince(c.ref)
		}
		if err != nil {
			ch <- linkEvent{err: err}
			return
		}
		msg, err := now.run()
		ch <- linkEvent{ran: now, done: msg, err: err}
	}()
}

// handleLinkedX answers "<name> was not started by tade: v close viewer · h remove · c close".
func (s *Sidebar) handleLinkedX(k string) {
	p := *s.askX
	switch k {
	case "v", "enter":
		s.askX = nil
		s.closeViewer(p)
	case "h":
		s.askX = nil
		if err := hideAgent(p); err != nil {
			s.flash("✗ " + err.Error())
			return
		}
		s.curID = ""
		s.build()
		s.flash("✓ removed " + p.Name + " from the list — it keeps running")
	case "c":
		s.askX = nil
		cfg := s.cfg
		s.startClose(p.Name, func() (*closePlan, error) { return planLinked(cfg, p) })
	case "esc", "ctrl-c", "q":
		s.askX = nil
	}
}

// handleConfirm answers the close question: only y closes.
func (s *Sidebar) handleConfirm(k string) {
	c := s.confirm
	s.confirm = nil
	if k != "y" && k != "Y" {
		s.flash("✓ nothing was closed")
		return
	}
	s.runAnswered(c)
}

func (s *Sidebar) linked(e linkEvent) {
	switch {
	case e.err != nil:
		s.flash("✗ " + e.err.Error())
	case e.plan != nil && e.plan.ask:
		s.confirm, s.msgUntil = e.plan, time.Time{}
	case e.plan != nil:
		s.runClose(e.plan)
	default:
		if e.ran != nil && e.ran.typ == rowOwn {
			s.shown, s.curID = "", ""
			s.refresh()
		}
		if e.ran != nil && e.ran.kept != "" {
			s.flash(keptFlash(e.ran.kept, s.w))
		} else {
			s.flash("✓ " + e.done)
		}
	}
}

// questionLines is what the footer shows while a linked agent is being asked about.
func (s *Sidebar) questionLines(w, max int) []string {
	switch {
	case s.contAsk != nil:
		var out []string
		for _, l := range wrapWords(continueQuestion(*s.contAsk), w-2) {
			out = append(out, fgText+" "+l)
		}
		if len(out) > max-1 && max > 1 {
			out = out[:max-1]
		}
		return append(out, fgAmber+" continue here?  y/N")
	case s.askX != nil:
		return []string{fgAmber + " " + shownName(*s.askX) + " was not started by tade:", fgText + " v close viewer · h remove · c close"}
	case s.confirm != nil:
		var out []string
		for _, l := range wrapWords(s.confirm.question, w-2) {
			out = append(out, fgText+" "+l)
		}
		if len(out) > max-1 && max > 1 {
			out = out[:max-1]
		}
		return append(out, fgAmber+" close it?  y/N")
	}
	return nil
}

// wrapWords breaks text into lines of at most w cells; a longer word is cut.
func wrapWords(text string, w int) []string {
	if w < 8 {
		w = 8
	}
	var out []string
	line := ""
	for _, word := range strings.Fields(text) {
		if line != "" && displayWidth(line)+1+displayWidth(word) > w {
			out, line = append(out, line), ""
		}
		if line != "" {
			line += " "
		}
		line += word
		for displayWidth(line) > w {
			cut := 0
			for i, r := range line {
				if displayWidth(line[:i])+runeWidth(r) > w {
					break
				}
				cut = i + utf8.RuneLen(r)
			}
			out, line = append(out, line[:cut]), line[cut:]
		}
	}
	if line != "" {
		out = append(out, line)
	}
	return out
}

// replyOptions: one-key answers for a waiting agent, parsed from its last captured lines.
func (s *Sidebar) replyOptions(p Pane) []promptOpt {
	if s.states[p.key()] != Waiting {
		return nil
	}
	return parsePromptOptions(s.tails[p.key()])
}

// askReply is the free-text reply prompt (blank = Enter).
func (s *Sidebar) askReply(p Pane) {
	s.ask("reply to "+p.Name+"  (blank = Enter)", "", func(t string) {
		var err error
		if t == "" && !p.Ext {
			_, err = tmux(append([]string{"send-keys", "-t", p.ID, "Enter"}, stampArgs(p.ID)...)...)
		} else {
			err = sendTextPane(p, t)
		}
		if err != nil {
			s.flash("✗ " + err.Error())
		} else {
			s.flash("✓ sent to " + p.Name)
		}
	})
}

// handleReply: y / n / a digit answers the prompt and jumps to the next agent that needs you.
func (s *Sidebar) handleReply(k string) {
	rp := s.rp
	switch k {
	case "esc", "ctrl-c":
		s.rp = nil
		return
	case " ", "enter":
		s.rp = nil
		s.askReply(rp.pane)
		return
	}
	for _, o := range rp.opts {
		if strings.EqualFold(k, o.Key) {
			s.rp = nil
			var err error
			if o.Enter {
				err = sendTextPane(rp.pane, o.Send)
			} else {
				err = sendRaw(rp.pane, o.Send)
			}
			if err != nil {
				s.flash("✗ " + err.Error())
				return
			}
			key := rp.pane.key()
			s.states[key] = Working // optimistic until the next poll, so it leaves Needs you at once
			delete(s.tails, key)
			s.build()
			s.jumpAttention(1)
			s.flash("✓ " + o.Key + " → " + rp.pane.Name)
			return
		}
	}
}

func (s *Sidebar) draw() {
	w, h := s.w, s.h
	footer := 2
	if s.pr != nil {
		footer = 3
	}
	ask := s.questionLines(w, h-4)
	if s.pr == nil && len(ask) > 0 {
		footer = 1 + len(ask)
	}
	body := h - footer
	if s.cur < s.scroll {
		s.scroll = s.cur
	}
	if s.cur >= s.scroll+body {
		s.scroll = s.cur - body + 1
	}
	line := func(bg, txt string) string {
		return fit(bg+strings.ReplaceAll(txt, reset, reset+bg), w)
	}
	var b strings.Builder
	b.WriteString("\x1b[H")
	s.spins = s.spins[:0]
	for i := 0; i < body; i++ {
		j := i + s.scroll
		if j >= len(s.rows) {
			b.WriteString(line(bgPanel, "") + "\r\n")
			continue
		}
		r := s.rows[j]
		selRow := j == s.cur && r.sel
		bg := bgPanel
		bar := " "
		if selRow {
			bg, bar = bgSel, fgBlue+"▌"
		}
		if (r.kind == rAgent || r.kind == rElse || r.kind == rView) && r.state == Working && !reducedMotion() {
			s.spins = append(s.spins, spinCell{i + 1, bg})
		}
		var txt string
		switch r.kind {
		case rMenu:
			key := fgHint + r.key
			txt = bar + " " + fit(bg+strings.ReplaceAll(r.text, reset, reset+bg), w-5) + bg + " " + key
		case rAgent:
			g := glyph(r.state, s.frame)
			if isServer(r.pane, s.ctxs[r.pane.key()]) {
				g = fgHint + "⌁" // an antenna, not the idle circle
			}
			name := fgText + r.text
			if selRow {
				name = bold + name
			}
			rw := displayWidth(r.key)
			nameW := w - 4 - rw - 1
			if nameW < 6 {
				nameW, r.key = w-4, ""
			}
			txt = bar + g + " " + fit(bg+strings.ReplaceAll(name, reset, reset+bg), nameW) + bg + " " + r.key
		case rHidden:
			txt = bar + "   " + fit(bg+strings.ReplaceAll(r.text, reset, reset+bg), w-4)
		case rView:
			txt = bar + glyph(r.state, s.frame) + " " + fit(bg+strings.ReplaceAll(r.text, reset, reset+bg), w-4)
		case rElse:
			mark := glyph(r.state, s.frame)
			if r.item.Risk != "" && r.state == Idle {
				mark = fgAmber + "⚠"
			}
			txt = bar + mark + " " + fit(bg+strings.ReplaceAll(r.text, reset, reset+bg), w-4)
		case rHeader:
			if r.sel {
				txt = bar + " " + r.text
			} else {
				txt = "  " + r.text
			}
		case rSub:
			txt = "    " + r.text
		default:
			txt = r.text
		}
		b.WriteString(line(bg, txt) + "\r\n")
	}
	b.WriteString(line(bgPanel, fgLine+strings.Repeat("─", w)) + "\r\n")
	switch {
	case s.pr != nil:
		b.WriteString(line(bgPanel, fgBlue+" "+s.pr.label) + "\r\n")
		in := string(s.pr.buf)
		for displayWidth(in) > w-5 {
			_, sz := utf8.DecodeRuneInString(in)
			in = in[sz:]
		}
		b.WriteString(line(bgPanel, fgText+" › "+in+"\x1b[7m \x1b[27m"))
	case len(ask) > 0:
		for i, l := range ask {
			if i > 0 {
				b.WriteString("\r\n")
			}
			b.WriteString(line(bgPanel, l))
		}
	case s.rp != nil:
		b.WriteString(line(bgPanel, fgAmber+" "+replyHint(s.rp.opts, w-1)))
	case time.Now().Before(s.msgUntil):
		c := fgGreen
		if s.msgErr {
			c = fgRed
		}
		b.WriteString(line(bgPanel, c+" "+s.msg))
	default:
		hc := hintCtx{Filter: s.filter != ""}
		if s.cur >= 0 && s.cur < len(s.rows) && s.rows[s.cur].kind == rElse {
			hc.Loose = true
		} else if s.cur >= 0 && s.cur < len(s.rows) && s.rows[s.cur].kind == rView {
			hc.Remote = true
		} else if p, ok := s.selected(); ok {
			hc.Agent, hc.Ext = true, p.Ext
		} else if s.cur >= 0 && s.cur < len(s.rows) && s.rows[s.cur].kind == rHeader {
			hc.Group = true
		}
		b.WriteString(line(bgPanel, fgHint+" "+footerHints(hc, w-1)))
	}
	s.paint(b.String())
}

func readKeys(tty *os.File, ch chan<- string) {
	buf := make([]byte, 256)
	for {
		n, err := tty.Read(buf)
		if err != nil {
			close(ch)
			return
		}
		b := buf[:n]
		for len(b) > 0 {
			k, sz := nextKey(b)
			ch <- k
			b = b[sz:]
		}
	}
}

// nextKey splits one key/escape sequence off the input.
func nextKey(b []byte) (string, int) {
	if b[0] == 0x1b {
		if len(b) == 1 {
			return "esc", 1
		}
		if b[1] == '[' || b[1] == 'O' {
			if len(b) > 2 && b[2] == '<' { // SGR mouse
				for i := 3; i < len(b); i++ {
					if b[i] == 'M' || b[i] == 'm' {
						return "mouse:" + string(b[3:i+1]), i + 1
					}
				}
				return "esc", len(b)
			}
			for i := 2; i < len(b); i++ {
				if b[i] >= 0x40 && b[i] <= 0x7e {
					seq := string(b[2 : i+1])
					switch seq {
					case "A":
						return "up", i + 1
					case "B":
						return "down", i + 1
					case "C":
						return "right", i + 1
					case "D":
						return "left", i + 1
					case "H":
						return "home", i + 1
					case "F":
						return "end", i + 1
					}
					return "seq:" + seq, i + 1
				}
			}
		}
		return "esc", 1
	}
	switch b[0] {
	case '\r', '\n':
		return "enter", 1
	case 127, 8:
		return "bs", 1
	case 9:
		return "tab", 1
	case 3:
		return "ctrl-c", 1
	case 21:
		return "ctrl-u", 1
	}
	r, sz := utf8.DecodeRune(b)
	return string(r), sz
}

func (s *Sidebar) handlePrompt(k string) {
	p := s.pr
	switch k {
	case "esc", "ctrl-c":
		s.pr, s.queue = nil, nil
		if p.cancel != nil {
			p.cancel()
		}
	case "enter":
		s.pr = nil
		if len(s.queue) > 0 {
			s.pr, s.queue = s.queue[0], s.queue[1:]
		}
		p.submit(string(p.buf))
	case "bs":
		if len(p.buf) > 0 {
			p.buf = p.buf[:len(p.buf)-1]
		}
		if p.live != nil {
			p.live(string(p.buf))
		}
	case "ctrl-u":
		p.buf = nil
		if p.live != nil {
			p.live("")
		}
	default:
		if utf8.RuneCountInString(k) == 1 || !strings.ContainsAny(k, ":") && len(k) <= 4 && k != "up" && k != "down" && k != "left" && k != "right" && k != "tab" && k != "home" && k != "end" {
			p.buf = append(p.buf, []rune(k)...)
			if p.live != nil {
				p.live(string(p.buf))
			}
		}
	}
}

func (s *Sidebar) handleMouse(m string) {
	// m = "b;x;yM"
	f := strings.Split(strings.TrimRight(m, "Mm"), ";")
	if len(f) != 3 || strings.HasSuffix(m, "m") {
		return
	}
	b, _ := strconv.Atoi(f[0])
	y, _ := strconv.Atoi(f[2])
	switch b {
	case 64:
		s.move(-1)
	case 65:
		s.move(1)
	case 0:
		i := y - 1 + s.scroll
		if i >= 0 && i < len(s.rows) && s.rows[i].sel {
			same := i == s.cur
			s.cur = i
			s.onSelect(false)
			if s.rows[i].kind == rMenu {
				s.rows[i].action()
			} else if s.rows[i].kind == rHeader {
				s.handle("enter")
			} else if same || s.rows[i].kind == rHidden {
				s.handle("enter")
			}
		}
	}
}

// toggleGroup collapses/expands a group and keeps the header selected.
func (s *Sidebar) toggleGroup(key string, collapse bool) {
	if collapse {
		s.collapsed[key] = true
	} else {
		delete(s.collapsed, key)
	}
	s.curID, s.curGroup = "", key
	s.build()
}

// collapseHere: ← on an agent collapses its group; on a header it collapses that group.
func (s *Sidebar) collapseHere() {
	if s.cur < 0 || s.cur >= len(s.rows) {
		return
	}
	r := s.rows[s.cur]
	if r.kind == rHeader && r.gkey != "" {
		s.toggleGroup(r.gkey, true)
		return
	}
	if r.kind != rAgent {
		return
	}
	for i := s.cur - 1; i >= 0; i-- { // the nearest group header above
		if h := s.rows[i]; h.kind == rHeader && h.gkey != "" {
			s.toggleGroup(h.gkey, true)
			return
		}
		if s.rows[i].kind == rHeader { // "Needs you" / "Pinned" are not collapsible
			return
		}
	}
}

// toggleAll collapses every group (or expands all when everything is collapsed).
func (s *Sidebar) toggleAll() {
	var keys []string
	for _, d := range s.deck {
		if d.Key != "" {
			keys = append(keys, d.Key)
		}
	}
	all := true
	for _, k := range keys {
		if !s.collapsed[k] {
			all = false
		}
	}
	for _, k := range keys {
		if all {
			delete(s.collapsed, k)
		} else {
			s.collapsed[k] = true
		}
	}
	s.build()
}

// jumpAttention moves the selection to the next/previous agent that needs you (waiting or errored).
func (s *Sidebar) jumpAttention(dir int) {
	n := len(s.rows)
	for i := 1; i <= n; i++ {
		j := ((s.cur+dir*i)%n + n) % n
		if r := s.rows[j]; r.kind == rAgent && needsYou(r.state) {
			s.cur = j
			s.onSelect(false)
			return
		}
	}
	s.flash("nothing needs you")
}

// healSidebarWidth pins this pane back to the configured width (clamped) after a resize squashed it.
func healSidebarWidth(want int) {
	id := os.Getenv("TMUX_PANE")
	if id == "" {
		return
	}
	tw, err := tmux("display-message", "-p", "-t", id, "#{window_width}")
	if err != nil {
		return
	}
	total, _ := strconv.Atoi(strings.TrimSpace(tw))
	if total <= 0 {
		return
	}
	_, _ = tmux("resize-pane", "-t", id, "-x", strconv.Itoa(sidebarCols(want, total)))
}

// items is the merged list with what is hidden marked now.
func (s *Sidebar) items() []elseItem {
	other := s.other
	if other == nil { // no feed yet, or a test that sets the rows only
		other = buildElsewhere(s.loose, s.remote, nil)
	}
	hid := map[string]bool{}
	for _, h := range s.hidden {
		if h.SID != "" {
			hid[h.key()] = true
		}
	}
	out := slices.Clone(other)
	for i := range out {
		out[i].Hidden = hid[out[i].hiddenEnt().key()]
	}
	return out
}

func elseKey(it elseItem) string { return it.rawHost + "|" + it.Ref }

func hiddenRowKey(r row) string {
	if r.item.Ref != "" {
		return elseKey(r.item)
	}
	return hiddenKey(r.pane)
}

// elseRow: name, then kind, place and host; the state comes first so a narrow sidebar does not cut it off.
func elseRow(it elseItem, kind rowKind) row {
	st, mark := Idle, ""
	switch it.Status {
	case "busy":
		st = Working
	case "waiting":
		st, mark = Waiting, fgAmber+"waiting for you "
	}
	if it.CopyOf != "" {
		mark = fgHint + secondCopy + " "
	}
	sub := it.Kind + " · " + elseWhere(it) + " · " + it.Host
	return row{kind: kind, text: mark + fgText + it.Name + "  " + fgHint + sub, state: st, item: it, sel: true}
}

// openView opens a project's conversation: its thread when known.
func (s *Sidebar) openView(it elseItem) {
	u := it.ProjectURL
	if u == "" {
		u = it.URL
	}
	if u == "" {
		s.flash("✗ " + it.Why)
		return
	}
	if err := openURL(u); err != nil {
		s.flash("✗ cannot open the browser: " + u)
		return
	}
	s.flash("opening " + it.Name)
}

// askContinue asks in the footer; only y continues.
func (s *Sidebar) askContinue(it elseItem) {
	if it.Why != "" {
		s.flash("✗ " + it.Why)
		return
	}
	s.contAsk, s.msgUntil = &it, time.Time{}
}

func (s *Sidebar) handleContinue(k string) {
	it := *s.contAsk
	s.contAsk = nil
	if k != "y" && k != "Y" {
		s.flash("✓ nothing changed")
		return
	}
	s.flash("… continuing " + it.Name)
	ch := s.protCh
	go func() {
		res, err := continueItem(s.cfg, it, "")
		ch <- protectDone{protectResult{Name: res.Name, PaneID: res.paneID}, err}
	}()
}

func (s *Sidebar) protected(d protectDone) {
	if d.err != nil {
		s.flash("✗ " + d.err.Error())
		return
	}
	if d.res.PaneID != "" && !strings.Contains(d.res.Name, "/") {
		s.started(d.res.PaneID, "continued → "+d.res.Name, nil)
		return
	}
	s.flash("✓ continued → " + d.res.Name)
}

// displayGroupLabel is the sidebar's plain-language host label: the " · tmux" marker (kept in the
// watch JSON group) shows as " · protected".
func displayGroupLabel(l string) string {
	if h, ok := strings.CutSuffix(l, " · tmux"); ok {
		return h + " · protected"
	}
	return l
}
