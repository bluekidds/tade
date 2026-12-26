package main

// AC-PROTECT: Claude Code sessions that do NOT run in tmux ("loose"): list them (`tade loose`),
// and move them into a tade-owned tmux session (`tade protect`). Detection reads the session files
// Claude Code itself writes (~/.claude/sessions/<pid>.json); nothing is installed in any project.

import (
	"encoding/json"
	"errors"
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
	"syscall"
	"time"
)

// sessFile is the part of ~/.claude/sessions/<pid>.json tade uses.
type sessFile struct {
	Pid             int    `json:"pid"`
	SessionID       string `json:"sessionId"`
	Cwd             string `json:"cwd"`
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	Entrypoint      string `json:"entrypoint"`
	Tmux            string `json:"tmux"`
	Status          string `json:"status"`
	WaitingFor      string `json:"waitingFor"` // with status "waiting", e.g. "permission prompt" (AC-RCCHAT)
	NameSource      string `json:"nameSource"` // "derived" = a made-up name (AC-RCCHAT)
	UpdatedAt       int64  `json:"updatedAt"`
	BridgeSessionID string `json:"bridgeSessionId"` // set for conversations reachable from claude.ai (AC-RC)
	ProcStart       string `json:"procStart"`       // process start time, e.g. "Sun Dec 20 09:47:39 2026" (UTC)
}

type sessEntry struct {
	sf    sessFile
	alive bool
}

