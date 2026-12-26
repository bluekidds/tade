package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	hidA = "11111111-1111-1111-1111-111111111111"
	hidB = "22222222-2222-2222-2222-222222222222"
	hidC = "33333333-3333-3333-3333-333333333333"
	hidD = "44444444-4444-4444-4444-444444444444"
	hidE = "55555555-5555-5555-5555-555555555555"
	// text that must never reach any output
	canary = "TOPSECRET-CANARY-7731"
)

func jl(v map[string]any) string { b, _ := json.Marshal(v); return string(b) + "\n" }

func userLine(cwd, text string) string {
	return jl(map[string]any{"type": "user", "cwd": cwd, "message": map[string]any{"role": "user", "content": text}})
}

// histFixture writes a projects dir and returns it.
func histFixture(t *testing.T, work string) string {
	t.Helper()
	root := t.TempDir()
	p1 := filepath.Join(root, "-enc-one")
	p2 := filepath.Join(root, "-enc-two")
	_ = os.MkdirAll(p1, 0o755)
	_ = os.MkdirAll(p2, 0o755)
	w := func(path, body string, age time.Duration) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-age)
		_ = os.Chtimes(path, ts, ts)
	}
	// A: summary title (first line has no cwd), cwd from a later line; later assistant text carries the canary
	w(filepath.Join(p1, hidA+".jsonl"),
		jl(map[string]any{"type": "summary", "summary": "  Fix   the\nlogin bug "})+
			userLine(work, "ignored because summary wins")+
			jl(map[string]any{"type": "assistant", "message": map[string]any{"content": canary}}), time.Hour)
	// B: first real prompt after meta / command / caveat / tool_result lines
	w(filepath.Join(p1, hidB+".jsonl"),
		jl(map[string]any{"type": "user", "isMeta": true, "cwd": work, "message": map[string]any{"content": "meta text"}})+
			userLine(work, "<command-name>/clear</command-name>")+
			userLine(work, "<local-command-stdout>x</local-command-stdout>")+
			userLine(work, "Caveat: The messages below were generated")+
			jl(map[string]any{"type": "user", "cwd": work, "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": canary}}}})+
			jl(map[string]any{"type": "user", "cwd": work, "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "write   the\n" + strings.Repeat("long ", 40)}}}})+
			userLine(work, "second prompt "+canary), 2*time.Hour)
	// C: invalid id → skipped; D: sidechain → skipped
	w(filepath.Join(p2, "not-a-session.jsonl"), userLine(work, "bad id"), time.Minute)
	w(filepath.Join(p2, "agent-"+hidD+".jsonl"), userLine(work, "sidechain"), time.Minute)
	// E: other project, older, nothing parsable but cwd
	w(filepath.Join(p2, hidE+".jsonl"), "garbage line\n"+userLine("/elsewhere/proj", "hello there"), 3*time.Hour)
	return root
}

func TestParseTranscriptHead(t *testing.T) {
	cwd, title := parseTranscriptHead([]byte(jl(map[string]any{"type": "summary", "summary": "S  one"}) + userLine("/w", "p")))
	if cwd != "/w" || title != "S one" {
		t.Fatalf("summary: %q %q", cwd, title)
	}
	_, title = parseTranscriptHead([]byte(userLine("/w", "Caveat: x") + userLine("/w", "real  prompt")))
	if title != "real prompt" {
		t.Fatalf("prompt: %q", title)
	}
	// truncated last line is ignored
	cwd, title = parseTranscriptHead([]byte(userLine("/w", "ok") + `{"type":"user","cwd":"/zz","mess`))
	if cwd != "/w" || title != "ok" {
		t.Fatalf("truncated: %q %q", cwd, title)
	}
	_, title = parseTranscriptHead([]byte(userLine("/w", strings.Repeat("é", 200))))
	if r := []rune(title); len(r) != histTitleMax+1 || r[len(r)-1] != '…' {
		t.Fatalf("title not truncated to 80 runes: %d", len(r))
	}
}

