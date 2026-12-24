package main

// Token usage for Google Antigravity CLI (agy). Each conversation is a SQLite file
// ~/.gemini/antigravity-cli/conversations/<uuid>.db; table gen_metadata holds one protobuf blob
// (column data) per LLM turn. Layout (reverse-engineered, see codeburn / agent-walker docs):
//   #1       message
//     #1.#4  ModelUsageStats: #2 input (uncached) #3 output (= #9 + #10) #4 cache write #5 cache read
//                             #9 thinking #10 response #11 response id (dedupe)
//     #1.#21 model name (string)
//     #1.#9  { #4 timestamp, #10 maybe context used/window — unverified, shown in --debug only }
// The host script (c_agy in ctx.go) only prints "#A\t<rowid>\t<hex>" lines; everything is decoded here
// by a minimal protobuf wire reader (no dependencies).

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const agyDefaultWindow = 1000000

type pbField struct {
	Num, Wt int
	V       uint64
	B       []byte
}

func pbVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * uint(i))
		if b[i] < 0x80 {
			return v, i + 1
		}
	}
	return 0, 0
}

// pbParse reads the top-level fields of a protobuf message. Groups are skipped (not recorded).
func pbParse(b []byte) ([]pbField, error) {
	var out []pbField
	depth := 0
	for len(b) > 0 {
		key, n := pbVarint(b)
		if n == 0 {
			return out, errors.New("bad varint")
		}
		b = b[n:]
		num, wt := int(key>>3), int(key&7)
		if num == 0 {
			return out, errors.New("field 0")
		}
		f := pbField{Num: num, Wt: wt}
		switch wt {
		case 0:
			v, n := pbVarint(b)
			if n == 0 {
				return out, errors.New("bad varint value")
			}
			f.V, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return out, errors.New("short fixed64")
			}
			for i := 7; i >= 0; i-- {
				f.V = f.V<<8 | uint64(b[i])
			}
			f.B, b = b[:8], b[8:]
		case 2:
			l, n := pbVarint(b)
			if n == 0 || l > uint64(len(b)-n) {
				return out, errors.New("bad length")
			}
			f.B, b = b[n:n+int(l)], b[n+int(l):]
		case 3:
			depth++
			continue
		case 4:
			if depth == 0 {
				return out, errors.New("stray end group")
			}
			depth--
			continue
		case 5:
			if len(b) < 4 {
				return out, errors.New("short fixed32")
			}
			for i := 3; i >= 0; i-- {
				f.V = f.V<<8 | uint64(b[i])
			}
			f.B, b = b[:4], b[4:]
		default:
			return out, errors.New("bad wire type")
		}
		if depth == 0 {
			out = append(out, f)
		}
	}
	if depth != 0 {
		return out, errors.New("unterminated group")
	}
	return out, nil
}

func pbFirst(fs []pbField, num int) (pbField, bool) {
	for _, f := range fs {
		if f.Num == num {
			return f, true
		}
	}
	return pbField{}, false
}

type agyTurn struct {
	Model            string
	In, Out, CC, CR  int
	Think, Resp      int
	HasOut, HasSplit bool
	ID               string
	CtxRaw           string // #1.#9.#10, undecoded, for --debug
}

var (
	errAgyNoUsage  = errors.New("no usage stats")
	errAgyMismatch = errors.New("output != thinking + response")
)

func pbRaw(f pbField) string {
	switch f.Wt {
	case 0:
		return "varint " + strconv.FormatUint(f.V, 10)
	case 2:
		h := hex.EncodeToString(f.B)
		if len(h) > 48 {
			h = h[:48] + "…"
		}
		return "bytes " + h
	}
	return fmt.Sprintf("wt%d %d", f.Wt, f.V)
}

