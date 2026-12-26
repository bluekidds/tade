// tade — a tiny tmux-native Agent Development Environment.
// One static Go binary, zero third-party dependencies.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var version = "0.2.0"

// flagRe is what a flag looks like; anything else that starts with a dash ("- first item") is text.
var flagRe = lazyRe(`(?s)^--?[A-Za-z][A-Za-z0-9-]*(=.*)?$`)

// flags: tiny parser that allows flags anywhere among positionals.
type flags struct {
	pos  []string
	vals map[string]string
}

var boolFlags = map[string]bool{"json": true, "yolo": true, "bg": true, "worktree": true, "w": true, "all": true,
	"follow": true, "focus": true, "fg": true, "ansi": true, "help": true, "h": true, "p": false,
	"once": true, "push": true, "force": true, "public": true, "test": true, "watch": true, "raw": true, "wait": true, "print": true, "summary": true, "recent": true, "yes": true, "phone": true, "project": true, "linked": true, "list": true}

func parse(args []string) flags {
	f := flags{vals: map[string]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			f.pos = append(f.pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && flagRe().MatchString(a) {
			k := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(k, '='); eq >= 0 {
				f.vals[k[:eq]] = k[eq+1:]
				continue
			}
			if boolFlags[k] {
				f.vals[k] = "1"
				continue
			}
			if i+1 < len(args) {
				f.vals[k] = args[i+1]
				i++
				continue
			}
			f.vals[k] = "1"
			continue
		}
		f.pos = append(f.pos, a)
	}
	return f
}

func (f flags) get(k ...string) string {
	for _, x := range k {
		if v, ok := f.vals[x]; ok {
			return v
		}
	}
	return ""
}
func (f flags) on(k ...string) bool { return f.get(k...) == "1" }

func cwd() string { d, _ := os.Getwd(); return d }

func gitRoot(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return dir
	}
	return strings.TrimSpace(string(out))
}

func absDir(d string) string {
	if d == "" {
		return cwd()
	}
	if d == "~" {
		d, _ = os.UserHomeDir()
	}
	if strings.HasPrefix(d, "~/") {
		h, _ := os.UserHomeDir()
		d = filepath.Join(h, d[2:])
	}
	a, _ := filepath.Abs(d)
	return a
}

// newAgent launches an interactive agent pane (optionally in its own git worktree).
func newAgent(cfg Config, target, name, dir, model string, worktree, yolo bool, phone ...bool) (string, string, error) {
	kind, mdl, role, _, err := cfg.Resolve(target, model)
	if err != nil {
		return "", "", err
	}
	dir = absDir(dir)
	project := gitRoot(dir)
	if name == "" {
		name = target
		if i := strings.IndexByte(name, ':'); i > 0 {
			name = name[:i]
		}
	}
	name = uniqueName(name)
	tree := ""
	if worktree {
		var err error
		if tree, err = makeWorktree(project, name, "tade/"+name+"-"+stamp()); err != nil {
			return "", "", err
		}
		dir = tree
	}
	argv := cfg.InteractiveArgv(kind, mdl, peerProtocol(name), yolo)
	if len(phone) > 0 && phone[0] {
		argv = phoneArgv(argv, len(cfg.Agents[kind].Cmd), name)
	}
	sid := ""
	if len(phone) > 0 && phone[0] {
		argv, sid = withSessionID(argv)
	}
	id, err := spawn(SpawnOpts{Name: name, Kind: kind, Role: role, Model: mdl, Dir: dir, Project: project, Mode: "interactive", Tree: tree, Argv: argv, Sid: sid})
	if err == nil {
		recordPhone(sid, name)
		autosaveSession()
	}
	return id, name, err
}

// makeWorktree adds a git worktree under ~/.tade/wt/<repo>/<name> on a new branch.
func makeWorktree(project, name, branch string) (string, error) {
	tree := filepath.Join(homeDir(), "wt", filepath.Base(project), name)
	_ = os.MkdirAll(filepath.Dir(tree), 0o700)
	if out, err := exec.Command("git", "-C", project, "worktree", "add", "-b", branch, tree).CombinedOutput(); err != nil {
		return "", fmt.Errorf("worktree: %v: %s", err, out)
	}
	return tree, nil
}

// headlessBG runs a one-shot job in a visible pane so it shows up in the sidebar.
func headlessBG(cfg Config, target, prompt, dir, model string, jsonOut, yolo bool) (string, string, error) {
	kind, mdl, role, ryolo, err := cfg.Resolve(target, model)
	if err != nil {
		return "", "", err
	}
	dir = absDir(dir)
	name := uniqueName("job-" + strings.SplitN(target, ":", 2)[0])
	argv := cfg.HeadlessArgv(kind, prompt, mdl, jsonOut, yolo || ryolo)
	if len(argv) == 0 {
		return "", "", fmt.Errorf("%s has no headless mode configured (set agents.%s.headless in ~/.tade/config.json)", kind, kind)
	}
	id, err := spawn(SpawnOpts{Name: name, Kind: kind, Role: role, Model: mdl, Dir: dir, Project: gitRoot(dir), Mode: "headless",
		Argv: argv, LogFile: filepath.Join(logDir(), name+"-"+stamp()+".log")})
	return id, name, err
}

func flowBG(cfg Config, goal, dir string) (string, string, error) {
	dir = absDir(dir)
	name := uniqueName("flow")
	id, err := spawn(SpawnOpts{Name: name, Kind: "flow", Role: "flow", Dir: dir, Project: gitRoot(dir), Mode: "flow",
		Argv: []string{selfPath(), "_flow", "--dir", dir, "--", goal}, NoWrap: true})
	return id, name, err
}