func TestLocalHistory(t *testing.T) {
	work := t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", histFixture(t, work))
	t.Setenv("TADE_CLAUDE_SESSIONS", t.TempDir())
	items, errs := historyAll("", 100, "")
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.SessionID)
	}
	if !reflect.DeepEqual(ids, []string{hidA, hidB, hidE}) { // newest first; invalid + sidechain skipped
		t.Fatalf("ids = %v", ids)
	}
	if items[0].Title != "Fix the login bug" || items[0].Cwd != work || items[0].Host != "local" {
		t.Fatalf("A = %+v", items[0])
	}
	if !strings.HasPrefix(items[1].Title, "write the long long") || len([]rune(items[1].Title)) != histTitleMax+1 {
		t.Fatalf("B title = %q", items[1].Title)
	}
	if items[2].Cwd != "/elsewhere/proj" || items[2].Title != "hello there" {
		t.Fatalf("E = %+v", items[2])
	}
	if f := filterHistory(items, "LOGIN", 50); len(f) != 1 || f[0].SessionID != hidA {
		t.Fatalf("title filter: %v", f)
	}
	if f := filterHistory(items, "elsewhere", 50); len(f) != 1 || f[0].SessionID != hidE {
		t.Fatalf("cwd filter: %v", f)
	}
	if f := filterHistory(items, "LOCAL", 2); len(f) != 2 {
		t.Fatalf("host filter + limit: %v", f)
	}
}

func TestHistoryAliveMapping(t *testing.T) {
	work := t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", histFixture(t, work))
	sess := t.TempDir()
	t.Setenv("TADE_CLAUDE_SESSIONS", sess)
	// A: loose live process (this test process); B: live inside tmux (tade agent "agent-b"); E: file but dead pid
	// (A has a tmux field too — the user's own tmux — which must not make it a Tade agent)
	a0 := sfx(os.Getpid(), hidA, "mine:@1.%2", "interactive", "cli", time.Now())
	a0.Name = "agent-b" // Claude's own session name, not a Tade agent name
	writeSessFile(t, sess, a0)
	b := sfx(os.Getppid(), hidB, "tade:@1.%2", "interactive", "cli", time.Now())
	b.Name = "claude-work"
	oldTade := histLocalTade
	t.Cleanup(func() { histLocalTade = oldTade })
	// Tade agent "agent-b" has pane_pid 4242; the claude process B (pid = our parent) is its grandchild
	histLocalTade = func() histTade {
		return histTade{ppid: map[int]int{os.Getppid(): 5000, 5000: 4242}, panes: map[int]string{4242: "agent-b"}}
	}
	writeSessFile(t, sess, b)
	writeSessFile(t, sess, sfx(2147483000, hidE, "", "interactive", "cli", time.Now()))
	items, _ := historyAll("", 100, "")
	got := map[string]histItem{}
	for _, it := range items {
		got[it.SessionID] = it
	}
	if a := got[hidA]; !a.Alive || a.LiveRef != "local/11111111" || a.InTade {
		t.Fatalf("A = %+v", a)
	}
	if b := got[hidB]; !b.Alive || b.LiveRef != "agent-b" || !b.InTade {
		t.Fatalf("B = %+v", b)
	}
	if e := got[hidE]; e.Alive || e.LiveRef != "" {
		t.Fatalf("E = %+v", e)
	}
	var out, errw strings.Builder
	code, err := runHistoryResume(Config{}, hidA, "", &out, &errw)
	if err != nil || code != 3 || !strings.Contains(errw.String(), "this conversation is open in local/11111111; use `tade protect local/11111111` to move it into Tade") || out.Len() != 0 {
		t.Fatalf("resume alive: %d %v %q", code, err, errw.String())
	}
	errw.Reset()
	code, _ = runHistoryResume(Config{}, hidB, "", &out, &errw)
	if code != 3 || !strings.Contains(errw.String(), "already in Tade: agent-b") {
		t.Fatalf("resume in tade: %d %q", code, errw.String())
	}
	if _, err := findHistory("zzzz", ""); err == nil {
		t.Fatal("bad id accepted")
	}
	if it, err := findHistory(hidE[:8], ""); err != nil || it.SessionID != hidE {
		t.Fatalf("prefix: %v %+v", err, it)
	}
}

