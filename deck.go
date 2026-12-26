package main

// AC30 "scale": pure functions that order, group, filter and summarise agents so that 20–50 agents
// (across machines) stay manageable at a glance. No tmux, no I/O: the sidebar and `tade watch` both use them.

import (
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
)

// deckAgent is what the deck needs to know about one agent.
type deckAgent struct {
	Pane  Pane
	State State
	Ctx   Ctx
}

// attnRank: 0 = needs you (waiting / errored), 1 = working, 2 = idle / done.
func attnRank(st State) int {
	switch st {
	case Waiting, Errored:
		return 0
	case Working:
		return 1
	}
	return 2
}

func attnName(st State) string { return [...]string{"needs_you", "working", "idle"}[attnRank(st)] }

func needsYou(st State) bool { return attnRank(st) == 0 }

// attnOrder is the fine order inside one attention rank: waiting, errored, working, idle, done.
func attnOrder(st State) int {
	switch st {
	case Waiting:
		return 0
	case Errored:
		return 1
	case Working:
		return 2
	case Idle:
		return 3
	}
	return 4
}

// sortAttention orders agents attention-first (stable; ties by name).
func sortAttention(items []deckAgent) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if oa, ob := attnOrder(a.State), attnOrder(b.State); oa != ob {
			return oa < ob
		}
		return a.Pane.Name < b.Pane.Name
	})
}

// hostGroupOf names the machine group of a pane: tade's own agents are "local"; linked tmux sessions
// are "<host> · tmux" (so this Mac's linked sessions stay apart from the agents tade started).
func hostGroupOf(p Pane) (key, label string) {
	if !p.Ext {
		return "local", "local"
	}
	h := hostLabel(p.Host)
	return "ext:" + h, h + " · tmux"
}

// projectOf is the cwd basename (the project) of an agent.
func projectOf(p Pane) string {
	for _, d := range []string{p.Dir, p.Project} {
		if d == "" || strings.HasSuffix(d, " · tmux") {
			continue
		}
		if b := filepath.Base(d); b != "." && b != "/" {
			return b
		}
	}
	if p.Session != "" {
		return p.Session
	}
	return "(none)"
}

// groupPath is the compact "host/project" label carried in `tade watch` JSON.
func groupPath(p Pane) string {
	_, hl := hostGroupOf(p)
	hl = strings.TrimSuffix(hl, " · tmux")
	return hl + "/" + projectOf(p)
}

// matchFilter: every space-separated token must occur in name, project, kind, host, role, model or title.
func matchFilter(a deckAgent, filter string) bool {
	f := strings.ToLower(strings.TrimSpace(filter))
	if f == "" {
		return true
	}
	p := a.Pane
	hay := strings.ToLower(strings.Join([]string{p.Name, projectOf(p), p.Kind, hostLabel(p.Host), p.Role, p.Model, p.Title}, " "))
	for _, tok := range strings.Fields(f) {
		if !strings.Contains(hay, tok) {
			return false
		}
	}
	return true
}

type deckTotals struct {
	Agents, Waiting, Errored, Working, Idle int
	Cost                                    float64
}

func totalsOf(items []deckAgent) deckTotals {
	var t deckTotals
	for _, a := range items {
		t.Agents++
		switch a.State {
		case Waiting:
			t.Waiting++
		case Errored:
			t.Errored++
		case Working:
			t.Working++
		default:
			t.Idle++
		}
		if a.Ctx.Cost > 0 {
			t.Cost += a.Ctx.Cost
		}
	}
	return t
}

func fmtMoney(c float64) string {
	switch {
	case c >= 100:
		return fmt.Sprintf("$%d", int(math.Round(c)))
	case c >= 0.005:
		return fmt.Sprintf("$%.1f", c)
	}
	return "$0"
}

// deckHeader is the one-line totals header. Wide: words; narrow: glyph + count.
// The $ is the sum of the session costs of the listed agents (Ctx.Cost).
func deckHeader(t deckTotals, w int) string {
	if w >= 44 {
		s := fmt.Sprintf("tade %d agents · %d waiting · %d working", t.Agents, t.Waiting, t.Working)
		if t.Errored > 0 {
			s += fmt.Sprintf(" · %d error", t.Errored)
		}
		return s + " · " + fmtMoney(t.Cost)
	}
	s := fmt.Sprintf("tade %d  ◆%d ●%d", t.Agents, t.Waiting, t.Working)
	if t.Errored > 0 {
		s += fmt.Sprintf(" ✗%d", t.Errored)
	}
	if t.Cost > 0 {
		s += " " + fmtMoney(t.Cost)
	}
	return s
}

