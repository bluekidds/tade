package main

// AC-FOCUS: `tade focus <ref|agent>` brings the window a session lives in to the front.
// A Tade agent: select its pane. A loose local session (macOS): the Terminal / iTerm2 tab that owns its tty.
// A loose remote session: the local ssh client window that carries it. Never launches an app.

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var (
	ttyRe = lazyRe(`^ttys?[0-9]+$`)

	focusGOOS  = runtime.GOOS
	focusRunOn = runOn
	// focusRun runs a local command (replaced in tests; osascript is never run by tests).
	focusRun = func(name string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, name, args...).Output()
		return strings.TrimRight(string(out), "\n"), err
	}
)

// focusScript builds the AppleScript for one validated tty. Only Terminal / iTerm2 that are already running are touched.
func focusScript(tty string) (string, error) {
	if !ttyRe().MatchString(tty) {
		return "", fmt.Errorf("unexpected terminal device %q", tty)
	}
	dev := `"/dev/` + tty + `"`
	return `if application "Terminal" is running then
	tell application "Terminal"
		repeat with w in windows
			repeat with t in tabs of w
				if tty of t is ` + dev + ` then
					set selected of t to true
					set index of w to 1
					activate
					return "ok"
				end if
			end repeat
		end repeat
	end tell
end if
if application id "com.googlecode.iterm2" is running then
	tell application id "com.googlecode.iterm2"
		repeat with w in windows
			repeat with t in tabs of w
				repeat with s in sessions of t
					if tty of s is ` + dev + ` then
						select w
						select t
						select s
						activate
						return "ok"
					end if
				end repeat
			end repeat
		end repeat
	end tell
end if
return "none"`, nil
}

// focusTTY raises the terminal tab that owns tty. false: not found.
func focusTTY(tty string) (bool, error) {
	sc, err := focusScript(tty)
	if err != nil {
		return false, err
	}
	out, err := focusRun("osascript", "-e", sc)
	if err != nil {
		msg := err.Error()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			msg += " " + string(ee.Stderr)
		}
		if osascriptDenied(msg) {
			return false, errAutomationDenied(msg)
		}
		return false, nil
	}
	return strings.TrimSpace(out) == "ok", nil
}

// osascriptDenied: the macOS Automation permission for the terminal app was refused (error -1743).
func osascriptDenied(stderr string) bool {
	return strings.Contains(stderr, "-1743") || strings.Contains(strings.ToLower(stderr), "not allowed")
}

func errAutomationDenied(stderr string) error {
	app := "Terminal"
	if strings.Contains(strings.ToLower(stderr), "iterm") {
		app = "iTerm"
	}
	return fmt.Errorf("Tade needs permission to control %s: System Settings › Privacy & Security › Automation", app)
}

// parseEtime turns ps etime ([[dd-]hh:]mm:ss) into seconds; -1 when unparsable.
func parseEtime(s string) int {
	s = strings.TrimSpace(s)
	days := 0
	if i := strings.IndexByte(s, '-'); i >= 0 {
		d, err := strconv.Atoi(s[:i])
		if err != nil {
			return -1
		}
		days, s = d, s[i+1:]
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return -1
	}
	n := 0
	for _, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return -1
		}
		n = n*60 + v
	}
	return n + days*86400
}

type sshClient struct {
	pid  int
	tty  string
	secs int
}

// sshCandidates reads `ps -axo pid=,tty=,etime=,command=` and returns the interactive ssh clients (with a terminal)
// whose arguments name host.
func sshCandidates(psOut, host string) []sshClient {
	targets := map[string]bool{host: true}
	if n := normalizeHost(host); n != "" {
		targets[n] = true
	}
	var cands []sshClient
	for _, l := range strings.Split(psOut, "\n") {
		f := strings.Fields(l)
		if len(f) < 5 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		tty, secs := f[1], parseEtime(f[2])
		if err != nil || !ttyRe().MatchString(tty) || secs < 0 {
			continue
		}
		argv := f[3:]
		prog := argv[0]
		if i := strings.LastIndexByte(prog, '/'); i >= 0 {
			prog = prog[i+1:]
		}
		if prog != "ssh" {
			continue
		}
		for _, a := range argv[1:] {
			if targets[a] {
				cands = append(cands, sshClient{pid, tty, secs})
				break
			}
		}
	}
	return cands
}

var (
	sshClientEnvRe = lazyRe(`SSH_CLIENT=\S+ (\d+) \d+`)
	lsofLocalRe    = lazyRe(`:(\d+)->`)
)

