package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// statlist must work with both stat flavours. A BSD shim (rejects -c, understands -f '%m %z %N') stands in for macOS.
func bsdStatShim(t *testing.T) string {
	real, err := exec.LookPath("stat")
	if err != nil {
		t.Skip("no stat")
	}
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "stat"), []byte(`#!/bin/sh
case "$1" in -c) echo "stat: illegal option -- c" >&2; exit 1;; esac
if [ "$1" = -f ] && [ "$2" = '%m %z %N' ]; then shift 2; exec `+real+` -c '%Y %s %n' "$@"; fi
if [ "$1" = -f ] && [ "$2" = '%m' ]; then shift 2; exec `+real+` -c '%Y' "$@"; fi
exit 1
`), 0o755)
	return bin
}

func TestBatchStatBSDAndGNU(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a b.db"), filepath.Join(d, "c.db")
	os.WriteFile(a, []byte("xx"), 0o644)
	os.WriteFile(b, []byte("yyyy"), 0o644)
	ts := time.Unix(1700000000, 0)
	os.Chtimes(a, ts, ts)
	script := procHelpersSh + `printf '%s\n' "$1" "$2" | tr '\n' '\000' | statlist; echo "flavour=$STF mtime=$(mtime "$2")"`
	for _, flavour := range []string{"gnu", "bsd"} {
		path := ""
		if flavour == "bsd" {
			path = bsdStatShim(t)
		}
		c := exec.Command("sh", "-c", script, "sh", a, b)
		c.Env = append(os.Environ(), "PATH="+path+":"+os.Getenv("PATH"))
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatal(flavour, err, string(out))
		}
		o := string(out)
		if !strings.Contains(o, "flavour="+flavour) || !strings.Contains(o, "1700000000 2 "+a+"\n") || !strings.Contains(o, " 4 "+b+"\n") {
			t.Fatalf("%s: %s", flavour, o)
		}
	}
}

// the picked agy listing is built with a single stat run (no per-file process), newest 20 only, wal mtime counts.
func TestAgyListingBatched(t *testing.T) {
	home := t.TempDir()
	cd := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	os.MkdirAll(cd, 0o755)
	now := time.Now()
	for i := 0; i < 30; i++ {
		p := filepath.Join(cd, fmt.Sprintf("%08d-0000-0000-0000-000000000000.db", i))
		os.WriteFile(p, []byte("SQLite format 3"), 0o644)
		ts := now.Add(-time.Duration(100-i) * time.Minute)
		os.Chtimes(p, ts, ts)
	}
	// an old db whose -wal is the freshest file; and an empty db that must be ignored
	old := filepath.Join(cd, "99999999-0000-0000-0000-000000000000.db")
	os.WriteFile(old, []byte("SQLite format 3"), 0o644)
	os.Chtimes(old, now.Add(-time.Hour*99), now.Add(-time.Hour*99))
	os.WriteFile(old+"-wal", []byte("w"), 0o644)
	os.WriteFile(filepath.Join(cd, "88888888-0000-0000-0000-000000000000.db"), nil, 0o644)
	for _, flavour := range []string{"gnu", "bsd"} {
		bin := fakeBin(t, "    1     0 -zsh")
		if flavour == "bsd" {
			shim := bsdStatShim(t)
			bin = shim + ":" + bin
		}
		tmp := t.TempDir()
		script := procHelpersSh + agySh + `CD=` + shellQuote(cd) + `; agylist; cat "$AGYLST"`
		c := exec.Command("sh", "-c", script)
		c.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+tmp)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		ls := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(ls) != 20 || !strings.HasSuffix(ls[0], "99999999-0000-0000-0000-000000000000.db") || strings.Contains(string(out), "88888888") {
			t.Fatalf("%s: %d lines\n%s", flavour, len(ls), out)
		}
	}
}

