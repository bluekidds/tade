package main

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Claude cost policy (Claude Code's footer $ = ~/.claude.json projects[<cwd>].lastCost carried over on resume
// + the spend since this process started). In order:
//  1. a complete statusline "$NN.NN" on the screen            -> cost_src "claude"   (decided in mergeCtxWhy)
//  2. ~/.cache/claude-status/stdin_ctx.json (claude-pulse: the last statusline stdin of ANY session) whose
//     session_id is this pane's session and that was written within slFresh seconds -> "claude"
//  3. ~/.claude.json lastSessionId == this session: lastCost + transcript cost since the process started -> "claude+"
//  4. the transcript cost since the process started (partial: "$0.00" when nothing was spent yet)          -> "transcript+sub"
const slFresh = 600 // seconds

// claudeCostSh reads the two official cost files in the host's own shell, once per run, and prints only
// "@@SLJ <cost> <age s>" / "@@CJ <lastCost>" for the pane's session id (never any other content).
const claudeCostSh = `cjload() { [ -n "$CJL" ] && return 0; CJL="$TADE_TD/cj"; : > "$CJL"
cj="$HOME/.claude.json"; [ -n "$CLAUDE_CONFIG_DIR" ] && [ -f "$CLAUDE_CONFIG_DIR/.claude.json" ] && cj="$CLAUDE_CONFIG_DIR/.claude.json"
[ -f "$cj" ] || return 0
grep -E '^ {4}"[^"]*": *[{] *$|^ {6}"(lastCost|lastSessionId)" *:' "$cj" 2>/dev/null | awk 'function ind(s){ match(s,/^ */); return RLENGTH }
{ n=ind($0)
  if (n==4 && $0 ~ /": *[{] *$/) { lc=""; ls=""; next }
  if (n==6 && $0 ~ /^ *"lastCost" *:/) { v=$0; sub(/^[^:]*: */,"",v); sub(/[ ,]*$/,"",v); if (v ~ /^[0-9][0-9.eE+-]*$/) lc=v }
  else if (n==6 && $0 ~ /^ *"lastSessionId" *:/) { v=$0; sub(/^[^:]*: *"/,"",v); sub(/".*$/,"",v); ls=v }
  if (lc!="" && ls!="") { print ls, lc; lc=""; ls="" } }' > "$CJL" 2>/dev/null; return 0; }
slload() { [ -n "$SLD" ] && return 0; SLD=1; SLSID=""; SLCOST=""; SLAGE=""; sf="$HOME/.cache/claude-status/stdin_ctx.json"; [ -f "$sf" ] || return 0
set -- $(head -c 200000 "$sf" | awk '{ t=t " " $0 } END{ sid=""; c=""
if (match(t,/"session_id" *: *"[^"]*"/)) { sid=substr(t,RSTART,RLENGTH); sub(/^[^:]*: *"/,"",sid); sub(/"$/,"",sid) }
if (match(t,/"total_cost_usd" *: *[0-9][0-9.eE+-]*/)) { c=substr(t,RSTART,RLENGTH); sub(/^[^:]*: */,"",c) }
else if (match(t,/"cost_usd" *: *[0-9][0-9.eE+-]*/)) { c=substr(t,RSTART,RLENGTH); sub(/^[^:]*: */,"",c) }
print (sid==""?"-":sid), (c==""?"-":c) }')
[ "$1" = - ] || SLSID=$1; [ "$2" = - ] || SLCOST=$2
SLAGE=$(( NOWS - $(mtime "$sf") )); return 0; }
claudecost() { cjload; slload
[ -n "$SLSID" ] && [ "$SLSID" = "$1" ] && [ -n "$SLCOST" ] && echo "@@SLJ $SLCOST $SLAGE"
while read -r cjs cjc; do [ "$cjs" = "$1" ] && { echo "@@CJ $cjc"; break; }; done < "$CJL"; return 0; }
`

// costResult is the outcome of the claude cost policy (rules 2-4).
type costResult struct {
	Cost    float64 // -1 = n/a
	Src     string
	Pending bool
	Partial bool
	Note    string
	Rule    string // one line for `tade ctx --debug`
}

// claudeCostPolicy applies rules 2-4. since/pending/known/partial describe the transcript cost since the
// claude process started (costCache.cost); since < 0 means "no priced model", known=false "not read yet".
func claudeCostPolicy(m ctxMeta, since float64, pending, known, partial bool) costResult {
	switch {
	case m.HasSL && m.SLAge <= slFresh:
		return costResult{Cost: m.SLCost, Src: "claude", Rule: fmt.Sprintf("2. claude-pulse stdin_ctx.json is this session's and %ds old: $%.2f (official)", m.SLAge, m.SLCost)}
	case m.HasCJ:
		switch {
		case !known || pending:
			return costResult{Cost: -1, Pending: true, Rule: fmt.Sprintf("3. ~/.claude.json lastSessionId matches (lastCost $%.2f); waiting for the since-start transcript cost", m.CJCost)}
		}
		add := since
		if add < 0 {
			add, partial = 0, true
		}
		return costResult{Cost: roundCents(m.CJCost + add), Src: "claude+", Partial: partial,
			Rule: fmt.Sprintf("3. ~/.claude.json lastSessionId matches: lastCost $%.2f + since-start transcript $%.2f", m.CJCost, add)}
	case !known || pending:
		return costResult{Cost: -1, Pending: pending, Rule: "4. no official cost file for this session; since-start transcript cost not read yet"}
	case since < 0:
		return costResult{Cost: -1, Rule: "4. no official cost file; the transcript has usage of models without a price -> n/a"}
	}
	note := "since resume only"
	if partial {
		note += ", some models unpriced"
	}
	return costResult{Cost: since, Src: "transcript+sub", Partial: true, Note: note,
		Rule: fmt.Sprintf("4. no official cost file for this session: transcript cost since this process started $%.2f (partial: earlier spend before a resume is not counted)", since)}
}

func roundCents(v float64) float64 { return float64(int64(v*100+0.5)) / 100 }

// costApprox: sources whose number is derived (shown with "≈").
func costApprox(src string) bool { return strings.HasPrefix(src, "transcript") || src == "claude+" }

// parseMetaLine handles the "@@SLJ" / "@@CJ" lines of the script; reports whether it was one.
func (m *ctxMeta) parseMetaLine(l string) bool {
	f := strings.Fields(l)
	if len(f) == 0 {
		return false
	}
	switch f[0] {
	case "@@SLJ":
		if len(f) >= 3 {
			if v, err := strconv.ParseFloat(f[1], 64); err == nil {
				age, _ := strconv.Atoi(f[2])
				m.HasSL, m.SLCost, m.SLAge = true, v, age
			}
		}
		return true
	case "@@CJ":
		if len(f) >= 2 {
			if v, err := strconv.ParseFloat(f[1], 64); err == nil {
				m.HasCJ, m.CJCost = true, v
			}
		}
		return true
	}
	return false
}

// rememberCost keeps the cost of a claude pane from jumping when claude-pulse's footer is sometimes complete
// and sometimes cut by the pane width. A complete official cost (cost_src "claude": footer or stdin_ctx.json) is
// remembered per session together with the since-process-start transcript cost of that moment. While the footer
// is cut (the policy fell to rule 4, "transcript+sub"), cost = remembered + what the transcript added since,
// shown as "claude+". The memory is dropped when the claude process start differs (another process / session).
func (m *ctxMgr) rememberCost(p Pane, c *Ctx, why *[]string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mt := m.meta[p.key()]
	if mt.Path == "" || (mt.How != "session" && mt.How != "resume") {
		return
	}
	sid := strings.TrimSuffix(filepath.Base(mt.Path), ".jsonl")
	hk := hostKey(p.Host)
	key := hk + "|" + sid
	sa := m.cc.Sess[key]
	if sa == nil || sa.Start <= 0 {
		return
	}
	since, pending, known, partial, _ := m.cc.cost(hk, sid)
	if !known || pending || since < 0 {
		return
	}
	if m.cc.Off == nil {
		m.cc.Off = map[string]*offEnt{}
	}
	o := m.cc.Off[key]
	switch {
	case c.CostSrc == "claude" && c.Cost >= 0:
		if o == nil || o.Cost != c.Cost || o.Start != sa.Start {
			m.cc.Off[key] = &offEnt{Cost: c.Cost, Since: since, Start: sa.Start, At: now.Unix()}
			m.cc.smallDirty = true
		}
	case (c.CostSrc == "transcript+sub" || c.CostSrc == "claude+") && o != nil && absInt64(o.Start-sa.Start) <= startSlack:
		add := since - o.Since
		if add < 0 {
			add = 0
		}
		c.Cost, c.CostSrc, c.CostPartial, c.CostNote, c.CostPending = roundCents(o.Cost+add), "claude+", partial, "", false
		c.CostRule = fmt.Sprintf("remembered official $%.2f (seen %s) + transcript since then $%.2f", o.Cost, time.Unix(o.At, 0).Format("15:04:05"), add)
		*why = append(*why, "   footer $ is cut -> "+c.CostRule+" (source=claude+)")
	}
}

// saveLocked writes the files that changed and are due (m.mu held). With end set (the command is about to
// exit) everything unsaved is written now. A noCost manager (`tade agents`) never writes the big file.
func (m *ctxMgr) saveLocked(now time.Time, end bool) {
	if m.persist == "" {
		return
	}
	// small first: after an old one-file cache, the big write drops panes and official from it
	if m.cc.smallDirty && (end || now.Sub(m.lastSmall) >= smallEvery) {
		m.lastSmall = now
		m.cc.saveSmall(m.persist)
	}
	if m.cc.bigDirty && !m.noCost && (end || now.Sub(m.lastBig) >= bigEvery) {
		m.lastBig = now
		m.cc.saveBig(m.persist)
	}
}

// save writes what is due; flush writes what is unsaved, for the end of a command.
func (m *ctxMgr) save() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveLocked(time.Now(), false)
}

func (m *ctxMgr) flush() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saveLocked(time.Now(), true)
}
