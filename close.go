package main

// AC-CLOSE: `tade close` puts a conversation away, `tade delete` moves it to the Trash. Ending a process goes
// through the checks of AC-LINKSTOP and AC-ELSEWHERE (prepareStop, runStop, stopElse); nothing here removes a file.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- closed conversations (in hidden.json) -----------------------------------------------------------

const closedKeep = 30 * 24 * time.Hour

var closedMu sync.Mutex // hosts are read concurrently

// editClosed rewrites hidden.json when edit changes something; entries older than closedKeep go at the same time.
func editClosed(edit func(hiddenList) (hiddenList, bool)) {
	closedMu.Lock()
	defer closedMu.Unlock()
	hl, changed := edit(loadHidden())
	if !changed {
		return
	}
	old := time.Now().Add(-closedKeep).UnixMilli()
	hl = slices.DeleteFunc(hl, func(h hiddenEnt) bool { return h.Closed && h.At < old })
	_ = saveHidden(hl)
}

func isClosed(h hiddenEnt, host, sid string) bool { return h.Closed && h.Host == host && h.SID == sid }

func addClosed(e hiddenEnt) {
	if isLocalHost(e.Host) {
		e.Host = ""
	}
	e.Closed, e.At = true, time.Now().UnixMilli()
	editClosed(func(hl hiddenList) (hiddenList, bool) {
		hl = slices.DeleteFunc(hl, func(h hiddenEnt) bool { return isClosed(h, e.Host, e.SID) })
		return append(hl, e), true
	})
}

func (hl hiddenList) closed(host, sid string) (hiddenEnt, bool) {
	if isLocalHost(host) {
		host = ""
	}
	old := time.Now().Add(-closedKeep).UnixMilli()
	for _, h := range hl {
		if isClosed(h, host, sid) && h.At >= old {
			return h, true
		}
	}
	return hiddenEnt{}, false
}

func forgetClosed(host, sid string) {
	if isLocalHost(host) {
		host = ""
	}
	editClosed(func(hl hiddenList) (hiddenList, bool) {
		n := len(hl)
		hl = slices.DeleteFunc(hl, func(h hiddenEnt) bool { return isClosed(h, host, sid) })
		return hl, len(hl) != n
	})
}

// reviveClosed forgets the closed conversations that another process than the ended one runs again.
func reviveClosed(host string, es []sessEntry) {
	hl := loadHidden()
	for _, e := range es {
		if c, ok := hl.closed(host, e.sf.SessionID); ok && e.alive && e.sf.Pid != c.PID {
			forgetClosed(host, e.sf.SessionID)
		}
	}
}

// dropClosed leaves closed conversations out. One that runs in another process is listed; a feed that still
// shows the ended process is not believed.
func dropClosed(items []elseItem, hidden hiddenList) []elseItem {
	return slices.DeleteFunc(items, func(it elseItem) bool {
		c, ok := hidden.closed(it.rawHost, it.SessionID)
		return ok && (it.Place == placeEnded || it.pid == c.PID)
	})
}

// ---- the files of a conversation ---------------------------------------------------------------------

// convScript looks at, or moves to the Trash, the files of one conversation on this machine or a host: only
// <projects>/<folder>/<sid>.jsonl and <projects>/<folder>/<sid>, never through a link, by rename only. sid must
// have passed sessIDRe. want: the signature the question was asked about ("" = not compared).
func convScript(sid, mode, want string) string {
	return `[ -n "$ZSH_VERSION" ] && emulate sh; umask 077; s=` + shellQuote(sid) + `; mode=` + shellQuote(mode) + `; want=` + shellQuote(want) + `; ` +
		`d="${TADE_CLAUDE_PROJECTS:-$HOME/.claude/projects}"; sd="${TADE_CLAUDE_SESSIONS:-$HOME/.claude/sessions}"; ` +
		`t="${TADE_TRASH:-$HOME/.Trash}"; t2="${TADE_HOME:-$HOME/.tade}/trash"; ` + convScriptBody
}

