package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tmux drops a ";" at the end of an argument; every way of sending text must keep it.
var semiTexts = []string{"return x;", `find . -exec ls {} \;`, ";", "a;;", "x; y", "one;\ntwo;"}

func TestSemiTextArrives(t *testing.T) {
	needTmux(t)
	sock := privateTmux(t, "semi")
	sockPath := ""
	for _, c := range []struct {
		name string
		send func(p Pane, text string) error
		ext  bool
		tail string // what follows the text in the pane's input
	}{
		{"sendText", func(p Pane, s string) error { return sendText(p.ID, s) }, false, "\n"},
		{"sendRaw", sendRaw, false, ""},
		{"sendRaw ext", sendRaw, true, ""},
		{"sendTextPane ext", sendTextPane, true, "\n"},
	} {
		for i, text := range semiTexts {
			if c.name == "sendTextPane ext" && strings.Contains(text, "\n") {
				continue // typed key by key: a newline arrives as the terminal sends it
			}
			out := filepath.Join(t.TempDir(), "got"+strconv.Itoa(i))
			id, err := tmux("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", "s"+strconv.FormatInt(time.Now().UnixNano(), 10),
				"sh", "-c", "stty raw -echo; : > "+out+".ready; exec cat > "+out)
			if err != nil {
				t.Fatal(err)
			}
			if sockPath == "" {
				sockPath, _ = tmux("display-message", "-p", "#{socket_path}")
			}
			waitFor(t, func() bool { _, err := os.Stat(out + ".ready"); return err == nil })
			p := Pane{ID: id}
			if c.ext {
				p = Pane{ID: id, Ext: true, Sock: sockPath}
			}
			if err := c.send(p, text); err != nil {
				t.Fatalf("%s %q on %s: %v", c.name, text, sock, err)
			}
			// a paste turns newlines into carriage returns, Enter is one
			want := strings.ReplaceAll(text+c.tail, "\n", "\r")
			var got []byte
			for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && string(got) != want; time.Sleep(20 * time.Millisecond) {
				got, _ = os.ReadFile(out)
			}
			if string(got) != want {
				t.Errorf("%s: sent %q, the pane got %q", c.name, text, got)
			}
		}
	}
}

func TestSemiSpawnArgv(t *testing.T) {
	needTmux(t)
	privateTmux(t, "semiarg")
	if _, err := tmux("new-session", "-d", "-s", uiSession, "cat"); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "argv")
	args := []string{"sh", "-c", `printf '[%s]' "$@" > "$0.tmp" && mv "$0.tmp" "$0"; sleep 5`, out, "return x;", `\;`, ";"}
	if _, err := spawn(SpawnOpts{Name: "a", Kind: "claude", Dir: t.TempDir(), Argv: args, NoWrap: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := os.Stat(out); return err == nil })
	if b, _ := os.ReadFile(out); string(b) != `[return x;][\;][;]` {
		t.Fatalf("argv: %s", b)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timeout")
		}
	}
}

// A local script that runs too long gets SIGTERM, so its cleanup runs; runOn still returns on time.
func TestRunOnTimeoutCleansUp(t *testing.T) {
	const limit = 4 * time.Second
	for _, c := range []struct{ name, child string }{
		{"foreground child", "sleep 30"},
		{"child that ignores SIGTERM", `sh -c 'trap "" TERM; exec sleep 30'`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			// nested like the ctx script: sh -c inside runOn's sh -c
			script := "sh -c " + shellQuote(tmpDirSh+"\ntdinit; : > \"$TADE_TD/f\"; "+c.child)
			start := time.Now()
			_, err := runOn("", script)
			took := time.Since(start)
			if err == nil || took < limit || took > limit+900*time.Millisecond {
				t.Fatalf("took %s, err %v", took, err)
			}
			if c.name == "foreground child" {
				if es, _ := os.ReadDir(tmp); len(es) != 0 {
					t.Fatalf("left behind: %v", es)
				}
			}
		})
	}
}
