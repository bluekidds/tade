package main

// AC-ONEROW: every conversation is a terminal with one entry. The Mac sources are checked as text, since
// there is no Swift compiler here.

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func orProjectCases() []struct {
	name    string
	project bool
	lines   []string
} {
	end := stAsst(`"end_turn"`, stSay)
	wake := ftLine("user", `<wake reason="x">go</wake>`) // json.Marshal writes "<" as <
	return []struct {
		name    string
		project bool
		lines   []string
	}{
		{"wake from a person", true, []string{wake, end}},
		{"as Claude writes it", true, []string{`{"type":"user","message":{"content":"<wake a=\"1\">go</wake>"},"origin":{"kind":"human"}}`, end}},
		{"relay on a meta line", true, []string{ftLine("user", ftText("\n <coordinator-relay>go</coordinator-relay>"), `"isMeta":true`), end}},
		{"after a reminder block", true, []string{ftLine("user", []any{map[string]any{"type": "text", "text": "<system-reminder>r</system-reminder>"},
			map[string]any{"type": "text", "text": "<wake>go</wake>"}}), end}},
		{"queued", true, []string{`{"type":"attachment","attachment":{"type":"queued_command","prompt":"<wake>go</wake>","origin":{"kind":"human"}}}`, end}},
		{"queued blocks", true, []string{`{"type":"attachment","attachment":{"type":"queued_command","prompt":[{"type":"text","text":"<coordinator-relay>go"}]}}`, end}},
		{"only mentioned", false, []string{ftLine("user", "what is <wake> ?"), end}},
		{"said by Claude", false, []string{ftLine("user", "hi"), stAsst(`"end_turn"`, `{"type":"text","text":"<wake>x</wake>"}`)}},
		{"in a tool result", false, []string{ftLine("user", "hi"),
			`{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"<wake>x</wake>"}]}]}}`, end}},
		{"in a tool input", false, []string{ftLine("user", "hi"),
			stAsst(`"tool_use"`, `{"type":"tool_use","name":"Write","input":{"content":"<wake>","text":"<wake>"}}`)}},
		{"side chain", false, []string{ftLine("user", "<wake>go", `"isSidechain":true`), ftLine("user", "hi"), end}},
		{"escaped text", false, []string{ftLine("user", `say "<wake>"`), end}},
	}
}

// Both readers agree on `project`, and the host still sends letters only.
func TestOneRowProject(t *testing.T) {
	for _, c := range orProjectCases() {
		root, _ := ftProject(t, strings.Join(c.lines, "\n")+"\n")
		sess := t.TempDir()
		t.Setenv("TADE_CLAUDE_SESSIONS", sess)
		sf := sfx(os.Getpid(), sidA, "", "interactive", "claude-desktop", time.Now())
		sf.BridgeSessionID = ftBridge
		writeSessFile(t, sess, sf)
		local := transcriptMarks(sidA)
		check := func(who, marks string) {
			t.Helper()
			rows := buildRemote("", []sessEntry{{sf, true}})
			applyState(rows, map[string]string{sidA: marks})
			if len(rows) != 1 || rows[0].Project == nil || *rows[0].Project != c.project {
				t.Errorf("%s (%s): marks %q, want project %v", c.name, who, marks, c.project)
			}
		}
		check("go", local)
		for _, shell := range []string{"sh", "zsh"} {
			if _, err := exec.LookPath(shell); err != nil {
				continue
			}
			cmd := exec.Command(shell, "-c", pathFix+remoteFeedScript)
			cmd.Env = append(cleanTmuxEnv(), "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+root, "TADE_TMUX_DIR="+t.TempDir())
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s %s: %v", c.name, shell, err)
			}
			got := parseRemoteMarks(string(out))[sidA]
			if got != local {
				t.Errorf("%s: %s %q, go %q", c.name, shell, got, local)
			}
			check(shell, got)
			for _, l := range strings.Split(string(out), "\n") {
				if s, ok := strings.CutPrefix(l, rcStateMark); ok {
					if _, m, _ := strings.Cut(s, "|"); strings.Trim(m, "hpeacj") != "" {
						t.Errorf("%s: %s sent %q", c.name, shell, l)
					}
				}
			}
		}
	}
	// nothing read: unknown, not "no"
	rows := []remoteRow{{SessionID: sidA, Status: "idle"}}
	applyState(rows, nil)
	if rows[0].Project != nil {
		t.Error("project set without a transcript")
	}
}

