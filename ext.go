package main

// Linking tmux sessions that tade did not start: every tmux server on this Mac
// (all sockets, not only the default one) and on other machines over SSH.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Hosts file: ~/.tade/hosts (one ssh destination per line, e.g. "mac-mini" or "you@mac-mini.tailnet").
func hostsPath() string { return filepath.Join(homeDir(), "hosts") }

func loadHosts() []string {
	b, _ := os.ReadFile(hostsPath())
	var hs []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			hs = append(hs, l)
		}
	}
	return hs
}

func saveHosts(hs []string) error {
	_ = os.MkdirAll(homeDir(), 0o700)
	return os.WriteFile(hostsPath(), []byte(strings.Join(hs, "\n")+"\n"), 0o600)
}

// discoverScript lists panes of every tmux server owned by the user, on any Unix.
// Socket directories are resolved with cd -P / pwd -P and visited once: on macOS /tmp is a
// symlink to /private/tmp, so the same socket would otherwise be listed under two names.
const discoverScript = `u=$(id -u); seen=" "; for d in "${TMUX_TMPDIR:-/tmp}/tmux-$u" /private/tmp/tmux-$u /tmp/tmux-$u; do [ -d "$d" ] || continue; r=$(cd -P "$d" 2>/dev/null && pwd -P) || continue; ` +
	`case "$seen" in *" $r "*) continue;; esac; seen="$seen$r "; for s in "$r"/*; do [ -S "$s" ] || continue; ` +
	`tmux -u -S "$s" list-panes -a -F "$s|^|#{pane_id}|^|#{session_name}|^|#{window_index}|^|#{pane_index}|^|#{pane_current_command}|^|#{pane_title}|^|#{pane_current_path}|^|#{@tade_name}|^|#{pane_dead}|^|#{pane_pid}" 2>/dev/null; done; done | sort -u`

func sshArgs(host string, remote string) []string {
	// "ssh mini" and "mini" must share one mux socket: %C hashes the destination as typed
	if n := normalizeHost(host); n != "" {
		host = n
	}
	cp := filepath.Join(homeDir(), "ssh-%C")
	return []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=4", "-o", "ControlMaster=auto",
		"-o", "ControlPath=" + cp, "-o", "ControlPersist=10m", host, remote}
}

// pathFix makes Homebrew's tmux visible: ssh runs a non-login shell whose PATH lacks /opt/homebrew/bin.
// The locale export keeps Chinese pane titles intact over ssh (non-login shells often have LANG=C).
// ssh runs the script with the login shell, zsh on macOS, where an unmatched glob aborts it: `emulate sh` there.
const pathFix = `[ -n "$ZSH_VERSION" ] && emulate sh; PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"; export PATH; export LANG=${LANG:-en_US.UTF-8} LC_ALL=${LC_ALL:-en_US.UTF-8}; `

// runOn runs a shell snippet locally ("" host) or on an SSH host.
func runOn(host, script string) (string, error) {
	script = pathFix + script
	var c *exec.Cmd
	// a hung tmux server or a dead ssh link must never freeze the UI
	limit := 4 * time.Second
	if host != "" && host != "local" {
		limit = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	if host == "" || host == "local" {
		c = exec.CommandContext(ctx, "sh", "-c", script)
		c.Env = cleanTmuxEnv()
		// On timeout ask first, so that the script's cleanup trap runs. The signal goes to the whole process
		// group: a shell runs its trap only after the command in the foreground has ended.
		c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGTERM) }
		c.WaitDelay = 500 * time.Millisecond
	} else {
		c = exec.CommandContext(ctx, "ssh", sshArgs(host, script)...)
	}
	out, err := c.Output()
	if c.SysProcAttr != nil && c.Process != nil {
		if ctx.Err() != nil {
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL) // what ignored SIGTERM
		} else if errors.Is(err, exec.ErrWaitDelay) {
			err = nil // the script succeeded and left something in the background
		}
	}
	return strings.TrimRight(string(out), "\n"), err
}

var agentCmds = map[string]string{"claude": "claude", "codex": "codex", "grok": "grok", "agy": "agy", "muse": "muse"}

