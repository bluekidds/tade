package main

// AC-OSS 20: scripts sent over ssh run in the login shell (zsh on macOS), with folders that match no glob.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOSS20ScriptsInEmptyFolders(t *testing.T) {
	home := t.TempDir()
	empty := func(name string) string {
		d := filepath.Join(home, name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	sessions, projects, sockets := empty("sessions"), empty("projects"), empty("sockets")
	empty("tmux/tmux-" + strconv.Itoa(os.Getuid()))
	env := append(cleanTmuxEnv(), "HOME="+home, "TMUX_TMPDIR="+filepath.Join(home, "tmux"),
		"TADE_CLAUDE_SESSIONS="+sessions, "TADE_CLAUDE_PROJECTS="+projects, "TADE_TMUX_DIR="+sockets)
	sid := "01234567-89ab-cdef-0123-456789abcdef"
	scripts := map[string]string{
		"discover": discoverScript,
		"loose":    remoteLooseScript,
		"feed":     remoteFeedScript,
		"follow":   remoteFollowScript(sid),
		"history":  remoteHistScript(5, ""),
		"histID":   remoteHistScript(5, sid),
		"histPfx":  remoteHistScript(5, "0123"),
		"sessions": remoteSessionsScript,
		"dirs":     remoteDirsScript(projects),
		// the loops go on after a glob that matches nothing
		"glob": `for f in "$HOME"/sessions/*.json; do [ -f "$f" ] && echo bad; done; echo end`,
	}
	for _, shell := range []string{"sh", "bash", "dash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skip(shell + " not installed")
			}
			for name, script := range scripts {
				c := exec.Command(shell, "-c", pathFix+script)
				c.Env = env
				var errb strings.Builder
				c.Stderr = &errb
				out, err := c.Output() // stdin is at end of file, which ends the follow script
				if err != nil || strings.Contains(errb.String(), "no matches found") {
					t.Errorf("%s: %v, stderr %q", name, err, errb.String())
				}
				if name == "glob" && string(out) != "end\n" {
					t.Errorf("glob: %q", out)
				}
				if name == "follow" && !strings.Contains(string(out), followMark+"none") {
					t.Errorf("follow: %q", out)
				}
			}
		})
	}
}
