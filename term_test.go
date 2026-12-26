package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestTermArgvTadeOwned(t *testing.T) {
	t.Setenv("TADE_SOCKET", "")
	a := termArgv(Pane{ID: "%7", Name: "dev"}, "$3", "@5", 42)
	got := strings.Join(a, " ")
	want := "tmux -u -L tade has-session -t $3 ; new-session -s _tadeterm_42 -t $3 ; set-option destroy-unattached on ; set-option status off ; select-window -t @5 ; select-pane -t %7"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestTermArgvTadeSocketEnv(t *testing.T) {
	t.Setenv("TADE_SOCKET", "sandbox")
	a := termArgv(Pane{ID: "%1"}, "$0", "@0", 1)
	if a[2] != "-L" || a[3] != "sandbox" {
		t.Fatalf("socket not honoured: %v", a)
	}
}

func TestTermArgvLinkedLocal(t *testing.T) {
	a := termArgv(Pane{ID: "%2", Ext: true, Sock: "/private/tmp/tmux-501/default"}, "$1", "@2", 9)
	if a[0] != "tmux" || a[2] != "-S" || a[3] != "/private/tmp/tmux-501/default" || a[4] != "has-session" {
		t.Fatalf("unexpected %v", a)
	}
}

func TestTermArgvLinkedRemote(t *testing.T) {
	p := Pane{ID: "%4", Ext: true, Host: "mini", Sock: "/tmp/tmux-501/it's"}
	a := termArgv(p, "$2", "@9", 77)
	if a[0] != "ssh" || a[1] != "-tt" {
		t.Fatalf("want ssh -tt, got %v", a[:2])
	}
	j := strings.Join(a, " ")
	for _, w := range []string{"ControlMaster=auto", "ControlPath=", "ControlPersist=10m"} {
		if !strings.Contains(j, w) {
			t.Fatalf("missing %s in %s", w, j)
		}
	}
	remote := a[len(a)-1]
	if a[len(a)-2] != "mini" {
		t.Fatalf("host not second to last: %v", a)
	}
	for _, w := range []string{"LANG=en_US.UTF-8", "exec tmux -u -S '/tmp/tmux-501/it'\\''s'", "'has-session' '-t' '$2' ';' 'new-session' '-s' '_tadeterm_77' '-t' '$2'", "'select-window' '-t' '@9'", "'select-pane' '-t' '%4'", "'destroy-unattached' 'on'"} {
		if !strings.Contains(remote, w) {
			t.Fatalf("remote command lacks %q:\n%s", w, remote)
		}
	}
}

func TestTermNoSuchAgent(t *testing.T) {
	t.Setenv("TADE_SOCKET", "tade-test-noserver-term")
	if rc := cmdTerm(parse([]string{"--print", "nobody-here"})); rc == 0 {
		t.Fatal("expected failure for unknown agent")
	}
	if rc := cmdTerm(parse([]string{})); rc == 0 {
		t.Fatal("expected usage failure")
	}
}

// termTestServer is a private tmux server with one agent session and a newer grouped viewer of it, the
// one tmux prefers when asked which session a pane is in.
func termTestServer(t *testing.T) (dir string, p Pane, sess, win, viewer string) {
	t.Helper()
	needTmux(t)
	dir, err := os.MkdirTemp("/tmp", "tl") // short: a unix socket path has a small limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TADE_SOCKET", "tl")
	t.Cleanup(func() { _, _ = tmux("kill-server") })
	must := func(args ...string) string {
		out, err := tmux(args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	f := strings.Fields(must("-f", "/dev/null", "new-session", "-d", "-P", "-F", "#{pane_id} #{session_id} #{window_id}", "-s", "a|^|b", "sleep 60"))
	p, sess, win = Pane{ID: f[0], Name: "dev"}, f[1], f[2]
	viewer = must("new-session", "-d", "-P", "-F", "#{session_id}", "-s", termSessPrefix+"1", "-t", sess)
	return dir, p, sess, win, viewer
}

func TestTermLocateSkipsViewers(t *testing.T) {
	dir, p, sess, win, viewer := termTestServer(t)
	linked := Pane{ID: p.ID, Name: "linked", Ext: true, Sock: filepath.Join(dir, "tmux-"+strconv.Itoa(os.Getuid()), "tl")}
	for _, q := range []Pane{p, linked} {
		s, w, err := termLocate(q)
		if err != nil || s != sess || w != win {
			t.Fatalf("%s: got %q %q %v, want %q %q (viewer is %s)", q.Name, s, w, err, sess, win, viewer)
		}
	}
	// only a viewer still holds the pane: better that than nothing
	if _, err := tmux("kill-session", "-t", sess); err != nil {
		t.Fatal(err)
	}
	if s, _, err := termLocate(p); err != nil || s != viewer {
		t.Fatalf("viewer only: got %q %v, want %q", s, err, viewer)
	}
	if _, _, err := termLocate(Pane{ID: "%999", Name: "gone"}); err == nil {
		t.Fatal("expected failure for a pane that does not exist")
	}
}

// The argv runs on a real PTY: the pane of a second, outer tmux server.
func TestTermAttachNeverStartsAShell(t *testing.T) {
	dir, p, sess, win, viewer := termTestServer(t)
	outer := func(args ...string) {
		c := exec.Command("tmux", append([]string{"-L", "outer", "-f", "/dev/null"}, args...)...)
		c.Env = cleanTmuxEnv()
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("outer tmux: %v: %s", err, out)
		}
	}
	t.Cleanup(func() {
		c := exec.Command("tmux", "-L", "outer", "kill-server")
		c.Env = cleanTmuxEnv()
		_ = c.Run()
	})
	run := func(sessID string, pid int) (rc string) {
		q := []string{"env", "-u", "TMUX"}
		for _, a := range termArgv(p, sessID, win, pid) {
			q = append(q, shellQuote(a))
		}
		rc = filepath.Join(dir, "rc"+strconv.Itoa(pid))
		outer("new-session", "-d", "-s", "pty"+strconv.Itoa(pid), strings.Join(q, " ")+"; echo $? >"+rc+".tmp; mv "+rc+".tmp "+rc)
		return rc
	}
	clients := func() string {
		out, _ := tmux("list-clients", "-F", "#{session_name}")
		return out
	}

	run(sess, 2)
	eventually(t, "attached", func() bool { return clients() == termSessPrefix+"2" })

	if _, err := tmux("kill-session", "-t", viewer); err != nil {
		t.Fatal(err)
	}
	rc := run(viewer, 3) // the session located a moment ago is gone
	eventually(t, "ended or attached", func() bool {
		_, err := os.Stat(rc)
		return err == nil || strings.Contains(clients(), termSessPrefix+"3")
	})
	if out, _ := tmux("list-sessions", "-F", "#{session_name}"); strings.Contains(out, termSessPrefix+"3") {
		t.Fatalf("a new session was started:\n%s", out)
	}
	code, err := os.ReadFile(rc)
	if err != nil || strings.TrimSpace(string(code)) == "0" {
		t.Fatalf("want a non-zero exit, got %q %v", code, err)
	}
}
