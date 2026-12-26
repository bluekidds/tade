package main

// AC-RC: conversations started from Claude (projects, phone, web). A `claude remote-control` server runs one
// sdk-cli child per conversation; each child writes its own session file, and the server's screen shows its title.
// The Claude desktop app hosts them too (entrypoint claude-desktop, no tmux; AC-RCCHAT).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	rcURLBase  = "https://claude.ai/code/"
	rcHeadMax  = 1 << 20 // how much of a transcript is read for the first human message
	rcLinkMark = "rclink|"
)

// Compiled on first use: compiled at start they cost every process memory, with or without a remote session
// (AC29 keeps the sidebar under its budget).
var (
	// the tmux field of a session file: <session>:@<win>.%<pane>
	rcTmuxRe = lazyRe(`^(.*):@[0-9]+\.(%[0-9]+)$`)
	// OSC 8 hyperlink to a conversation; the terminator is ST (ESC \) or BEL.
	rcLinkRe = lazyRe(`\x1b\]8;[^;\x1b\x07]*;https://claude\.ai/code/(session_[A-Za-z0-9]{8,64})(?:\?[^\x1b\x07]*)?(?:\x1b\\|\x07)(.*?)\x1b\]8;;(?:\x1b\\|\x07)`)
	rcSGRRe  = lazyRe(`\x1b\[[0-9;:?]*[ -/]*[@-~]`)

	rcMessageRe = lazyRe(`(?s)<message(\s[^>]*)>(.*?)</message>`)
	rcCitedRe   = lazyRe(`(?s)<cited(\s[^>]*)>(.*?)</cited>`)
	rcEntityRe  = lazyRe(`&(#[0-9]{1,7}|#x[0-9a-fA-F]{1,6}|lt|gt|amp|quot|apos);`)
)

func lazyRe(expr string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(expr) })
}

// isBridgeID reports whether s is "session_" followed by 8 to 64 ASCII letters or digits.
func isBridgeID(s string) bool {
	id, ok := strings.CutPrefix(s, "session_")
	if !ok || len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i] | 0x20; (c < 'a' || c > 'z') && (id[i] < '0' || id[i] > '9') {
			return false
		}
	}
	return true
}

// rcRunOn runs the feed script on a remote host (replaced in tests).
var rcRunOn = runOn

