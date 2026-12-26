package main

// AC-MOVED: a moved conversation can not be mixed up with its old entry, and both rows can be recognised.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMovedName(t *testing.T) {
	long := strings.Repeat("a", 90)
	for in, want := range map[string]string{
		"shop":          "Tade-shop",
		long:            "Tade-" + long[:59],
		"claude-整理發票":   "Tade-claude",
		"整理 app 匯出":     "Tade--app",
		"mac-mini/shop": "Tade-mac-mini-shop",
	} {
		got := movedName(in)
		if got != want || len(got) > 64 {
			t.Errorf("%q: %q", in, got)
		}
		if k := keepFlags("claude --remote-control " + got); !reflect.DeepEqual(k, []string{"--remote-control", got}) {
			t.Errorf("keepFlags drops %q: %v", got, k)
		}
	}
	for in, want := range map[string]string{
		"":                               "--remote-control Tade-x",
		"--remote-control":               "--remote-control Tade-x",
		"--remote-control old --model m": "--model m --remote-control Tade-x",
		"--remote-control=old":           "--remote-control Tade-x",
		"--remote-control --model m":     "--model m --remote-control Tade-x",
	} {
		if got := strings.Join(withPhoneName(strings.Fields(in), "Tade-x"), " "); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// Moved with a Claude app entry it gets the name Tade-<agent>, keeps a name Tade gave it before, and restore uses
// it again; without an entry it gets none.
func TestMovedArgv(t *testing.T) {
	e := setup(t)
	root := t.TempDir()
	sess, work, projs := filepath.Join(root, "sessions"), filepath.Join(root, "work"), filepath.Join(root, "projects")
	for _, d := range []string{sess, work, filepath.Join(projs, "-enc"), filepath.Join(root, "sock")} {
		_ = os.MkdirAll(d, 0o755)
	}
	fake := "#!/bin/sh\n" + `sid=; [ "$1" = --resume ] && sid=$2; [ -n "$sid" ] && printf '{"pid":%d,"sessionId":"%s","kind":"interactive","entrypoint":"cli","status":"idle"}' $$ "$sid" > ` + shellQuote(sess) + `/$$.json` + "\nexec sleep 300\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.bin), "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	e.vars = append(e.vars, "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+projs, "TADE_TMUX_DIR="+filepath.Join(root, "sock"))
	e.boot()
	start := func(name string) string {
		return e.tmux("display-message", "-p", "-t", paneOf(e, name), "#{pane_start_command}")
	}
	move := func(sid, name, entrypoint, bridge string) string {
		_ = os.WriteFile(filepath.Join(projs, "-enc", sid+".jsonl"), []byte(ftLine("user", "hi")+"\n"), 0o600)
		sf := ftOriginal(t, work)
		sf.SessionID, sf.Name, sf.Entrypoint, sf.BridgeSessionID = sid, name, entrypoint, bridge
		writeSessFile(t, sess, sf)
		out, code := e.code("takeover", "--yes", "local/"+sid[:8])
		if code != 0 {
			t.Fatalf("takeover %s: %d %s", name, code, out)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		return lines[len(lines)-1]
	}
	sid := func(n string) string { return n + "-1111-4222-8333-444455556666" }

	long := strings.Repeat("b", 90)
	name := move(sid("aaaaaaa1"), long, "sdk-cli", "session_fake00000001")
	want := "Tade-" + long[:59]
	if s := start(name); !strings.Contains(s, "--resume") || !strings.Contains(s, want) || strings.Contains(s, long[:60]+"'") {
		t.Errorf("with an entry: %s", s)
	}
	t.Setenv("TADE_HOME", e.home)
	if got, _ := phoneRecord(sid("aaaaaaa1")); got != want {
		t.Errorf("recorded %q", got)
	}

	recordPhone(sid("aaaaaaa2"), "Tade-earlier")
	name = move(sid("aaaaaaa2"), "again", "sdk-cli", "session_fake00000002")
	if s := start(name); !strings.Contains(s, "Tade-earlier") || strings.Contains(s, "Tade-again") {
		t.Errorf("a name from Tade is kept: %s", s)
	}

	name = move(sid("aaaaaaa3"), "desk", "claude-desktop", "")
	if s := start(name); !strings.Contains(s, "--resume") || strings.Contains(s, "remote-control") {
		t.Errorf("without an entry: %s", s)
	}

	e.run("save")
	e.tmux("kill-server")
	if out := e.run("restore"); !strings.Contains(out, "restored") {
		t.Fatalf("restore: %s", out)
	}
	if s := start("again"); !strings.Contains(s, "--remote-control") || !strings.Contains(s, "Tade-earlier") {
		t.Errorf("restored: %s", s)
	}
}

// On a host, a finished pane is reused and the name in the flag is that pane's session.
func TestMovedRemoteReuse(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed") // skip-ok: no tmux here; ci.sh test refuses to run without it
	}
	env := append(cleanTmuxEnv(), "TMUX_TMPDIR="+t.TempDir())
	sh := func(script string) string {
		c := exec.Command("sh", "-c", script)
		c.Env = env
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	tm := "tmux -L " + remoteSocket + " "
	t.Cleanup(func() {
		c := exec.Command("tmux", "-L", remoteSocket, "kill-server")
		c.Env = env
		_ = c.Run()
	})
	dir := t.TempDir()
	sh(remoteNewScript(dir, "claude-proj", "sleep 60", sidA))
	sh(tm + "set-option -g remain-on-exit on; " + tm + "respawn-pane -k -t =claude-proj: true")
	eventually(t, "finished", func() bool { return strings.TrimSpace(sh(tm+"list-panes -a -F '#{pane_dead}'")) == "1" })
	cmd := shellJoin([]string{"sh", "-c", "sleep 60", "--remote-control", movedMark})
	if s, _ := parseReused(sh(remoteReuseScript(dir, sidA, cmd))); s != "claude-proj" {
		t.Fatalf("not reused: %q", s)
	}
	got := sh(tm + "list-panes -a -F '#{pane_start_command}'")
	if !strings.Contains(got, "Tade-claude-proj") || strings.Contains(got, movedMark) {
		t.Errorf("start command: %s", got)
	}
}

// session_id comes from the session file of the pane's own process: never from the folder.
func TestMovedSessionID(t *testing.T) {
	sess, work := t.TempDir(), t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", sess)
	claude := fakeClaudeBin(t, t.TempDir())
	start := func() int {
		c := exec.Command(claude)
		c.Env = append(os.Environ(), "TADE_TEST_FAKE_CLAUDE=term")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = c.Wait(); close(done) }()
		t.Cleanup(func() { _ = c.Process.Kill(); <-done })
		return c.Process.Pid
	}
	one, two := start(), start()
	time.Sleep(300 * time.Millisecond)
	// a transcript in the folder's project directory must not be taken for either
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	enc := filepath.Join(cfg, "projects", nameRe().ReplaceAllString(work, "-"))
	_ = os.MkdirAll(enc, 0o700)
	_ = os.WriteFile(filepath.Join(enc, sidA+".jsonl"), []byte(ftLine("user", "hi")+"\n"), 0o600)
	reqs := []ctxReq{{0, "claude", work, one}, {1, "claude", work, two}}
	ids := func() (string, string) {
		out, err := exec.Command("sh", "-c", ctxScriptOpt(reqs, ctxOpts{CtxOnly: true})).Output()
		if err != nil {
			t.Fatal(err)
		}
		_, meta := parseCtxOutputMeta(string(out), reqs)
		return meta[0].Cur, meta[1].Cur
	}
	file := func(pid int, sid string) {
		writeSessFile(t, sess, sessFile{Pid: pid, SessionID: sid, Cwd: work, Kind: "interactive", Entrypoint: "cli"})
	}
	if a, b := ids(); a != "" || b != "" {
		t.Errorf("no session files: %q %q", a, b)
	}
	const second = "bbbbbbbb-1111-4222-8333-444455556666"
	file(one, sidA)
	file(two, second)
	if a, b := ids(); a != sidA || b != second {
		t.Errorf("two agents, one folder: %q %q", a, b)
	}
	const cleared = "cccccccc-1111-4222-8333-444455556666" // nothing said yet: no transcript
	file(one, cleared)
	_ = os.Remove(filepath.Join(sess, strconv.Itoa(two)+".json"))
	if a, b := ids(); a != cleared || b != "" {
		t.Errorf("after a clear: %q %q", a, b)
	}
}

// `agents --json` carries it.
func TestMovedAgentsJSON(t *testing.T) {
	e := newLinkEnv(t)
	bin := filepath.Join(filepath.Dir(e.bin), "claude")
	_ = os.Remove(bin)
	fakeClaudeBin(t, filepath.Dir(e.bin))
	e.vars = append(e.vars, "TADE_TEST_FAKE_CLAUDE=term")
	e.run("new", "claude", "--name", "shop")
	var pid int
	eventually(t, "process", func() bool {
		pid, _ = strconv.Atoi(strings.TrimSpace(e.tmux("display-message", "-p", "-t", paneOf(e.env, "shop"), "#{pane_pid}")))
		return pid > 0
	})
	row := func() string {
		_ = os.Remove(filepath.Join(e.home, "ctxcache.json"))
		return e.run("agents", "--json")
	}
	if out := row(); strings.Contains(out, "session_id") {
		t.Errorf("unknown: %s", out)
	}
	writeSessFile(t, e.sess, sessFile{Pid: pid, SessionID: sidA, Kind: "interactive", Entrypoint: "cli"})
	eventually(t, "session_id", func() bool { return strings.Contains(row(), `"session_id": "`+sidA+`"`) })
	// the second read comes from the pane cache of the first
	if out := e.run("agents", "--json"); !strings.Contains(out, sidA) {
		t.Errorf("cached: %s", out)
	}
}

func TestMovedSwiftSources(t *testing.T) {
	src := map[string]string{}
	for _, f := range []string{"Elsewhere", "ElsewhereViews", "Engine", "Sidebar", "Views", "History", "UITestDriver"} {
		b, err := os.ReadFile("mac/Sources/Tade/" + f + ".swift")
		if err != nil {
			t.Fatal("no Mac sources here")
		}
		src[f] = string(b)
	}
	// the three lines, in their order of precedence
	orInOrder(t, "MoveReminderLine", src["Elsewhere"], "struct MoveReminderLine", "if let copy = secondCopy",
		`"The old entry was opened again in the Claude app, so this conversation runs twice. Keep typing here and archive the old one."`,
		"else if clearedShown",
		`"This agent has started a new conversation. The earlier one, \"\(item.oldName)\", is not lost."`, `Button("Dismiss")`,
		"else if let item = lastStep", "private func lastStepText",
		`"Last step: in the Claude app, archive \"\(item.oldName)\". Keep \"\(item.keep)\", that is this one."`,
		`"Last step: archive the old entry \"\(item.oldName)\" in the Claude app."`)
	for f, want := range map[string][]string{
		"Elsewhere": {`link.hasPrefix("https://claude.ai/code/")`, "copyOf == agent", "item.sessionID", `let session_id: String?`, "let keep: String?"},
		"Engine":    {"let session_id: String?"},
		"Sidebar":   {`Text("runs twice")`, "copyOf == agent.name"},
		"History":   {"engine.historyQuery"},
		"Views":     {"MoveReminderLine(agent: agent.name)"},
	} {
		for _, w := range want {
			if !strings.Contains(src[f], w) {
				t.Errorf("%s.swift lacks %q", f, w)
			}
		}
	}
	// rows that can be recognised
	for f, want := range map[string][]string{
		"Elsewhere":      {`case autoName = "auto_name"`, "if autoName && !title.isEmpty { return title }", "[shownName, title, name, "},
		"ElsewhereViews": {".help(session.fullText)"},
		"Sidebar": {".help(session.fullText)", "a.titleText ?? \"\", a.folder", "ScrollViewReader", "proxy.scrollTo(",
			`"hdr:h:" + a.hostLabel`, `"hdr:p:" + a.hostLabel + "/" + a.projectLabel`, "engine.statusFilter = .all", "engine.projectFilter = nil", `query = ""`},
		"Engine":       {"reveal(agent: name)", "reveal(elsewhere: "},
		"UITestDriver": {"moved-recognised"},
	} {
		for _, w := range want {
			if !strings.Contains(src[f], w) {
				t.Errorf("%s.swift lacks %q", f, w)
			}
		}
	}
	// narrow window: chips never wrap; the sidebar search and ⌘F
	app, err := os.ReadFile("mac/Sources/Tade/TadeApp.swift")
	if err != nil {
		t.Fatal(err)
	}
	src["TadeApp"] = string(app)
	for f, want := range map[string][]string{
		"Views": {"bar(compact: true, showHost: false)", `Chip(agent.hostLabel, icon: "desktopcomputer").fixedSize()`,
			`if !compact { Chip(agent.agent, icon: kindSymbol(agent.agent)).fixedSize() }`},
		"Sidebar":      {`"Search title, name, folder, host"`, "editor.hasMarkedText()", "makeFirstResponder(f)"},
		"TadeApp":      {`Button("Find in Sidebar") { engine.findToken += 1 }.keyboardShortcut("f")`},
		"UITestDriver": {"searchHasKeyboard", "a chip wraps in the narrow window"},
	} {
		for _, w := range want {
			if !strings.Contains(src[f], w) {
				t.Errorf("%s.swift lacks %q", f, w)
			}
		}
	}
	if n := strings.Count(src["Elsewhere"], "NSWorkspace.shared.open("); n != 1 {
		t.Errorf("Elsewhere.swift opens links in %d places", n)
	}
}

func TestMovedMachineName(t *testing.T) {
	for name, want := range map[string]bool{
		"example-mac-refactored-valley":   true,
		"example-mac-quiet-harbor":        true,
		"example-mac-valley":              false,
		"example-mac-a-b-c":               false,
		"example-mac-local-quiet-harbor":  false,
		"example-mac-Quiet-harbor":        false,
		"example-mac-quiet-harbor2":       false,
		"other-pc-refactored-valley":      false,
		"Tade-example-mac-quiet-harbor":   false,
		"fix the-example-mac-quiet-river": false,
	} {
		if got := autoName(name, "Example-Mac.local"); got != want {
			t.Errorf("%q: %v", name, got)
		}
	}
	if autoName("-quiet-harbor", "") {
		t.Error("without a computer name nothing is marked")
	}
	for _, c := range []struct{ title, cwd, want string }{
		{"Sort the invoices", "/x/shop", "Sort-the-invoices"},
		{"整理 storefront 的版面", "/x/shop", "shop"},
		{"這是哪個 project", "/x/shop", "shop"},
		{"Réorganiser the shelves", "/x/shop", "shop"},
		{"Sort — the invoices…", "/x/shop", "Sort-the-invoices"},
		{"這是哪個網站", "/x/shop", "shop"},
		{"go", "/x/shop", "shop"},
		{"", "/x/shop", "shop"},
		{"Compare the two long train routes before the holiday", "/x/shop", "Compare-the-two-long-train-routes-before"},
		{strings.Repeat("z", 60), "/x/shop", strings.Repeat("z", 40)},
		{"這是", "/x/整理", ""},
	} {
		if got := movedBase(c.title, c.cwd); got != c.want {
			t.Errorf("%q in %q: %q, want %q", c.title, c.cwd, got, c.want)
		}
	}
}

// The title of this Mac's conversation follows the transcript as Past conversations does.
func TestMovedLocalTitle(t *testing.T) {
	projs := t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", projs)
	_ = os.MkdirAll(filepath.Join(projs, "-enc"), 0o700)
	path := filepath.Join(projs, "-enc", sidA+".jsonl")
	add := func(line string) {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
	var e titleEnt
	read := func(want string) {
		t.Helper()
		var got string
		if e, got = localTitle(e, sidA); got != want {
			t.Errorf("title %q, want %q", got, want)
		}
	}
	read("")
	add(ftLine("user", "<command-name>/clear</command-name>"))
	read("")
	add(ftLine("user", "這是哪個\u001bproject"))
	read("這是哪個project")
	add(ftLine("assistant", strings.Repeat("y", 100<<10)))
	add(`{"type":"summary","summary":"A summary"}`)
	read("A summary")
	add(`{"type":"custom-title","customTitle":"My name"}`)
	read("My name")
	add(ftLine("assistant", strings.Repeat("y", 100<<10)))
	read("My name")
	if _, title := localTranscript(path); title != "My name" {
		t.Errorf("Past conversations says %q", title)
	}
}

// A host sends its name and the titles with the one read it does already, also when a transcript is too long to be
// read whole, and the state letters stay what they were.
func TestMovedRemoteTitles(t *testing.T) {
	root := t.TempDir()
	sess, projs := filepath.Join(root, "sessions"), filepath.Join(root, "projects", "-enc")
	_ = os.MkdirAll(sess, 0o700)
	_ = os.MkdirAll(projs, 0o700)
	const second, third, fourth = "bbbbbbbb-1111-4222-8333-444455556666", "cccccccc-1111-4222-8333-444455556666", "dddddddd-1111-4222-8333-444455556666"
	user := func(s string) string {
		b, _ := json.Marshal(s)
		return `{"type":"user","message":{"role":"user","content":` + string(b) + `}}`
	}
	long := strings.Repeat(ftLine("assistant", strings.Repeat("y", 1000))+"\n", 1500)
	files := map[string]string{
		sidA:   user("<command-name>/x</command-name>") + "\n" + user("這是 \"哪個\" \x1b[31m網站|j") + "\n",
		second: user("first words") + "\n" + `{"type":"custom-title","customTitle":"Old \"name\""}` + "\n" + long,
		third:  user("only the start has this") + "\n" + long + `{"type":"summary","summary":"From the end"}` + "\n",
		fourth: user("<system-reminder>x</system-reminder>") + "\n",
	}
	i := 0
	for sid, body := range files {
		_ = os.WriteFile(filepath.Join(projs, sid+".jsonl"), []byte(body), 0o600)
		i++
		sf := sfx(os.Getpid(), sid, "", "interactive", "sdk-cli", time.Now())
		b, _ := json.Marshal(sf)
		_ = os.WriteFile(filepath.Join(sess, strconv.Itoa(1000+i)+".json"), b, 0o600)
	}
	// only live processes are read without a recent file; these files are recent
	for _, shell := range []string{"sh", "bash", "zsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		c := exec.Command(shell, "-c", remoteFeedScript)
		c.Env = append(os.Environ(), "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+filepath.Dir(projs), "TADE_TMUX_DIR="+root)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s: %v", shell, err)
		}
		host, _ := os.Hostname()
		if got := parseRemoteHostname(string(out)); got == "" || computerSlug(got) != computerSlug(host) {
			t.Errorf("%s: computer %q, this one is %q", shell, got, host)
		}
		titles := parseRemoteTitles(string(out))
		for sid, want := range map[string]string{sidA: `這是 "哪個" [31m網站|j`, second: `Old "name"`, third: "From the end", fourth: ""} {
			if titles[sid] != want {
				t.Errorf("%s: %s: title %q, want %q", shell, sid[:8], titles[sid], want)
			}
		}
		marks := parseRemoteMarks(string(out))
		if marks[sidA] != "hh" || strings.Contains(marks[second], "|") || strings.Contains(marks[third], "|") {
			t.Errorf("%s: letters %v", shell, marks)
		}
	}
}

// Moved with a made-up name, the agent is called after the title, else after the folder; another name stays.
func TestMovedRecognisedAgent(t *testing.T) {
	e := setup(t)
	root := t.TempDir()
	sess, work, projs := filepath.Join(root, "sessions"), filepath.Join(root, "website"), filepath.Join(root, "projects")
	for _, d := range []string{sess, work, filepath.Join(projs, "-enc"), filepath.Join(root, "sock")} {
		_ = os.MkdirAll(d, 0o755)
	}
	fake := "#!/bin/sh\nexec sleep 300\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.bin), "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	e.vars = append(e.vars, "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+projs, "TADE_TMUX_DIR="+filepath.Join(root, "sock"))
	e.boot()
	host, _ := os.Hostname()
	made := computerSlug(host) + "-refactored-valley"
	for i, c := range []struct{ name, title, agent string }{
		{made, "整理 storefront 的版面", "website"},
		{made, "這是哪個網站", "website-2"},
		{made, "Tidy the storefront", "Tidy-the-storefront"},
		{"Plan the beds", "整理 storefront 的版面", "Plan-the-beds"},
	} {
		sid := "aaaaaaa" + strconv.Itoa(i) + "-1111-4222-8333-444455556666"
		_ = os.WriteFile(filepath.Join(projs, "-enc", sid+".jsonl"), []byte(ftLine("user", c.title)+"\n"), 0o600)
		sf := ftOriginal(t, work)
		sf.SessionID, sf.Name = sid, c.name
		writeSessFile(t, sess, sf)
		list := e.run("elsewhere", "--json")
		var items []elseItem
		if err := json.Unmarshal([]byte(list[strings.IndexByte(list, '['):]), &items); err != nil {
			t.Fatal(err, list)
		}
		found := false
		for _, it := range items {
			if it.SessionID == sid {
				found = true
				if it.Title != c.title || it.AutoName != (c.name == made) {
					t.Errorf("row: title %q auto %v", it.Title, it.AutoName)
				}
			}
		}
		if !found {
			t.Fatalf("not listed: %s", list)
		}
		out, code := e.code("takeover", "--yes", "local/"+sid[:8])
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if got := lines[len(lines)-1]; code != 0 || got != c.agent {
			t.Errorf("%s %q: %d %q, want %q", c.name, c.title, code, out, c.agent)
		}
	}
}
