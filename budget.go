package main

// AC34 — cost budgets: a daily ledger of spend per agent, 80%/100% alerts, optional blocking of new work.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------- config (own decode of TADE_HOME/config.json; config.go is not touched) ----------

type BudgetCfg struct {
	Daily    float64            `json:"daily,omitempty"`
	PerAgent map[string]float64 `json:"per_agent,omitempty"`
	Action   string             `json:"action,omitempty"` // warn (default) | block
}

type tgCfg struct {
	Allow    []int64 `json:"allow,omitempty"`
	APIBase  string  `json:"api_base,omitempty"`
	Backoff  string  `json:"backoff,omitempty"`
	PollSecs int     `json:"poll_timeout,omitempty"`
}

type BridgeCfg struct {
	Telegram        tgCfg `json:"telegram"`
	AllowLinkedSend bool  `json:"allow_linked_send,omitempty"`
}

type WebCfg struct {
	AllowLinkedSend bool `json:"allow_linked_send,omitempty"`
}

type extraCfg struct {
	Budgets BudgetCfg `json:"budgets"`
	Bridge  BridgeCfg `json:"bridge"`
	Web     WebCfg    `json:"web"`
}

func loadExtraCfg() extraCfg {
	var e extraCfg
	if b, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(b, &e)
	}
	return e
}

func (b BudgetCfg) configured() bool { return b.Daily > 0 || len(b.PerAgent) > 0 }
func (b BudgetCfg) blocking() bool   { return b.Action == "block" }

// saveBudgetCfg rewrites config.json's "budgets" key only, preserving everything else.
func saveBudgetCfg(b BudgetCfg) error {
	raw := map[string]json.RawMessage{}
	if data, err := os.ReadFile(configPath()); err == nil {
		if err := json.Unmarshal(data, &raw); err != nil {
			return fmt.Errorf("config.json is not valid JSON: %v", err)
		}
	}
	nb, _ := json.Marshal(b)
	raw["budgets"] = nb
	out, _ := json.MarshalIndent(raw, "", "  ")
	if err := os.MkdirAll(filepath.Dir(configPath()), 0o700); err != nil {
		return err
	}
	return atomicWrite(configPath(), out, 0o600)
}

