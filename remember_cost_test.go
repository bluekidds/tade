package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func remFixture(sid string, start int64, opusOut int) (*ctxMgr, Pane) {
	m := newCtxMgr()
	p := Pane{Kind: "claude", ID: "%1"}
	m.meta[p.key()] = ctxMeta{How: "session", Path: "/x/" + sid + ".jsonl"}
	m.cc.Sess["local|"+sid] = &sessAcc{Seen: time.Now().Unix(), Start: start, Files: []string{"main"}}
	m.cc.Files[fkey("local", sid, "main")] = &fileAcc{Off: 10, Size: 10, Sums: map[string]tokUsage{"claude-opus-5-5": {Out: opusOut}}}
	return m, p
}

func TestRememberCostBridgesTruncatedFooter(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	sid := "99999999-9999-9999-9999-999999999999"
	start := time.Now().Unix() - 3600
	m, p := remFixture(sid, start, 1_000_000)
	now := time.Now()
	// 1. footer complete: official $30.64 is remembered
	c := Ctx{Cost: 30.64, CostSrc: "claude"}
	var why []string
	m.rememberCost(p, &c, &why, now)
	if c.Cost != 30.64 || c.CostSrc != "claude" || m.cc.Off["local|"+sid] == nil {
		t.Fatalf("%+v %+v", c, m.cc.Off)
	}
	// 2. footer cut, nothing new in the transcript: rule 4 value is replaced by the remembered official one
	tr := Ctx{Cost: 9.64, CostSrc: "transcript+sub", CostPartial: true, CostNote: "since resume only"}
	m.rememberCost(p, &tr, &why, now)
	if tr.Cost != 30.64 || tr.CostSrc != "claude+" || tr.CostPartial || tr.CostNote != "" || fmtCostShort(tr) != "≈$31" {
		t.Fatalf("%+v", tr)
	}
	// 3. the transcript grows afterwards: only the growth is added
	m.cc.Files[fkey("local", sid, "main")].Sums["claude-opus-5-5"] = tokUsage{Out: 1_200_000}
	grown, _, _, _, _ := m.cc.cost("local", sid)
	before, _, _, _, _ := func() (float64, bool, bool, bool, []string) {
		return m.cc.Off["local|"+sid].Since, false, false, false, nil
	}()
	tr = Ctx{Cost: grown, CostSrc: "transcript+sub", CostPartial: true}
	m.rememberCost(p, &tr, &why, now)
	if want := roundCents(30.64 + grown - before); tr.Cost != want || tr.CostSrc != "claude+" || tr.Cost <= 30.64 {
		t.Fatalf("got %+v want %v", tr, want)
	}
	// 4. a different claude process start (restart / new process) drops the memory
	m.cc.Sess["local|"+sid].Start = start + 500
	tr = Ctx{Cost: 1.5, CostSrc: "transcript+sub", CostPartial: true}
	m.rememberCost(p, &tr, &why, now)
	if tr.Cost != 1.5 || tr.CostSrc != "transcript+sub" || !tr.CostPartial {
		t.Fatalf("stale memory used: %+v", tr)
	}
	// 5. rule 3 (claude+ from ~/.claude.json) is left alone and never remembered
	tr = Ctx{Cost: 50, CostSrc: "claude+"}
	m.cc.Off = map[string]*offEnt{}
	m.rememberCost(p, &tr, &why, now)
	if tr.Cost != 50 || len(m.cc.Off) != 0 {
		t.Fatalf("%+v %+v", tr, m.cc.Off)
	}
	// 6. the memory survives a save/load round trip
	m.cc.Sess["local|"+sid].Start = start
	c = Ctx{Cost: 12.34, CostSrc: "claude"}
	m.rememberCost(p, &c, &why, now)
	path := filepath.Join(t.TempDir(), "c.json")
	m.cc.save(path)
	if o := loadCostCache(path).Off["local|"+sid]; o == nil || o.Cost != 12.34 || o.Start != start {
		t.Fatalf("%+v", o)
	}
}

func TestCtxJSONCostRoundedToCents(t *testing.T) {
	c := Ctx{Cost: 319.97007909999996, Pct: 1}.roundedCost()
	b, _ := json.Marshal(c)
	if !strings.Contains(string(b), `"cost":319.97,`) {
		t.Fatalf("%s", b)
	}
	if n := (Ctx{Cost: -1}).roundedCost(); n.Cost != -1 {
		t.Fatalf("%+v", n)
	}
}