// warnSkips says on stderr that the agents about to start ask no permission questions. Agents whose
// definition has no auto-approve flags skip nothing and are left out.
func warnSkips(cfg Config, why string, kinds ...string) {
	var skip []string
	for _, k := range kinds {
		if len(cfg.Agents[k].Yolo) > 0 && !contains(skip, k) {
			skip = append(skip, k)
		}
	}
	if len(skip) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "tade: %s run without permission questions (%s); see README › Permissions\n", strings.Join(skip, ", "), why)
}

func die(err error) int {
	fmt.Fprintln(os.Stderr, "tade:", err)
	return 1
}

func attach(cfg Config) int {
	if err := ensureServer(cfg, cwd()); err != nil {
		return die(err)
	}
	if insideTade() {
		switchUserClient(uiSession)
		return 0
	}
	tm, err := exec.LookPath("tmux")
	if err != nil {
		return die(err)
	}
	_ = syscall.Exec(tm, []string{"tmux", "-u", "-L", socket(), "attach", "-t", uiSession}, cleanTmuxEnv())
	return 1
}

func usage() {
	fmt.Print(`tade ` + version + ` — tmux-native multi-agent ADE (claude · codex · grok · agy · muse)

  tade                          open the sidebar UI (agents keep running after you detach)
  tade new <agent|role> [--name n] [--dir d] [--model m] [--worktree] [--yolo] [--focus]
        [--phone]             Claude only: also usable on your phone and claude.ai (claude --remote-control <name>)
        [--host H]              start it on an ssh host (tmux socket "tade-remote"; tade-owned, so keys/kill work)
  tade dirs [path] [--host H] [--all] [--json]   list sub-folders (folder picker)  ·  tade dirs --recent [--host H] [--json]
  tade -p "prompt" [--agent claude|codex|grok|agy|muse | --role planner|dev|ops]
        [--model m] [--json] [--yolo] [--dir d] [--bg]      uniform headless across all CLIs
  tade flow "goal" [--dir d] [--fg]   planner(opus) → dev(sonnet) → ops(haiku, git commit)
  tade agents [--json]          list agents and live status
  tade loose [--host H] [--json]   Claude Code sessions NOT in tmux (this Mac + saved hosts): they die with their
                                window / ssh link. Read from ~/.claude/sessions, nothing to install.
  tade rc [--host H] [--json]      conversations started from Claude (projects, phone, web) that run here
                                or on saved hosts, with their claude.ai links.
  tade follow <ref|session-id> [--host H]   watch one of them as terminal text, read-only (q quits)
  tade takeover <ref> [--host H] [--yes] [--project]
                                stop its background copy and continue it here (claude --resume <id> --remote-control);
                                refused when a Claude project runs it (--project: do it anyway, cutting the project off)
  tade elsewhere [--host H] [--json]   every conversation outside tade (Claude for now), one row each (with "why" when it
                                can not be continued here)
  tade continue <ref> [--draft TEXT] [--yes] [--json]   move one of them here: asks first (nothing happens without
                                --yes). --draft puts TEXT into the new input line without sending it.
  tade history [query] [--host H] [--json] [--limit N]   past Claude conversations (this Mac + saved hosts), newest first
  tade history resume <session_id> [--host H] [--cwd DIR] [--force] [--name n]   continue one inside Tade (refuses if it is open somewhere: exit 3)
  tade focus <ref|agent>        bring that session's own window to the front (macOS Terminal / iTerm2)
  tade protect <ref|pid> [--host H] [--yes]   move such a session into tmux: stops the original (SIGTERM only) and
                                runs claude --resume <id> as a normal tade agent; an ended one is just resumed
  tade term [--print] <agent>   attach a real tmux client to the agent (used by the Mac app's terminal)
  tade send <agent> "msg"       message an agent (inbox + typed into its pane)
  tade ask <agent|role> "q"     ask a live agent and wait for its reply, or one-shot a role
  tade broadcast "msg"          message every live agent
  tade inbox [name] [--all]     read messages
  tade show <agent> [--focus]   put an agent in the stage   ·   tade kill <agent>
  tade close <agent|ref> [--yes] [--pid N] [--json]   put a conversation away: ends the agent, the conversation
                                stays in Past conversations. Nothing happens without --yes; when it has to ask,
                                give the --pid of the question too.
  tade delete <agent|ref|session id> [--host H] [--yes] [--pid N] [--json]   delete a conversation: closes it and
                                moves its files to the Trash of the machine that holds them. Asks first.
  tade kill --linked <agent> [--yes]   close an agent tade did not start: asks first (nothing happens without
                                --yes), then SIGTERM to that process only; the shell and the session stay
  tade hide <agent|ref> | unhide <agent|ref>|--all | hide --list
                                remove from the list (and its alerts) without closing: it keeps running;
                                <ref> is one of tade elsewhere / rc / loose, as for kill --linked
  tade diff [agent]             git diff of an agent's dir   ·   tade stats   (memory)
  tade vault set <name> --env VAR --agents claude,codex     (value read from stdin/tty)
  tade vault ls | rm <name> | check <agent>
  tade link [--all]             list tmux sessions tade can see: every tmux server here + saved hosts, as
                                local/<session> or <host>/<session>. Only panes running an AI CLI are shown;
                                --all adds plain shells. (` + "`agents`" + ` = tade's own agents plus the linked AI sessions
                                with live status; ` + "`link`" + ` = what could be linked, incl. --all.)
                                Linked sessions are READ-ONLY by default: tade only watches them and never
                                types into, resizes, renames or kills them — unless you explicitly run
                                send / ask / type / key / the sidebar reply on one.
  tade hosts [add <h> | rm <h> | test <h> | inspect <h> [--json] | scan]   h = ssh host ("ssh mini" ok)   machines to link over SSH (scan = Tailscale)
  tade watch [--interval s]     JSON line per 1.5 s (feed for the Mac app; stdin "interval N" changes it)
  tade alerts [--ntfy URL] [--cmd CMD] [--interval 2s] [--once]
                                notify when an agent starts waiting / finishes / fails (macOS notification,
                                ntfy.sh push, or CMD via sh -c with $TADE_AGENT $TADE_STATE $TADE_HOST);
                                --once = exit after the first alert (or --timeout secs, default 60)
  tade wall [--host H]          tiled window of every agent at once (linked sessions: read-only viewers)
  tade reload                   restart only the sidebar UI with the installed binary (agents keep running)
  tade save | restore           ~/.tade/session.json (auto-saved on new/kill) · respawn it (claude --resume <id>, else --continue)
  tade fanout "task" --agents claude,codex,grok [--n K] [--dir d] [--bg]   same task, K parallel worktrees
  tade compare <id> [--json]    per-run diffstat, exit, duration   ·   tade pick <id> <run>   merge that branch
  tade review <agent> [--json]  numbered diff of the agent's worktree
  tade note <agent> <file>:<line> "text"    send a review note (bus + live pane)
  tade commit <agent>           ops role (haiku) drafts the message, commits in the agent's dir; never pushes
  tade usage [--json]           today's Claude Code tokens per project (from ~/.claude/projects)
  tade ctx [--json|--watch|--wait|--debug <a>] context % / tokens / cost of every session (local + linked, all CLIs)
  tade capture <a> [--ansi]  ·  tade type <a> "text"  ·  tade key <a> Enter|y|1  ·  tade pin <a>
  tade up | snap [--ansi]       boot the server without attaching · print what the UI shows
  tade budget [--json] | set daily <usd> | set agent <name|kind> <usd> | set action warn|block
                                today's spend vs limits (config "budgets"); action=block refuses new -p/new/fanout (--force overrides)
  tade bridge telegram [--once] | slack [--once|--test]   chat alerts (+ Telegram control); tokens from the vault
  tade web [--addr 127.0.0.1:7766] [--public]   browser UI + JSON API (token in ~/.tade/web_token)
  tade doctor                   check tmux + which AI CLIs are installed
  tade prime <agent>            paste the peer-protocol into an agent that lacks a system-prompt flag
  hosts are saved in ` + hostsPath() + ` (one ssh destination per line)
  roles & agent commands: ` + configPath() + `
`)
}

