package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func budHome(t *testing.T) {
	t.Helper()
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_SOCKET", "tade-test-b-"+filepath.Base(t.TempDir()))
	t.Setenv("TADE_BUDGET_FORCE", "")
}

func TestBudgetMath(t *testing.T) {
	budHome(t)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.Local)
	l := &ledger{Days: map[string]*ledgerDay{}}
	l.observe(now, "a1", "claude", false, 3)
	l.observe(now, "a1", "claude", false, 5) // +2
	l.observe(now, "a1", "claude", false, 1) // process restarted: +1
	l.observe(now, "a2", "codex", false, 4)
	l.observe(now, "mini/x", "claude", true, 100) // linked, unknown history: baseline only
	l.observe(now, "mini/x", "claude", true, 102) // +2
	l.observe(now, "n/a", "claude", false, -1)
	cfg := BudgetCfg{Daily: 20, PerAgent: map[string]float64{"claude": 10, "a2": 2}}
	st := computeBudget(cfg, l, now)
	if st.Spent != 12 || st.Pct != 60 {
		t.Fatalf("want 12 / 60%%, got %v / %v", st.Spent, st.Pct)
	}
	got := map[string]BudgetLine{}
	for _, a := range st.Agents {
		got[a.Key] = a
	}
	if got["claude"].Spent != 8 || got["claude"].Pct != 80 { // kind claude = a1 (6) + mini/x (2)
		t.Fatalf("claude line %+v", got["claude"])
	}
	if got["a2"].Spent != 4 || got["a2"].Pct != 200 {
		t.Fatalf("a2 line %+v", got["a2"])
	}
	// next day: Last carries over, so only growth counts
	tom := now.AddDate(0, 0, 1)
	l.observe(tom, "a1", "claude", false, 2) // 1 -> 2: +1
	if s := computeBudget(cfg, l, tom); s.Spent != 1 {
		t.Fatalf("day 2 spent=%v", s.Spent)
	}
	// thresholds fire once each
	m := thresholdAlerts(computeBudget(cfg, l, now), l, now)
	if len(m) != 3 { // claude 80, a2 80, a2 100
		t.Fatalf("alerts %v", m)
	}
	if again := thresholdAlerts(computeBudget(cfg, l, now), l, now); len(again) != 0 {
		t.Fatalf("repeat alerts %v", again)
	}
}

func TestLedgerPrune(t *testing.T) {
	budHome(t)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.Local)
	l := &ledger{Days: map[string]*ledgerDay{}}
	for _, back := range []int{0, 10, 29, 31, 60} {
		l.observe(now.AddDate(0, 0, -back), "a", "claude", false, float64(back+1))
	}
	if !l.prune(now) || len(l.Days) != 3 {
		t.Fatalf("days left: %d", len(l.Days))
	}
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	if len(loadLedger().Days) != 3 {
		t.Fatal("not persisted")
	}
}

func TestBudgetUpdatePersistsAndWatchField(t *testing.T) {
	budHome(t)
	now := time.Now()
	rows := []agentRow{{Name: "w", Agent: "claude", Ctx: Ctx{Cost: 5, Pct: -1}}}
	st, _ := budgetUpdate(BudgetCfg{Daily: 10}, rows, now, true, 0)
	if st.Spent != 5 || st.Pct != 50 || st.Limit != 10 {
		t.Fatalf("%+v", st)
	}
	rows[0].Ctx.Cost = 9
	_, msgs := budgetUpdate(BudgetCfg{Daily: 10}, rows, now, true, 0)
	if len(msgs) != 1 || !strings.Contains(msgs[0], "90%") {
		t.Fatalf("msgs %v", msgs)
	}
	b, _ := json.Marshal(budgetForWatch(rows, now))
	for _, k := range []string{`"spent"`, `"limit"`, `"pct"`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("watch budget json lacks %s: %s", k, b)
		}
	}
	if fi, err := os.Stat(ledgerPath()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("ledger perms: %v %v", fi, err)
	}
}

func TestBudgetBlockAndForce(t *testing.T) {
	budHome(t)
	cfg := defaultConfig()
	if err := saveBudgetCfg(BudgetCfg{Daily: 10, Action: "block", PerAgent: map[string]float64{"codex": 3}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	l := loadLedger()
	l.addSpend(now, "x", "claude", 4)
	l.addSpend(now, "y", "codex", 3.5)
	_ = l.save()
	// under daily, over codex's own limit
	if budgetGate(cfg, parse(nil), []string{"claude"}, "") != 0 {
		t.Fatal("claude must pass")
	}
	if budgetGate(cfg, parse(nil), []string{"codex"}, "") == 0 {
		t.Fatal("codex must be blocked")
	}
	if budgetGate(cfg, parse([]string{"--force"}), []string{"codex"}, "") != 0 {
		t.Fatal("--force must override")
	}
	t.Setenv("TADE_BUDGET_FORCE", "")
	// over daily: everything blocked; warn mode never blocks
	l.addSpend(now, "z", "claude", 10)
	_ = l.save()
	if budgetGate(cfg, parse(nil), []string{"claude"}, "") == 0 {
		t.Fatal("daily limit must block")
	}
	if err := saveBudgetCfg(BudgetCfg{Daily: 10, Action: "warn"}); err != nil {
		t.Fatal(err)
	}
	if budgetGate(cfg, parse(nil), []string{"claude"}, "") != 0 {
		t.Fatal("warn must not block")
	}
	// config round trip keeps other keys
	raw, _ := os.ReadFile(configPath())
	_ = os.WriteFile(configPath(), bytes.Replace(raw, []byte("{"), []byte(`{"sidebar_width": 40,`), 1), 0o600)
	_ = saveBudgetCfg(BudgetCfg{Daily: 7})
	raw, _ = os.ReadFile(configPath())
	if !strings.Contains(string(raw), "sidebar_width") || loadExtraCfg().Budgets.Daily != 7 {
		t.Fatalf("config clobbered: %s", raw)
	}
}
