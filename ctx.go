package main

// Per-session context / token monitoring ("like Claude's context %") for every agent CLI,
// local or linked over ssh. Sources, best first:
//   statusline  – the claude-pulse line at the bottom of a Claude pane ("Context 29% $42.12 …")
//   transcript  – the CLI's own session log (claude jsonl, codex rollout, grok summary.json),
//                 read with ONE batched shell script per host, at most every ctxEvery per host
//   screen      – generic patterns on the already captured pane text ("57% context", "1.2k tokens")
// No extra captures are made: the Tracker keeps what it parsed from its normal capture.

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const ctxEvery = 15 * time.Second

// agyHintTTL: how long an agy pane's picked conversation db is reused without listing the directory again.
const agyHintTTL = 10 * time.Second

// trace prints a per-phase timing to stderr when TADE_TRACE is set (any non-empty value except 0).
func trace(phase string, t0 time.Time) {
	if v := os.Getenv("TADE_TRACE"); v == "" || v == "0" {
		return
	}
	fmt.Fprintf(os.Stderr, "tade trace: %-60s %7.1f ms\n", phase, float64(time.Since(t0).Microseconds())/1000)
}

// oneShotCatchUp is how long a one-shot `tade ctx` keeps reading more transcript cost before it prints.
const oneShotCatchUp = 3 * time.Second

// Ctx is one session's context usage. Pct, Cost, Weekly and Session are -1 when unknown.
type Ctx struct {
	Pct     float64 `json:"pct"`
	Tokens  int     `json:"tokens"` // tokens currently in the context window
	Window  int     `json:"window"`
	Total   int     `json:"total,omitempty"` // cumulative tokens of the session, when the CLI reports it
	Cost    float64 `json:"cost"`
	Model   string  `json:"model"`
	Source  string  `json:"source"` // transcript | statusline | transcript? | remote-control | screen | "" (n/a)
	Weekly  float64 `json:"weekly"`
	Session float64 `json:"session"`
	// Approx marks Tokens as derived from a percentage (statusline pct × window), not read from a log.
	Approx bool `json:"approx,omitempty"`
	// Compacted: informational — a /compact sits after the transcript's last reply (first post-compact reply pending).
	Compacted bool `json:"compacted,omitempty"`
	// CompactPre / CompactPost: tokens before/after the last /compact (compactMetadata); set only while the
	// compact is newer than the last assistant reply, so UIs can show "87.5k → 20.3k".
	CompactPre  int `json:"compact_pre,omitempty"`
	CompactPost int `json:"compact_post,omitempty"`
	// CostSrc says where Cost came from: claude (statusline $, Claude Code's official total) |
	// transcript+sub (main jsonl + subagents/*.jsonl, since file start) | screen.
	CostSrc string `json:"cost_src,omitempty"`
	// CostPending: the transcript cost is still being accumulated in the background (shown as "…").
	CostPending bool `json:"cost_pending,omitempty"`
	// CostPartial: Cost covers only the models that have a price (shown as "≈$123+"); the rest are listed in --debug.
	CostPartial bool `json:"cost_partial,omitempty"`
	// CostNote: short caveat for the number ("since resume only"); CostRule: which cost-policy rule fired (--debug).
	CostNote string `json:"cost_note,omitempty"`
	CostRule string `json:"-"`
	// RCPids: for a `claude remote-control` pane, the pids of the claude processes under the server
	// (space separated). Kept in the pane cache for `tade agents`; not part of any output (AC-LINKSTOP).
	RCPids string `json:"rc_pids,omitempty"`
}

// roundedCost returns c with Cost rounded to cents (JSON output only: 319.97, not 319.97007909999996).
func (c Ctx) roundedCost() Ctx {
	if c.Cost >= 0 {
		c.Cost = roundCents(c.Cost)
	}
	return c
}

func naCtx() Ctx { return Ctx{Pct: -1, Cost: -1, Weekly: -1, Session: -1} }

func (c Ctx) hasData() bool { return c.Pct >= 0 || c.Tokens > 0 || c.Cost >= 0 }

var (
	reCtxLeft = lazyRe(`(?i)(\d{1,3})%\s+context\s+left`)
	reCtxA    = lazyRe(`(?i)\bcontext\b[: ]+(\d{1,3}(?:\.\d+)?)%`)
	reCtxB    = lazyRe(`(?i)(\d{1,3}(?:\.\d+)?)%\s+(?:of\s+)?context`)
	reCost    = lazyRe(`\$(\d+(?:\.\d{1,2})?)`)
	// statusline cost must be a complete "$NN.NN": a field cut by the pane width ("$3", "$30.6") is rejected
	reSLCost  = lazyRe(`\$(\d+\.\d{2})(?:\D|$)`)
	reWeekly  = lazyRe(`(?i)\bweekly\s+(\d{1,3})%`)
	reSession = lazyRe(`(?i)\bsession\s+(\d{1,3})%`)
	reTokens  = lazyRe(`(?i)(\d[\d.,]*)\s?([km])?\s+tokens`)
)

func atof(s string) float64 { f, _ := strconv.ParseFloat(s, 64); return f }

var (
	reANSI     = lazyRe("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07]*\x07|\x1b[()][A-Za-z0-9]")
	reSLCtx    = lazyRe(`(?i)\b(?:context|ctx)\b[^\d\n%]{0,14}?(\d{1,3}(?:\.\d+)?)\s*%`)
	reSLWeekly = lazyRe(`(?i)\bweek(?:ly)?\b[^\d\n%]{0,14}?(\d{1,3}(?:\.\d+)?)\s*%`)
	reSLSess   = lazyRe(`(?i)\bsession\b[^\d\n%]{0,14}?(\d{1,3}(?:\.\d+)?)\s*%`)
	reSLCache  = lazyRe(`(?i)\bcache\b[^\d\n%]{0,14}?(\d{1,3}(?:\.\d+)?)\s*%`)
	reSLAny    = lazyRe(`(?i)\b(?:context|ctx|weekly?|session|cache)\b[^\d\n%]{0,14}?\d{1,3}(?:\.\d+)?\s*%`)
)

// stripANSI removes terminal escapes; cleanScreenLine also blanks box-drawing / block / bar glyphs
// (│ ─ ▓ ░ █ …) so "Context ▓▓░░░ 29%" and "│ Context 29% │" parse like plain text.
func stripANSI(s string) string { return reANSI().ReplaceAllString(s, "") }

func cleanScreenLine(l string) string {
	l = stripANSI(l)
	return strings.Map(func(r rune) rune {
		if (r >= 0x2500 && r <= 0x259F) || r == '·' || r == '•' || r == '\r' {
			return ' '
		}
		return r
	}, l)
}

// slFields are the claude-pulse statusline fields; -1 = not found.
type slFields struct {
	Context, Session, Weekly, Cache, Cost float64
	Lines                                 []string // the cleaned statusline region, for --debug
}

func (f slFields) any() bool {
	return f.Context >= 0 || f.Session >= 0 || f.Weekly >= 0 || f.Cache >= 0 || f.Cost >= 0
}

