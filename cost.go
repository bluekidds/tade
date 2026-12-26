package main

// Incremental transcript cost.
//
// Claude Code's own cost (statusline $) is the official number. When it is not readable, tade derives
// one from the transcripts: the main session jsonl plus <sessionId>/subagents/*.jsonl, since the start
// of those files. Those files get huge (hundreds of MB), so the remote script reads each file only from
// the byte offset tade already accumulated (see ctxOpts.Offsets) and returns partial sums for the new
// bytes; tade keeps the cumulative sums per file, persisted in ~/.tade/ctxcache.json (the small part that
// changes often, panes and official costs, is in ctxpanes.json; see AC-DISK).

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	costEvery    = 60 * time.Second // transcript cost is refreshed at most this often per host
	costBudget   = 96 << 20         // bytes of transcript one script run may read (keeps a run well under the ssh timeout)
	costMaxFiles = 60               // files one run may open
	recentKeep   = 60               // streamed-duplicate ids remembered per file
	cacheTTL     = 7 * 24 * time.Hour
)

// ctxOpts parameterise one ctx script run.
type ctxOpts struct {
	Cost       bool            // also scan transcripts for cost
	CtxOnly    bool            // context only (`tade agents`): no cost scan, no ~/.claude.json / stdin_ctx.json reads
	Budget     int             // max bytes read for cost in this run
	MaxFiles   int             // max files opened for cost in this run
	AgyOffsets string          // "path\trowid" per agy conversation db already read
	AgyHints   map[int]agyHint // req idx -> the conversation db picked a moment ago (skips the process walk + listing)
	Offsets    string          // "=sid\nname\toff\tsig\n…" (see costCache.offsets)
}

// agyHint is a previous pick of the conversation db for one agy pane (see ctxMgr.fetch).
type agyHint struct{ How, PID, Path string }

// ctxCostAwk reads the new bytes of one transcript on stdin. Lines are buffered one behind so a final
// line without its newline (still being written) is left for the next run; it prints the file header
// (@@FILE name size newoff sig reset), per-model sums (#M) and the first/last 20 message keys (#R) so tade
// can fix up a message that was streamed across two runs.
const ctxCostAwk = `function num(s,k,  r){ if(match(s,"\"" k "\": ?[0-9]+")){ r=substr(s,RSTART,RLENGTH); sub(/^[^:]*: ?/,"",r); return r+0 } return 0 }
function sv(s,k,pre,  r){ if(match(s,"\"" k "\": ?\"" pre "[^\"]*\"")){ r=substr(s,RSTART,RLENGTH); sub(/^[^:]*: ?"/,"",r); sub(/"$/,"",r); return r } return "" }
function proc(s,  m,i,o,a,b,k){ C+=length(s)+1
  if (index(s,"\"assistant\"")==0) return
  if (s !~ /"type": ?"assistant"/) return
  m=sv(s,"model",""); if (m=="" || m=="<synthetic>") return
  i=num(s,"input_tokens"); o=num(s,"output_tokens"); a=num(s,"cache_read_input_tokens"); b=num(s,"cache_creation_input_tokens")
  if (i+o+a+b==0) return
  k=sv(s,"id","msg_") "|" sv(s,"requestId",""); if (k=="|") k="n" (++seq)
  if (!(k in N)) { ORD[++n]=k; N[k]=1 }
  M[k]=m; I[k]=i; O[k]=o; A[k]=a; B[k]=b }
{ if (have) proc(prev); prev=$0; have=1 }
END { if (have && complete) proc(prev)
  if (C==0 && cap && len>0) C=len
  printf "@@FILE\t%s\t%s\t%.0f\t%s\t%d\n", nm, sz, off+C, sig, reset
  for (k in N) { m=M[k]; si[m]+=I[k]; so[m]+=O[k]; sa[m]+=A[k]; sb[m]+=B[k] }
  for (m in si) printf "#M\t%s\t%.0f\t%.0f\t%.0f\t%.0f\n", m, si[m], so[m], sa[m], sb[m]
  for (j=1;j<=n;j++) if ((j<=20 || j>n-20) && ORD[j] !~ /^n[0-9]+$/) { k=ORD[j]; printf "#R\t%s\t%s\t%.0f\t%.0f\t%.0f\t%.0f\n", k, M[k], I[k], O[k], A[k], B[k] } }`