func main() {
	debug.SetGCPercent(25) // keep the heap tiny; tade is I/O bound
	ensureUTF8Env()
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		return attach(loadConfig())
	}
	// internal sub-commands that must not touch config first
	switch args[0] {
	case "_exec":
		return cmdExec(args[1:])
	case "_welcome":
		welcome()
		return 0
	case "version", "--version":
		fmt.Println("tade", version)
		return 0
	case "help", "--help", "-h":
		usage()
		return 0
	}
	cfg := loadConfig()
	if args[0] == "-p" || args[0] == "--print" || args[0] == "run" {
		return cmdHeadless(cfg, parse(args[1:]))
	}
	f := parse(args[1:])
	switch args[0] {
	case "_sidebar":
		return runSidebar(cfg)
	case "_flow":
		return runFlow(cfg, absDir(f.get("dir")), strings.Join(f.pos, " "), os.Stdout)
	case "new":
		if len(f.pos) == 0 {
			f.pos = []string{"dev"}
		}
		if f.on("phone") {
			if err := checkPhone(cfg, f.pos[0]); err != nil {
				return die(err)
			}
		}
		if c := budgetGate(cfg, f, f.pos[:1], f.get("name")); c != 0 {
			return c
		}
		if h := f.get("host"); !isLocalHost(h) {
			name, id, err := newRemote(cfg, f.pos[0], f.get("name"), f.get("dir"), f.get("model"), h, f.on("yolo"), f.on("phone"))
			if err != nil {
				return die(err)
			}
			fmt.Println(name, id)
			return 0
		}
		if d := f.get("dir"); d != "" {
			if fi, err := os.Stat(absDir(d)); err != nil || !fi.IsDir() {
				return die(fmt.Errorf("no such directory: %s", absDir(d)))
			}
		}
		if err := ensureServer(cfg, cwd()); err != nil {
			return die(err)
		}
		id, name, err := newAgent(cfg, f.pos[0], f.get("name"), f.get("dir"), f.get("model"), f.on("worktree", "w"), f.on("yolo"), f.on("phone"))
		if err != nil {
			return die(err)
		}
		if f.on("focus") {
			_ = show(id, true)
		}
		fmt.Println(name, id)
	case "dirs":
		return cmdDirs(f)
	case "loose":
		return cmdLoose(f)
	case "rc":
		return cmdRc(f)
	case "protect":
		return cmdProtect(cfg, f)
	case "follow":
		return cmdFollow(f)
	case "takeover":
		return cmdTakeover(cfg, f)
	case "elsewhere":
		return cmdElsewhere(f)
	case "continue":
		return cmdContinue(cfg, f)
	case "history":
		return cmdHistory(cfg, f)
	case "focus":
		return cmdFocus(f)
	case "flow":
		goal := strings.Join(f.pos, " ")
		if goal == "" {
			return die(fmt.Errorf("usage: tade flow \"goal\""))
		}
		if f.on("fg") { // runFlow prints the permission notice itself
			return runFlow(cfg, absDir(f.get("dir")), goal, os.Stdout)
		}
		if err := ensureServer(cfg, cwd()); err != nil {
			return die(err)
		}
		warnFlowSkips(cfg)
		_, name, err := flowBG(cfg, goal, f.get("dir"))
		if err != nil {
			return die(err)
		}
		fmt.Println(name)
	case "agents", "ls":
		return cmdAgents(cfg, f.on("json"))
	case "send":
		if len(f.pos) < 2 {
			return die(fmt.Errorf("usage: tade send <agent> \"msg\""))
		}
		to := f.pos[0]
		m := Msg{TS: time.Now(), From: me(), To: to, Body: strings.Join(f.pos[1:], " "), ID: msgID(), Re: f.get("re")}
		p, ok := findAgent(to)
		if _, err := deliver(m); err != nil {
			return die(err)
		}
		if to != "you" && (!ok || p.Dead) {
			fmt.Fprintf(os.Stderr, "tade: no agent named %q is running; the message waits in its inbox (tade inbox %s)\n", to, to)
		}
	case "broadcast":
		as, _ := agents()
		body := strings.Join(f.pos, " ")
		for _, a := range as {
			if !a.Dead && a.Name != me() {
				_, _ = send(me(), a.Name, body)
			}
		}
	case "ask":
		return cmdAsk(cfg, f)
	case "inbox":
		return cmdInbox(f)
	case "show":
		p, ok := findAgent(strings.Join(f.pos, ""))
		if !ok {
			return die(fmt.Errorf("no such agent"))
		}
		id := p.ID
		if p.Ext {
			var err error
			if id, err = ensureViewer(p); err != nil {
				return die(err)
			}
		}
		if err := show(id, f.on("focus")); err != nil {
			return die(err)
		}
	case "close":
		return cmdClose(cfg, f)
	case "delete":
		return cmdDelete(cfg, f)
	case "hide":
		return cmdHide(f)
	case "unhide":
		return cmdUnhide(f)
	case "kill", "rm":
		if f.on("linked") {
			return cmdKillLinked(f)
		}
		for _, n := range f.pos {
			if p, ok := findAgent(n); ok {
				if p.Ext && p.Owned {
					if err := killRemote(p); err != nil {
						fmt.Fprintln(os.Stderr, "tade:", err)
					}
					continue
				}
				if p.Ext {
					fmt.Fprintln(os.Stderr, "tade: not killing", n, "— it is your own tmux session (only its viewer is closed)")
					fmt.Fprintln(os.Stderr, "      to close the agent in it: tade close", n)
					continue
				}
				if err := killAgent(p); err != nil {
					fmt.Fprintln(os.Stderr, "tade:", err)
				}
			}
		}
	case "prime":
		p, ok := findAgent(strings.Join(f.pos, ""))
		if !ok {
			return die(fmt.Errorf("no such agent"))
		}
		_ = sendText(p.ID, peerProtocol(p.Name))
	case "diff":
		dir := cwd()
		if len(f.pos) > 0 {
			if p, ok := findAgent(f.pos[0]); ok {
				dir = p.Dir
			}
		}
		c := exec.Command("git", "-C", dir, "-c", "color.ui=always", "diff", "HEAD", "--stat", "-p")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		_ = c.Run()
	case "stats":
		return cmdStats()
	case "vault":
		return cmdVault(f)
	case "config":
		fmt.Println(configPath())
	case "watch":
		every := 1500 * time.Millisecond
		if v, err := strconv.ParseFloat(f.get("interval"), 64); err == nil && v >= 0.5 {
			every = time.Duration(v * float64(time.Second))
		}
		return cmdWatch(cfg, every, f.on("all"))
	case "capture":
		p, ok := findAgent(strings.Join(f.pos, ""))
		if !ok {
			return die(fmt.Errorf("no such agent"))
		}
		n := 200
		if v, err := strconv.Atoi(f.get("lines")); err == nil {
			n = v
		}
		if f.on("ansi") && !p.Ext {
			out, _ := tmux("capture-pane", "-p", "-e", "-J", "-t", p.ID, "-S", "-"+strconv.Itoa(n))
			fmt.Println(out)
		} else if f.on("ansi") {
			out, _ := runOn(p.Host, p.tmuxCmd("capture-pane", "-p", "-e", "-J", "-t", p.ID, "-S", "-"+strconv.Itoa(n)))
			fmt.Println(out)
		} else {
			fmt.Println(capturePane(p, n))
		}
	case "type":
		if len(f.pos) < 1 {
			return die(fmt.Errorf("usage: tade type <agent> \"text\"  (types into the pane and presses Enter)"))
		}
		p, ok := findAgent(f.pos[0])
		if !ok {
			return die(fmt.Errorf("no such agent"))
		}
		text := strings.Join(f.pos[1:], " ")
		if f.on("raw") { // keystrokes from the Mac app's terminal view: literal text, no Enter
			if text == "" {
				return 0
			}
			if err := sendRaw(p, text); err != nil {
				return die(err)
			}
			return 0
		}
		if text == "" {
			return keyTo(p, "Enter")
		}
		if err := sendTextPane(p, text); err != nil {
			return die(err)
		}
	case "key":
		if len(f.pos) < 2 {
			return die(fmt.Errorf("usage: tade key <agent> Enter|Escape|C-c|y|n|1|2|3"))
		}
		p, ok := findAgent(f.pos[0])
		if !ok {
			return die(fmt.Errorf("no such agent"))
		}
		return keysTo(p, f.pos[1:])
	case "term":
		return cmdTerm(f)
	case "pin":
		p, ok := findAgent(strings.Join(f.pos, ""))
		if !ok || p.Ext {
			return die(fmt.Errorf("no such tade agent"))
		}
		if p.Pinned {
			_, _ = tmux("set-option", "-p", "-u", "-t", p.ID, "@tade_pin")
		} else {
			setPaneOpt(p.ID, "pin", "1")
		}
	case "up":
		if err := ensureServer(cfg, cwd()); err != nil {
			return die(err)
		}
		fmt.Println("tade server up (socket " + socket() + ") — attach with `tade`")
	case "snap":
		return cmdSnap(f.on("ansi"))
	case "hosts":
		return cmdHosts(f)
	case "link", "linked":
		ps, hidden, empty := discoverAllScan(f.on("all"))
		var tbl [][]string
		for _, p := range ps {
			tbl = append(tbl, []string{p.Name, p.Kind, p.Title, p.Dir})
		}
		if len(tbl) > 0 {
			printTable(os.Stdout, "  ", []string{"NAME", "AGENT", "TITLE", "DIR"}, tbl, []int{40, 12, 40})
		}
		for _, h := range empty {
			printNoServer(os.Stderr, h)
		}
		if hidden > 0 {
			fmt.Printf("  %d other panes hidden (use --all)\n", hidden)
		}
	case "doctor":
		return cmdDoctor(cfg)
	case "buildid":
		fmt.Println(buildID())
	case "reload":
		return cmdReload()
	case "kill-server":
		_, _ = tmux("kill-server")
	case "alerts":
		return cmdAlerts(cfg, f)
	case "wall":
		return cmdWall(cfg, f)
	case "save":
		return cmdSave()
	case "restore":
		return cmdRestore(cfg)
	case "fanout":
		if c := budgetGate(cfg, f, strings.Split(f.get("agents"), ","), ""); c != 0 {
			return c
		}
		return cmdFanout(cfg, f)
	case "compare":
		return cmdCompare(f)
	case "pick":
		return cmdPick(f)
	case "review":
		return cmdReview(f)
	case "note":
		return cmdNote(f)
	case "commit":
		return cmdCommit(cfg, f)
	case "usage":
		return cmdUsage(f)
	case "ctx":
		return cmdCtx(cfg, f)
	case "budget":
		return cmdBudget(cfg, f)
	case "bridge":
		return cmdBridge(cfg, f)
	case "web":
		return cmdWeb(cfg, f)
	default:
		usage()
		return 2
	}
	return 0
}

