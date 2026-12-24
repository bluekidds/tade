package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Claude's own statusline $ wins over a transcript-derived number and must not inherit its caveats
// ("+", "since resume only") — they described the transcript sum, not the official figure.
func TestOfficialCostClearsTranscriptCaveats(t *testing.T) {
	p := Pane{Kind: "claude"}
	tr := Ctx{Pct: 7, Tokens: 20300, Window: 300000, Model: "claude-opus-5-5", Source: "transcript",
		Cost: 3.1, CostSrc: "transcript+sub", CostPartial: true, CostNote: "since resume only", CostRule: "4. x", Weekly: -1, Session: -1}
	screen := Ctx{Pct: 7, Source: "statusline", Cost: 42.48, Weekly: -1, Session: -1}
	c, _ := mergeCtxWhy(p, screen, tr)
	if c.Cost != 42.48 || c.CostSrc != "claude" || c.CostPartial || c.CostNote != "" || c.CostRule != "screen" {
		t.Fatalf("%+v", c)
	}
	if got := fmtCostShort(c); got != "$42" {
		t.Fatalf("sidebar label %q", got)
	}
	var b bytes.Buffer
	printCtx(&b, []ctxRow{{"api-2", "claude", "", c}})
	if strings.Contains(b.String(), "$42.48+") || strings.Contains(b.String(), "+ =") {
		t.Fatalf("official cost shown as partial:\n%s", b.String())
	}
	js := mustJSON(t, c)
	if strings.Contains(js, "cost_partial") {
		t.Fatalf("--json keeps cost_partial: %s", js)
	}
}

func TestCtxFootnoteSeparatesReasons(t *testing.T) {
	rows := []ctxRow{
		{"a", "claude", "", Ctx{Pct: 1, Cost: 2, CostSrc: "transcript+sub", CostPartial: true, CostNote: "since resume only", Weekly: -1, Session: -1}},
		{"b", "claude", "", Ctx{Pct: 1, Cost: 2, CostSrc: "claude+", CostPartial: true, Weekly: -1, Session: -1}},
	}
	var b bytes.Buffer
	printCtx(&b, rows)
	out := b.String()
	if !strings.Contains(out, "1 session(s): only the spend since the claude process started") || !strings.Contains(out, "1 session(s) use a model without a price") {
		t.Fatalf("footnote must explain both reasons separately:\n%s", out)
	}
}

// `tade agents` must not run the host script while every pane has a cached read younger than agentsFresh.
// The script is made impossible to run (no sh on PATH): a cache hit still fills the data, a miss does not.
func TestAgentsUsesFreshPaneCache(t *testing.T) {
	t.Setenv("PATH", "/nonexistent")
	p := Pane{ID: "%1", Kind: "claude", Dir: "/w", PID: 4242, Sock: "s"}
	cm := newCtxMgr()
	cm.noCost, cm.fresh = true, agentsFresh
	want := Ctx{Pct: 33, Tokens: 100000, Window: 300000, Source: "transcript", Model: "claude-opus-5-5", Cost: 5, CostSrc: "claude", Weekly: -1, Session: -1}
	cm.cc.Panes[paneCacheKey(p)] = &paneEnt{At: time.Now().Add(-10 * time.Second).Unix(), Tr: want}
	cm.fetch("", []Pane{p})
	if got, ok := cm.tr[p.key()]; !ok || got.Pct != 33 || got.Cost != 5 {
		t.Fatalf("fresh entry must be served from the cache: %+v ok=%v", got, ok)
	}
	// stale: the script would have to run (it cannot here) -> nothing is served from the entry
	cm2 := newCtxMgr()
	cm2.noCost, cm2.fresh = true, agentsFresh
	cm2.cc.Panes[paneCacheKey(p)] = &paneEnt{At: time.Now().Add(-5 * time.Minute).Unix(), Tr: want}
	cm2.fetch("", []Pane{p})
	if _, ok := cm2.tr[p.key()]; ok {
		t.Fatal("a stale entry must trigger a real read")
	}
	// one stale pane among fresh ones -> the host is read
	q := Pane{ID: "%2", Kind: "claude", Dir: "/w2", PID: 4343, Sock: "s"}
	cm3 := newCtxMgr()
	cm3.noCost, cm3.fresh = true, agentsFresh
	cm3.cc.Panes[paneCacheKey(p)] = &paneEnt{At: time.Now().Unix(), Tr: want}
	cm3.fetch("", []Pane{p, q})
	if _, ok := cm3.tr[p.key()]; ok {
		t.Fatal("all panes of a host must be fresh to skip the script")
	}
}

// the agents script variant reads no cost source and runs no cost scan.
func TestCtxOnlyScriptSkipsCost(t *testing.T) {
	s := ctxScriptOpt([]ctxReq{{0, "claude", "/w", 5}}, ctxOpts{CtxOnly: true, Cost: true, Budget: 1, MaxFiles: 1})
	if !strings.Contains(s, "CTXONLY=1; COST=0;") {
		t.Fatal("ctx-only must force COST=0")
	}
	if !strings.Contains(s, `[ "$CTXONLY" = 1 ] || claudecost`) {
		t.Fatal("claudecost must be skipped in ctx-only mode")
	}
}

func mustJSON(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