// findoffAwk: probe mode (t = ISO start) prints "<abs line start> <1 if its timestamp >= t>" for the first
// stamped line after the (partial) first line of the window; scan mode (scan=1) prints the abs start of
// the first stamped line >= t. Timestamps are ISO-8601 UTC ("2026-12-19T10:11:12.345Z"), so comparing
// their first 19 characters as strings is a time comparison. Run with LC_ALL=C: positions are bytes.
const findoffAwk = `function ts(s,  n,a,x){ if (index(s,"\"timestamp\"")==0) return ""
  n=split(s,a,"\"timestamp\": ?\""); x=substr(a[n],1,19)
  if (x ~ /^20[0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9]$/) return x
  return "" }
BEGIN{ pos=0; first=!scan }
{ len=length($0)+1
  if (first) { first=0; pos+=len; next }
  if (have) { x=ts(prev); if (x!="") { if (scan) { if ((x "")>=(t "")) { print base+ppos; found=1; exit } } else { print base+ppos, ((x "")>=(t "")) ? 1 : 0; found=1; exit } } }
  if (scan) { x=ts($0); if (x!="") { if ((x "")>=(t "")) { print base+pos; found=1; exit } } }
  else { prev=$0; ppos=pos; have=1 }
  pos+=len }
END{ if (!found && scan) print sz }`

// findoffSh defines findoff FILE ISO SIZE: the byte offset of the first line whose "timestamp" is >= ISO
// (transcripts are chronological), found by binary search over small windows read with tail -c / head -c,
// so only the bytes written since a claude process started are ever scanned. 0 when ISO is empty.
const findoffSh = `FOAWK='` + findoffAwk + `'
findoff() { f="$1"; t="$2"; sz="$3"; [ -n "$t" ] || { echo 0; return 0; }
lo=0; hi=$sz
while [ $((hi-lo)) -gt 524288 ]; do
mid=$(( (lo+hi)/2 )); w=262144
while :; do
r=$(tail -c +$((mid+1)) "$f" 2>/dev/null | head -c $w | LC_ALL=C awk -v base=$mid -v t="$t" -v scan=0 "$FOAWK")
if [ -z "$r" ] && [ $w -lt 16777216 ]; then w=$((w*4)); continue; fi
break; done
if [ -z "$r" ]; then hi=$mid; continue; fi
set -- $r
if [ "$2" = 1 ]; then hi=$mid; else lo=$1; fi
done
tail -c +$((lo+1)) "$f" 2>/dev/null | head -c $((hi-lo+16777216)) | LC_ALL=C awk -v base=$lo -v t="$t" -v scan=1 -v sz=$sz "$FOAWK"; }
`

// costscanSh defines costscan(): for one session file, list main + subagents (only those written since the
// claude process started, S/SISO = its start as epoch / ISO), join the sizes with the offsets tade sent, and
// scan only the new bytes of each changed file (within BUDGET / NFILES). A file tade has no offset for starts
// at the first line written since the process started (findoff).
const costscanSh = findoffSh + `costscan() { f="$1"; b=${f##*/}; sid=${b%.jsonl}; sd="${f%.jsonl}/subagents"; CT="$TADE_TD/cs"; TAB=$(printf '\t')
printf '%s\0' "$f" "$sd"/*.jsonl | statlist | awk -v F="$f" -v s="${S:-0}" -v sid="$sid" -v tf="$OFFF" -v st="${S:-0}" 'BEGIN{ while ((getline l < tf) > 0) { if (substr(l,1,1)=="=") { split(substr(l,2),h,"\t"); cur=h[1]; d=h[2]-st; ok=(st>0) ? (h[2]>0 && d<=10 && d>=-10) : (h[2]+0==0); continue } split(l,a,"\t"); if (cur==sid && ok) { o[a[1]]=a[2]; g[a[1]]=a[3] } } }
{ m=$1+0; sz=$2; p=$0; sub(/^[0-9]+ [0-9]+ /,"",p); if (!(p==F || s+0==0 || m>=s+0)) next
  if (index(p,"/subagents/")>0) { nm=p; sub(/.*\//,"",nm) } else nm="main"
  printf "%s\t%s\t%s\t%s\t%s\n", nm, p, sz, (nm in o)?o[nm]:-1, (nm in g)?g[nm]:"" }' > "$CT.w"
while IFS="$TAB" read -r nm p sz off sg; do
if [ "$off" -lt 0 ] 2>/dev/null; then off=$(findoff "$p" "$SISO" "$sz"); [ -n "$off" ] || off=0; fi
if [ "$off" -eq "$sz" ] 2>/dev/null; then printf '@@FILE\t%s\t%s\t%s\t%s\t0\n' "$nm" "$sz" "$sz" "$sg"; continue; fi
if [ "$BUDGET" -le 0 ] || [ "$NFILES" -le 0 ]; then printf '@@FILE\t%s\t%s\t%s\t%s\t0\n' "$nm" "$sz" "$off" "$sg"; continue; fi
NFILES=$((NFILES-1)); reset=0; cur=$sg
if [ "$nm" = main ]; then set -- $(head -c 256 "$p" | cksum); cur=$1; if [ "$off" -ge 256 ] && [ -n "$sg" ] && [ "$cur" != "$sg" ]; then off=$(findoff "$p" "$SISO" "$sz"); reset=1; fi; fi
if [ "$off" -gt "$sz" ]; then off=$(findoff "$p" "$SISO" "$sz"); reset=1; fi
len=$((sz-off)); cap=0; if [ "$len" -gt "$BUDGET" ]; then len=$BUDGET; cap=1; fi
BUDGET=$((BUDGET-len)); comp=0
if [ "$cap" = 0 ] && [ -z "$(tail -c 1 "$p")" ]; then comp=1; fi
tail -c +$((off+1)) "$p" | head -c "$len" | LC_ALL=C awk -v complete=$comp -v cap=$cap -v len=$len -v off=$off -v nm="$nm" -v sz="$sz" -v sig="$cur" -v reset=$reset "$CAWK"
done < "$CT.w"
}
`

