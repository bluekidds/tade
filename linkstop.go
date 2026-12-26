package main

// AC-LINKSTOP: a `claude remote-control` server is a connection, not a conversation; agents tade did not
// start can be stopped (SIGTERM to the agent's own process only, after the question) or hidden from the list.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---- connections ------------------------------------------------------------------------------------

// isServer says whether the pane runs a `claude remote-control` server.
func isServer(p Pane, c Ctx) bool { return !p.Dead && c.Source == "remote-control" }

// childCount counts the "From Claude" sessions whose process runs under the server of this pane on this host.
// nil = the sessions of that host could not be read (never guessed as 0).
func childCount(p Pane, c Ctx, remote []remoteRow, read map[string]bool) *int {
	if !read[p.Host] {
		return nil
	}
	under := map[string]bool{}
	for _, f := range strings.Fields(c.RCPids) {
		under[f] = true
	}
	n := 0
	for _, r := range remote {
		if r.rawHost == p.Host && under[strconv.Itoa(r.Pid)] {
			n++
		}
	}
	return &n
}

// readHosts are the hosts whose session files the feed has read.
func (lf *looseFeed) readHosts() map[string]bool {
	lf.mu.Lock()
	defer lf.mu.Unlock()
	out := map[string]bool{}
	for h := range lf.hosts {
		out[h] = h != "" || localSessionsReadable()
	}
	return out
}

func localSessionsReadable() bool {
	_, err := os.ReadDir(sessionsDir())
	return err == nil || os.IsNotExist(err)
}

// readSessionsOf reads the session files of the given hosts once.
func readSessionsOf(hosts map[string]bool) ([]remoteRow, map[string]bool) {
	lf := &looseFeed{}
	now := time.Now()
	for h := range hosts {
		_ = lf.fetch(h, now) // a failed host stays out of readHosts
	}
	return lf.remoteSnapshot(), lf.readHosts()
}

// connWords are the state words of a connection.
func connWords(n *int) string {
	switch {
	case n == nil:
		return "Connection"
	case *n == 0:
		return "Connection · no conversations"
	case *n == 1:
		return "Connection · 1 conversation"
	}
	return fmt.Sprintf("Connection · %d conversations", *n)
}

// connShort is the same for the narrow terminal sidebar.
func connShort(n *int) string {
	if n == nil {
		return "link"
	}
	return "link " + strconv.Itoa(*n)
}

// ---- hidden agents ----------------------------------------------------------------------------------

// hiddenEnt is one hidden agent: the pane and the pid of its first process, so that a new agent in
// another (or a restarted) pane is never hidden by accident.
type hiddenEnt struct {
	Host string `json:"host"`
	Sock string `json:"sock"`
	Pane string `json:"pane"`
	PID  int    `json:"pid"`
	Name string `json:"name"`
	// a conversation outside tade is hidden by host and session id (AC-ELSEWHERE); Name is its ref
	SID string `json:"sid,omitempty"`
	// AC-CLOSE: a closed conversation, not a hidden one: when, and the worktree and project Undo gives back.
	// PID is then the process that was ended.
	Closed  bool   `json:"closed,omitempty"`
	At      int64  `json:"at,omitempty"`
	Tree    string `json:"tree,omitempty"`
	Project string `json:"project,omitempty"`
}

func (h hiddenEnt) key() string {
	if h.Closed {
		return h.Host + "|closed|" + h.SID
	}
	if h.SID != "" {
		return h.Host + "|sid|" + h.SID
	}
	return h.Host + "|" + h.Sock + "|" + h.Pane + "|" + strconv.Itoa(h.PID)
}

func hiddenKey(p Pane) string {
	return hiddenEnt{Host: p.Host, Sock: p.Sock, Pane: p.ID, PID: p.PID}.key()
}

type hiddenList []hiddenEnt

func (hl hiddenList) has(p Pane) bool {
	if !p.Ext || p.Owned {
		return false
	}
	k := hiddenKey(p)
	for _, h := range hl {
		if h.key() == k {
			return true
		}
	}
	return false
}