// parseStatusline scans the last 15 non-blank lines for the claude-pulse line
// ("Session 12% 3h58m | Weekly 51% (resets Tue 5am) | Context 29% | cache 97% | $42.12").
// Every field is read independently, so ordering, separators, bars, case and a 2-line wrap don't matter.
func parseStatusline(text string) slFields {
	f := slFields{-1, -1, -1, -1, -1, nil}
	if !strings.ContainsAny(text, "%$") {
		return f // every field needs one of them: spare the regexps (AC-PUSH: this runs on each capture)
	}
	var ls []string
	for _, l := range strings.Split(text, "\n") {
		if c := cleanScreenLine(l); strings.TrimSpace(c) != "" {
			ls = append(ls, c)
		}
	}
	if len(ls) > 15 {
		ls = ls[len(ls)-15:]
	}
	first, last := -1, -1
	for i, l := range ls {
		if reSLAny().MatchString(l) {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	// a label at the end of one line with its number on the next (wrapped statusline)
	jflat := strings.Join(ls, " ")
	if first < 0 && !reSLAny().MatchString(jflat) {
		return f
	}
	if first < 0 {
		first, last = 0, len(ls)-1
	}
	if last+1 < len(ls) {
		last++ // "$cost" sometimes wraps onto the line after the last label
	}
	f.Lines = ls[first : last+1]
	region := strings.Join(f.Lines, " ")
	get := func(re *regexp.Regexp) float64 {
		ms := re.FindAllStringSubmatch(region, -1)
		if len(ms) == 0 {
			return -1
		}
		v := atof(ms[len(ms)-1][1])
		if v > 100 {
			return -1
		}
		return v
	}
	f.Context, f.Session, f.Weekly, f.Cache = get(reSLCtx()), get(reSLSess()), get(reSLWeekly()), get(reSLCache())
	if ms := reSLCost().FindAllStringSubmatch(region, -1); len(ms) > 0 {
		f.Cost = atof(ms[len(ms)-1][1])
	}
	return f
}

// parseScreenCtx reads context data off the bottom of a captured pane.
func parseScreenCtx(kind, text string) Ctx {
	c := naCtx()
	if kind == "claude" {
		if f := parseStatusline(text); f.any() {
			c.Cost, c.Weekly, c.Session = f.Cost, f.Weekly, f.Session
			if f.Context >= 0 {
				c.Pct, c.Source = f.Context, "statusline"
				return c
			}
		}
	}
	t := tail(text, 6)
	if !strings.Contains(t, "%") && !strings.Contains(strings.ToLower(t), "tokens") {
		return c // nothing below can match
	}
	pctLine := ""
	if m := reCtxLeft().FindStringSubmatch(t); m != nil {
		c.Pct, c.Source = 100-atof(m[1]), "screen"
		pctLine = m[0]
	} else if m := reCtxA().FindStringSubmatch(t); m != nil && atof(m[1]) <= 100 {
		c.Pct, c.Source, pctLine = atof(m[1]), "screen", m[0]
	} else if m := reCtxB().FindStringSubmatch(t); m != nil && atof(m[1]) <= 100 {
		c.Pct, c.Source, pctLine = atof(m[1]), "screen", m[0]
	}
	if c.Pct >= 0 && c.Cost < 0 {
		for _, l := range strings.Split(t, "\n") {
			if strings.Contains(l, pctLine) {
				if m := reCost().FindStringSubmatch(l); m != nil {
					c.Cost = atof(m[1])
				}
			}
		}
	}
	if c.Weekly < 0 {
		if m := reWeekly().FindStringSubmatch(t); m != nil {
			c.Weekly = atof(m[1])
		}
	}
	if c.Session < 0 {
		if m := reSession().FindStringSubmatch(t); m != nil {
			c.Session = atof(m[1])
		}
	}
	if m := reTokens().FindStringSubmatch(t); m != nil {
		n := atof(strings.ReplaceAll(m[1], ",", ""))
		switch strings.ToLower(m[2]) {
		case "k":
			n *= 1e3
		case "m":
			n *= 1e6
		}
		if n >= 1 && n < 1e10 {
			c.Tokens = int(n)
			if c.Source == "" {
				c.Source = "screen"
			}
		}
	}
	return c
}

// ctxWindowTable maps a model name (longest substring match, case-insensitive) to its context window.
// Defaults live in defaultContextWindows(); ~/.tade/config.json "context_windows" overrides/extends them.
var ctxWindowTable = defaultContextWindows()

func defaultContextWindows() map[string]int {
	// NOTE: the API context is 1M for these models, but Claude Code's own /context panel on real
	// installs shows 300K for claude-opus-5-5. We mirror that panel so tade's % matches the statusline.
	return map[string]int{"claude-opus-5-5": 300000, "gemini-3": 1000000, "gemini": 1000000}
}

const defaultClaudeWindow = 200000

// windowFor resolves a claude model name to its window: "[1m]" = 1M, table match, else 200k.
func windowFor(model string) int {
	m := strings.ToLower(model)
	if strings.Contains(m, "[1m]") {
		return 1000000
	}
	best, win := 0, defaultClaudeWindow
	for k, v := range ctxWindowTable {
		if lk := strings.ToLower(k); strings.Contains(m, lk) && len(lk) > best && v > 0 {
			best, win = len(lk), v
		}
	}
	return win
}

func pctOf(tokens, window int) float64 {
	if window <= 0 {
		return -1
	}
	return math.Round(float64(tokens)*1000/float64(window)) / 10
}

// Price is $ per million tokens. CacheWrite is the 5-minute cache write price.
type Price struct {
	In         float64 `json:"input"`
	Out        float64 `json:"output"`
	CacheWrite float64 `json:"cache_write"`
	CacheRead  float64 `json:"cache_read"`
}

func defaultPrices() map[string]Price {
	return map[string]Price{
		"claude-opus-5-5":   {4, 20, 5, 0.20},
		"claude-sonnet-5-5": {2, 10, 2.5, 0.10},
		"claude-haiku-5-5":  {0.10, 0.50, 0.125, 0.01},
		"claude-fable-5-2":  {8, 40, 10, 0.20},
		"claude-opus-5":     {5, 25, 6.25, 0.50},
		"claude-opus-4-8":   {5, 25, 6.25, 0.50},
		"claude-opus-4-7":   {5, 25, 6.25, 0.50},
		"claude-opus-4-6":   {5, 25, 6.25, 0.50},
		"claude-sonnet-4-6": {3, 15, 3.75, 0.30},
		"claude-haiku-4-5":  {1, 5, 1.25, 0.10},
	}
}

// priceTable is set from ~/.tade/config.json "prices" (merged over the defaults) by loadConfig.
var priceTable = defaultPrices()

func priceFor(model string) (Price, bool) {
	m := strings.ToLower(model)
	best, found := 0, false
	var p Price
	for k, v := range priceTable {
		if lk := strings.ToLower(k); strings.Contains(m, lk) && len(lk) > best {
			best, p, found = len(lk), v, true
		}
	}
	return p, found
}

type tokUsage struct{ In, Out, CR, CC int }

// claudeAgg is what a claude transcript boils down to: deduplicated usage per model (for cost),
// the last assistant usage (for context) and where the last /compact sits relative to it.
// Line numbers (NR) only have to be comparable with each other.
type claudeAgg struct {
	per       map[string]tokUsage
	lastModel string
	last      tokUsage
	lastNR    int
	compactNR int
	// compactPre/Post: preTokens/postTokens of the last compact_boundary line.
	compactPre, compactPost int
}

func newClaudeAgg() *claudeAgg { return &claudeAgg{per: map[string]tokUsage{}} }

// addRaw folds raw session-jsonl lines into the aggregate: streamed duplicates (same message.id +
// requestId) keep only their last line; synthetic and zero-usage lines are ignored.
func (g *claudeAgg) addRaw(body string) {
	type ent struct {
		nr    int
		model string
		u     tokUsage
	}
	ents := map[string]ent{}
	for nr, ln := range strings.Split(body, "\n") {
		nr++
		isA := strings.Contains(ln, `"assistant"`)
		if !isA && !strings.Contains(ln, "compact_boundary") && !strings.Contains(ln, "isCompactSummary") {
			continue
		}
		var l struct {
			Type      string `json:"type"`
			Subtype   string `json:"subtype"`
			IsCompact bool   `json:"isCompactSummary"`
			Compact   struct {
				Pre  int `json:"preTokens"`
				Post int `json:"postTokens"`
			} `json:"compactMetadata"`
			RequestID string `json:"requestId"`
			Message   struct {
				ID    string `json:"id"`
				Model string `json:"model"`
				Usage *struct {
					In  int `json:"input_tokens"`
					Out int `json:"output_tokens"`
					CR  int `json:"cache_read_input_tokens"`
					CC  int `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(ln), &l) != nil {
			continue
		}
		if l.Type != "assistant" {
			if l.Subtype == "compact_boundary" || l.IsCompact {
				g.compactNR = nr
				if l.Subtype == "compact_boundary" {
					g.compactPre, g.compactPost = l.Compact.Pre, l.Compact.Post
				}
			}
			continue
		}
		u := l.Message.Usage
		if u == nil || l.Message.Model == "" || l.Message.Model == "<synthetic>" || u.In+u.Out+u.CR+u.CC == 0 {
			continue
		}
		key := l.Message.ID + "|" + l.RequestID
		if key == "|" {
			key = "n" + strconv.Itoa(nr)
		}
		ents[key] = ent{nr, l.Message.Model, tokUsage{u.In, u.Out, u.CR, u.CC}}
	}
	for _, e := range ents {
		p := g.per[e.model]
		p.In, p.Out, p.CR, p.CC = p.In+e.u.In, p.Out+e.u.Out, p.CR+e.u.CR, p.CC+e.u.CC
		g.per[e.model] = p
		if e.nr > g.lastNR && e.u.In+e.u.CR+e.u.CC > 0 {
			g.lastNR, g.lastModel, g.last = e.nr, e.model, e.u
		}
	}
}

// addSummary folds the reduced form the ctx script prints (see ctxAwk): "#M model in out cr cc",
// "#L nr model in cr cc", "#K nr". It returns false when body holds no such lines.
func (g *claudeAgg) addSummary(body string) bool {
	any := false
	for _, ln := range strings.Split(body, "\n") {
		if !strings.HasPrefix(ln, "#") {
			continue
		}
		f := strings.Split(ln, "\t")
		n := func(i int) int {
			if i >= len(f) {
				return 0
			}
			v, _ := strconv.Atoi(f[i])
			return v
		}
		switch f[0] {
		case "#M":
			if len(f) >= 6 {
				p := g.per[f[1]]
				p.In, p.Out, p.CR, p.CC = p.In+n(2), p.Out+n(3), p.CR+n(4), p.CC+n(5)
				g.per[f[1]] = p
				any = true
			}
		case "#L":
			if len(f) >= 6 {
				g.lastNR, g.lastModel, g.last = n(1), f[2], tokUsage{In: n(3), CR: n(4), CC: n(5)}
				any = true
			}
		case "#K":
			g.compactNR = n(1)
			g.compactPre, g.compactPost = n(2), n(3)
			any = true
		}
	}
	return any
}

// ctx turns the aggregate into a Ctx; detail lists the cost breakdown for --debug.
func (g *claudeAgg) ctx() (Ctx, []string) {
	c := naCtx()
	afterCompact := g.compactNR > g.lastNR && g.compactPost > 0
	if g.lastNR == 0 && !afterCompact {
		return c, nil
	}
	tok := g.last.In + g.last.CR + g.last.CC
	model := g.lastModel
	if afterCompact { // the last /compact is newer than the last reply: its postTokens is the live context
		tok = g.compactPost
		c.CompactPre, c.CompactPost = g.compactPre, g.compactPost
	}
	win := windowFor(model)
	if tok > win { // the table is too small for this session: it must be a 1M window
		win = 1000000
	}
	c.Tokens, c.Window, c.Pct, c.Model, c.Source = tok, win, pctOf(tok, win), model, "transcript"
	// informational only: a /compact came after the last reply (waiting for Claude's next reply);
	// the latest usage is still reported as-is.
	c.Compacted = g.compactNR > g.lastNR
	total, partial, any, detail := priceSums(g.per)
	if any {
		c.Cost, c.CostSrc, c.CostPartial = math.Round(total*100)/100, "transcript", partial
		detail = append(detail, fmt.Sprintf("total $%.2f%s", total, map[bool]string{true: "+ (partial: some models have no price)", false: ""}[partial]))
	}
	if afterCompact {
		detail = append(detail, fmt.Sprintf("/compact came after the last assistant reply: context = compactMetadata.postTokens %d (was %d before) → %d/%d; the next reply's usage takes over", g.compactPost, g.compactPre, tok, win))
	} else if g.compactNR > g.lastNR {
		detail = append(detail, "compaction after the last assistant reply but no postTokens in the log: usage shown as-is, re-read on every poll")
	}
	return c, detail
}

// parseClaudeTranscriptX reads either raw session jsonl or the script's reduced form.
func parseClaudeTranscriptX(body string) (Ctx, []string) {
	g := newClaudeAgg()
	if !g.addSummary(body) {
		g.addRaw(body)
	}
	return g.ctx()
}

func parseClaudeTranscript(body string) Ctx { c, _ := parseClaudeTranscriptX(body); return c }

// parseCodexRollout takes the token_count / turn_context lines of a codex rollout jsonl.
func parseCodexRollout(body string) Ctx {
	c := naCtx()
	found := false
	var tin, tcached, tout int
	for _, ln := range strings.Split(body, "\n") {
		if !strings.Contains(ln, `"token_count"`) && !strings.Contains(ln, `"turn_context"`) {
			continue
		}
		var l struct {
			Payload struct {
				Type  string `json:"type"`
				Model string `json:"model"`
				Info  *struct {
					Last struct {
						In int `json:"input_tokens"`
					} `json:"last_token_usage"`
					Total struct {
						Total  int `json:"total_tokens"`
						In     int `json:"input_tokens"`
						Cached int `json:"cached_input_tokens"`
						Out    int `json:"output_tokens"`
					} `json:"total_token_usage"`
					Window int `json:"model_context_window"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal([]byte(ln), &l) != nil {
			continue
		}
		p := l.Payload
		if p.Model != "" {
			c.Model = p.Model
		}
		if p.Type == "token_count" && p.Info != nil {
			c.Tokens, c.Window, c.Total = p.Info.Last.In, p.Info.Window, p.Info.Total.Total
			c.Pct = pctOf(c.Tokens, c.Window)
			c.Source = "transcript"
			tin, tcached, tout = p.Info.Total.In, p.Info.Total.Cached, p.Info.Total.Out
			found = true
		}
	}
	if !found {
		return Ctx{Pct: -1, Cost: -1, Weekly: -1, Session: -1, Model: c.Model}
	}
	// cost only when config "prices" knows the model (no codex defaults): cached input at the cache-read price
	if pr, ok := priceFor(c.Model); ok && c.Model != "" && tin+tout > 0 {
		fresh := max(0, tin-tcached)
		c.Cost = (float64(fresh)*pr.In + float64(tcached)*pr.CacheRead + float64(tout)*pr.Out) / 1e6
		c.CostSrc = "transcript"
	}
	return c
}

// parseGrokSummary reads a grok session summary.json generically.
func parseGrokSummary(body string) Ctx {
	c := naCtx()
	var v any
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &v) != nil {
		return c
	}
	var pct, tok, win float64 = -1, 0, 0
	var walk func(any)
	walk = func(x any) {
		switch m := x.(type) {
		case map[string]any:
			for k, val := range m {
				switch f := val.(type) {
				case float64:
					switch k {
					case "used_percentage":
						pct = f
					case "context_tokens":
						tok = f
					case "context_window_size":
						win = f
					}
				case string:
					if k == "model" && c.Model == "" {
						c.Model = f
					}
				default:
					walk(val)
				}
			}
		case []any:
			for _, e := range m {
				walk(e)
			}
		}
	}
	walk(v)
	c.Tokens, c.Window = int(tok), int(win)
	switch {
	case pct >= 0:
		c.Pct = pct
	case tok > 0 && win > 0:
		c.Pct = pctOf(c.Tokens, c.Window)
	}
	if c.Pct >= 0 || c.Tokens > 0 {
		c.Source = "transcript"
	}
	return c
}

func parseTranscriptX(kind, body string) (Ctx, []string) {
	switch kind {
	case "claude":
		return parseClaudeTranscriptX(body)
	case "codex":
		return parseCodexRollout(body), nil
	case "grok":
		return parseGrokSummary(body), nil
	}
	return naCtx(), nil
}

func hasTranscripts(kind string) bool {
	return kind == "claude" || kind == "codex" || kind == "grok" || kind == "agy"
}

// ctxReq asks for one pane's transcript. PID is the pane_pid (root of the process subtree to search).
type ctxReq struct {
	Idx       int
	Kind, Dir string
	PID       int
}

// ctxMeta says how a transcript was matched (for `tade ctx --debug` and the "transcript?" marker).
type ctxMeta struct {
	RCPids string // pids under a remote-control server (AC-LINKSTOP)
	How    string // session | resume | cwd | remote-control | ""
	Cur    string // the conversation the session file of the pane's claude names now (AC-MOVED)
	PID    string
	SID    string
	Path   string
	HasSL  bool // stdin_ctx.json is this session's (claude-pulse)
	SLCost float64
	SLAge  int
	HasCJ  bool // ~/.claude.json lastSessionId is this session
	CJCost float64
	Start  int64       // epoch the matched claude process started (minus slack); 0 = unknown
	Detail []string    // cost breakdown etc. for --debug
	Files  []fileDelta // per-file cost deltas reported by the script (nil when the cost scan did not run)
}

// ctxAwk reduces a claude session jsonl (already grep-filtered to usage / compaction lines) to a few
// lines: per-model deduplicated usage sums (#M), the last usage (#L) and the last compaction (#K).
// Plain POSIX awk (macOS awk has no gensub/intervals).
const ctxAwk = `function num(s,k,  r){ if(match(s,"\"" k "\": ?[0-9]+")){ r=substr(s,RSTART,RLENGTH); sub(/^[^:]*: ?/,"",r); return r+0 } return 0 }
function sv(s,k,pre,  r){ if(match(s,"\"" k "\": ?\"" pre "[^\"]*\"")){ r=substr(s,RSTART,RLENGTH); sub(/^[^:]*: ?"/,"",r); sub(/"$/,"",r); return r } return "" }
{ if ($0 ~ /"type": ?"assistant"/) {
    m=sv($0,"model",""); if (m=="" || m=="<synthetic>") next
    i=num($0,"input_tokens"); o=num($0,"output_tokens"); a=num($0,"cache_read_input_tokens"); b=num($0,"cache_creation_input_tokens")
    if (i+o+a+b==0) next
    k=sv($0,"id","msg_") "|" sv($0,"requestId",""); if (k=="|") k="n" NR
    M[k]=m; I[k]=i; O[k]=o; A[k]=a; B[k]=b; N[k]=NR
  } else if ($0 ~ /"subtype": ?"compact_boundary"/ || $0 ~ /"isCompactSummary": ?true/) { K=NR
    if ($0 ~ /"subtype": ?"compact_boundary"/) { KP=num($0,"preTokens"); KQ=num($0,"postTokens") } } }
END { for (k in N) { m=M[k]; si[m]+=I[k]; so[m]+=O[k]; sa[m]+=A[k]; sb[m]+=B[k]
    if (I[k]+A[k]+B[k]>0 && N[k]>ln) { ln=N[k]; lm=m; li=I[k]; la=A[k]; lb=B[k] } }
  if (!nom) for (m in si) printf "#M\t%s\t%.0f\t%.0f\t%.0f\t%.0f\n", m, si[m], so[m], sa[m], sb[m]
  if (ln>0) printf "#L\t%d\t%s\t%.0f\t%.0f\t%.0f\n", ln, lm, li, la, lb
  printf "#K\t%d\t%.0f\t%.0f\n", K+0, KP+0, KQ+0 }`

// claudePreAwk reads the `ps -axo pid=,ppid=,args=` table on stdin and prints, per pane root (variable roots),
// one line per interactive claude process of its subtree, in pid order: "root pid how sid S SISO"
// (how = session | resume; S = process start epoch minus 5 s, SISO its UTC ISO time, "-" = unknown), or
// "root pid RC - - -" for a `claude remote-control` server. etf holds `ps -axo pid=,etime=` (only read for cost scans).
// bg-spare daemons and --print/-p processes are never attributed to a pane. Plain POSIX awk.
const claudePreAwk = `function iso(t,  d,s,z,era,doe,yoe,y,doy,mp,dd,m){ d=int(t/86400); s=t-d*86400; z=d+719468; era=int(z/146097); doe=z-era*146097
  yoe=int((doe-int(doe/1460)+int(doe/36524)-int(doe/146096))/365); y=yoe+era*400; doy=doe-(365*yoe+int(yoe/4)-int(yoe/100)); mp=int((5*doy+2)/153)
  dd=doy-int((153*mp+2)/5)+1; m=(mp<10)?mp+3:mp-9; if (m<=2) y++
  return sprintf("%04d-%02d-%02dT%02d:%02d:%02d", y, m, dd, int(s/3600), int((s%3600)/60), s%60) }
function slurp(f,  t,l){ t=""; while ((getline l < f) > 0) t=t " " l; close(f); return t }
BEGIN{ nr=split(roots,R," "); while ((getline l < etf) > 0) { nf=split(l,x," "); if (nf==2 && x[2] ~ /^[0-9:-]+$/) E[x[1]]=x[2] } close(etf) }
{ P[$1]=$2; a=$0; sub(/^ *[0-9]+ +[0-9]+ +/,"",a); A[$1]=a }
function claude(a,  f,b){ f=a; sub(/ .*/,"",f); b=f; sub(/.*\//,"",b); return b=="claude" || b=="claude.exe" || index(a,"claude-code/cli.js") || index(a,"@anthropic-ai/claude-code") }
function under(k,top,  i){ for (i=0; i<30 && (k in P); i++) { k=P[k]; if (k==top) return 1 } return 0 }
END{ for (ri=1; ri<=nr; ri++) { root=R[ri]; delete D; D[root]=1
  for (i=0;i<30;i++) { ch=0; for (k in P) if (!(k in D) && (P[k] in D)) { D[k]=1; ch=1 } if (!ch) break }
  m=0; delete L; for (k in D) if (k in A) { v=k+0; j=++m; while (j>1 && L[j-1]>v) { L[j]=L[j-1]; j-- } L[j]=v }
  for (j=1;j<=m;j++) { pid=L[j]; a=A[pid]
    if (index(a,"bg-spare") || index(a," --print") || index(a," -p ") || (length(a)>=3 && substr(a,length(a)-2)==" -p")) continue
    if (!claude(a)) continue
    if (index(a," remote-control")) { kids=""; for (y=1;y<=m;y++) if (under(L[y],pid) && claude(A[L[y]])) kids=kids (kids=="" ? "" : " ") L[y]
      print root "\t" pid "\tRC\t" (kids=="" ? "-" : kids) "\t-\t-"; continue }
    how="session"; sid=""; t=slurp(sess "/" pid ".json")
    if (match(t,/"sessionId" *: *"[^"]+"/)) { sid=substr(t,RSTART,RLENGTH); sub(/^"sessionId" *: *"/,"",sid); sub(/"$/,"",sid) }
    if (sid=="") { how="resume"; if (match(a,/(--resume|--session-id| -r)[ =][0-9a-fA-F-]+/)) { x2=substr(a,RSTART,RLENGTH); sub(/^(--resume|--session-id| -r)[ =]/,"",x2); if (length(x2)==36) sid=x2 } }
    if (sid=="") continue
    S="-"; SI="-"
    if (pid in E) { n2=split(E[pid],q,"[-:]"); e=q[n2]+q[n2-1]*60; if (n2>=3) e+=q[n2-2]*3600; if (n2>=4) e+=q[n2-3]*86400; S=now-e-5; SI=iso(S) }
    print root "\t" pid "\t" how "\t" sid "\t" S "\t" SI } } }`

func ctxScript(reqs []ctxReq) string {
	return ctxScriptOpt(reqs, ctxOpts{Cost: true, Budget: 1 << 40, MaxFiles: 1 << 30})
}

func ctxScriptOpt(reqs []ctxReq, o ctxOpts) string {
	var b strings.Builder
	cost := 0
	if o.Cost {
		cost = 1
	}
	ctxOnly := 0
	if o.CtxOnly {
		ctxOnly, cost = 1, 0
	}
	// every temporary file of the run lives in one private directory (see tmpDirSh), made before the first write
	b.WriteString(procHelpersSh)
	b.WriteString("tdinit\n")
	fmt.Fprintf(&b, "CTXONLY=%d; COST=%d; BUDGET=%d; NFILES=%d\nOFFF=\"$TADE_TD/off\"\ncat > \"$OFFF\" <<'TADEOFF'\n%sTADEOFF\n", ctxOnly, cost, o.Budget, o.MaxFiles, o.Offsets)
	has := map[string]bool{}
	var croots []string
	for _, r := range reqs {
		has[r.Kind] = true
		if r.Kind == "claude" && r.PID > 0 {
			croots = append(croots, strconv.Itoa(r.PID))
		}
	}
	if has["agy"] {
		fmt.Fprintf(&b, "AGYOFF=\"$TADE_TD/agyoff\"\ncat > \"$AGYOFF\" <<'TADEAGY'\n%sTADEAGY\n", o.AgyOffsets)
	}
	// claude: map pane_pid -> descendant interactive claude processes -> ~/.claude/sessions/<pid>.json
	// (sessionId) or --resume/-r/--session-id args -> projects/*/<sessionId>.jsonl.
	// Only when both fail: newest jsonl in the cwd's project dir, flagged "cwd" (uncertain).
	// bg-spare daemons and --print/-p processes are never attributed to a pane; a pane running
	// "claude remote-control" (server mode) reports "remote-control" and never falls back to the cwd.
	b.WriteString("PS=$(ps -axo pid=,ppid=,args= 2>/dev/null)\n")
	b.WriteString("CFG=\"${CLAUDE_CONFIG_DIR:-$HOME/.claude}\"\nSESS=\"${TADE_CLAUDE_SESSIONS:-$CFG/sessions}\"\n")
	b.WriteString("AWKP='" + ctxAwk + "'\n")
	b.WriteString("CAWK='" + ctxCostAwk + "'\n")
	// context/compaction: only the tail of the transcript (the last usage is at the end); cost is accumulated by costscan
	b.WriteString(`reduce() { r=$(tail -c 262144 "$1" | grep -E '"usage"|compact_boundary|isCompactSummary' | awk -v nom=1 "$AWKP")
case "$r" in *"#L"*) printf '%s\n' "$r";; *) tail -c 1000000 "$1" | grep -E '"usage"|compact_boundary|isCompactSummary' | awk -v nom=1 "$AWKP";; esac; }
`)
	b.WriteString(costscanSh)
	b.WriteString(claudeCostSh)
	// one pass over the process table for ALL claude panes (descendants, session ids, start times): the per-pane
	// shell then only reads its own lines from $CRES. Process spawns are what cost time on macOS.
	b.WriteString("TAB=$(printf '\\t'); NOWS=$(date +%s); CRES=\"$TADE_TD/cr\"; : > \"$CRES\"; : > \"$CRES.et\"\n")
	if len(croots) > 0 {
		b.WriteString("PREAWK='" + claudePreAwk + "'\n")
		b.WriteString("[ \"$COST\" = 1 ] && ps -axo pid=,etime= 2>/dev/null > \"$CRES.et\"\n")
		fmt.Fprintf(&b, "printf '%%s\\n' \"$PS\" | awk -v roots=%s -v sess=\"$SESS\" -v now=\"$NOWS\" -v etf=\"$CRES.et\" \"$PREAWK\" > \"$CRES\"\n", shellQuote(strings.Join(croots, " ")))
	}
	b.WriteString(`c_claude() { root="$2"; dir="$1"; found=""; rc=""; kids=""; said=""
if [ -n "$root" ] && [ "$root" != 0 ]; then
while IFS="$TAB" read -r r pid how sid S SISO; do
[ "$r" = "$root" ] || continue
[ "$how" = RC ] && { [ -n "$rc" ] || { rc=$pid; kids=$sid; }; continue; }
[ "$how" = session ] && [ -z "$said$rc" ] && { echo "@@SID $sid"; said=1; }
[ "$S" = - ] && { S=""; SISO=""; }
for f in "$CFG"/projects/*/"$sid".jsonl; do
[ -f "$f" ] || continue
echo "@@SRC $how $pid $sid $f"; echo "@@START ${S:-0}"; [ "$CTXONLY" = 1 ] || claudecost "$sid"; reduce "$f"; [ "$COST" = 1 ] && costscan "$f"; found=1; break
done
[ -n "$found" ] && break
done < "$CRES"
fi
[ -n "$found" ] && return 0
[ -n "$rc" ] && { echo "@@SRC remote-control $rc - -"; [ "$kids" = - ] || echo "@@RC $kids"; return 0; }
enc=$(printf %s "$dir" | sed 's/[^A-Za-z0-9]/-/g'); f=$(ls -t "$CFG/projects/$enc"/*.jsonl 2>/dev/null | head -n 1)
[ -n "$f" ] && { echo "@@SRC cwd - - $f"; reduce "$f"; }; return 0; }
`)
	if has["codex"] {
		b.WriteString(codexSh) // listings of other CLIs' files are only ever built when such a pane exists on the host
	}
	if has["agy"] {
		b.WriteString(agySh)
	}
	b.WriteString(`c_grok() { enc=$(printf %s "$1" | sed 's/[^A-Za-z0-9]/-/g'); url=$(printf %s "$1" | sed 's|/|%2F|g'); ` +
		`for d in "$HOME/.grok/sessions/$enc" "$HOME/.grok/sessions/$url"; do [ -d "$d" ] || continue; ` +
		`f=$(ls -t "$d"/*/summary.json 2>/dev/null | head -n 1); [ -n "$f" ] && { head -c 30000 "$f"; echo; return 0; }; done; return 0; }
`)
	for _, r := range reqs {
		hint := ""
		if h, ok := o.AgyHints[r.Idx]; ok && r.Kind == "agy" {
			hint = " " + shellQuote(h.How) + " " + shellQuote(h.PID) + " " + shellQuote(h.Path)
		}
		fmt.Fprintf(&b, "echo '@@TADE %d'; c_%s %s %d%s\n", r.Idx, r.Kind, shellQuote(r.Dir), r.PID, hint)
	}
	return b.String()
}

// parseCtxOutput splits the script output into per-request Ctx values.
func parseCtxOutput(out string, reqs []ctxReq) map[int]Ctx {
	res, _ := parseCtxOutputMeta(out, reqs)
	return res
}

func parseCtxOutputMeta(out string, reqs []ctxReq) (map[int]Ctx, map[int]ctxMeta) {
	// no persistent state: one run that reads whole files gives the full cost
	return parseCtxOutputCost(out, reqs, "", newCostCache(), true, time.Now())
}

// parseCtxOutputCost splits the script output per request. costRan says whether the script ran the
// cost scan (its @@FILE sections are folded into cc); otherwise the cost comes from what cc already holds.
func parseCtxOutputCost(out string, reqs []ctxReq, host string, cc *costCache, costRan bool, now time.Time) (map[int]Ctx, map[int]ctxMeta) {
	res := map[int]Ctx{}
	meta := map[int]ctxMeta{}
	kinds := map[int]string{}
	for _, r := range reqs {
		kinds[r.Idx] = r.Kind
	}
	cur := -1
	var body strings.Builder
	var m ctxMeta
	inFile := false
	flush := func() {
		if cur >= 0 {
			var c Ctx
			var detail []string
			if kinds[cur] == "agy" {
				c, detail = cc.agyFold(host, m, body.String(), now)
			} else {
				c, detail = parseTranscriptX(kinds[cur], body.String())
			}
			m.Detail = detail
			switch {
			case m.How == "remote-control":
				c = naCtx()
				c.Source, c.RCPids = "remote-control", m.RCPids
			case m.How == "cwd" && c.Source == "transcript":
				c.Source = "transcript?" // several sessions may share this cwd: not certain it is this one
				c.Cost, c.CostSrc = -1, ""
			case kinds[cur] == "claude" && (m.How == "session" || m.How == "resume") && m.Path != "":
				sid := strings.TrimSuffix(filepath.Base(m.Path), ".jsonl")
				if costRan && len(m.Files) > 0 {
					cc.apply(host, sid, m.Start, m.Files, now)
				}
				since, pending, known, partial, d := cc.cost(host, sid)
				r := claudeCostPolicy(m, since, pending, known, partial)
				if known || m.HasSL {
					c.Cost, c.CostPending, c.CostSrc, c.CostPartial, c.CostNote, c.CostRule = r.Cost, r.Pending, r.Src, r.Partial, r.Note, r.Rule
					m.Detail = append(d, r.Rule)
				}
			}
			res[cur], meta[cur] = c, m
		}
		body.Reset()
		m = ctxMeta{}
		inFile = false
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "@@TADE ") {
			flush()
			cur, _ = strconv.Atoi(strings.TrimSpace(l[7:]))
			continue
		}
		if strings.HasPrefix(l, "@@SRC ") {
			f := strings.SplitN(l[6:], " ", 4)
			if len(f) == 4 {
				m = ctxMeta{How: f[0], PID: f[1], SID: f[2], Path: f[3], Cur: m.Cur}
			}
			continue
		}
		if s, ok := strings.CutPrefix(l, "@@SID "); ok {
			if s = strings.TrimSpace(s); sessIDRe().MatchString(s) {
				m.Cur = s
			}
			continue
		}
		if m.parseMetaLine(l) {
			continue
		}
		if strings.HasPrefix(l, "@@RC ") {
			m.RCPids = strings.TrimSpace(l[5:])
			continue
		}
		if strings.HasPrefix(l, "@@START ") {
			m.Start, _ = strconv.ParseInt(strings.TrimSpace(l[8:]), 10, 64)
			continue
		}
		if strings.HasPrefix(l, "@@FILE\t") {
			if d, ok := parseFileHeader(l); ok {
				m.Files = append(m.Files, d)
				inFile = true
			}
			continue
		}
		if inFile && strings.HasPrefix(l, "#") {
			m.Files[len(m.Files)-1].addLine(l)
			continue
		}
		body.WriteString(l)
		body.WriteByte('\n')
	}
	flush()
	return res, meta
}

// ctxMgr caches transcript results and throttles the batched reads per host.
type ctxMgr struct {
	mu        sync.Mutex
	tr        map[string]Ctx
	meta      map[string]ctxMeta
	cur       map[string]string // paneCacheKey -> the conversation of its session file; a restarted pane starts empty
	cal       map[string]calib  // model -> window derived from statusline pct vs transcript tokens
	last      map[string]time.Time
	busy      map[string]bool
	tried     map[string]bool      // paneCacheKey -> its first read is over, with or without a result (see Tracker.Known)
	agyListed map[string]time.Time // pane key -> when its agy conversation db was last picked from the full listing
	rush      map[string]bool      // host -> re-read on the next poll, bypassing ctxEvery once (a /compact awaits its first reply, or cost is still catching up)
	// transcript cost accumulation (see cost.go)
	cc        *costCache
	lastCost  map[string]time.Time
	lastBig   time.Time // last write of each cache file (see saveLocked)
	lastSmall time.Time
	persist   string                   // cache file; "" = in memory only
	scanned   map[string]time.Time     // pane key -> start of its last successful read
	wait      map[string]time.Duration // pane key -> pause before reading it again although its screen is the same (AC-PUSH13)
	gen       int                      // counts finished reads
	noCost    bool                     // never scan transcripts for cost (`tade agents`): cost comes from the cache only
	fresh     time.Duration            // >0 (`tade agents`): a host whose panes all have a cached read younger than this is not read at all
}

func newCtxMgr() *ctxMgr {
	return &ctxMgr{tr: map[string]Ctx{}, meta: map[string]ctxMeta{}, cur: map[string]string{}, cal: map[string]calib{}, last: map[string]time.Time{}, busy: map[string]bool{}, agyListed: map[string]time.Time{}, tried: map[string]bool{}, rush: map[string]bool{}, cc: newCostCache(), lastCost: map[string]time.Time{}, scanned: map[string]time.Time{}, wait: map[string]time.Duration{}}
}

// usePersistentCache loads ~/.tade/ctxcache.json and keeps it updated, so a one-shot `tade ctx`
// stays fast after the first run.
func (m *ctxMgr) usePersistentCache(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.persist, m.cc = path, loadCostCache(path)
	m.lastBig = time.Now() // the first write of the big file is due bigEvery from now, or at the end
}

// anyPending reports whether some session's transcript cost is still being accumulated.
func (m *ctxMgr) anyPending() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.tr {
		if c.CostPending {
			return true
		}
	}
	return false
}

// scanSettle: a transcript line may land a moment after the screen shows it. rescanAfter keeps the
// conversation's "last seen" fresh enough that prune does not drop it.
const (
	scanSettle  = 2 * time.Second
	rescanAfter = 12 * time.Hour
	// waitFirst and waitMax: the pauses before a pane that showed no transcript (or no cost yet) is read again.
	// The first is costEvery: no earlier read would look at the cost.
	waitFirst = costEvery
	waitMax   = 2 * time.Minute
)

// unchanged reports whether a pane needs no new read: it was read after its screen last changed, and either
// that read was complete or its pause (AC-PUSH13) is not over. The cached entry is then still true, so its time
// of reading moves on for `tade agents`.
func (m *ctxMgr) unchanged(p Pane, changed, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.scanned[p.key()]
	if !ok || changed.IsZero() || at.Before(changed.Add(scanSettle)) {
		delete(m.wait, p.key()) // the screen changed: the pauses start over
		return false
	}
	limit := rescanAfter
	if w := m.wait[p.key()]; w > 0 {
		limit = w
	}
	// a connection's screen need not change when a conversation starts or ends through it (AC-LINKSTOP)
	if now.Sub(at) >= limit || m.tr[p.key()].CostPending || m.tr[p.key()].Source == "remote-control" {
		return false
	}
	if e := m.cc.Panes[paneCacheKey(p)]; e != nil {
		e.At = now.Unix()
		if now.Unix()-e.stored >= int64(agentsFresh/2/time.Second) {
			m.cc.smallDirty = true
		}
	}
	return true
}

// calib is a self-calibrated window; the sample with the highest pct wins (rounding error shrinks).
type calib struct {
	Window int
	Pct    float64
}

// calibrate derives window = tokens/pct from a session that shows both a statusline % and transcript tokens.
func (m *ctxMgr) calibrate(model string, tokens int, pct float64) {
	if model == "" || tokens <= 0 || pct < 10 || pct > 100 {
		return
	}
	w := snapWindow(int(math.Round(float64(tokens)*100/pct/1000)*1000), model)
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.cal[model]; !ok || pct >= old.Pct {
		m.cal[model] = calib{w, pct}
	}
}

// snapWindow makes a calibrated window agree with the tables: it is rounded to 1k, and a value within 1%
// of a known window (the model's table entry first, then the other table values, 200k, 1M) becomes that value.
func snapWindow(w int, model string) int {
	w = int(math.Round(float64(w)/1000) * 1000)
	cands := []int{windowFor(model), defaultClaudeWindow, 1000000}
	for _, v := range ctxWindowTable {
		cands = append(cands, v)
	}
	for _, v := range cands {
		if v > 0 && math.Abs(float64(w-v)) <= 0.01*float64(v) {
			return v
		}
	}
	return w
}

func (m *ctxMgr) calibrated(model string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cal[model].Window
}

// fetch runs the batched read for one host and stores the results. The transcript-cost scan rides
// along at most every costEvery (or immediately while a first full read is still catching up).
func (m *ctxMgr) fetch(host string, ps []Pane) {
	reqs := make([]ctxReq, len(ps))
	for i, p := range ps {
		reqs[i] = ctxReq{i, p.Kind, p.Dir, p.PID}
	}
	now := time.Now()
	m.mu.Lock()
	if m.cc.Panes == nil {
		m.cc.Panes = map[string]*paneEnt{}
	}
	if m.fresh > 0 {
		all := true
		for _, p := range ps {
			if e := m.cc.Panes[paneCacheKey(p)]; e == nil || now.Sub(time.Unix(e.At, 0)) >= m.fresh {
				all = false
				break
			}
		}
		if all {
			for _, p := range ps {
				e := m.cc.Panes[paneCacheKey(p)]
				m.tr[p.key()], m.tried[paneCacheKey(p)] = e.Tr, true
				m.cur[paneCacheKey(p)] = e.Cur
				if e.Sid != "" && m.meta[p.key()].Path == "" {
					m.meta[p.key()] = ctxMeta{How: "session", Path: e.Sid + ".jsonl"}
				}
			}
			m.busy[host], m.rush[host] = false, false
			m.mu.Unlock()
			trace("ctx cache hit ("+hostKey(host)+", no script)", now)
			return
		}
	}
	pending := false
	for _, p := range ps {
		if c, ok := m.tr[p.key()]; ok && c.CostPending {
			pending = true
		}
	}
	costRun := !m.noCost && (pending || now.Sub(m.lastCost[host]) >= costEvery)
	opts := ctxOpts{Cost: costRun, Budget: costBudget, MaxFiles: costMaxFiles, CtxOnly: m.noCost}
	if costRun {
		opts.Offsets = m.cc.offsets(hostKey(host), now)
	}
	opts.AgyOffsets = m.cc.agyOffsets(hostKey(host), now)
	// the catch-up loop re-reads within seconds: reuse the db an agy pane was just matched to instead of
	// walking the process tree and listing every conversation again
	for i, p := range ps {
		if p.Kind != "agy" {
			continue
		}
		if mt := m.meta[p.key()]; mt.Path != "" && mt.How != "" && now.Sub(m.agyListed[p.key()]) < agyHintTTL {
			if opts.AgyHints == nil {
				opts.AgyHints = map[int]agyHint{}
			}
			opts.AgyHints[i] = agyHint{mt.How, mt.PID, mt.Path}
		} else {
			m.agyListed[p.key()] = now
		}
	}
	m.mu.Unlock()
	t0 := time.Now()
	pushLog("ctxscan %s %d", hostKey(host), len(ps))
	out, err := runOn(host, "sh -c "+shellQuote(ctxScriptOpt(reqs, opts)))
	trace("script on "+hostKey(host)+fmt.Sprintf(" (%d panes, cost=%v, %d agy hints, %d bytes out)", len(ps), costRun, len(opts.AgyHints), len(out)), t0)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.busy[host] = false
	m.rush[host] = false
	m.gen++
	for _, p := range ps {
		m.tried[paneCacheKey(p)] = true
	}
	if err != nil && out == "" {
		return
	}
	if costRun {
		m.lastCost[host] = now
	}
	t1 := time.Now()
	got, meta := parseCtxOutputCost(out, reqs, hostKey(host), m.cc, costRun, now)
	trace("parse "+hostKey(host), t1)
	agy := false
	for i, p := range ps {
		// no transcript found, or its cost not looked at by this run: read again later, less and less often
		if meta[i].Path == "" || !costRun && !m.noCost {
			m.wait[p.key()] = min(max(2*m.wait[p.key()], waitFirst), waitMax)
		} else {
			delete(m.wait, p.key())
		}
		m.scanned[p.key()] = now
		m.meta[p.key()] = meta[i]
		pk := paneCacheKey(p)
		cur := meta[i].Cur
		m.cur[pk] = cur
		if c, ok := got[i]; ok && (c.hasData() || c.Source != "" || c.CostPending) {
			if opts.CtxOnly { // this run read no cost source: keep the cost an earlier full read found
				if old := m.cc.Panes[pk]; old != nil && p.Kind == "claude" {
					c.Cost, c.CostSrc, c.CostPending, c.CostPartial, c.CostNote, c.CostRule = old.Tr.Cost, old.Tr.CostSrc, old.Tr.CostPending, old.Tr.CostPartial, old.Tr.CostNote, old.Tr.CostRule
				}
			}
			m.tr[p.key()] = c
			sid := ""
			if mt := meta[i]; p.Kind == "claude" && (mt.How == "session" || mt.How == "resume") && mt.Path != "" {
				sid = strings.TrimSuffix(filepath.Base(mt.Path), ".jsonl")
			}
			e := &paneEnt{At: now.Unix(), Tr: c, Sid: sid, Cur: cur}
			if old := m.cc.Panes[pk]; old == nil || old.Tr != c || old.Sid != sid || old.Cur != cur {
				m.cc.smallDirty = true
			} else if e.stored = old.stored; now.Unix()-e.stored >= int64(agentsFresh/2/time.Second) {
				m.cc.smallDirty = true // only the time of reading moved, but `tade agents` would soon distrust the stored one
			}
			m.cc.Panes[pk] = e
			if c.Compacted || c.CostPending {
				m.rush[host] = true
			}
			agy = agy || p.Kind == "agy"
		} else {
			delete(m.tr, p.key())
			if m.cc.Panes[pk] != nil {
				delete(m.cc.Panes, pk)
				m.cc.smallDirty = true
			}
		}
	}
	m.saveLocked(time.Now(), false)
}

func hostKey(h string) string {
	if h == "" {
		return "local"
	}
	return h
}

// refresh starts (or, with wait, runs) the due per-host transcript reads for panes that need them.
func (m *ctxMgr) refresh(need []Pane, now time.Time, wait bool) {
	byHost := map[string][]Pane{}
	for _, p := range need {
		byHost[p.Host] = append(byHost[p.Host], p)
	}
	var wg sync.WaitGroup
	for h, ps := range byHost {
		m.mu.Lock()
		due := !m.busy[h] && (m.rush[h] || now.Sub(m.last[h]) >= ctxEvery)
		if due {
			m.busy[h], m.last[h] = true, now
		}
		m.mu.Unlock()
		if !due {
			continue
		}
		wg.Add(1)
		go func(h string, ps []Pane) {
			defer wg.Done()
			m.fetch(h, ps)
		}(h, ps)
	}
	if wait {
		wg.Wait()
	}
}

// mergeCtx picks the best source. Order (claude): 1 session-matched transcript (Claude's own data,
// what its /context panel shows), 2 the claude-pulse statusline, 3 a cwd-guessed transcript
// ("transcript?", only when nothing else), 4 generic screen patterns. A pane running
// `claude remote-control` is n/a. Quotas (weekly/session) always come from the screen.
func mergeCtx(p Pane, screen, tr Ctx) Ctx {
	c, _ := mergeCtxWhy(p, screen, tr)
	return c
}

func mergeCtxWhy(p Pane, screen, tr Ctx) (Ctx, []string) {
	var why []string
	note := func(f string, a ...any) { why = append(why, fmt.Sprintf(f, a...)) }
	if tr.Source == "remote-control" {
		c := naCtx()
		c.Source, c.Model, c.RCPids = "remote-control", p.Model, tr.RCPids
		note("pane runs `claude remote-control` (server mode): no context of its own -> n/a (never guessed from the cwd)")
		return c, why
	}
	slOK := screen.Source == "statusline" && screen.Pct >= 0
	// approx fills Tokens from a percentage and the model's window (D4: tokens must agree with pct)
	approx := func(c *Ctx) {
		if c.Pct >= 0 && tr.Window > 0 && tr.Model != "" {
			c.Window, c.Tokens, c.Approx = tr.Window, int(math.Round(c.Pct*float64(tr.Window)/100)), true
		}
	}
	var c Ctx
	switch {
	case tr.Source == "transcript" && tr.Pct >= 0:
		c = tr
		note("1. session transcript: %d tokens / %d window = %.1f%% (source=transcript)", tr.Tokens, tr.Window, tr.Pct)
		if slOK {
			note("   statusline cross-check: Context %.0f%%", screen.Pct)
		}
	case tr.Source == "agy-db" && tr.Pct >= 0:
		c = tr
		note("1. agy conversation db: %d tokens / %d window = %.1f%% (source=agy-db)", tr.Tokens, tr.Window, tr.Pct)
	case (tr.Source == "transcript?" || tr.Source == "agy-db?") && p.Kind != "claude" && screen.Pct >= 0:
		c = screen
		approx(&c)
		note("1. uncertain (cwd-guessed) transcript, but the CLI's own footer says %.0f%% (source=%s)", screen.Pct, screen.Source)
	case slOK:
		c = screen
		approx(&c)
		note("1. no session-matched transcript -> statusline Context %.0f%% (source=statusline)", screen.Pct)
		if tr.Source == "transcript?" {
			note("   (ignoring the cwd-guessed transcript: it may belong to another session)")
		}
	case (tr.Source == "transcript?" || tr.Source == "agy-db?") && tr.Pct >= 0:
		c = tr
		note("no session-matched source, no statusline -> cwd-newest %s, uncertain (source=%s)", map[bool]string{true: "agy conversation db", false: "transcript"}[tr.Source == "agy-db?"], tr.Source)
	case screen.hasData():
		c = screen
		note("only generic screen patterns matched (source=%s)", screen.Source)
	case tr.hasData():
		c = tr
		note("only partial transcript data (source=%s)", tr.Source)
	default:
		c = naCtx()
		note("no data from any source")
	}
	c.Compacted = tr.Compacted
	c.Weekly, c.Session = screen.Weekly, screen.Session
	// cost policy: Claude's own statusline $ (official, this process incl. subagents) when it is complete;
	// else the transcript sums (main + subagents, since file start, shown with "≈"); else n/a (or "…" while computing)
	switch {
	case screen.Cost >= 0:
		c.Cost, c.CostSrc = screen.Cost, "claude"
		c.CostPartial, c.CostNote, c.CostRule = false, "", "screen" // the transcript-derived caveats do not apply to Claude's own number
		if p.Kind != "claude" || screen.Source != "statusline" && screen.Source != "" {
			c.CostSrc = "screen"
		}
		note("cost $%.2f from the statusline (Claude's own number, source=%s)", screen.Cost, c.CostSrc)
	case tr.Cost >= 0 && tr.Source != "transcript?" && tr.Source != "agy-db?":
		c.Cost, c.CostSrc, c.CostPartial, c.CostNote, c.CostRule = tr.Cost, tr.CostSrc, tr.CostPartial, tr.CostNote, tr.CostRule
		if c.CostSrc == "" {
			c.CostSrc = "transcript"
		}
		if tr.CostRule != "" {
			note("no complete statusline $ -> cost rule %s (source=%s)", tr.CostRule, c.CostSrc)
		} else {
			note("no complete statusline $ -> cost $%.2f from transcript + subagents (source=%s, since this process started)", tr.Cost, c.CostSrc)
		}
	case tr.CostPending:
		c.Cost, c.CostSrc, c.CostPending = -1, "", true
		note("cost: transcripts are still being read in the background (…)")
	default:
		c.Cost, c.CostSrc = -1, ""
		note("cost n/a")
	}
	if c.Model == "" {
		c.Model = tr.Model
	}
	if c.Model == "" {
		c.Model = p.Model
	}
	return c, why
}

// ---- Tracker glue ----

// RefreshCtx updates context data for the panes (call after Update). With wait=false the slow
// transcript reads run in the background and show up on a later poll.
func (t *Tracker) RefreshCtx(ps []Pane, now time.Time, wait bool) {
	if len(ps) > 0 {
		t.ensureCache()
	}
	var need []Pane
	for _, p := range ps {
		if p.Dead || p.Dir == "" || !hasTranscripts(p.Kind) {
			continue
		}
		// panes with a statusline are read too: their transcript tokens calibrate the model's window
		if s := t.sc[p.key()]; s.Source == "statusline" && s.Pct >= 0 && p.Kind != "claude" {
			continue
		}
		if t.cm.unchanged(p, t.memo[p.key()].changed, now) {
			continue // no output since its last scan (AC-PUSH9)
		}
		need = append(need, p)
	}
	t.cm.refresh(need, now, wait)
}

// Known says whether a pane can be listed (call after RefreshCtx). Only its first context read tells a
// `claude remote-control` server from a conversation, so a linked claude pane is held back until that read
// is over: it must never show up as an ordinary agent first (AC-LINKSTOP).
func (t *Tracker) Known(p Pane) bool {
	if !p.Ext || p.Owned || p.Dead || p.Dir == "" || p.Kind != "claude" {
		return true
	}
	t.cm.mu.Lock()
	defer t.cm.mu.Unlock()
	return t.cm.tried[paneCacheKey(p)]
}

// Ctx returns the merged context data for a pane.
func (t *Tracker) Ctx(p Pane) Ctx {
	c, _ := t.CtxWhy(p)
	return c
}

// SessionID is the current conversation of a claude pane, as its session file names it; "" = not known.
func (t *Tracker) SessionID(p Pane) string {
	if p.Kind != "claude" || p.Dead {
		return ""
	}
	t.cm.mu.Lock()
	defer t.cm.mu.Unlock()
	return t.cm.cur[paneCacheKey(p)]
}

// CtxWhy is Ctx plus the source decision chain (for `tade ctx --debug`).
func (t *Tracker) CtxWhy(p Pane) (Ctx, []string) {
	t.ensureCache()
	t.cm.mu.Lock()
	tr, ok := t.cm.tr[p.key()]
	t.cm.mu.Unlock()
	if !ok {
		tr = naCtx()
	}
	s, ok := t.sc[p.key()]
	if !ok {
		s = naCtx()
	}
	if p.Kind == "claude" && tr.Source == "transcript" && tr.Model != "" {
		if s.Source == "statusline" && s.Pct >= 0 && tr.Tokens > 0 {
			t.cm.calibrate(tr.Model, tr.Tokens, s.Pct)
		}
		if w := t.cm.calibrated(tr.Model); w > 0 && tr.Tokens <= w {
			tr.Window = w
			if tr.Tokens > 0 {
				tr.Pct = pctOf(tr.Tokens, w)
			}
		}
	}
	c, why := mergeCtxWhy(p, s, tr)
	if p.Kind == "claude" {
		t.cm.rememberCost(p, &c, &why, time.Now())
		t.cm.save() // also retries writes that were not due at the last read
	}
	return c, why
}

// ---- presentation ----

func ctxBar(pct float64, w int) string {
	if pct < 0 {
		return strings.Repeat("·", w)
	}
	n := int(math.Round(pct / 100 * float64(w)))
	if n > w {
		n = w
	}
	if n == 0 && pct > 0 {
		n = 1
	}
	return strings.Repeat("▓", n) + strings.Repeat("░", w-n)
}

// fmtK renders like Claude's /context panel: 189.9k, 300k, 1M.
func fmtK(n int) string {
	switch {
	case n >= 1000000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1e6), ".0") + "M"
	case n >= 1000:
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/1e3), ".0") + "k"
	}
	return strconv.Itoa(n)
}