const startSlack = 10 // seconds: tolerance when comparing the start times two runs computed for one process

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// ---- cache ----

type recEnt struct {
	K, M string
	U    tokUsage
}

type fileAcc struct {
	Off    int64               `json:"off"`
	Size   int64               `json:"size"`
	Sig    string              `json:"sig,omitempty"`
	Sums   map[string]tokUsage `json:"sums"`
	Recent []recEnt            `json:"recent,omitempty"`
}

type sessAcc struct {
	stored int64    // Seen as the file has it
	Seen   int64    `json:"seen"`
	Start  int64    `json:"start,omitempty"` // epoch of the claude process these sums cover (0 = whole files)
	Files  []string `json:"files"`
}

// costCache holds the cumulative per-file sums. Keys: "host|sid|name" (name = "main" or the subagent file name).
type costCache struct {
	Files map[string]*fileAcc `json:"files"`
	Sess  map[string]*sessAcc `json:"sessions"`           // "host|sid"
	Agy   map[string]*agyAcc  `json:"agy,omitempty"`      // "host|db path"
	Panes map[string]*paneEnt `json:"panes,omitempty"`    // last transcript-derived Ctx per pane (key: pane key|pid), for `tade agents`
	Off   map[string]*offEnt  `json:"official,omitempty"` // "host|sid": last complete official cost seen (see rememberCost)

	bigDirty   bool // files, sessions or agy differ from ctxcache.json
	smallDirty bool // panes or official differ from ctxpanes.json
}

// The two files of the cache: the big part is rewritten rarely, the small part is what other tade
// commands need fresh. The fields are the ones of costCache, so an old one-file cache reads as both.
type bigDoc struct {
	Files map[string]*fileAcc `json:"files"`
	Sess  map[string]*sessAcc `json:"sessions"`
	Agy   map[string]*agyAcc  `json:"agy,omitempty"`
}

type smallDoc struct {
	Panes map[string]*paneEnt `json:"panes"`
	Off   map[string]*offEnt  `json:"official"`
}

// How often one process writes each file, and how old a stored "last seen" may get before it is
// written although nothing else changed (variables so tests need not sleep).
var (
	bigEvery   = 5 * time.Minute
	smallEvery = 10 * time.Second
	seenEvery  = 24 * time.Hour
)

var onCacheWrite = func(path string, n int) {} // tests count writes

// offEnt is the last official (Claude-reported) cost seen for a session: its value, the since-process-start
// transcript cost at that moment, and the process start it belongs to. When the footer is later cut by the pane
// width, cost = Cost + (transcript since-start now - Since), shown as "claude+".
type offEnt struct {
	Cost  float64 `json:"cost"`
	Since float64 `json:"since"`
	Start int64   `json:"start"`
	At    int64   `json:"at"`
}