// remoteRow is one session started from Claude (JSON shape of `tade rc --json` and watch's "remote").
type remoteRow struct {
	Ref        string `json:"ref"`
	Host       string `json:"host"`
	Pid        int    `json:"pid"`
	SessionID  string `json:"session_id"`
	BridgeID   string `json:"bridge_id"`
	URL        string `json:"url"`
	Cwd        string `json:"cwd"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	WaitingFor string `json:"waiting_for"`
	UpdatedAt  int64  `json:"updated_at"`
	Parent     string `json:"parent"`
	Entrypoint string `json:"entrypoint"`
	FileStatus string `json:"file_status"`       // the session file's own word; Status may be corrected (applyState)
	Project    *bool  `json:"project,omitempty"` // started by a Claude project; unset = transcript not read (AC-ONEROW)
	CopyOf     string `json:"copy_of,omitempty"` // the Tade agent that already runs this conversation (AC-ONEROW)
	named      bool   // the session file has a real (not derived) name
	userNamed  bool   // one the person typed; only that beats a project's title
	rawHost    string // ssh destination ("" = this Mac)
	pane       string // pane id of the server ("" = not in tmux)
	// AC-ELSEWHERE
	projectID, thread string
	canView           bool // there is a conversation file to show
	// AC-MOVED: the conversation's own title, and whether Name is one Claude made up
	title    string
	autoName bool
}

// isRemoteSession says whether a session file describes a live session started from Claude.
func isRemoteSession(e sessEntry) bool {
	sf := e.sf
	hosted := sf.Entrypoint == "sdk-cli" || sf.Entrypoint == "claude-desktop"
	// the cheap fields first
	return e.alive && hosted && sf.BridgeSessionID != "" && isInteractive(sf) && sessIDRe().MatchString(sf.SessionID) && isBridgeID(sf.BridgeSessionID)
}

// rcPane splits the tmux field into session name and pane id.
func rcPane(tmuxField string) (session, pane string) {
	if tmuxField == "" {
		return "", ""
	}
	m := rcTmuxRe().FindStringSubmatch(tmuxField)
	if m == nil {
		return "", ""
	}
	return m[1], m[2]
}

// buildRemote makes the rows of one host. Name is the session file's (or folder) name; titles are applied later.
func buildRemote(host string, es []sessEntry) []remoteRow {
	byID := map[string]remoteRow{}
	lbl := hostLabel(host)
	for _, e := range es {
		if !isRemoteSession(e) {
			continue
		}
		sf := e.sf
		if old, ok := byID[sf.BridgeSessionID]; ok && old.UpdatedAt >= sf.UpdatedAt {
			continue
		}
		parent, pane := rcPane(sf.Tmux)
		waitingFor := ""
		if sf.Status == "waiting" {
			waitingFor = stripControl(sf.WaitingFor)
		}
		byID[sf.BridgeSessionID] = remoteRow{
			Ref: lbl + "/" + shortSID(sf.SessionID), Host: lbl, Pid: sf.Pid, SessionID: sf.SessionID,
			BridgeID: sf.BridgeSessionID, URL: rcURLBase + sf.BridgeSessionID, Cwd: sf.Cwd,
			Name: stripControl(sessName(sf)), Status: stripControl(sf.Status), UpdatedAt: sf.UpdatedAt,
			WaitingFor: waitingFor, Parent: parent, rawHost: host, pane: pane,
			Entrypoint: sf.Entrypoint, FileStatus: stripControl(sf.Status),
			named: sf.Name != "" && sf.NameSource != "derived", userNamed: sf.Name != "" && sf.NameSource == "user",
		}
	}
	rows := []remoteRow{}
	for _, r := range byID {
		rows = append(rows, r)
	}
	sortRemote(rows)
	return rows
}

// markCopies names, for each listed session, the Tade agent that already runs the same conversation: a message to
// the old cloud id makes the server start the old copy again. The process table and Tade's panes are read only when
// some conversation has two live processes.
func markCopies(host string, es []sessEntry, rows []remoteRow) {
	var td *histTade
	for i := range rows {
		for _, e := range es {
			if !e.alive || e.sf.SessionID != rows[i].SessionID || e.sf.Pid == rows[i].Pid {
				continue
			}
			if td == nil {
				var t histTade
				if isLocalHost(host) {
					t = histLocalTade()
				} else if out, err := rcRunOn(host, remoteTadeScript+"true"); err == nil {
					t = parseRemoteTade(out)
				}
				td = &t
			}
			if name, ok := td.agent(e.sf.Pid); ok {
				if !isLocalHost(host) {
					name = hostLabel(host) + "/" + name
				}
				rows[i].CopyOf = name
			}
		}
	}
}

const secondCopy = "Second copy"

// rcRank orders by status: waiting for the person, then busy, then the rest.
func rcRank(status string) int {
	switch status {
	case "waiting":
		return 0
	case "busy":
		return 1
	}
	return 2
}

// sortRemote: waiting first, then busy, then newest, then ref.
func sortRemote(rows []remoteRow) {
	sort.Slice(rows, func(i, j int) bool {
		if a, b := rcRank(rows[i].Status), rcRank(rows[j].Status); a != b {
			return a < b
		}
		if rows[i].UpdatedAt != rows[j].UpdatedAt {
			return rows[i].UpdatedAt > rows[j].UpdatedAt
		}
		return rows[i].Ref < rows[j].Ref
	})
}

// ---- titles from the server's screen ---------------------------------------------------------------

// parseLinkTitles finds the conversation hyperlinks in captured screen text: bridge id -> title.
func parseLinkTitles(text string) map[string]string {
	out := map[string]string{}
	if !strings.Contains(text, rcURLBase) {
		return out
	}
	for _, l := range strings.Split(text, "\n") {
		for _, m := range rcLinkRe().FindAllStringSubmatch(l, -1) {
			if t := cleanText(rcSGRRe().ReplaceAllString(m[2], "")); t != "" {
				out[m[1]] = truncRunes(t, histTitleMax)
			}
		}
	}
	return out
}

// parseRemoteLinks reads the "rclink|" lines of the feed script.
func parseRemoteLinks(out string) map[string]string {
	var b strings.Builder
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(l, rcLinkMark); ok {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	return parseLinkTitles(b.String())
}

// rcSocketDirs are the tmux socket directories searched for the server's pane. TADE_TMUX_DIR replaces them
// (tests use it so the user's own tmux servers are never touched).
func rcSocketDirs() []string {
	return localSocketDirs()
}

func rcTmux(args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "tmux", args...)
	c.Env = append(cleanTmuxEnv(), "PATH=/opt/homebrew/bin:/usr/local/bin:"+os.Getenv("HOME")+"/.local/bin:"+os.Getenv("PATH"))
	b, _ := c.Output()
	return string(b)
}

// localScreenTitles captures, once each, the panes that the remote sessions name. With no such session
// no tmux process is started.
func localScreenTitles(es []sessEntry) map[string]string {
	want := map[string]bool{} // "%pane|session"
	for _, e := range es {
		if !isRemoteSession(e) {
			continue
		}
		if session, pane := rcPane(e.sf.Tmux); pane != "" {
			want[pane+"|"+session] = true
		}
	}
	titles := map[string]string{}
	if len(want) == 0 {
		return titles
	}
	for _, sock := range liveSockets(rcSocketDirs()) {
		done := map[string]bool{}
		for _, l := range strings.Split(rcTmux("-u", "-S", sock, "list-panes", "-a", "-F", "#{pane_id}|#{session_name}"), "\n") {
			if !want[l] {
				continue
			}
			pane, _, _ := strings.Cut(l, "|")
			if done[pane] {
				continue
			}
			done[pane] = true
			for id, t := range parseLinkTitles(rcTmux("-u", "-S", sock, "capture-pane", "-p", "-e", "-J", "-t", pane)) {
				titles[id] = t
			}
		}
	}
	return titles
}

// remoteLinkScript follows remoteLooseScript (which sets $d). For every live remote session it finds the pane
// on any tmux server of the user and prints ONLY the conversation hyperlinks of that screen, never other text.
// Portable sh / BSD tools.
const remoteLinkScript = `nl='
'; want="$nl"; for f in "$d"/*.json; do [ -f "$f" ] || continue; p=${f##*/}; p=${p%.json}; case "$p" in ''|*[!0-9]*) continue;; esac; ` +
	`kill -0 "$p" 2>/dev/null || continue; j=$(tr -d '\n' < "$f"); case "$j" in *'"sdk-cli"'*) ;; *) continue;; esac; case "$j" in *'"bridgeSessionId"'*) ;; *) continue;; esac; ` +
	`t=$(printf '%s\n' "$j" | LC_ALL=C sed -n 's/.*"tmux" *: *"\([^"]*\):@[0-9]*\.\(%[0-9]*\)".*/\2|\1/p'); [ -n "$t" ] && want="$want$t$nl"; done; ` +
	`[ "$want" = "$nl" ] && exit 0; u=$(id -u); seen=" "; ` +
	`if [ -n "$TADE_TMUX_DIR" ]; then set -- "$TADE_TMUX_DIR"; else set -- "${TMUX_TMPDIR:-/tmp}/tmux-$u" /private/tmp/tmux-$u /tmp/tmux-$u; fi; ` +
	`for sd in "$@"; do [ -d "$sd" ] || continue; r=$(cd -P "$sd" 2>/dev/null && pwd -P) || continue; case "$seen" in *" $r "*) continue;; esac; seen="$seen$r "; ` +
	`for s in "$r"/*; do [ -S "$s" ] || continue; ` +
	`tmux -u -S "$s" list-panes -a -F '#{pane_id}|#{session_name}' 2>/dev/null | sort -u | while IFS= read -r l; do ` +
	`case "$want" in *"$nl$l$nl"*) tmux -u -S "$s" capture-pane -p -e -J -t "${l%%|*}" 2>/dev/null </dev/null | LC_ALL=C awk '` + rcLinkAwk + `';; esac; done; done; done; true`

// rcLinkAwk prints "rclink|<opening link><title><closing link>" for each conversation hyperlink on a line.
const rcLinkAwk = `BEGIN { e = sprintf("%c", 27); b = sprintf("%c", 7); c = e "]8;;"; k = c "https://claude.ai/code/session_" } ` +
	`{ s = $0; while ((i = index(s, k)) > 0) { s = substr(s, i); j = index(substr(s, 2), c); if (j == 0) break; ` +
	`x = substr(s, j + 6, 1); if (x == b || (x == e && substr(s, j + 7, 1) == "\\")) print "` + rcLinkMark + `" substr(s, 1, j) c b; ` +
	`s = substr(s, j + 1) } }`

// remoteFeedScript prints the session files, the state letters and then the link lines: one ssh call for all. ssh runs it
// with the login shell (zsh on macOS), where an empty socket directory must not abort the script.
const remoteFeedScript = `[ -n "$ZSH_VERSION" ] && setopt nonomatch; ` + remoteHostScript + remoteLooseScript + "; " + remoteStateScript + "; " + remoteLinkScript

// scan is one read of one host.
type scan struct {
	loose  []looseRow
	es     []sessEntry
	screen map[string]string    // titles by bridge id
	marks  map[string]string    // state letters by session id ("-" = no conversation file)
	meta   map[string]projFacts // of a host; this Mac's are read in name()
	// of a host: its name and the titles by session id
	computer string
	titles   map[string]string
}

// scanSessions reads the sessions of one host once, for both the loose and the remote list.
func scanSessions(host string) (sc scan, err error) {
	if isLocalHost(host) {
		sc.es = readLocalSessions()
		var self map[int]bool
		if len(sc.es) > 0 {
			self = selfAncestorsForList()
		}
		sc.loose = buildLoose("", sc.es, time.Now(), self)
		sc.marks = map[string]string{}
		for _, e := range sc.es {
			if isRemoteSession(e) {
				sc.marks[e.sf.SessionID] = loadMarks(e.sf.SessionID)
			}
		}
		for _, l := range sc.loose {
			if _, ok := sc.marks[l.SessionID]; !ok {
				sc.marks[l.SessionID] = loadMarks(l.SessionID)
			}
		}
		sc.screen = localScreenTitles(sc.es)
		return sc, nil
	}
	out, err := rcRunOn(host, remoteFeedScript)
	if err != nil {
		return sc, err
	}
	sc.es = parseLooseOutput(out)
	sc.loose = buildLoose(host, sc.es, time.Now(), nil)
	sc.screen, sc.marks, sc.meta = parseRemoteLinks(out), parseRemoteMarks(out), parseRemoteMeta(out)
	sc.computer, sc.titles = parseRemoteHostname(out), parseRemoteTitles(out)
	return sc, nil
}

// ---- title from the transcript (this Mac) -----------------------------------------------------------

func rcUnescape(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	return rcEntityRe().ReplaceAllStringFunc(s, func(m string) string {
		switch name := m[1 : len(m)-1]; name {
		case "lt":
			return "<"
		case "gt":
			return ">"
		case "amp":
			return "&"
		case "quot":
			return `"`
		case "apos":
			return "'"
		default:
			base, digits := 10, name[1:]
			if strings.HasPrefix(digits, "x") {
				base, digits = 16, digits[1:]
			}
			n, err := strconv.ParseInt(digits, base, 32)
			if err != nil {
				return m
			}
			return string(rune(n))
		}
	})
}

// wrappedHuman returns the first non-empty human text inside a project wake / relay prompt.
func wrappedHuman(s string) string { return wrappedHumanAs(s, cleanText) }

// wrappedHumanAs is wrappedHuman with the caller's clean-up (`tade follow` keeps line breaks).
func wrappedHumanAs(s string, clean func(string) string) string {
	if !strings.Contains(s, "<") {
		return ""
	}
	best, at := "", len(s)
	for _, w := range []struct {
		re   *regexp.Regexp
		attr string
	}{{rcMessageRe(), `from="human"`}, {rcCitedRe(), `author="user"`}} {
		for _, m := range w.re.FindAllStringSubmatchIndex(s, -1) {
			if !strings.Contains(s[m[2]:m[3]], w.attr) {
				continue
			}
			t := clean(rcUnescape(s[m[4]:m[5]]))
			if t == "" {
				continue
			}
			if m[0] < at {
				best, at = t, m[0]
			}
			break
		}
	}
	return best
}

// firstHumanMessage extracts the person's first message from the start of a transcript.
func firstHumanMessage(head []byte) string {
	for _, l := range strings.Split(string(head), "\n") {
		var j jline
		if json.Unmarshal([]byte(strings.TrimSpace(l)), &j) != nil || j.Type != "user" || j.IsMeta {
			continue
		}
		t := strings.TrimSpace(userText(j.Message.Content))
		wrapped := strings.HasPrefix(t, "<") && (strings.Contains(t, "<message ") || strings.Contains(t, "<cited "))
		if wrapped || noisePrompt(t) {
			t = wrappedHuman(t)
		}
		if t = cleanText(t); t != "" {
			return truncRunes(t, histTitleMax)
		}
	}
	return ""
}

// transcriptTitle reads at most the first 1 MiB of the transcript of sid. final says the answer cannot change
// any more (a title was found, or the whole window has been read).
func transcriptTitle(sid string) (title string, final bool) {
	if !sessIDRe().MatchString(sid) {
		return "", true
	}
	m, _ := filepath.Glob(filepath.Join(projectsDir(), "*", sid+".jsonl"))
	if len(m) == 0 {
		return "", false
	}
	f, err := os.Open(m[0])
	if err != nil {
		return "", false
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, rcHeadMax))
	if err != nil {
		return "", false
	}
	title = firstHumanMessage(head)
	return title, title != "" || len(head) >= rcHeadMax
}

