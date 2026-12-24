package main

// F3 — save/restore the set of agents; F2 — wall (everything on one screen).

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type savedAgent struct {
	Name     string `json:"name"`
	Agent    string `json:"agent"`
	Model    string `json:"model"`
	Role     string `json:"role"`
	Dir      string `json:"dir"`
	Worktree string `json:"worktree,omitempty"`
	Project  string `json:"project"`
	Pin      bool   `json:"pin"`
	Phone    bool   `json:"phone,omitempty"` // started with --remote-control (AC-ONEROW)
	// SessionID is the Claude conversation, when known: restore resumes exactly that one.
	SessionID string `json:"session_id,omitempty"`
}

type savedSession struct {
	Version int          `json:"version"`
	Saved   int64        `json:"saved"`
	Agents  []savedAgent `json:"agents"`
}

func sessionPath() string { return filepath.Join(homeDir(), "session.json") }

// collectSession snapshots the live interactive tade agents (never linked sessions).
func collectSession() ([]savedAgent, bool) {
	as, err := agents()
	if err != nil {
		return nil, false
	}
	syncSessionIDs() // after /clear the running process names another conversation
	marks := paneMarks()
	out := []savedAgent{}
	for _, a := range as {
		if a.Ext || a.Dead || a.Mode != "interactive" || a.Kind == "" || a.Kind == "link" {
			continue
		}
		m := paneMark{}
		if a.Kind == "claude" {
			m = marks[a.ID]
		}
		out = append(out, savedAgent{a.Name, a.Kind, a.Model, a.Role, a.Dir, a.Tree, a.Project, a.Pinned, m.phone, m.sid})
	}
	return out, true
}

// paneMark is what tade noted on a pane about its Claude conversation.
type paneMark struct {
	sid         string
	dead, phone bool
}

// paneMarks reads them for all panes, by pane id.
func paneMarks() map[string]paneMark {
	out, _ := tmux("list-panes", "-a", "-F", "#{pane_id}"+sep+"#{@tade_sid}"+sep+"#{pane_dead}"+sep+"#{@tade_phone}")
	m := map[string]paneMark{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Split(l, sep); len(f) == 4 {
			m[f[0]] = paneMark{sid: f[1], dead: f[2] == "1", phone: f[3] == "1"}
		}
	}
	return m
}

// syncSessionIDs notes on each running Claude agent the conversation its process holds now, as named by Claude's
// own session file. The note stays on the pane after the agent ends.
func syncSessionIDs() {
	var es []sessEntry
	for _, e := range readLocalSessions() {
		if e.alive && isInteractive(e.sf) && e.sf.Entrypoint != "sdk-cli" && sessIDRe().MatchString(e.sf.SessionID) {
			es = append(es, e)
		}
	}
	if len(es) == 0 {
		return
	}
	as, err := agents()
	if err != nil {
		return
	}
	panes := map[string]string{} // name -> pane id
	for _, a := range as {
		if !a.Ext && !a.Dead && a.Kind == "claude" && a.Mode == "interactive" {
			panes[a.Name] = a.ID
		}
	}
	if len(panes) == 0 {
		return
	}
	td := histLocalTade()
	newest := map[string]sessFile{} // by agent name
	for _, e := range es {
		if name, ok := td.agent(e.sf.Pid); ok && panes[name] != "" && (newest[name].Pid == 0 || e.sf.UpdatedAt > newest[name].UpdatedAt) {
			newest[name] = e.sf
		}
	}
	marks := paneMarks()
	for name, sf := range newest {
		id := panes[name]
		if marks[id].sid == sf.SessionID {
			continue
		}
		setPaneOpt(id, "sid", sf.SessionID)
		if marks[id].phone {
			recordPhone(sf.SessionID, name)
		}
	}
}