const convScriptBody = `fail() { echo "E|$1"; exit 0; }
sig=; n=0
for p in "$d"/*; do
  j="$p/$s.jsonl"; k="$p/$s"
  [ -e "$j" ] || [ -L "$j" ] || [ -e "$k" ] || [ -L "$k" ] || continue
  if [ -L "$p" ] || [ -L "$j" ] || [ -L "$k" ]; then fail link; fi
  if [ -e "$j" ]; then
    [ -f "$j" ] || fail odd
    grep -q '"projectsSession" *: *true' "$j" 2>/dev/null; case $? in 0) fail project;; 1) ;; *) fail unreadable;; esac
    sig="$sig$(stat -c %Y:%s "$j" 2>/dev/null || stat -f %m:%z "$j" 2>/dev/null),"
  fi
  if [ -e "$k" ]; then [ -d "$k" ] || fail odd; fi
  n=$((n+1))
done
[ "$n" -gt 0 ] || fail none
if [ "$mode" = look ]; then echo "S|$sig"; exit 0; fi

# right before moving: no live process may hold the conversation
other=" "
for f in "$sd"/*.json; do
  [ -f "$f" ] || continue; p=${f##*/}; p=${p%.json}; case "$p" in ''|*[!0-9]*) continue;; esac
  kill -0 "$p" 2>/dev/null || ps -p "$p" >/dev/null 2>&1 || continue
  # a zombie (stat Z) has ended: kill -0 still succeeds for it, but it holds nothing. No stat: it may have been
  # collected since the line above, so look again
  if grep -q "\"sessionId\" *: *\"$s\"" "$f"; then case "$(ps -o stat= -p "$p" 2>/dev/null)" in Z*) continue;; "") kill -0 "$p" 2>/dev/null || ps -p "$p" >/dev/null 2>&1 || continue; fail live;; *) fail live;; esac; fi
  other="$other$p "
done
all=$(ps -axww -o pid=,args= 2>/dev/null) || fail ps
[ -n "$all" ] || fail ps
# ( ): zsh runs the last part of a pipeline in the script's own shell
printf '%s\n' "$all" | ( while read -r p a; do
  case "$other" in *" $p "*) continue;; esac
  w=${a%% *}; case "${w##*/}" in tmux*) continue;; esac
  case "$a " in *"--resume $s "*|*"--resume=$s "*|*"--session-id $s "*|*"--session-id=$s "*|*" -r $s "*) exit 1;; esac
done; exit 0 ) || fail live
[ -z "$want" ] || [ "$want" = "$sig" ] || fail changed

dev() { stat -c %d "$1" 2>/dev/null || stat -f %d "$1" 2>/dev/null; }
from=$(dev "$d"); short=$(printf '%.8s' "$s")
newbox() {
  mkdir -p "$1" 2>/dev/null || return 1
  [ "$(dev "$1")" = "$from" ] || return 1
  box="$1/Claude conversation $short"; i=2
  while ! mkdir "$box" 2>/dev/null; do
    { [ -e "$box" ] || [ -L "$box" ]; } || return 1
    [ "$i" -le 999 ] || return 1
    box="$1/Claude conversation $short $i"; i=$((i+1))
  done
  note="$box/Where it was.txt"
  printf '%s\n' "tade moved this Claude conversation here. To put it back, move each file or folder to the place named after it." "" 2>/dev/null >"$note" || return 1
}
fb=0
newbox "$t" || { fb=1; newbox "$t2" || fail trash; }
moved=
back() {
  printf '%s\n' "$moved" | while IFS= read -r p; do
    [ -n "$p" ] || continue; q=${p##*/}
    for x in "$s.jsonl" "$s"; do
      [ -e "$box/$q/$x" ] && [ ! -e "$p/$x" ] && mv "$box/$q/$x" "$p/$x"
    done
  done
}
for p in "$d"/*; do
  [ -e "$p/$s.jsonl" ] || [ -e "$p/$s" ] || continue
  q=${p##*/}
  mkdir "$box/$q" 2>/dev/null || { back; fail "move|$box"; }
  moved="$moved$p
"
  for x in "$s.jsonl" "$s"; do
    [ -e "$p/$x" ] || continue
    [ ! -L "$p/$x" ] || { back; fail link; }
    printf '%s -> %s\n' "$q/$x" "$p/$x" >>"$note"
    mv "$p/$x" "$box/$q/$x" 2>/dev/null || { back; fail "move|$box"; }
  done
done
echo "OK|$fb|$box"`

// runConv runs convScript and turns its answer into the signature (look) or the fallback mark (move).
func runConv(host, sid, mode, want string) (sig string, fallback bool, box string, err error) {
	if !sessIDRe().MatchString(sid) {
		return "", false, "", fmt.Errorf("bad session id; nothing changed")
	}
	if isLocalHost(host) {
		host = ""
	}
	out, err := runOn(host, convScript(sid, mode, want))
	if err != nil {
		return "", false, "", fmt.Errorf("could not reach %s: %v", stopHost(host), err)
	}
	for _, l := range strings.Split(out, "\n") {
		f := strings.SplitN(strings.TrimSpace(l), "|", 3)
		switch {
		case f[0] == "S" && len(f) > 1:
			return f[1], false, "", nil
		case f[0] == "OK" && len(f) == 3:
			return "", f[1] == "1", f[2], nil
		case f[0] == "E" && len(f) > 1:
			return "", false, "", convError(f[1], host)
		}
	}
	return "", false, "", fmt.Errorf("unexpected reply from %s", stopHost(host))
}