func TestRemoteHistoryParsing(t *testing.T) {
	out := "alive|" + `{"pid":77,"sessionId":"` + hidA + `","kind":"interactive","entrypoint":"cli","cwd":"/x"}` + "\n" +
		"ssh banner noise\n" +
		"H|1766000000|1234|/home/u/.claude/projects/-p/" + hidA + ".jsonl\n" +
		`C|"cwd":"/Users/dev/webapp"` + "\n" +
		"P|" + userLine("/Users/dev/webapp", "remote prompt") +
		"T|\nS|\nE\n" +
		"H|1765000000|10|/home/u/.claude/projects/-p/agent-" + hidB + ".jsonl\nC|\nP|\nT|\nS|\nE\n" +
		"H|1765000000|10|/home/u/.claude/projects/-p/" + hidC + ".jsonl\nC|\nP|\nT|\nS|\nE\n" +
		"H|bad|10|/x/" + hidD + ".jsonl\n"
	var calls []string
	old := histRunOn
	histRunOn = func(host, script string) (string, error) { calls = append(calls, host+"|"+script); return out, nil }
	t.Cleanup(func() { histRunOn = old })
	items, err := historyHost("dev@mini.tail", 200, "")
	if err != nil || len(calls) != 1 { // exactly ONE ssh exec per host
		t.Fatalf("err=%v calls=%d", err, len(calls))
	}
	if len(items) != 2 || items[0].SessionID != hidA || items[1].SessionID != hidC {
		t.Fatalf("items = %+v", items)
	}
	a := items[0]
	if a.Host != "mini" || a.Cwd != "/Users/dev/webapp" || a.Title != "remote prompt" || a.UpdatedAt != 1766000000000 || a.Size != 1234 || !a.Alive || a.LiveRef != "mini/11111111" {
		t.Fatalf("A = %+v", a)
	}
	if items[1].Title != "" || items[1].Alive {
		t.Fatalf("C = %+v", items[1])
	}
	for _, want := range []string{"head -c 262144", "grep -v '/agent-'", "head -n 200", "TADE_CLAUDE_PROJECTS", "cut -c1-3000", "customTitle"} {
		if !strings.Contains(calls[0], want) {
			t.Errorf("script lacks %q", want)
		}
	}
	// no raw transcript heads are shipped any more
	if strings.Contains(calls[0], "base64") {
		t.Error("script still sends base64 heads")
	}
	// transport failure → error, not an empty list
	histRunOn = func(string, string) (string, error) { return "", io.ErrUnexpectedEOF }
	if _, err := historyHost("mini", 10, ""); err == nil || !strings.Contains(err.Error(), "could not reach mini") {
		t.Fatalf("err = %v", err)
	}
	if s := remoteHistScript(5, hidA); !strings.Contains(s, hidA+".jsonl") {
		t.Fatal("single-id script lacks id")
	}
}

