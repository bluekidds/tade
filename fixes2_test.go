package main

import (
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tsLine is a claude-like transcript line: the timestamp comes last, after a big message body.
func tsLine(ts time.Time, pad int, body string) string {
	return fmt.Sprintf(`{"type":"user","message":{"content":"%s"},%s"timestamp":"%s"}`, strings.Repeat("x", pad), body, ts.UTC().Format("2006-01-02T15:04:05.000Z")) + "\n"
}

func shellFindoff(t *testing.T, path string, iso string, size int) int {
	t.Helper()
	out, err := exec.Command("sh", "-c", findoffSh+`findoff "$1" "$2" "$3"`, "sh", path, iso, fmt.Sprint(size)).Output()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	fmt.Sscan(strings.TrimSpace(string(out)), &n)
	return n
}

func TestFindoffBinarySearch(t *testing.T) {
	base := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	var sb strings.Builder
	var starts []int
	var stamps []time.Time
	for i := 0; i < 4000; i++ {
		ts := base.Add(time.Duration(i) * 10 * time.Second)
		starts, stamps = append(starts, sb.Len()), append(stamps, ts)
		pad := 300 + (i*37)%900
		if i == 1500 {
			pad = 400000 // a line bigger than the first probe window
		}
		sb.WriteString(tsLine(ts, pad, ""))
		if i%7 == 0 { // lines without a timestamp, and one with an inner (older) timestamp
			sb.WriteString(`{"type":"summary","summary":"no stamp here"}` + "\n")
		}
		if i%11 == 0 {
			sb.WriteString(`{"type":"file-history-snapshot","snapshot":{"timestamp":"2020-01-01T00:00:00.000Z"},"timestamp":"` + ts.Format("2006-01-02T15:04:05.000Z") + `"}` + "\n")
		}
	}
	p := filepath.Join(t.TempDir(), "t.jsonl")
	os.WriteFile(p, []byte(sb.String()), 0o644)
	size := sb.Len()
	if size < 3<<20 {
		t.Fatalf("fixture too small: %d", size)
	}
	for _, i := range []int{0, 1, 1499, 1500, 1501, 2222, 3000, 3999} {
		want := starts[i]
		got := shellFindoff(t, p, stamps[i].Format("2006-01-02T15:04:05"), size)
		if got != want {
			t.Errorf("T=line %d: offset %d, want %d", i, got, want)
		}
		// 3s before line i (lines are 10s apart): still line i
		if i > 0 {
			if got := shellFindoff(t, p, stamps[i].Add(-3*time.Second).Format("2006-01-02T15:04:05"), size); got != want {
				t.Errorf("T=line %d-3s: offset %d, want %d", i, got, want)
			}
		}
	}
	if got := shellFindoff(t, p, "2020-01-01T00:00:00", size); got != 0 {
		t.Errorf("before everything: %d", got)
	}
	if got := shellFindoff(t, p, "2099-01-01T00:00:00", size); got != size {
		t.Errorf("after everything: %d want %d", got, size)
	}
	if got := shellFindoff(t, p, "", size); got != 0 {
		t.Errorf("unknown start must mean whole file: %d", got)
	}
}

func fakePsEtime(t *testing.T, ps, etime string) string {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\ncase \"$*\" in *pid=,etime=*) awk '{print $1, \"'"+etime+"'\"}' <<'EOF'\n"+ps+"\nEOF\n;; *etime*) echo '"+etime+"';; *) cat <<'EOF'\n"+ps+"\nEOF\n;; esac\n"), 0o755)
	return bin
}

func asstAt(ts time.Time, id, model string, in, out, cr, cc int) string {
	return strings.TrimSuffix(asst(id, "r"+id, model, in, out, cr, cc), "}\n") + `,"timestamp":"` + ts.UTC().Format("2006-01-02T15:04:05.000Z") + `"}` + "\n"
}