// no agy pane on the host: the agy (and codex) listing code is not even part of the script.
func TestNoAgyPaneSkipsAgy(t *testing.T) {
	s := ctxScript([]ctxReq{{0, "claude", "/x", 1}})
	if strings.Contains(s, "agylist") || strings.Contains(s, "c_agy") || strings.Contains(s, "c_codex") || strings.Contains(s, ".gemini") {
		t.Fatal("script for a claude-only host must not contain agy/codex code")
	}
	s = ctxScript([]ctxReq{{0, "claude", "/x", 1}, {1, "agy", "/x", 2}})
	if !strings.Contains(s, "agylist") || !strings.Contains(s, "c_agy '/x' 2") {
		t.Fatal("agy pane must bring the agy code")
	}
	// an agy hint passes the earlier pick through and skips the listing in the script
	s = ctxScriptOpt([]ctxReq{{0, "agy", "/x", 2}}, ctxOpts{AgyHints: map[int]agyHint{0: {"session", "7", "/c/a.db"}}})
	if !strings.Contains(s, "c_agy '/x' 2 'session' '7' '/c/a.db'") {
		t.Fatal(s)
	}
}

func TestTraceOutput(t *testing.T) {
	r, w, _ := os.Pipe()
	old := os.Stderr
	os.Stderr = w
	t.Setenv("TADE_TRACE", "1")
	trace("phase x", time.Now())
	t.Setenv("TADE_TRACE", "")
	trace("silent", time.Now())
	w.Close()
	os.Stderr = old
	b := make([]byte, 400)
	n, _ := r.Read(b)
	if !strings.Contains(string(b[:n]), "phase x") || strings.Contains(string(b[:n]), "silent") {
		t.Fatalf("%q", b[:n])
	}
}

// ---- cost policy precedence (rules 2-4; rule 1 is the screen statusline, see mergeCtxWhy) ----

func claudeJSON(sid string, cost string) string {
	return `{
  "numStartups": 3,
  "projects": {
    "/other": {
      "allowedTools": [],
      "lastCost": 999.5,
      "lastSessionId": "ffffffff-ffff-ffff-ffff-ffffffffffff"
    },
    "/w": {
      "allowedTools": [],
      "lastAPIDuration": 12,
      "lastSessionId": "` + sid + `",
      "lastCost": ` + cost + `,
      "lastModelUsage": {
        "claude-opus-5-5": {
          "costUSD": 5
        }
      }
    }
  }
}
`
}

func TestClaudeCostPolicyPrecedence(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	mk := func() *ctxFixture {
		f := newCtxFixture(t)
		f.append(f.main, asst("m1", "r1", "claude-opus-5-5", 1000000, 0, 0, 0)) // $4 at 4/Mtok input
		return f
	}
	// rule 4: nothing official: since-start transcript cost, partial, "since resume only"
	f := mk()
	c, m := f.run(1<<30, 100)
	if c.Cost != 4 || c.CostSrc != "transcript+sub" || !c.CostPartial || c.CostNote != "since resume only" || !strings.HasPrefix(c.CostRule, "4.") {
		t.Fatalf("rule 4: %+v", c)
	}
	if !strings.Contains(strings.Join(m.Detail, "\n"), "4. ") {
		t.Fatal("debug detail must name the rule", m.Detail)
	}
	// rule 3: ~/.claude.json lastSessionId matches -> lastCost + since-start, "claude+"
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte(claudeJSON(f.sid, "100.25")), 0o600)
	c, _ = f.run(1<<30, 100)
	if c.Cost != 104.25 || c.CostSrc != "claude+" || c.CostPartial || !strings.HasPrefix(c.CostRule, "3.") {
		t.Fatalf("rule 3: %+v", c)
	}
	// ... a different lastSessionId does not match -> back to rule 4
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte(claudeJSON("11111111-1111-1111-1111-111111111111", "100.25")), 0o600)
	if c, _ = f.run(1<<30, 100); c.CostSrc != "transcript+sub" {
		t.Fatalf("mismatching sid: %+v", c)
	}
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte(claudeJSON(f.sid, "100.25")), 0o600)
	// rule 2: claude-pulse stdin_ctx.json of THIS session, fresh -> its cost wins over everything but the screen
	sd := filepath.Join(f.home, ".cache", "claude-status")
	os.MkdirAll(sd, 0o755)
	sf := filepath.Join(sd, "stdin_ctx.json")
	os.WriteFile(sf, []byte(`{"session_id": "`+f.sid+`", "model": {"id": "x"}, "cost": {"total_cost_usd": 42.48, "total_duration_ms": 5}}`), 0o600)
	c, m = f.run(1<<30, 100)
	if c.Cost != 42.48 || c.CostSrc != "claude" || c.CostPartial || c.CostPending || !strings.HasPrefix(c.CostRule, "2.") || !m.HasSL {
		t.Fatalf("rule 2: %+v", c)
	}
	// the flat claude-pulse key works too
	os.WriteFile(sf, []byte("{\n \"session_id\": \""+f.sid+"\",\n \"cost_usd\": 319.97\n}\n"), 0o600)
	if c, _ = f.run(1<<30, 100); c.Cost != 319.97 || c.CostSrc != "claude" {
		t.Fatalf("cost_usd: %+v", c)
	}
	// stale (> 10 min) -> rule 3
	st := time.Now().Add(-20 * time.Minute)
	os.Chtimes(sf, st, st)
	if c, _ = f.run(1<<30, 100); c.CostSrc != "claude+" || c.Cost != 104.25 {
		t.Fatalf("stale stdin_ctx: %+v", c)
	}
	// another session's stdin_ctx -> ignored
	os.WriteFile(sf, []byte(`{"session_id": "22222222-2222-2222-2222-222222222222", "cost": {"total_cost_usd": 7}}`), 0o600)
	if c, _ = f.run(1<<30, 100); c.CostSrc != "claude+" {
		t.Fatalf("foreign stdin_ctx: %+v", c)
	}
	// the script prints only the cost lines, never other file content
	if strings.Contains(f.lastOut, "allowedTools") || strings.Contains(f.lastOut, "claude-opus-5-5\":") && strings.Contains(f.lastOut, "costUSD") {
		t.Fatal("other ~/.claude.json content leaked into the script output")
	}
}