// A rename (custom-title) beats a summary beats the first prompt; the last rename wins.
func TestTitlePriority(t *testing.T) {
	h := scanHead([]byte(userLine("/w", "first prompt") + jl(map[string]any{"type": "summary", "summary": "a summary"})))
	if h.title() != "a summary" {
		t.Fatalf("summary: %q", h.title())
	}
	h = scanHead([]byte(userLine("/w", "first prompt") + jl(map[string]any{"type": "summary", "summary": "a summary"}) +
		jl(map[string]any{"type": "custom-title", "customTitle": "old name"}) + jl(map[string]any{"type": "custom-title", "customTitle": "demo_title"})))
	if h.title() != "demo_title" {
		t.Fatalf("custom: %q", h.title())
	}
	// remote lines
	out := "H|1766000000|9|/h/p/" + hidA + ".jsonl\nC|\"cwd\":\"/w\"\nP|" + userLine("/w", "first prompt") +
		`T|"customTitle":"my \"name\""` + "\n" + `S|"summary":"a summary"` + "\nE\n"
	items, _ := parseRemoteHistory("mini", out)
	if len(items) != 1 || items[0].Title != `my "name"` || items[0].Cwd != "/w" {
		t.Fatalf("remote: %+v", items)
	}
}

// A rename can sit anywhere in a multi-MB file; the first prompt can start after 32 KB of non-message lines.
func TestLocalTranscriptLateTitleAndPrompt(t *testing.T) {
	dir := t.TempDir()
	pad := func(n int) string {
		return jl(map[string]any{"type": "permission-mode", "pad": strings.Repeat("p", n)})
	}
	// prompt starts after ~60 KB
	f1 := filepath.Join(dir, hidA+".jsonl")
	if err := os.WriteFile(f1, []byte(pad(30000)+pad(30000)+userLine("/late/w", "late prompt")), 0o644); err != nil {
		t.Fatal(err)
	}
	if cwd, title := localTranscript(f1); cwd != "/late/w" || title != "late prompt" {
		t.Fatalf("late prompt: %q %q", cwd, title)
	}
	// custom-title far past the head (and not in the last 64 KB), with a huge line before it
	f2 := filepath.Join(dir, hidB+".jsonl")
	body := userLine("/w", "first prompt") + jl(map[string]any{"type": "summary", "summary": "a summary"}) +
		jl(map[string]any{"type": "assistant", "message": map[string]any{"content": strings.Repeat("x", 600000)}}) +
		jl(map[string]any{"type": "custom-title", "customTitle": "demo_title"}) +
		jl(map[string]any{"type": "assistant", "message": map[string]any{"content": strings.Repeat("y", 200000)}})
	if err := os.WriteFile(f2, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, title := localTranscript(f2); title != "demo_title" {
		t.Fatalf("custom title: %q", title)
	}
	// the streaming scan alone, over a reader
	c, sm := scanTitleLines(strings.NewReader(body))
	if c != "demo_title" || sm != "a summary" {
		t.Fatalf("scan: %q %q", c, sm)
	}
}

func TestTolerantUserLine(t *testing.T) {
	// lines cut by `cut -c1-3000`: no closing quote, no closing braces (real lines have "type" first)
	cut := `{"type":"user","cwd":"/w","message":{"role":"user","content":"hello \"big\" world é and mo`
	if got := promptFromUserLine(cut); got != `hello "big" world é and mo` {
		t.Fatalf("cut string: %q", got)
	}
	arrCut := `{"type":"user","message":{"content":[{"type":"text","text":"array  prompt that is lo`
	if got := promptFromUserLine(arrCut); got != "array prompt that is lo" {
		t.Fatalf("cut array: %q", got)
	}
	arr := jl(map[string]any{"type": "user", "cwd": "/w", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "array  prompt that is long"}}}})
	if got := promptFromUserLine(arr); got != "array prompt that is long" {
		t.Fatalf("whole array: %q", got)
	}
	for _, l := range []string{
		userLine("/w", "<command-name>/clear</command-name>"),
		jl(map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": "m"}}),
		jl(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": "x"}}}}),
		jl(map[string]any{"type": "assistant", "message": map[string]any{"content": "hi"}}),
		`{"type":"user","message":{"content":"Caveat: cut off`,
	} {
		if got := promptFromUserLine(l); got != "" {
			t.Errorf("%q gave %q", l, got)
		}
	}
	// control characters in a cut line are stripped; an escape cut in half keeps the raw text
	if got := promptFromUserLine(`{"type":"user","message":{"content":"a\u001b[2Jb`); got != "a[2Jb" {
		t.Fatalf("control: %q", got)
	}
	// the head parser reads a cut last line the same way
	if _, title := parseTranscriptHead([]byte(`{"type":"permission-mode"}` + "\n" + cut)); title != `hello "big" world é and mo` {
		t.Fatalf("head with cut line: %q", title)
	}
}

// The remote script runs for real (sh) against a fixture dir: output must parse back to the same items.
func TestRemoteHistoryScriptRunsLocally(t *testing.T) {
	work := t.TempDir()
	dir := histFixture(t, work)
	t.Setenv("TADE_CLAUDE_PROJECTS", dir)
	t.Setenv("TADE_CLAUDE_SESSIONS", t.TempDir())
	out, err := exec.Command("sh", "-c", remoteHistScript(200, "")).Output()
	if err != nil {
		t.Fatal(err)
	}
	items, _ := parseRemoteHistory("", string(out))
	if len(items) != 3 || items[0].SessionID != hidA || items[0].Title != "Fix the login bug" || items[0].Cwd != work {
		t.Fatalf("items = %+v", items)
	}
}

func TestHistoryNeverPrintsTranscriptText(t *testing.T) {
	work := t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", histFixture(t, work))
	t.Setenv("TADE_CLAUDE_SESSIONS", t.TempDir())
	e := setup(t)
	e.vars = append(e.vars, "TADE_CLAUDE_PROJECTS="+os.Getenv("TADE_CLAUDE_PROJECTS"), "TADE_CLAUDE_SESSIONS="+os.Getenv("TADE_CLAUDE_SESSIONS"))
	for _, args := range [][]string{{"history"}, {"history", "--json"}, {"history", "--limit", "1", "--json"}, {"history", "login"}} {
		out, code := e.code(args...)
		if code != 0 || strings.Contains(out, canary) || strings.Contains(out, "meta text") || strings.Contains(out, "ignored because") || strings.Contains(out, "sidechain") {
			t.Fatalf("%v: code=%d %s", args, code, out)
		}
	}
	out, _ := e.code("history", "--json")
	var r struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal([]byte(out), &r) != nil || len(r.Items) != 3 {
		t.Fatalf("json: %s", out)
	}
	for _, k := range []string{"host", "session_id", "cwd", "title", "updated_at", "size", "alive", "live_ref"} {
		if _, ok := r.Items[0][k]; !ok {
			t.Errorf("json lacks %q", k)
		}
	}
	if out, _ := e.code("history", "--limit", "1"); strings.Count(out, "\n") != 2 { // header + 1 row
		t.Fatalf("limit: %q", out)
	}
	if out, _ := e.code("history", "no-such-thing-xyz"); !strings.Contains(out, "no past conversations") {
		t.Fatalf("empty: %q", out)
	}
}

func TestHistoryResumeEndToEnd(t *testing.T) {
	e := setup(t)
	root := t.TempDir()
	work := filepath.Join(root, "work")
	_ = os.MkdirAll(work, 0o755)
	projects := histFixture(t, work)
	sess := filepath.Join(root, "sessions")
	_ = os.MkdirAll(sess, 0o755)
	argvOut := filepath.Join(root, "argv.txt")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(argvOut) + "\nexec sleep 300\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.bin), "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	e.vars = append(e.vars, "TADE_CLAUDE_PROJECTS="+projects, "TADE_CLAUDE_SESSIONS="+sess)
	e.boot()
	time.Sleep(400 * time.Millisecond)
	_ = os.Remove(argvOut)

	// alive → exit 3, nothing started
	live := exec.Command("sleep", "300")
	if err := live.Start(); err != nil {
		t.Fatal(err)
	}
	go live.Wait()
	t.Cleanup(func() { _ = syscall.Kill(live.Process.Pid, syscall.SIGKILL) })
	writeSessFile(t, sess, sfx(live.Process.Pid, hidB, "", "interactive", "cli", time.Now()))
	out, code := e.code("history", "resume", hidB)
	if code != 3 || !strings.Contains(out, "this conversation is open in local/22222222; use `tade protect local/22222222`") {
		t.Fatalf("alive: code=%d %s", code, out)
	}
	if _, err := os.Stat(argvOut); err == nil {
		t.Fatal("claude started for an open conversation")
	}

	// ended → `claude --resume <id>`, agent named after the folder, name is the last stdout line
	out, code = e.code("history", "resume", hidA)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || lines[len(lines)-1] != "claude-work" {
		t.Fatalf("resume: code=%d %q", code, out)
	}
	eventually(t, "fake claude got argv", func() bool { b, _ := os.ReadFile(argvOut); return strings.Contains(string(b), "--resume") })
	b, _ := os.ReadFile(argvOut)
	if got := strings.Fields(string(b)); !reflect.DeepEqual(got, []string{"--resume", hidA}) {
		t.Fatalf("argv = %v", got)
	}
	if paneOf(e, "claude-work") == "" {
		t.Fatalf("no agent claude-work")
	}
	// folder missing → refused before anything starts
	_ = os.RemoveAll(work)
	if out, code := e.code("history", "resume", hidA); code != 1 || !strings.Contains(out, "no such directory") {
		t.Fatalf("missing dir: code=%d %s", code, out)
	}
	if out, code := e.code("history", "resume", "nonsense"); code != 1 {
		t.Fatalf("bad id: code=%d %s", code, out)
	}
}

func TestParseTranscriptHeadStripsControl(t *testing.T) {
	evil := "\x1b]0;pwned\x07\x1b[31mred\x1b[0m\u009b2J ok"
	cwd, title := parseTranscriptHead([]byte(userLine("/w\x1b[2J/x", evil)))
	for _, r := range cwd + title {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			t.Fatalf("control rune %q left in %q %q", r, cwd, title)
		}
	}
	if cwd != "/w[2J/x" || !strings.HasSuffix(title, "ok") {
		t.Fatalf("cwd=%q title=%q", cwd, title)
	}
	// stripped before truncation: 90 plain runes + 5 escapes → exactly 80 + the ellipsis
	_, title = parseTranscriptHead([]byte(userLine("/w", strings.Repeat("a", 40)+"\x1b\x1b\x1b\x1b\x1b"+strings.Repeat("b", 50))))
	if r := []rune(title); len(r) != histTitleMax+1 {
		t.Fatalf("len = %d", len(r))
	}
}