// deckRow kinds.
const (
	dkNeeds = "needs" // pinned "Needs you (N)" header
	dkPin   = "pin"
	dkHost  = "host"
	dkProj  = "proj"
	dkAgent = "agent"
)

type deckRow struct {
	Kind      string
	Key       string // group key (collapse toggle) for host/proj rows
	Label     string
	Indent    int
	Count     int
	Waiting   int
	Working   int
	Errored   int
	Collapsed bool
	Agent     *deckAgent
}

// groupHeaderText: "mini · tmux · 12 · ◆3 waiting ●4 working ✗1 error": count, then every non-zero
// state as symbol + number + short word (never colour alone).
func groupHeaderText(label string, count, waiting, working, errored int) string {
	s := fmt.Sprintf("%s · %d", label, count)
	var parts []string
	if waiting > 0 {
		parts = append(parts, fmt.Sprintf("◆%d waiting", waiting))
	}
	if working > 0 {
		parts = append(parts, fmt.Sprintf("●%d working", working))
	}
	if errored > 0 {
		parts = append(parts, fmt.Sprintf("✗%d error", errored))
	}
	if len(parts) > 0 {
		s += " · " + strings.Join(parts, " ")
	}
	return s
}

// hintCtx says what the footer hint bar should adapt to.
type hintCtx struct {
	Agent, Ext, Group, Filter, Menu, Loose, Remote bool
}

type hintItem struct {
	text string
	must bool
}

// footerHints builds the one-line key hint for the bottom of the sidebar. The winning keys
// (a next, ␣ reply, / filter, n new) are always present; the optional ones are dropped from the
// end until the line fits in w cells.
func footerHints(c hintCtx, w int) string {
	items := []hintItem{{"a next", true}}
	if !c.Group && !c.Loose && !c.Remote {
		items = append(items, hintItem{"␣ reply", true})
	}
	items = append(items, hintItem{"/ filter", true}, hintItem{"n new", true})
	switch {
	case c.Remote:
		items = append(items, hintItem{"↵ open", true})
	case c.Loose:
		items = append(items, hintItem{"↵ continue", true})
	case c.Group:
		items = append(items, hintItem{"↵ fold", false}, hintItem{"z all", false})
	case c.Agent && c.Ext:
		items = append(items, hintItem{"↵ attach", false}, hintItem{"x close", false})
	case c.Agent:
		items = append(items, hintItem{"↵ open", false}, hintItem{"x close", false})
	default:
		items = append(items, hintItem{"↵ select", false})
	}
	if c.Filter {
		items = append(items, hintItem{"esc clear", false})
	}
	items = append(items, hintItem{"? menu", false}, hintItem{"D H", false}, hintItem{"q detach", false})
	for n := len(items); n >= 0; n-- {
		var parts []string
		for i, it := range items {
			if i < n || it.must {
				parts = append(parts, it.text)
			}
		}
		s := strings.Join(parts, "  ")
		if displayWidth(s)+1 <= w {
			return s
		}
	}
	// still too wide: only the must-haves, shortest form
	return "a next ␣ reply / filter n new"
}

// ---- prompt-aware reply ----

// promptOpt is one answer the user can send with a single key.
type promptOpt struct {
	Key   string // key that picks it: "y", "n", "1".."9"
	Label string
	Send  string // text typed into the pane
	Enter bool   // press Enter after it (y/n prompts); numbered menus take the digit alone
}

var (
	ynRe       = lazyRe(`(?i)[\[(]\s*y\s*/\s*n\s*[\])]`)
	menuLineRe = lazyRe(`^\s*(?:[❯>›»]\s*)?(\d)[.)]\s+(\S.*)$`)
	boxRe      = lazyRe(`^[\s│┃║|╭╮╰╯─]+|[\s│┃║|╭╮╰╯─]+$`)
)

// cleanLine strips box-drawing borders and surrounding blanks from a captured line.
func cleanLine(l string) string { return boxRe().ReplaceAllString(l, "") }