// cliPrefixes maps a normalised command name (prefix) to the agent kind.
var cliPrefixes = []struct{ prefix, kind string }{
	{"claude", "claude"}, {"codex", "codex"}, {"grok", "grok"}, {"agy", "agy"}, {"antigravity", "agy"},
	{"muse", "muse"}, {"gemini", "gemini"}, {"aider", "aider"}, {"opencode", "opencode"},
	{"cursor-agent", "cursor"}, {"copilot", "copilot"}, {"kimi", "kimi"}, {"crush", "crush"},
}

// runtimeCmds are interpreters the node/python based CLIs (gemini, copilot, opencode…) show up as.
var runtimeCmds = map[string]bool{"node": true, "nodejs": true, "bun": true, "deno": true, "npm": true, "npx": true,
	"python": true, "python3": true, "tsx": true}

// titleKinds recognises CLIs that run under a runtime by the title they set (AC31): the title must
// start with, or be, the product name, so a shell titled "~/gemini-notes" does not match.
var titleKinds = []struct{ word, kind string }{
	{"gemini", "gemini"}, {"copilot", "copilot"}, {"github copilot", "copilot"}, {"opencode", "opencode"}, {"oc |", "opencode"},
	{"cursor agent", "cursor"}, {"cursor-agent", "cursor"}, {"kimi", "kimi"}, {"crush", "crush"},
}

func kindFromRuntimeTitle(cmd, title string) string {
	c := strings.ToLower(strings.TrimSpace(cmd))
	if i := strings.LastIndexByte(c, '/'); i >= 0 {
		c = c[i+1:]
	}
	if c != "" && !runtimeCmds[c] && !strings.HasPrefix(c, "python3.") {
		return ""
	}
	t := strings.ToLower(strings.TrimLeft(strings.TrimSpace(title), "✳⠂⠐◇✦ ·*•"))
	for _, k := range titleKinds {
		if strings.HasPrefix(t, k.word) {
			return k.kind
		}
	}
	return ""
}

// cmdKind recognises a CLI from a process/pane command name: path and .exe stripped, case folded,
// version suffixes allowed ("claude.exe", "claude-2.1.3", "/usr/bin/Codex").
func cmdKind(cmd string) string {
	c := strings.ToLower(strings.TrimSpace(cmd))
	if i := strings.LastIndexAny(c, "/\\"); i >= 0 {
		c = c[i+1:]
	}
	c = strings.TrimSuffix(c, ".exe")
	for _, p := range cliPrefixes {
		if strings.HasPrefix(c, p.prefix) {
			rest := c[len(p.prefix):]
			if rest == "" || strings.ContainsRune("-._0123456789@ ", rune(rest[0])) {
				return p.kind
			}
		}
	}
	return ""
}

// guessKind recognises an AI CLI from the pane's command and title.
func guessKind(cmd, title string) string {
	if k := cmdKind(cmd); k != "" {
		return k
	}
	if k := kindFromRuntimeTitle(cmd, title); k != "" {
		return k
	}
	t := strings.ToLower(title)
	for _, k := range []string{"claude", "codex", "grok", "antigravity", "muse"} {
		if strings.Contains(t, k) {
			if k == "antigravity" {
				return "agy"
			}
			return k
		}
	}
	// Claude Code shows a ✳ / braille spinner glyph as the pane title while running under node,
	// or under a bare version number (the native build reports e.g. "2.1.45" as the command)
	c := strings.ToLower(cmd)
	if c == "node" || (c != "" && c[0] >= '0' && c[0] <= '9') {
		if strings.HasPrefix(title, "✳") || strings.HasPrefix(title, "⠂") || strings.HasPrefix(title, "⠐") {
			return "claude"
		}
	}
	return ""
}

func hostLabel(h string) string {
	if h == "" {
		return "local"
	}
	if i := strings.LastIndexByte(h, '@'); i >= 0 {
		h = h[i+1:]
	}
	return strings.SplitN(h, ".", 2)[0]
}

// scanResult is one host's tmux scan.
type scanResult struct {
	Panes  []Pane
	Hidden int // panes dropped because they do not run an AI CLI (all=false)
	Total  int // distinct panes found, excluding tade's own server
	Err    error
	// every pane found (hiddenKey), and whether the read broke off: what `tade hide` entries are checked against
	All     map[string]bool
	Partial bool
}