func TestHistRemoteCap(t *testing.T) {
	if got := histRemoteCap(200); got != 200*6*1024+64*1024 {
		t.Fatalf("cap(200) = %d", got)
	}
	// worst case per entry: header (~300) + cwd, customTitle, summary cut to 800 + prompt cut to 3000 + labels
	if per := 300 + 3*800 + 3000 + 50; per > histRemotePerFile {
		t.Fatalf("entry size %d exceeds %d", per, histRemotePerFile)
	}
	s := remoteHistScript(7, "")
	if !strings.Contains(s, "head -c "+strconv.Itoa(histRemoteCap(7))) || !strings.Contains(s, "head -n 7") {
		t.Fatalf("script cap: %s", s)
	}
	// prefix lookup lists names by glob and reads heads only for the matches
	s = remoteHistScript(50, "AbCd1234")
	if !strings.Contains(s, `"$d"/*/abcd1234*.jsonl`) {
		t.Fatalf("prefix glob missing: %s", s)
	}
	if !histIDMatch(hidA, "11111111") || histIDMatch(hidA, "22222222") || !histIDMatch(hidA, hidA) || histIDMatch(hidA, hidB) || !histIDMatch(hidA, "") {
		t.Fatal("histIDMatch")
	}
}

func TestHistoryTadeAncestry(t *testing.T) {
	td := histTade{ppid: map[int]int{10: 9, 9: 8, 8: 7, 7: 6, 50: 4}, panes: map[int]string{8: "work-85", 4: "other"}}
	for _, c := range []struct {
		pid  int
		want string
	}{{10, "work-85"}, {9, "work-85"}, {8, "work-85"}, {7, ""}, {99, ""}, {50, "other"}} { // 10 -> 9 -> 8: two steps up
		if n, ok := td.agent(c.pid); n != c.want || ok != (c.want != "") {
			t.Errorf("agent(%d) = %q,%v want %q", c.pid, n, ok, c.want)
		}
	}
	// four steps up is too far
	far := histTade{ppid: map[int]int{20: 19, 19: 18, 18: 17, 17: 16}, panes: map[int]string{16: "x"}}
	if _, ok := far.agent(20); ok {
		t.Error("matched 4 levels up")
	}
	if _, ok := (histTade{}).agent(5); ok {
		t.Error("empty matched")
	}
	if m := parsePsPairs("  10   9\n  9 1\nbad\n"); m[10] != 9 || m[9] != 1 || len(m) != 2 {
		t.Errorf("ps = %v", m)
	}

	// markAlive: tmux field alone is NOT Tade; ancestry decides, and the ref is the Tade agent name
	items := []histItem{{SessionID: hidA}, {SessionID: hidB}}
	es := []sessEntry{
		{sf: sessFile{Pid: 10, SessionID: hidA, Name: "claude-work", Tmux: "bench:@1.%2"}, alive: true},
		{sf: sessFile{Pid: 99, SessionID: hidB, Name: "work-85", Tmux: "mine:@1.%2"}, alive: true},
	}
	markAlive(items, es, "mini", td)
	if !items[0].InTade || items[0].LiveRef != "work-85" {
		t.Errorf("A = %+v", items[0])
	}
	if items[1].InTade || items[1].LiveRef != "mini/22222222" || !items[1].Alive {
		t.Errorf("B = %+v", items[1])
	}

	// remote: PS / PN lines from the one script
	r := parseRemoteTade("noise\nPS|10|9\nPS|9|8\nPN|8|work-85\nPN|x|bad\n")
	if n, ok := r.agent(10); !ok || n != "work-85" {
		t.Errorf("remote agent = %q %v", n, ok)
	}
	// a window linked into the sidebar's watch session is listed once per session, in name order: the real one counts
	r = parseRemoteTade("PS|10|8\nPN|8|_pool\nPN|8|" + watchSession + "\n")
	if n, ok := r.agent(10); !ok || n != "_pool" {
		t.Errorf("watched pane = %q %v", n, ok)
	}
	if s := remoteHistScript(5, ""); !strings.Contains(s, "tade-remote") || !strings.Contains(s, "ps -axo pid=,ppid=") {
		t.Error("remote script lacks the ancestry part")
	}
}