// orProcess starts a fake claude and writes its session file.
func orProcess(t *testing.T, sess, ep, status string) sessFile {
	t.Helper()
	sf := ftOriginal(t, t.TempDir())
	sf.Entrypoint, sf.Status = ep, status
	writeSessFile(t, sess, sf)
	return sf
}

func TestOneRowWaitReady(t *testing.T) {
	sess, _ := ftTakeoverEnv(t)
	oldWait, oldPoll := takeoverReady, takeoverPoll
	takeoverReady, takeoverPoll = 600*time.Millisecond, 20*time.Millisecond
	defer func() { takeoverReady, takeoverPoll = oldWait, oldPoll }()

	sf := orProcess(t, sess, "cli", "busy")
	if _, ready := waitReady("", sidA); ready {
		t.Error("ready while busy")
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		idle := sf
		idle.Status = "idle"
		writeSessFile(t, sess, idle)
	}()
	takeoverReady = 10 * time.Second
	start := time.Now()
	if status, ready := waitReady("", sidA); !ready || status != "idle" || time.Since(start) > 5*time.Second {
		t.Errorf("turning idle: %q %v after %v", status, ready, time.Since(start))
	}
	takeoverReady = 300 * time.Millisecond
	// a copy hosted in the background is not the new terminal
	sf.Entrypoint, sf.Status = "sdk-cli", "idle"
	writeSessFile(t, sess, sf)
	if _, ready := waitReady("", sidA); ready {
		t.Error("a hosted copy counts")
	}
	// the process is gone, its file is still there
	sf.Entrypoint = "cli"
	writeSessFile(t, sess, sf)
	_ = syscall.Kill(sf.Pid, syscall.SIGKILL)
	eventually(t, "gone", func() bool { return !pidAlive(sf.Pid) })
	if _, ready := waitReady("", sidA); ready {
		t.Error("ready although the process is gone")
	}
}

func TestOneRowSecondCopy(t *testing.T) {
	sess, work := ftTakeoverEnv(t)
	old := ftOriginal(t, work) // the copy the server started again
	writeSessFile(t, sess, old)
	mine := ftOriginal(t, work) // the Tade agent
	mine.Entrypoint, mine.BridgeSessionID = "cli", "session_fedcba9876543210"

	calls := 0
	oldTade := histLocalTade
	histLocalTade = func() histTade {
		calls++
		return histTade{ppid: map[int]int{}, panes: map[int]string{mine.Pid: "my-agent"}}
	}
	defer func() { histLocalTade = oldTade }()
	rows := listRemoteAll("local")
	if len(rows) != 1 || rows[0].CopyOf != "" || calls != 0 {
		t.Fatalf("one process: %+v, %d reads of the process table", rows, calls)
	}
	writeSessFile(t, sess, mine)
	rows = listRemoteAll("local")
	if len(rows) != 1 || rows[0].CopyOf != "my-agent" {
		t.Fatalf("two processes: %+v", rows)
	}
	var sb strings.Builder
	if _, err := runTakeover(Config{}, "local/0a1b2c3d", "", true, &sb); err == nil || !strings.Contains(err.Error(), "continue in my-agent") {
		t.Errorf("takeover of a copy: %v", err)
	}
	if !pidAlive(old.Pid) || !pidAlive(mine.Pid) {
		t.Error("something was stopped")
	}
	// held by a process that is no Tade agent: not named
	histLocalTade = func() histTade { return histTade{} }
	if rows = listRemoteAll("local"); len(rows) != 1 || rows[0].CopyOf != "" {
		t.Errorf("not a Tade agent: %+v", rows)
	}
}

func TestOneRowSecondCopyOnAHost(t *testing.T) {
	old := rcRunOn
	defer func() { rcRunOn = old }()
	asked := ""
	rcRunOn = func(_, script string) (string, error) {
		asked = script
		return "PS|51|50\nPN|50|their-agent\n", nil
	}
	sf := sfx(40, sidA, "", "interactive", "sdk-cli", time.Now())
	other := sfx(51, sidA, "", "interactive", "cli", time.Now())
	rows := []remoteRow{{SessionID: sidA, Pid: 40}}
	markCopies("mini", []sessEntry{{sf, true}, {other, true}}, rows)
	if rows[0].CopyOf != "mini/their-agent" || !strings.Contains(asked, remoteSocket) {
		t.Errorf("%+v %q", rows, asked)
	}
}