// fmtWin renders a context window to the nearest k, so the table, --debug and the sidebar always agree: 300k, 1M.
func fmtWin(n int) string {
	if n >= 1000000 && n%1000000 == 0 {
		return strconv.Itoa(n/1000000) + "M"
	}
	if n >= 1000 {
		return strconv.Itoa(int(math.Round(float64(n)/1000))) + "k"
	}
	return strconv.Itoa(n)
}

// fmtTokens: "189.9k/300k"; "~" prefix when derived from a percentage; "-" when unknown.
func fmtTokens(c Ctx) string {
	switch {
	case c.Tokens > 0 && c.Window > 0:
		s := fmtK(c.Tokens) + "/" + fmtWin(c.Window)
		if c.Approx {
			s = "~" + s
		}
		return s
	case c.Tokens > 0:
		return fmtK(c.Tokens)
	}
	return "-"
}

func fmtPct(c Ctx) string {
	if c.Pct < 0 {
		return "n/a"
	}
	return fmt.Sprintf("%d%%", int(math.Round(c.Pct)))
}

// fmtCostShort is the sidebar cost label: "$279", "≈$279" (derived from transcripts), "…" (still computing), "" (unknown).
func fmtCostShort(c Ctx) string {
	switch {
	case c.Cost >= 0:
		p := "$"
		if costApprox(c.CostSrc) {
			p = "≈$"
		}
		if c.CostPartial {
			return p + strconv.Itoa(int(math.Round(c.Cost))) + "+"
		}
		return p + strconv.Itoa(int(math.Round(c.Cost)))
	case c.CostPending:
		return "…"
	}
	return ""
}