// Cost scope = since this claude process started (etime 10:00 -> start ~ now-10m), subagent files that are
// older than that are skipped, and a new process (different start) begins again.
func TestCostSinceProcessStart(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	f := newCtxFixture(t)
	now := time.Now()
	pre := now.Add(-3 * time.Hour)
	post := now.Add(-5 * time.Minute)
	f.append(f.main, asstAt(pre, "a1", "claude-opus-5-5", 1000, 1000, 0, 0)+asstAt(pre.Add(time.Minute), "a2", "claude-opus-5-5", 1000, 1000, 0, 0)+
		asstAt(post, "b1", "claude-opus-5-5", 100, 200, 0, 0))
	f.append(filepath.Join(f.subDir, "old.jsonl"), asstAt(pre, "s1", "claude-haiku-5-5", 5000, 5000, 0, 0))
	os.Chtimes(filepath.Join(f.subDir, "old.jsonl"), pre, pre)
	f.append(filepath.Join(f.subDir, "new.jsonl"), asstAt(pre, "s2", "claude-haiku-5-5", 7000, 7000, 0, 0)+asstAt(post, "s3", "claude-haiku-5-5", 10, 20, 0, 0))
	f.etime = "10:00"
	c, m := f.run(1<<30, 100)
	want := (100*4.0+200*20.0)/1e6 + (10*0.10+20*0.50)/1e6
	if c.CostPending || m.Start == 0 || absInt64(m.Start-(now.Unix()-600-5)) > 5 {
		t.Fatalf("%+v start %d\n%s", c, m.Start, f.lastOut)
	}
	if got := c.Cost; got != float64(int64(want*100+0.5))/100 {
		t.Fatalf("cost %v want ~%v (only post-start lines of main + the new subagent)\n%s", got, want, f.lastOut)
	}
	if n := len(f.cc.Sess["local|"+f.sid].Files); n != 2 {
		t.Fatalf("old subagent file must be skipped: %v", f.cc.Sess["local|"+f.sid].Files)
	}
	_, tot := sumFiles(f.cc, "local", f.sid)
	if tot.In != 110 || tot.Out != 220 {
		t.Fatalf("sums %+v", tot)
	}
	// run again after an append: still no pre-start lines, nothing double counted
	f.append(f.main, asstAt(now, "b2", "claude-opus-5-5", 1, 2, 0, 0))
	f.run(1<<30, 100)
	if _, tot := sumFiles(f.cc, "local", f.sid); tot.In != 111 || tot.Out != 222 {
		t.Fatalf("after append %+v", tot)
	}
	// a different process (started 2h ago) with the same session id: the cached sums are dropped and recounted
	f.etime = "02:00:00"
	f.run(1<<30, 100)
	if _, tot := sumFiles(f.cc, "local", f.sid); tot.In != 111 || tot.Out != 222 {
		// 2h ago is still after the pre lines (3h ago) except the first run's bounds: only post lines count
		t.Fatalf("restart %+v", tot)
	}
	f.etime = "04:00:00" // started before the old lines: they count now
	f.run(1<<30, 100)
	if _, tot := sumFiles(f.cc, "local", f.sid); tot.In < 2111 {
		t.Fatalf("earlier start must include the older lines: %+v", tot)
	}
}

func sumFiles(cc *costCache, host, sid string) (int, tokUsage) {
	var tot tokUsage
	sa := cc.Sess[host+"|"+sid]
	if sa == nil {
		return 0, tot
	}
	for _, n := range sa.Files {
		if a := cc.Files[fkey(host, sid, n)]; a != nil {
			for _, u := range a.Sums {
				tot.In, tot.Out, tot.CR, tot.CC = tot.In+u.In, tot.Out+u.Out, tot.CR+u.CR, tot.CC+u.CC
			}
		}
	}
	return len(sa.Files), tot
}