func TestOneRowTakeoverSentence(t *testing.T) {
	sess, work := ftTakeoverEnv(t)
	sf := ftOriginal(t, work)
	writeSessFile(t, sess, sf)
	var sb strings.Builder
	if res, err := runTakeover(Config{}, "local/"+shortSID(sidA), "", false, &sb); err != nil || res.Code != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	const want = "On your phone and on claude.ai it continues under a new entry. Do not use the old one."
	if !strings.Contains(sb.String(), want) {
		t.Errorf("text: %s", sb.String())
	}
}

// A long conversation holds its project messages only at its start: both readers look there too.
func TestOneRowProjectOnlyAtStart(t *testing.T) {
	filler := stAsst(`"tool_use"`, `{"type":"tool_use","name":"Bash","input":{"command":"`+strings.Repeat("x", 4000)+`"}}`)
	for _, c := range []struct {
		name, first string
		project     bool
	}{
		{"project", ftLine("user", "<wake>go</wake>"), true},
		{"person", ftLine("user", "hi"), false},
	} {
		body := c.first + "\n" + strings.Repeat(filler+"\n", 300) + stAsst(`"end_turn"`, stSay) + "\n"
		if len(body) <= followWindow+rcHeadWindow/2 {
			t.Fatal("transcript too short for the test")
		}
		root, path := ftProject(t, body)
		sess := t.TempDir()
		t.Setenv("TADE_CLAUDE_SESSIONS", sess)
		sf := sfx(os.Getpid(), sidA, "", "interactive", "claude-desktop", time.Now())
		sf.BridgeSessionID = ftBridge
		writeSessFile(t, sess, sf)
		local := transcriptMarks(sidA)
		if strings.Contains(local, "j") != c.project || local == "" {
			t.Errorf("%s: go %.20q", c.name, local)
		}
		for _, shell := range []string{"sh", "zsh"} {
			if _, err := exec.LookPath(shell); err != nil {
				continue
			}
			cmd := exec.Command(shell, "-c", pathFix+remoteFeedScript)
			cmd.Env = append(cleanTmuxEnv(), "TADE_CLAUDE_SESSIONS="+sess, "TADE_CLAUDE_PROJECTS="+root, "TADE_TMUX_DIR="+t.TempDir())
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s %s: %v", c.name, shell, err)
			}
			if got := parseRemoteMarks(string(out))[sidA]; got != local {
				t.Errorf("%s: %s %.20q, go %.20q", c.name, shell, got, local)
			}
		}
		// unreadable: unknown
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		rows := buildRemote("", []sessEntry{{sf, true}})
		applyState(rows, map[string]string{sidA: transcriptMarks(sidA)})
		if rows[0].Project != nil {
			t.Errorf("%s: project set without a transcript", c.name)
		}
	}
}

func TestOneRowTakeoverRefusesProject(t *testing.T) {
	sess, work := ftTakeoverEnv(t)
	sf := ftOriginal(t, work)
	writeSessFile(t, sess, sf)
	for want, body := range map[string]string{
		"a Claude project runs this one":       ftLine("user", "<wake>go</wake>") + "\n",
		"cannot tell whether a Claude project": "{}\n",
	} {
		ftProject(t, body)
		var sb strings.Builder
		if _, err := runTakeover(Config{}, "local/0a1b2c3d", "", true, &sb); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
		if !pidAlive(sf.Pid) {
			t.Fatal("a refused takeover stopped the process")
		}
		if res, err := runTakeover(Config{}, "local/0a1b2c3d", "", false, &sb, true); err != nil || res.Code != 2 {
			t.Errorf("%s with --project: %+v %v", want, res, err)
		}
	}
}

func TestOneRowSessionID(t *testing.T) {
	argv, id := withSessionID([]string{"claude", "--remote-control", "a", "--model", "opus"})
	if !sessIDRe().MatchString(id) || argv[len(argv)-2] != "--session-id" || argv[len(argv)-1] != id {
		t.Fatalf("%q %v", id, argv)
	}
	if got := keepFlags(strings.Join(argv, " ")); strings.Join(got, " ") != "--remote-control a --model opus" {
		t.Errorf("kept flags: %v", got)
	}
	for _, f := range []string{"--continue", "--resume", "--session-id=x"} {
		if _, id := withSessionID([]string{"claude", f}); id != "" {
			t.Errorf("%s: id added", f)
		}
	}
	t.Setenv("TADE_HOME", t.TempDir())
	recordPhone(sidA, "one")
	recordPhone(sidA, "two")
	recordPhone("nonsense", "x")
	if n, ok := phoneRecord(sidA); !ok || n != "two" {
		t.Errorf("record: %q %v", n, ok)
	}
	if _, ok := phoneRecord("nonsense"); ok {
		t.Error("bad id recorded")
	}
}

