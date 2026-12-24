package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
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
	rLoose  // Claude session outside tmux (AC-PROTECT): enter / T protects it
	rRemote // session started from Claude (AC-RC): enter opens it in the browser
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
	loose  looseRow
	remote remoteRow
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
	curLoose  string          // ref of the selected loose row
	protCh    chan protectDone
	remote    []remoteRow // sessions started from Claude (AC-RC)
	curRemote string      // bridge id of the selected remote row
}

type feedSnap struct {
	loose  []looseRow
	remote []remoteRow
}

type protectDone struct {
	res protectResult
	err error
}

func runSidebar(cfg Config) int {
	// AC29: stay small — collect garbage early and keep a soft ceiling on the heap.
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(24 << 20)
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

	s := &Sidebar{cfg: cfg, states: map[string]State{}, ctxs: map[string]Ctx{}, tr: newTracker(), lastDir: cwd(), collapsed: map[string]bool{}}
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
	anim := time.NewTicker(120 * time.Millisecond)
	defer anim.Stop()
	extCh := make(chan extSnap, 1)
	looseCh := make(chan feedSnap, 1)
	s.protCh = make(chan protectDone, 1)
	lf := &looseFeed{}
	go lf.loop(func() {
		select {
		case looseCh <- feedSnap{lf.snapshot(), lf.remoteSnapshot()}:
		default:
		}
	})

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
			if s.w < 24 { // squashed by a proportional shrink: do not rely on the hook alone
				healSidebarWidth(cfg.SidebarWidth)
			}
			s.build()
		case <-tick.C:
			s.refresh()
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
			s.loose, s.remote = l.loose, l.remote
			s.build()
		case d := <-s.protCh:
			s.protected(d)
		case <-anim.C:
			if reducedMotion() || !s.anyWorking() {
				continue
			}
			s.frame++
			s.build()
		}
		s.draw()
	}
	return 0
}

// pollExternal watches tmux sessions tade did not start (this Mac + SSH hosts) off the UI thread.
func pollExternal(cfg Config, ch chan<- extSnap) {
	tr := newTracker()
	for {
		ps := discoverAll(false)
		st := map[string]State{}
		cx := map[string]Ctx{}
		tl := map[string]string{}
		now := time.Now()
		for i, state := range tr.Poll(ps, cfg, now) {
			st[ps[i].key()] = state
		}
		tr.RefreshCtx(ps, now, false)
		for _, p := range ps {
			cx[p.key()] = tr.Ctx(p)
			tl[p.key()] = tr.Tail(p)
		}
		select {
		case ch <- extSnap{ps, st, cx, tl}:
		default:
		}
		time.Sleep(3 * time.Second)
	}
}

// stateOf is the shown state of a pane: a server pane with a busy session is Working (AC-RC).
func (s *Sidebar) stateOf(p Pane, busy map[string]bool) State {
	return parentState(p, s.states[p.key()], busy)
}