func cmdHeadless(cfg Config, f flags) int {
	prompt := strings.Join(f.pos, " ")
	if prompt == "" || prompt == "-" {
		b, _ := io.ReadAll(os.Stdin)
		prompt = strings.TrimSpace(string(b))
	}
	target := f.get("role", "r")
	if target == "" {
		target = f.get("agent", "a")
	}
	if target == "" {
		target = "dev"
	}
	if c := budgetGate(cfg, f, []string{target}, ""); c != 0 {
		return c
	}
	if kind, _, _, ryolo, err := cfg.Resolve(target, ""); err == nil && ryolo {
		warnSkips(cfg, fmt.Sprintf("role %q", target), kind)
	}
	if f.on("bg") {
		if err := ensureServer(cfg, cwd()); err != nil {
			return die(err)
		}
		_, name, err := headlessBG(cfg, target, prompt, f.get("dir"), f.get("model", "m"), f.on("json"), f.on("yolo"))
		if err != nil {
			return die(err)
		}
		fmt.Println(name)
		return 0
	}
	kind, model, _, ryolo, err := cfg.Resolve(target, f.get("model", "m"))
	if err != nil {
		return die(err)
	}
	argv := cfg.HeadlessArgv(kind, prompt, model, f.on("json"), f.on("yolo") || ryolo)
	code, err := runAgent(kind, argv, absDir(f.get("dir")), os.Stdin, os.Stdout, "")
	if err != nil {
		return die(err)
	}
	return code
}