// decodeAgyRow decodes one gen_metadata blob.
func decodeAgyRow(b []byte) (agyTurn, error) {
	var t agyTurn
	top, err := pbParse(b)
	m, ok := pbFirst(top, 1)
	if !ok || m.Wt != 2 {
		if err != nil {
			return t, err
		}
		return t, errAgyNoUsage
	}
	mf, _ := pbParse(m.B)
	if s, ok := pbFirst(mf, 21); ok && s.Wt == 2 {
		t.Model = string(s.B)
	}
	if s, ok := pbFirst(mf, 9); ok && s.Wt == 2 {
		sf, _ := pbParse(s.B)
		if c, ok := pbFirst(sf, 10); ok {
			t.CtxRaw = pbRaw(c)
		}
	}
	u, ok := pbFirst(mf, 4)
	if !ok || u.Wt != 2 {
		return t, errAgyNoUsage
	}
	uf, _ := pbParse(u.B)
	num := func(n int) (int, bool) {
		f, ok := pbFirst(uf, n)
		if !ok || f.Wt != 0 {
			return 0, false
		}
		return int(f.V), true
	}
	t.In, _ = num(2)
	var hasOut, hasTh, hasRe bool
	t.Out, hasOut = num(3)
	t.CC, _ = num(4)
	t.CR, _ = num(5)
	t.Think, hasTh = num(9)
	t.Resp, hasRe = num(10)
	t.HasOut = hasOut
	if hasOut && hasTh && hasRe {
		t.HasSplit = true
		if t.Out != t.Think+t.Resp {
			return t, errAgyMismatch
		}
	}
	if !hasOut && (hasTh || hasRe) {
		t.Out = t.Think + t.Resp
	}
	if id, ok := pbFirst(uf, 11); ok {
		if id.Wt == 2 {
			t.ID = string(id.B)
		} else {
			t.ID = strconv.FormatUint(id.V, 10)
		}
	}
	if t.In+t.Out+t.CC+t.CR == 0 {
		return t, errAgyNoUsage
	}
	return t, nil
}

// agyAcc is the cumulative state for one conversation db (persisted in the cost cache, so each run only
// reads rows with rowid > Last; gen_metadata rowids start at 0).

func newAgyAcc(seen int64) *agyAcc { return &agyAcc{V: 2, Last: -1, Max: -1, Seen: seen} }

type agyAcc struct {
	V       int      `json:"v"`    // 2 = rowids are 0-based and Last=-1 means "nothing read yet" (older caches are dropped)
	Last    int64    `json:"last"` // highest rowid folded
	Max     int64    `json:"max"`
	stored  int64    // Seen as the file has it
	Seen    int64    `json:"seen"`
	Tot     tokUsage `json:"tot"`
	Turns   int      `json:"turns"`
	Dropped int      `json:"dropped"`
	IDs     []string `json:"ids,omitempty"` // recent response ids (dedupe)
	Model   string   `json:"model"`
	CtxTok  int      `json:"ctx_tok"`
	CtxRaw  string   `json:"ctx_raw,omitempty"`
}

func (a *agyAcc) addRow(rowid int64, data []byte) {
	if rowid <= a.Last {
		return
	}
	a.Last = rowid
	t, err := decodeAgyRow(data)
	if err != nil {
		if err == errAgyMismatch {
			a.Dropped++
		}
		return
	}
	if t.ID != "" {
		for _, id := range a.IDs {
			if id == t.ID {
				return
			}
		}
		a.IDs = append(a.IDs, t.ID)
		if len(a.IDs) > 64 {
			a.IDs = a.IDs[len(a.IDs)-64:]
		}
	}
	a.Tot.In += t.In
	a.Tot.Out += t.Out
	a.Tot.CC += t.CC
	a.Tot.CR += t.CR
	a.Turns++
	if t.Model != "" {
		a.Model = t.Model
	}
	a.CtxTok = t.In + t.CR + t.CC
	if t.CtxRaw != "" {
		a.CtxRaw = t.CtxRaw
	}
}

func windowForAgy(model string) int {
	m := strings.ToLower(model)
	best, win := 0, agyDefaultWindow
	for k, v := range ctxWindowTable {
		if lk := strings.ToLower(k); strings.Contains(m, lk) && len(lk) > best && v > 0 {
			best, win = len(lk), v
		}
	}
	return win
}