func TestPartialCost(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	body := asst("m1", "r1", "claude-opus-5-5", 1000000, 0, 0, 0) + asst("m2", "r2", "claude-mystery-9", 1000000, 0, 0, 0)
	c, d := parseClaudeTranscriptX(body)
	if c.Cost != 4 || !c.CostPartial {
		t.Fatalf("%+v", c)
	}
	if !strings.Contains(strings.Join(d, "\n"), "claude-mystery-9") || !strings.Contains(strings.Join(d, "\n"), "NO PRICE") {
		t.Fatalf("unpriced model must be listed: %v", d)
	}
	if s := fmtCostShort(c); s != "$4+" && s != "≈$4+" {
		t.Fatalf("label %q", s)
	}
	c.CostSrc = "transcript"
	if s := fmtCostShort(c); s != "≈$4+" {
		t.Fatalf("label %q", s)
	}
	var sb strings.Builder
	printCtx(&sb, []ctxRow{{"a", "claude", "", c}})
	if !strings.Contains(sb.String(), "≈$4.00+") {
		t.Fatalf("%s", sb.String())
	}
	// nothing priced -> still n/a
	if c2, _ := parseClaudeTranscriptX(asst("m", "r", "claude-mystery-9", 5, 5, 0, 0)); c2.Cost != -1 || c2.CostPartial {
		t.Fatalf("%+v", c2)
	}
	// the cache path too
	cc := newCostCache()
	cc.apply("h", "s", 0, []fileDelta{{Name: "main", Size: 10, NewOff: 10, Sums: map[string]tokUsage{"claude-opus-5-5": {1000000, 0, 0, 0}, "claude-mystery-9": {5, 5, 0, 0}}}}, time.Now())
	cost, pending, known, partial, _ := cc.cost("h", "s")
	if cost != 4 || pending || !known || !partial {
		t.Fatalf("%v %v %v %v", cost, pending, known, partial)
	}
	// new default prices
	for _, m := range []string{"claude-fable-5-2", "claude-opus-5", "claude-opus-4-8", "claude-opus-4-7", "claude-opus-4-6", "claude-sonnet-4-6", "claude-haiku-4-5", "claude-opus-5-5"} {
		if _, ok := priceFor(m); !ok {
			t.Errorf("no default price for %s", m)
		}
	}
	if p, _ := priceFor("claude-fable-5-2"); p != (Price{8, 40, 10, 0.20}) {
		t.Errorf("%+v", p)
	}
}

func TestGeminiWindowDefault(t *testing.T) {
	if w := windowForAgy("Gemini Neon (High)"); w != 1000000 {
		t.Fatal(w)
	}
	if defaultContextWindows()["gemini"] != 1000000 {
		t.Fatal("gemini default window")
	}
}

// rowid 0 is a real row (gen_metadata is 0-based): a db with one row, and the first of three, are read.
func TestAgyRowidZero(t *testing.T) {
	rows := [][]byte{agyBlob("Gemini Neon (High)", 10422, 337, 0, 0, 0, 0, "a"), agyBlob("Gemini Neon (High)", 9818, 232, 0, 10423, 0, 0, "b"), agyBlob("Gemini Neon (High)", 8460, 23432, 0, 20239, 0, 0, "c")}
	lines := func(from, to int) string {
		var b strings.Builder
		fmt.Fprintf(&b, "@@TADE 0\n@@SRC session 7 conv /x/conv.db\n#AMAX\t%d\n", to)
		for i := from; i <= to; i++ {
			fmt.Fprintf(&b, "#A\t%d\t%s\n", i, strings.ToUpper(hex.EncodeToString(rows[i])))
		}
		return b.String()
	}
	reqs := []ctxReq{{0, "agy", "/w", 0}}
	now := time.Now()
	// a single row 0
	cc := newCostCache()
	got, _ := parseCtxOutputCost(lines(0, 0), reqs, "h", cc, false, now)
	if got[0].Tokens != 10422 || got[0].Total != 10422+337 || got[0].Source != "agy-db" {
		t.Fatalf("%+v", got[0])
	}
	if off := cc.agyOffsets("h", now); off != "/x/conv.db\t0\n" {
		t.Fatalf("row 0 read must be remembered: %q", off)
	}
	// rows 0..2 in one go
	cc = newCostCache()
	got, _ = parseCtxOutputCost(lines(0, 2), reqs, "h", cc, false, now)
	wantTot := 10422 + 337 + 9818 + 232 + 10423 + 8460 + 23432 + 20239
	if got[0].Total != wantTot || got[0].Tokens != 8460+20239 || got[0].Model != "Gemini Neon (High)" || got[0].Window != 1000000 {
		t.Fatalf("%+v want total %d", got[0], wantTot)
	}
	if got[0].Pct != pctOf(28699, 1000000) {
		t.Fatalf("pct %v", got[0].Pct)
	}
	// nothing read yet -> no offsets line (script defaults to -1)
	if off := newCostCache().agyOffsets("h", now); off != "" {
		t.Fatalf("%q", off)
	}
	// an old cache entry (rowid semantics v1) is dropped, not double counted
	cc = newCostCache()
	cc.Agy["h|/x/conv.db"] = &agyAcc{Last: 1, Tot: tokUsage{In: 99}, Turns: 1, Seen: now.Unix()}
	got, _ = parseCtxOutputCost(lines(0, 1), reqs, "h", cc, false, now)
	if got[0].Total != 10422+337+9818+232+10423 {
		t.Fatalf("%+v", got[0])
	}
}