type agentRow struct {
	Name    string `json:"name"`
	Agent   string `json:"agent"`
	Role    string `json:"role"`
	Model   string `json:"model"`
	State   string `json:"state"`
	Mode    string `json:"mode"`
	Dir     string `json:"dir"`
	Project string `json:"project"`
	Host    string `json:"host"`
	Ext     bool   `json:"ext"`
	Owned   bool   `json:"owned"` // remote session started by `tade new --host` (tade-remote socket): typing/keys/kill allowed
	Pinned  bool   `json:"pinned"`
	Tree    string `json:"worktree,omitempty"`
	Title   string `json:"title"`
	Ctx     Ctx    `json:"ctx"` // pct/cost/weekly = -1 when unknown
	// AC-MOVED: a claude agent's current conversation, only when its session file says so
	SessionID string `json:"session_id,omitempty"`
	// AC30: for UIs that group/sort at a glance. group = "<host>/<project>"; attention = needs_you|working|idle
	// (rank 0|1|2, lower = more urgent).
	Group         string `json:"group"`
	Attention     string `json:"attention"`
	AttentionRank int    `json:"attention_rank"`
	// AC-LINKSTOP: a `claude remote-control` server is a connection; children = conversations running
	// through it (absent = unknown). hidden = left out of lists with `tade hide`.
	Server   bool `json:"server,omitempty"`
	Children *int `json:"children,omitempty"`
	Hidden   bool `json:"hidden,omitempty"`
}

func toRow(a Pane, st State, c Ctx) agentRow {
	server := isServer(a, c)
	if server { // a connection never works and never needs you
		st = Idle
	}
	c.RCPids = ""
	return agentRow{Name: a.Name, Agent: a.Kind, Role: a.Role, Model: a.Model, State: st.String(), Mode: a.Mode, Dir: a.Dir,
		Project: a.Project, Host: hostLabel(a.Host), Ext: a.Ext, Owned: a.Owned, Pinned: a.Pinned, Tree: a.Tree, Title: a.Title,
		Ctx: c, Group: groupPath(a), Attention: attnName(st), AttentionRank: attnRank(st), Server: server}
}