// parseSSHClientPort finds `SSH_CLIENT=<ip> <srcport> <dstport>` in `ps eww` output of a remote process: the source
// port is the local port of the ssh client that carries that session.
func parseSSHClientPort(psEnv string) (int, bool) {
	m := sshClientEnvRe().FindStringSubmatch(psEnv)
	if m == nil {
		return 0, false
	}
	p, err := strconv.Atoi(m[1])
	return p, err == nil && p > 0
}

// lsofHasLocalPort: does `lsof -nP -a -p <pid> -iTCP` output show a connection from local port port?
func lsofHasLocalPort(lsofOut string, port int) bool {
	for _, m := range lsofLocalRe().FindAllStringSubmatch(lsofOut, -1) {
		if n, _ := strconv.Atoi(m[1]); n == port {
			return true
		}
	}
	return false
}

func errSeveralWindows(host string) error {
	return fmt.Errorf("several ssh windows to %s; can't tell which one", hostLabel(host))
}

// pickSSHClient chooses the ssh client window that carries remote process pid. One candidate: that one. Several:
// match the remote session's $SSH_CLIENT source port against the clients' local ports (lsof); never guess.
func pickSSHClient(host string, pid int, cands []sshClient) (sshClient, error) {
	switch len(cands) {
	case 0:
		return sshClient{}, errNoWindow(host)
	case 1:
		return cands[0], nil
	}
	out, err := focusRunOn(host, "ps eww -p "+strconv.Itoa(pid)+" 2>/dev/null")
	if err != nil {
		return sshClient{}, errSeveralWindows(host)
	}
	port, ok := parseSSHClientPort(out)
	if !ok {
		return sshClient{}, errSeveralWindows(host)
	}
	var hit []sshClient
	for _, c := range cands {
		lo, err := focusRun("lsof", "-nP", "-a", "-p", strconv.Itoa(c.pid), "-iTCP")
		if err == nil && lsofHasLocalPort(lo, port) {
			hit = append(hit, c)
		}
	}
	if len(hit) != 1 {
		return sshClient{}, errSeveralWindows(host)
	}
	return hit[0], nil
}

func focusAgentPane(p Pane) error {
	id := p.ID
	if p.Ext {
		var err error
		if id, err = ensureViewer(p); err != nil {
			return err
		}
	}
	return show(id, true)
}

func errNoWindow(target string) error {
	return fmt.Errorf("can't find the terminal window for %s", target)
}

// runFocus returns an error for exit 1.
func runFocus(target, hostFlag string) error {
	if p, ok := findAgent(target); ok {
		return focusAgentPane(p)
	}
	if focusGOOS != "darwin" {
		return fmt.Errorf("not supported on this OS")
	}
	host, pid, wantSID, err := findLoose(target, hostFlag)
	if err != nil {
		return err
	}
	e, err := readSessionOn(host, pid)
	if err != nil {
		return err
	}
	if wantSID != "" && e.sf.SessionID != wantSID {
		return fmt.Errorf("pid %d now belongs to another conversation; nothing changed", pid)
	}
	if e.sf.Entrypoint == "claude-desktop" {
		return fmt.Errorf("this one lives in the Claude desktop app")
	}
	if !e.alive {
		return fmt.Errorf("that conversation has ended; resume it with `tade protect %s`", target)
	}
	var tty string
	if isLocalHost(host) {
		out, err := focusRun("ps", "-o", "tty=", "-p", strconv.Itoa(pid))
		if err != nil {
			return errNoWindow(target)
		}
		tty = strings.TrimSpace(out)
	} else {
		out, err := focusRun("ps", "-axo", "pid=,tty=,etime=,command=")
		if err != nil {
			return errNoWindow(target)
		}
		cands := sshCandidates(out, host)
		if len(cands) == 0 {
			return errNoWindow(target)
		}
		c, err := pickSSHClient(host, pid, cands)
		if err != nil {
			return err
		}
		tty = c.tty
	}
	if !ttyRe().MatchString(tty) {
		return errNoWindow(target)
	}
	ok, err := focusTTY(tty)
	if err != nil {
		return err
	}
	if !ok {
		return errNoWindow(target)
	}
	return nil
}

func cmdFocus(f flags) int {
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade focus <ref|agent> [--host H]"))
	}
	if err := runFocus(f.pos[0], f.get("host")); err != nil {
		return die(err)
	}
	return 0
}