var errNothingSaid = errors.New("there is no saved conversation to delete (nothing has been said in it yet); nothing changed")

func convError(code, host string) error {
	where := stopHost(host)
	switch code {
	case "none":
		return errNothingSaid
	case "project":
		return fmt.Errorf("a Claude project runs this one; nothing changed")
	case "live":
		return fmt.Errorf("the conversation is open in a process on %s that tade can not close; nothing was moved", where)
	case "changed":
		return fmt.Errorf("the conversation changed since the question; nothing was moved")
	case "link", "odd":
		return fmt.Errorf("a file of this conversation on %s is a link or not a normal file; tade does not follow it, nothing was moved", where)
	case "unreadable":
		return fmt.Errorf("the conversation on %s can not be read, so tade can not tell whether a Claude project runs it; nothing changed", where)
	case "ps":
		return fmt.Errorf("the processes on %s can not be listed; nothing was moved", where)
	case "trash":
		return fmt.Errorf("neither the Trash nor ~/.tade/trash on %s can be written on the same volume; nothing was moved", where)
	}
	return fmt.Errorf("the files could not be moved on %s; what was moved was put back where possible (see the Trash)", where)
}

// ---- what a row is -----------------------------------------------------------------------------------

type closeType int

const (
	rowOwn closeType = iota // an agent tade started, here or on a host
	rowLinked
	rowConn
	rowElse
)

type closePlan struct {
	typ             closeType
	ref, name       string
	host            string // ssh destination ("" = this machine)
	kind, sid       string
	pid             int // what the question is about: the pane's first process (tade's agents), else the agent's
	proc            int // the agent's own process (0 = none)
	ask, undo, said bool
	question        string
	running, app    bool     // a process runs; it has an entry in the Claude app
	dirty, kept     string   // the worktree with changes; after run, the one that stayed
	why             []string // the reasons to ask, without the wording
	pane            Pane
	stop            *stopPlan
	item            elseItem
}

// claudeState of a running agent: "working", "waiting", "idle" or "unknown".
func closeState(cfg Config, p Pane, proc int, sid string) string {
	if p.Mode == "headless" || p.Mode == "flow" {
		return "working"
	}
	texts, metas := captureBatchMeta([]Pane{p}, 40)
	text, meta := texts[p.key()], metas[p.key()]
	screen := classifyAt(text, cfg.Agents[p.Kind], false, curInfo{Known: meta.Known, Idx: meta.CurIdx})
	_, _, box := claudeBox(strings.Split(text, "\n"))
	status, ended, open := "", false, false
	if p.Kind == "claude" && proc > 0 {
		if e, err := readSessionOn(p.Host, proc); err == nil {
			status = e.sf.Status
		}
		if isLocalHost(p.Host) && sid != "" {
			ended, open = reduceState(transcriptMarks(sid))
		}
	}
	switch {
	case screen == Waiting || status == "waiting" || ended && open:
		return "waiting"
	case screen == Working || status == "busy" && !ended || meta.RepliedM > 0 && nowMs()-meta.RepliedM < replySuppress.Milliseconds():
		return "working"
	case text == "" && !meta.Known && status == "":
		return "unknown"
	case p.Kind != "claude" || box || status != "":
		return "idle"
	}
	return "unknown"
}

// paneProc is the agent's own process under the pane's first one (0 = none or not to be told apart).
func paneProc(p Pane) int {
	out, err := runOn(p.Host, `echo "U|$(id -u)"; ps -axww -o pid=,ppid=,uid=,args= 2>/dev/null`)
	if err != nil {
		return 0
	}
	pp := parsePaneProcs(out, p.ID)
	pp.panePID = p.PID
	proc, _, ok := agentProc(p.Kind, pp)
	if !ok || proc.uid != pp.uid {
		return 0
	}
	return proc.pid
}