func TestHistoryNoiseTitles(t *testing.T) {
	for _, p := range []string{"<wake reason=x>", "<relay from=a>", "<coordinator-relay>", "<system-reminder>x", "<task-notification>", "<agent-message>"} {
		if !noisePrompt(p) {
			t.Errorf("%q not noise", p)
		}
	}
	if noisePrompt("fix the wake word") || noisePrompt("<div> hi") {
		t.Error("real prompt flagged")
	}
	// the next real prompt becomes the title; none → ""
	l1 := userLine("/w", "<wake reason=\"x\">")
	l2 := userLine("/w", "<system-reminder>be nice</system-reminder>")
	l3 := userLine("/w", "real question")
	if got := promptFromUserLine(strings.TrimSpace(l1)); got != "" {
		t.Errorf("wake = %q", got)
	}
	if got := promptFromUserLine(strings.TrimSpace(l3)); got != "real question" {
		t.Errorf("real = %q", got)
	}
	_ = l2
	// remote filter has both forms
	s := remoteHistScript(5, "")
	for _, w := range []string{`"content":"<wake `, `"text":"<system-reminder`, `"content":"\\u003crelay`, `"text":"\\u003ctask-notification`, `"content":"<agent-message`} {
		if !strings.Contains(s, w) {
			t.Errorf("script lacks %q", w)
		}
	}
}