// ctxCell is the compact sidebar cell with a fixed shape: "57%" ("—" when unknown), then the cost:
// "57% $279". Over 80% it is red with "!" (colour is never the only signal).
func ctxCell(c Ctx) string {
	col, mark, txt := fgMuted, "", "—"
	if c.Pct >= 0 {
		txt = fmtPct(c)
		switch {
		case c.Pct > 80:
			col, mark = fgRed, "!"
		case c.Pct >= 60:
			col = fgAmber
		}
	}
	out := col + txt + mark
	if cs := fmtCostShort(c); cs != "" {
		out += fgHint + " " + cs
	}
	return out
}

// ---- tade ctx ----

type ctxRow struct {
	Name  string `json:"name"`
	Agent string `json:"agent"`
	Host  string `json:"host"`
	Ctx   Ctx    `json:"ctx"`
}

func collectCtx(cfg Config, tr *Tracker, all, wait bool) []ctxRow {
	t0 := time.Now()
	as, _ := agents()
	trace("agents() (tmux list + pane scan)", t0)
	t1 := time.Now()
	as = append(as, discoverAll(all)...)
	trace("discoverAll", t1)
	now := time.Now()
	t2 := time.Now()
	for _, a := range as {
		tr.Update(a, cfg, now)
	}
	trace("tracker update (screens)", t2)
	t3 := time.Now()
	tr.RefreshCtx(as, now, true)
	trace("RefreshCtx #0", t3)
	// keep catching up on transcript cost: with --wait until it is complete, otherwise for a short budget
	// (one-shot `tade ctx` should show numbers, not "…", when that takes only a few steps)
	deadline := time.Now().Add(oneShotCatchUp)
	for n := 0; n < 500 && tr.cm.anyPending() && (wait || time.Now().Before(deadline)); n++ {
		t := time.Now()
		tr.RefreshCtx(as, time.Now(), true)
		trace(fmt.Sprintf("catch-up RefreshCtx #%d", n+1), t)
	}
	trace("collectCtx total", t0)
	var rows []ctxRow
	for _, a := range as {
		if a.Dead || a.Mode == "helper" {
			continue
		}
		rows = append(rows, ctxRow{a.Name, a.Kind, hostLabel(a.Host), tr.Ctx(a)})
	}
	return rows
}