// ownConversation is the conversation of an agent tade started and the process that holds it.
func ownConversation(p Pane) (sid string, proc int, bridge bool) {
	if !p.Dead {
		if isLocalHost(p.Host) {
			var td histTade
			var at int64
			for i, e := range readLocalSessions() {
				if i == 0 {
					td = histLocalTade()
				}
				if name, ok := td.agent(e.sf.Pid); e.alive && ok && name == p.Name && isInteractive(e.sf) && e.sf.Entrypoint != "sdk-cli" && (proc == 0 || e.sf.UpdatedAt > at) {
					sid, proc, at, bridge = e.sf.SessionID, e.sf.Pid, e.sf.UpdatedAt, e.sf.BridgeSessionID != ""
				}
			}
		}
		if proc == 0 {
			proc = paneProc(p)
			if e, err := readSessionOn(p.Host, proc); proc > 0 && err == nil {
				sid, bridge = e.sf.SessionID, e.sf.BridgeSessionID != ""
			}
		}
	}
	if sid == "" {
		if !p.Ext {
			sid = paneMarks()[p.ID].sid
		} else if out, err := runOn(p.Host, p.tmuxCmd("display-message", "-p", "-t", p.ID, "#{@tade_sid}")); err == nil {
			sid = strings.TrimSpace(out)
		}
	}
	if !sessIDRe().MatchString(sid) || p.Kind != "claude" {
		sid = ""
	}
	return sid, proc, bridge
}

// dirtyTree is the agent's worktree when it holds work (or git can not tell).
func dirtyTree(p Pane) string {
	if p.Tree == "" || p.Ext {
		return ""
	}
	if _, err := os.Stat(p.Tree); err != nil {
		return ""
	}
	if out, err := git(p.Tree, "status", "--porcelain", "--untracked-files=normal"); err == nil && strings.TrimSpace(out) == "" {
		return ""
	}
	return p.Tree
}

func closeQ(name string) string { return "“" + name + "”" }

func keptNote(tree string) string {
	if tree == "" {
		return ""
	}
	return " Its folder with uncommitted changes stays: " + tree + "."
}

const noReopen = "tade can not reopen this conversation yet."

var errCloseSelf = errors.New("cannot close the session that runs this command")

func planOwn(cfg Config, p Pane) (*closePlan, error) {
	c := &closePlan{typ: rowOwn, ref: p.Name, name: shownName(p), host: p.Host, kind: p.Kind, pane: p, pid: p.PID, running: !p.Dead}
	if isLocalHost(p.Host) && !p.Dead && localAncestors()[p.PID] {
		return nil, errCloseSelf
	}
	var bridge bool
	c.sid, c.proc, bridge = ownConversation(p)
	_, phone := phoneRecord(c.sid)
	c.app = c.sid != "" && (bridge || phone)
	if c.sid != "" {
		has, err := hasTranscriptOn(p.Host, c.sid)
		if err != nil {
			return nil, fmt.Errorf("could not check the conversation on %s: %v; nothing changed", stopHost(p.Host), err)
		}
		c.said = has
	}
	c.dirty = dirtyTree(p)
	state := "ended"
	if !p.Dead {
		state = closeState(cfg, p, c.proc, c.sid)
	}
	if state == "working" || state == "waiting" || state == "unknown" {
		c.why = append(c.why, state)
	}
	if c.dirty != "" {
		c.why = append(c.why, "changes in "+c.dirty)
	}
	q := ""
	switch state {
	case "working":
		q = closeQ(c.name) + " is working."
	case "waiting":
		q = closeQ(c.name) + " is waiting for you."
	case "unknown":
		q = "tade can not tell what " + closeQ(c.name) + " is doing."
	}
	switch {
	case p.Kind != "claude" && !p.Dead:
		if q == "" {
			q = "Close " + closeQ(c.name) + "? " + noReopen
		} else {
			q += " " + noReopen + " Close it anyway?"
		}
	case q != "":
		q += " Close it anyway?"
	case c.dirty != "":
		q = "Close " + closeQ(c.name) + "?"
	}
	if q != "" {
		c.ask, c.question = true, q+keptNote(c.dirty)
	}
	// a clean worktree goes with the agent, and with it the folder to continue in
	gone := p.Tree != "" && c.dirty == "" && (p.Dir == p.Tree || strings.HasPrefix(p.Dir, p.Tree+string(filepath.Separator)))
	c.undo = c.said && p.Mode != "headless" && p.Mode != "flow" && !gone && preflight(p.Host, p.Dir) == nil
	return c, nil
}