// paneEnt is one pane's last transcript read: `tade agents` reuses it while it is younger than agentsFresh
// instead of running the host script again.
type paneEnt struct {
	stored int64  // At as the file has it
	At     int64  `json:"at"`
	Tr     Ctx    `json:"tr"`
	Sid    string `json:"sid,omitempty"` // claude session id of the pane (for the remembered official cost)
	Cur    string `json:"cur,omitempty"` // the conversation its session file names (AC-MOVED)
}

const (
	agentsFresh = 30 * time.Second // `tade agents` trusts a pane entry this young without re-reading anything
	paneKeep    = 24 * time.Hour
)

func paneCacheKey(p Pane) string { return p.key() + "|" + strconv.Itoa(p.PID) + "|" + p.Kind }

func newCostCache() *costCache {
	return &costCache{Files: map[string]*fileAcc{}, Sess: map[string]*sessAcc{}, Agy: map[string]*agyAcc{}, Panes: map[string]*paneEnt{}, Off: map[string]*offEnt{}}
}

// fileDelta is what the script reported for one file in one run.
type fileDelta struct {
	Name   string
	Size   int64
	NewOff int64
	Sig    string
	Reset  bool
	Sums   map[string]tokUsage
	Rec    []recEnt
}

func fkey(host, sid, name string) string { return host + "|" + sid + "|" + name }

// apply folds one run's deltas for a session into the cache.
func (cc *costCache) apply(host, sid string, start int64, ds []fileDelta, now time.Time) {
	sk := host + "|" + sid
	sa := cc.Sess[sk]
	if sa == nil {
		sa = &sessAcc{}
		cc.Sess[sk] = sa
		cc.bigDirty = true
	}
	sa.Seen = now.Unix()
	// the sums are only valid for the claude process they were counted for (start jitters by a second or two
	// between runs); a new process, or a cache written before start tracking existed, begins again
	if (start > 0 && (sa.Start == 0 || absInt64(sa.Start-start) > startSlack)) || (start == 0 && sa.Start > 0) {
		for _, n := range sa.Files {
			delete(cc.Files, fkey(host, sid, n))
		}
		sa.Files, sa.Start = nil, start
		cc.bigDirty = true
	}
	var names []string
	for _, d := range ds {
		names = append(names, d.Name)
		k := fkey(host, sid, d.Name)
		a := cc.Files[k]
		if a == nil || d.Reset {
			a = &fileAcc{Sums: map[string]tokUsage{}}
			cc.Files[k] = a
			cc.bigDirty = true
		}
		if d.NewOff != a.Off || d.Size != a.Size {
			cc.bigDirty = true
			// a message streamed across two runs was counted with its old value: take that back first
			old := map[string]recEnt{}
			for _, r := range a.Recent {
				old[r.K] = r
			}
			for _, r := range d.Rec {
				if o, ok := old[r.K]; ok {
					p := a.Sums[o.M]
					p.In, p.Out, p.CR, p.CC = p.In-o.U.In, p.Out-o.U.Out, p.CR-o.U.CR, p.CC-o.U.CC
					a.Sums[o.M] = p
				}
			}
			for m, u := range d.Sums {
				p := a.Sums[m]
				p.In, p.Out, p.CR, p.CC = p.In+u.In, p.Out+u.Out, p.CR+u.CR, p.CC+u.CC
				a.Sums[m] = p
			}
			if len(d.Rec) > 0 {
				seen := map[string]bool{}
				for _, r := range d.Rec {
					seen[r.K] = true
				}
				var keep []recEnt
				for _, r := range a.Recent {
					if !seen[r.K] {
						keep = append(keep, r)
					}
				}
				a.Recent = append(keep, d.Rec...)
				if len(a.Recent) > recentKeep {
					a.Recent = a.Recent[len(a.Recent)-recentKeep:]
				}
			}
		}
		a.Off, a.Size = d.NewOff, d.Size
		if d.Name == "main" && a.Sig != d.Sig {
			cc.bigDirty = true
			a.Sig = d.Sig
		}
	}
	if !slices.Equal(sa.Files, names) || sa.Seen-sa.stored >= int64(seenEvery/time.Second) {
		cc.bigDirty = true
	}
	sa.Files = names
}