func hiddenPath() string { return filepath.Join(homeDir(), "hidden.json") }

func loadHidden() hiddenList {
	b, err := os.ReadFile(hiddenPath())
	if err != nil {
		return nil
	}
	var hl hiddenList
	if json.Unmarshal(b, &hl) != nil {
		return nil
	}
	return hl
}

// saveHidden writes the list (0600). Callers call it only when the list changed.
func saveHidden(hl hiddenList) error {
	if hl == nil {
		hl = hiddenList{}
	}
	b, err := json.Marshal(hl)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(homeDir(), 0o700); err != nil {
		return err
	}
	tmp := hiddenPath() + ".tmp." + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, hiddenPath()); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func hideAgent(p Pane) error {
	if !p.Ext || p.Owned {
		return fmt.Errorf("tade started %s: only agents tade did not start can be hidden", p.Name)
	}
	hl := loadHidden()
	if hl.has(p) {
		return nil
	}
	return saveHidden(append(hl, hiddenEnt{Host: p.Host, Sock: p.Sock, Pane: p.ID, PID: p.PID, Name: p.Name}))
}

// unhide drops the entries with this name (all=true: every entry) and returns how many went.
func unhide(name string, all bool) (int, error) {
	hl := loadHidden()
	kept := hiddenList{}
	for _, h := range hl {
		if h.Closed || !all && h.Name != name {
			kept = append(kept, h)
		}
	}
	n := len(hl) - len(kept)
	if n == 0 {
		return 0, nil
	}
	return n, saveHidden(kept)
}

// pruneHidden drops entries whose pane is gone, but only for hosts that were read successfully.
// read[host] is the set of hiddenKeys of every pane found there.
func pruneHidden(read map[string]map[string]bool) {
	hl := loadHidden()
	if len(hl) == 0 {
		return
	}
	kept := hiddenList{}
	for _, h := range hl {
		panes, ok := read[h.Host]
		// on this Mac a live process is proof enough that a tmux server only failed to answer
		if h.SID != "" || !ok || panes[h.key()] || (h.Host == "" && pidAlive(h.PID)) {
			kept = append(kept, h)
		}
	}
	if len(kept) != len(hl) {
		_ = saveHidden(kept)
	}
}

// hideElsewhere remembers a conversation outside tade.
func hideElsewhere(it elseItem) error {
	e := it.hiddenEnt()
	hl := loadHidden()
	for _, h := range hl {
		if h.key() == e.key() {
			return nil
		}
	}
	return saveHidden(append(hl, e))
}

func cmdHide(f flags) int {
	if f.on("list") {
		hl := slices.DeleteFunc(loadHidden(), func(h hiddenEnt) bool { return h.Closed })
		if len(hl) == 0 {
			fmt.Println("(nothing hidden)")
		}
		sort.Slice(hl, func(i, j int) bool { return hl[i].Name < hl[j].Name })
		for _, h := range hl {
			fmt.Println(h.Name)
		}
		return 0
	}
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade hide <agent>  |  tade hide --list"))
	}
	p, ok := findAgent(f.pos[0])
	if !ok {
		it, err := findElsewhere(f.pos[0], f.get("host"))
		if errors.Is(err, errNoSuchElse) {
			return die(fmt.Errorf("no such agent"))
		} else if err != nil {
			return die(err)
		}
		if err := hideElsewhere(it); err != nil {
			return die(err)
		}
		fmt.Println("hidden", it.Ref, "(it keeps running; tade unhide "+it.Ref+" shows it again)")
		return 0
	}
	if err := hideAgent(p); err != nil {
		return die(err)
	}
	fmt.Println("hidden", p.Name, "(it keeps running; tade unhide "+p.Name+" shows it again)")
	return 0
}