func cmdAgents(cfg Config, asJSON bool) int {
	t0 := time.Now()
	as, _ := agents()
	as = append(as, discoverAll(false)...)
	trace("agents(): tmux list + discover", t0)
	defer trace("cmdAgents total", t0)
	tr := newTracker()
	tr.cm.noCost, tr.cm.fresh = true, agentsFresh // `agents` is about state and context; transcript cost only comes from the cache (run `tade ctx`)
	defer tr.cm.flush()
	var rows []agentRow
	sts := tr.Poll(as, cfg, time.Now()) // one batched capture per host
	t1 := time.Now()
	tr.RefreshCtx(as, time.Now(), true)
	trace("RefreshCtx", t1)
	hid := loadHidden()
	ctxs := make([]Ctx, len(as))
	servers := map[string]bool{} // hosts with a connection: their session files are read only then
	for i, a := range as {
		ctxs[i] = tr.Ctx(a).roundedCost()
		rows = append(rows, toRow(a, sts[i], ctxs[i]))
		rows[i].Hidden, rows[i].SessionID = hid.has(a), tr.SessionID(a)
		if rows[i].Server {
			servers[a.Host] = true
		}
	}
	if len(servers) > 0 {
		remote, read := readSessionsOf(servers)
		for i, a := range as {
			if rows[i].Server {
				rows[i].Children = childCount(a, ctxs[i], remote, read)
			}
		}
	}
	if asJSON {
		b, _ := json.MarshalIndent(rows, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	var tbl [][]string
	hidden := 0
	for _, r := range rows {
		if r.Hidden {
			hidden++
			continue
		}
		state := r.State
		if r.Server {
			state = connWords(r.Children)
		}
		tbl = append(tbl, []string{r.Name, r.Agent, r.Role, r.Model, state, r.Mode, r.Title, r.Dir})
	}
	printTable(os.Stdout, "", []string{"NAME", "AGENT", "ROLE", "MODEL", "STATE", "MODE", "TITLE", "DIR"}, tbl, []int{40, 12, 12, 16, 32, 12, 40})
	if hidden > 0 {
		fmt.Printf("%d hidden (tade hide --list)\n", hidden)
	}
	return 0
}

// cmdWatch streams one JSON snapshot per line — the feed for the macOS app.
// One long-lived process keeps the activity tracker warm, so "working" is detected.
func cmdWatch(cfg Config, every time.Duration, all bool) int {
	// Memory: the long-lived watch process otherwise keeps 4-9 MB of Go heap between polls. A tighter GC target plus
	// returning the freed heap to the OS after each loose refresh (heap is small, ~1 ms per 15 s) keeps it flat.
	debug.SetGCPercent(50)
	tr := newTracker()
	defer tr.cm.flush()
	var ext []Pane
	var extAt time.Time
	enc := json.NewEncoder(os.Stdout)
	lf := &looseFeed{} // Claude sessions outside tmux; refreshed every 15 s off the poll loop
	_ = lf.fetch("", time.Now())
	go lf.loop(debug.FreeOSMemory)
	// stdin command "interval <seconds>" lets the Mac app slow the poll while it is inactive.
	ivCh := make(chan time.Duration, 4)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			var sec float64
			if n, _ := fmt.Sscanf(strings.TrimSpace(sc.Text()), "interval %f", &sec); n == 1 && sec >= 0.5 && sec <= 300 {
				select {
				case ivCh <- time.Duration(sec * float64(time.Second)):
				default:
				}
			}
		}
	}()
	for {
		now := time.Now()
		as, err := agents()
		if now.Sub(extAt) > 3*time.Second {
			ext, extAt = discoverAll(all), now
		}
		rows := []agentRow{}
		panes := append(as, ext...)
		sts := tr.Poll(panes, cfg, now)
		tr.RefreshCtx(panes, now, false)
		remote := lf.remoteSnapshot()
		busy := busyParents(remote)
		for i := range sts {
			sts[i] = parentState(panes[i], sts[i], busy)
		}
		hid, read := loadHidden(), lf.readHosts()
		for i, a := range panes {
			if !tr.Known(a) {
				continue
			}
			c := tr.Ctx(a).roundedCost()
			row := toRow(a, sts[i], c)
			row.Hidden, row.SessionID = hid.has(a), tr.SessionID(a)
			if row.Server {
				row.Children = childCount(a, c, remote, read)
			}
			rows = append(rows, row)
		}
		ms, _ := readInbox("you")
		if enc.Encode(map[string]any{"server": err == nil, "agents": rows, "inbox": len(ms), "ts": now.Unix(), "budget": budgetForWatch(rows, now), "loose": lf.snapshot(), "remote": remote, "elsewhere": lf.elsewhere(hid)}) != nil {
			return 0 // reader went away
		}
		timer := time.NewTimer(every)
		select {
		case d := <-ivCh:
			every = d
			timer.Stop()
		case <-timer.C:
		}
	}
}