// cost prices the session's cumulative sums. known=false until the script has reported the session;
// cost=-1 when no model has a price (partial when only some do); pending while some file is not read to its end yet.
func (cc *costCache) cost(host, sid string) (cost float64, pending, known, partial bool, detail []string) {
	sa := cc.Sess[host+"|"+sid]
	if sa == nil {
		return -1, false, false, false, nil
	}
	per := map[string]tokUsage{}
	for _, n := range sa.Files {
		a := cc.Files[fkey(host, sid, n)]
		if a == nil {
			pending = true
			continue
		}
		if a.Off < a.Size {
			pending = true
		}
		for m, u := range a.Sums {
			p := per[m]
			p.In, p.Out, p.CR, p.CC = p.In+u.In, p.Out+u.Out, p.CR+u.CR, p.CC+u.CC
			per[m] = p
		}
	}
	detail = append(detail, fmt.Sprintf("%d transcript file(s): main + %d subagent(s), only usage since this claude process started (%s)", len(sa.Files), max(0, len(sa.Files)-1), startLabel(sa.Start)))
	if len(per) == 0 && !pending { // nothing spent since the process started (e.g. just resumed)
		return 0, false, true, false, append(detail, "no usage since this process started: $0.00")
	}
	total, partial, any, d2 := priceSums(per)
	detail = append(detail, d2...)
	if pending {
		detail = append(detail, "still reading the transcripts in the background (cost shown as … until done)")
	}
	if !any {
		return -1, pending, true, partial, detail
	}
	detail = append(detail, fmt.Sprintf("total $%.2f%s", total, map[bool]string{true: "+ (partial: unpriced models above are not included)", false: ""}[partial]))
	return math.Round(total*100) / 100, pending, true, partial, detail
}

func startLabel(s int64) string {
	if s <= 0 {
		return "start unknown: whole files"
	}
	return "from " + time.Unix(s, 0).Format("2006-01-02 15:04:05")
}

// priceSums prices per-model usage. any=false when no model has a price; partial=true when some do not
// (their lines say NO PRICE in detail).
func priceSums(per map[string]tokUsage) (total float64, partial, any bool, detail []string) {
	var ms []string
	for m := range per {
		ms = append(ms, m)
	}
	sort.Strings(ms)
	for _, m := range ms {
		u := per[m]
		p, ok := priceFor(m)
		if !ok {
			partial = true
			detail = append(detail, fmt.Sprintf("%s: in=%d out=%d cache_read=%d cache_write=%d  NO PRICE (add it to config \"prices\")", m, u.In, u.Out, u.CR, u.CC))
			continue
		}
		cost := (float64(u.In)*p.In + float64(u.Out)*p.Out + float64(u.CC)*p.CacheWrite + float64(u.CR)*p.CacheRead) / 1e6
		total += cost
		any = true
		detail = append(detail, fmt.Sprintf("%s: in=%d out=%d cache_read=%d cache_write=%d  @ %g/%g/%g/%g per Mtok = $%.4f", m, u.In, u.Out, u.CR, u.CC, p.In, p.Out, p.CacheRead, p.CacheWrite, cost))
	}
	return
}

// offsets renders the table the script joins against: "=sid" then "name\toff\tsig" per file.
func (cc *costCache) offsets(host string, now time.Time) string {
	var sids []string
	for k, sa := range cc.Sess {
		if strings.HasPrefix(k, host+"|") && now.Sub(time.Unix(sa.Seen, 0)) < cacheTTL {
			sids = append(sids, k)
		}
	}
	sort.Strings(sids)
	var b strings.Builder
	for _, k := range sids {
		sid := strings.TrimPrefix(k, host+"|")
		fmt.Fprintf(&b, "=%s\t%d\n", sid, cc.Sess[k].Start)
		for _, n := range cc.Sess[k].Files {
			if a := cc.Files[fkey(host, sid, n)]; a != nil && a.Off > 0 {
				fmt.Fprintf(&b, "%s\t%d\t%s\n", n, a.Off, a.Sig)
			}
		}
	}
	return b.String()
}

