package main

// `tade term <agent>`: turn the calling PTY into a real tmux client showing one agent's pane.
// The Mac app runs this inside a terminal emulator view (SwiftTerm), so typing, cursor, colours,
// mouse, resize and scrollback are tmux's own — nothing is polled or re-drawn by the app.
//
// The viewer attaches through a throwaway GROUPED session (`new-session -t <target>`): it shares the
// target's windows but has its own "current window", so selecting the agent's window here never
// changes what the user's own terminal or the TUI is looking at. `destroy-unattached` removes the
// grouped session on detach/exit; the target session is never killed or renamed.
// Every viewer is in the group of its target, so two things matter: termLocate never attaches to another
// viewer's session (it is destroyed when that client leaves), and `has-session` heads the command
// sequence, because `new-session -t <gone id>` would make a new group and start a shell in it.
// Edge case: an agent shown on the `_ui` stage window is attached the same way (the viewer then also
// sees that window's sidebar pane next to it); it works, it is just not pretty.

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const termInfoSep = "|^|"

// termTmuxArgs is the tmux command line (after the socket selector) that attaches a grouped viewer.
func termTmuxArgs(p Pane, sessID, winID string, pid int) []string {
	return []string{
		// a failure here drops the rest of the sequence
		"has-session", "-t", sessID,
		";", "new-session", "-s", fmt.Sprintf("_tadeterm_%d", pid), "-t", sessID,
		";", "set-option", "destroy-unattached", "on",
		";", "set-option", "status", "off",
		";", "select-window", "-t", winID,
		";", "select-pane", "-t", p.ID,
	}
}

// termArgv returns the program and argv that `tade term` execs.
func termArgv(p Pane, sessID, winID string, pid int) []string {
	args := termTmuxArgs(p, sessID, winID, pid)
	if p.Ext && p.Host != "" && p.Host != "local" {
		q := []string{"exec", "tmux", "-u", "-S", shellQuote(p.Sock)}
		for _, a := range args {
			q = append(q, shellQuote(a))
		}
		remote := `PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$PATH"; export PATH; LANG=en_US.UTF-8; LC_ALL=en_US.UTF-8; export LANG LC_ALL; ` +
			strings.Join(q, " ")
		// -tt: force a PTY even though ssh's own stdin is already a tty (and when it is not)
		a := append([]string{"-tt"}, sshArgs(p.Host, remote)...)
		// an interactive session must be allowed to prompt/queue; BatchMode stays (no password prompts)
		return append([]string{"ssh"}, a...)
	}
	sock := []string{"-L", socket()}
	if p.Ext {
		sock = []string{"-S", p.Sock}
	}
	out := []string{"tmux", "-u"}
	out = append(out, sock...)
	return append(out, args...)
}

// paneHome picks, from "pane|session id|window id|session name" lines, the session and window a pane is
// attached through. A `tade term` viewer is taken only when no other session holds the pane; the sidebar's
// watch session never, since a viewer must not be grouped with it.
func paneHome(lines, pane string) (sessID, winID string) {
	for _, line := range strings.Split(lines, "\n") {
		parts := strings.SplitN(line, termInfoSep, 4)
		if len(parts) != 4 || parts[0] != pane || parts[1] == "" || parts[2] == "" || parts[3] == watchSession {
			continue
		}
		viewer := strings.HasPrefix(parts[3], termSessPrefix)
		if sessID == "" || !viewer {
			sessID, winID = parts[1], parts[2]
		}
		if !viewer {
			break
		}
	}
	return sessID, winID
}

// termLocate asks the pane's tmux server which session and window it lives in. A pane is listed once per
// session of its group, and once more where its window is linked (AC-PUSH).
func termLocate(p Pane) (sessID, winID string, err error) {
	// the session name goes last: it may contain the separator
	const f = "#{pane_id}" + termInfoSep + "#{session_id}" + termInfoSep + "#{window_id}" + termInfoSep + "#{session_name}"
	var out string
	if !p.Ext {
		out, err = tmux("list-panes", "-a", "-F", f)
	} else {
		out, err = runOn(p.Host, p.tmuxCmd("list-panes", "-a", "-F", f))
	}
	if err != nil {
		return "", "", fmt.Errorf("cannot locate %s: %v", p.Name, err)
	}
	sessID, winID = paneHome(out, p.ID)
	if sessID == "" {
		return "", "", fmt.Errorf("cannot locate %s: no tmux session holds pane %s", p.Name, p.ID)
	}
	return sessID, winID, nil
}

func cmdTerm(f flags) int {
	if len(f.pos) < 1 {
		return die(fmt.Errorf("usage: tade term [--print] <agent>"))
	}
	p, ok := findAgent(strings.Join(f.pos, " "))
	if !ok {
		return die(fmt.Errorf("no such agent"))
	}
	sess, win, err := termLocate(p)
	if err != nil {
		return die(err)
	}
	argv := termArgv(p, sess, win, os.Getpid())
	if f.on("print") {
		for i, a := range argv {
			if i > 0 {
				fmt.Print(" ")
			}
			fmt.Print(shellQuote(a))
		}
		fmt.Println()
		return 0
	}
	bin, err := exec.LookPath(argv[0])
	if err != nil {
		for _, d := range []string{"/opt/homebrew/bin", "/usr/local/bin", "/usr/bin"} {
			if _, e := os.Stat(d + "/" + argv[0]); e == nil {
				bin, err = d+"/"+argv[0], nil
				break
			}
		}
		if err != nil {
			return die(fmt.Errorf("%s not found", argv[0]))
		}
	}
	env := cleanTmuxEnv()
	env = append(env, "LANG=en_US.UTF-8", "LC_ALL=en_US.UTF-8")
	if os.Getenv("TERM") == "" {
		env = append(env, "TERM=xterm-256color")
	}
	if err := syscall.Exec(bin, argv, env); err != nil {
		return die(err)
	}
	return 0
}
