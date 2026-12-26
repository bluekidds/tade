package main

// AC-HISTORY: list past Claude Code conversations (this Mac + saved hosts) and resume one inside Tade.
// Source: ~/.claude/projects/<encoded-cwd>/<sessionId>.jsonl. Only the head (256 KB) and title lines are read, and the
// only conversation text ever shown is one title line.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	histScanHead   = 256 << 10 // how much of the file start is searched for the folder and the first prompt
	histScanLineMx = 1 << 20   // longest summary / custom-title line read whole
	histDefLimit   = 50
	histFetchN     = 200
	histTitleMax   = 80
	histRecentSec  = 60 // a transcript written to more recently than this may still be open somewhere

	// remote: what the script prints per transcript (H, cwd, one prompt line cut to 3000 bytes, two titles cut to 800)
	histRemotePerFile = 6 << 10
	histRemoteSlack   = 64 << 10
)

// histRemoteCap is the byte cap of the remote output for n transcripts: 6 KB per entry and 64 KB of slack for the
// live session files.
func histRemoteCap(n int) int { return n*histRemotePerFile + histRemoteSlack }

// stripControl drops every control rune (terminal escape injection through a transcript-controlled string).
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// histRunOn runs a script on a host (replaced in tests).
var histRunOn = runOn

type histItem struct {
	Host      string `json:"host"`
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Title     string `json:"title"`
	UpdatedAt int64  `json:"updated_at"` // ms
	Size      int64  `json:"size"`
	Alive     bool   `json:"alive"`
	LiveRef   string `json:"live_ref"`
	InTade    bool   `json:"in_tade,omitempty"`
	rawHost   string
	procs     []histProc // the processes whose session file names it, when Alive
}

type histProc struct {
	pid    int
	ref    string
	inTade bool
}

// ---- transcript head parsing -------------------------------------------------------------------------