func (cc *costCache) prune(now time.Time) {
	for k, e := range cc.Panes {
		if now.Sub(time.Unix(e.At, 0)) >= paneKeep {
			delete(cc.Panes, k)
		}
	}
	for k, o := range cc.Off {
		if now.Sub(time.Unix(o.At, 0)) >= cacheTTL {
			delete(cc.Off, k)
		}
	}
	for k, a := range cc.Agy {
		if now.Sub(time.Unix(a.Seen, 0)) >= cacheTTL {
			delete(cc.Agy, k)
		}
	}
	for k, sa := range cc.Sess {
		if now.Sub(time.Unix(sa.Seen, 0)) < cacheTTL {
			continue
		}
		parts := strings.SplitN(k, "|", 2)
		for _, n := range sa.Files {
			delete(cc.Files, fkey(parts[0], parts[len(parts)-1], n))
		}
		delete(cc.Sess, k)
	}
}

func ctxCachePath() string { return filepath.Join(homeDir(), "ctxcache.json") }

// ctxPanesPath is the small file that goes with the cache file path.
func ctxPanesPath(path string) string { return filepath.Join(filepath.Dir(path), "ctxpanes.json") }

func loadCostCache(path string) *costCache {
	cc := newCostCache()
	if b, err := os.ReadFile(path); err == nil {
		var d costCache
		if json.Unmarshal(b, &d) == nil && d.Files != nil && d.Sess != nil {
			cc = &d
		}
	}
	// panes and official come from the small file; without it, from an old one-file cache (and are then
	// written to the small file before the big one can be rewritten without them)
	var sm smallDoc
	if b, err := os.ReadFile(ctxPanesPath(path)); err == nil && json.Unmarshal(b, &sm) == nil {
		cc.Panes, cc.Off = sm.Panes, sm.Off
	} else {
		cc.smallDirty = len(cc.Panes)+len(cc.Off) > 0
	}
	if cc.Agy == nil {
		cc.Agy = map[string]*agyAcc{}
	}
	if cc.Panes == nil {
		cc.Panes = map[string]*paneEnt{}
	}
	if cc.Off == nil {
		cc.Off = map[string]*offEnt{}
	}
	cc.prune(time.Now())
	cc.markBigStored()
	cc.markSmallStored()
	return cc
}

func (cc *costCache) markBigStored() {
	for _, sa := range cc.Sess {
		sa.stored = sa.Seen
	}
	for _, a := range cc.Agy {
		a.stored = a.Seen
	}
}

func (cc *costCache) markSmallStored() {
	for _, e := range cc.Panes {
		e.stored = e.At
	}
}

// save writes both files now, whether or not anything changed (ctxMgr.saveLocked decides when to write).
func (cc *costCache) save(path string) {
	if path == "" {
		return
	}
	cc.saveSmall(path)
	cc.saveBig(path)
}

func (cc *costCache) saveSmall(path string) {
	if writeCache(ctxPanesPath(path), smallDoc{cc.Panes, cc.Off}) {
		cc.smallDirty = false
		cc.markSmallStored()
	}
}

func (cc *costCache) saveBig(path string) {
	if writeCache(path, bigDoc{cc.Files, cc.Sess, cc.Agy}) {
		cc.bigDirty = false
		cc.markBigStored()
	}
}

// writeCache replaces path with v as JSON (temporary file + rename, mode 0600).
func writeCache(path string, v any) bool {
	b, err := json.Marshal(v)
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return false
	}
	tmp := path + ".tmp." + strconv.Itoa(os.Getpid())
	if os.WriteFile(tmp, b, 0o600) != nil || os.Rename(tmp, path) != nil {
		os.Remove(tmp)
		return false
	}
	onCacheWrite(path, len(b))
	return true
}

// parseFileSection parses the "#M"/"#R" lines that follow a "@@FILE" header into d.
func (d *fileDelta) addLine(ln string) {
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
			if d.Sums == nil {
				d.Sums = map[string]tokUsage{}
			}
			u := d.Sums[f[1]]
			u.In, u.Out, u.CR, u.CC = u.In+n(2), u.Out+n(3), u.CR+n(4), u.CC+n(5)
			d.Sums[f[1]] = u
		}
	case "#R":
		if len(f) >= 7 {
			d.Rec = append(d.Rec, recEnt{f[1], f[2], tokUsage{n(3), n(4), n(5), n(6)}})
		}
	}
}

func parseFileHeader(ln string) (fileDelta, bool) {
	f := strings.Split(ln, "\t")
	if len(f) < 6 {
		return fileDelta{}, false
	}
	size, _ := strconv.ParseInt(f[2], 10, 64)
	off, _ := strconv.ParseInt(f[3], 10, 64)
	return fileDelta{Name: f[1], Size: size, NewOff: off, Sig: f[4], Reset: f[5] == "1"}, true
}
