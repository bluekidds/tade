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

func pbV(num int, v uint64) []byte {
	b := pbKey(num, 0)
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}
func pbKey(num, wt int) []byte {
	k := uint64(num<<3 | wt)
	var b []byte
	for k >= 0x80 {
		b = append(b, byte(k)|0x80)
		k >>= 7
	}
	return append(b, byte(k))
}
func pbL(num int, body []byte) []byte {
	b := pbKey(num, 2)
	n := len(body)
	for n >= 0x80 {
		b = append(b, byte(n)|0x80)
		n >>= 7
	}
	b = append(b, byte(n))
	return append(b, body...)
}
func cat(parts ...[]byte) []byte {
	var o []byte
	for _, p := range parts {
		o = append(o, p...)
	}
	return o
}

// agyBlob builds one gen_metadata row: #1{ #4{usage} #9{#4 ts, #10 ctx} #21 model }
func agyBlob(model string, in, out, cw, cr, think, resp uint64, id string) []byte {
	u := cat(pbV(2, in), pbV(3, out), pbV(4, cw), pbV(5, cr))
	if think+resp > 0 {
		u = cat(u, pbV(9, think), pbV(10, resp))
	}
	if id != "" {
		u = cat(u, pbL(11, []byte(id)))
	}
	m := cat(pbL(4, u), pbL(9, cat(pbV(4, 1766000000), pbV(10, 123456))), pbL(21, []byte(model)))
	return pbL(1, m)
}

func TestAgyDecodeLayout(t *testing.T) {
	d, err := decodeAgyRow(agyBlob("gemini-3-pro", 1000, 70, 200, 5000, 50, 20, "r1"))
	if err != nil || d.Model != "gemini-3-pro" || d.In != 1000 || d.Out != 70 || d.CC != 200 || d.CR != 5000 || d.ID != "r1" || d.CtxRaw != "varint 123456" {
		t.Fatalf("%+v %v", d, err)
	}
	// unknown wire types are skipped: fixed32/fixed64/group around the usage message
	extra := cat([]byte{0x15, 1, 2, 3, 4}, []byte{0x11, 1, 2, 3, 4, 5, 6, 7, 8}, []byte{0x1b, 0x08, 0x01, 0x1c}, agyBlob("m", 1, 0, 0, 0, 0, 0, ""))
	if d, err := decodeAgyRow(extra); err != nil || d.In != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := decodeAgyRow([]byte{0x0a, 0x7f, 1}); err == nil {
		t.Fatal("truncated length must fail")
	}
	if _, err := decodeAgyRow(pbL(1, pbL(21, []byte("x")))); err != errAgyNoUsage {
		t.Fatalf("no usage: %v", err)
	}
}

func TestAgyValidationDedupeIncremental(t *testing.T) {
	a := &agyAcc{}
	a.addRow(1, agyBlob("gemini-3-pro", 100, 30, 0, 0, 10, 20, "a"))
	a.addRow(2, agyBlob("gemini-3-pro", 999, 31, 0, 0, 10, 20, "bad")) // 31 != 10+20: dropped
	a.addRow(3, agyBlob("gemini-3-pro", 100, 30, 0, 0, 10, 20, "a"))   // same response id: counted once
	a.addRow(4, agyBlob("gemini-3-pro", 200, 40, 50, 1000, 15, 25, "c"))
	a.addRow(4, agyBlob("gemini-3-pro", 5, 5, 0, 0, 0, 0, "dup-rowid")) // rowid already folded
	if a.Turns != 2 || a.Dropped != 1 || a.Tot != (tokUsage{300, 70, 1000, 50}) || a.CtxTok != 1250 || a.Last != 4 {
		t.Fatalf("%+v", a)
	}
	c, _ := a.ctx()
	if c.Source != "agy-db" || c.Window != 1000000 || c.Tokens != 1250 || c.Pct != 0.1 || c.Total != 1420 || c.Cost != -1 {
		t.Fatalf("%+v", c)
	}
	// config prices make a cost; context_windows overrides the window
	oldP, oldW := priceTable, ctxWindowTable
	defer func() { priceTable, ctxWindowTable = oldP, oldW }()
	priceTable = map[string]Price{"gemini-3": {1, 2, 3, 4}}
	ctxWindowTable = map[string]int{"gemini-3-pro": 500000}
	c, _ = a.ctx()
	want := (300*1.0 + 70*2.0 + 50*3.0 + 1000*4.0) / 1e6
	if c.Window != 500000 || c.Cost != want {
		t.Fatalf("%+v want cost %v", c, want)
	}
}