// nothing spent since the process started (just resumed): $0.00, partial — not n/a.
func TestClaudeCostZeroSinceStart(t *testing.T) {
	f := newCtxFixture(t)
	f.append(f.main, "")
	c, _ := f.run(1<<30, 100)
	if c.Cost != 0 || !c.CostPartial || c.CostSrc != "transcript+sub" || c.CostPending {
		t.Fatalf("%+v", c)
	}
	var b strings.Builder
	printCtx(&b, []ctxRow{{"s", "claude", "", mergeCtx(Pane{Kind: "claude"}, naCtx(), c)}})
	if !strings.Contains(b.String(), "≈$0.00+") {
		t.Fatal(b.String())
	}
	// with a resumed session's lastCost it is exactly that number
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte(claudeJSON(f.sid, "12.5")), 0o600)
	c, _ = f.run(1<<30, 100)
	if c.Cost != 12.5 || c.CostSrc != "claude+" {
		t.Fatalf("%+v", c)
	}
}

func TestClaudeCostPolicyUnit(t *testing.T) {
	r := claudeCostPolicy(ctxMeta{HasSL: true, SLCost: 5, SLAge: 30, HasCJ: true, CJCost: 9}, 1, false, true, false)
	if r.Cost != 5 || r.Src != "claude" {
		t.Fatalf("%+v", r)
	}
	r = claudeCostPolicy(ctxMeta{HasSL: true, SLCost: 5, SLAge: 601, HasCJ: true, CJCost: 9}, 1, false, true, false)
	if r.Cost != 10 || r.Src != "claude+" {
		t.Fatalf("%+v", r)
	}
	r = claudeCostPolicy(ctxMeta{HasCJ: true, CJCost: 9}, 1, true, true, false)
	if !r.Pending || r.Cost != -1 {
		t.Fatalf("%+v", r)
	}
	r = claudeCostPolicy(ctxMeta{HasCJ: true, CJCost: 9}, -1, false, true, false) // since-start only has unpriced models
	if r.Cost != 9 || !r.Partial {
		t.Fatalf("%+v", r)
	}
	r = claudeCostPolicy(ctxMeta{}, -1, false, true, true)
	if r.Cost != -1 {
		t.Fatalf("%+v", r)
	}
}

// the stat-flavour detection and ~/.claude.json parsing also work when `stat -c` does not exist (macOS).
func TestClaudeCostUnderBSDStat(t *testing.T) {
	f := newCtxFixture(t)
	f.append(f.main, asst("m1", "r1", "claude-opus-5-5", 1000000, 0, 0, 0))
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte(claudeJSON(f.sid, "1")), 0o600)
	shim := bsdStatShim(t)
	t.Setenv("PATH", shim+":"+os.Getenv("PATH"))
	c, _ := f.run(1<<30, 100)
	if c.Cost != 5 || c.CostSrc != "claude+" {
		t.Fatalf("%+v\n%s", c, f.lastOut)
	}
}