func cmdAsk(cfg Config, f flags) int {
	if len(f.pos) < 2 {
		return die(fmt.Errorf("usage: tade ask <agent|role> \"question\""))
	}
	target, q := f.pos[0], strings.Join(f.pos[1:], " ")
	timeout := 10 * time.Minute
	if t := f.get("timeout"); t != "" {
		if s, err := strconv.Atoi(t); err == nil {
			timeout = time.Duration(s) * time.Second
		}
	}
	if p, ok := findAgent(target); ok && p.Ext && !p.Dead {
		out, err := askScreen(p, q, timeout)
		fmt.Println(out)
		_ = appendMsg(Msg{TS: time.Now(), From: target, To: me(), Body: out, ID: stamp()})
		if err != nil {
			return die(err)
		}
		return 0
	}
	if p, ok := findAgent(target); ok && !p.Dead && p.Mode == "interactive" {
		m, err := askLive(me(), target, q, timeout)
		if err != nil {
			return die(err)
		}
		fmt.Println(m.Body)
		return 0
	}
	kind, model, _, yolo, err := cfg.Resolve(target, f.get("model"))
	if err != nil {
		return die(err)
	}
	if yolo { // only roles set it
		warnSkips(cfg, fmt.Sprintf("role %q", target), kind)
	}
	var sb strings.Builder
	code, err := runAgent(kind, cfg.HeadlessArgv(kind, q, model, false, yolo), cwd(), nil, io.MultiWriter(os.Stdout, &sb), "")
	if err != nil {
		return die(err)
	}
	_ = appendMsg(Msg{TS: time.Now(), From: target, To: me(), Body: strings.TrimSpace(sb.String()), ID: stamp()})
	return code
}

