package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFocusScript(t *testing.T) {
	s, err := focusScript("ttys003")
	if err != nil || !strings.Contains(s, `tty of t is "/dev/ttys003"`) || !strings.Contains(s, `tty of s is "/dev/ttys003"`) ||
		!strings.Contains(s, `application "Terminal" is running`) || !strings.Contains(s, `application id "com.googlecode.iterm2" is running`) ||
		!strings.Contains(s, "set selected of t to true") || !strings.Contains(s, "set index of w to 1") || !strings.Contains(s, "activate") {
		t.Fatalf("script: %v\n%s", err, s)
	}
	for _, bad := range []string{"", "pts/0", "ttys", `ttys0" & (do shell script "x") & "`, "ttys003\n", "ttys003 ", "/dev/ttys003", "ttyss1"} {
		if _, err := focusScript(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseEtime(t *testing.T) {
	for in, want := range map[string]int{"05:03": 303, "01:02:03": 3723, "2-01:00:00": 2*86400 + 3600, " 00:09 ": 9, "x": -1, "": -1, "1:2:3:4": -1} {
		if got := parseEtime(in); got != want {
			t.Errorf("%q = %d, want %d", in, got, want)
		}
	}
}

const psFixture = `  100 ??         10:00 /usr/bin/ssh -fN mini
  200 ttys001    59:00 ssh dev@mini
  201 ttys002    20:00 /usr/bin/ssh -p 22 dev@mini
  202 ttys003    05:00 ssh other
  203 ttys004  1-00:00:00 ssh dev@mini
  204 ttys005    30:00 vim ssh dev@mini`

func TestSSHCandidates(t *testing.T) {
	c := sshCandidates(psFixture, "dev@mini")
	if len(c) != 3 || c[0].pid != 200 || c[1].pid != 201 || c[2].pid != 203 {
		t.Fatalf("cands: %+v", c)
	}
	// "ssh dev@mini" typed as host also matches by destination
	if c := sshCandidates(psFixture, "ssh dev@mini"); len(c) != 3 {
		t.Fatalf("normalized: %+v", c)
	}
	if c := sshCandidates(psFixture, "other"); len(c) != 1 || c[0].tty != "ttys003" {
		t.Fatalf("other: %+v", c)
	}
	if c := sshCandidates(psFixture, "nothing"); len(c) != 0 {
		t.Fatal("matched an unrelated host")
	}
	if c := sshCandidates("  100 ??  10:00 ssh mini", "mini"); len(c) != 0 {
		t.Fatal("client without tty accepted")
	}
}

func TestParseSSHClientPort(t *testing.T) {
	env := "12345 ?? S 0:01 claude TERM=xterm SSH_CLIENT=100.64.0.2 51234 22 SSH_TTY=/dev/ttys001 HOME=/Users/x"
	if p, ok := parseSSHClientPort(env); !ok || p != 51234 {
		t.Fatalf("port = %d %v", p, ok)
	}
	if _, ok := parseSSHClientPort("claude TERM=xterm"); ok {
		t.Fatal("port from nothing")
	}
	lsof := "ssh 200 u 3u IPv4 0x1 0t0 TCP 192.168.1.5:51234->100.64.0.9:22 (ESTABLISHED)"
	if !lsofHasLocalPort(lsof, 51234) || lsofHasLocalPort(lsof, 22) || lsofHasLocalPort(lsof, 1234) {
		t.Fatal("lsof port match wrong")
	}
}

func TestPickSSHClientAmbiguity(t *testing.T) {
	cands := sshCandidates(psFixture, "dev@mini")
	envOut := "SSH_CLIENT=100.64.0.2 51234 22"
	lsofBy := map[string]string{
		"200": "ssh 200 u 3u IPv4 TCP 1.1.1.1:50000->2.2.2.2:22 (ESTABLISHED)",
		"201": "ssh 201 u 3u IPv4 TCP 1.1.1.1:51234->2.2.2.2:22 (ESTABLISHED)",
		"203": "ssh 203 u 3u IPv4 TCP 1.1.1.1:50002->2.2.2.2:22 (ESTABLISHED)",
	}
	fakeFocus(t, "darwin", func(name string, args []string) (string, error) {
		return lsofBy[args[3]], nil // lsof -nP -a -p <pid> -iTCP
	})
	oldOn := focusRunOn
	t.Cleanup(func() { focusRunOn = oldOn })
	focusRunOn = func(host, script string) (string, error) {
		if !strings.Contains(script, "ps eww -p 77") {
			t.Errorf("script = %q", script)
		}
		return envOut, nil
	}
	c, err := pickSSHClient("dev@mini", 77, cands)
	if err != nil || c.pid != 201 || c.tty != "ttys002" {
		t.Fatalf("pick = %+v %v", c, err)
	}
	const want = "several ssh windows to mini; can't tell which one"
	// no port match → refuse, never guess by age
	envOut = "SSH_CLIENT=100.64.0.2 40000 22"
	if _, err := pickSSHClient("dev@mini", 77, cands); err == nil || err.Error() != want {
		t.Fatalf("no match: %v", err)
	}
	// two clients show the same port → still ambiguous
	envOut = "SSH_CLIENT=100.64.0.2 51234 22"
	lsofBy["200"] = lsofBy["201"]
	if _, err := pickSSHClient("dev@mini", 77, cands); err == nil || err.Error() != want {
		t.Fatalf("two matches: %v", err)
	}
	// remote lookup fails or has no SSH_CLIENT → refuse
	focusRunOn = func(string, string) (string, error) { return "", os.ErrNotExist }
	if _, err := pickSSHClient("dev@mini", 77, cands); err == nil || err.Error() != want {
		t.Fatalf("lookup fail: %v", err)
	}
	focusRunOn = func(string, string) (string, error) { return "claude TERM=x", nil }
	if _, err := pickSSHClient("dev@mini", 77, cands); err == nil || err.Error() != want {
		t.Fatalf("no env: %v", err)
	}
	// single candidate: no lookup at all
	focusRunOn = func(string, string) (string, error) { t.Error("remote lookup for a single candidate"); return "", nil }
	if c, err := pickSSHClient("dev@mini", 77, cands[:1]); err != nil || c.pid != 200 {
		t.Fatalf("single: %+v %v", c, err)
	}
}

func TestFocusTTYAutomationDenied(t *testing.T) {
	for _, tc := range []struct{ msg, app string }{
		{"execution error: Not authorized to send Apple events to Terminal. (-1743)", "Terminal"},
		{"iTerm got an error: osascript is not allowed assistive access", "iTerm"},
	} {
		fakeFocus(t, "darwin", func(string, []string) (string, error) { return "", errors.New(tc.msg) })
		_, err := focusTTY("ttys001")
		want := "Tade needs permission to control " + tc.app + ": System Settings › Privacy & Security › Automation"
		if err == nil || err.Error() != want {
			t.Errorf("%q: err = %v", tc.msg, err)
		}
	}
	// any other failure stays "not found"
	fakeFocus(t, "darwin", func(string, []string) (string, error) { return "", errors.New("exit status 1") })
	if ok, err := focusTTY("ttys001"); ok || err != nil {
		t.Fatalf("other error: %v %v", ok, err)
	}
}

type focusCall struct{ name, args string }

func fakeFocus(t *testing.T, osName string, handler func(name string, args []string) (string, error)) *[]focusCall {
	t.Helper()
	var calls []focusCall
	oldOS, oldRun, oldOn := focusGOOS, focusRun, focusRunOn
	focusGOOS = osName
	focusRun = func(name string, args ...string) (string, error) {
		calls = append(calls, focusCall{name, strings.Join(args, " ")})
		return handler(name, args)
	}
	t.Cleanup(func() { focusGOOS, focusRun, focusRunOn = oldOS, oldRun, oldOn })
	return &calls
}

func focusSetup(t *testing.T, sf sessFile) {
	t.Helper()
	sess := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", sess)
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TADE_SOCKET", "tadefocus"+time.Now().Format("150405.000"))
	writeSessFile(t, sess, sf)
}

func TestFocusLocalLoose(t *testing.T) {
	sf := sfx(os.Getpid(), hidA, "", "interactive", "cli", time.Now())
	focusSetup(t, sf)
	calls := fakeFocus(t, "darwin", func(name string, args []string) (string, error) {
		if name == "ps" {
			return " ttys007 ", nil
		}
		return "ok", nil
	})
	if err := runFocus("local/11111111", ""); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || (*calls)[0].name != "ps" || (*calls)[1].name != "osascript" || !strings.Contains((*calls)[1].args, `"/dev/ttys007"`) {
		t.Fatalf("calls = %+v", *calls)
	}
	// not found by osascript
	fakeFocus(t, "darwin", func(name string, args []string) (string, error) {
		if name == "ps" {
			return "ttys007", nil
		}
		return "none", nil
	})
	if err := runFocus("local/11111111", ""); err == nil || err.Error() != "can't find the terminal window for local/11111111" {
		t.Fatalf("err = %v", err)
	}
	// no tty
	fakeFocus(t, "darwin", func(name string, args []string) (string, error) { return "??", nil })
	if err := runFocus("local/11111111", ""); err == nil || !strings.Contains(err.Error(), "can't find the terminal window") {
		t.Fatalf("err = %v", err)
	}
	// hostile tty output never reaches osascript
	calls = fakeFocus(t, "darwin", func(name string, args []string) (string, error) { return `ttys1" & (do shell script "id")`, nil })
	if err := runFocus("local/11111111", ""); err == nil {
		t.Fatal("expected error")
	}
	for _, c := range *calls {
		if c.name == "osascript" {
			t.Fatalf("osascript ran with hostile tty: %+v", c)
		}
	}
}

func TestFocusErrorPaths(t *testing.T) {
	desktop := sfx(os.Getpid(), hidA, "", "interactive", "claude-desktop", time.Now())
	focusSetup(t, desktop)
	fakeFocus(t, "darwin", func(string, []string) (string, error) { return "", nil })
	if err := runFocus("local/11111111", ""); err == nil || err.Error() != "this one lives in the Claude desktop app" {
		t.Fatalf("desktop: %v", err)
	}
	fakeFocus(t, "linux", func(string, []string) (string, error) { return "", nil })
	if err := runFocus("local/11111111", ""); err == nil || err.Error() != "not supported on this OS" {
		t.Fatalf("linux: %v", err)
	}
	fakeFocus(t, "darwin", func(string, []string) (string, error) { return "", nil })
	if err := runFocus("local/ffffffff", ""); err == nil {
		t.Fatal("unknown ref accepted")
	}
	ended := sfx(2147483000, hidB, "", "interactive", "cli", time.Now())
	focusSetup(t, ended)
	if err := runFocus("local/22222222", ""); err == nil || !strings.Contains(err.Error(), "ended") {
		t.Fatalf("ended: %v", err)
	}
}

// Remote path with one ssh client: no lookup, straight to the tty script.
func TestFocusRemoteSingleClient(t *testing.T) {
	cands := sshCandidates(psFixture, "other")
	c, err := pickSSHClient("other", 1, cands)
	if err != nil || c.tty != "ttys003" {
		t.Fatalf("pick = %+v %v", c, err)
	}
	if s, err := focusScript(c.tty); err != nil || !strings.Contains(s, "/dev/ttys003") {
		t.Fatalf("script: %v", err)
	}
}