// finishedAgent is the listed agent that held conversation sid and whose process has ended.
func finishedAgent(sid string) (Pane, bool) {
	if sid == "" {
		return Pane{}, false
	}
	marks := paneMarks()
	as, _ := agents()
	for _, a := range as {
		if m := marks[a.ID]; !a.Ext && a.Dead && a.Kind == "claude" && a.Mode == "interactive" && m.dead && m.sid == sid {
			return a, true
		}
	}
	return Pane{}, false
}

func writeSession(as []savedAgent) error {
	_ = os.MkdirAll(homeDir(), 0o700)
	b, _ := json.MarshalIndent(savedSession{1, time.Now().Unix(), as}, "", "  ")
	if old, err := os.ReadFile(sessionPath()); err == nil { // keep one generation: a crash + `tade new` must not erase it
		_ = os.WriteFile(sessionPath()+".bak", old, 0o600)
	}
	tmp := sessionPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, sessionPath())
}

// autosaveSession is called after every new/kill; failures never block the user.
func autosaveSession() {
	if as, ok := collectSession(); ok {
		_ = writeSession(as)
	}
}

func cmdSave() int {
	as, ok := collectSession()
	if !ok {
		return die(fmt.Errorf("tade server not running"))
	}
	if err := writeSession(as); err != nil {
		return die(err)
	}
	fmt.Printf("saved %d agents → %s\n", len(as), sessionPath())
	return 0
}

func loadSession() (savedSession, error) {
	var s savedSession
	b, err := os.ReadFile(sessionPath())
	if err != nil {
		return s, fmt.Errorf("no saved session (%s) — run `tade save` first", sessionPath())
	}
	return s, json.Unmarshal(b, &s)
}

func localAgentExists(name string) bool {
	as, _ := agents()
	for _, a := range as {
		if a.Name == name && !a.Dead {
			return true
		}
	}
	return false
}

func cmdRestore(cfg Config) int {
	s, err := loadSession()
	if err != nil {
		return die(err)
	}
	if err := ensureServer(cfg, cwd()); err != nil {
		return die(err)
	}
	n, bad := 0, 0
	for _, a := range s.Agents {
		if localAgentExists(a.Name) {
			fmt.Printf("  · %s already running\n", a.Name)
			continue
		}
		if err := restoreOne(cfg, a); err != nil {
			fmt.Fprintf(os.Stderr, "  ✗ %s: %v\n", a.Name, err)
			bad++
			continue
		}
		fmt.Printf("  ✓ %s (%s) %s\n", a.Name, a.Agent, a.Dir)
		n++
	}
	fmt.Printf("restored %d agents\n", n)
	autosaveSession()
	return boolExit(bad == 0)
}

// restoreOne respawns one agent where it was; worktrees that still exist are reused.
func restoreOne(cfg Config, a savedAgent) error {
	if _, ok := cfg.Agents[a.Agent]; !ok {
		return fmt.Errorf("unknown agent %q", a.Agent)
	}
	dir, tree := a.Dir, a.Worktree
	if tree != "" {
		if _, err := os.Stat(tree); err != nil {
			t, err := makeWorktree(a.Project, a.Name, "tade/"+a.Name+"-"+stamp())
			if err != nil {
				return err
			}
			dir, tree = t, t
		}
	}
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("directory %s is gone", dir)
	}
	project := a.Project
	if project == "" {
		project = gitRoot(dir)
	}
	argv := cfg.InteractiveArgv(a.Agent, a.Model, peerProtocol(a.Name), false)
	sid := ""
	if a.Agent == "claude" {
		if a.Phone {
			argv = phoneArgv(argv, len(cfg.Agents[a.Agent].Cmd), a.Name)
		}
		// a configured command that already picks a conversation is left as it was
		if _, free := withSessionID(argv); free != "" && sessIDRe().MatchString(a.SessionID) {
			sid = a.SessionID
			has, err := hasTranscriptOn("", sid)
			if err != nil {
				return err
			}
			if has {
				argv = append(argv, "--resume", sid)
			} else { // nothing was said yet: nothing to resume, and --continue could pick another one
				argv = append(argv, "--session-id", sid)
			}
		} else {
			argv = append(argv, "--continue")
		}
	}
	id, err := spawn(SpawnOpts{Name: a.Name, Kind: a.Agent, Role: a.Role, Model: a.Model, Dir: dir, Project: project,
		Mode: "interactive", Tree: tree, Argv: argv, Sid: sid})
	if err != nil {
		return err
	}
	if a.Phone {
		recordPhone(sid, a.Name)
	}
	if a.Pin {
		setPaneOpt(id, "pin", "1")
	}
	return nil
}