func printCtx(w io.Writer, rows []ctxRow) {
	var tbl [][]string
	cost, pend, resumeOnly, unpriced := 0.0, 0, 0, 0
	for _, r := range rows {
		c := r.Ctx
		bar := ctxBar(c.Pct, 10) + " " + fmtTokens(c) + " " + fmtPct(c)
		if c.Pct > 80 {
			bar += " !"
		}
		cs, src := "-", c.Source
		if c.Cost >= 0 {
			cs = fmt.Sprintf("$%.2f", c.Cost)
			if costApprox(c.CostSrc) {
				cs = "≈" + cs
			}
			if c.CostPartial {
				cs += "+"
				if strings.Contains(c.CostNote, "since resume") {
					resumeOnly++
				}
				if c.CostNote == "" || strings.Contains(c.CostNote, "unpriced") {
					unpriced++
				}
			}
			cost += c.Cost
		} else if c.CostPending {
			cs, pend = "…", pend+1
		}
		if src == "" {
			src = "n/a"
		}
		model := c.Model
		if model == "" {
			model = "-"
		}
		tbl = append(tbl, []string{r.Name, r.Agent, model, bar, cs, src})
	}
	printTable(w, "", []string{"NAME", "CLI", "MODEL", "CONTEXT", "COST", "SOURCE"}, tbl, []int{40, 12, 24, 40, 10, 14})
	fmt.Fprintf(w, "total cost: $%.2f (%d sessions; ≈ = from transcripts + subagents since each claude process started)\n", cost, len(rows))
	if resumeOnly > 0 {
		fmt.Fprintf(w, "+ = %d session(s): only the spend since the claude process started is counted (no official cost number on screen; see `tade ctx --debug <name>`)\n", resumeOnly)
	}
	if unpriced > 0 {
		fmt.Fprintf(w, "+ = %d session(s) use a model without a price: cost is a lower bound (add \"prices\" to config; see `tade ctx --debug <name>`)\n", unpriced)
	}
	if pend > 0 {
		fmt.Fprintf(w, "… = %d session(s) still reading transcripts for cost (run again, or use --wait)\n", pend)
	}
}