func planLinked(cfg Config, p Pane) (*closePlan, error) {
	pl, err := prepareStop(p)
	if err != nil {
		return nil, err
	}
	c := &closePlan{typ: rowLinked, ref: p.Name, name: shownName(p), host: p.Host, kind: p.Kind, pane: p, stop: pl,
		pid: pl.proc.pid, proc: pl.proc.pid, running: true, ask: true}
	if isLocalHost(p.Host) && localAncestors()[c.pid] {
		return nil, errCloseSelf
	}
	where := stopHost(p.Host)
	if pl.server {
		c.typ = rowConn
		c.why = pl.names
		if !pl.known {
			c.why = []string{"conversations unknown"}
		}
		q := fmt.Sprintf("Disconnect %s on %s?", closeQ(c.name), where)
		switch n := len(pl.names); {
		case !pl.known:
			q += " Conversations running through it end too."
		case n == 1:
			q += " 1 conversation running through it ends too: " + pl.names[0] + "."
		case n > 1:
			q += fmt.Sprintf(" %d conversations running through it end too: %s.", n, strings.Join(pl.names, ", "))
		}
		c.question = q + " Your phone and Claude projects can not start new ones there until `claude remote-control` runs again."
		return c, nil
	}
	if p.Kind == "claude" {
		if e, err := readSessionOn(p.Host, c.pid); err == nil && sessIDRe().MatchString(e.sf.SessionID) {
			c.sid, c.app = e.sf.SessionID, e.sf.BridgeSessionID != ""
			_, _, _, err := runConv(p.Host, c.sid, "look", "")
			if err != nil && !errors.Is(err, errNothingSaid) {
				return nil, err
			}
			c.said = err == nil
		}
	}
	q := fmt.Sprintf("Close %s on %s? tade did not start it. The copy in the other window ends.", closeQ(c.name), where)
	state := closeState(cfg, p, c.pid, c.sid)
	if state == "working" || state == "waiting" {
		c.why = []string{state}
	}
	switch state {
	case "working":
		q += " Its current work is interrupted."
	case "waiting":
		q += " It is waiting for you."
	}
	switch {
	case p.Kind != "claude":
		q += " " + noReopen
	case c.said:
		q += " The conversation is saved; you can continue it from Past conversations."
	}
	c.question = q
	return c, nil
}

// elseName is the large text of an Elsewhere row in the Mac app (ElsewhereSession.shownName).
func elseName(it elseItem) string {
	switch {
	case it.AutoName && it.Title != "":
		return it.Title
	case it.Name != "":
		return it.Name
	case it.Cwd != "":
		return path.Base(it.Cwd)
	}
	return it.Ref
}

func planElse(it elseItem) (*closePlan, error) {
	if it.projectsGroup() {
		return nil, fmt.Errorf("%s Nothing changed (`tade hide %s` removes it from the list)", claudeWhy(it.Project, ""), it.Ref)
	}
	c := &closePlan{typ: rowElse, ref: it.Ref, name: elseName(it), host: it.rawHost, kind: it.Kind, sid: it.SessionID, pid: it.pid,
		item: it, running: it.Place != placeEnded, app: it.URL != ""}
	if !sessIDRe().MatchString(c.sid) {
		c.sid = ""
	}
	if c.sid != "" {
		has, err := hasTranscriptOn(it.rawHost, c.sid)
		if err != nil {
			return nil, fmt.Errorf("could not check the conversation on %s: %v; nothing changed", stopHost(it.rawHost), err)
		}
		c.said = has
	}
	if !c.running {
		return c, nil
	}
	if err := stoppable(it); err != nil {
		return nil, err
	}
	if isLocalHost(it.rawHost) && localAncestors()[it.pid] {
		return nil, errCloseSelf
	}
	c.proc, c.ask = it.pid, true
	copyIn := "The copy in the other window ends."
	switch it.Place {
	case placeApp:
		copyIn = "The copy the Claude app uses ends."
	case placeDesktop:
		copyIn = "The copy in Claude desktop ends."
	}
	q := fmt.Sprintf("Close %s on %s? tade did not start it. %s", closeQ(c.name), stopHost(it.rawHost), copyIn)
	if it.Working {
		q += " Its current work is interrupted."
		c.why = []string{"working"}
	}
	if c.said {
		q += " The conversation is saved; you can continue it from Past conversations."
	}
	c.question = q
	return c, nil
}

func planPane(cfg Config, p Pane) (*closePlan, error) {
	if p.Ext && !p.Owned {
		return planLinked(cfg, p)
	}
	return planOwn(cfg, p)
}

// planClose finds the row of ref and says what closing it would do. It changes nothing.
func planClose(cfg Config, ref, hostFlag string) (*closePlan, error) {
	if p, ok := findAgent(ref); ok {
		return planPane(cfg, p)
	}
	it, err := findElsewhere(ref, hostFlag)
	if errors.Is(err, errNoSuchElse) {
		return nil, fmt.Errorf("no such agent or conversation %q; nothing changed", ref)
	} else if err != nil {
		return nil, err
	}
	return planElse(it)
}

// ---- closing ----------------------------------------------------------------------------------------