// An agent started with --remote-control keeps it when Tade starts it again; another never gets it.
func TestOneRowKeepsRemoteControl(t *testing.T) {
	e := setup(t)
	projects, work := t.TempDir(), t.TempDir()
	e.vars = append(e.vars, "TADE_CLAUDE_PROJECTS="+projects, "TADE_CLAUDE_SESSIONS="+t.TempDir())
	start := func(name string) string {
		return e.tmux("display-message", "-p", "-t", paneOf(e, name), "#{pane_start_command}")
	}
	e.run("new", "claude", "--name", "phone", "--phone", "--dir", work)
	e.run("new", "claude", "--name", "plain", "--dir", work)
	_, sid, ok := strings.Cut(start("phone"), "--session-id ")
	sid = strings.TrimRight(strings.TrimSpace(sid), `"'`)
	if !ok || !sessIDRe().MatchString(sid) {
		t.Fatalf("no session id: %q", start("phone"))
	}
	if strings.Contains(start("plain"), "--session-id") {
		t.Errorf("plain agent got a session id: %s", start("plain"))
	}
	e.run("save")
	e.tmux("kill-server")
	if out := e.run("restore"); !strings.Contains(out, "restored 2 agents") {
		t.Fatalf("restore: %s", out)
	}
	if s := start("phone"); !strings.Contains(s, "--remote-control phone ") {
		t.Errorf("restored phone agent: %s", s)
	}
	if s := start("plain"); strings.Contains(s, "remote-control") {
		t.Errorf("restored plain agent: %s", s)
	}

	// past conversations: only the recorded one gets the flag
	other := "0a1b2c3d-9999-4222-8333-444455556666"
	_ = os.MkdirAll(filepath.Join(projects, "-enc"), 0o755)
	for _, id := range []string{sid, other} {
		line := `{"type":"user","cwd":"` + work + `","message":{"content":"hi"}}` + "\n"
		if err := os.WriteFile(filepath.Join(projects, "-enc", id+".jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name := strings.TrimSpace(e.run("history", "resume", sid, "--host", "local", "--force"))
	if s := start(name); !strings.Contains(s, "--resume "+sid+" --remote-control phone") {
		t.Errorf("resumed phone conversation %q: %s", name, s)
	}
	name = strings.TrimSpace(e.run("history", "resume", other, "--host", "local", "--force"))
	if s := start(name); !strings.Contains(s, "--resume "+other) || strings.Contains(s, "remote-control") {
		t.Errorf("resumed other conversation %q: %s", name, s)
	}
}

func TestOneRowSwiftSources(t *testing.T) {
	names, err := filepath.Glob("mac/Sources/Tade/*.swift")
	if err != nil || len(names) == 0 {
		t.Fatal("no Swift sources")
	}
	src := map[string]string{}
	for _, f := range names {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src[filepath.Base(f)] = string(b)
		for _, w := range []string{"import WebKit", "WKWebView", "WKWebsiteDataStore", "SecItem"} {
			if strings.Contains(string(b), w) {
				t.Errorf("%s has %s", f, w)
			}
		}
	}
	for _, gone := range []string{"Trim.swift", "WebKey.swift"} {
		if _, ok := src[gone]; ok {
			t.Errorf("%s is back", gone)
		}
	}
	chat, term, engine, views := src["RemoteChat.swift"], src["Terminal.swift"], src["Engine.swift"], src["Views.swift"]
	for _, w := range []string{`Button("Move to Tade")`, `Button("Open in browser")`, `.disabled(moving || projectHeld)`,
		"session.project != false", "This one is read-only. Move it to Tade to type.",
		"A Claude project runs this one. Moving it would cut the project off.",
		"The old entry was used again, so Claude started a second copy. Continue in \\(session.copyOf).",
		"engine.select(session.copyOf, focus: true)", "takesKeyboard: true", `addButton(withTitle: "Move")`,
		`addButton(withTitle: "Cancel")`, `move.keyEquivalent = ""`, `cancel.keyEquivalent = "\r"`,
		"Last step: archive the old entry", "in the Claude app.", `Button("Show it")`, `Button("Done")`,
		"UserDefaults.standard.set(items", `link.hasPrefix("https://claude.ai/code/")`,
		"archive the old one by hand in the Claude app", "that starts a second copy", "is interrupted"} {
		if !strings.Contains(chat, w) {
			t.Errorf("RemoteChat.swift lacks %q", w)
		}
	}
	// the only way to `tade takeover` is the button, after the confirmation; typing only counts
	if n := strings.Count(chat, "mover.move("); n != 1 {
		t.Errorf("move is called in %d places", n)
	}
	orInOrder(t, "move()", chat, "func move(_ session: RemoteSession", "session.project != false",
		"if !TakeoverAction.confirm(session) { return }", "TakeoverAction.run(session")
	orInOrder(t, "typedKey", chat, "private var typedKey", "count.wrappedValue += 1 }")
	orInOrder(t, "swallowed", term, "private func swallowed", `== "v"`, "typed()", "return true")
	orInOrder(t, "DetailView", views, "topBar", "MoveReminderLine(agent: agent.name)", "terminalArea")
	for _, w := range []string{"forKey: .project", `copyOf = "copy_of"`, `return "Second copy"`} {
		if !strings.Contains(engine, w) {
			t.Errorf("Engine.swift lacks %q", w)
		}
	}
}

// orInOrder fails unless every part occurs, each after the one before.
func orInOrder(t *testing.T, where, src string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		_, rest, ok := strings.Cut(src, p)
		if !ok {
			t.Errorf("%s lacks %q (or has it too early)", where, p)
			return
		}
		src = rest
	}
}

func TestOneRowRcStateColumn(t *testing.T) {
	sess, work := ftTakeoverEnv(t)
	old, mine := ftOriginal(t, work), ftOriginal(t, work)
	mine.Entrypoint, mine.BridgeSessionID = "cli", "session_fedcba9876543210"
	writeSessFile(t, sess, old)
	writeSessFile(t, sess, mine)
	oldTade := histLocalTade
	histLocalTade = func() histTade { return histTade{panes: map[int]string{mine.Pid: "my-agent"}} }
	defer func() { histLocalTade = oldTade }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	cmdRc(flags{vals: map[string]string{"host": "local"}})
	os.Stdout = stdout
	_ = w.Close()
	if out, _ := io.ReadAll(r); !strings.Contains(string(out), secondCopy) {
		t.Errorf("table: %s", out)
	}
}

func orTranscript(t *testing.T, projects, work, sid string) {
	t.Helper()
	_ = os.MkdirAll(filepath.Join(projects, "-enc"), 0o755)
	line := `{"type":"user","cwd":"` + work + `","message":{"content":"hi"}}` + "\n"
	if err := os.WriteFile(filepath.Join(projects, "-enc", sid+".jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A finished agent is taken over by the resumed conversation: one row, same name, same pane. A running one and one
// that holds another conversation are left alone. Restore resumes by id, the new one after /clear.
func TestOneRowResumeReplacesFinished(t *testing.T) {
	e := setup(t)
	projects, work, sess := t.TempDir(), t.TempDir(), t.TempDir()
	e.vars = append(e.vars, "TADE_CLAUDE_PROJECTS="+projects, "TADE_CLAUDE_SESSIONS="+sess)
	opt := func(pane, k string) string {
		return strings.TrimSpace(e.tmux("show-options", "-p", "-q", "-v", "-t", pane, "@tade_"+k))
	}
	start := func(pane string) string { return e.tmux("display-message", "-p", "-t", pane, "#{pane_start_command}") }
	rows := func() int { // by pane id: a window linked into a second session is listed once per session
		named := map[string]bool{}
		for _, l := range strings.Split(e.tmux("list-panes", "-a", "-F", "#{pane_id} #{@tade_name}"), "\n") {
			if f := strings.Fields(l); len(f) == 2 {
				named[f[0]] = true
			}
		}
		return len(named)
	}
	finish := func(pane string) {
		pid := strings.TrimSpace(e.tmux("display-message", "-p", "-t", pane, "#{pane_pid}"))
		n, _ := strconv.Atoi(pid)
		_ = syscall.Kill(-n, syscall.SIGKILL)
		eventually(t, "finished", func() bool {
			return strings.TrimSpace(e.tmux("display-message", "-p", "-t", pane, "#{pane_dead}")) == "1"
		})
	}
	e.run("new", "claude", "--name", "phone", "--phone", "--dir", work)
	pane := paneOf(e, "phone")
	sid := opt(pane, "sid")
	if !sessIDRe().MatchString(sid) {
		t.Fatalf("sid %q", sid)
	}
	orTranscript(t, projects, work, sid)

	// running: never replaced, although no session file says it is open
	extra := strings.TrimSpace(e.run("history", "resume", sid, "--host", "local", "--force"))
	if extra == "phone" || rows() != 2 || strings.Contains(start(pane), "--resume") {
		t.Fatalf("a running agent was replaced: %q, %d rows, %s", extra, rows(), start(pane))
	}
	e.run("kill", extra)

	finish(pane)
	// another conversation in the same folder gets its own row
	other := "0a1b2c3d-9999-4222-8333-444455556666"
	orTranscript(t, projects, work, other)
	second := strings.TrimSpace(e.run("history", "resume", other, "--host", "local", "--force"))
	if second == "phone" || rows() != 2 {
		t.Fatalf("other conversation: %q, %d rows", second, rows())
	}
	e.run("kill", second)

	if name := strings.TrimSpace(e.run("history", "resume", sid, "--host", "local", "--force")); name != "phone" {
		t.Fatalf("name %q", name)
	}
	if rows() != 1 || paneOf(e, "phone") != pane || !strings.Contains(start(pane), "--resume "+sid+" --remote-control ") {
		t.Fatalf("%d rows, pane %s, %s", rows(), paneOf(e, "phone"), start(pane))
	}

	// /clear: Claude's session file names another conversation for this pane
	pid, _ := strconv.Atoi(strings.TrimSpace(e.tmux("display-message", "-p", "-t", pane, "#{pane_pid}")))
	writeSessFile(t, sess, sfx(pid, sidA, "x", "interactive", "cli", time.Now()))
	orTranscript(t, projects, work, sidA)
	e.run("save")
	b, _ := os.ReadFile(filepath.Join(e.home, "session.json"))
	if !strings.Contains(string(b), `"session_id": "`+sidA+`"`) || opt(pane, "sid") != sidA {
		t.Fatalf("saved: %s", b)
	}
	_ = os.Remove(filepath.Join(sess, strconv.Itoa(pid)+".json"))
	e.tmux("kill-server")
	if out := e.run("restore"); !strings.Contains(out, "restored 1 agents") {
		t.Fatalf("restore: %s", out)
	}
	s := start(paneOf(e, "phone"))
	if !strings.Contains(s, "--resume "+sidA) || !strings.Contains(s, "--remote-control phone ") || strings.Contains(s, "--continue") {
		t.Errorf("restored: %s", s)
	}
	// a saved file without ids works as before
	e.tmux("kill-server")
	b, _ = os.ReadFile(filepath.Join(e.home, "session.json"))
	b = regexp.MustCompile(`,\s*"session_id": "[^"]*"`).ReplaceAll(b, nil)
	_ = os.WriteFile(filepath.Join(e.home, "session.json"), b, 0o600)
	e.run("restore")
	if s := start(paneOf(e, "phone")); !strings.Contains(s, "--continue") || strings.Contains(s, "--resume") {
		t.Errorf("old file: %s", s)
	}
}

// The host scripts: the finished pane of the conversation is reused, a running one is not.
func TestOneRowReuseOnAHost(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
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
	if s, p := parseReused(sh(remoteReuseScript(dir, sidA, "sleep 60"))); s != "" || p != "" {
		t.Fatalf("running pane reused: %q %q", s, p)
	}
	sh(tm + "set-option -g remain-on-exit on; " + tm + "respawn-pane -k -t =claude-proj: true")
	eventually(t, "finished", func() bool { return strings.TrimSpace(sh(tm+"list-panes -a -F '#{pane_dead}'")) == "1" })
	if s, p := parseReused(sh(remoteReuseScript(dir, sidA, "sleep 60"))); s != "claude-proj" || p == "" {
		t.Fatalf("not reused: %q %q", s, p)
	}
	if out := sh(tm + "list-panes -a -F '#{session_name} #{pane_dead}'"); strings.TrimSpace(out) != "claude-proj 0" {
		t.Errorf("panes: %q", out)
	}
}