func agyLines(rows map[int][]byte, max int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "@@TADE 0\n@@SRC session 7 conv /x/conv.db\n#AMAX\t%d\n", max)
	for i := 1; i <= max; i++ {
		if r, ok := rows[i]; ok {
			fmt.Fprintf(&b, "#A\t%d\t%s\n", i, strings.ToUpper(hex.EncodeToString(r)))
		}
	}
	return b.String()
}

func TestAgyIncrementalViaCache(t *testing.T) {
	cc := newCostCache()
	reqs := []ctxReq{{0, "agy", "/w", 0}}
	now := time.Now()
	r := map[int][]byte{1: agyBlob("gemini-3-pro", 100, 30, 0, 0, 10, 20, "a"), 2: agyBlob("gemini-3-pro", 200, 5, 0, 100, 2, 3, "b")}
	got, _ := parseCtxOutputCost(agyLines(r, 2), reqs, "mini", cc, false, now)
	if got[0].Tokens != 300 || got[0].Total != 435 || got[0].Source != "agy-db" {
		t.Fatalf("%+v", got[0])
	}
	if off := cc.agyOffsets("mini", now); off != "/x/conv.db\t2\n" {
		t.Fatalf("offsets %q", off)
	}
	// second run only carries rowid 3 and sums on top of the cache
	got, _ = parseCtxOutputCost(agyLines(map[int][]byte{3: agyBlob("gemini-3-pro", 50, 5, 0, 400, 2, 3, "c")}, 3), reqs, "mini", cc, false, now)
	if got[0].Tokens != 450 || got[0].Total != 435+455 {
		t.Fatalf("%+v", got[0])
	}
	// behind max (byte cap): pending, so tade reads again soon
	got, _ = parseCtxOutputCost(agyLines(nil, 9), reqs, "mini", cc, false, now)
	if !got[0].CostPending {
		t.Fatalf("%+v", got[0])
	}
	// the db was recreated: max < last -> script says ARESET
	got, _ = parseCtxOutputCost("@@TADE 0\n@@SRC session 7 conv /x/conv.db\n#ARESET\n#AMAX\t1\n#A\t1\t"+hex.EncodeToString(agyBlob("m", 7, 1, 0, 0, 0, 0, ""))+"\n", reqs, "mini", cc, false, now)
	if got[0].Tokens != 7 || got[0].Total != 8 {
		t.Fatalf("%+v", got[0])
	}
	// the cache survives a save/load round trip
	p := filepath.Join(t.TempDir(), "c.json")
	cc.save(p)
	if off := loadCostCache(p).agyOffsets("mini", now); off != "/x/conv.db\t1\n" {
		t.Fatalf("persisted offsets %q", off)
	}
}

func fakeBin(t *testing.T, ps string) string {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\ncat <<'EOF'\n"+ps+"\nEOF\n"), 0o755)
	return bin
}

func runScript(t *testing.T, home, bin string, reqs []ctxReq, o ctxOpts, env ...string) (map[int]Ctx, map[int]ctxMeta, string) {
	c := exec.Command("sh", "-c", ctxScriptOpt(reqs, o))
	c.Env = append(os.Environ(), append([]string{"HOME=" + home, "CLAUDE_CONFIG_DIR=", "PATH=" + bin + ":" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir()}, env...)...)
	out, err := c.Output()
	if err != nil {
		t.Fatal(err, string(out))
	}
	g, m := parseCtxOutputCost(string(out), reqs, "", newCostCache(), false, time.Now())
	return g, m, string(out)
}