// dropViewer kills the pane that mirrors an external session.
func dropViewer(p Pane) {
	if !p.Ext {
		return
	}
	if v := viewerFor(p); v != "" {
		if stagePane() == v {
			if w := welcomePane(); w != "" {
				_ = show(w, false)
			}
		}
		_, _ = tmux("kill-pane", "-t", v)
	}
}

// killOwn removes the pane (or host session) of an agent tade started. kept: its worktree that stays.
func killOwn(p Pane) (kept string, err error) {
	if p.Ext {
		dropViewer(p)
		if err = killRemote(p); err != nil {
			// the session may have ended with its process: that is what was asked for
			if out, e := runOn(p.Host, p.tmuxCmd("has-session", "-t", "="+p.Session)+" 2>/dev/null || echo gone"); e == nil && strings.TrimSpace(out) == "gone" {
				err = nil
			}
		}
		return "", err
	}
	err = killAgent(p)
	var k *keptTree
	if errors.As(err, &k) {
		return k.tree, nil
	}
	return "", err
}

func (c *closePlan) record() hiddenEnt {
	e := hiddenEnt{Host: c.host, SID: c.sid, PID: c.proc, Name: c.ref}
	if c.proc == 0 {
		e.PID = c.pid
	}
	if c.typ == rowOwn {
		e.Tree, e.Project = c.pane.Tree, c.pane.Project
	}
	return e
}

// run closes the row and returns the sentence to show.
func (c *closePlan) run() (string, error) {
	still := ""
	switch c.typ {
	case rowOwn:
		if c.sid != "" && c.pane.ID != "" && !c.pane.Ext && paneMarks()[c.pane.ID].phone {
			recordPhone(c.sid, phoneName(c.sid, c.name))
		}
		var err error
		if c.kept, err = killOwn(c.pane); err != nil {
			return "", err
		}
		if c.proc > 0 && waitGone(c.host, c.proc) != nil {
			still, c.undo = fmt.Sprintf(" Its process is still running (pid %d).", c.proc), false
		}
	case rowLinked, rowConn:
		if err := runStop(c.stop); err != nil {
			return "", err
		}
		dropViewer(c.pane)
	case rowElse:
		if c.running {
			if err := stopElse(c.item); err != nil {
				return "", err
			}
		}
	}
	if c.sid != "" { // its process may leave a session file that lists it as ended
		addClosed(c.record())
	}
	msg := "Closed " + closeQ(c.name) + "."
	switch {
	case c.typ == rowConn:
		msg = "Disconnected " + closeQ(c.name) + "."
	case c.said:
		msg += " It is in Past conversations."
	case c.sid != "":
		msg += " Nothing had been said in it."
	}
	return msg + keptNote(c.kept) + still, nil
}

// covers reports whether a yes to the question of c is also a yes to closing what now describes: the same
// process and conversation, and no new reason to ask.
func (c *closePlan) covers(now *closePlan) bool {
	return now.typ == c.typ && now.pid == c.pid && now.sid == c.sid &&
		!slices.ContainsFunc(now.why, func(w string) bool { return !slices.Contains(c.why, w) })
}

func changedSince(ref string) error {
	return fmt.Errorf("%s changed since the question; nothing changed", ref)
}

func printJSON(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func doneJSON(msg, sid, host string, undo bool) {
	printJSON(map[string]any{"done": true, "message": msg, "session_id": sid, "host": hostLabel(host), "undo": undo})
}

// cmdClose is `tade close <ref> [--yes] [--pid N] [--json]`.
func cmdClose(cfg Config, f flags) int {
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade close <agent|ref> [--yes] [--pid N] [--json]  (one at a time)"))
	}
	c, err := planClose(cfg, f.pos[0], f.get("host"))
	if err != nil {
		return die(err)
	}
	want := f.get("pid")
	if !f.on("yes") {
		if f.on("json") {
			printJSON(map[string]any{"ref": c.ref, "pid": c.pid, "ask": c.ask, "question": c.question, "undo": c.undo,
				"session_id": c.sid, "host": hostLabel(c.host), "name": c.name})
			return 0
		}
		yes := "tade close " + c.ref + " --yes"
		if c.ask {
			fmt.Println(c.question)
			yes += " --pid " + strconv.Itoa(c.pid)
		}
		fmt.Println("Nothing was changed. To do it:", yes)
		return 0
	}
	if want != "" && want != strconv.Itoa(c.pid) {
		return die(changedSince(c.ref))
	}
	if want == "" && c.ask {
		return die(fmt.Errorf("%s Nothing changed (to do it: tade close %s --yes --pid %d)", c.question, c.ref, c.pid))
	}
	msg, err := c.run()
	if err != nil {
		return die(err)
	}
	if f.on("json") {
		doneJSON(msg, c.sid, c.host, c.undo)
		return 0
	}
	fmt.Println(msg)
	return 0
}