// scanHost lists external agent panes on one host. all=true includes non-AI panes.
func scanHost(host string, all bool) scanResult {
	if host == "local" {
		host = ""
	}
	var out string
	var err error
	if host == "" {
		out = discoverLocal()
	} else {
		out, err = runOn(host, discoverScript)
	}
	if err != nil && out == "" {
		return scanResult{Err: err}
	}
	r := parseScan(host, out, all)
	r.Partial = err != nil
	return r
}

func parseScan(host, out string, all bool) scanResult {
	var r scanResult
	var ps []Pane
	seen := map[string]bool{}
	perSession := map[string]int{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, sep)
		if len(f) < 10 {
			continue
		}
		sock := f[0]
		if host == "" && filepath.Base(sock) == socket() {
			continue
		}
		if isInternalSession(f[2]) { // tade's own grouped viewers (`tade term`) and UI/pool sessions
			continue
		}
		// the same server can be reachable through two paths (/tmp -> /private/tmp): count it once
		key := filepath.Base(sock) + "\x00" + f[2] + "\x00" + f[3] + "." + f[4] + "\x00" + f[1]
		if seen[key] {
			continue
		}
		seen[key] = true
		r.Total++
		if len(f) > 10 {
			pid, _ := strconv.Atoi(f[10])
			if r.All == nil {
				r.All = map[string]bool{}
			}
			r.All[hiddenEnt{Host: host, Sock: sock, Pane: f[1], PID: pid}.key()] = true
		}
		kind := guessKind(f[5], f[6])
		if kind == "" && !all {
			r.Hidden++
			continue
		}
		if kind == "" {
			kind = f[5]
		}
		p := Pane{Ext: true, Host: host, Sock: sock, ID: f[1], Kind: kind, Mode: "interactive", Dir: f[7],
			Project: hostLabel(host) + " · tmux", Dead: f[9] == "1", Session: f[2], Window: f[3] + "." + f[4], Title: cleanTitle(f[6])}
		p.Owned = host != "" && filepath.Base(sock) == remoteSocket
		if len(f) > 10 { // kept for remote panes too: it is only used inside scripts run on that same host (ctx);
			// anything that reads local process tables must check p.Host == "" (see linkedStats)
			p.PID, _ = strconv.Atoi(f[10])
		}
		perSession[f[2]]++
		ps = append(ps, p)
	}
	label := hostLabel(host)
	for i := range ps {
		n := label + "/" + cleanName(ps[i].Session)
		if perSession[ps[i].Session] > 1 {
			n += ":" + ps[i].Window
		}
		ps[i].Name = n
	}
	r.Panes = ps
	return r
}

func discover(host string, all bool) ([]Pane, error) {
	r := scanHost(host, all)
	return r.Panes, r.Err
}

// noServerHint explains why a host shows nothing.
func noServerHint(host string) string {
	return "no tmux server on " + hostLabel(host) + "; AI CLIs running outside tmux can't be linked — start them inside tmux (e.g. `tmux new -s name claude`)"
}

type outsideProc struct{ PID, TTY, Cmd, Cwd string }

// parseOutside picks AI CLIs with a terminal out of `ps -axo pid=,tty=,comm=`.
func parseOutside(psOut string) []outsideProc {
	var res []outsideProc
	for _, l := range strings.Split(psOut, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || f[1] == "??" || f[1] == "?" || f[1] == "-" {
			continue
		}
		cmd := strings.Join(f[2:], " ")
		if k := cmdKind(cmd); k != "" && agentCmds[k] != "" {
			res = append(res, outsideProc{PID: f[0], TTY: f[1], Cmd: filepath.Base(cmd)})
		}
	}
	return res
}

// outsideTmuxAgents (macOS, best effort, <1 s) lists AI CLIs running in plain terminal tabs.
func outsideTmuxAgents() []outsideProc {
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,tty=,comm=").Output()
	if err != nil {
		return nil
	}
	ps := parseOutside(string(out))
	if len(ps) > 8 {
		ps = ps[:8]
	}
	if _, err := exec.LookPath("lsof"); err == nil {
		for i := range ps {
			o, err := exec.CommandContext(ctx, "lsof", "-a", "-d", "cwd", "-p", ps[i].PID, "-Fn").Output()
			if err != nil {
				continue
			}
			for _, l := range strings.Split(string(o), "\n") {
				if strings.HasPrefix(l, "n") {
					ps[i].Cwd = l[1:]
				}
			}
		}
	}
	return ps
}