// ---- parent state -----------------------------------------------------------------------------------

func rcPaneKey(host, session, pane string) string { return host + "\x00" + session + "\x00" + pane }

// busyParents is the set of server panes with at least one busy remote session.
func busyParents(rows []remoteRow) map[string]bool {
	out := map[string]bool{}
	for _, r := range rows {
		if r.Status == "busy" && r.pane != "" {
			out[rcPaneKey(r.rawHost, r.Parent, r.pane)] = true
		}
	}
	return out
}

// parentState: an Idle server pane with a busy session is Working. Other states are never overridden.
func parentState(p Pane, st State, busy map[string]bool) State {
	if st == Idle && busy[rcPaneKey(p.Host, p.Session, p.ID)] {
		return Working
	}
	return st
}

// ---- surfaces ---------------------------------------------------------------------------------------

// withElsewhereTotals counts the conversations outside tade as waiting / working in the totals line too;
// "agents" stays agents only, as in the Mac app (AC-RCTERM). Hidden ones are not counted.
func withElsewhereTotals(t deckTotals, items []elseItem) deckTotals {
	for _, r := range items {
		if r.Hidden {
			continue
		}
		switch r.Status {
		case "waiting":
			t.Waiting++
		case "busy":
			t.Working++
		}
	}
	return t
}