// parsePromptOptions reads the tail of a pane and returns the one-key answers it offers:
// [y/n] / (y/N) questions, or a numbered menu such as Claude Code's
// "❯ 1. Yes / 2. Yes, and don't ask again / 3. No". Nil when the pane offers neither.
func parsePromptOptions(tailText string) []promptOpt {
	lines := strings.Split(strings.TrimRight(tailText, "\n "), "\n")
	var menu []promptOpt
	seen := map[string]bool{}
	for i := len(lines) - 1; i >= 0; i-- {
		l := cleanLine(lines[i])
		if l == "" {
			continue
		}
		if m := menuLineRe().FindStringSubmatch(l); m != nil {
			if !seen[m[1]] {
				seen[m[1]] = true
				menu = append([]promptOpt{{Key: m[1], Label: strings.TrimSpace(m[2]), Send: m[1]}}, menu...)
			}
			continue
		}
		if len(menu) > 0 {
			// a non-option line above the menu (the question) or an unrelated line: stop
			if len(menu) >= 2 {
				return menu
			}
			menu = nil
		}
		if ynRe().MatchString(l) {
			return []promptOpt{{Key: "y", Label: "yes", Send: "y", Enter: true}, {Key: "n", Label: "no", Send: "n", Enter: true}}
		}
	}
	if len(menu) >= 2 {
		return menu
	}
	return nil
}

// promptLine picks the line worth showing under a Needs-you row: the last line that looks like a
// question (the same patterns that flagged the agent), else the last non-empty line; box borders
// stripped, whitespace collapsed.
func promptLine(tailText string) string {
	lines := strings.Split(strings.TrimRight(tailText, "\n "), "\n")
	last := ""
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.Join(strings.Fields(cleanLine(lines[i])), " ")
		if l == "" {
			continue
		}
		if last == "" {
			last = l
		}
		if menuLineRe().MatchString(l) {
			continue
		}
		for _, r := range waitingRes() {
			if r.MatchString(l) {
				return l
			}
		}
	}
	return last
}

// replyHint renders the inline options: "y yes  n no" / "1 Yes  2 Yes, and don't…  3 No".
func replyHint(opts []promptOpt, w int) string {
	var parts []string
	for _, o := range opts {
		parts = append(parts, o.Key+" "+o.Label)
	}
	s := strings.Join(parts, "  ")
	tailKeys := "  ␣ type  esc"
	if displayWidth(s+tailKeys)+1 <= w {
		return s + tailKeys
	}
	return s
}

type deckOpts struct {
	HideIdle  bool // list only agents that need you / work / are pinned (headers keep full counts)
	Filter    string
	Project   string // exact Pane.Project, "" = all
	Collapsed map[string]bool
}

func counts(items []deckAgent) (wait, work, errc int) {
	for _, a := range items {
		switch a.State {
		case Waiting:
			wait++
		case Working:
			work++
		case Errored:
			errc++
		}
	}
	return
}

