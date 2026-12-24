package main

import (
	"strings"
	"testing"
)

func TestTermArgvTadeOwned(t *testing.T) {
	t.Setenv("TADE_SOCKET", "")
	a := termArgv(Pane{ID: "%7", Name: "dev"}, "$3", "@5", 42)
	got := strings.Join(a, " ")
	want := "tmux -u -L tade new-session -s _tadeterm_42 -t $3 ; set-option destroy-unattached on ; set-option status off ; select-window -t @5 ; select-pane -t %7"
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
	if a[0] != "tmux" || a[2] != "-S" || a[3] != "/private/tmp/tmux-501/default" || a[4] != "new-session" {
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
	for _, w := range []string{"LANG=en_US.UTF-8", "exec tmux -u -S '/tmp/tmux-501/it'\\''s'", "'new-session' '-s' '_tadeterm_77' '-t' '$2'", "'select-window' '-t' '@9'", "'select-pane' '-t' '%4'", "'destroy-unattached' 'on'"} {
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