// openURL opens a conversation in the browser, without a shell (replaced in tests).
var openURL = func(u string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	c := exec.Command(name, u)
	if err := c.Start(); err != nil {
		return err
	}
	go func() { _ = c.Wait() }()
	return nil
}

func rcFolder(cwd string) string {
	if b := filepath.Base(strings.TrimRight(cwd, "/")); b != "" && b != "." && b != "/" {
		return stripControl(b)
	}
	return ""
}

func listRemoteAll(hostFlag string) []remoteRow {
	hs := []string{""}
	if hostFlag != "" {
		if !isLocalHost(hostFlag) {
			hs = []string{hostFlag}
		}
	} else {
		hs = append(hs, loadHosts()...)
	}
	lf := &looseFeed{}
	now := time.Now()
	errs := make([]error, len(hs))
	done := make(chan int, len(hs))
	for i, h := range hs {
		go func(i int, h string) { errs[i] = lf.fetch(h, now); done <- i }(i, h)
	}
	for range hs {
		<-done
	}
	for i, err := range errs {
		if err != nil {
			fmt.Fprintf(os.Stderr, "tade: %s: %v\n", hostLabel(hs[i]), err)
		}
	}
	return lf.remoteSnapshot()
}

func cmdRc(f flags) int {
	rows := listRemoteAll(f.get("host"))
	if f.on("json") {
		b, _ := json.Marshal(rows)
		fmt.Println(string(b))
		return 0
	}
	if len(rows) == 0 {
		fmt.Println("(no sessions started from Claude)")
		return 0
	}
	var tbl [][]string
	for _, r := range rows {
		state := r.Status
		if r.CopyOf != "" {
			state = secondCopy
		}
		tbl = append(tbl, []string{r.Ref, r.Name, r.Host, state, stripControl(r.Cwd), r.URL})
	}
	printTable(os.Stdout, "", []string{"REF", "NAME", "HOST", "STATE", "DIR", "URL"}, tbl, []int{20, 40, 14, len(secondCopy), 40, 80})
	return 0
}