// looseRow is one loose session (JSON shape of `tade loose --json`).
type looseRow struct {
	Ref        string `json:"ref"`
	Host       string `json:"host"`
	Pid        int    `json:"pid"`
	SessionID  string `json:"session_id"`
	Cwd        string `json:"cwd"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Entrypoint string `json:"entrypoint"`
	Alive      bool   `json:"alive"`
	UpdatedAt  int64  `json:"updated_at"`
	Risk       string `json:"risk"`
	Self       bool   `json:"self,omitempty"`
	Project    *bool  `json:"project,omitempty"` // as in `tade rc`; unset = not known (AC-ELSEWHERE)
	rawHost    string // ssh destination ("" = this Mac)
	// AC-ELSEWHERE
	waitingFor, bridge, projectID, thread string
	userNamed, canView                    bool
	// AC-MOVED
	title    string
	autoName bool
}

const endedWindow = 24 * time.Hour

var (
	sessFileRe = lazyRe(`^[0-9]+\.json$`)
	sessIDRe   = lazyRe(`^[0-9a-fA-F-]{36}$`)
)

func sessionsDir() string {
	if d := os.Getenv("TADE_CLAUDE_SESSIONS"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude", "sessions")
}

// projectsDir is where Claude keeps transcripts (<encoded-cwd>/<sessionId>.jsonl).
func projectsDir() string {
	if d := os.Getenv("TADE_CLAUDE_PROJECTS"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude", "projects")
}

// hasTranscriptOn reports whether Claude has written a transcript for sid on host. Claude writes it only after
// the first message, so a brand-new session has none and `claude --resume <sid>` would fail.
func hasTranscriptOn(host, sid string) (bool, error) {
	if !sessIDRe().MatchString(sid) {
		return false, fmt.Errorf("bad session id")
	}
	if isLocalHost(host) {
		m, err := filepath.Glob(filepath.Join(projectsDir(), "*", sid+".jsonl"))
		return len(m) > 0, err
	}
	out, err := protRunOn(host, `d="${TADE_CLAUDE_PROJECTS:-$HOME/.claude/projects}"; for f in "$d"/*/`+sid+`.jsonl; do [ -f "$f" ] && { echo has; exit 0; }; done; echo none`)
	if err != nil {
		return false, err
	}
	for _, l := range strings.Split(out, "\n") {
		switch strings.TrimSpace(l) {
		case "has":
			return true, nil
		case "none":
			return false, nil
		}
	}
	return false, fmt.Errorf("unexpected reply from host")
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// readLocalSessions reads every <pid>.json in the local sessions dir (no subprocess).
func readLocalSessions() []sessEntry {
	ents, err := os.ReadDir(sessionsDir())
	if err != nil {
		return nil
	}
	var out []sessEntry
	for _, e := range ents {
		if e.IsDir() || !sessFileRe().MatchString(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(sessionsDir(), e.Name()))
		if err != nil {
			continue
		}
		var sf sessFile
		if json.Unmarshal(b, &sf) != nil || sf.Pid <= 0 {
			continue
		}
		out = append(out, sessEntry{sf, pidAlive(sf.Pid)})
	}
	return out
}

// remoteLooseScript prints every session file on one line, prefixed alive| or dead| (kill -0).
// Dead files older than two days are skipped on the host to keep the output small.
const remoteLooseScript = `d="${TADE_CLAUDE_SESSIONS:-$HOME/.claude/sessions}"; [ -d "$d" ] || exit 0; ` +
	`recent=$(find "$d" -maxdepth 1 -name '*.json' -mtime -2 2>/dev/null); ` +
	`for f in "$d"/*.json; do [ -f "$f" ] || continue; p=${f##*/}; p=${p%.json}; case "$p" in ''|*[!0-9]*) continue;; esac; ` +
	`if kill -0 "$p" 2>/dev/null; then s=alive; else case "$recent" in *"$f"*) s=dead;; *) continue;; esac; fi; ` +
	`printf '%s|' "$s"; tr -d '\n' < "$f"; echo; done; true`

// remoteSessionScript is the same output for one pid (exit 6 when the file is gone).
func remoteSessionScript(pid int) string {
	p := strconv.Itoa(pid)
	return `f="${TADE_CLAUDE_SESSIONS:-$HOME/.claude/sessions}/` + p + `.json"; [ -f "$f" ] || { echo "tade: no session file for pid ` + p + `" >&2; exit 6; }; ` +
		`if kill -0 ` + p + ` 2>/dev/null; then printf 'alive|'; else printf 'dead|'; fi; tr -d '\n' < "$f"; echo`
}

// parseLooseOutput parses `alive|{json}` / `dead|{json}` lines; anything else (ssh banners) is ignored.
func parseLooseOutput(out string) []sessEntry {
	var es []sessEntry
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		var alive bool
		switch {
		case strings.HasPrefix(l, "alive|"):
			alive = true
		case strings.HasPrefix(l, "dead|"):
		default:
			continue
		}
		var sf sessFile
		if json.Unmarshal([]byte(l[strings.IndexByte(l, '|')+1:]), &sf) != nil || sf.Pid <= 0 {
			continue
		}
		es = append(es, sessEntry{sf, alive})
	}
	return es
}

func isInteractive(sf sessFile) bool { return sf.Kind == "interactive" }

// looseRisk maps a loose session to what kills it.
func looseRisk(host string, e sessEntry) string {
	switch {
	case !e.alive:
		return "ended"
	case e.sf.Entrypoint == "claude-desktop":
		return "desktop"
	case !isLocalHost(host):
		return "ssh"
	}
	return "window"
}

func sessName(sf sessFile) string {
	if sf.Name != "" {
		return sf.Name
	}
	if b := filepath.Base(strings.TrimRight(sf.Cwd, "/")); b != "" && b != "." && b != "/" {
		return b
	}
	return "claude"
}

func shortSID(sid string) string {
	if len(sid) > 8 {
		return sid[:8]
	}
	return sid
}

// buildLoose applies the AC-PROTECT filter: interactive, no tmux, not sdk-cli; ended rows only within 24 h and
// only when no live process runs the same conversation (a protected session leaves a stale file behind).
func buildLoose(host string, es []sessEntry, now time.Time, self map[int]bool) []looseRow {
	liveSID := map[string]bool{}
	for _, e := range es {
		if e.alive && sessIDRe().MatchString(e.sf.SessionID) {
			liveSID[e.sf.SessionID] = true
		}
	}
	newestEnded := map[string]int64{}
	for _, e := range es {
		if !e.alive && e.sf.UpdatedAt > newestEnded[e.sf.SessionID] {
			newestEnded[e.sf.SessionID] = e.sf.UpdatedAt
		}
	}
	rows := []looseRow{}
	for _, e := range es {
		sf := e.sf
		if !isInteractive(sf) || sf.Tmux != "" || sf.Entrypoint == "sdk-cli" || !sessIDRe().MatchString(sf.SessionID) {
			continue
		}
		if !e.alive {
			if now.Sub(time.UnixMilli(sf.UpdatedAt)) > endedWindow || liveSID[sf.SessionID] || newestEnded[sf.SessionID] != sf.UpdatedAt {
				continue
			}
		}
		lbl := hostLabel(host)
		rows = append(rows, looseRow{
			Ref: lbl + "/" + shortSID(sf.SessionID), Host: lbl, Pid: sf.Pid, SessionID: sf.SessionID, Cwd: sf.Cwd,
			Name: sessName(sf), Status: sf.Status, Entrypoint: sf.Entrypoint, Alive: e.alive, UpdatedAt: sf.UpdatedAt,
			Risk: looseRisk(host, e), Self: isLocalHost(host) && e.alive && self[sf.Pid], rawHost: host,
			userNamed: sf.Name != "" && sf.NameSource == "user",
		})
		r := &rows[len(rows)-1]
		if isBridgeID(sf.BridgeSessionID) {
			r.bridge = sf.BridgeSessionID
		}
		if sf.Status == "waiting" {
			r.waitingFor = stripControl(sf.WaitingFor)
		}
	}
	sortLoose(rows)
	return rows
}

func sortLoose(rows []looseRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Alive != rows[j].Alive {
			return rows[i].Alive
		}
		if rows[i].UpdatedAt != rows[j].UpdatedAt {
			return rows[i].UpdatedAt > rows[j].UpdatedAt
		}
		return rows[i].Ref < rows[j].Ref
	})
}

// localAncestors is the set of pids from this process up to init (one `ps`).
func localAncestors() map[int]bool {
	out := map[int]bool{os.Getpid(): true}
	b, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		return out
	}
	parent := map[int]int{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 {
			p, e1 := strconv.Atoi(f[0])
			pp, e2 := strconv.Atoi(f[1])
			if e1 == nil && e2 == nil {
				parent[p] = pp
			}
		}
	}
	for p := os.Getpid(); p > 1 && !out[parent[p]]; p = parent[p] {
		if parent[p] == 0 {
			break
		}
		out[parent[p]] = true
	}
	return out
}

// selfAncestorsForList is cheap: only a process started under Claude Code can have a claude ancestor.
func selfAncestorsForList() map[int]bool {
	if os.Getenv("CLAUDECODE") == "" && os.Getenv("CLAUDE_CODE_ENTRYPOINT") == "" {
		return nil
	}
	return localAncestors()
}

// listLooseHost lists loose sessions of one host ("" = this Mac).
func listLooseHost(host string) ([]looseRow, error) {
	if isLocalHost(host) {
		es := readLocalSessions()
		var self map[int]bool
		if len(es) > 0 {
			self = selfAncestorsForList()
		}
		rows := buildLoose("", es, time.Now(), self)
		for i := range rows {
			rows[i].applyMarks(loadMarks(rows[i].SessionID))
		}
		return rows, nil
	}
	out, err := runOn(host, remoteLooseScript+"; "+remoteStateScript)
	if err != nil {
		return nil, err
	}
	rows := buildLoose(host, parseLooseOutput(out), time.Now(), nil)
	marks := parseRemoteMarks(out)
	for i := range rows {
		rows[i].applyMarks(marks[rows[i].SessionID])
	}
	return rows, nil
}

// applyMarks sets `project`, and whether there is a conversation to show.
func (r *looseRow) applyMarks(marks string) {
	r.Project = sessionProject(marks, r.Entrypoint == "claude-desktop")
	r.canView = marks != "" && marks != "-"
}

// ---- watch / sidebar feed --------------------------------------------------------------------------

const (
	looseEvery = 15 * time.Second
	looseKeep  = 60 * time.Second
)

type hostRows struct {
	rows []looseRow
	at   time.Time
}

// looseFeed caches loose and remote (AC-RC) rows per host; refresh runs off the poll loop.
type looseFeed struct {
	mu    sync.Mutex
	hosts map[string]hostRows
	// remote rows of the same read, per host (same lifetime as hosts)
	remote map[string][]remoteRow
	facts  map[string]factEnt // this Mac's transcript starts, by session id
	// screen titles by host and bridge id, kept while the session is listed
	titles map[string]map[string]string
	// transcript titles by session id ("" = read in full, none found); this Mac only
	firsts map[string]string
	// what the titles of this Mac's transcripts were read from, by session id (AC-MOVED)
	headsMu sync.Mutex
	heads   map[string]titleEnt
}

func (lf *looseFeed) fetch(host string, now time.Time) error {
	sc, err := scanSessions(host)
	if err != nil {
		return err // keep the last good rows until looseKeep expires
	}
	reviveClosed(host, sc.es)
	remote := buildRemote(host, sc.es)
	applyState(remote, sc.marks)
	markCopies(host, sc.es, remote)
	rows := sc.loose
	for i := range rows {
		r := &rows[i]
		m := sc.marks[r.SessionID]
		r.applyMarks(m)
		// `busy` can stay in the file after the turn has ended (AC-RCTERM "State words")
		switch ended, open := reduceState(m); {
		case r.Status != "busy" && r.Status != "idle" && r.Status != "shell":
		case ended && open:
			r.Status, r.waitingFor = "waiting", yourAnswer
		case ended && r.Status == "busy":
			r.Status = "shell"
		}
	}
	lf.mu.Lock()
	defer lf.mu.Unlock()
	if lf.hosts == nil {
		lf.hosts = map[string]hostRows{}
	}
	if lf.remote == nil {
		lf.remote, lf.titles, lf.firsts = map[string][]remoteRow{}, map[string]map[string]string{}, map[string]string{}
		lf.facts = map[string]factEnt{}
	}
	lf.name(host, remote, sc.screen)
	lf.nameProjects(host, remote, rows, sc.meta)
	lf.mu.Unlock()
	lf.describe(host, sc, remote, rows) // after the names are final; reading transcripts blocks nobody
	lf.mu.Lock()
	lf.hosts[host], lf.remote[host] = hostRows{rows, now}, remote
	return nil
}

// name applies the titles: screen, then the file's own name, then the transcript (this Mac), else the
// derived or folder name already set. lf.mu is held.
func (lf *looseFeed) name(host string, remote []remoteRow, screen map[string]string) {
	kept := map[string]string{}
	firsts := map[string]string{}
	for i := range remote {
		r := &remote[i]
		t := screen[r.BridgeID]
		if t == "" {
			t = lf.titles[host][r.BridgeID]
		}
		if t != "" {
			kept[r.BridgeID], r.Name = t, t
		}
		if !isLocalHost(host) {
			continue
		}
		first, known := lf.firsts[r.SessionID]
		if !known && t == "" && !r.named {
			first, known = transcriptTitle(r.SessionID)
		}
		if known {
			firsts[r.SessionID] = first
		}
		if t == "" && !r.named && first != "" {
			r.Name = first
		}
	}
	lf.titles[host] = kept
	if isLocalHost(host) {
		lf.firsts = firsts
	}
}

// nameProjects gives a project's sessions their title, project and thread (AC-ELSEWHERE). A title from a
// server's screen or a name the person gave stays. lf.mu is held.
func (lf *looseFeed) nameProjects(host string, remote []remoteRow, loose []looseRow, meta map[string]projFacts) {
	facts := func(sid string) projFacts {
		if isLocalHost(host) {
			return localFacts(lf.facts, sid)
		}
		return meta[sid]
	}
	for i := range remote {
		r := &remote[i]
		r.canView = isLocalHost(host) && transcriptPath(r.SessionID) != "" || !isLocalHost(host) && r.Project != nil
		if r.Project == nil || !*r.Project {
			continue
		}
		f := facts(r.SessionID)
		if !f.project {
			continue
		}
		r.projectID, r.thread = f.projectID, f.thread
		if lf.titles[host][r.BridgeID] == "" && !r.userNamed {
			r.Name = f.title(r.Cwd)
		}
	}
	for i := range loose {
		l := &loose[i]
		if l.Project == nil || !*l.Project {
			continue
		}
		if f := facts(l.SessionID); f.project {
			l.projectID, l.thread = f.projectID, f.thread
			if !l.userNamed {
				l.Name = f.title(l.Cwd)
			}
		}
	}
}

func (lf *looseFeed) refresh(now time.Time) {
	hs := append([]string{""}, loadHosts()...)
	var wg sync.WaitGroup
	for _, h := range hs {
		wg.Add(1)
		go func(h string) { defer wg.Done(); _ = lf.fetch(h, now) }(h)
	}
	wg.Wait()
	lf.prune(hs, now)
}

// prune drops hosts that were removed and rows of hosts that failed for longer than looseKeep.
func (lf *looseFeed) prune(hs []string, now time.Time) {
	lf.mu.Lock()
	defer lf.mu.Unlock()
	for h, hr := range lf.hosts {
		if now.Sub(hr.at) > looseKeep || (h != "" && !contains(hs, h)) {
			delete(lf.hosts, h)
			delete(lf.remote, h)
			delete(lf.titles, h)
		}
	}
}

// loop refreshes forever; notify (may be nil) runs after each refresh.
func (lf *looseFeed) loop(notify func()) {
	for {
		lf.refresh(time.Now())
		syncSessionIDs()
		if notify != nil {
			notify()
		}
		time.Sleep(looseEvery)
	}
}

func (lf *looseFeed) snapshot() []looseRow {
	lf.mu.Lock()
	defer lf.mu.Unlock()
	out := []looseRow{}
	for _, hr := range lf.hosts {
		out = append(out, hr.rows...)
	}
	sortLoose(out)
	return out
}

func (lf *looseFeed) remoteSnapshot() []remoteRow {
	lf.mu.Lock()
	defer lf.mu.Unlock()
	out := []remoteRow{}
	for _, rows := range lf.remote {
		out = append(out, rows...)
	}
	sortRemote(out)
	return out
}

// ---- tade loose ------------------------------------------------------------------------------------

func looseReason(r looseRow) string {
	switch r.Risk {
	case "ssh":
		return "ssh drop kills it"
	case "window":
		return "window close kills it"
	case "desktop":
		return "desktop app"
	}
	return "ended · resume"
}

func listLooseAll(hostFlag string) []looseRow {
	hs := []string{""}
	if hostFlag != "" {
		if !isLocalHost(hostFlag) {
			hs = []string{hostFlag}
		}
	} else {
		hs = append(hs, loadHosts()...)
	}
	return listLooseHosts(hs)
}

func listLooseHosts(hs []string) []looseRow {
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := []looseRow{}
	for _, h := range hs {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			if rows, err := listLooseHost(h); err == nil {
				mu.Lock()
				out = append(out, rows...)
				mu.Unlock()
			} else {
				fmt.Fprintf(os.Stderr, "tade: %s: %v\n", hostLabel(h), err)
			}
		}(h)
	}
	wg.Wait()
	sortLoose(out)
	return out
}

func cmdLoose(f flags) int {
	rows := listLooseAll(f.get("host"))
	if f.on("json") {
		b, _ := json.Marshal(rows)
		fmt.Println(string(b))
		return 0
	}
	if len(rows) == 0 {
		fmt.Println("(no Claude sessions outside tmux)")
		return 0
	}
	var tbl [][]string
	for _, r := range rows {
		self := ""
		if r.Self {
			self = " (this one)"
		}
		tbl = append(tbl, []string{r.Ref, r.Name + self, r.Host, strconv.Itoa(r.Pid), r.Status, looseReason(r), r.Cwd})
	}
	printTable(os.Stdout, "", []string{"REF", "NAME", "HOST", "PID", "STATE", "RISK", "DIR"}, tbl, []int{20, 28, 14, 8, 8, 24, 50})
	return 0
}

// ---- tade protect ----------------------------------------------------------------------------------

var (
	flagValRe = lazyRe(`^[A-Za-z0-9._:\[\]-]{1,64}$`)
	rcNameRe  = lazyRe(`^[A-Za-z0-9._-]{1,64}$`)
	versionRe = lazyRe(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

func okFlagVal(re *regexp.Regexp, v string) bool {
	return re.MatchString(v) && !strings.HasPrefix(v, "-")
}

// keepFlags carries over only `--model V`, `--effort V` and `--remote-control [NAME]` (also --flag=value).
// Scanning stops at the first positional token or `--` (the prompt starts there). Permission flags
// (--dangerously-skip-permissions, --permission-mode, --add-dir) are never carried over: the resumed
// session starts in that machine's default permission mode. The command line comes from `ps`, so it is split on whitespace.
func keepFlags(cmdline string) []string {
	tok := strings.Fields(cmdline)
	_, k := splitProgram(tok)
	var out []string
	for i := k; i < len(tok); i++ {
		t := tok[i]
		if t == "--" || !strings.HasPrefix(t, "-") {
			break
		}
		name, val, hasEq := t, "", false
		if eq := strings.IndexByte(t, '='); eq > 0 {
			name, val, hasEq = t[:eq], t[eq+1:], true
		}
		switch name {
		case "--model", "--effort":
			if hasEq {
				if okFlagVal(flagValRe(), val) {
					out = append(out, t)
				}
			} else if i+1 < len(tok) && okFlagVal(flagValRe(), tok[i+1]) {
				out = append(out, t, tok[i+1])
				i++
			}
		case "--remote-control":
			if hasEq {
				if okFlagVal(rcNameRe(), val) {
					out = append(out, t)
				} else {
					out = append(out, name)
				}
			} else if i+1 < len(tok) && okFlagVal(rcNameRe(), tok[i+1]) {
				out = append(out, t, tok[i+1])
				i++
			} else {
				out = append(out, t)
			}
		}
	}
	return out
}

// argv0OK says whether argv0 (+ the next token) is a Claude Code process.
func argv0OK(argv0, next string) (ok bool, tokens int) {
	base := filepath.Base(argv0)
	switch {
	case base == "claude" || base == "claude.exe":
		return true, 1
	case isNativeInstall(argv0):
		return true, 1
	case filepath.Base(filepath.Dir(argv0)) == "ccd-cli":
		return true, 1
	case (base == "node" || base == "bun") && strings.Contains(next, "claude"):
		return true, 2
	}
	return false, 0
}

// isNativeInstall: …/claude/versions/<version>, where the program file is named after its version.
func isNativeInstall(argv0 string) bool {
	dir := filepath.Dir(argv0)
	return versionRe().MatchString(filepath.Base(argv0)) && filepath.Base(dir) == "versions" && filepath.Base(filepath.Dir(dir)) == "claude"
}

// splitProgram finds how many leading tokens of a `ps` command line are the program (argv0, plus the
// script for node/bun). An absolute argv0 may contain spaces ("Application Support"), so prefixes are tried.
// Returns (true, n) when it is Claude Code, else (false, 1).
func splitProgram(tok []string) (bool, int) {
	for k := 1; k <= len(tok) && k <= 8; k++ {
		a0 := strings.Join(tok[:k], " ")
		if k > 1 && (!strings.HasPrefix(a0, "/") || strings.HasPrefix(tok[k-1], "-") || strings.HasPrefix(tok[k-1], "/")) {
			break
		}
		next := ""
		if k < len(tok) {
			next = tok[k]
		}
		if ok, n := argv0OK(a0, next); ok {
			return true, k - 1 + n
		}
	}
	return false, 1
}

// isClaudeCmdline: argv0 basename is claude/claude.exe, or it is a native install, or its parent dir is ccd-cli
// (Claude desktop remote), or it is node/bun running a claude script.
func isClaudeCmdline(cmdline string) bool {
	ok, _ := splitProgram(strings.Fields(cmdline))
	return ok
}

func normWS(s string) string { return strings.Join(strings.Fields(s), " ") }

// procStartMatches compares the session file's procStart with `ps -o lstart=` (whitespace-normalised).
func procStartMatches(want, got string) bool { return normWS(want) == normWS(got) && normWS(got) != "" }

// procInfo is what `ps` says about one pid. gone: no such process.
type procInfo struct {
	gone            bool
	lstart, cmdline string
}

// protRunOn runs a script on a remote host (replaced in tests).
var protRunOn = runOn

// parseProcInfo parses the remote probe output (see remoteProcScript).
func parseProcInfo(out string) (procInfo, error) {
	var pi procInfo
	var psok, gone bool
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "psok":
			psok = true
		case l == "gone":
			gone = true
		case strings.HasPrefix(l, "L|"):
			pi.lstart = normWS(l[2:])
		case strings.HasPrefix(l, "C|"):
			pi.cmdline = strings.TrimSpace(l[2:])
		}
	}
	if !psok {
		return procInfo{}, fmt.Errorf("unexpected reply from host (no ps?)")
	}
	pi.gone = gone || pi.cmdline == ""
	return pi, nil
}

func remoteProcScript(pid int) string {
	p := strconv.Itoa(pid)
	return `command -v ps >/dev/null 2>&1 || exit 0; echo psok; if ps -p ` + p + ` >/dev/null 2>&1; then ` +
		`case "$(ps -o stat= -p ` + p + ` 2>/dev/null)" in Z*) echo gone; exit 0;; esac; ` + // ended: see isZombie
		`printf 'L|'; LC_ALL=C TZ=UTC ps -o lstart= -p ` + p + `; printf 'C|'; ps -o command= -p ` + p + `; else echo gone; fi; true`
}

// procInfoOn reads start time and command line of pid. A transport error is an error, never "gone".
func procInfoOn(host string, pid int) (procInfo, error) {
	if !isLocalHost(host) {
		out, err := protRunOn(host, remoteProcScript(pid))
		if err != nil {
			return procInfo{}, err
		}
		return parseProcInfo(out)
	}
	ps := func(field string) (string, error) {
		c := exec.Command("ps", "-o", field+"=", "-p", strconv.Itoa(pid))
		c.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
		b, err := c.Output()
		var ee *exec.ExitError
		if err != nil && !(errors.As(err, &ee) && len(strings.TrimSpace(string(b))) == 0) {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	cmd, err := ps("command")
	if err != nil {
		return procInfo{}, err
	}
	if cmd == "" || isZombie(pid) {
		return procInfo{gone: true}, nil
	}
	ls, err := ps("lstart")
	if err != nil {
		return procInfo{}, err
	}
	return procInfo{lstart: normWS(ls), cmdline: cmd}, nil
}

// verifyOriginal checks that pid is still the process the session file describes, before anything is stopped.
// alive=false means it exited in the meantime.
func verifyOriginal(host string, sf sessFile) (alive bool, kept []string, err error) {
	pi, err := procInfoOn(host, sf.Pid)
	if err != nil {
		return false, nil, fmt.Errorf("could not reach %s: %v; nothing changed", hostLabel(host), err)
	}
	if pi.gone {
		return false, nil, nil
	}
	if sf.ProcStart != "" && !procStartMatches(sf.ProcStart, pi.lstart) {
		return false, nil, fmt.Errorf("pid %d is a different process now; nothing changed", sf.Pid)
	}
	if !isClaudeCmdline(pi.cmdline) {
		return false, nil, fmt.Errorf("pid %d is not a claude process (%s); nothing changed", sf.Pid, truncRunes(pi.cmdline, 60))
	}
	return true, keepFlags(pi.cmdline), nil
}

// resumeArgv is `claude --resume <id> <kept flags>` (unquoted; quote at the shell boundary).
func resumeArgv(sid string, kept []string) []string {
	return append([]string{"claude", "--resume", sid}, kept...)
}

func shellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

func otherConversation(sf sessFile, wantSID string) error {
	return fmt.Errorf("pid %d now belongs to another conversation (%s, expected %s); nothing changed", sf.Pid, shortSID(sf.SessionID), shortSID(wantSID))
}

// checkProtectable re-validates a freshly read session file (steps 1–2 of the spec).
func checkProtectable(sf sessFile, wantSID string, ancestors map[int]bool) error {
	switch {
	case wantSID != "" && sf.SessionID != wantSID:
		return otherConversation(sf, wantSID)
	case sf.Tmux != "":
		return fmt.Errorf("pid %d already runs in tmux (%s); nothing to protect", sf.Pid, sf.Tmux)
	case !isInteractive(sf):
		return fmt.Errorf("pid %d is not an interactive session (kind %q)", sf.Pid, sf.Kind)
	case sf.Entrypoint == "sdk-cli":
		return fmt.Errorf("pid %d is a remote-control child (sdk-cli); its parent manages it", sf.Pid)
	case !sessIDRe().MatchString(sf.SessionID):
		return fmt.Errorf("pid %d has no valid session id", sf.Pid)
	case ancestors[sf.Pid]:
		return fmt.Errorf("cannot protect the session that runs this command")
	}
	return nil
}

func readSessionOn(host string, pid int) (sessEntry, error) {
	if isLocalHost(host) {
		b, err := os.ReadFile(filepath.Join(sessionsDir(), strconv.Itoa(pid)+".json"))
		if err != nil {
			return sessEntry{}, fmt.Errorf("no session file for pid %d", pid)
		}
		var sf sessFile
		if json.Unmarshal(b, &sf) != nil {
			return sessEntry{}, fmt.Errorf("unreadable session file for pid %d", pid)
		}
		if sf.Pid != pid {
			return sessEntry{}, fmt.Errorf("session file for pid %d names pid %d", pid, sf.Pid)
		}
		return sessEntry{sf, pidAlive(pid)}, nil
	}
	out, err := runOnErr(host, remoteSessionScript(pid))
	if err != nil {
		return sessEntry{}, err
	}
	es := parseLooseOutput(out)
	if len(es) != 1 || es[0].sf.Pid != pid {
		return sessEntry{}, fmt.Errorf("no session file for pid %d on %s", pid, hostLabel(host))
	}
	return es[0], nil
}

// isZombie: the process has ended and only waits for its parent to collect it, so it holds no files and writes
// nothing, though kill -0 still succeeds. When ps can not tell, it is not one.
func isZombie(pid int) bool {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

// aliveOn: (alive, nil), (false, nil) only when the pid is explicitly gone, else an error.
// EPERM counts as alive.
func aliveOn(host string, pid int) (bool, error) {
	if isLocalHost(host) {
		err := syscall.Kill(pid, 0)
		switch err {
		case nil, syscall.EPERM:
			if isZombie(pid) {
				return false, nil
			}
			return syscall.Kill(pid, 0) != syscall.ESRCH, nil // it may have been collected before ps looked
		case syscall.ESRCH:
			return false, nil
		}
		return false, err
	}
	p := strconv.Itoa(pid)
	out, err := protRunOn(host, "if kill -0 "+p+" 2>/dev/null || ps -p "+p+" >/dev/null 2>&1; then "+
		`case "$(ps -o stat= -p `+p+` 2>/dev/null)" in Z*) echo gone;; `+
		`"") if kill -0 `+p+` 2>/dev/null || ps -p `+p+` >/dev/null 2>&1; then echo alive; else echo gone; fi;; `+ // collected meanwhile?
		`*) echo alive;; esac; else echo gone; fi`)
	if err != nil {
		return false, err
	}
	for _, l := range strings.Split(out, "\n") {
		switch strings.TrimSpace(l) {
		case "alive":
			return true, nil
		case "gone":
			return false, nil
		}
	}
	return false, fmt.Errorf("unexpected reply from host")
}

// waitGone polls until pid is explicitly gone. Errors are not "gone": keep polling until the deadline.
func waitGone(host string, pid int) error {
	deadline := time.Now().Add(protWait)
	for {
		if alive, err := aliveOn(host, pid); err == nil && !alive {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pid %d still running or unreachable; nothing started", pid)
		}
		time.Sleep(protPoll)
	}
}

func termOn(host string, pid int) error {
	if isLocalHost(host) {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && err != syscall.ESRCH {
			return err
		}
		return nil
	}
	_, err := runOnErr(host, "kill -TERM "+strconv.Itoa(pid))
	return err
}

// protWait / protPoll: how long protect waits for SIGTERM to work. Never SIGKILL.
var (
	protWait = 10 * time.Second
	protPoll = 250 * time.Millisecond
)

// preflight checks everything the restart needs BEFORE the original is stopped.
func preflight(host, dir string) error {
	if isLocalHost(host) {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return fmt.Errorf("no such directory: %s", dir)
		}
		if _, err := exec.LookPath("claude"); err != nil {
			return fmt.Errorf("claude not found on PATH")
		}
		return nil
	}
	_, err := runOnErr(host, `d=`+shellQuote(dir)+`; `+remoteExpandDir+
		`[ -d "$d" ] || { echo "tade: no such directory on host: $d" >&2; exit 3; }; `+
		`command -v claude >/dev/null 2>&1 || { echo "tade: claude not found on host" >&2; exit 5; }`)
	return err
}

// stopOriginal is the step shared by protect and takeover: check that the process is still the one the session file
// describes and that the restart can work, then SIGTERM it and wait until it is gone. It returns the flags to keep.
// alive=false skips the stopping (the session had already ended).
func stopOriginal(host string, sf sessFile, alive bool) (kept []string, err error) {
	if alive {
		if alive, kept, err = verifyOriginal(host, sf); err != nil {
			return nil, err
		}
	}
	if err := preflight(host, sf.Cwd); err != nil {
		return nil, fmt.Errorf("%v; nothing changed", err)
	}
	if alive {
		if err := termOn(host, sf.Pid); err != nil {
			return nil, fmt.Errorf("could not stop pid %d: %v; nothing started", sf.Pid, err)
		}
		if err := waitGone(host, sf.Pid); err != nil {
			return nil, err
		}
	}
	return kept, nil
}

// startResumed starts `claude --resume …` as a normal tade-owned agent. Returns agent name and pane id.
// A conversation that Tade started with --remote-control keeps it (AC-ONEROW).
// moved=true (it has a Claude app entry, AC-MOVED): it starts with a Remote Control name of its own.
// With fresh=true (the conversation has no transcript yet) it starts a new `claude <kept flags>` instead.
func startResumed(cfg Config, host string, sf sessFile, kept []string, fresh bool, moved ...bool) (string, string, error) {
	if name, ok := phoneRecord(sf.SessionID); ok && !fresh && !hasRemoteControl(kept) {
		kept = append(kept[:len(kept):len(kept)], "--remote-control", name)
	}
	named := len(moved) > 0 && moved[0] && !fresh
	// command is the command line in the session called name, and the Remote Control name it is recorded under
	command := func(name string) ([]string, string) {
		if fresh {
			return append([]string{"claude"}, kept...), name
		}
		if !named {
			return resumeArgv(sf.SessionID, kept), name
		}
		n := movedName(name)
		if name == movedMark {
			n = movedMark
		}
		n = phoneName(sf.SessionID, n)
		return resumeArgv(sf.SessionID, withPhoneName(kept, n)), n
	}
	phone := named || hasRemoteControl(kept)
	base := cleanName(sf.Name)
	if base == "" {
		base = defaultSessionName("claude", sf.Cwd)
	}
	if isLocalHost(host) {
		if err := ensureServer(cfg, cwd()); err != nil {
			return "", "", err
		}
		o := SpawnOpts{Kind: "claude", Dir: sf.Cwd, Project: gitRoot(sf.Cwd), Mode: "interactive"}
		if !fresh {
			o.Sid = sf.SessionID
		}
		// the finished agent of this conversation is taken over: one row, same name (AC-ONEROW)
		if p, ok := finishedAgent(o.Sid); ok {
			o.Name, o.Pane, o.Role = p.Name, p.ID, p.Role
			if p.Dir == o.Dir {
				o.Project = p.Project
			}
		} else {
			o.Name = uniqueName(base)
		}
		name := o.Name
		argv, rc := command(name)
		o.Argv = argv
		id, err := spawn(o)
		if err != nil {
			return "", "", err
		}
		forgetClosed("", sf.SessionID)
		if !fresh && phone {
			recordPhone(sf.SessionID, rc)
		}
		autosaveSession()
		return name, id, nil
	}
	sid := ""
	if !fresh {
		sid = sf.SessionID
	}
	session, id := "", ""
	if sid != "" {
		argv, _ := command(movedMark)
		out, err := runOnErr(host, remoteReuseScript(sf.Cwd, sid, shellJoin(argv)))
		if err != nil {
			return "", "", err
		}
		session, id = parseReused(out)
	}
	if session == "" {
		out, _ := runOn(host, remoteSessionsScript)
		session = uniqueIn(base, strings.Split(out, "\n"))
		argv, _ := command(session)
		var err error
		if id, err = runOnErr(host, remoteNewScript(sf.Cwd, session, shellJoin(argv), sid)); err != nil {
			return "", "", err
		}
	}
	forgetClosed(host, sf.SessionID)
	rememberDir(host, sf.Cwd)
	if !fresh && phone {
		_, rc := command(session)
		recordPhone(sf.SessionID, rc)
	}
	return hostLabel(host) + "/" + session, strings.TrimSpace(id), nil
}

// findLoose resolves a ref (`host/abcd1234`), a session-id prefix or a pid to a loose row.
// A bare pid is looked up on hostFlag (local when empty) straight from its session file.
func findLoose(target, hostFlag string) (host string, pid int, wantSID string, err error) {
	if hostFlag == "local" {
		hostFlag = ""
	}
	if n, e := strconv.Atoi(target); e == nil {
		return hostFlag, n, "", nil
	}
	var match []looseRow
	var rows []looseRow
	if i := strings.IndexByte(target, '/'); i > 0 && hostFlag == "" { // "<host>/<id>": only that host is asked
		hs := []string{}
		for _, h := range append([]string{""}, loadHosts()...) {
			if hostLabel(h) == target[:i] {
				hs = append(hs, h)
			}
		}
		rows = listLooseHosts(hs)
	} else {
		rows = listLooseAll(hostFlag)
	}
	for _, r := range rows {
		if r.Ref == target || (!strings.Contains(target, "/") && len(target) >= 4 && strings.HasPrefix(r.SessionID, target)) {
			match = append(match, r)
		}
	}
	switch len(match) {
	case 0:
		return "", 0, "", fmt.Errorf("no loose session %q (see `tade loose`)", target)
	case 1:
		return match[0].rawHost, match[0].Pid, match[0].SessionID, nil
	}
	return "", 0, "", fmt.Errorf("%q is ambiguous (%d matches); use the pid", target, len(match))
}

type protectResult struct {
	Code    int // 0 ok, 1 error, 2 confirmation needed
	Name    string
	PaneID  string
	Message string
}

// runProtect is `tade protect`. Confirmation / progress text goes to w.
func runProtect(cfg Config, target, hostFlag string, yes bool, w io.Writer) (res protectResult, err error) {
	host, pid, wantSID, err := findLoose(target, hostFlag)
	if err != nil {
		return protectResult{Code: 1}, err
	}
	e, err := readSessionOn(host, pid)
	if err != nil {
		return protectResult{Code: 1}, err
	}
	var anc map[int]bool
	if isLocalHost(host) {
		anc = localAncestors()
	}
	if err := checkProtectable(e.sf, wantSID, anc); err != nil {
		return protectResult{Code: 1}, err
	}
	sf := e.sf
	if sf.Entrypoint == "claude-desktop" {
		if rows, err := listLooseHost(host); err == nil {
			for _, r := range rows {
				if r.SessionID == sf.SessionID && r.Project != nil && *r.Project {
					return protectResult{Code: 1}, fmt.Errorf("a Claude project runs this one; nothing changed (`tade takeover %s --project` does it anyway)", r.Ref)
				}
			}
		}
	}
	hasTr, err := hasTranscriptOn(host, sf.SessionID)
	if err != nil {
		return protectResult{Code: 1}, fmt.Errorf("could not check the conversation on %s: %v; nothing changed", hostLabel(host), err)
	}
	if !hasTr && !e.alive {
		return protectResult{Code: 1}, fmt.Errorf("nothing to resume: session %s has no messages", sf.SessionID)
	}
	if !yes {
		if e.alive && !hasTr {
			fmt.Fprintf(w, "protect %s (pid %d on %s): the original process will stop. This session has no messages yet: a new empty session starts in its place, in tmux.\n", sessName(sf), pid, hostLabel(host))
		} else if e.alive {
			fmt.Fprintf(w, "protect %s (pid %d on %s): the original process will stop, and the conversation continues in tmux (claude --resume %s).\n", sessName(sf), pid, hostLabel(host), shortSID(sf.SessionID))
		} else {
			fmt.Fprintf(w, "resume %s on %s: the process already ended; the conversation continues in tmux (claude --resume %s).\n", sessName(sf), hostLabel(host), shortSID(sf.SessionID))
		}
		fmt.Fprintln(w, "Only --model, --effort and --remote-control are carried over; permission flags are not carried over, and the session starts in the permission mode that is the default on that machine, which may ask less or more than before.")
		if sf.Entrypoint == "claude-desktop" {
			fmt.Fprintln(w, "Claude desktop may restart this session; close it there to avoid two copies.")
		}
		fmt.Fprintln(w, "re-run with --yes to continue")
		return protectResult{Code: 2}, nil
	}
	base := protectBase(host, sf)
	kept, err := stopOriginal(host, sf, e.alive)
	if err != nil {
		return protectResult{Code: 1}, err
	}
	if base != "" {
		sf.Name = base
	}
	name, id, err := startResumed(cfg, host, sf, kept, !hasTr)
	if err != nil {
		hand := "claude --resume " + sf.SessionID
		if !hasTr {
			hand = "claude"
		}
		return protectResult{Code: 1}, fmt.Errorf("original stopped, but the new session did not start: %v (start by hand: %s)", err, hand)
	}
	return protectResult{Name: name, PaneID: id}, nil
}

func cmdProtect(cfg Config, f flags) int {
	if len(f.pos) == 0 {
		return die(fmt.Errorf("usage: tade protect <ref|pid> [--host H] [--yes]"))
	}
	res, err := runProtect(cfg, f.pos[0], f.get("host"), f.on("yes"), os.Stdout)
	if err != nil {
		return die(err)
	}
	if res.Code == 0 {
		fmt.Println(res.Name)
	}
	return res.Code
}

func truncRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