func TestAgyScriptFakeSqlite(t *testing.T) {
	home := t.TempDir()
	cd := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	os.MkdirAll(cd, 0o755)
	mine, other, empty := "aaaaaaaa-0000-0000-0000-000000000001", "bbbbbbbb-0000-0000-0000-000000000002", "cccccccc-0000-0000-0000-000000000003"
	os.WriteFile(filepath.Join(cd, mine+".db"), []byte("SQLite format 3"), 0o644)
	os.WriteFile(filepath.Join(cd, other+".db"), []byte("SQLite format 3"), 0o644)
	os.WriteFile(filepath.Join(cd, empty+".db"), nil, 0o644)
	later := time.Now().Add(time.Minute)
	os.Chtimes(filepath.Join(cd, other+".db"), later, later) // newest, but belongs to another workspace
	os.WriteFile(filepath.Join(home, ".gemini", "antigravity-cli", "history.jsonl"),
		[]byte(`{"conversationId":"`+mine+`","cwd":"/work/proj"}`+"\n"+`{"conversationId":"`+other+`","cwd":"/work/else"}`+"\n"), 0o644)
	rows := filepath.Join(t.TempDir(), "rows")
	var rb strings.Builder
	for i, r := range [][]byte{agyBlob("gemini-3-pro", 100, 30, 0, 0, 10, 20, "a"), agyBlob("gemini-3-pro", 200, 5, 0, 100, 2, 3, "b"), agyBlob("gemini-3-pro", 40, 4, 0, 900, 1, 3, "c")} {
		fmt.Fprintf(&rb, "%d\t%s\n", i+1, strings.ToUpper(hex.EncodeToString(r)))
	}
	os.WriteFile(rows, []byte(rb.String()), 0o644)
	bin := fakeBin(t, "    1     0 -zsh\n  300     1 -zsh\n  301   300 agy")
	os.WriteFile(filepath.Join(bin, "sqlite3"), []byte(`#!/bin/sh
echo "$*" >> "$ROWS.log"
case "$*" in *"max(rowid)"*) echo 3;; *) n=${*##*rowid>}; n=${n%% *}; awk -F'\t' -v n="$n" '$1>n' "$ROWS";; esac
`), 0o755)
	reqs := []ctxReq{{0, "agy", "/work/proj", 300}}
	got, meta, out := runScript(t, home, bin, reqs, ctxOpts{}, "ROWS="+rows)
	if meta[0].How != "session" || !strings.HasSuffix(meta[0].Path, mine+".db") || got[0].Tokens != 940 || got[0].Source != "agy-db" {
		t.Fatalf("%+v %+v\n%s", got[0], meta[0], out)
	}
	if lg, _ := os.ReadFile(rows + ".log"); !strings.Contains(string(lg), "file:") || !strings.Contains(string(lg), "mode=ro") || !strings.Contains(string(lg), "-readonly") {
		t.Fatalf("sqlite3 must be opened read-only: %s", lg)
	}
	// incremental: with offset 2 only row 3 is requested
	o := ctxOpts{AgyOffsets: filepath.Join(cd, mine+".db") + "\t2\n"}
	_, _, out = runScript(t, home, bin, reqs, o, "ROWS="+rows)
	if strings.Contains(out, "#A\t1\t") || strings.Contains(out, "#A\t2\t") || !strings.Contains(out, "#A\t3\t") {
		t.Fatalf("incremental rows:\n%s", out)
	}
	// unknown cwd -> newest non-empty db, uncertain
	got, meta, _ = runScript(t, home, bin, []ctxReq{{0, "agy", "/nowhere", 0}}, ctxOpts{}, "ROWS="+rows)
	if meta[0].How != "cwd" || got[0].Source != "agy-db?" || !strings.HasSuffix(meta[0].Path, other+".db") {
		t.Fatalf("%+v %+v", got[0], meta[0])
	}
	// no sqlite3 -> n/a
	os.Remove(filepath.Join(bin, "sqlite3"))
	if _, err := exec.LookPath("sqlite3"); err == nil {
		t.Skip("real sqlite3 on PATH")
	}
	got, _, _ = runScript(t, home, bin, reqs, ctxOpts{}, "ROWS="+rows)
	if got[0].hasData() {
		t.Fatalf("%+v", got[0])
	}
}