func cmdUnhide(f flags) int {
	if !f.on("all") && len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade unhide <agent>  |  tade unhide --all"))
	}
	name := ""
	if len(f.pos) > 0 {
		name = f.pos[0]
	}
	n, err := unhide(name, f.on("all"))
	if err != nil {
		return die(err)
	}
	if n == 0 && !f.on("all") {
		return die(fmt.Errorf("%s is not hidden (tade hide --list)", name))
	}
	fmt.Println("shown again:", n)
	return 0
}

// ---- stop -------------------------------------------------------------------------------------------

type psLine struct {
	pid, ppid, uid int
	args           string
}

// paneProcs is what one look at a pane's host says: who we are, the pane's first pid and the process table.
type paneProcs struct {
	uid, panePID int
	procs        []psLine
}

func paneProcScript(p Pane) string {
	return `echo "U|$(id -u)"; ` + p.tmuxCmd("list-panes", "-a", "-F", "P|#{pane_id}|#{pane_pid}") + ` 2>/dev/null; ` +
		`ps -axww -o pid=,ppid=,uid=,args= 2>/dev/null`
}

func parsePaneProcs(out, paneID string) paneProcs {
	pp := paneProcs{uid: -1}
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "U|"):
			if n, err := strconv.Atoi(strings.TrimSpace(l[2:])); err == nil {
				pp.uid = n
			}
		case strings.HasPrefix(l, "P|"):
			if f := strings.Split(l, "|"); len(f) == 3 && f[1] == paneID {
				pp.panePID, _ = strconv.Atoi(strings.TrimSpace(f[2]))
			}
		default:
			f := strings.Fields(l)
			if len(f) < 4 {
				continue
			}
			pid, e1 := strconv.Atoi(f[0])
			ppid, e2 := strconv.Atoi(f[1])
			uid, e3 := strconv.Atoi(f[2])
			if e1 == nil && e2 == nil && e3 == nil {
				pp.procs = append(pp.procs, psLine{pid, ppid, uid, strings.Join(f[3:], " ")})
			}
		}
	}
	return pp
}