func TestHistoryFetchCount(t *testing.T) {
	if histFetchCount("", 8) != 8 || histFetchCount("  ", 8) != 8 {
		t.Error("listing must fetch = limit")
	}
	if histFetchCount("login", 8) != histFetchN || histFetchCount("login", 500) != 500 {
		t.Error("search keeps depth")
	}
}

func TestRemoteHistoryCapFlag(t *testing.T) {
	old := histRunOn
	t.Cleanup(func() { histRunOn = old })
	histRunOn = func(string, string) (string, error) { return strings.Repeat("x", histRemoteCap(3)), nil }
	_, capped, err := historyHostCap("mini", 3, "")
	if err != nil || !capped {
		t.Fatalf("err=%v capped=%v", err, capped)
	}
	histRunOn = func(string, string) (string, error) { return "", nil }
	if _, capped, _ = historyHostCap("mini", 3, ""); capped {
		t.Fatal("empty output flagged as capped")
	}
	// historyHost itself no longer prints a note
	r, w, _ := os.Pipe()
	oldErr := os.Stderr
	os.Stderr = w
	histRunOn = func(string, string) (string, error) { return strings.Repeat("x", histRemoteCap(3)), nil }
	_, _ = historyHost("mini", 3, "")
	w.Close()
	os.Stderr = oldErr
	var b bytes.Buffer
	_, _ = io.Copy(&b, r)
	if b.Len() != 0 {
		t.Fatalf("stderr = %q", b.String())
	}
}