// printNoServer prints the no-tmux hint (and, on a Mac, what was missed) to w.
func printNoServer(w io.Writer, host string) {
	fmt.Fprintln(w, noServerHint(host))
	if (host == "" || host == "local") && runtime.GOOS == "darwin" {
		for _, p := range outsideTmuxAgents() {
			fmt.Fprintf(w, "  outside tmux: %-12s pid %-6s tty %-8s %s\n", p.Cmd, p.PID, p.TTY, p.Cwd)
		}
	}
}

// discoverAll scans this Mac and every configured host in parallel.
func discoverAll(all bool) []Pane {
	ps, _, _ := discoverAllScan(all)
	return ps
}

// discoverAllScan also reports hidden non-AI panes and the hosts that have no tmux server at all.
func discoverAllScan(all bool) (out []Pane, hidden int, empty []string) {
	hosts := append([]string{""}, loadHosts()...)
	rs := make([]scanResult, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		wg.Add(1)
		go func(i int, h string) {
			defer wg.Done()
			rs[i] = scanHost(h, all)
		}(i, h)
	}
	wg.Wait()
	read := map[string]map[string]bool{}
	for i, r := range rs {
		if r.Err == nil && !r.Partial {
			h := hosts[i]
			if h == "local" {
				h = ""
			}
			read[h] = r.All
		}
	}
	pruneHidden(read)
	for i, r := range rs {
		out = append(out, r.Panes...)
		hidden += r.Hidden
		if r.Err == nil && r.Total == 0 {
			empty = append(empty, hosts[i])
		}
	}
	for i := 1; i < len(out); i++ { // stable order in the sidebar
		for j := i; j > 0 && out[j].Name < out[j-1].Name; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	uniqueLinkNames(out)
	return out, hidden, empty
}

// uniqueLinkNames: two tmux servers of one host may hold sessions of the same name. The first keeps the plain
// name, the others say their socket, so that a ref (to stop or hide one) means one pane.
func uniqueLinkNames(ps []Pane) {
	sort.SliceStable(ps, func(i, j int) bool {
		if ps[i].Name != ps[j].Name {
			return ps[i].Name < ps[j].Name
		}
		return ps[i].Sock < ps[j].Sock
	})
	used := map[string]bool{}
	for i := range ps {
		n := ps[i].Name
		if used[n] {
			n += "@" + cleanName(filepath.Base(ps[i].Sock))
			for k, base := 2, n; used[n]; k++ {
				n = fmt.Sprintf("%s-%d", base, k)
			}
			ps[i].Name = n
		}
		used[ps[i].Name] = true
	}
}

func (p Pane) tmuxCmd(args ...string) string {
	q := []string{"tmux", "-u", "-S", shellQuote(p.Sock)}
	for _, a := range args {
		q = append(q, shellQuote(a))
	}
	return strings.Join(q, " ")
}

func capturePane(p Pane, lines int) string {
	if !p.Ext {
		return capture(p.ID, lines)
	}
	out, _ := runOn(p.Host, p.tmuxCmd("capture-pane", "-p", "-J", "-t", p.ID, "-S", fmt.Sprintf("-%d", lines)))
	return out
}

func sendTextPane(p Pane, text string) error {
	if !p.Ext {
		return sendText(p.ID, text)
	}
	_, err := runOn(p.Host, p.tmuxCmd("send-keys", "-t", p.ID, "-l", "--", tmuxArg(text))+" && sleep 0.15 && "+p.tmuxCmd("send-keys", "-t", p.ID, "Enter")+
		" && "+p.tmuxCmd("set-option", "-p", "-t", p.ID, repliedOpt, strconv.FormatInt(nowMs(), 10)))
	return err
}

// sendRaw types text into the pane exactly as given, without pressing Enter.
// Multi-line text is pasted (bracketed); single-line text goes through send-keys -l.
func sendRaw(p Pane, text string) error {
	multi := strings.ContainsAny(text, "\n\r")
	text = tmuxArg(text) // every use below is an argument of a tmux command
	buf := bufName()
	if !p.Ext {
		if multi {
			if _, err := tmux("set-buffer", "-b", buf, "--", text); err != nil {
				return err
			}
			_, err := tmux("paste-buffer", "-p", "-d", "-b", buf, "-t", p.ID)
			if err != nil {
				_, _ = tmux("delete-buffer", "-b", buf)
			}
			stampPane(p)
			return err
		}
		_, err := tmux(append([]string{"send-keys", "-t", p.ID, "-l", "--", text}, stampArgs(p.ID)...)...)
		return err
	}
	var cmd string
	if multi {
		cmd = p.tmuxCmd("set-buffer", "-b", buf, "--", text) + " && " + p.tmuxCmd("paste-buffer", "-p", "-d", "-b", buf, "-t", p.ID)
	} else {
		cmd = p.tmuxCmd("send-keys", "-t", p.ID, "-l", "--", text)
	}
	_, err := runOn(p.Host, cmd+" && "+p.tmuxCmd("set-option", "-p", "-t", p.ID, repliedOpt, strconv.FormatInt(nowMs(), 10)))
	return err
}

// viewerArgv attaches to an external session from inside a tade pane (nested tmux, TMUX unset).
func viewerArgv(p Pane) []string {
	target := p.Session + ":" + strings.SplitN(p.Window, ".", 2)[0]
	sel := p.tmuxCmd("select-pane", "-t", p.ID)
	att := p.tmuxCmd("attach", "-t", target)
	if p.Host == "" {
		return []string{"sh", "-c", pathFix + "unset TMUX; " + sel + "; exec " + att}
	}
	return append([]string{"ssh", "-t"}, sshArgs(p.Host, pathFix+sel+"; exec "+att)...)
}

// ensureViewer returns the tade pane that mirrors an external session, creating it on demand.
func ensureViewer(p Pane) (string, error) {
	ps, _ := listPanes()
	for _, v := range ps {
		if v.Kind == "link" && v.Link == p.Name && !v.Dead {
			return v.ID, nil
		}
		if v.Kind == "link" && v.Link == p.Name && v.Dead {
			_, _ = tmux("kill-pane", "-t", v.ID)
		}
	}
	id, err := spawn(SpawnOpts{Name: "", Kind: "link", Dir: homeDirUser(), Mode: "link", Argv: viewerArgv(p), NoWrap: true})
	if err != nil {
		return "", err
	}
	setPaneOpt(id, "link", p.Name)
	return id, nil
}

func homeDirUser() string { h, _ := os.UserHomeDir(); return h }

// askScreen sends a prompt to an agent that does not know tade and returns what
// it printed, once its screen has settled. Works for any CLI on any host.
func askScreen(p Pane, q string, timeout time.Duration) (string, error) {
	before := capturePane(p, 300)
	if err := sendTextPane(p, q); err != nil {
		return "", err
	}
	deadline := time.Now().Add(timeout)
	last, stableSince, changed := before, time.Now(), false
	def := loadConfig().Agents[p.Kind]
	for time.Now().Before(deadline) {
		time.Sleep(700 * time.Millisecond)
		cur := capturePane(p, 300)
		if cur != last {
			last, stableSince, changed = cur, time.Now(), true
			continue
		}
		if changed && time.Since(stableSince) > 4*time.Second && classify(cur, def, false) != Working {
			return screenDelta(before, cur, q), nil
		}
	}
	return screenDelta(before, last, q), fmt.Errorf("timeout; partial output above")
}

// screenDelta returns the lines that appeared after the prompt was sent.
func screenDelta(before, after, q string) string {
	al := strings.Split(after, "\n")
	key := cutUTF8(q, 40)
	from := len(strings.Split(strings.TrimRight(before, "\n"), "\n")) - 1
	if from < 0 || from > len(al) {
		from = 0
	}
	start := -1
	for i := from; i < len(al); i++ { // first echo of the prompt after the old screen
		if strings.Contains(al[i], key) {
			start = i + 1
			break
		}
	}
	if start < 0 {
		for i := len(al) - 1; i >= 0; i-- { // TUIs redraw: fall back to the last echo
			if strings.Contains(al[i], key) {
				start = i + 1
				break
			}
		}
	}
	if start < 0 {
		start = from
	}
	var keep []string
	for _, l := range al[start:] {
		t := strings.TrimSpace(l)
		if t == "" || strings.Trim(t, "─│╭╮╰╯ >❯?") == "" || strings.Contains(t, "for shortcuts") || strings.HasPrefix(t, "⏵⏵") {
			continue
		}
		keep = append(keep, strings.TrimRight(l, " "))
	}
	return strings.Join(keep, "\n")
}

// tailscaleHosts lists online macOS/Linux peers from `tailscale status --json`.
func tailscaleHosts() []string {
	bin := "tailscale"
	if _, err := exec.LookPath(bin); err != nil {
		bin = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
	}
	out, err := exec.Command(bin, "status", "--json").Output()
	if err != nil {
		return nil
	}
	var st struct {
		Peer map[string]struct {
			HostName string
			DNSName  string
			OS       string
			Online   bool
		}
	}
	if json.Unmarshal(out, &st) != nil {
		return nil
	}
	var hs []string
	for _, p := range st.Peer {
		if p.Online && (p.OS == "macOS" || p.OS == "linux") {
			n := strings.TrimSuffix(p.DNSName, ".")
			if n == "" {
				n = p.HostName
			}
			hs = append(hs, n)
		}
	}
	sortStrings(hs)
	return hs
}

// normalizeHost accepts what people type: "ssh mini", "ssh -p 22 you@mini" → the destination.
func normalizeHost(h string) string {
	f := strings.Fields(strings.TrimSpace(h))
	if len(f) > 0 && f[0] == "ssh" {
		f = f[1:]
	}
	for i := 0; i < len(f); i++ {
		if strings.HasPrefix(f[i], "-") {
			if len(f[i]) == 2 && strings.ContainsRune("BbcDEeFIiJLlmOopQRSWw", rune(f[i][1])) && i+1 < len(f) { // option with a value, e.g. -p 22
				i++
			}
			continue
		}
		return f[i]
	}
	return ""
}

type sessionInfo struct {
	Machine string `json:"machine"`
	Name    string `json:"name"`
	Session string `json:"session"`
	Window  string `json:"window"`
	Command string `json:"command"`
	Agent   string `json:"agent"`
	Dir     string `json:"dir"`
	Repo    string `json:"repo"`    // git top-level folder
	Project string `json:"project"` // repo folder name
	Remote  string `json:"remote"`  // git origin
	Title   string `json:"title"`   // pane title (current task as the CLI reports it)
}

// inspectHost lists every tmux pane on a machine with the project it works in.
func inspectHost(h string) ([]sessionInfo, error) {
	sc := scanHost(h, true)
	if sc.Err != nil && len(sc.Panes) == 0 {
		return nil, sc.Err
	}
	ps := sc.Panes
	dirs := map[string]bool{}
	var script strings.Builder
	for _, p := range ps {
		if p.Dir != "" && !dirs[p.Dir] {
			dirs[p.Dir] = true
			d := shellQuote(p.Dir)
			script.WriteString(`t=$(git -C ` + d + ` rev-parse --show-toplevel 2>/dev/null); r=$(git -C ` + d + ` remote get-url origin 2>/dev/null); echo ` + d + `"|^|$t|^|$r"; `)
		}
	}
	info := map[string][2]string{}
	if script.Len() > 0 {
		out, _ := runOn(h, script.String())
		for _, l := range strings.Split(out, "\n") {
			f := strings.Split(l, sep)
			if len(f) == 3 {
				info[f[0]] = [2]string{f[1], f[2]}
			}
		}
	}
	var res []sessionInfo
	for _, p := range ps {
		gi := info[p.Dir]
		proj := filepath.Base(gi[0])
		if gi[0] == "" {
			proj = filepath.Base(p.Dir)
		}
		agent := ""
		if _, ok := agentCmds[p.Kind]; ok {
			agent = p.Kind
		}
		res = append(res, sessionInfo{hostLabel(h), p.Name, p.Session, p.Window, p.Kind, agent, p.Dir, gi[0], proj, gi[1], p.Title})
	}
	return res, nil
}

func cmdHosts(f flags) int {
	hs := loadHosts()
	for i := 1; i < len(f.pos); i++ {
		f.pos[i] = normalizeHost(f.pos[i])
	}
	sub := ""
	if len(f.pos) > 0 {
		sub = f.pos[0]
	}
	switch sub {
	case "add":
		for _, h := range f.pos[1:] {
			if _, err := runOn(h, "tmux -V"); err != nil {
				fmt.Printf("  ✗ %s: ssh/tmux failed (%v) — check `ssh %s tmux -V`\n", h, err, h)
				continue
			}
			hs = append(hs, h)
			fmt.Println("  ✓ added", h)
		}
		ok := saveHosts(dedupe(hs)) == nil
		for _, h := range f.pos[1:] {
			if !contains(hs, h) {
				continue
			}
			fmt.Printf("\n%s:\n", h)
			if res, err := inspectHost(h); err != nil {
				fmt.Printf("  could not inspect: %v\n", err)
			} else if len(res) == 0 {
				fmt.Fprintln(os.Stdout, "  "+noServerHint(h))
			} else {
				printSessions(res)
			}
		}
		fmt.Println("\nsaved to", hostsPath(), "(remove with `tade hosts rm <host>`)")
		return boolExit(ok)
	case "rm":
		var keep []string
		for _, h := range hs {
			drop := false
			for _, r := range f.pos[1:] {
				drop = drop || h == r
			}
			if !drop {
				keep = append(keep, h)
			}
		}
		return boolExit(saveHosts(keep) == nil)
	case "inspect", "sessions":
		h := ""
		if len(f.pos) > 1 {
			h = f.pos[1]
		}
		res, err := inspectHost(h)
		if err != nil {
			fmt.Fprintln(os.Stderr, "tade:", err)
			return 1
		}
		if f.on("json") {
			if len(res) == 0 {
				printNoServer(os.Stderr, h)
			}
			if res == nil {
				res = []sessionInfo{}
			}
			b, _ := json.MarshalIndent(res, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		if len(res) == 0 {
			printNoServer(os.Stderr, h)
			return 0
		}
		printSessions(res)
		return 0
	case "test":
		if len(f.pos) < 2 {
			fmt.Println("usage: tade hosts test <ssh-host>")
			return 2
		}
		return hostTest(f.pos[1])
	case "scan":
		for _, h := range tailscaleHosts() {
			if v, err := runOn(h, "tmux -V"); err == nil {
				fmt.Printf("  ✓ %-40s %s   (tade hosts add %s)\n", h, v, h)
			} else {
				fmt.Printf("  · %-40s no ssh/tmux\n", h)
			}
		}
	default:
		if len(hs) == 0 {
			fmt.Println("no hosts — `tade hosts add mac-mini` or `tade hosts scan` (Tailscale)")
		}
		for _, h := range hs {
			fmt.Println(" ", h)
		}
	}
	return 0
}

func printSessions(res []sessionInfo) {
	var rows [][]string
	for _, r := range res {
		rows = append(rows, []string{r.Name, r.Command, r.Project, r.Title, r.Dir})
	}
	printTable(os.Stdout, "  ", []string{"SESSION", "RUNS", "PROJECT", "TITLE", "FOLDER"}, rows, []int{40, 12, 24, 40})
}

func contains(s []string, x string) bool {
	for _, v := range s {
		if v == x {
			return true
		}
	}
	return false
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range s {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func boolExit(ok bool) int {
	if ok {
		return 0
	}
	return 1
}

// hostTest explains, step by step, why a machine can or cannot be linked.
func hostTest(h string) int {
	if out, err := runOn(h, "echo ok"); err != nil || out != "ok" {
		fmt.Printf("✗ ssh: cannot log in to %s without a password (%v)\n", h, err)
		fmt.Println("  fix: on that Mac turn on System Settings › General › Sharing › Remote Login,")
		fmt.Printf("       then run once in Terminal here: ssh-copy-id %s\n", h)
		return 1
	}
	fmt.Println("✓ ssh login works")
	v, err := runOn(h, "tmux -V")
	if err != nil {
		fmt.Println("✗ tmux not found on", h, "— install it there: brew install tmux")
		return 1
	}
	fmt.Println("✓", v)
	sc := scanHost(h, true)
	if sc.Total == 0 {
		fmt.Println("✓ ssh and tmux work, but:")
		printNoServer(os.Stdout, h)
		return 0
	}
	ai := 0
	sess := map[string]bool{}
	for _, p := range sc.Panes {
		sess[p.Session] = true
		if guessKind(p.Kind, "") != "" {
			ai++
		}
	}
	fmt.Printf("✓ %d tmux sessions, %d panes, %d running an AI CLI\n", len(sess), len(sc.Panes), ai)
	return 0
}

// paneListFmt is the per-pane format of discoverScript (socket path first), parsed by parseScan.
const paneListFmt = "|^|#{pane_id}|^|#{session_name}|^|#{window_index}|^|#{pane_index}|^|#{pane_current_command}|^|#{pane_title}|^|#{pane_current_path}|^|#{@tade_name}|^|#{pane_dead}|^|#{pane_pid}"

// localSocketDirs lists the tmux socket directories to visit, resolved and de-duplicated
// (on macOS /tmp is a symlink to /private/tmp). TADE_TMUX_DIR, when set, is the only one, so that a test
// instance never lists the person's real sessions.
func localSocketDirs() []string {
	u := strconv.Itoa(os.Getuid())
	var out []string
	seen := map[string]bool{}
	dirs := []string{filepath.Join(envOr("TMUX_TMPDIR", "/tmp"), "tmux-"+u), "/private/tmp/tmux-" + u, "/tmp/tmux-" + u}
	if d := os.Getenv("TADE_TMUX_DIR"); d != "" {
		dirs = []string{d}
	}
	for _, d := range dirs {
		r, err := filepath.EvalSymlinks(d)
		if err != nil || seen[r] {
			continue
		}
		if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	return out
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// liveSockets returns the unix sockets under dirs that a server still answers on. Stale sockets left
// by dead servers are skipped with one cheap connect() instead of spawning a tmux per socket.
func liveSockets(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if e.Type()&os.ModeSocket == 0 {
				continue
			}
			p := filepath.Join(d, e.Name())
			if sockAlive(p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// sockAlive reports whether something accepts connections on the unix socket (plain syscalls: the
// default build must not link net, AC29 memory budget). A dead server's leftover socket gives ECONNREFUSED.
func sockAlive(path string) bool {
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd)
	tv := syscall.Timeval{Usec: 300000}
	_ = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_SNDTIMEO, &tv)
	return syscall.Connect(fd, &syscall.SockaddrUnix{Name: path}) == nil
}

// discoverLocal is the in-process equivalent of discoverScript for this machine: no sh, no stale-socket
// tmux spawns, and the live servers are queried in parallel. Output format is identical (sorted, unique).
func discoverLocal() string {
	var socks []string
	for _, sk := range liveSockets(localSocketDirs()) {
		if filepath.Base(sk) != socket() { // tade's own server is not "outside": parseScan would drop it
			socks = append(socks, sk)
		}
	}
	if len(socks) == 0 {
		return ""
	}
	res := make([]string, len(socks))
	var wg sync.WaitGroup
	for i, sk := range socks {
		wg.Add(1)
		go func(i int, sk string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			c := exec.CommandContext(ctx, "tmux", "-u", "-S", sk, "list-panes", "-a", "-F", sk+paneListFmt)
			c.Env = append(cleanTmuxEnv(), "PATH=/opt/homebrew/bin:/usr/local/bin:"+os.Getenv("HOME")+"/.local/bin:"+os.Getenv("PATH"))
			b, _ := c.Output()
			res[i] = string(b)
		}(i, sk)
	}
	wg.Wait()
	// the queries' pipe buffers and goroutine stacks are one-off: hand them back (AC29 RSS budget)
	defer debug.FreeOSMemory()
	var lines []string
	for _, r := range res {
		for _, l := range strings.Split(r, "\n") {
			if l != "" {
				lines = append(lines, l)
			}
		}
	}
	sort.Strings(lines)
	var out []string
	for i, l := range lines {
		if i == 0 || l != lines[i-1] {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// Sessions tade creates for its own use. They share windows/panes with real agents (grouped viewers) or
// hold UI panes, so they must never be listed as agents.
const termSessPrefix = "_tadeterm_"

func isInternalSession(name string) bool {
	return strings.HasPrefix(name, termSessPrefix) || name == uiSession || name == poolSession
}
