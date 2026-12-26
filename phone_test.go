package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPhoneArgv(t *testing.T) {
	cfg := defaultConfig()
	n := len(cfg.Agents["claude"].Cmd)
	base := cfg.InteractiveArgv("claude", "sonnet", peerProtocol("dev"), true)
	got := phoneArgv(base, n, "dev")
	want := append([]string{"claude", "--remote-control", "dev"}, base[1:]...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	// protect / takeover read the `ps` line: the flag, its name and the model survive keepFlags.
	kept := keepFlags(strings.Join(got, " "))
	if !reflect.DeepEqual(kept, []string{"--remote-control", "dev", "--model", "sonnet"}) {
		t.Fatalf("kept = %q", kept)
	}
	long := phoneArgv([]string{"claude"}, 1, strings.Repeat("a", 63)+"-bbbb")
	if long[2] != strings.Repeat("a", 63) || !rcNameRe().MatchString(long[2]) {
		t.Fatalf("long name = %q", long[2])
	}
	already := []string{"claude", "--remote-control", "mine"}
	if got := phoneArgv(already, 1, "dev"); !reflect.DeepEqual(got, already) {
		t.Fatalf("flag added twice: %q", got)
	}
}

func TestPhoneKinds(t *testing.T) {
	cfg := defaultConfig()
	for _, ok := range []string{"claude", "claude:opus", "dev", "planner", "ops"} {
		if err := checkPhone(cfg, ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"codex", "grok", "agy", "muse"} {
		if err := checkPhone(cfg, bad); err == nil || !strings.Contains(err.Error(), "Claude agents only") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestPhoneRemoteCmd(t *testing.T) {
	cfg := defaultConfig()
	if s := remoteAgentCmd(cfg, "claude", "opus", false, "claude-x-2"); !strings.HasPrefix(s, "'claude' '--remote-control' 'claude-x-2' '--model' 'opus'") {
		t.Fatal(s)
	}
	if s := remoteAgentCmd(cfg, "claude", "", false, ""); strings.Contains(s, "remote-control") {
		t.Fatal(s)
	}
}

// The real binary against a private tmux server and fake CLIs.
func TestPhoneNew(t *testing.T) {
	e := setup(t)

	out := e.run("new", "codex", "--phone", "--worktree")
	if !strings.Contains(out, "--phone works with Claude agents only") {
		t.Fatalf("refusal: %q", out)
	}
	out = e.run("new", "codex", "--phone", "--host", "nowhere.invalid")
	if !strings.Contains(out, "--phone works with Claude agents only") {
		t.Fatalf("remote refusal: %q", out)
	}
	if s := e.tmux("list-sessions"); !strings.Contains(s, "no server") && !strings.Contains(s, "error connecting") {
		t.Fatalf("a refused --phone started something: %q", s)
	}

	start := func(name string) string {
		return e.tmux("display-message", "-p", "-t", paneOf(e, name), "#{pane_start_command}")
	}
	// --phone is a switch: it must not swallow the word after it
	out = e.run("new", "--phone", "claude", "--name", "-my phone!")
	if !strings.HasPrefix(out, "my-phone ") {
		t.Fatalf("new: %q", out)
	}
	if s := start("my-phone"); !strings.Contains(s, "claude --remote-control my-phone ") {
		t.Fatalf("start command: %s", s)
	}
	out = e.run("new", "claude", "--name", "my-phone", "--phone") // the unique name is the one used
	if !strings.HasPrefix(out, "my-phone-2 ") {
		t.Fatalf("second: %q", out)
	}
	if s := start("my-phone-2"); !strings.Contains(s, "--remote-control my-phone-2 ") {
		t.Fatalf("start command: %s", s)
	}
	e.run("new", "claude", "--name", "plain")
	if s := start("plain"); paneOf(e, "plain") == "" || strings.Contains(s, "remote-control") {
		t.Fatalf("flag without --phone: %s", s)
	}
}

func TestPhoneSwiftSource(t *testing.T) {
	read := func(path ...string) string {
		b, err := os.ReadFile(filepath.Join(path...))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	views := read("mac", "Sources", "Tade", "Views.swift")
	app := read("mac", "Sources", "Tade", "TadeApp.swift")
	// part returns the source of one top-level struct.
	part := func(name string) string {
		_, rest, ok := strings.Cut(views, "struct "+name+": View {")
		if !ok {
			t.Fatalf("Views.swift lacks %s", name)
		}
		body, _, _ := strings.Cut(rest, "\n}\n")
		return body
	}
	has := func(where, src string, want ...string) {
		for _, w := range want {
			if !strings.Contains(src, w) {
				t.Errorf("%s lacks %q", where, w)
			}
		}
	}
	has("TadeApp.swift", app, `Settings { SettingsView() }`)
	has("SettingsView", part("SettingsView"),
		`@AppStorage("newAgentPhoneOn") private var phoneDefault = true`,
		`Toggle("New Claude agents are also on my phone and claude.ai", isOn: $phoneDefault)`,
		`Text("Agents that already run do not change. You can still choose per agent in the New agent sheet.")`,
		`.formStyle(.grouped)`)
	sheet := part("NewAgentSheet")
	has("NewAgentSheet", sheet,
		`@AppStorage("newAgentPhoneOn") private var phoneDefault = true`,
		`@State private var phone = true`,
		`phone = phoneDefault`,
		`if target == "claude" { Toggle("Also on my phone and claude.ai", isOn: $phone) }`,
		`if phone && target == "claude" { a.append("--phone") }`)
	// The sheet never writes the setting: no binding to it and no assignment beyond the declared default.
	if strings.Contains(sheet, "$phoneDefault") || strings.Count(sheet, "phoneDefault = ") != 1 {
		t.Error("NewAgentSheet writes the phone setting")
	}
	has("Views.swift", views,
		`let waiting: [ElsewhereSession] = engine.waitingElsewhere`,
		`var text: String = free > 0 ? " · \(free) waiting under Elsewhere" : ""`,
		`opens the wall" + waitingElsewhere)`)

	readme := read("README.md")
	start := strings.Index(readme, "## Start in tade, continue on your phone")
	moved := strings.Index(readme, "Conversations you started somewhere else")
	limits := strings.Index(readme, "## Known limits")
	if start < 0 || moved < 0 || limits < 0 || start > moved || moved > limits {
		t.Errorf("README order: start %d, moved %d, known limits %d", start, moved, limits)
	}
	has("README.md", readme, "](ROADMAP.md)")
}