// buildDeck turns agents into the ordered rows of the sidebar:
//
//	Needs you (N)      ← waiting/errored agents of every host, pinned on top
//	Pinned             ← pinned agents that do not need you
//	HOST · n · k waiting   (only when there is more than one machine group)
//	  PROJECT · n · k waiting
//	    agent rows, working first, then idle
//
// Collapsed groups keep their header (with counts) and drop their agents.
func buildDeck(all []deckAgent, o deckOpts) []deckRow {
	var items []deckAgent
	for _, a := range all {
		if o.Project != "" && a.Pane.Project != o.Project {
			continue
		}
		if matchFilter(a, o.Filter) {
			items = append(items, a)
		}
	}
	sortAttention(items)
	var rows []deckRow
	add := func(a deckAgent, indent int) {
		ag := a
		rows = append(rows, deckRow{Kind: dkAgent, Agent: &ag, Indent: indent, Label: a.Pane.Name})
	}
	var attn, pinned, rest []deckAgent
	for _, a := range items {
		switch {
		case needsYou(a.State):
			attn = append(attn, a)
		case a.Pane.Pinned:
			pinned = append(pinned, a)
		default:
			rest = append(rest, a)
		}
	}
	if len(attn) > 0 {
		rows = append(rows, deckRow{Kind: dkNeeds, Label: fmt.Sprintf("Needs you (%d)", len(attn)), Count: len(attn)})
		for _, a := range attn {
			add(a, 0)
		}
	}
	if len(pinned) > 0 {
		rows = append(rows, deckRow{Kind: dkPin, Label: "Pinned", Count: len(pinned)})
		for _, a := range pinned {
			add(a, 0)
		}
	}
	// group by host, then project; headers count every agent of the group (incl. those listed above)
	type pg struct {
		key, label string
		items, all []deckAgent
	}
	type hg struct {
		key, label string
		ext        bool
		projs      map[string]*pg
		order      []string
		all        []deckAgent
	}
	hosts := map[string]*hg{}
	var horder []string
	place := func(a deckAgent, listed bool) {
		hk, hl := hostGroupOf(a.Pane)
		h := hosts[hk]
		if h == nil {
			h = &hg{key: hk, label: hl, ext: a.Pane.Ext, projs: map[string]*pg{}}
			hosts[hk] = h
			horder = append(horder, hk)
		}
		pn := projectOf(a.Pane)
		p := h.projs[pn]
		if p == nil {
			p = &pg{key: hk + "/" + pn, label: pn}
			h.projs[pn] = p
			h.order = append(h.order, pn)
		}
		h.all = append(h.all, a)
		p.all = append(p.all, a)
		if listed {
			p.items = append(p.items, a)
		}
	}
	for _, a := range attn {
		place(a, false)
	}
	for _, a := range pinned {
		place(a, false)
	}
	for _, a := range rest {
		place(a, !(o.HideIdle && attnRank(a.State) == 2))
	}
	// groups with something that needs you first, then local before remote, then by name
	best := func(as []deckAgent) int {
		b := 9
		for _, a := range as {
			if r := attnRank(a.State); r < b {
				b = r
			}
		}
		return b
	}
	sort.SliceStable(horder, func(i, j int) bool {
		a, b := hosts[horder[i]], hosts[horder[j]]
		if ra, rb := best(a.all), best(b.all); ra != rb {
			return ra < rb
		}
		if a.key != b.key && (a.key == "local" || b.key == "local") {
			return a.key == "local"
		}
		return a.label < b.label
	})
	showHost := len(hosts) > 1
	for _, hk := range horder {
		h := hosts[hk]
		showHost := showHost || h.ext
		pind := 0
		if showHost {
			w, k, e := counts(h.all)
			col := o.Collapsed[h.key]
			rows = append(rows, deckRow{Kind: dkHost, Key: h.key, Label: h.label, Count: len(h.all), Waiting: w, Working: k, Errored: e, Collapsed: col})
			if col {
				continue
			}
			pind = 1
		}
		sort.SliceStable(h.order, func(i, j int) bool {
			a, b := h.projs[h.order[i]], h.projs[h.order[j]]
			if ra, rb := best(a.all), best(b.all); ra != rb {
				return ra < rb
			}
			return a.label < b.label
		})
		for _, pn := range h.order {
			p := h.projs[pn]
			if len(p.items) == 0 {
				continue
			}
			w, k, e := counts(p.all)
			col := o.Collapsed[p.key]
			rows = append(rows, deckRow{Kind: dkProj, Key: p.key, Label: p.label, Indent: pind, Count: len(p.all), Waiting: w, Working: k, Errored: e, Collapsed: col})
			if col {
				continue
			}
			for _, a := range p.items {
				add(a, pind)
			}
		}
	}
	return rows
}

// deckRight is the compact right-hand cell of an agent row: ctx% bar, percent, cost, degrading with width.
// "▓▓▓░ 62% $12" → "62% $12" → "62%" → "".
func deckRight(c Ctx, avail int) string {
	pct, cost := "", fmtCostShort(c)
	col := fgMuted
	if c.Pct >= 0 {
		pct = fmtPct(c)
		switch {
		case c.Pct > 80:
			col, pct = fgRed, pct+"!"
		case c.Pct >= 60:
			col = fgAmber
		}
	}
	var cands []string
	if pct != "" {
		cands = append(cands, col+ctxBar(c.Pct, 4)+" "+pct+fgHint+costSuffix(cost), col+pct+fgHint+costSuffix(cost), col+pct)
	} else if cost != "" {
		cands = append(cands, fgHint+cost)
	}
	for _, s := range cands {
		if displayWidth(s) <= avail {
			return s
		}
	}
	return ""
}

func costSuffix(c string) string {
	if c == "" {
		return ""
	}
	return " " + c
}

// tmuxCalls counts tmux invocations of this process (tests assert that a refresh is O(1) in agents).
var tmuxCalls atomic.Int64

// agentOnPath is one line of `tade doctor`: which agent CLI is installed (Path != "").
type agentOnPath struct{ Kind, Bin, Path string }

// agentsOnPath looks every configured agent kind (built-ins + ~/.tade/config.json) up on PATH, sorted by kind.
func agentsOnPath(cfg Config) []agentOnPath {
	var out []agentOnPath
	for k, d := range cfg.Agents {
		if len(d.Cmd) == 0 {
			continue
		}
		a := agentOnPath{Kind: k, Bin: d.Cmd[0]}
		if p, err := exec.LookPath(a.Bin); err == nil {
			a.Path = p
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}