// ---- deleting ---------------------------------------------------------------------------------------

type deletePlan struct {
	row             *closePlan // nil: no row holds the conversation
	ref, name       string
	host, sid       string
	title, question string
	pid             int // of the running row, else 0
	ask             bool
	sig             string
}

// deleteRow finds the conversation of target and the row that holds it.
func deleteRow(cfg Config, target, hostFlag string) (d *deletePlan, err error) {
	d = &deletePlan{ref: target}
	p, isAgent := findAgent(target)
	var it elseItem
	ierr := errNoSuchElse
	if !isAgent && !sessIDRe().MatchString(target) {
		if it, ierr = findElsewhere(target, hostFlag); ierr != nil && !errors.Is(ierr, errNoSuchElse) {
			return nil, ierr
		}
	}
	switch {
	case isAgent:
		d.row, err = planPane(cfg, p)
	case ierr == nil:
		d.row, err = planElse(it)
	default: // a session id (or its start), as Past conversations has it
		h, err := findHistory(target, hostFlag)
		if err != nil {
			return nil, fmt.Errorf("%v; nothing changed", err)
		}
		h.confirmAlive()
		d.sid, d.host, d.title = h.SessionID, h.rawHost, h.Title
		switch {
		case h.Alive && h.InTade:
			name := h.LiveRef
			if !isLocalHost(h.rawHost) {
				name = hostLabel(h.rawHost) + "/" + name
			}
			q, ok := findAgent(name)
			if !ok {
				return nil, fmt.Errorf("the conversation is open in %s, which tade can not find; nothing changed", name)
			}
			if d.row, err = planPane(cfg, q); err != nil {
				return nil, err
			}
		case h.Alive:
			for _, x := range gatherElsewhere(hostLabel(h.rawHost)) {
				if x.SessionID == h.SessionID && x.rawHost == h.rawHost {
					if d.row, err = planElse(x); err != nil {
						return nil, err
					}
					break
				}
			}
			if d.row == nil {
				return nil, convError("live", h.rawHost)
			}
		case isLocalHost(h.rawHost):
			if q, ok := finishedAgent(h.SessionID); ok {
				if d.row, err = planOwn(cfg, q); err != nil {
					return nil, err
				}
			}
		}
		if d.row != nil && d.row.sid != d.sid {
			return nil, changedSince(target)
		}
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	c := d.row
	switch {
	case c.kind != "claude" || c.typ == rowConn:
		return nil, fmt.Errorf("tade can only delete Claude conversations; nothing changed")
	case c.sid == "":
		return nil, errNothingSaid
	}
	d.sid, d.host = c.sid, c.host
	return d, nil
}

// planDelete says what deleting target would do. It changes nothing.
func planDelete(cfg Config, target, hostFlag string) (*deletePlan, error) {
	d, err := deleteRow(cfg, target, hostFlag)
	if err != nil {
		return nil, err
	}
	if d.sig, _, _, err = runConv(d.host, d.sid, "look", ""); err != nil {
		return nil, err
	}
	d.name = shortSID(d.sid)
	_, app := phoneRecord(d.sid)
	running := false
	if c := d.row; c != nil {
		d.ref, d.name, running, app = c.ref, c.name, c.running, app || c.app
		if running {
			d.pid, d.ask = c.pid, c.ask
		}
	}
	// asked from a row: name it as the row does; asked by session id, d.title already holds what Past conversations lists
	if c := d.row; c != nil && d.title == "" {
		d.title = c.name
	}
	if d.title == "" {
		host := d.host
		if isLocalHost(host) {
			host = "local"
		}
		if h, err := findHistory(d.sid, host); err == nil {
			d.title = h.Title
		}
	}
	if d.title == "" {
		d.title = d.name
	}
	q := "Delete the conversation " + closeQ(d.title) + "? "
	switch {
	case running && d.row.typ == rowOwn:
		q += "The agent closes and the conversation moves to the Trash on " + stopHost(d.host) + "."
	case running:
		q += "It closes where it is open now and moves to the Trash on " + stopHost(d.host) + "."
	default:
		q += "The conversation moves to the Trash on " + stopHost(d.host) + "."
	}
	if app {
		q += " Its entry in the Claude app stays; delete that one there."
	}
	d.question = q
	return d, nil
}

// What the delete questions were asked about, so that --pid can tell that the conversation changed since.
type askedEnt struct {
	SID string `json:"sid"`
	Ref string `json:"ref"`
	PID int    `json:"pid"`
	Sig string `json:"sig"`
}

func askedPath() string { return filepath.Join(homeDir(), "asked.json") }

func loadAsked() (as []askedEnt) {
	b, err := os.ReadFile(askedPath())
	if err == nil {
		_ = json.Unmarshal(b, &as)
	}
	return as
}

func noteAsked(a askedEnt) {
	as := slices.DeleteFunc(loadAsked(), func(x askedEnt) bool { return x.Ref == a.Ref })
	as = append(as, a)
	b, _ := json.Marshal(as[max(0, len(as)-20):])
	_ = os.MkdirAll(homeDir(), 0o700)
	_ = os.WriteFile(askedPath(), b, 0o600)
}

// since refuses when the answer is about something else than what is there now.
func (d *deletePlan) since(want string) error {
	if want != strconv.Itoa(d.pid) {
		return changedSince(d.ref)
	}
	for _, a := range loadAsked() {
		if a.Ref == d.ref && (a.SID != d.sid || a.PID != d.pid || d.pid == 0 && a.Sig != d.sig) {
			return changedSince(d.ref)
		}
	}
	return nil
}

// closeForDelete ends what holds the conversation and waits until the process is gone.
func closeForDelete(c *closePlan) (kept string, err error) {
	if c.typ != rowOwn {
		_, err := c.run()
		return "", err
	}
	still := fmt.Errorf("%s is still running (pid %d) or can not be checked; tade does not force it, nothing was moved", c.name, c.proc)
	if c.running && c.proc > 0 {
		if err := termOn(c.host, c.proc); err != nil {
			return "", fmt.Errorf("could not close pid %d: %v; nothing was moved", c.proc, err)
		}
		if waitGone(c.host, c.proc) != nil {
			return "", still
		}
	}
	// the pane may have ended with its process
	if kept, err = killOwn(c.pane); err != nil && !c.pane.Ext {
		if _, there := findAgent(c.ref); !there {
			err = nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("%v; nothing was moved", err)
	}
	if c.running && c.proc == 0 && waitGone(c.host, c.pane.PID) != nil {
		return "", fmt.Errorf("%s is still running (pid %d) or can not be checked; nothing was moved", c.name, c.pane.PID)
	}
	return kept, nil
}

func (d *deletePlan) run() (string, error) {
	kept, closed, want := "", "", d.sig
	if c := d.row; c != nil {
		var err error
		if kept, err = closeForDelete(c); err != nil {
			return "", err
		}
		if c.running {
			closed, want = d.name+" is closed, but: ", ""
		}
	}
	_, fallback, box, err := runConv(d.host, d.sid, "move", want)
	if err != nil {
		return "", fmt.Errorf("%s%w", closed, err)
	}
	e := hiddenEnt{Host: d.host, SID: d.sid, Name: d.ref}
	if d.row != nil {
		e = d.row.record()
		e.SID = d.sid
	}
	addClosed(e)
	msg := "Moved " + closeQ(d.title) + " to the Trash on " + stopHost(d.host) + "."
	if fallback {
		msg = "Moved " + closeQ(d.title) + " to " + box + " on " + stopHost(d.host) + ": the Trash could not be written."
	}
	return msg + keptNote(kept), nil
}

// cmdDelete is `tade delete <ref|session id> [--host H] [--yes] [--pid N] [--json]`.
func cmdDelete(cfg Config, f flags) int {
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade delete <agent|ref|session id> [--host H] [--yes] [--pid N] [--json]  (one at a time)"))
	}
	d, err := planDelete(cfg, f.pos[0], f.get("host"))
	if err != nil {
		return die(err)
	}
	want := f.get("pid")
	if !f.on("yes") {
		noteAsked(askedEnt{SID: d.sid, Ref: d.ref, PID: d.pid, Sig: d.sig})
		if f.on("json") {
			printJSON(map[string]any{"ref": d.ref, "pid": d.pid, "ask": true, "question": d.question, "undo": false,
				"session_id": d.sid, "host": hostLabel(d.host), "name": d.name, "title": d.title})
			return 0
		}
		fmt.Println(d.question)
		fmt.Printf("Nothing was changed. To do it: tade delete %s --yes --pid %d\n", d.ref, d.pid)
		return 0
	}
	if want != "" {
		if err := d.since(want); err != nil {
			return die(err)
		}
	} else if d.ask {
		return die(fmt.Errorf("%s Nothing changed (to do it: tade delete %s --yes --pid %d)", d.question, d.ref, d.pid))
	}
	msg, err := d.run()
	if err != nil {
		return die(err)
	}
	if f.on("json") {
		doneJSON(msg, d.sid, d.host, false)
		return 0
	}
	fmt.Println(msg)
	return 0
}