// subtree is root and everything below it.
func (pp paneProcs) subtree(root int) map[int]psLine {
	out := map[int]psLine{}
	for _, p := range pp.procs {
		if p.pid == root {
			out[root] = p
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range pp.procs {
			if _, in := out[p.pid]; in {
				continue
			}
			if _, under := out[p.ppid]; under {
				out[p.pid], changed = p, true
			}
		}
	}
	return out
}

// isAgentProc says whether a command line is the CLI of this kind (the program itself, or the script an
// interpreter runs).
func isAgentProc(kind, args string) bool {
	tok := strings.Fields(args)
	if len(tok) == 0 {
		return false
	}
	if kind == "claude" && (isClaudeCmdline(args) || strings.Contains(args, "@anthropic-ai/claude-code/cli.js")) {
		return true
	}
	base := strings.ToLower(filepath.Base(tok[0]))
	if cmdKind(base) == kind {
		return true
	}
	shell := base == "sh" || base == "bash" || base == "zsh" || base == "dash"
	if !shell && !runtimeCmds[base] && !strings.HasPrefix(base, "python") {
		return false
	}
	for _, a := range tok[1:] {
		if a == "-c" || a == "-m" {
			return false
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if shell {
			return cmdKind(filepath.Base(a)) == kind
		}
		for _, part := range strings.Split(a, "/") {
			if cmdKind(part) == kind {
				return true
			}
		}
		return false
	}
	return false
}

// agentProc picks the agent's own process in the pane: the one topmost process of this kind.
func agentProc(kind string, pp paneProcs) (psLine, map[int]psLine, bool) {
	tree := pp.subtree(pp.panePID)
	var top []psLine
	for _, p := range tree {
		if !isAgentProc(kind, p.args) {
			continue
		}
		above := false
		for q, i := p, 0; q.pid != pp.panePID && i < 64; i++ {
			parent, ok := tree[q.ppid]
			if !ok {
				break
			}
			if isAgentProc(kind, parent.args) {
				above = true
				break
			}
			q = parent
		}
		if !above {
			top = append(top, p)
		}
	}
	if len(top) != 1 {
		return psLine{}, nil, false
	}
	return top[0], pp.subtree(top[0].pid), true
}

// stopPlan is what would be stopped, and the question to ask first.
type stopPlan struct {
	pane    Pane
	proc    psLine
	panePID int
	lstart  string
	server  bool
	// the conversations of a connection; known=false: they could not be read
	names    []string
	known    bool
	Question string
}

func shownName(p Pane) string {
	if i := strings.IndexByte(p.Name, '/'); p.Ext && i >= 0 {
		return p.Name[i+1:]
	}
	return p.Name
}

func stopHost(host string) string {
	if !isLocalHost(host) {
		return hostLabel(host)
	}
	if runtime.GOOS == "darwin" {
		return "this Mac"
	}
	return "this computer"
}

// stopQuestion is the text asked before a stop. known=false: the conversations could not be read.
func stopQuestion(kind, name, host string, server bool, names []string, known bool) string {
	switch {
	case server:
		s := fmt.Sprintf("Stop the connection %q on %s?", name, host)
		switch {
		case !known:
			s += " Conversations running through it stop too."
		case len(names) == 1:
			s += " 1 conversation running through it stops too: " + names[0] + "."
		case len(names) > 1:
			s += fmt.Sprintf(" %d conversations running through it stop too: %s.", len(names), strings.Join(names, ", "))
		}
		return s + " Your phone and Claude projects can not start new ones there until `claude remote-control` runs again."
	case kind == "claude":
		return fmt.Sprintf("Stop %q on %s? tade did not start it. Current work is interrupted. The conversation is saved; you can continue it from Past conversations.", name, host)
	}
	return fmt.Sprintf("Stop %q on %s? tade did not start it. Current work is interrupted, and tade can not say whether %s can continue it later.", name, host, kind)
}

func lookAtPane(p Pane) (paneProcs, error) {
	out, err := runOn(p.Host, paneProcScript(p))
	if err != nil {
		return paneProcs{}, fmt.Errorf("could not reach %s: %v; nothing changed", stopHost(p.Host), err)
	}
	pp := parsePaneProcs(out, p.ID)
	if pp.panePID <= 0 {
		return paneProcs{}, fmt.Errorf("%s is gone; nothing changed", p.Name)
	}
	return pp, nil
}

// prepareStop finds the agent's process and builds the question. It changes nothing.
func prepareStop(p Pane) (*stopPlan, error) {
	if !p.Ext || p.Owned {
		return nil, fmt.Errorf("tade started %s: use tade kill %s", p.Name, p.Name)
	}
	pp, err := lookAtPane(p)
	if err != nil {
		return nil, err
	}
	proc, tree, ok := agentProc(p.Kind, pp)
	if !ok {
		return nil, fmt.Errorf("can not tell the %s process of %s apart from the others in its window; nothing changed", p.Kind, p.Name)
	}
	if proc.uid != pp.uid {
		return nil, fmt.Errorf("%s belongs to another user; nothing changed", p.Name)
	}
	pi, err := procInfoOn(p.Host, proc.pid)
	if err != nil || pi.gone {
		return nil, fmt.Errorf("could not read the process of %s; nothing changed", p.Name)
	}
	pl := &stopPlan{pane: p, proc: proc, panePID: pp.panePID, lstart: pi.lstart,
		server: p.Kind == "claude" && strings.Contains(proc.args, " remote-control")}
	var names []string
	known := false
	if pl.server {
		remote, read := readSessionsOf(map[string]bool{p.Host: true})
		known = read[p.Host]
		for _, r := range remote {
			if _, under := tree[r.Pid]; under && r.rawHost == p.Host {
				names = append(names, r.Name)
			}
		}
		sort.Strings(names)
		pl.names, pl.known = names, known
	}
	pl.Question = stopQuestion(p.Kind, shownName(p), stopHost(p.Host), pl.server, names, known)
	return pl, nil
}

// runStop checks that pid, start time and pane still belong together, then sends SIGTERM to that one process
// and waits (protWait) for it to end. Never SIGKILL; the shell, the window and the session are not touched.
func runStop(pl *stopPlan) error {
	p, pid := pl.pane, pl.proc.pid
	changed := fmt.Errorf("the process of %s changed (pid %d); nothing changed", p.Name, pid)
	pp, err := lookAtPane(p)
	if err != nil {
		return err
	}
	now, ok := pp.subtree(pp.panePID)[pid]
	if pp.panePID != pl.panePID || !ok || now.args != pl.proc.args || now.uid != pp.uid {
		return changed
	}
	pi, err := procInfoOn(p.Host, pid)
	if err != nil {
		return fmt.Errorf("could not reach %s: %v; nothing changed", stopHost(p.Host), err)
	}
	if pi.gone || !procStartMatches(pl.lstart, pi.lstart) {
		return changed
	}
	if p.Kind == "claude" { // the check of `tade protect`: the session file must describe this very process
		if e, err := readSessionOn(p.Host, pid); err == nil && e.sf.ProcStart != "" && !procStartMatches(e.sf.ProcStart, pi.lstart) {
			return changed
		}
	}
	if err := termOn(p.Host, pid); err != nil {
		return fmt.Errorf("could not stop pid %d: %v", pid, err)
	}
	if err := waitGone(p.Host, pid); err != nil {
		return fmt.Errorf("%s is still running (pid %d) or can not be checked; tade does not force it", p.Name, pid)
	}
	return nil
}

// cmdKillLinked is `tade kill --linked <ref> [--yes] [--json]`.
func cmdKillLinked(f flags) int {
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade kill --linked <agent> [--yes]  (one agent at a time)"))
	}
	p, ok := findAgent(f.pos[0])
	if !ok {
		return cmdKillElsewhere(f)
	}
	pl, err := prepareStop(p)
	if err != nil {
		return die(err)
	}
	// --pid: what the question was asked about (the Mac app passes it back with --yes)
	if want := f.get("pid"); want != "" && want != strconv.Itoa(pl.proc.pid) {
		return die(fmt.Errorf("the process of %s changed (pid %d); nothing changed", p.Name, pl.proc.pid))
	}
	if !f.on("yes") {
		if f.on("json") {
			b, _ := json.Marshal(map[string]any{"ref": p.Name, "pid": pl.proc.pid, "question": pl.Question})
			fmt.Println(string(b))
			return 0
		}
		fmt.Println(pl.Question)
		fmt.Printf("Nothing was stopped. To do it: tade kill --linked %s --yes\n", p.Name)
		return 0
	}
	if err := runStop(pl); err != nil {
		return die(err)
	}
	fmt.Println("stopped", p.Name)
	return 0
}

// cmdKillElsewhere is the same for a ref of `tade rc`, `tade loose` or `tade elsewhere`.
func cmdKillElsewhere(f flags) int {
	it, err := findElsewhere(f.pos[0], f.get("host"))
	if errors.Is(err, errNoSuchElse) {
		return die(fmt.Errorf("no such agent"))
	} else if err != nil {
		return die(err)
	}
	if err := stoppable(it); err != nil {
		return die(err)
	}
	if want := f.get("pid"); want != "" && want != strconv.Itoa(it.pid) {
		return die(fmt.Errorf("the process of %s changed (pid %d); nothing changed", it.Ref, it.pid))
	}
	if !f.on("yes") {
		if f.on("json") {
			b, _ := json.Marshal(map[string]any{"ref": it.Ref, "pid": it.pid, "question": elseStopQuestion(it)})
			fmt.Println(string(b))
			return 0
		}
		fmt.Println(elseStopQuestion(it))
		fmt.Printf("Nothing was stopped. To do it: tade kill --linked %s --yes\n", it.Ref)
		return 0
	}
	if err := stopElse(it); err != nil {
		return die(err)
	}
	fmt.Println("stopped", it.Ref)
	return 0
}