func (s *Sidebar) anyWorking() bool {
	for _, r := range s.remote {
		if r.Status == "busy" {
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
	s.shown = st
	all, _ := listPanes()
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

func (s *Sidebar) all() []Pane { return append(append([]Pane{}, s.panes...), s.ext...) }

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
	items := s.deckItems()
	head := bold + fgText + " " + deckHeader(withRemoteTotals(totalsOf(items), s.remote), s.w-2) + reset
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
	loose := visibleLoose(s.loose, s.remote)
	looseDone := (len(loose) == 0 && len(s.remote) == 0) || s.filter != ""
	addRemote := func() {
		if len(s.remote) == 0 {
			return
		}
		rows = append(rows, s.gap(len(rows) > 1)...)
		arrow := "▾ "
		if s.collapsed["remote"] {
			arrow = "▸ "
		}
		rows = append(rows, row{kind: rHeader, text: fgHint + arrow + fmt.Sprintf("FROM CLAUDE (%d)", len(s.remote)), gkey: "remote", sel: true})
		if s.collapsed["remote"] {
			return
		}
		for _, r := range s.remote {
			st, mark := Idle, ""
			switch r.Status {
			case "busy":
				st = Working
			case "waiting": // in words, and first, so a narrow sidebar does not cut them off
				st, mark = Waiting, fgAmber+"waiting for you "
			}
			if r.CopyOf != "" {
				mark = fgHint + secondCopy + " "
			}
			sub := r.Host
			if d := rcFolder(r.Cwd); d != "" {
				sub += " · " + d
			}
			rows = append(rows, row{kind: rRemote, text: mark + fgText + r.Name + "  " + fgHint + sub, state: st, remote: r, sel: true})
		}
	}
	addNotProtected := func() {
		if len(loose) == 0 {
			return
		}
		rows = append(rows, s.gap(len(rows) > 1)...)
		arrow := "▾ "
		if s.collapsed["loose"] {
			arrow = "▸ "
		}
		rows = append(rows, row{kind: rHeader, text: fgAmber + arrow + fmt.Sprintf("NOT PROTECTED (%d)", len(loose)), gkey: "loose", sel: true})
		if s.collapsed["loose"] {
			return
		}
		for _, l := range loose {
			txt := fgText + l.Name + "  " + fgHint + l.Host + " · " + looseReason(l)
			rows = append(rows, row{kind: rLoose, text: txt, loose: l, sel: true})
		}
	}
	addLoose := func() {
		looseDone = true
		addNotProtected()
		addRemote()
	}
	for _, d := range s.deck {
		if !looseDone && (d.Kind == dkPin || d.Kind == dkHost || d.Kind == dkProj) {
			addLoose()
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
	if !looseDone {
		addLoose()
	}
	if len(items) == 0 && len(loose) == 0 && len(s.remote) == 0 {
		rows = append(rows, row{}, row{text: fgHint + "  No agents yet. Press n to start one,"}, row{text: fgHint + "  or L to link your running sessions."})
	} else if len(s.deck) == 0 {
		rows = append(rows, row{}, row{text: fgHint + "  No agent matches the filter."})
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
		case r.kind == rHeader && r.gkey != "" && s.curID == "" && s.curLoose == "" && s.curRemote == "" && s.curGroup != "" && r.gkey == s.curGroup:
			idx = i
		case r.kind == rLoose && s.curID == "" && s.curLoose != "" && r.loose.Ref == s.curLoose:
			idx = i
		case r.kind == rRemote && s.curID == "" && s.curRemote != "" && r.remote.BridgeID == s.curRemote:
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
	s.curLoose, s.curRemote = "", ""
	if r.kind == rRemote {
		s.curID, s.curGroup, s.curRemote = "", "", r.remote.BridgeID
		return
	}
	if r.kind == rLoose {
		s.curID, s.curGroup, s.curLoose = "", "", r.loose.Ref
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
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rHeader && s.rows[s.cur].gkey != "" {
			s.toggleGroup(s.rows[s.cur].gkey, !s.collapsed[s.rows[s.cur].gkey])
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rLoose {
			s.askProtect(s.rows[s.cur].loose)
			return
		}
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rRemote {
			s.openRemote(s.rows[s.cur].remote)
			return
		}
		if _, ok := s.selected(); ok {
			s.onSelect(true)
			if s.shown != "" {
				_ = show(s.shown, true)
			}
		}
	case "T":
		if s.cur < len(s.rows) && s.rows[s.cur].kind == rLoose {
			s.askProtect(s.rows[s.cur].loose)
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
		if p, ok := s.selected(); ok {
			if p.Ext {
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
				return
			}
			s.ask("kill "+p.Name+"?  y/N", "", func(a string) {
				if strings.HasPrefix(strings.ToLower(a), "y") {
					err := killAgent(p)
					s.shown, s.curID = "", ""
					var kept *keptTree
					if errors.As(err, &kept) {
						s.flash(keptFlash(kept.tree, s.w))
					} else {
						s.flash("✓ killed " + p.Name)
					}
					s.refresh()
				}
			})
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
		_, _ = tmux("detach-client")
	}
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
		var txt string
		switch r.kind {
		case rMenu:
			key := fgHint + r.key
			txt = bar + " " + fit(bg+strings.ReplaceAll(r.text, reset, reset+bg), w-5) + bg + " " + key
		case rAgent:
			g := glyph(r.state, s.frame)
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
		case rRemote:
			txt = bar + glyph(r.state, s.frame) + " " + fit(bg+strings.ReplaceAll(r.text, reset, reset+bg), w-4)
		case rLoose:
			txt = bar + fgAmber + "⚠ " + fit(bg+strings.ReplaceAll(r.text, reset, reset+bg), w-4)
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
		if s.cur >= 0 && s.cur < len(s.rows) && s.rows[s.cur].kind == rLoose {
			hc.Loose = true
		} else if s.cur >= 0 && s.cur < len(s.rows) && s.rows[s.cur].kind == rRemote {
			hc.Remote = true
		} else if p, ok := s.selected(); ok {
			hc.Agent, hc.Ext = true, p.Ext
		} else if s.cur >= 0 && s.cur < len(s.rows) && s.rows[s.cur].kind == rHeader {
			hc.Group = true
		}
		b.WriteString(line(bgPanel, fgHint+" "+footerHints(hc, w-1)))
	}
	os.Stdout.WriteString(b.String())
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
			} else if same {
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

// openRemote opens the conversation of a remote row in the browser.
func (s *Sidebar) openRemote(r remoteRow) {
	if !isBridgeID(r.BridgeID) {
		return
	}
	if err := openURL(rcURLBase + r.BridgeID); err != nil {
		s.flash("✗ cannot open the browser: " + rcURLBase + r.BridgeID)
		return
	}
	s.flash("opening " + r.Name)
}

// askProtect confirms in the footer, then runs `protect` off the UI thread.
func (s *Sidebar) askProtect(l looseRow) {
	if l.Self {
		s.flash("✗ cannot protect the session that runs this command")
		return
	}
	label := "protect " + l.Name + "? original stops  [y/N]"
	if !l.Alive {
		label = "resume " + l.Name + " so it keeps running after the window closes?  [y/N]"
	} else if l.Entrypoint == "claude-desktop" {
		label = "protect " + l.Name + "? original stops; close it in Claude desktop too  [y/N]"
	}
	s.ask(label, "", func(a string) {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "y" && a != "yes" {
			return
		}
		s.flash("… protecting " + l.Name)
		ch := s.protCh
		go func() {
			res, err := runProtect(s.cfg, l.Ref, l.rawHost, true, io.Discard)
			ch <- protectDone{res, err}
		}()
	})
}

func (s *Sidebar) protected(d protectDone) {
	if d.err != nil {
		s.flash("✗ " + d.err.Error())
		return
	}
	if d.res.PaneID != "" && !strings.Contains(d.res.Name, "/") {
		s.started(d.res.PaneID, "protected → "+d.res.Name, nil)
		return
	}
	s.flash("✓ protected → " + d.res.Name)
}

// displayGroupLabel is the sidebar's plain-language host label: the " · tmux" marker (kept in the
// watch JSON group) shows as " · protected".
func displayGroupLabel(l string) string {
	if h, ok := strings.CutSuffix(l, " · tmux"); ok {
		return h + " · protected"
	}
	return l
}