func TestResumeRecentGuard(t *testing.T) {
	now := time.Now()
	it := histItem{SessionID: hidA, UpdatedAt: now.Add(-12 * time.Second).UnixMilli()}
	if m := resumeMessageRecent(it, now); m != "conversation 11111111 was written 12s ago — it may still be open somewhere; use --force to resume anyway" {
		t.Fatalf("msg = %q", m)
	}
	it.UpdatedAt = now.Add(-61 * time.Second).UnixMilli()
	if m := resumeMessageRecent(it, now); m != "" {
		t.Fatalf("old file refused: %q", m)
	}

	// end to end (no tmux needed: the guard answers before anything starts)
	root := t.TempDir()
	t.Setenv("TADE_CLAUDE_PROJECTS", root)
	t.Setenv("TADE_CLAUDE_SESSIONS", t.TempDir())
	t.Setenv("TADE_HOME", t.TempDir())
	_ = os.MkdirAll(filepath.Join(root, "-p"), 0o755)
	if err := os.WriteFile(filepath.Join(root, "-p", hidA+".jsonl"), []byte(userLine("/w", "hi")), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	code, err := runHistoryResumeOpts(Config{}, hidA, "", histResumeOpts{}, &out, &errw)
	if err != nil || code != histExitAlive || !strings.Contains(errw.String(), "was written") || !strings.Contains(errw.String(), "use --force to resume anyway") {
		t.Fatalf("recent: code=%d err=%v %q", code, err, errw.String())
	}
	// --force passes the guard; --cwd replaces the recorded folder (a relative one is refused before anything starts)
	errw.Reset()
	code, err = runHistoryResumeOpts(Config{}, hidA, "", histResumeOpts{Force: true, Cwd: "relative/dir"}, &out, &errw)
	if code != 1 || err == nil || !strings.Contains(err.Error(), "cannot tell which folder") || errw.Len() != 0 {
		t.Fatalf("force: code=%d err=%v %q", code, err, errw.String())
	}
}