func agyFixture(t *testing.T, fake string) (home, bin string, reqs []ctxReq) {
	home = t.TempDir()
	cd := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	os.MkdirAll(cd, 0o755)
	id := "aaaaaaaa-0000-0000-0000-000000000001"
	os.WriteFile(filepath.Join(cd, id+".db"), []byte("SQLite format 3"), 0o644)
	os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "history.jsonl"), []byte(`{"conversationId":"`+id+`","cwd":"/work/proj"}`+"\n"), 0o644)
	bin = fakeBin(t, "    1     0 -zsh\n  300     1 -zsh\n  301   300 agy")
	os.WriteFile(filepath.Join(bin, "sqlite3"), []byte(fake), 0o755)
	return home, bin, []ctxReq{{0, "agy", "/work/proj", 300}}
}

// A WAL db with no -wal/-shm fails plain mode=ro with SQLITE_CANTOPEN; the script retries with immutable=1.
func TestAgyImmutableRetry(t *testing.T) {
	rows := filepath.Join(t.TempDir(), "rows")
	var rb strings.Builder
	for i, r := range [][]byte{agyBlob("Gemini Neon (High)", 10422, 337, 0, 0, 0, 0, "a"), agyBlob("Gemini Neon (High)", 9818, 232, 0, 10423, 0, 0, "b"), agyBlob("Gemini Neon (High)", 8460, 23432, 0, 20239, 0, 0, "c")} {
		fmt.Fprintf(&rb, "%d\t%s\n", i, strings.ToUpper(hex.EncodeToString(r)))
	}
	os.WriteFile(rows, []byte(rb.String()), 0o644)
	home, bin, reqs := agyFixture(t, `#!/bin/sh
echo "$*" >> "$ROWS.log"
case "$*" in *immutable=1*) ;; *) echo "Error: unable to open database file (14)" >&2; exit 14;; esac
case "$*" in *"max(rowid)"*) echo 2;; *) n=${*##*rowid>}; n=${n%% *}; awk -F'\t' -v n="$n" '$1>n' "$ROWS";; esac
`)
	got, meta, out := runScript(t, home, bin, reqs, ctxOpts{}, "ROWS="+rows)
	if got[0].Source != "agy-db" || got[0].Tokens != 8460+20239 || got[0].Model != "Gemini Neon (High)" {
		t.Fatalf("%+v %+v\n%s", got[0], meta[0], out)
	}
	if !strings.Contains(out, "#A\t0\t") {
		t.Fatalf("row 0 must be read:\n%s", out)
	}
	if !strings.Contains(strings.Join(meta[0].Detail, "\n"), "immutable=1") {
		t.Fatalf("debug must mention the fallback: %v", meta[0].Detail)
	}
	lg, _ := os.ReadFile(rows + ".log")
	if !strings.Contains(string(lg), "mode=ro\n") && !strings.Contains(string(lg), "mode=ro ") {
		t.Fatalf("mode=ro must be tried first: %s", lg)
	}
	// incremental from the cache: offset 2 read -> nothing new, but the db is still read as mode=ro&immutable=1
	_, _, out = runScript(t, home, bin, reqs, ctxOpts{AgyOffsets: filepath.Join(home, ".gemini", "antigravity-cli", "conversations", "aaaaaaaa-0000-0000-0000-000000000001.db") + "\t2\n"}, "ROWS="+rows)
	if strings.Contains(out, "#A\t") {
		t.Fatalf("%s", out)
	}
}