// A codex rollout whose tool output happens to contain the words token_count / turn_context in a huge line
// must not be echoed whole by the host script.
func TestCtxScriptBoundsCodexLines(t *testing.T) {
	home := t.TempDir()
	dir := "/work/cx"
	day := filepath.Join(home, ".codex", "sessions", "2026", "12", "18")
	os.MkdirAll(day, 0o755)
	huge := `{"type":"response_item","payload":{"output":"` + strings.Repeat("token_count turn_context ", 4000) + `"}}` + "\n"
	body := `{"type":"session_meta","payload":{"cwd":"` + dir + `"}}` + "\n" +
		`{"type":"turn_context","payload":{"model":"gpt-5-codex"}}` + "\n" + huge + huge +
		`{"payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":81498},"model_context_window":258400}}}` + "\n"
	os.WriteFile(filepath.Join(day, "rollout-mine.jsonl"), []byte(body), 0o644)
	reqs := []ctxReq{{0, "codex", dir, 0}}
	for _, o := range []ctxOpts{{CtxOnly: true}, {Cost: true, Budget: 1 << 20, MaxFiles: 10}, {}} {
		c := exec.Command("sh", "-c", ctxScriptOpt(reqs, o))
		c.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "TMPDIR="+t.TempDir())
		out, err := c.Output()
		if err != nil {
			t.Fatal(err)
		}
		if len(out) > 5000 {
			t.Fatalf("%+v: script printed %d bytes", o, len(out))
		}
		if got := parseCtxOutput(string(out), reqs); got[0].Pct != 31.5 || got[0].Model != "gpt-5-codex" {
			t.Fatalf("%+v %s", got[0], out)
		}
	}
}

// A rule-3 session ("claude+": lastCost + since-start) uses the remembered official value instead.
func TestRememberCostOverridesRule3(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	sid := "88888888-8888-8888-8888-888888888888"
	start := time.Now().Unix() - 3600
	m, p := remFixture(sid, start, 1_000_000)
	now := time.Now()
	var why []string
	c := Ctx{Cost: 319.97, CostSrc: "claude"}
	m.rememberCost(p, &c, &why, now)
	r3 := Ctx{Cost: 309.04, CostSrc: "claude+", CostPartial: true}
	m.rememberCost(p, &r3, &why, now)
	if r3.Cost != 319.97 || r3.CostSrc != "claude+" {
		t.Fatalf("%+v", r3)
	}
}

// Several sessions' official costs are all persisted (flush ignores the save throttle), and a second
// run (cache reloaded from disk) bridges a cut footer for each of them.
func TestRememberCostPersistsAllSessionsAcrossRuns(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	path := filepath.Join(t.TempDir(), "ctxcache.json")
	start := time.Now().Unix() - 3600
	m := newCtxMgr()
	m.persist, m.cc = path, loadCostCache(path)
	now := time.Now()
	sids := []string{"a1111111-0000-0000-0000-000000000000", "b2222222-0000-0000-0000-000000000000"}
	var panes []Pane
	for i, sid := range sids {
		p := Pane{Kind: "claude", ID: "%" + strconv.Itoa(i+1)}
		panes = append(panes, p)
		m.meta[p.key()] = ctxMeta{How: "session", Path: "/x/" + sid + ".jsonl"}
		m.cc.Sess["local|"+sid] = &sessAcc{Seen: now.Unix(), Start: start, Files: []string{"main"}}
		m.cc.Files[fkey("local", sid, "main")] = &fileAcc{Off: 10, Size: 10, Sums: map[string]tokUsage{"claude-opus-5-5": {Out: 1000}}}
		var why []string
		c := Ctx{Cost: 100 + float64(i), CostSrc: "claude"}
		m.rememberCost(p, &c, &why, now) // 2nd call is inside the 5 s throttle window
		m.cc.bigDirty = true             // the sums above were put there by hand
		m.flush()
	}
	// "next run": fresh manager, cache loaded from disk
	m2 := newCtxMgr()
	m2.persist, m2.cc = path, loadCostCache(path)
	for i, sid := range sids {
		p := panes[i]
		m2.meta[p.key()] = ctxMeta{How: "session", Path: "/x/" + sid + ".jsonl"}
		tr := Ctx{Cost: 0.01, CostSrc: "transcript+sub", CostPartial: true}
		var why []string
		m2.rememberCost(p, &tr, &why, now)
		if tr.CostSrc != "claude+" || tr.Cost < 100+float64(i) {
			t.Fatalf("session %d: %+v", i, tr)
		}
	}
}

// Context-only agy read (`tade agents`) asks sqlite for the last row only, whatever the stored offsets.
func TestAgyCtxOnlyQueriesLastRowOnly(t *testing.T) {
	home := t.TempDir()
	cd := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	os.MkdirAll(cd, 0o755)
	os.WriteFile(filepath.Join(cd, "11111111-0000-0000-0000-000000000000.db"), []byte("SQLite format 3"), 0o644)
	bin := t.TempDir()
	log := filepath.Join(bin, "q.log")
	os.WriteFile(filepath.Join(bin, "sqlite3"), []byte("#!/bin/sh\nfor a; do q=\"$a\"; done\ncase \"$q\" in *max\\(rowid\\)*) echo 7;; *) echo \"$q\" >> "+log+"; echo \"7\tAB\";; esac\n"), 0o755)
	reqs := []ctxReq{{0, "agy", "/work/a", 0}}
	for _, ctxOnly := range []bool{true, false} {
		os.Remove(log)
		c := exec.Command("sh", "-c", ctxScriptOpt(reqs, ctxOpts{CtxOnly: ctxOnly}))
		c.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+t.TempDir())
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		b, _ := os.ReadFile(log)
		if ctxOnly && !strings.Contains(string(b), "rowid>6 ") {
			t.Fatalf("ctx-only query: %q", b)
		}
		if !ctxOnly && !strings.Contains(string(b), "rowid>-1 ") {
			t.Fatalf("full query: %q", b)
		}
	}
}