type jline struct {
	Type        string `json:"type"`
	Cwd         string `json:"cwd"`
	IsMeta      bool   `json:"isMeta"`
	Summary     string `json:"summary"`
	CustomTitle string `json:"customTitle"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func collapseWS(s string) string { return strings.Join(strings.Fields(s), " ") }

// cleanText collapses whitespace, drops control runes (terminal escape injection), collapses again.
func cleanText(s string) string { return collapseWS(stripControl(collapseWS(s))) }

// userText returns the prompt text of a user line, "" for tool results and non-text content.
func userText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			return ""
		case "text":
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, " ")
}

// histNoiseTags are the machine-written prompt openers (after "<") that never make a title: wake / relay / coordinator
// messages, system reminders, task notifications, agent messages.
var histNoiseTags = []string{"wake ", "relay", "coordinator-relay", "system-reminder", "task-notification", "agent-message"}

func noisePrompt(s string) bool {
	if strings.HasPrefix(s, "<command-") || strings.HasPrefix(s, "<local-command") || strings.HasPrefix(s, "Caveat:") {
		return true
	}
	for _, t := range histNoiseTags {
		if strings.HasPrefix(s, "<"+t) {
			return true
		}
	}
	return false
}

// histNoiseGrep is the remote grep -v filter for histNoiseTags, in the literal "<" and the \u003c forms, for both
// "content" and "text" strings.
func histNoiseGrep() string {
	var b strings.Builder
	for _, t := range histNoiseTags {
		for _, k := range []string{"content", "text"} {
			b.WriteString(` -e '"` + k + `":"<` + t + `' -e '"` + k + `":"\\u003c` + t + `'`)
		}
	}
	return b.String()
}

// String fields of a JSON line that may be cut short: the closing quote is optional.
var (
	jsContentRe = lazyRe(`"content":"((?:[^"\\]|\\.)*)`)
	jsTextRe    = lazyRe(`"text":"((?:[^"\\]|\\.)*)`)
	jsCwdRe     = lazyRe(`"cwd":"((?:[^"\\]|\\.)*)`)
	jsCustomRe  = lazyRe(`"customTitle":"((?:[^"\\]|\\.)*)`)
	jsSummaryRe = lazyRe(`"summary":"((?:[^"\\]|\\.)*)`)
)

// unquoteJSON undoes the JSON escapes of m (the inside of a string); errors leave it as is.
func unquoteJSON(m string) string {
	if u, err := strconv.Unquote(`"` + m + `"`); err == nil {
		return u
	}
	return m
}

func jsField(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	return unquoteJSON(m[1])
}

// tolerantUserText pulls the prompt out of a user line that is not valid JSON (cut short): the first of
// "content":"…" and "text":"…".
func tolerantUserText(l string) string {
	c := jsContentRe().FindStringSubmatchIndex(l)
	t := jsTextRe().FindStringSubmatchIndex(l)
	m := c
	if m == nil || (t != nil && t[0] < m[0]) {
		m = t
	}
	if m == nil {
		return ""
	}
	return unquoteJSON(l[m[2]:m[3]])
}

// promptFromUserLine returns the cleaned prompt of one user line (valid or cut short JSON); "" for meta lines, tool
// results, noise prompts and anything that is not a user line.
func promptFromUserLine(l string) string {
	if !strings.Contains(l, `"type":"user"`) || strings.Contains(l, `"isMeta":true`) || strings.Contains(l, "tool_result") {
		return ""
	}
	var t string
	var j jline
	if json.Unmarshal([]byte(l), &j) == nil {
		if j.Type != "user" || j.IsMeta {
			return ""
		}
		t = userText(j.Message.Content)
	} else {
		t = tolerantUserText(l)
	}
	if t = cleanText(t); t == "" || noisePrompt(t) {
		return ""
	}
	return t
}

// headInfo is what the start of a transcript yields.
type headInfo struct{ cwd, custom, summary, prompt string }

// title: a rename the user made beats a summary beats the first real prompt.
func (h headInfo) title() string {
	for _, t := range []string{h.custom, h.summary, h.prompt} {
		if t != "" {
			return t
		}
	}
	return ""
}

// scanHead extracts cwd, titles and the first real prompt from the first bytes of a transcript. A cut last line
// is read tolerantly.
func scanHead(head []byte) headInfo {
	var h headInfo
	for _, l := range strings.Split(string(head), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || l[0] != '{' {
			continue
		}
		var j jline
		if json.Unmarshal([]byte(l), &j) != nil {
			if h.prompt == "" {
				h.prompt = promptFromUserLine(l)
			}
			continue
		}
		if h.cwd == "" && j.Cwd != "" {
			h.cwd = j.Cwd
		}
		switch j.Type {
		case "summary":
			if t := cleanText(j.Summary); t != "" {
				h.summary = t
			}
		case "custom-title":
			if t := cleanText(j.CustomTitle); t != "" {
				h.custom = t
			}
		case "user":
			if h.prompt == "" && !j.IsMeta {
				if t := cleanText(userText(j.Message.Content)); t != "" && !noisePrompt(t) {
					h.prompt = t
				}
			}
		}
	}
	return h
}

// finish applies the display rules: control runes out before truncating.
func (h headInfo) finish() (cwd, title string) {
	return stripControl(h.cwd), truncRunes(stripControl(h.title()), histTitleMax)
}

// parseTranscriptHead extracts cwd and title from the first bytes of a transcript.
func parseTranscriptHead(head []byte) (cwd, title string) { return scanHead(head).finish() }

var (
	markCustom  = []byte(`"type":"custom-title"`)
	markSummary = []byte(`"type":"summary"`)
)

// scanTitleLines streams a whole transcript and returns the last custom-title and the last summary. Only lines
// that carry the type marker are held in memory (at most histScanLineMx); everything else is skipped.
func scanTitleLines(r io.Reader) (custom, summary string) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		frag, err := br.ReadSlice('\n')
		keep := len(frag) > 0 && (bytes.Contains(frag, markCustom) || bytes.Contains(frag, markSummary))
		var line []byte
		if keep {
			line = append(line, frag...)
		}
		for err == bufio.ErrBufferFull {
			frag, err = br.ReadSlice('\n')
			if keep && len(line) < histScanLineMx {
				line = append(line, frag...)
			}
		}
		if keep {
			l := string(line)
			if strings.Contains(l, `"type":"custom-title"`) {
				if t := cleanText(jsField(jsCustomRe(), l)); t != "" {
					custom = t
				}
			}
			if strings.Contains(l, `"type":"summary"`) {
				if t := cleanText(jsField(jsSummaryRe(), l)); t != "" {
					summary = t
				}
			}
		}
		if err != nil {
			return custom, summary
		}
	}
}

func sidFromPath(p string) (string, bool) {
	b := filepath.Base(p)
	if !strings.HasSuffix(b, ".jsonl") || strings.HasPrefix(b, "agent-") {
		return "", false
	}
	sid := strings.TrimSuffix(b, ".jsonl")
	return sid, sessIDRe().MatchString(sid)
}

// ---- local ---------------------------------------------------------------------------------------

type histFile struct {
	path  string
	mtime time.Time
	size  int64
}

// histIDMatch: onlyID "" matches all; a full id matches exactly; a shorter one is a prefix.
func histIDMatch(sid, onlyID string) bool {
	if onlyID == "" {
		return true
	}
	if len(onlyID) >= 36 {
		return sid == onlyID
	}
	return strings.HasPrefix(strings.ToLower(sid), strings.ToLower(onlyID))
}

func localHistFiles(onlyID string) []histFile {
	var fs []histFile
	dirs, _ := os.ReadDir(projectsDir())
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		ents, _ := os.ReadDir(filepath.Join(projectsDir(), d.Name()))
		for _, e := range ents {
			sid, ok := sidFromPath(e.Name())
			if !ok || e.IsDir() || !histIDMatch(sid, onlyID) {
				continue
			}
			fi, err := e.Info()
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			fs = append(fs, histFile{filepath.Join(projectsDir(), d.Name(), e.Name()), fi.ModTime(), fi.Size()})
		}
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].mtime.After(fs[j].mtime) })
	return fs
}

func readHead(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, histScanHead))
	return b
}

// localTranscript reads the folder and title of one transcript: the first 256 KB for the folder and the first
// prompt, then a streaming pass over the whole file for renames (custom-title) and summaries, which can sit
// anywhere. Memory stays bounded.
func localTranscript(path string) (cwd, title string) {
	h := scanHead(readHead(path))
	if f, err := os.Open(path); err == nil {
		custom, summary := scanTitleLines(f)
		f.Close()
		if custom != "" {
			h.custom = custom
		}
		if summary != "" {
			h.summary = summary
		}
	}
	return h.finish()
}

func localHistory(n int, onlyID string) []histItem {
	fs := localHistFiles(onlyID)
	if n > 0 && len(fs) > n {
		fs = fs[:n]
	}
	var out []histItem
	for _, f := range fs {
		sid, _ := sidFromPath(f.path)
		cwd, title := localTranscript(f.path)
		out = append(out, histItem{Host: "local", SessionID: sid, Cwd: cwd, Title: title, UpdatedAt: f.mtime.UnixMilli(), Size: f.size})
	}
	return out
}

// ---- remote --------------------------------------------------------------------------------------

// remoteHistScript prints the live session files (alive|{json}, like tade loose), then for the newest n transcripts
// (agent-* sidechains skipped) only what the list shows, extracted on the host with sh/grep/head/tail/cut:
//
//	H|mtime|size|path   C|"cwd":"…"   P|<first real user line, cut to 3000 bytes>   T|"customTitle":"…"   S|"summary":"…"   E
//
// About 1–5 KB per transcript instead of a 32 KB head. Output is capped.
func remoteHistScript(n int, onlyID string) string {
	glob := `"$d"/*/*.jsonl`
	if len(onlyID) >= 36 {
		glob = `"$d"/*/` + onlyID + `.jsonl`
	} else if onlyID != "" { // hex prefix (validated by findHistory): names are listed first, heads are read only for matches
		glob = `"$d"/*/` + strings.ToLower(onlyID) + `*.jsonl`
	}
	const str = `([^"\\]|\\.)*`
	head := `head -c ` + strconv.Itoa(histScanHead) + ` "$f"`
	// the first user line that is not meta, not a tool result and not a /command or caveat notice
	// (both literal "<" and the \u003c form some writers use)
	prompt := head + ` | grep '"type":"user"' | grep -v -e '"isMeta":true' -e tool_result` +
		` -e '"content":"<command-' -e '"content":"<local-command' -e '"content":"Caveat:'` +
		` -e '"text":"<command-' -e '"text":"<local-command' -e '"text":"Caveat:'` +
		` -e '"content":"\\u003ccommand-' -e '"content":"\\u003clocal-command'` +
		` -e '"text":"\\u003ccommand-' -e '"text":"\\u003clocal-command'` + histNoiseGrep() +
		` | head -n 1 | cut -c1-3000`
	return `( ` + remoteLooseScript + ` ); ` + remoteTadeScript + ` d="${TADE_CLAUDE_PROJECTS:-$HOME/.claude/projects}"; [ -d "$d" ] || exit 0; ` +
		`( ls -t ` + glob + ` 2>/dev/null | grep -v '/agent-' | head -n ` + strconv.Itoa(n) + ` | while IFS= read -r f; do ` +
		`[ -f "$f" ] || continue; m=$(stat -c %Y "$f" 2>/dev/null || stat -f %m "$f" 2>/dev/null); s=$(stat -c %s "$f" 2>/dev/null || stat -f %z "$f" 2>/dev/null); ` +
		`c=$(` + head + ` | grep -oE '"cwd":"` + str + `"' | head -n 1 | cut -c1-800); ` +
		`p=$(` + prompt + `); ` +
		`t=$(grep -E '"type":"(summary|custom-title)"' "$f" | grep -oE '"(customTitle|summary)":"` + str + `"'); ` +
		`ct=$(printf '%s\n' "$t" | grep '^"customTitle"' | tail -n 1 | cut -c1-800); ` +
		`sm=$(printf '%s\n' "$t" | grep '^"summary"' | tail -n 1 | cut -c1-800); ` +
		`printf 'H|%s|%s|%s\nC|%s\nP|%s\nT|%s\nS|%s\nE\n' "$m" "$s" "$f" "$c" "$p" "$ct" "$sm"; done ) | head -c ` + strconv.Itoa(histRemoteCap(n)) + `; true`
}

// parseRemoteHistory parses remoteHistScript output.
func parseRemoteHistory(host, out string) ([]histItem, []sessEntry) {
	es := parseLooseOutput(out)
	var items []histItem
	var cur *histItem
	var h headInfo
	flush := func() {
		if cur != nil {
			cur.Cwd, cur.Title = h.finish()
		}
		cur, h = nil, headInfo{}
	}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "H|"):
			flush()
			p := strings.SplitN(l, "|", 4)
			if len(p) != 4 {
				continue
			}
			sid, ok := sidFromPath(p[3])
			m, e1 := strconv.ParseInt(p[1], 10, 64)
			sz, _ := strconv.ParseInt(p[2], 10, 64)
			if !ok || e1 != nil {
				continue
			}
			items = append(items, histItem{Host: hostLabel(host), rawHost: host, SessionID: sid, UpdatedAt: m * 1000, Size: sz})
			cur = &items[len(items)-1]
		case cur == nil:
		case strings.HasPrefix(l, "C|"):
			h.cwd = jsField(jsCwdRe(), l[2:])
		case strings.HasPrefix(l, "P|"):
			h.prompt = promptFromUserLine(l[2:])
		case strings.HasPrefix(l, "T|"):
			h.custom = cleanText(jsField(jsCustomRe(), l[2:]))
		case strings.HasPrefix(l, "S|"):
			h.summary = cleanText(jsField(jsSummaryRe(), l[2:]))
		case l == "E":
			flush()
		}
	}
	flush()
	return items, es
}

// ---- merge + listing -------------------------------------------------------------------------------

// histTade is what decides "this claude runs inside a Tade agent": the process table (pid -> ppid) of one host and
// the pane_pid -> agent name of the Tade tmux server there (local: $TADE_SOCKET; remote: the tade-remote socket).
type histTade struct {
	ppid  map[int]int
	panes map[int]string
}

// agent returns the Tade agent whose pane process is pid or one of its ancestors (at most 3 parent steps).
func (t histTade) agent(pid int) (string, bool) {
	if len(t.panes) == 0 {
		return "", false
	}
	for i := 0; i <= 3 && pid > 1; i++ {
		if n, ok := t.panes[pid]; ok {
			return n, true
		}
		pid = t.ppid[pid]
	}
	return "", false
}

// parsePsPairs reads `ps -axo pid=,ppid=` output.
func parsePsPairs(out string) map[int]int {
	m := map[int]int{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		p, e1 := strconv.Atoi(f[0])
		pp, e2 := strconv.Atoi(f[1])
		if e1 == nil && e2 == nil {
			m[p] = pp
		}
	}
	return m
}

// histLocalTade collects the local process table and Tade's panes (replaced in tests).
var histLocalTade = func() histTade {
	t := histTade{panes: map[int]string{}}
	if out, err := exec.Command("ps", "-axo", "pid=,ppid=").Output(); err == nil {
		t.ppid = parsePsPairs(string(out))
	}
	if ps, err := agents(); err == nil {
		for _, p := range ps {
			if p.PID > 0 && p.Name != "" && !p.Dead {
				t.panes[p.PID] = p.Name
			}
		}
	}
	return t
}

// remoteTadeScript prints the host's process table (PS|pid|ppid) and the panes of the tade-remote tmux server
// (PN|pane_pid|session name); parseRemoteTade reads them. Runs inside the one ssh exec of remoteHistScript.
const remoteTadeScript = `ps -axo pid=,ppid= 2>/dev/null | awk 'NF==2{print "PS|"$1"|"$2}'; ` +
	`tmux -u -L ` + remoteSocket + ` list-panes -a -F 'PN|#{pane_pid}|#{session_name}' 2>/dev/null; `

func parseRemoteTade(out string) histTade {
	t := histTade{ppid: map[int]int{}, panes: map[int]string{}}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "PS|"):
			f := strings.Split(l, "|")
			if len(f) == 3 {
				p, e1 := strconv.Atoi(f[1])
				pp, e2 := strconv.Atoi(f[2])
				if e1 == nil && e2 == nil {
					t.ppid[p] = pp
				}
			}
		case strings.HasPrefix(l, "PN|"):
			f := strings.SplitN(l, "|", 3)
			if len(f) == 3 {
				// a linked window is listed once per session: the copy of a viewer or the watch session is not its name
				if p, err := strconv.Atoi(f[1]); err == nil && p > 0 && f[2] != "" && !strings.HasPrefix(f[2], termSessPrefix) {
					t.panes[p] = f[2]
				}
			}
		}
	}
	return t
}

// markAlive sets alive/in_tade/live_ref from the session files of the same host. A conversation is "in Tade" only when
// its claude process descends (≤3 levels) from a pane of a Tade agent; live_ref is then the Tade agent name. Anything
// else (plain terminal, the user's own tmux, another tmux server) is host/shortSID for `tade protect`.
func markAlive(items []histItem, es []sessEntry, host string, td histTade) {
	live := map[string][]sessFile{}
	for _, e := range es {
		if e.alive && sessIDRe().MatchString(e.sf.SessionID) {
			live[e.sf.SessionID] = append(live[e.sf.SessionID], e.sf)
		}
	}
	for i := range items {
		for _, sf := range live[items[i].SessionID] {
			p := histProc{pid: sf.Pid, ref: hostLabel(host) + "/" + shortSID(sf.SessionID)}
			if name, ok := td.agent(sf.Pid); ok {
				p.ref, p.inTade = name, true
			}
			items[i].procs = append(items[i].procs, p)
			items[i].Alive, items[i].LiveRef, items[i].InTade = true, p.ref, p.inTade
		}
	}
}

// confirmAlive asks once more before a command refuses or redirects because the conversation is open: the session-file
// readers use kill -0, which an ended process still answers until its parent collects it. Only an explicit "gone" for
// every process changes it; when aliveOn can not tell, it is alive. Not for listing: it starts a process per pid.
func (it *histItem) confirmAlive() {
	if !it.Alive || len(it.procs) == 0 {
		return
	}
	for i := len(it.procs) - 1; i >= 0; i-- {
		p := it.procs[i]
		if alive, err := aliveOn(it.rawHost, p.pid); err != nil || alive {
			it.LiveRef, it.InTade = p.ref, p.inTade
			return
		}
	}
	it.Alive, it.LiveRef, it.InTade = false, "", false
}

// historyHostCap lists one host; capped reports that the fetch count was reached (older conversations may exist).
func historyHostCap(host string, n int, onlyID string) (items []histItem, capped bool, err error) {
	if isLocalHost(host) {
		items = localHistory(n, onlyID)
		es := readLocalSessions()
		var td histTade
		needTade := false
		for _, it := range items { // the process table is read only when something may be live
			for _, e := range es {
				if e.alive && e.sf.SessionID == it.SessionID {
					needTade = true
				}
			}
		}
		if needTade {
			td = histLocalTade()
		}
		markAlive(items, es, "", td)
		return items, onlyID == "" && n > 0 && len(items) >= n, nil
	}
	out, err := histRunOn(host, remoteHistScript(n, onlyID))
	if err != nil {
		return nil, false, fmt.Errorf("could not reach %s: %v", hostLabel(host), err)
	}
	items, es := parseRemoteHistory(host, out)
	markAlive(items, es, host, parseRemoteTade(out))
	return items, onlyID == "" && n > 0 && (len(out) >= histRemoteCap(n) || len(items) >= n), nil
}

func historyHost(host string, n int, onlyID string) ([]histItem, error) {
	items, _, err := historyHostCap(host, n, onlyID)
	return items, err
}

func historyHostList(hostFlag string) []string {
	switch hostFlag {
	case "":
		return append([]string{""}, loadHosts()...)
	case "local":
		return []string{""}
	}
	return []string{hostFlag}
}

// historyAll queries the hosts concurrently (one ssh exec each). Failed hosts are reported in errs, not fatal.
func historyAll(hostFlag string, n int, onlyID string) ([]histItem, []error) {
	items, errs, _ := historyAllCap(hostFlag, n, onlyID)
	return items, errs
}

// historyAllCap is historyAll plus the labels of the hosts whose fetch count was reached.
func historyAllCap(hostFlag string, n int, onlyID string) (items []histItem, errs []error, capped []string) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, h := range historyHostList(hostFlag) {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			it, c, err := historyHostCap(h, n, onlyID)
			mu.Lock()
			defer mu.Unlock()
			if c {
				capped = append(capped, hostLabel(h))
			}
			items = append(items, it...)
			if err != nil {
				errs = append(errs, err)
			}
		}(h)
	}
	wg.Wait()
	sort.SliceStable(items, func(i, j int) bool { return items[i].UpdatedAt > items[j].UpdatedAt })
	sort.Strings(capped)
	return items, errs, capped
}

func filterHistory(items []histItem, query string, limit int) []histItem {
	q := strings.ToLower(strings.TrimSpace(query))
	out := []histItem{}
	for _, it := range items {
		if q != "" && !strings.Contains(strings.ToLower(it.Title+"\n"+it.Cwd+"\n"+it.Host+"\n"+it.SessionID), q) {
			continue
		}
		out = append(out, it)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func histWhen(ms int64) string { return time.UnixMilli(ms).Format("01-02 15:04") }

// histFetchCount is how many transcripts per host to read: a plain listing needs only what is shown, a search needs depth.
func histFetchCount(query string, limit int) int {
	if strings.TrimSpace(query) != "" && limit < histFetchN {
		return histFetchN
	}
	return limit
}

func cmdHistory(cfg Config, f flags) int {
	if len(f.pos) > 0 && f.pos[0] == "resume" {
		return cmdHistoryResume(cfg, f)
	}
	limit := histDefLimit
	if v := f.get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return die(fmt.Errorf("--limit must be a positive number"))
		}
		limit = n
	}
	query := strings.Join(f.pos, " ")
	fetch := histFetchCount(query, limit)
	items, errs, capped := historyAllCap(f.get("host"), fetch, "")
	for _, e := range errs {
		fmt.Fprintln(os.Stderr, "tade:", e)
	}
	items = filterHistory(items, query, limit)
	if fetch > limit && len(items) < limit { // the search may have missed older conversations
		for _, h := range capped {
			fmt.Fprintf(os.Stderr, "tade: %s: (searched newest %d; use --limit for more)\n", h, fetch)
		}
	}
	if f.on("json") {
		b, _ := json.Marshal(struct {
			Items []histItem `json:"items"`
		}{items})
		fmt.Println(string(b))
		return 0
	}
	if len(items) == 0 {
		fmt.Println("(no past conversations found)")
		return 0
	}
	var tbl [][]string
	for _, it := range items {
		folder := filepath.Base(strings.TrimRight(it.Cwd, "/"))
		if it.Cwd == "" {
			folder = "?"
		}
		title := it.Title
		if it.Alive {
			title = "● " + title
		}
		tbl = append(tbl, []string{histWhen(it.UpdatedAt), it.Host, folder, title})
	}
	printTable(os.Stdout, "", []string{"WHEN", "HOST", "FOLDER", "TITLE"}, tbl, []int{12, 14, 24, 90})
	return 0
}

// ---- resume --------------------------------------------------------------------------------------

// findHistory resolves a full session id or a prefix of at least 8 characters to exactly one conversation.
func findHistory(id, hostFlag string) (histItem, error) {
	var items []histItem
	var errs []error
	if sessIDRe().MatchString(id) && len(id) == 36 {
		items, errs = historyAll(hostFlag, 1, id)
	} else if len(id) >= 8 && regexp.MustCompile(`^[0-9a-fA-F-]+$`).MatchString(id) {
		var all []histItem
		all, errs = historyAll(hostFlag, 50, id)
		for _, it := range all {
			if strings.HasPrefix(strings.ToLower(it.SessionID), strings.ToLower(id)) {
				items = append(items, it)
			}
		}
	} else {
		return histItem{}, fmt.Errorf("%q is not a conversation id (36 characters, or the first 8+)", id)
	}
	switch len(items) {
	case 1:
		return items[0], nil
	case 0:
		if len(errs) > 0 {
			return histItem{}, fmt.Errorf("conversation %s not found (%v)", id, errs[0])
		}
		return histItem{}, fmt.Errorf("conversation %s not found (see `tade history`)", id)
	}
	hs := map[string]bool{}
	for _, it := range items {
		hs[it.Host] = true
	}
	if len(hs) > 1 || len(items) > 1 && !sessIDRe().MatchString(id) {
		return histItem{}, fmt.Errorf("%q matches %d conversations; use the full id or --host", id, len(items))
	}
	return items[0], nil // same id stored in two project folders: newest wins
}

// histExitAlive is the exit code of `tade history resume` for a conversation that is already open.
const histExitAlive = 3

func resumeMessageAlive(it histItem) string {
	if it.InTade {
		return fmt.Sprintf("already in Tade: %s", it.LiveRef)
	}
	return fmt.Sprintf("this conversation is open in %s; use `tade protect %s` to move it into Tade", it.LiveRef, it.LiveRef)
}

// histResumeOpts are the optional switches of `tade history resume`.
type histResumeOpts struct {
	Force bool   // resume although the transcript was written to in the last minute
	Cwd   string // override the folder recorded in the transcript
	Name  string // the agent's name (Undo of `tade close`)
}

func runHistoryResume(cfg Config, id, hostFlag string, w, ew io.Writer) (int, error) {
	return runHistoryResumeOpts(cfg, id, hostFlag, histResumeOpts{}, w, ew)
}

// resumeMessageRecent is the two-writer warning for a transcript touched less than histRecentSec ago; "" when old enough.
func resumeMessageRecent(it histItem, now time.Time) string {
	age := int(now.Sub(time.UnixMilli(it.UpdatedAt)).Seconds())
	if age >= histRecentSec {
		return ""
	}
	if age < 0 {
		age = 0
	}
	return fmt.Sprintf("conversation %s was written %ds ago — it may still be open somewhere; use --force to resume anyway", shortSID(it.SessionID), age)
}

func runHistoryResumeOpts(cfg Config, id, hostFlag string, o histResumeOpts, w, ew io.Writer) (int, error) {
	it, err := findHistory(id, hostFlag)
	if err != nil {
		return 1, err
	}
	it.confirmAlive()
	if it.Alive {
		fmt.Fprintln(ew, "tade: "+resumeMessageAlive(it))
		return histExitAlive, nil
	}
	// one that tade closed and nobody has written to since needs no warning (AC-CLOSE)
	closed, was := loadHidden().closed(it.rawHost, it.SessionID)
	if !o.Force && !(was && it.UpdatedAt <= closed.At+2000) {
		if m := resumeMessageRecent(it, time.Now()); m != "" {
			fmt.Fprintln(ew, "tade: "+m)
			return histExitAlive, nil
		}
	}
	if o.Cwd != "" {
		it.Cwd = o.Cwd
	}
	if !filepath.IsAbs(it.Cwd) && !strings.HasPrefix(it.Cwd, "~") {
		return 1, fmt.Errorf("cannot tell which folder that conversation belongs to")
	}
	if err := preflight(it.rawHost, it.Cwd); err != nil {
		return 1, fmt.Errorf("%v; nothing started", err)
	}
	name, _, err := startResumed(cfg, it.rawHost, sessFile{SessionID: it.SessionID, Cwd: it.Cwd, Name: o.Name}, nil, false)
	if err != nil {
		return 1, fmt.Errorf("could not start the conversation: %v (by hand: claude --resume %s)", err, it.SessionID)
	}
	if was && closed.Tree != "" && isLocalHost(it.rawHost) { // its worktree stays the agent's own
		if p, ok := findAgent(name); ok && p.Dir == closed.Tree {
			setPaneOpt(p.ID, "tree", closed.Tree)
			setPaneOpt(p.ID, "project", closed.Project)
		}
	}
	fmt.Fprintln(w, name)
	return 0, nil
}

func cmdHistoryResume(cfg Config, f flags) int {
	if len(f.pos) != 2 {
		return die(fmt.Errorf("usage: tade history resume <session_id> [--host H] [--cwd DIR] [--force] [--name NAME]"))
	}
	code, err := runHistoryResumeOpts(cfg, f.pos[1], f.get("host"), histResumeOpts{Force: f.on("force"), Cwd: f.get("cwd"), Name: f.get("name")}, os.Stdout, os.Stderr)
	if err != nil {
		return die(err)
	}
	return code
}