// ctxDebug prints everything behind one session's numbers: raw screen tail, parsed statusline,
// matched process / sessionId / transcript, tokens, window and where the window came from.
func ctxDebug(w io.Writer, cfg Config, f flags, name string) int {
	as, _ := agents()
	as = append(as, discoverAll(true)...)
	var hit *Pane
	for i, a := range as {
		if a.Name == name || strings.HasSuffix(a.Name, "/"+name) {
			hit = &as[i]
			break
		}
	}
	if hit == nil {
		for i, a := range as {
			if strings.Contains(a.Name, name) {
				hit = &as[i]
				break
			}
		}
	}
	if hit == nil {
		fmt.Fprintf(os.Stderr, "tade ctx --debug: no session matches %q\n", name)
		return 1
	}
	a := *hit
	tr := newTracker()
	defer tr.cm.flush()
	now := time.Now()
	tr.Update(a, cfg, now)
	tr.RefreshCtx([]Pane{a}, now, true)
	text := capturePane(a, 40)
	fmt.Fprintf(w, "session  %s  (%s on %s, pane %s, pane_pid %d, dir %s)\n", a.Name, a.Kind, hostLabel(a.Host), a.ID, a.PID, a.Dir)
	fmt.Fprintln(w, "--- last 15 screen lines (ANSI stripped) ---")
	var ls []string
	for _, l := range strings.Split(text, "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, stripANSI(l))
		}
	}
	if len(ls) > 15 {
		ls = ls[len(ls)-15:]
	}
	for _, l := range ls {
		fmt.Fprintln(w, "| "+l)
	}
	sl := parseStatusline(text)
	fmt.Fprintln(w, "--- parsed statusline ---")
	fmt.Fprintf(w, "context=%s session=%s weekly=%s cache=%s cost=%s\n", fmtF(sl.Context, "%"), fmtF(sl.Session, "%"), fmtF(sl.Weekly, "%"), fmtF(sl.Cache, "%"), fmtF(sl.Cost, "$"))
	for _, l := range sl.Lines {
		fmt.Fprintln(w, "  region: "+strings.TrimSpace(l))
	}
	tr.cm.mu.Lock()
	m, t := tr.cm.meta[a.key()], tr.cm.tr[a.key()]
	_, hasT := tr.cm.tr[a.key()]
	tr.cm.mu.Unlock()
	fmt.Fprintln(w, "--- transcript match ---")
	if m.How == "" {
		fmt.Fprintln(w, "matched: none ("+noMatchWhy(a.Kind)+")")
	} else {
		fmt.Fprintf(w, "matched: %s  pid=%s sessionId=%s\n         path=%s\n", m.How, m.PID, m.SID, m.Path)
	}
	if hasT {
		fmt.Fprintf(w, "transcript: tokens=%d window=%s pct=%.1f model=%s source=%s\n", t.Tokens, fmtWin(t.Window), t.Pct, t.Model, t.Source)
	}
	c, why := tr.CtxWhy(a)
	origin := "default (200k unknown claude)"
	switch cal := tr.cm.calibrated(t.Model); {
	case strings.Contains(strings.ToLower(t.Model), "[1m]"):
		origin = "model name [1m]"
	case cal > 0 && cal == c.Window:
		origin = "calibrated from statusline pct vs transcript tokens"
	case c.Window > 0 && t.Model != "":
		for k, v := range ctxWindowTable {
			if v == c.Window && strings.Contains(strings.ToLower(t.Model), strings.ToLower(k)) {
				origin = "table context_windows[" + k + "]"
			}
		}
	case c.Window == 0:
		origin = "n/a"
	}
	fmt.Fprintln(w, "--- cost breakdown (transcript + subagents, since this claude process started; used only when the statusline $ is incomplete) ---")
	if len(m.Detail) == 0 {
		fmt.Fprintln(w, "n/a (no session-matched transcript)")
	}
	for _, l := range m.Detail {
		fmt.Fprintln(w, "  "+l)
	}
	fmt.Fprintln(w, "--- source decision ---")
	for _, l := range why {
		fmt.Fprintln(w, "  "+l)
	}
	fmt.Fprintln(w, "--- result ---")
	fmt.Fprintf(w, "pct=%s tokens=%s window=%s (%s) model=%s source=%s cost=%s (%s) weekly=%s session=%s\n",
		fmtPct(c), fmtTokens(c), fmtWin(c.Window), origin, c.Model, c.Source, fmtF(c.Cost, "$"), c.CostSrc, fmtF(c.Weekly, "%"), fmtF(c.Session, "%"))
	return 0
}