func atomicWrite(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------- ledger ----------

const ledgerKeepDays = 30

type ledgerEntry struct {
	Spent float64 `json:"spent"`
	Last  float64 `json:"last"` // last cumulative session cost seen (to turn totals into deltas)
	Kind  string  `json:"kind,omitempty"`
	Ext   bool    `json:"ext,omitempty"`
}

type ledgerDay struct {
	Agents  map[string]*ledgerEntry `json:"agents"`
	Alerted map[string]bool         `json:"alerted,omitempty"`
}

type ledger struct {
	Days map[string]*ledgerDay `json:"days"`
}

func ledgerPath() string { return filepath.Join(homeDir(), "budget.json") }

func dayKey(t time.Time) string { return t.Format("2006-01-02") }

func loadLedger() *ledger {
	l := &ledger{Days: map[string]*ledgerDay{}}
	if b, err := os.ReadFile(ledgerPath()); err == nil {
		_ = json.Unmarshal(b, l)
	}
	if l.Days == nil {
		l.Days = map[string]*ledgerDay{}
	}
	return l
}

func (l *ledger) save() error {
	_ = os.MkdirAll(filepath.Dir(ledgerPath()), 0o700)
	b, _ := json.Marshal(l)
	return atomicWrite(ledgerPath(), b, 0o600)
}

func (l *ledger) day(k string) *ledgerDay {
	d := l.Days[k]
	if d == nil {
		d = &ledgerDay{Agents: map[string]*ledgerEntry{}, Alerted: map[string]bool{}}
		l.Days[k] = d
	}
	if d.Agents == nil {
		d.Agents = map[string]*ledgerEntry{}
	}
	if d.Alerted == nil {
		d.Alerted = map[string]bool{}
	}
	return d
}

// prune drops days older than ledgerKeepDays before today. Returns true if anything was removed.
func (l *ledger) prune(now time.Time) bool {
	cut := dayKey(now.AddDate(0, 0, -ledgerKeepDays))
	ch := false
	for k := range l.Days {
		if k < cut {
			delete(l.Days, k)
			ch = true
		}
	}
	return ch
}

// observe folds one session's cumulative cost into today's spend. Returns true if the ledger changed.
func (l *ledger) observe(now time.Time, name, kind string, ext bool, cost float64) bool {
	if cost < 0 || name == "" {
		return false
	}
	today := dayKey(now)
	d := l.day(today)
	e := d.Agents[name]
	if e == nil {
		e = &ledgerEntry{Kind: kind, Ext: ext}
		d.Agents[name] = e
		prev, found := "", (*ledgerEntry)(nil)
		for k, od := range l.Days { // newest earlier day that knew this agent
			if k < today && od.Agents[name] != nil && k > prev {
				prev, found = k, od.Agents[name]
			}
		}
		switch {
		case found != nil:
			e.Last = found.Last
		case ext:
			e.Last = cost // linked session with unknown history: count only what it spends from now on
			return true
		}
	}
	e.Kind, e.Ext = kind, ext
	switch {
	case cost > e.Last+1e-9:
		e.Spent += cost - e.Last
		e.Last = cost
		return true
	case cost < e.Last-1e-9: // a new process / session: its cost restarted from zero
		e.Spent += cost
		e.Last = cost
		return true
	}
	return false
}

// addSpend records spend that has no session cost counter (e.g. a headless -p run).
func (l *ledger) addSpend(now time.Time, name, kind string, amount float64) {
	if amount <= 0 {
		return
	}
	d := l.day(dayKey(now))
	e := d.Agents[name]
	if e == nil {
		e = &ledgerEntry{Kind: kind}
		d.Agents[name] = e
	}
	e.Spent += amount
}

// ---------- status ----------

type BudgetLine struct {
	Key   string  `json:"key"`
	Spent float64 `json:"spent"`
	Limit float64 `json:"limit"`
	Pct   float64 `json:"pct"`
}

type BudgetStatus struct {
	Day    string       `json:"day"`
	Spent  float64      `json:"spent"`
	Limit  float64      `json:"limit"`
	Pct    float64      `json:"pct"`
	Action string       `json:"action"`
	Agents []BudgetLine `json:"agents,omitempty"` // per-agent/kind limits
	Spend  []BudgetLine `json:"spend,omitempty"`  // today's spend per agent (no limit)
}

func budPct(spent, limit float64) float64 {
	if limit <= 0 {
		return 0
	}
	return spent / limit * 100
}

func computeBudget(cfg BudgetCfg, l *ledger, now time.Time) BudgetStatus {
	day := dayKey(now)
	st := BudgetStatus{Day: day, Limit: cfg.Daily, Action: cfg.Action}
	if st.Action == "" {
		st.Action = "warn"
	}
	d := l.Days[day]
	if d == nil {
		d = &ledgerDay{}
	}
	for n, e := range d.Agents {
		st.Spent += e.Spent
		st.Spend = append(st.Spend, BudgetLine{Key: n, Spent: e.Spent})
	}
	sort.Slice(st.Spend, func(i, j int) bool { return st.Spend[i].Spent > st.Spend[j].Spent })
	st.Pct = budPct(st.Spent, st.Limit)
	keys := make([]string, 0, len(cfg.PerAgent))
	for k := range cfg.PerAgent {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var sp float64
		if e, ok := d.Agents[k]; ok {
			sp = e.Spent
		} else {
			for _, e := range d.Agents {
				if e.Kind == k {
					sp += e.Spent
				}
			}
		}
		lim := cfg.PerAgent[k]
		st.Agents = append(st.Agents, BudgetLine{Key: k, Spent: sp, Limit: lim, Pct: budPct(sp, lim)})
	}
	return st
}

// thresholdAlerts returns one message per newly crossed 80% / 100% mark and records them in today's ledger.
func thresholdAlerts(st BudgetStatus, l *ledger, now time.Time) []string {
	d := l.day(dayKey(now))
	var out []string
	check := func(key string, spent, limit, pct float64) {
		if limit <= 0 {
			return
		}
		for _, m := range []int{80, 100} {
			id := key + ":" + strconv.Itoa(m)
			if pct >= float64(m) && !d.Alerted[id] {
				d.Alerted[id] = true
				word := "at"
				if m == 100 {
					word = "over its limit —"
				}
				out = append(out, fmt.Sprintf("budget: %s %s %.0f%% ($%.2f of $%.2f)", key, word, pct, spent, limit))
			}
		}
	}
	check("daily", st.Spent, st.Limit, st.Pct)
	for _, a := range st.Agents {
		check(a.Key, a.Spent, a.Limit, a.Pct)
	}
	return out
}

var ledgerMu sync.Mutex
var lastLedgerSave time.Time

// budgetUpdate folds the current rows into the ledger and returns the status (+ new alert messages when
// fire is set). minSave throttles disk writes (0 = always write when changed).
func budgetUpdate(cfg BudgetCfg, rows []agentRow, now time.Time, fire bool, minSave time.Duration) (BudgetStatus, []string) {
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	l := loadLedger()
	ch := l.prune(now)
	for _, r := range rows {
		name := r.Name
		if r.Ext && r.Host != "" && !strings.Contains(name, "/") {
			name = r.Host + "/" + name
		}
		if l.observe(now, name, r.Agent, r.Ext, r.Ctx.Cost) {
			ch = true
		}
	}
	st := computeBudget(cfg, l, now)
	var msgs []string
	if fire {
		if msgs = thresholdAlerts(st, l, now); len(msgs) > 0 {
			ch = true
			minSave = 0
		}
	}
	if ch && (minSave == 0 || now.Sub(lastLedgerSave) >= minSave) {
		if l.save() == nil {
			lastLedgerSave = now
		}
	}
	return st, msgs
}

// budgetForWatch is the "budget" field of `tade watch` JSON.
func budgetForWatch(rows []agentRow, now time.Time) BudgetStatus {
	st, _ := budgetUpdate(loadExtraCfg().Budgets, rows, now, false, 20*time.Second)
	st.Spend = nil
	return st
}

// ---------- gate: refuse new work when a limit is exhausted and action=block ----------

// budgetBlockError says why a new run for kind/name must be refused, or nil. Linked sessions are never gated.
func budgetBlockError(cfg BudgetCfg, st BudgetStatus, kind, name string) error {
	if !cfg.blocking() {
		return nil
	}
	if st.Limit > 0 && st.Pct >= 100 {
		return fmt.Errorf("budget exceeded: today's spend $%.2f ≥ daily limit $%.2f (action=block). Use --force to override or `tade budget set daily <usd>`", st.Spent, st.Limit)
	}
	for _, a := range st.Agents {
		if a.Limit > 0 && a.Pct >= 100 && (a.Key == kind || a.Key == name) {
			return fmt.Errorf("budget exceeded for %q: $%.2f ≥ limit $%.2f (action=block). Use --force to override or `tade budget set agent %s <usd>`", a.Key, a.Spent, a.Limit, a.Key)
		}
	}
	return nil
}

// budgetGate is called before `tade new`, `tade -p` and `fanout`. Returns 0 to go on.
func budgetGate(cfg Config, f flags, targets []string, name string) int {
	bc := loadExtraCfg().Budgets
	if !bc.blocking() || !bc.configured() {
		return 0
	}
	if f.on("force") || os.Getenv("TADE_BUDGET_FORCE") == "1" {
		_ = os.Setenv("TADE_BUDGET_FORCE", "1") // fanout --bg children inherit the override
		return 0
	}
	st := currentBudget(cfg, bc)
	for _, t := range targets {
		kind := t
		if k, _, _, _, err := cfg.Resolve(t, ""); err == nil {
			kind = k
		}
		if err := budgetBlockError(bc, st, kind, name); err != nil {
			return die(err)
		}
	}
	return 0
}

// currentBudget refreshes the ledger from live panes (cached costs only — cheap) and returns the status.
func currentBudget(cfg Config, bc BudgetCfg) BudgetStatus {
	now := time.Now()
	as, _ := agents()
	as = append(as, discoverAll(false)...)
	rows := budgetRows(cfg, as, now)
	st, _ := budgetUpdate(bc, rows, now, false, 0)
	return st
}

func budgetRows(cfg Config, as []Pane, now time.Time) []agentRow {
	if len(as) == 0 {
		return nil
	}
	tr := newTracker()
	tr.cm.noCost, tr.cm.fresh = true, agentsFresh
	defer tr.cm.flush()
	sts := make([]State, len(as))
	for i, a := range as {
		sts[i] = tr.Update(a, cfg, now)
	}
	tr.RefreshCtx(as, now, true)
	var rows []agentRow
	for i, a := range as {
		rows = append(rows, toRow(a, sts[i], tr.Ctx(a).roundedCost()))
	}
	return rows
}

// ---------- alerts integration ----------

var lastBudgetTick time.Time

// budgetEvents is polled by `tade alerts` / the bridges: new 80%/100% crossings as alert events.
// Linked sessions count toward spend but are only ever alerted on, never blocked.
func budgetEvents(w *alertWatcher, cfg Config, now time.Time) []alertEvent {
	bc := loadExtraCfg().Budgets
	if !bc.configured() || now.Sub(lastBudgetTick) < 15*time.Second {
		return nil
	}
	lastBudgetTick = now
	as, err := agents()
	if err != nil {
		return nil
	}
	panes := append(as, w.ext...)
	for _, p := range panes {
		w.tr.Update(p, cfg, now) // keep pane state fresh for ctx parsing
	}
	w.tr.RefreshCtx(panes, now, false)
	var rows []agentRow
	for _, p := range panes {
		rows = append(rows, toRow(p, Idle, w.tr.Ctx(p).roundedCost()))
	}
	_, msgs := budgetUpdate(bc, rows, now, true, 0)
	var evs []alertEvent
	for _, m := range msgs {
		evs = append(evs, alertEvent{Name: "budget", State: Errored, Msg: m})
	}
	return evs
}

// ---------- CLI ----------

func fmtBudget(st BudgetStatus) string {
	var sb strings.Builder
	lim := "no limit"
	if st.Limit > 0 {
		lim = fmt.Sprintf("$%.2f (%.0f%%)", st.Limit, st.Pct)
	}
	fmt.Fprintf(&sb, "budget %s  action=%s\n  daily   spent $%.2f of %s\n", st.Day, st.Action, st.Spent, lim)
	for _, a := range st.Agents {
		fmt.Fprintf(&sb, "  limit   %-14s $%.2f of $%.2f (%.0f%%)\n", a.Key, a.Spent, a.Limit, a.Pct)
	}
	n := 0
	for _, s := range st.Spend {
		if s.Spent < 0.005 {
			continue
		}
		if n == 0 {
			sb.WriteString("  today by agent:\n")
		}
		n++
		fmt.Fprintf(&sb, "    %-24s $%.2f\n", s.Key, s.Spent)
	}
	return sb.String()
}

func cmdBudget(cfg Config, f flags) int {
	bc := loadExtraCfg().Budgets
	if len(f.pos) > 0 && f.pos[0] == "set" {
		a := f.pos[1:]
		usage := fmt.Errorf("usage: tade budget set daily <usd> | set agent <name|kind> <usd> | set action warn|block   (0 removes a limit)")
		num := func(s string) (float64, error) {
			v, err := strconv.ParseFloat(strings.TrimPrefix(s, "$"), 64)
			if err != nil || v < 0 {
				return 0, fmt.Errorf("bad amount %q", s)
			}
			return v, nil
		}
		switch {
		case len(a) == 2 && a[0] == "daily":
			v, err := num(a[1])
			if err != nil {
				return die(err)
			}
			bc.Daily = v
		case len(a) == 3 && a[0] == "agent":
			v, err := num(a[2])
			if err != nil {
				return die(err)
			}
			if bc.PerAgent == nil {
				bc.PerAgent = map[string]float64{}
			}
			if v == 0 {
				delete(bc.PerAgent, a[1])
			} else {
				bc.PerAgent[a[1]] = v
			}
		case len(a) == 2 && a[0] == "action" && (a[1] == "warn" || a[1] == "block"):
			bc.Action = a[1]
		default:
			return die(usage)
		}
		if err := saveBudgetCfg(bc); err != nil {
			return die(err)
		}
		fmt.Println("budgets saved to", configPath())
		return 0
	}
	st := currentBudget(cfg, bc)
	if f.on("json") {
		b, _ := json.MarshalIndent(st, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	fmt.Print(fmtBudget(st))
	return 0
}