// ---- wall ----

const wallSession = "_wall"

// wallViewerArgv attaches read-only (-r) to a linked session; unlike the stage viewer it does not
// even select a pane in the user's session.
func wallViewerArgv(p Pane) []string {
	target := p.Session + ":" + strings.SplitN(p.Window, ".", 2)[0]
	att := p.tmuxCmd("attach", "-r", "-t", target)
	if p.Host == "" {
		return []string{"sh", "-c", pathFix + "unset TMUX; exec " + att}
	}
	return append([]string{"ssh", "-t"}, sshArgs(p.Host, pathFix+"exec "+att)...)
}

// wallArgv: linked → read-only attach; tade agents → a read-only capture loop (the live pane stays
// where it is, so it can also be on the stage).
func wallArgv(p Pane) []string {
	if p.Ext {
		return wallViewerArgv(p)
	}
	script := `unset TMUX; printf '\033[?7l\033[2J'; while :; do n=$(tput lines 2>/dev/null || echo 24); printf '\033[H'; ` +
		`tmux -L ` + shellQuote(socket()) + ` capture-pane -p -e -t ` + shellQuote(p.ID) + ` 2>/dev/null | tail -n $((n-2)); printf '\033[J'; sleep 1; done`
	return []string{"sh", "-c", script}
}

func cmdWall(cfg Config, f flags) int {
	if err := ensureServer(cfg, cwd()); err != nil {
		return die(err)
	}
	var ps []Pane
	switch h := f.get("host"); h {
	case "":
		as, _ := agents()
		ps = append(as, discoverAll(false)...)
	case "local":
		as, _ := agents()
		ps = as
		for _, p := range discoverAll(false) {
			if p.Host == "" {
				ps = append(ps, p)
			}
		}
	default:
		ps, _ = discover(normalizeHost(h), false)
	}
	if len(ps) == 0 {
		return die(fmt.Errorf("no agents to show"))
	}
	_, _ = tmux("kill-session", "-t", wallSession)
	target := wallSession + ":wall"
	for i, p := range ps {
		var id string
		var err error
		if i == 0 {
			id, err = tmux(append([]string{"new-session", "-d", "-P", "-F", "#{pane_id}", "-s", wallSession, "-n", "wall",
				"-x", "220", "-y", "55"}, wallArgv(p)...)...)
		} else {
			id, err = tmux(append([]string{"split-window", "-d", "-P", "-F", "#{pane_id}", "-t", target}, wallArgv(p)...)...)
			if err == nil {
				_, _ = tmux("select-layout", "-t", target, "tiled")
			}
		}
		if err != nil {
			_, _ = tmux("kill-session", "-t", wallSession)
			return die(fmt.Errorf("wall: %v (too many agents for one screen? try --host)", err))
		}
		setPaneOpt(id, "kind", "wall")
		_, _ = tmux("select-pane", "-t", id, "-T", p.Name)
	}
	_, _ = tmux("select-layout", "-t", target, "tiled")
	_, _ = tmux("set-option", "-w", "-t", target, "pane-border-status", "top")
	_, _ = tmux("set-option", "-w", "-t", target, "pane-border-format", " #{pane_title} ")
	fmt.Printf("wall: %d panes in %s\n", len(ps), target)
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		if insideTade() {
			_, _ = tmux("switch-client", "-t", target)
		} else if tm, err := exec.LookPath("tmux"); err == nil {
			_ = syscall.Exec(tm, []string{"tmux", "-u", "-L", socket(), "attach", "-t", target}, cleanTmuxEnv())
		}
	}
	return 0
}