func cmdInbox(f flags) int {
	var ms []Msg
	var err error
	if f.on("all") {
		ms, err = allInboxes()
	} else {
		name := me()
		if len(f.pos) > 0 {
			name = f.pos[0]
		}
		ms, err = readInbox(name)
	}
	if err != nil {
		return die(err)
	}
	if f.on("json") {
		b, _ := json.MarshalIndent(ms, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	for _, m := range ms {
		fmt.Println(formatMsg(m))
	}
	if len(ms) == 0 {
		fmt.Println("(inbox empty)")
	}
	return 0
}

func cmdVault(f flags) int {
	v := openVault()
	if len(f.pos) == 0 {
		fmt.Println("usage: tade vault set|ls|rm|check")
		return 2
	}
	switch f.pos[0] {
	case "set":
		if len(f.pos) < 2 || f.get("env") == "" || f.get("agents") == "" {
			return die(fmt.Errorf("usage: tade vault set <name> --env ANTHROPIC_API_KEY --agents claude[,codex]  (value on stdin)"))
		}
		var val string
		if fi, _ := os.Stdin.Stat(); fi.Mode()&os.ModeCharDevice == 0 {
			b, _ := io.ReadAll(os.Stdin)
			val = strings.TrimSpace(string(b))
		} else {
			val, _ = readSecretTTY("secret value for " + f.pos[1] + ": ")
		}
		if val == "" {
			return die(fmt.Errorf("empty secret"))
		}
		s := Secret{Name: f.pos[1], Env: f.get("env"), Agents: strings.Split(f.get("agents"), ","), Value: val}
		if err := v.Set(s); err != nil {
			return die(err)
		}
		fmt.Printf("stored %s → $%s for [%s] in %s\n", s.Name, s.Env, strings.Join(s.Agents, ","), v.Kind())
	case "ls":
		ss, err := v.List()
		if err != nil {
			return die(err)
		}
		fmt.Println("backend:", v.Kind())
		for _, s := range ss {
			fmt.Printf("  %-16s $%-22s agents=%s\n", s.Name, s.Env, strings.Join(s.Agents, ","))
		}
	case "rm":
		for _, n := range f.pos[1:] {
			if err := v.Del(n); err != nil {
				return die(err)
			}
		}
	case "check":
		if len(f.pos) < 2 {
			return die(fmt.Errorf("usage: tade vault check <agent>"))
		}
		ss, err := v.List()
		if err != nil {
			return die(err)
		}
		env := agentEnv(os.Environ(), f.pos[1], ss, strictMode())
		have := map[string]string{}
		for _, e := range env {
			if i := strings.IndexByte(e, '='); i > 0 {
				have[e[:i]] = e[i+1:]
			}
		}
		for _, s := range ss {
			if val, ok := have[s.Env]; ok && s.Allows(f.pos[1]) {
				fmt.Printf("  GRANT %-16s $%s=%s\n", s.Name, s.Env, mask(val))
			} else {
				fmt.Printf("  DENY  %-16s $%s\n", s.Name, s.Env)
			}
		}
	default:
		return die(fmt.Errorf("unknown vault command %q", f.pos[0]))
	}
	return 0
}

// welcomeText is the right-pane help, word-wrapped to w columns so nothing is clipped at 80 cols.
func welcomeText(w int) string {
	if w < 20 {
		w = 20
	}
	items := []string{
		"n  new agent (claude, codex, grok, agy, muse, or planner/dev/ops)",
		"a  next agent that needs you     ␣  reply (y/n/1-9 answer inline)",
		"h  headless one-shot (-p)",
		"f  flow: opus spec → sonnet code → haiku commit",
		"↵  focus agent     m  message (bus)",
		"/  filter   d  diff   i  inbox   P  pin   x  close",
		"?  action menu   D  dense   H  hide idle   q  detach",
	}
	var b strings.Builder
	b.WriteString("\x1b[1;38;5;39m  tade\x1b[0m  — tiny tmux ADE\n\n")
	for _, it := range items {
		b.WriteString(wrapIndent(it, w-2, "  ", "     "))
	}
	b.WriteString("\n")
	b.WriteString(wrapIndent("From any agent pane: Alt-s (or C-b s) returns to the sidebar; mouse works too.", w-2, "  ", "  "))
	return b.String()
}

// wrapIndent wraps text at word boundaries to width w (display cells), first line prefixed with first, the rest with rest.
func wrapIndent(text string, w int, first, rest string) string {
	var out strings.Builder
	line, pre := "", first
	flush := func() {
		out.WriteString(pre + line + "\n")
		line, pre = "", rest
	}
	for _, word := range strings.Fields(text) {
		if line != "" && displayWidth(pre+line+" "+word) > w {
			flush()
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	if line != "" {
		flush()
	}
	return out.String()
}

func welcome() {
	w, _ := termSize()
	fmt.Print("\x1b[2J\x1b[H" + welcomeText(w))
	// become a ~1 MB idle process instead of keeping the Go runtime around
	if t, err := exec.LookPath("tail"); err == nil {
		_ = syscall.Exec(t, []string{"tail", "-f", "/dev/null"}, os.Environ())
	}
	for {
		time.Sleep(time.Hour)
	}
}

func cmdDoctor(cfg Config) int {
	ok := true
	if v, err := exec.Command("tmux", "-V").Output(); err != nil {
		fmt.Println("  ✗ tmux not found — brew install tmux")
		ok = false
	} else {
		fmt.Println("  ✓", strings.TrimSpace(string(v)))
	}
	for _, a := range agentsOnPath(cfg) {
		if a.Path != "" {
			fmt.Printf("  ✓ %-9s %s\n", a.Kind, a.Path)
		} else {
			fmt.Printf("  · %-9s not installed (%s)\n", a.Kind, a.Bin)
		}
	}
	if p, err := exec.LookPath("tade"); err != nil {
		fmt.Println("  ✗ tade is not on PATH — agents need it for `tade send/ask`")
		ok = false
	} else {
		fmt.Println("  ✓ tade on PATH:", p)
	}
	fmt.Println("  vault:", openVault().Kind())
	for r, v := range cfg.Roles {
		fmt.Printf("  role %-8s → %s %s\n", r, v.Agent, v.Model)
	}
	if !ok {
		return 1
	}
	return 0
}

// cmdSnap prints the sidebar and the stage side by side, as the UI shows them.
func cmdSnap(ansi bool) int {
	sb, st := sidebarPane(), stagePane()
	if sb == "" {
		return die(fmt.Errorf("tade server not running"))
	}
	args := func(id string) []string {
		a := []string{"capture-pane", "-p", "-t", id}
		if ansi {
			a = append(a, "-e")
		}
		return a
	}
	left, _ := tmux(args(sb)...)
	right, _ := tmux(args(st)...)
	w, _ := tmux("display-message", "-p", "-t", sb, "#{pane_width}")
	width, _ := strconv.Atoi(strings.TrimSpace(w))
	ll, rl := strings.Split(left, "\n"), strings.Split(right, "\n")
	for i := 0; i < len(ll) || i < len(rl); i++ {
		var a, b string
		if i < len(ll) {
			a = ll[i]
		}
		if i < len(rl) {
			b = rl[i]
		}
		l := fit(a, width)
		if !ansi {
			l = strings.TrimSuffix(l, "\x1b[0m")
		}
		fmt.Println(l + "│" + b)
	}
	return 0
}

func keyTo(p Pane, key string) int {
	var err error
	if p.Ext {
		_, err = runOn(p.Host, p.tmuxCmd("send-keys", "-t", p.ID, key)+" && "+p.tmuxCmd("set-option", "-p", "-t", p.ID, repliedOpt, strconv.FormatInt(nowMs(), 10)))
	} else {
		_, err = tmux(append([]string{"send-keys", "-t", p.ID, key}, stampArgs(p.ID)...)...)
	}
	if err != nil {
		return die(err)
	}
	return 0
}

// sendKeysArgs builds the tmux send-keys argv for several keys at once (one tmux call / one ssh round trip).
func sendKeysArgs(id string, keys []string) []string {
	return append([]string{"send-keys", "-t", id}, keys...)
}

// keysTo sends all keys in a single tmux send-keys (local) or a single ssh invocation (remote).
func keysTo(p Pane, keys []string) int {
	a := sendKeysArgs(p.ID, keys)
	var err error
	if p.Ext {
		_, err = runOn(p.Host, p.tmuxCmd(a...))
	} else {
		_, err = tmux(a...)
	}
	if err != nil {
		return die(err)
	}
	stampPane(p)
	return 0
}

// cmdReload re-execs the sidebar pane with the current binary; agent panes are untouched.
func cmdReload() int {
	if !serverUp() {
		return die(fmt.Errorf("tade server not running (run `tade` first)"))
	}
	sb := sidebarPane()
	if sb == "" {
		return die(fmt.Errorf("sidebar pane not found; use `tade kill-server && tade`"))
	}
	if _, err := tmux("respawn-pane", "-k", "-t", sb, selfPath(), "_sidebar"); err != nil {
		return die(err)
	}
	_, _ = tmux("set", "-g", "@tade_buildid", buildID())
	fmt.Println("sidebar reloaded → tade", version, "(agents untouched)")
	return 0
}

// ensureUTF8Env makes sure this process, the tmux server it starts and the sidebar/agent panes under it run
// with a UTF-8 locale even when the caller has no LANG (ssh, launchd, test harnesses): otherwise tmux
// draws non-ASCII glyphs as <E2><80><94>.
func ensureUTF8Env() {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := strings.ToLower(os.Getenv(k)); v != "" {
			if strings.Contains(v, "utf-8") || strings.Contains(v, "utf8") {
				return
			}
			break // the effective locale is set and is not UTF-8
		}
	}
	loc := "C.UTF-8"
	if runtime.GOOS == "darwin" {
		loc = "en_US.UTF-8"
	}
	os.Setenv("LANG", loc)
	os.Setenv("LC_ALL", loc)
}