// When both forms fail the sqlite3 error text reaches --debug instead of a silent "0 of 0".
func TestAgySqliteErrorSurfaced(t *testing.T) {
	home, bin, reqs := agyFixture(t, "#!/bin/sh\necho 'Error: database is locked (5)' >&2\nexit 5\n")
	got, meta, out := runScript(t, home, bin, reqs, ctxOpts{})
	if got[0].hasData() {
		t.Fatalf("%+v", got[0])
	}
	d := strings.Join(meta[0].Detail, "\n")
	if !strings.Contains(out, "#ASQLERR") || !strings.Contains(d, "database is locked") {
		t.Fatalf("%s\n%v", out, meta[0].Detail)
	}
}

func TestNoMatchWhyIsPerCLI(t *testing.T) {
	for _, k := range []string{"claude", "codex", "agy", "grok"} {
		w := noMatchWhy(k)
		if !strings.Contains(w, k) {
			t.Errorf("%s: %q", k, w)
		}
		if k != "claude" && strings.Contains(w, "claude") {
			t.Errorf("%s message mentions claude: %q", k, w)
		}
	}
}

// loadConfig never rewrites an existing config (even unreadable ones), only creates a missing one,
// and everything lives under TADE_HOME.
func TestTadeHomeAndConfigNotRewritten(t *testing.T) {
	h := t.TempDir()
	t.Setenv("TADE_HOME", h)
	if homeDir() != h || ctxCachePath() != filepath.Join(h, "ctxcache.json") || configPath() != filepath.Join(h, "config.json") {
		t.Fatal(homeDir(), ctxCachePath())
	}
	loadConfig() // missing: NOT created either (defaults live in memory)
	if _, err := os.Stat(configPath()); err == nil {
		t.Fatal("loadConfig must not write config.json")
	}
	if _, err := os.Stat(h); err == nil {
		if es, _ := os.ReadDir(h); len(es) > 0 {
			t.Fatal("loadConfig must not create anything under TADE_HOME", es)
		}
	}
	custom := []byte(`{"sidebar_width": 50}` + "\n")
	os.WriteFile(configPath(), custom, 0o600)
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(configPath(), old, old)
	c := loadConfig()
	st, _ := os.Stat(configPath())
	b, _ := os.ReadFile(configPath())
	if string(b) != string(custom) || st.ModTime().After(old.Add(time.Minute)) || c.SidebarWidth != 50 {
		t.Fatalf("existing config touched: %s %v", b, st.ModTime())
	}
	// a config that cannot be read as a file (here: a directory) is left alone, not replaced by the defaults
	h2 := t.TempDir()
	t.Setenv("TADE_HOME", h2)
	os.MkdirAll(filepath.Join(h2, "config.json"), 0o755)
	loadConfig()
	if st, err := os.Stat(filepath.Join(h2, "config.json")); err != nil || !st.IsDir() {
		t.Fatal("unreadable config replaced")
	}
	// a persistent cache goes to TADE_HOME, never ~/.tade
	hh := t.TempDir()
	t.Setenv("HOME", hh)
	t.Setenv("TADE_HOME", h)
	tr := newTracker()
	tr.ensureCache() // AC29: the cache is loaded lazily
	tr.cm.cc.save(tr.cm.persist)
	if _, err := os.Stat(filepath.Join(h, "ctxcache.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(hh, ".tade")); err == nil {
		t.Fatal("wrote under ~/.tade although TADE_HOME is set")
	}
}

// `tade agents` must not scan transcripts for cost.
func TestNoCostSkipsScan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := newCtxMgr()
	m.noCost = true
	m.fetch("", []Pane{{Kind: "codex", Dir: "/nonexistent", PID: 0}})
	if len(m.lastCost) != 0 {
		t.Fatal("cost scan ran although noCost is set")
	}
	m2 := newCtxMgr()
	m2.fetch("", []Pane{{Kind: "codex", Dir: "/nonexistent", PID: 0}})
	if len(m2.lastCost) == 0 {
		t.Fatal("control: cost scan should run by default")
	}
}