// ctx renders the accumulated state. Cost stays n/a unless config "prices" has an entry for the model.
func (a *agyAcc) ctx() (Ctx, []string) {
	c := naCtx()
	d := []string{fmt.Sprintf("agy db: %d turns counted, %d dropped (output != thinking+response), last rowid %d of %d", a.Turns, a.Dropped, a.Last, a.Max)}
	if a.CtxRaw != "" {
		d = append(d, "agy raw #1.#9.#10 (unverified context field): "+a.CtxRaw)
	}
	if a.Turns == 0 {
		return c, d
	}
	c.Model, c.Tokens, c.Source = a.Model, a.CtxTok, "agy-db"
	c.Window = windowForAgy(a.Model)
	c.Pct = pctOf(c.Tokens, c.Window)
	c.Total = a.Tot.In + a.Tot.Out + a.Tot.CC + a.Tot.CR
	if p, ok := priceFor(a.Model); ok {
		c.Cost = (float64(a.Tot.In)*p.In + float64(a.Tot.Out)*p.Out + float64(a.Tot.CC)*p.CacheWrite + float64(a.Tot.CR)*p.CacheRead) / 1e6
		c.CostSrc = "agy-db"
		d = append(d, fmt.Sprintf("cost $%.4f from config prices", c.Cost))
	} else {
		d = append(d, fmt.Sprintf("%s: in=%d out=%d cache_read=%d cache_write=%d  NO PRICE (add it to config \"prices\")", a.Model, a.Tot.In, a.Tot.Out, a.Tot.CR, a.Tot.CC))
	}
	return c, d
}

// agyFold applies the "#A…" lines of one script section to the cached accumulator and renders it.
func (cc *costCache) agyFold(host string, m ctxMeta, body string, now time.Time) (Ctx, []string) {
	if m.Path == "" {
		return naCtx(), nil
	}
	key := host + "|" + m.Path
	a := cc.Agy[key]
	if a == nil || a.V < 2 {
		a = newAgyAcc(now.Unix())
		cc.Agy[key] = a
		cc.bigDirty = true
	}
	a.Seen = now.Unix()
	if a.Seen-a.stored >= int64(seenEvery/time.Second) {
		cc.bigDirty = true
	}
	last, mx := a.Last, a.Max
	var notes []string
	for _, l := range strings.Split(body, "\n") {
		switch {
		case l == "#ANOSQLITE":
			notes = append(notes, "agy db: the sqlite3 CLI is not installed on that host, so the conversation db cannot be read")
		case l == "#ASQLERR":
			notes = append(notes, "agy db: sqlite3 could not read gen_metadata (both mode=ro and mode=ro&immutable=1 failed)")
		case strings.HasPrefix(l, "#AERR\t"):
			notes = append(notes, "agy db: sqlite3 said: "+strings.TrimSpace(l[6:]))
		case l == "#AIMMUTABLE":
			notes = append(notes, "agy db: opened with mode=ro&immutable=1 (plain mode=ro failed: WAL db without -shm); fine for a reader, but anything still only in a -wal file would not be seen")
		case l == "#ARESET":
			*a = *newAgyAcc(now.Unix())
			cc.bigDirty = true
		case strings.HasPrefix(l, "#AMAX\t"):
			a.Max, _ = strconv.ParseInt(strings.TrimSpace(l[6:]), 10, 64)
		case strings.HasPrefix(l, "#A\t"):
			f := strings.Split(l, "\t")
			if len(f) < 3 {
				continue
			}
			id, err := strconv.ParseInt(f[1], 10, 64)
			raw, err2 := hex.DecodeString(strings.TrimSpace(f[2]))
			if err != nil || err2 != nil {
				continue
			}
			a.addRow(id, raw)
		}
	}
	if a.Last != last || a.Max != mx {
		cc.bigDirty = true
	}
	c, d := a.ctx()
	d = append(notes, d...)
	if c.Source == "agy-db" {
		if m.How == "cwd" {
			c.Source, c.Cost, c.CostSrc = "agy-db?", -1, ""
		}
		if a.Last < a.Max {
			c.CostPending = true // still catching up (per-run byte cap): read again soon
		}
	}
	return c, d
}

// agyOffsets renders "path\tlast rowid" lines for the script.
func (cc *costCache) agyOffsets(host string, now time.Time) string {
	var b strings.Builder
	for k, a := range cc.Agy {
		if strings.HasPrefix(k, host+"|") && a.V >= 2 && a.Last >= 0 && now.Sub(time.Unix(a.Seen, 0)) < cacheTTL {
			fmt.Fprintf(&b, "%s\t%d\n", strings.TrimPrefix(k, host+"|"), a.Last)
		}
	}
	return b.String()
}