func TestAgyMerge(t *testing.T) {
	p := Pane{Kind: "agy"}
	tr := Ctx{Pct: 12, Tokens: 120000, Window: 1000000, Source: "agy-db", Cost: -1, Weekly: -1, Session: -1, Model: "gemini-3-pro"}
	c := mergeCtx(p, naCtx(), tr)
	if c.Source != "agy-db" || c.Pct != 12 {
		t.Fatalf("%+v", c)
	}
	// an uncertain db loses to the agy footer
	tr.Source = "agy-db?"
	scr := naCtx()
	scr.Pct, scr.Source = 40, "screen"
	if c := mergeCtx(p, scr, tr); c.Source != "screen" || c.Pct != 40 {
		t.Fatalf("%+v", c)
	}
	if c := mergeCtx(p, naCtx(), tr); c.Source != "agy-db?" {
		t.Fatalf("%+v", c)
	}
}

func codexRollout(cwd string, in int) string {
	return `{"type":"session_meta","payload":{"cwd":"` + cwd + `"}}` + "\n" +
		`{"type":"turn_context","payload":{"model":"gpt-5-codex"}}` + "\n" +
		fmt.Sprintf(`{"payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d,"input_tokens":%d,"cached_input_tokens":%d,"output_tokens":100},"last_token_usage":{"input_tokens":%d},"model_context_window":258400}}}`, in+100, in, in/2, in) + "\n"
}

func TestCodexMapping(t *testing.T) {
	home := t.TempDir()
	day := filepath.Join(home, ".codex", "sessions", "2026", "12", "19")
	os.MkdirAll(day, 0o755)
	u1, u2 := "019b0000-aaaa-bbbb-cccc-000000000001", "019b0000-aaaa-bbbb-cccc-000000000002"
	os.WriteFile(filepath.Join(day, "rollout-2026-12-19T01-00-00-"+u1+".jsonl"), []byte(codexRollout("/work/a", 25840)), 0o644)
	os.WriteFile(filepath.Join(day, "rollout-2026-12-19T02-00-00-"+u2+".jsonl"), []byte(codexRollout("/work/a", 51680)), 0o644) // newer, same cwd
	later := time.Now().Add(time.Minute)
	os.Chtimes(filepath.Join(day, "rollout-2026-12-19T02-00-00-"+u2+".jsonl"), later, later)
	ps := "    1     0 -zsh\n  300     1 -zsh\n  301   300 codex resume " + u1 + "\n  400     1 -zsh\n  401   400 codex\n  500     1 -zsh\n  501   500 node /usr/lib/@openai/codex/bin/codex.js --session " + u2
	bin := fakeBin(t, ps)
	reqs := []ctxReq{{0, "codex", "/work/a", 300}, {1, "codex", "/work/a", 400}, {2, "codex", "/work/zzz", 500}}
	got, meta, out := runScript(t, home, bin, reqs, ctxOpts{})
	if meta[0].How != "resume" || got[0].Tokens != 25840 || got[0].Source != "transcript" {
		t.Errorf("resume <uuid> must pick its own rollout, not the newest: %+v %+v\n%s", got[0], meta[0], out)
	}
	if meta[1].How != "cwd" || got[1].Source != "transcript?" || got[1].Tokens != 51680 {
		t.Errorf("cwd fallback must be uncertain: %+v %+v", got[1], meta[1])
	}
	if meta[2].How != "resume" || got[2].Tokens != 51680 {
		t.Errorf("--session <uuid>: %+v %+v", got[2], meta[2])
	}
	// uncertain transcript yields to the codex footer
	p := Pane{Kind: "codex"}
	scr := naCtx()
	scr.Pct, scr.Source = 33, "screen"
	if c := mergeCtx(p, scr, got[1]); c.Source != "screen" || c.Pct != 33 {
		t.Errorf("%+v", c)
	}
}

func TestCodexCostFromConfigPrices(t *testing.T) {
	body := codexRollout("/w", 1000000)
	if c := parseCodexRollout(body); c.Cost != -1 {
		t.Fatalf("no default price: %+v", c)
	}
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = map[string]Price{"gpt-5-codex": {1.25, 10, 0, 0.125}}
	c := parseCodexRollout(body)
	want := (500000*1.25 + 500000*0.125 + 100*10.0) / 1e6
	if c.Cost != want || c.CostSrc != "transcript" {
		t.Fatalf("%+v want %v", c, want)
	}
}