// noMatchWhy says, per CLI, why no transcript was matched to a pane.
func noMatchWhy(kind string) string {
	switch kind {
	case "claude":
		return "no interactive claude process under this pane with a ~/.claude/sessions/<pid>.json or --resume id, and no transcript in the cwd's project dir"
	case "codex":
		return "no codex rollout found: ~/.codex/sessions has none for this pane (no `resume <uuid>` arg, no open rollout file, no recent rollout whose cwd matches)"
	case "agy":
		return "no agy conversation db found under ~/.gemini/antigravity-cli/conversations for this pane"
	case "grok":
		return "no grok session summary found under ~/.grok/sessions for this cwd"
	}
	return "this CLI has no transcript source"
}

func fmtF(v float64, unit string) string {
	switch {
	case v < 0:
		return "n/a"
	case unit == "$":
		return fmt.Sprintf("$%.2f", v)
	}
	return fmt.Sprintf("%g%s", v, unit)
}

func cmdCtx(cfg Config, f flags) int {
	if d := f.get("debug"); d != "" {
		if d == "1" && len(f.pos) > 1 {
			d = f.pos[len(f.pos)-1]
		}
		if d == "1" {
			fmt.Fprintln(os.Stderr, "usage: tade ctx --debug <name>")
			return 2
		}
		return ctxDebug(os.Stdout, cfg, f, d)
	}
	tr := newTracker()
	for {
		rows := collectCtx(cfg, tr, f.on("all"), f.on("wait"))
		if rows == nil {
			rows = []ctxRow{}
		}
		if f.on("watch") && !f.on("json") {
			fmt.Print("\x1b[2J\x1b[H")
		}
		if f.on("json") {
			out := make([]ctxRow, len(rows))
			copy(out, rows)
			for i := range out {
				out[i].Ctx = out[i].Ctx.roundedCost()
			}
			b, _ := json.Marshal(out)
			fmt.Println(string(b))
		} else {
			printCtx(os.Stdout, rows)
		}
		if !f.on("watch") {
			tr.cm.flush()
			return 0
		}
		time.Sleep(3 * time.Second)
	}
}

// tmpDirSh defines tdinit: one private directory (mktemp -d, mode 0700) for all temporary files of a script
// run, removed on exit and on a signal. When it cannot be made the script stops without writing anything.
// The traps are set at top level because zsh runs an EXIT trap set inside a function when that function returns.
const tmpDirSh = `if [ -n "${ZSH_VERSION:-}" ]; then emulate sh; fi # zsh: an unmatched glob must not be an error
TADE_TD=; CJL=; AGYLST=
trap 'if [ -n "$TADE_TD" ]; then rm -rf "$TADE_TD"; fi' EXIT
trap 'exit 129' HUP; trap 'exit 130' INT; trap 'exit 141' PIPE; trap 'exit 143' TERM
tdinit() { [ -n "$TADE_TD" ] && return 0; TADE_TD=$(mktemp -d "${TMPDIR:-/tmp}/tade.XXXXXX") && [ -n "$TADE_TD" ] || exit 1; }
`

// procHelpersSh: descend ROOT lists "pid<TAB>args" of the process subtree; startof PID prints the
// process's start time (epoch seconds, minus 5s slack) from ps etime, or nothing. The stat flavour (GNU or BSD)
// is detected once; statlist reads NUL-separated paths on stdin and prints "mtime size path" for all of them
// with ONE stat process (never loop mtime() over a directory: on macOS that was thousands of processes).
const procHelpersSh = tmpDirSh + `descend() { printf '%s\n' "$PS" | awk -v root="$1" '{p[$1]=$2; a=$0; sub(/^ *[0-9]+ +[0-9]+ +/,"",a); line[$1]=$1 "\t" a}
END{ for(k in p) if(k==root) d[k]=1; for(i=0;i<30;i++){ch=0; for(k in p) if(!(k in d) && (p[k] in d)){d[k]=1;ch=1} if(!ch) break} for(k in d) print line[k]}' | sort -n; }
startof() { e=$(ps -o etime= -p "$1" 2>/dev/null | tr -d ' '); case "$e" in ''|*[!0-9:-]*) return 0;; esac
s=$(printf '%s\n' "$e" | awk -F'[-:]' '{n=NF; s=$n+$(n-1)*60; if(n>=3) s+=$(n-2)*3600; if(n>=4) s+=$(n-3)*86400; print s}'); [ -n "$s" ] && echo $(( $(date +%s) - s - 5 )); return 0; }
if stat -c %Y / >/dev/null 2>&1; then STF=gnu; else STF=bsd; fi
mtime() { if [ "$STF" = gnu ]; then stat -c %Y "$1" 2>/dev/null; else stat -f %m "$1" 2>/dev/null; fi || echo 0; }
statlist() { if [ "$STF" = gnu ]; then xargs -0 stat -c '%Y %s %n'; else xargs -0 stat -f '%m %z %N'; fi 2>/dev/null; }
`

// codexSh: pick the rollout of a codex pane. Order: (a) "resume <uuid>" / "--session <uuid>" in the args,
// (b) a rollout-*.jsonl the process has open (lsof), (c) newest rollout whose session_meta.cwd is the pane's
// cwd and that was written after the process started — flagged "cwd" (uncertain). Prints "@@SRC how pid - path".
const codexSh = `c_codex() { dir="$1"; root="$2"; SD="$HOME/.codex/sessions"; [ -d "$SD" ] || return 0; how=""; cf=""; cpid=""; start=""
if [ -n "$root" ] && [ "$root" != 0 ]; then
descend "$root" > "$TADE_TD/cx"
TAB=$(printf '\t')
while IFS="$TAB" read -r pid args; do
first=${args%% *}; base=${first##*/}
case "$base" in codex|codex.exe) ;; *) case "$args" in *@openai/codex*|*codex-cli*) ;; *) continue;; esac;; esac
case "$args" in *" exec"*|*" --print"*) continue;; esac
[ -n "$cpid" ] || { cpid=$pid; start=$(startof "$pid"); }
u=$(printf '%s\n' "$args" | sed -nE 's/.*(resume|--session|--session-id)[ =]([0-9a-fA-F-]{36}).*/\2/p')
if [ -n "$u" ]; then f=$(find "$SD" -name "rollout-*-$u.jsonl" 2>/dev/null | head -n 1); [ -n "$f" ] && { cf=$f; how=resume; cpid=$pid; break; }; fi
if command -v lsof >/dev/null 2>&1; then f=$(lsof -p "$pid" -Fn 2>/dev/null | sed -n 's/^n//p' | grep 'rollout-.*\.jsonl$' | head -n 1); [ -n "$f" ] && { cf=$f; how=lsof; cpid=$pid; break; }; fi
done < "$TADE_TD/cx"
fi
if [ -z "$cf" ]; then
CL="$TADE_TD/cl"
find "$SD" -name 'rollout-*.jsonl' -mtime -14 2>/dev/null | tr '\n' '\000' | statlist | sort -rn | head -n 12 > "$CL"
while read -r m z f; do
if [ -n "$start" ] && [ "$m" -lt "$start" ]; then continue; fi
h=$(head -n 1 "$f" | head -c 30000)
case "$h" in *'"cwd":"'"$dir"'"'*) ;; *'"cwd"'*) continue;; esac
cf=$f; how=cwd; break; done < "$CL"
fi
[ -n "$cf" ] || return 0
echo "@@SRC $how ${cpid:--} - $cf"
tail -c 400000 "$cf" | awk 'length($0)<60000 && /"type": ?"turn_context"/ { tc=$0 } length($0)<8000 && /"type": ?"token_count"/ { a=b; b=$0 } END { if (tc!="") print tc; if (a!="") print a; if (b!="") print b }'; return 0; }
`

// agySh: pick the conversation db of an agy pane (see agy.go) and print its rows with rowid > the last one
// tade already folded (AGYOFF; rowids start at 0, so -1 = nothing read yet), at most ~2 MB of hex per run. Needs the sqlite3 CLI.
const agySh = `agylist() { [ -f "$AGYLST" ] && return 0; tdinit; AGYLST="$TADE_TD/al"
{ printf '%s\n' "$CD"/*.db "$CD"/*.db-wal; } | tr '\n' '\000' | statlist | awk '{ m=$1+0; z=$2+0; p=$0; sub(/^[0-9]+ [0-9]+ /,"",p)
if (p ~ /-wal$/) { b=substr(p,1,length(p)-4); if (m>W[b]) W[b]=m; next } if (z>0) M[p]=m }
END { for (p in M) { m=M[p]; if (W[p]+0>m) m=W[p]+0; printf "%s\t%s\n", m, p } }' | sort -rn | head -n 20 > "$AGYLST"; }
c_agy() { dir="$1"; root="$2"; AD="$HOME/.gemini/antigravity-cli"; CD="$AD/conversations"; [ -d "$CD" ] || return 0; apid=""; start=""; pick=""; how=session; TAB=$(printf '\t')
if [ -n "$5" ] && [ -f "$5" ]; then pick=$5; how=$3; apid=$4; fi
if [ -z "$pick" ]; then
if [ -n "$root" ] && [ "$root" != 0 ]; then
descend "$root" > "$TADE_TD/ag"
while IFS="$TAB" read -r pid args; do
first=${args%% *}; base=${first##*/}
case "$base" in agy|agy.exe|antigravity) ;; *) case "$args" in *antigravity-cli*) ;; *) continue;; esac;; esac
apid=$pid; start=$(startof "$pid"); break
done < "$TADE_TD/ag"
fi
agylist
while IFS="$TAB" read -r m f; do
[ -n "$start" ] && [ "$m" -lt "$start" ] && break
id=$(basename "$f" .db)
h=$(grep -F "$id" "$AD/history.jsonl" 2>/dev/null | tail -n 1)
if [ -n "$h" ]; then case "$h" in *"$dir"*) ;; *) if printf '%s' "$h" | grep -qiE 'cwd|workspace|directory'; then continue; fi;; esac; fi
pick=$f; break
done < "$AGYLST"
if [ -z "$pick" ]; then how=cwd; pick=$(head -n 1 "$AGYLST" | cut -f2); fi
fi
[ -n "$pick" ] || return 0
id=$(basename "$pick" .db)
echo "@@SRC $how ${apid:--} $id $pick"
command -v sqlite3 >/dev/null 2>&1 || { echo "#ANOSQLITE"; return 0; }
uri=$(printf %s "$pick" | sed 's/%/%25/g; s/ /%20/g; s/?/%3F/g; s/#/%23/g')
AE="$TADE_TD/ae"; mode="mode=ro"; : > "$AE"
mx=$(sqlite3 -readonly "file:$uri?mode=ro" "select coalesce(max(rowid),-1) from gen_metadata" 2>"$AE")
case "$mx" in ''|*[!0-9-]*)
  # a WAL-mode db with no -wal/-shm next to it cannot be opened read-only (SQLITE_CANTOPEN: no -shm can be
  # created); immutable=1 reads the main file as-is (nothing newer can be hiding in a -wal that does not exist)
  mode="mode=ro&immutable=1"
  mx=$(sqlite3 -readonly "file:$uri?mode=ro&immutable=1" "select coalesce(max(rowid),-1) from gen_metadata" 2>>"$AE");;
esac
case "$mx" in ''|*[!0-9-]*) echo "#ASQLERR"; printf '#AERR\t%s\n' "$(head -c 400 "$AE" | tr '\n\t' '  ')"; return 0;; esac
[ "$mode" = "mode=ro" ] || echo "#AIMMUTABLE"
off=$(awk -F'\t' -v p="$pick" 'BEGIN{o=-1} $1==p{o=$2} END{print o+0}' "$AGYOFF")
[ "$mx" -lt "$off" ] && { off=-1; echo "#ARESET"; }
printf '#AMAX\t%s\n' "$mx"
[ "$CTXONLY" = 1 ] && off=$((mx-1))
sqlite3 -readonly "file:$uri?$mode" "select rowid||char(9)||hex(data) from gen_metadata where rowid>$off order by rowid" 2>/dev/null | awk -v cap=2000000 '{t+=length($0)+1; if(t>cap) exit; print "#A\t" $0}'
return 0; }
`
