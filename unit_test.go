package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// AC4: one uniform headless interface produces the right argv for all five CLIs.
func TestHeadlessArgvAllAgents(t *testing.T) {
	c := defaultConfig()
	cases := map[string][]string{
		"claude": {"claude", "-p", "hi", "--model", "opus", "--output-format", "json", "--dangerously-skip-permissions"},
		"codex":  {"codex", "exec", "hi", "-m", "opus", "--json", "--dangerously-bypass-approvals-and-sandbox"},
		"grok":   {"grok", "-p", "hi", "--no-auto-update", "-m", "opus", "--output-format", "json", "--always-approve"},
		"agy":    {"agy", "-p", "hi", "--model", "opus", "--output-format", "json", "--dangerously-skip-permissions"},
		"muse":   {"muse", "exec", "hi", "--json", "--yolo"}, // muse has no model flag: it must be dropped, not passed wrong
	}
	for k, want := range cases {
		got := c.HeadlessArgv(k, "hi", "opus", true, true)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q want %q", k, got, want)
		}
	}
	if got := c.HeadlessArgv("claude", "it's \"quoted\" $HOME", "", false, false); got[2] != "it's \"quoted\" $HOME" {
		t.Errorf("prompt must pass verbatim as one argv element, got %q", got)
	}
}

// AC6: roles route to the right model: Opus plans, Sonnet codes, Haiku does shell/git.
func TestRoles(t *testing.T) {
	c := defaultConfig()
	for role, want := range map[string]string{"planner": "opus", "dev": "sonnet", "ops": "haiku"} {
		k, m, r, _, err := c.Resolve(role, "")
		if err != nil || k != "claude" || m != want || r != role {
			t.Errorf("%s → %s %s %s %v", role, k, m, r, err)
		}
	}
	if k, m, _, _, _ := c.Resolve("grok:grok-5", ""); k != "grok" || m != "grok-5" {
		t.Errorf("agent:model syntax broken: %s %s", k, m)
	}
	if _, m, _, _, _ := c.Resolve("dev", "opus"); m != "opus" {
		t.Errorf("--model must override role model")
	}
	if _, _, _, _, err := c.Resolve("nope", ""); err == nil {
		t.Errorf("unknown agent must error")
	}
	if _, _, _, y, _ := c.Resolve("ops", ""); !y {
		t.Errorf("ops role should auto-approve shell/git")
	}
}

func TestInteractiveArgv(t *testing.T) {
	c := defaultConfig()
	got := c.InteractiveArgv("claude", "sonnet", "SYS", false)
	want := []string{"claude", "--model", "sonnet", "--append-system-prompt", "SYS"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	if got := c.InteractiveArgv("muse", "x", "SYS", false); !reflect.DeepEqual(got, []string{"muse"}) {
		t.Errorf("muse: got %q", got)
	}
}

// AC7: status detection.
func TestClassify(t *testing.T) {
	d := defaultConfig().Agents["claude"]
	cases := []struct {
		text    string
		changed bool
		want    State
	}{
		{"Do you want to make this edit to main.go?\n❯ 1. Yes\n  2. No", false, Waiting},
		{"Overwrite file? [Y/n]", false, Waiting},
		{"Allow command `rm -rf build`?", false, Waiting},
		{"✻ Thinking… (esc to interrupt)", false, Working},
		{"writing code...", true, Working},
		{"> \n", false, Idle},
		{"old (y/n) question long ago\n" + strings.Repeat("line\n", 20) + "> ", false, Idle},
	}
	for _, c := range cases {
		if got := classify(c.text, d, c.changed); got != c.want {
			t.Errorf("%q: got %v want %v", c.text, got, c.want)
		}
	}
}

// AC8: vault encryption, tamper detection and per-agent scoping.
func TestFileVault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TADE_VAULT_PASS", "correct horse")
	v := &fileVault{path: filepath.Join(dir, "vault.enc")}
	if err := v.Set(Secret{Name: "anth", Env: "ANTHROPIC_API_KEY", Agents: []string{"claude"}, Value: "sk-ant-SECRET123"}); err != nil {
		t.Fatal(err)
	}
	if err := v.Set(Secret{Name: "xai", Env: "XAI_API_KEY", Agents: []string{"grok"}, Value: "xai-SECRET456"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(v.path)
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "claude") {
		t.Fatal("vault file leaks plaintext (value or policy)")
	}
	if fi, _ := os.Stat(v.path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("vault perms %v", fi.Mode().Perm())
	}
	ss, err := v.List()
	if err != nil || len(ss) != 2 {
		t.Fatalf("list: %v %v", ss, err)
	}
	t.Setenv("TADE_VAULT_PASS", "wrong")
	if _, err := v.List(); err == nil {
		t.Fatal("wrong passphrase must fail")
	}
	t.Setenv("TADE_VAULT_PASS", "correct horse")
	raw[len(raw)-5] ^= 1
	_ = os.WriteFile(v.path, raw, 0o600)
	if _, err := v.List(); err == nil {
		t.Fatal("tampered vault must fail")
	}
}

func TestAgentEnvScoping(t *testing.T) {
	secrets := []Secret{
		{Name: "anth", Env: "ANTHROPIC_API_KEY", Agents: []string{"claude"}, Value: "A"},
		{Name: "xai", Env: "XAI_API_KEY", Agents: []string{"grok"}, Value: "X"},
	}
	base := []string{"PATH=/bin", "ANTHROPIC_API_KEY=from-shell", "OPENAI_API_KEY=o", "TADE_VAULT_PASS=p"}
	env := strings.Join(agentEnv(base, "claude", secrets, false), "\n")
	if !strings.Contains(env, "ANTHROPIC_API_KEY=A") || strings.Contains(env, "from-shell") || strings.Contains(env, "XAI_API_KEY") || strings.Contains(env, "TADE_VAULT_PASS") {
		t.Errorf("claude env wrong:\n%s", env)
	}
	env = strings.Join(agentEnv(base, "grok", secrets, false), "\n")
	if strings.Contains(env, "ANTHROPIC") || !strings.Contains(env, "XAI_API_KEY=X") {
		t.Errorf("grok must not see Anthropic key:\n%s", env)
	}
	if !strings.Contains(env, "OPENAI_API_KEY=o") {
		t.Errorf("non-strict keeps unrelated shell vars")
	}
	env = strings.Join(agentEnv(base, "grok", secrets, true), "\n")
	if strings.Contains(env, "OPENAI_API_KEY") {
		t.Errorf("strict mode must scrub ungranted known keys:\n%s", env)
	}
}

func TestBus(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	for i, b := range []string{"hello", "多語 訊息 ✓"} {
		if err := appendMsg(Msg{From: "a", To: "b", Body: b, ID: string(rune('0' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	ms, err := readInbox("b")
	if err != nil || len(ms) != 2 || ms[1].Body != "多語 訊息 ✓" {
		t.Fatalf("%v %v", ms, err)
	}
}

func TestKeysAndWidth(t *testing.T) {
	for in, want := range map[string]string{"\x1b[A": "up", "\r": "enter", "\x7f": "bs", "\x1b": "esc", "中": "中", "\x1b[<0;3;7M": "mouse:0;3;7M"} {
		if k, n := nextKey([]byte(in)); k != want || n != len(in) {
			t.Errorf("%q → %q,%d", in, k, n)
		}
	}
	if got := fit("中文ab", 5); !strings.HasPrefix(got, "中文a") {
		t.Errorf("fit CJK: %q", got)
	}
	if got := fit("\x1b[1mabcdef", 3); !strings.HasPrefix(got, "\x1b[1mabc") {
		t.Errorf("fit ansi: %q", got)
	}
}

func TestParseFlags(t *testing.T) {
	f := parse([]string{"fix", "--role", "ops", "the", "--json", "bug", "--model=haiku"})
	if strings.Join(f.pos, " ") != "fix the bug" || f.get("role") != "ops" || !f.on("json") || f.get("model") != "haiku" {
		t.Errorf("%+v", f)
	}
}

func TestNormalizeHost(t *testing.T) {
	for in, want := range map[string]string{"ssh mini": "mini", "mini": "mini", "ssh -p 2222 dev@mini.local": "dev@mini.local", " ssh  -A mini ": "mini"} {
		if got := normalizeHost(in); got != want {
			t.Errorf("%q → %q want %q", in, got, want)
		}
	}
}

// AC20: usage sums today's Claude Code tokens per project, counts streamed duplicates once, ignores other days.
func TestUsage(t *testing.T) {
	root := t.TempDir()
	day := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	ts := func(h int) string { return time.Date(2026, 12, 18, h, 0, 0, 0, time.Local).UTC().Format(time.RFC3339) }
	line := func(ts, cwd, id string, in, out, cw, cr int) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"cwd":%q,"requestId":"r-%s","message":{"id":%q,"usage":{"input_tokens":%d,"output_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d}}}`,
			ts, cwd, id, id, in, out, cw, cr)
	}
	write := func(rel string, ls ...string) {
		p := filepath.Join(root, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(strings.Join(ls, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("-code-app/s1.jsonl",
		line(ts(9), "/code/app", "m1", 10, 20, 100, 1000),
		line(ts(9), "/code/app", "m1", 10, 20, 100, 1000), // streamed duplicate
		line(ts(10), "/code/app", "m2", 1, 2, 3, 4),
		`{"type":"user","timestamp":"`+ts(10)+`","message":{"content":"no usage here"}}`,
		`not json "usage"`,
		line(time.Date(2026, 12, 17, 10, 0, 0, 0, time.Local).UTC().Format(time.RFC3339), "/code/app", "old", 999, 999, 999, 999))
	write("-code-app/sub/agent.jsonl", line(ts(11), "/code/app", "m3", 5, 5, 5, 5))
	write("-code-blog/s2.jsonl", line(ts(8), "/code/blog", "b1", 7, 8, 9, 10))
	rep := usageFrom(root, day)
	if len(rep.Projects) != 2 || rep.Projects[0].Project != "app" || rep.Projects[1].Project != "blog" {
		t.Fatalf("projects: %+v", rep.Projects)
	}
	if got, want := rep.Projects[0].usageTotals, (usageTotals{16, 27, 1009, 108}); got != want {
		t.Errorf("app: got %+v want %+v", got, want)
	}
	if got, want := rep.Projects[1].usageTotals, (usageTotals{7, 8, 10, 9}); got != want {
		t.Errorf("blog: got %+v want %+v", got, want)
	}
	if got, want := rep.Total, (usageTotals{23, 35, 1019, 117}); got != want {
		t.Errorf("total: got %+v want %+v", got, want)
	}
	b, _ := json.Marshal(rep)
	for _, k := range []string{`"projects":[`, `"project":"app"`, `"input":16`, `"output":27`, `"cache_read":1009`, `"cache_write":108`, `"total":{`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("json lacks %s: %s", k, b)
		}
	}
	if empty := usageFrom(t.TempDir(), day); empty.Projects == nil || len(empty.Projects) != 0 {
		t.Errorf("empty must be []: %+v", empty)
	}
}

// usage --json --summary emits only the totals.
func TestUsageSummary(t *testing.T) {
	root := t.TempDir()
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	cmdUsage(parse([]string{"--json", "--summary", "--root", root}))
	w.Close()
	os.Stdout = old
	bb, _ := io.ReadAll(r)
	out := string(bb)
	if !strings.Contains(out, `"total":{`) || strings.Contains(out, "projects") {
		t.Errorf("summary json: %s", out)
	}
}

// B2: native Claude Code reports claude.exe / versioned names; other CLIs by prefix.
func TestGuessKindVariants(t *testing.T) {
	for cmd, want := range map[string]string{
		"claude.exe": "claude", "Claude": "claude", "claude-2.1.3": "claude", "/usr/bin/codex": "codex",
		"agy": "agy", "antigravity": "agy", "muse": "muse", "gemini": "gemini", "aider": "aider",
		"opencode": "opencode", "cursor-agent": "cursor", "grok.exe": "grok",
		"museum": "", "sh": "", "zsh": "", "claudette": "",
	} {
		if got := guessKind(cmd, ""); got != want {
			t.Errorf("guessKind(%q)=%q want %q", cmd, got, want)
		}
	}
	if guessKind("node", "✳ Fix the bug") != "claude" || guessKind("2.1.45", "✳ x") != "claude" || guessKind("zsh", "~") != "" {
		t.Error("title heuristics broke")
	}
}

// B1/B3/B4: the same socket seen through two paths is one session; tade's own socket is skipped.
func TestParseScanDedupe(t *testing.T) {
	line := func(sock, id, sess, cmd string) string {
		return strings.Join([]string{sock, id, sess, "0", "0", cmd, "t", "/p", "", "0"}, sep)
	}
	out := strings.Join([]string{
		line("/tmp/tmux-1/default", "%0", "work", "claude.exe"),
		line("/private/tmp/tmux-1/default", "%0", "work", "claude.exe"),
		line("/private/tmp/tmux-1/default", "%1", "notes", "zsh"),
		line("/tmp/tmux-1/other", "%0", "work", "codex"),
		line("/private/tmp/tmux-1/tade", "%0", "_ui", "tade"),
	}, "\n")
	r := parseScan("", out, true)
	if len(r.Panes) != 3 || r.Total != 3 {
		t.Fatalf("want 3 panes, got %d (total %d): %+v", len(r.Panes), r.Total, r.Panes)
	}
	r = parseScan("", out, false)
	if len(r.Panes) != 2 || r.Hidden != 1 {
		t.Fatalf("AI-only: panes %d hidden %d", len(r.Panes), r.Hidden)
	}
}

func TestParseOutside(t *testing.T) {
	ps := parseOutside("  101 ttys001  claude\n  102 ??  claude\n 103 ttys002 /x/codex\n 104 ttys003 zsh\n")
	if len(ps) != 2 || ps[0].TTY != "ttys001" || ps[1].Cmd != "codex" {
		t.Fatalf("%+v", ps)
	}
	if !strings.Contains(noServerHint("mini"), "no tmux server on mini") {
		t.Fatal("hint text")
	}
}

// B1: running the real discover script over a symlinked tmp dir lists each pane once.
//
//ci:serial its server has to be in the shared /tmp/tmux-<uid>, which tests of external sessions scan
func TestDiscoverScriptSymlinkedTmp(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Setenv("TMUX_TMPDIR", "/tmp") // the point is two names for /tmp, also when the runner set another
	sockName := fmt.Sprintf("dupsrv%d", os.Getpid())
	exec.Command("tmux", "-L", sockName, "new-session", "-d", "-s", "dupwork", "sleep 30").Run()
	defer exec.Command("tmux", "-L", sockName, "kill-server").Run()
	uid := os.Getuid()
	if _, err := os.Stat(fmt.Sprintf("/tmp/tmux-%d/%s", uid, sockName)); err != nil {
		t.Skip("tmux sockets not under /tmp here")
	}
	link := filepath.Join(t.TempDir(), "tmplink")
	if err := os.Symlink("/tmp", link); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", discoverScript)
	c.Env = append(cleanTmuxEnv(), "TMUX_TMPDIR="+link)
	out, _ := c.Output()
	n := strings.Count(string(out), "|^|dupwork|^|")
	if n != 1 {
		t.Fatalf("pane listed %d times, want 1:\n%s", n, out)
	}
}

func TestTitleAndTables(t *testing.T) {
	if g := cleanTitle("✳ Fix login bug"); g != "Fix login bug" {
		t.Fatalf("%q", g)
	}
	if g := cleanTitle("⠂ ⠐ 修正登入"); g != "修正登入" {
		t.Fatalf("%q", g)
	}
	for _, in := range []string{"⠋ Build  app", "⠙ Build app", "✢ * Build app ", "· Build\tapp"} {
		if g := cleanTitle(in); g != "Build app" && g != "Build  app" {
			t.Fatalf("%q -> %q", in, g)
		}
	}
	if cleanTitle("⠋ Build app") != cleanTitle("⠹ Build app") || cleanTitle("✻ Build app") != cleanTitle("· Build app") {
		t.Fatal("spinner frames must not change the title")
	}
	if g := truncW("你好世界abc", 7); displayWidth(g) > 7 || !strings.HasSuffix(g, "…") {
		t.Fatalf("%q", g)
	}
	if truncW("short", 10) != "short" {
		t.Fatal("no-op")
	}
	var b strings.Builder
	printTable(&b, "", []string{"NAME", "T", "DIR"}, [][]string{{"你好世界", "x", "/a"}, {"ab", "yy", "/b"}}, []int{40, 12})
	ls := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if len(ls) != 3 || displayWidth(ls[1][:strings.Index(ls[1], "x")]) != displayWidth(ls[2][:strings.Index(ls[2], "yy")]) || displayWidth(ls[1][:strings.Index(ls[1], "x")]) != 10 {
		t.Fatalf("table not aligned:\n%s", b.String())
	}
	b.Reset()
	printTable(&b, "", []string{"NAME", "DIR"}, [][]string{{strings.Repeat("n", 80), "/a"}}, []int{20})
	if !strings.Contains(b.String(), strings.Repeat("n", 19)+"…  /a") {
		t.Fatalf("cap: %s", b.String())
	}
}

func TestScanTitleAndPID(t *testing.T) {
	l := strings.Join([]string{"/tmp/tmux-1/default", "%1", "work", "0", "0", "node", "✳ Refactor 登入", "/p", "", "0", "4242"}, sep)
	r := parseScan("", l, true)
	if len(r.Panes) != 1 || r.Panes[0].Title != "Refactor 登入" || r.Panes[0].PID != 4242 {
		t.Fatalf("%+v", r.Panes)
	}
	// remote panes keep their pane_pid: ctx scripts run on that same host and match the process tree with it
	if r = parseScan("mini", l, true); r.Panes[0].PID != 4242 {
		t.Fatal("remote pane_pid must be kept")
	}
}

func TestSSHControlPathNormalised(t *testing.T) {
	a, b := sshArgs("ssh mini", "x"), sshArgs("mini", "x")
	if strings.Join(a, " ") != strings.Join(b, " ") {
		t.Fatalf("%v vs %v", a, b)
	}
	if a[len(a)-2] != "mini" {
		t.Fatalf("host not normalised: %v", a)
	}
}

func TestLinkedStats(t *testing.T) {
	tbl := map[int]proc{10: {10, 1, 100, "a"}, 11: {11, 10, 50, "b"}, 20: {20, 1, 999, "c"}}
	n, m, rss, loc := linkedStats(tbl, []Pane{{Name: "local/a", PID: 10}, {Name: "mini/x", Host: "mini", PID: 20}})
	if n != 2 || m != 2 || rss != 150 || loc["local/a"] != 150 || len(loc) != 1 {
		t.Fatalf("%d %d %d %v", n, m, rss, loc)
	}
}

// AC23: context / token monitoring.
func TestCtxStatusline(t *testing.T) {
	screen := "some output\n❯ \n  Opus 4.5 | Context 29% $42.12 … Session 0% … Weekly 68% (resets Tue 5am)\n"
	c := parseScreenCtx("claude", screen)
	if c.Pct != 29 || c.Cost != 42.12 || c.Weekly != 68 || c.Session != 0 || c.Source != "statusline" {
		t.Fatalf("%+v", c)
	}
	if c := parseScreenCtx("claude", "hello\n> "); c.Pct != -1 || c.Cost != -1 || c.hasData() {
		t.Fatalf("n/a expected: %+v", c)
	}
}

func TestCtxGenericScreen(t *testing.T) {
	cases := []struct {
		kind, text string
		pct        float64
		tokens     int
	}{
		{"agy", "working…\n57% context used", 57, 0},
		{"muse", "model x | context: 41%", 41, 0},
		{"codex", "⏎ send   69% context left", 31, 0},
		{"agy", "usage 12.5k tokens so far", -1, 12500},
		{"muse", "1,234 tokens", -1, 1234},
		{"agy", "nothing here", -1, 0},
	}
	for _, c := range cases {
		g := parseScreenCtx(c.kind, c.text)
		if g.Pct != c.pct || g.Tokens != c.tokens {
			t.Errorf("%q: %+v", c.text, g)
		}
		if c.pct >= 0 && g.Source != "screen" {
			t.Errorf("%q source %q", c.text, g.Source)
		}
	}
}

func TestCtxClaudeTranscript(t *testing.T) {
	body := `{"type":"user","message":{"content":"hi"}}
{"type":"assistant","message":{"model":"claude-opus-4-5","usage":{"input_tokens":10,"cache_read_input_tokens":50000,"cache_creation_input_tokens":2000,"output_tokens":300}}}
{"type":"assistant","message":{"model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}
{"type":"assistant","message":{"model":"claude-opus-4-5","usage":{"input_tokens":20,"cache_read_input_tokens":90000,"cache_creation_input_tokens":10000,"output_tokens":9}}}
`
	c := parseClaudeTranscript(body)
	if c.Tokens != 100020 || c.Window != 200000 || c.Pct != 50 || c.Source != "transcript" || c.Model != "claude-opus-4-5" {
		t.Fatalf("%+v", c)
	}
	big := `{"type":"assistant","message":{"model":"claude-opus-4-5[1m]","usage":{"input_tokens":5,"cache_read_input_tokens":250000,"cache_creation_input_tokens":0}}}`
	if c := parseClaudeTranscript(big); c.Window != 1000000 || c.Pct != 25 {
		t.Fatalf("%+v", c)
	}
}

func TestCtxCodexRollout(t *testing.T) {
	body := `{"type":"turn_context","payload":{"model":"gpt-5-codex"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":123456},"last_token_usage":{"input_tokens":81498},"model_context_window":258400}}}
`
	c := parseCodexRollout(body)
	if c.Pct != 31.5 || c.Tokens != 81498 || c.Window != 258400 || c.Total != 123456 || c.Model != "gpt-5-codex" {
		t.Fatalf("%+v", c)
	}
	null := `{"type":"event_msg","payload":{"type":"token_count","info":null}}`
	if c := parseCodexRollout(null); c.Pct != -1 || c.hasData() {
		t.Fatalf("null info must be n/a: %+v", c)
	}
}

func TestCtxGrokSummary(t *testing.T) {
	c := parseGrokSummary(`{"model":"grok-4","stats":{"context_window":{"used_percentage":12.5}}}`)
	if c.Pct != 12.5 || c.Model != "grok-4" {
		t.Fatalf("%+v", c)
	}
	c = parseGrokSummary(`{"context_tokens":50000,"context_window_size":200000}`)
	if c.Pct != 25 {
		t.Fatalf("%+v", c)
	}
}

func TestCtxScriptEndToEnd(t *testing.T) {
	home := t.TempDir()
	dir := "/work/my.proj"
	enc := filepath.Join(home, ".claude", "projects", "-work-my-proj")
	os.MkdirAll(enc, 0o755)
	os.WriteFile(filepath.Join(enc, "a.jsonl"), []byte(`{"type":"assistant","message":{"model":"claude-x","usage":{"input_tokens":1000,"cache_read_input_tokens":19000,"cache_creation_input_tokens":0}}}`+"\n"), 0o644)
	day := filepath.Join(home, ".codex", "sessions", "2026", "12", "18")
	os.MkdirAll(day, 0o755)
	os.WriteFile(filepath.Join(day, "rollout-other.jsonl"), []byte(`{"type":"session_meta","payload":{"cwd":"/elsewhere"}}`+"\n"+`{"payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":1},"model_context_window":10}}}`+"\n"), 0o644)
	os.WriteFile(filepath.Join(day, "rollout-mine.jsonl"), []byte(`{"type":"session_meta","payload":{"cwd":"`+dir+`"}}`+"\n"+`{"payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":81498},"model_context_window":258400}}}`+"\n"), 0o644)
	reqs := []ctxReq{{0, "claude", dir, 0}, {1, "codex", dir, 0}, {2, "grok", dir, 0}}
	c := exec.Command("sh", "-c", ctxScript(reqs))
	c.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=")
	out, err := c.Output()
	if err != nil {
		t.Fatal(err, string(out))
	}
	got := parseCtxOutput(string(out), reqs)
	if got[0].Pct != 10 || got[0].Model != "claude-x" {
		t.Fatalf("claude %+v\n%s", got[0], out)
	}
	if got[1].Pct != 31.5 {
		t.Fatalf("codex must match the rollout by cwd: %+v\n%s", got[1], out)
	}
	if got[2].hasData() {
		t.Fatalf("grok without logs must be n/a: %+v", got[2])
	}
}

func TestCtxMergeAndCell(t *testing.T) {
	p := Pane{Kind: "claude", Model: "sonnet"}
	line := parseScreenCtx("claude", "Context 29% $1.50")
	tr := Ctx{Pct: 80, Tokens: 160000, Window: 200000, Cost: -1, Weekly: -1, Session: -1, Model: "m", Source: "transcript"}
	if m := mergeCtx(p, line, tr); m.Pct != 80 || m.Source != "transcript" || m.Cost != 1.5 || m.CostSrc != "claude" {
		t.Fatalf("session transcript (Claude's own data) must win over the statusline: %+v", m)
	}
	tr.Source = "transcript?"
	if m := mergeCtx(p, line, tr); m.Pct != 29 || m.Source != "statusline" {
		t.Fatalf("statusline must beat an uncertain cwd transcript: %+v", m)
	}
	tr.Source = "transcript"
	if m := mergeCtx(p, naCtx(), tr); m.Pct != 80 || m.Source != "transcript" {
		t.Fatalf("%+v", m)
	}
	if m := mergeCtx(p, naCtx(), naCtx()); m.Pct != -1 || m.Model != "sonnet" {
		t.Fatalf("%+v", m)
	}
	if c := ctxCell(Ctx{Pct: 85}); !strings.Contains(c, "85%!") {
		t.Fatalf("high context needs a non-colour marker: %q", c)
	}
	if c := ctxCell(Ctx{Pct: 70}); strings.Contains(c, "!") || !strings.Contains(c, fgAmber) {
		t.Fatalf("%q", c)
	}
	if c := ctxCell(naCtx()); !strings.Contains(c, "—") || strings.Contains(c, "$") {
		t.Fatalf("unknown pct shows a dash, never blank: %q", c)
	}
	if c := ctxCell(Ctx{Pct: 63, Cost: 279.4, CostSrc: "claude"}); !strings.Contains(c, "$279") || strings.Contains(c, "≈") || strings.Index(c, "63%") > strings.Index(c, "$279") {
		t.Fatalf("pct before cost: %q", c)
	}
	if c := ctxCell(Ctx{Pct: 63, Cost: 279.4, CostSrc: "transcript+sub"}); !strings.Contains(c, "≈$279") {
		t.Fatalf("transcript-derived cost gets ≈: %q", c)
	}
	if c := ctxCell(Ctx{Pct: -1, Cost: -1, CostPending: true}); !strings.Contains(c, "—") || !strings.Contains(c, "…") {
		t.Fatalf("pending: %q", c)
	}
	if fmtTokens(Ctx{Tokens: 81498, Window: 258400}) != "81.5k/258k" || fmtTokens(Ctx{Tokens: 189900, Window: 300000}) != "189.9k/300k" || fmtTokens(Ctx{Tokens: 189900, Window: 300000, Approx: true}) != "~189.9k/300k" || ctxBar(57, 5) != "▓▓▓░░" {
		t.Fatal("formatting")
	}
}

func TestClassifyLogin(t *testing.T) {
	d := defaultConfig().Agents["agy"]
	for _, s := range []string{
		"Welcome to the Antigravity CLI. You are currently not signed in.\nSelect login method:\n> 1. Continue with Google\n  2. Use enterprise SSO",
		"Select an authentication method",
		"Please log in to continue",
	} {
		if got := classify(s, d, false); got != Waiting {
			t.Errorf("%q: %v", s, got)
		}
	}
	if got := classify("I fixed the login page styling.\n> ", d, false); got != Idle {
		t.Errorf("prose about login must stay idle: %v", got)
	}
}

// ---- AC23 hardening: statusline variants, process→transcript mapping, windows ----

func TestCtxStatuslineVariants(t *testing.T) {
	cases := []struct {
		name, text                 string
		ctx, session, weekly, cost float64
	}{
		{"pipe all fields", "❯ \nSession 12% 3h58m | Weekly 51% (resets Tue 5am) | Context 29% | cache 97% | $42.12", 29, 12, 51, 42.12},
		{"reordered", "$7.50 | cache 90% | Context 63% | Weekly 78% | Session 4% 1h", 63, 4, 78, 7.5},
		{"lowercase", "session 12% | weekly 51% | context 43% | cache 97% | $3.00", 43, 12, 51, 3},
		{"bars", "Session ▓▓░░░░ 12% | Weekly ▓▓▓░░░ 51% | Context ▓▓▓▓░░░░ 57% | $9.99", 57, 12, 51, 9.99},
		{"box chars", "╭────╮\n│ ❯ │\n╰────╯\n│ Session 12% 3h58m │ Weekly 51% │ Context 29% │ $42.12 │", 29, 12, 51, 42.12},
		{"wrapped two lines", "Session 12% 3h58m | Weekly 51% (resets Tue 5am)\n| Context 29% | cache 97% | $42.12", 29, 12, 51, 42.12},
		{"above input box then hints", "Session 12% | Weekly 51% | Context 29% | $42.12\n╭──────╮\n│ > │\n╰──────╯\n  ? for shortcuts\n\n\n\n\n\n", 29, 12, 51, 42.12},
		{"ansi colours", "\x1b[38;5;39mSession\x1b[0m 12% | \x1b[1mContext\x1b[0m \x1b[32m29%\x1b[0m | $42.12", 29, 12, -1, 42.12},
		{"ctx without cost", "Context: 88%", 88, -1, -1, -1},
	}
	for _, c := range cases {
		f := parseStatusline(c.text)
		if f.Context != c.ctx || f.Session != c.session || f.Weekly != c.weekly || f.Cost != c.cost {
			t.Errorf("%s: %+v", c.name, f)
		}
		g := parseScreenCtx("claude", c.text)
		if g.Pct != c.ctx || g.Cost != c.cost || g.Weekly != c.weekly || g.Session != c.session {
			t.Errorf("%s via parseScreenCtx: %+v", c.name, g)
		}
		if c.ctx >= 0 && g.Source != "statusline" {
			t.Errorf("%s: source %q", c.name, g.Source)
		}
	}
	if f := parseStatusline("Session 12% | cache 97%"); f.Cache != 97 || f.Context != -1 {
		t.Errorf("cache/no context: %+v", f)
	}
	if g := parseScreenCtx("claude", "Session 12% | Weekly 51%"); g.Pct != -1 || g.Session != 12 || g.Weekly != 51 || g.Source != "" {
		t.Errorf("no context pct must stay n/a, keep quotas: %+v", g)
	}
	if f := parseStatusline("just chatting about $5 and 50 percent\n> "); f.any() {
		t.Errorf("prose must not parse: %+v", f)
	}
	// the statusline may sit above the input box, further than 6 lines from the bottom
	deep := "Session 1% | Context 29% | $1.00\n" + strings.Repeat("filler\n", 8)
	if g := parseScreenCtx("claude", deep); g.Pct != 29 {
		t.Errorf("deep statusline: %+v", g)
	}
}

func writeSess(t *testing.T, home, pid, sid, cwd string) {
	dir := filepath.Join(home, ".claude", "sessions")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, pid+".json"), []byte(`{"pid":`+pid+`,"sessionId":"`+sid+`","cwd":"`+cwd+`","kind":"interactive"}`), 0o644)
}

func writeTr(t *testing.T, home, enc, sid string, tokens int) {
	d := filepath.Join(home, ".claude", "projects", enc)
	os.MkdirAll(d, 0o755)
	line := fmt.Sprintf(`{"type":"assistant","message":{"model":"claude-x","usage":{"input_tokens":%d,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`+"\n", tokens)
	os.WriteFile(filepath.Join(d, sid+".jsonl"), []byte(line), 0o644)
}

// a fake process tree: ps output is injected through a PATH shim.
func runCtxScriptWithPS(t *testing.T, home, psOut string, reqs []ctxReq) (map[int]Ctx, map[int]ctxMeta) {
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\ncat <<'EOF'\n"+psOut+"\nEOF\n"), 0o755)
	c := exec.Command("sh", "-c", ctxScript(reqs))
	c.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+t.TempDir())
	out, err := c.Output()
	if err != nil {
		t.Fatal(err, string(out))
	}
	return parseCtxOutputMeta(string(out), reqs)
}

func TestCtxProcessMapping(t *testing.T) {
	home := t.TempDir()
	dir := "/work/shared"
	enc := "-work-shared"
	// three transcripts in the same project dir; the newest belongs to a bg-spare daemon
	writeTr(t, home, enc, "11111111-1111-1111-1111-111111111111", 40000)
	writeTr(t, home, enc, "22222222-2222-2222-2222-222222222222", 90000)
	writeTr(t, home, enc, "33333333-3333-3333-3333-333333333333", 165000)
	writeTr(t, home, enc, "44444444-4444-4444-4444-444444444444", 12000)
	writeSess(t, home, "101", "11111111-1111-1111-1111-111111111111", dir)
	writeSess(t, home, "201", "22222222-2222-2222-2222-222222222222", dir)
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(home, ".claude", "projects", enc, "33333333-3333-3333-3333-333333333333.jsonl"), future, future)
	ps := `    1     0 /sbin/launchd
  100     1 -zsh
  101   100 claude
  102   101 node some-mcp-server.js
  200     1 -zsh
  201   200 /Users/x/.local/bin/claude --model opus
  202   200 claude bg-spare
  300     1 -zsh
  301   300 claude.exe --print do something
  400     1 -zsh
  401   400 claude --resume 44444444-4444-4444-4444-444444444444
  500     1 -zsh
  501   500 claude`
	reqs := []ctxReq{{0, "claude", dir, 100}, {1, "claude", dir, 200}, {2, "claude", dir, 300}, {3, "claude", dir, 400}, {4, "claude", dir, 500}}
	got, meta := runCtxScriptWithPS(t, home, ps, reqs)
	if got[0].Tokens != 40000 || meta[0].How != "session" || meta[0].PID != "101" || got[0].Source != "transcript" {
		t.Errorf("pane 0: %+v %+v", got[0], meta[0])
	}
	if got[1].Tokens != 90000 || meta[1].How != "session" || meta[1].PID != "201" {
		t.Errorf("pane 1 (same cwd) must get its own transcript, not bg-spare's: %+v %+v", got[1], meta[1])
	}
	if got[2].Tokens != 165000 || meta[2].How != "cwd" || got[2].Source != "transcript?" {
		t.Errorf("pane 2: --print process is not attributed; falls back to newest, flagged uncertain: %+v %+v", got[2], meta[2])
	}
	if got[3].Tokens != 12000 || meta[3].How != "resume" || meta[3].SID != "44444444-4444-4444-4444-444444444444" {
		t.Errorf("pane 3 --resume fallback: %+v %+v", got[3], meta[3])
	}
	if got[4].Source != "transcript?" || meta[4].How != "cwd" {
		t.Errorf("pane 4 no session file, no resume arg: %+v %+v", got[4], meta[4])
	}
}

func TestCtxWindowTable(t *testing.T) {
	old := ctxWindowTable
	defer func() { ctxWindowTable = old }()
	ctxWindowTable = defaultContextWindows()
	if windowFor("claude-opus-5-5") != 300000 || windowFor("claude-sonnet-4-5") != 200000 || windowFor("claude-opus-4-5[1m]") != 1000000 {
		t.Fatal("defaults")
	}
	ctxWindowTable["claude-sonnet"] = 500000
	if windowFor("claude-sonnet-5-5") != 500000 || windowFor("claude-opus-5-5-20261201") != 300000 {
		t.Fatal("config override / substring match")
	}
	body := `{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1,"cache_read_input_tokens":86599,"cache_creation_input_tokens":0}}}`
	if c := parseClaudeTranscript(body); c.Window != 300000 || c.Pct != 28.9 {
		t.Fatalf("%+v", c)
	}
	// config.json context_windows merges over the defaults
	h := t.TempDir()
	t.Setenv("TADE_HOME", h)
	os.WriteFile(filepath.Join(h, "config.json"), []byte(`{"context_windows":{"claude-foo":123000}}`), 0o644)
	cfg := loadConfig()
	if cfg.ContextWindows["claude-foo"] != 123000 || cfg.ContextWindows["claude-opus-5-5"] != 300000 || windowFor("claude-foo-1") != 123000 {
		t.Fatalf("%v", cfg.ContextWindows)
	}
}

func TestCtxWindowCalibration(t *testing.T) {
	old := ctxWindowTable
	defer func() { ctxWindowTable = old }()
	ctxWindowTable = map[string]int{}
	tr := newTracker()
	a := Pane{ID: "%1", Kind: "claude", Name: "a"}
	b := Pane{ID: "%2", Kind: "claude", Name: "b"}
	tr.sc[a.key()] = parseScreenCtx("claude", "Context 57% | $1")
	tr.cm.tr[a.key()] = Ctx{Pct: 85.8, Tokens: 171700, Window: 200000, Cost: -1, Weekly: -1, Session: -1, Model: "claude-new-1", Source: "transcript"}
	// b has no statusline: same model, only a transcript
	tr.cm.tr[b.key()] = Ctx{Pct: 42.5, Tokens: 85000, Window: 200000, Cost: -1, Weekly: -1, Session: -1, Model: "claude-new-1", Source: "transcript"}
	ca := tr.Ctx(a)
	if ca.Pct != 57 || ca.Window != 301000 || ca.Tokens != 171700 {
		t.Fatalf("statusline wins, tokens+window filled: %+v", ca)
	}
	cb := tr.Ctx(b)
	if cb.Window != 301000 || cb.Pct != 28.2 {
		t.Fatalf("b must use the calibrated window: %+v", cb)
	}
	// an uncertain ("transcript?") transcript must never calibrate
	tr2 := newTracker()
	tr2.sc[a.key()] = parseScreenCtx("claude", "Context 20% | $1")
	tr2.cm.tr[a.key()] = Ctx{Pct: 50, Tokens: 100000, Window: 200000, Cost: -1, Weekly: -1, Session: -1, Model: "m", Source: "transcript?"}
	tr2.Ctx(a)
	if tr2.cm.calibrated("m") != 0 {
		t.Fatal("uncertain transcript calibrated")
	}
}

// ---- Claude's own data: priority, compact, cost, remote-control ----

func asst(id, req, model string, in, out, cr, cc int) string {
	return fmt.Sprintf(`{"type":"assistant","requestId":%q,"message":{"id":%q,"model":%q,"usage":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d}}}`+"\n", req, id, model, in, out, cr, cc)
}

func TestCtxCostDedupe(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	// msg_1 is streamed as three lines (same id+requestId): only the last counts. msg_2 is opus too.
	body := asst("msg_1", "req_1", "claude-opus-5-5", 10, 5, 0, 100000) +
		asst("msg_1", "req_1", "claude-opus-5-5", 10, 50, 0, 100000) +
		asst("msg_1", "req_1", "claude-opus-5-5", 10, 500, 0, 100000) +
		asst("msg_2", "req_2", "claude-opus-5-5", 20, 1000, 100000, 50000) +
		asst("msg_3", "req_3", "claude-haiku-5-5", 1000, 2000, 0, 0) +
		`{"type":"assistant","message":{"model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}` + "\n"
	c, detail := parseClaudeTranscriptX(body)
	// opus: in 30 out 1500 cr 100000 cc 150000 ; haiku: in 1000 out 2000
	opus := (30*4 + 1500*20 + 150000*5 + 100000*0.20) / 1e6
	haiku := (1000*0.10 + 2000*0.50) / 1e6
	want := math.Round((opus+haiku)*100) / 100
	if c.Cost != want || c.CostSrc != "transcript" {
		t.Fatalf("cost %v want %v (%v)\n%v", c.Cost, want, c.CostSrc, detail)
	}
	if c.Model != "claude-haiku-5-5" || c.Tokens != 1000 {
		t.Fatalf("last usage is the context: %+v", c)
	}
	// an unpriced model makes the cost unknown rather than wrong; override via config "prices"
	body2 := asst("m", "r", "claude-mystery-1", 100, 100, 0, 0)
	if c, _ := parseClaudeTranscriptX(body2); c.Cost != -1 {
		t.Fatalf("unpriced: %+v", c)
	}
	priceTable["claude-mystery"] = Price{1, 2, 3, 4}
	if c, _ := parseClaudeTranscriptX(body2); c.Cost != 0 { // (100*1+100*2)/1e6 rounds to $0.00
		t.Fatalf("override: %+v", c)
	}
	h := t.TempDir()
	t.Setenv("TADE_HOME", h)
	os.WriteFile(filepath.Join(h, "config.json"), []byte(`{"prices":{"claude-foo":{"input":7,"output":8,"cache_write":9,"cache_read":1}}}`), 0o644)
	cfg := loadConfig()
	if cfg.Prices["claude-foo"].Out != 8 || cfg.Prices["claude-opus-5-5"].Out != 20 {
		t.Fatalf("%v", cfg.Prices)
	}
}

func TestCtxCompactFixture(t *testing.T) {
	pre := asst("a", "ra", "claude-opus-5-5", 5, 50, 80000, 6000)
	boundary := `{"type":"system","subtype":"compact_boundary","content":"Conversation compacted"}` + "\n" +
		`{"type":"user","isCompactSummary":true,"message":{"content":"summary"}}` + "\n"
	c := parseClaudeTranscript(pre + boundary)
	if !c.Compacted || c.Pct < 0 || c.Tokens != 86005 || c.Source != "transcript" || c.Window != 300000 {
		t.Fatalf("compacted: latest usage must be kept as-is: %+v", c)
	}
	// the next reply makes the usage valid again
	c = parseClaudeTranscript(pre + boundary + asst("b", "rb", "claude-opus-5-5", 3, 20, 20000, 1000))
	if c.Compacted || c.Tokens != 21003 {
		t.Fatalf("after next reply: %+v", c)
	}
	// text that merely mentions compact_boundary inside an assistant message is not a compaction
	talk := `{"type":"assistant","message":{"id":"x","model":"claude-opus-5-5","content":[{"type":"text","text":"a compact_boundary entry"}],"usage":{"input_tokens":1,"cache_read_input_tokens":9}}}` + "\n"
	if c := parseClaudeTranscript(pre + talk); c.Compacted {
		t.Fatalf("%+v", c)
	}
	// merged: the transcript is used as-is (compaction is informational only)
	p := Pane{Kind: "claude"}
	tr := parseClaudeTranscript(pre + boundary)
	m := mergeCtx(p, parseScreenCtx("claude", "Session 1% | Weekly 2% | Context 0% | $42.48"), tr)
	if m.Source != "transcript" || m.Tokens != 86005 || !m.Compacted || m.CostSrc != "claude" {
		t.Fatalf("%+v", m)
	}
	m = mergeCtx(p, naCtx(), tr)
	if m.Source != "transcript" || m.Pct < 0 || fmtPct(m) == "n/a" {
		t.Fatalf("%+v", m)
	}
}

func TestCtxCompactPostTokens(t *testing.T) {
	pre := asst("a", "ra", "claude-opus-5-5", 5, 50, 80000, 6000)
	bnd := `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","preTokens":87532,"postTokens":20258,"cumulativeDroppedTokens":2454193,"durationMs":34670}}` + "\n" +
		`{"type":"user","isCompactSummary":true,"message":{"content":"summary"}}` + "\n"
	c := parseClaudeTranscript(pre + bnd)
	if !c.Compacted || c.Tokens != 20258 || c.Window != 300000 || math.Abs(c.Pct-6.75) > 0.1 || c.Source != "transcript" || c.CompactPre != 87532 || c.CompactPost != 20258 {
		t.Fatalf("%+v", c)
	}
	_, d := parseClaudeTranscriptX(pre + bnd)
	if !strings.Contains(strings.Join(d, "\n"), "postTokens") {
		t.Fatalf("debug: %v", d)
	}
	c = parseClaudeTranscript(pre + bnd + asst("b", "rb", "claude-opus-5-5", 3, 20, 20000, 1000))
	if c.Compacted || c.Tokens != 21003 || c.CompactPost != 0 || c.CompactPre != 0 {
		t.Fatalf("newer reply wins: %+v", c)
	}
	// the shell/awk reduction (tail read) yields the same
	home := t.TempDir()
	t.Setenv("HOME", home)
	sid := "88888888-8888-8888-8888-888888888888"
	d2 := filepath.Join(home, ".claude", "projects", "-w")
	os.MkdirAll(d2, 0o755)
	os.WriteFile(filepath.Join(d2, sid+".jsonl"), []byte(pre+bnd), 0o644)
	writeSess(t, home, "311", sid, "/w")
	ps := "    1     0 -zsh\n  310     1 -zsh\n  311   310 claude"
	got, _ := runCtxScriptWithPS(t, home, ps, []ctxReq{{0, "claude", "/w", 310}})
	if got[0].Tokens != 20258 || got[0].CompactPre != 87532 || got[0].CompactPost != 20258 {
		t.Fatalf("script: %+v", got[0])
	}
}

func TestCtxCompactRush(t *testing.T) {
	m := newCtxMgr()
	now := time.Now()
	m.last["h"] = now
	m.rush["h"] = true
	m.busy["h"] = true // keep refresh from spawning a real fetch
	m.refresh([]Pane{{Host: "h"}}, now.Add(time.Second), false)
	m.busy["h"] = false
	m.mu.Lock()
	due := !m.busy["h"] && (m.rush["h"] || now.Add(time.Second).Sub(m.last["h"]) >= ctxEvery)
	m.rush["h"] = false
	due2 := now.Add(time.Second).Sub(m.last["h"]) >= ctxEvery
	m.mu.Unlock()
	if !due || due2 {
		t.Fatalf("rush must bypass the throttle exactly once: %v %v", due, due2)
	}
}

func TestCtxStatuslineTruncatedCost(t *testing.T) {
	for _, tc := range []struct {
		text string
		cost float64
	}{
		{"Session 12% | Context 57% | cache 97% | $3", -1},
		{"Session 12% | Context 57% | cache 97% | $30.", -1},
		{"Session 12% | Context 57% | cache 97% | $30.6", -1},
		{"Session 12% | Context 57% | cache 97% | $", -1},
		{"Session 12% | Context 57% | cache 97% | $30.64", 30.64},
		{"Session 12% | Context 57% | $30.64 | cache 97%", 30.64},
	} {
		f := parseStatusline(tc.text)
		if f.Cost != tc.cost || f.Context != 57 {
			t.Errorf("%q: %+v", tc.text, f)
		}
	}
	// a complete statusline $ is Claude's official number: it wins over the transcript sums
	p := Pane{Kind: "claude"}
	tr := Ctx{Pct: 10, Tokens: 1, Window: 10, Cost: 5.25, CostSrc: "transcript+sub", Weekly: -1, Session: -1, Source: "transcript", Model: "m"}
	if m := mergeCtx(p, parseScreenCtx("claude", "Context 10% | $9.99"), tr); m.Cost != 9.99 || m.CostSrc != "claude" {
		t.Fatalf("%+v", m)
	}
	// a truncated statusline $ is rejected: the transcript cost (≈) takes over
	if m := mergeCtx(p, parseScreenCtx("claude", "Session 1% | Context 10% | cache 9% | $3"), tr); m.Cost != 5.25 || m.CostSrc != "transcript+sub" {
		t.Fatalf("%+v", m)
	}
}

func TestCtxSourcePriority(t *testing.T) {
	p := Pane{Kind: "claude"}
	sl := parseScreenCtx("claude", "Session 3% | Weekly 4% | Context 29% | $1.50")
	certain := Ctx{Pct: 63, Tokens: 189900, Window: 300000, Cost: -1, Weekly: -1, Session: -1, Model: "claude-opus-5-5", Source: "transcript"}
	guess := Ctx{Pct: 23, Tokens: 45000, Window: 200000, Cost: -1, Weekly: -1, Session: -1, Model: "claude-haiku-5-5", Source: "transcript?"}
	if m := mergeCtx(p, sl, certain); m.Pct != 63 || m.Source != "transcript" || m.Weekly != 4 || m.Session != 3 {
		t.Fatalf("1 session transcript: %+v", m)
	}
	if m := mergeCtx(p, sl, guess); m.Pct != 29 || m.Source != "statusline" || m.Window != 200000 || m.Tokens != 58000 || !m.Approx {
		t.Fatalf("2 statusline beats a guess: %+v", m)
	}
	if m := mergeCtx(p, naCtx(), guess); m.Pct != 23 || m.Source != "transcript?" {
		t.Fatalf("3 guess only when nothing else: %+v", m)
	}
	if _, why := mergeCtxWhy(p, sl, certain); len(why) == 0 {
		t.Fatal("decision chain missing")
	}
}

func TestCtxRemoteControl(t *testing.T) {
	home := t.TempDir()
	dir := "/work/rc"
	writeTr(t, home, "-work-rc", "99999999-9999-9999-9999-999999999999", 45000) // a haiku transcript in the same cwd
	ps := `    1     0 /sbin/launchd
  100     1 -zsh
  101   100 claude remote-control --name x
  102   101 claude --print child
  200     1 -zsh
  201   200 claude remote-control
  202   201 claude --resume 99999999-9999-9999-9999-999999999999`
	got, meta := runCtxScriptWithPS(t, home, ps, []ctxReq{{0, "claude", dir, 100}, {1, "claude", dir, 200}})
	if meta[0].How != "remote-control" || got[0].Source != "remote-control" || got[0].Pct != -1 {
		t.Fatalf("remote-control must be n/a, never the cwd transcript: %+v %+v", got[0], meta[0])
	}
	if meta[1].How != "resume" || got[1].Tokens != 45000 {
		t.Fatalf("an interactive session in the tree still wins: %+v %+v", got[1], meta[1])
	}
	p := Pane{Kind: "claude"}
	m := mergeCtx(p, parseScreenCtx("claude", "Context 23% | $1.00"), got[0])
	if m.Pct != -1 || m.Source != "remote-control" || m.Cost != -1 {
		t.Fatalf("%+v", m)
	}
}

func TestCtxScriptCostAndCompact(t *testing.T) {
	// the awk reduction on the host must give the same answer as parsing the raw file
	home := t.TempDir()
	sid := "77777777-7777-7777-7777-777777777777"
	d := filepath.Join(home, ".claude", "projects", "-w")
	os.MkdirAll(d, 0o755)
	raw := asst("m1", "r1", "claude-opus-5-5", 10, 5, 0, 1000) + asst("m1", "r1", "claude-opus-5-5", 10, 90, 0, 1000) +
		asst("m2", "r2", "claude-opus-5-5", 20, 400, 1000, 2000) + `{"type":"user","message":{"content":"hello"}}` + "\n"
	os.WriteFile(filepath.Join(d, sid+".jsonl"), []byte(raw), 0o644)
	writeSess(t, home, "301", sid, "/w")
	ps := "    1     0 -zsh\n  300     1 -zsh\n  301   300 claude"
	got, meta := runCtxScriptWithPS(t, home, ps, []ctxReq{{0, "claude", "/w", 300}})
	want := parseClaudeTranscript(raw)
	if meta[0].How != "session" || got[0].Tokens != want.Tokens || got[0].Cost != want.Cost || want.Cost <= 0 || got[0].CostSrc != "transcript+sub" {
		t.Fatalf("script %+v vs raw %+v", got[0], want)
	}
	// compaction is detected by the script too
	os.WriteFile(filepath.Join(d, sid+".jsonl"), []byte(raw+`{"type":"system","subtype":"compact_boundary"}`+"\n"), 0o644)
	got, _ = runCtxScriptWithPS(t, home, ps, []ctxReq{{0, "claude", "/w", 300}})
	if !got[0].Compacted || got[0].Pct < 0 || got[0].Tokens != want.Tokens {
		t.Fatalf("%+v", got[0])
	}
}

func TestStatsIgnoresRemotePID(t *testing.T) {
	tbl := map[int]proc{4242: {4242, 1, 777, "x"}}
	r := parseScan("mini", strings.Join([]string{"/tmp/tmux-1/default", "%1", "work", "0", "0", "claude", "t", "/p", "", "0", "4242"}, sep), true)
	if len(r.Panes) != 1 || r.Panes[0].PID != 4242 {
		t.Fatalf("%+v", r.Panes)
	}
	// a local process with the same number must not be counted for the remote pane
	_, _, rss, loc := linkedStats(tbl, r.Panes)
	if rss != 0 || len(loc) != 0 {
		t.Fatalf("remote pid leaked into local stats: %d %v", rss, loc)
	}
}

func TestCtxDebugOutput(t *testing.T) {
	// the debug printer must be wired: unknown name -> exit 1
	if rc := ctxDebug(io.Discard, defaultConfig(), flags{}, "definitely-no-such-session-xyz"); rc != 1 {
		t.Fatalf("rc=%d", rc)
	}
}

// ---- E1/E2/E3: incremental transcript cost, subagents, cost policy, window rounding ----

// ctxFixture builds a ~/.claude with one session (main + subagents) and returns a runner that
// executes the real script with the given offsets/budget through the same parser the app uses.
type ctxFixture struct {
	t        *testing.T
	home     string
	main     string
	subDir   string
	ps       string
	reqs     []ctxReq
	cc       *costCache
	scripts  int
	sid      string
	lastOut  string
	lastOpts ctxOpts
	etime    string // fake `ps -o etime=` answer (default: unknown)
}

func newCtxFixture(t *testing.T) *ctxFixture {
	home := t.TempDir()
	sid := "88888888-8888-8888-8888-888888888888"
	d := filepath.Join(home, ".claude", "projects", "-w")
	os.MkdirAll(d, 0o755)
	f := &ctxFixture{t: t, home: home, sid: sid, main: filepath.Join(d, sid+".jsonl"), subDir: filepath.Join(d, sid, "subagents"),
		ps: "    1     0 -zsh\n  300     1 -zsh\n  301   300 claude", reqs: []ctxReq{{0, "claude", "/w", 300}}, cc: newCostCache()}
	os.MkdirAll(f.subDir, 0o755)
	os.WriteFile(filepath.Join(d, "x"), nil, 0o644)
	writeSess(t, home, "301", sid, "/w")
	return f
}

func (f *ctxFixture) append(path, s string) {
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		f.t.Fatal(err)
	}
	defer fh.Close()
	fh.WriteString(s)
}

// run executes the script with the cache's current offsets, folds the output into f.cc.
func (f *ctxFixture) run(budget, maxFiles int) (Ctx, ctxMeta) {
	bin := f.t.TempDir()
	os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\ncat <<'EOF'\n"+f.ps+"\nEOF\n"), 0o755)
	if f.etime != "" {
		bin = fakePsEtime(f.t, f.ps, f.etime)
	}
	o := ctxOpts{Cost: true, Budget: budget, MaxFiles: maxFiles, Offsets: f.cc.offsets("local", time.Now())}
	f.lastOpts = o
	c := exec.Command("sh", "-c", ctxScriptOpt(f.reqs, o))
	c.Env = append(os.Environ(), "HOME="+f.home, "CLAUDE_CONFIG_DIR=", "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+f.t.TempDir())
	out, err := c.Output()
	if err != nil {
		f.t.Fatal(err, string(out))
	}
	f.lastOut = string(out)
	f.scripts++
	got, meta := parseCtxOutputCost(string(out), f.reqs, "local", f.cc, true, time.Now())
	return got[0], meta[0]
}

func TestCostIncrementalMatchesFull(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	f := newCtxFixture(t)
	part1 := asst("m1", "r1", "claude-opus-5-5", 10, 5, 0, 1000) + asst("m1", "r1", "claude-opus-5-5", 10, 90, 0, 1000) +
		asst("m2", "r2", "claude-opus-5-5", 20, 400, 1000, 2000)
	f.append(f.main, part1)
	c1, _ := f.run(1<<30, 100)
	if c1.CostPending || c1.Cost <= 0 || c1.CostSrc != "transcript+sub" {
		t.Fatalf("first run: %+v", c1)
	}
	// append: only the new bytes may be read; the sums equal a full recompute
	more := asst("m3", "r3", "claude-opus-5-5", 5, 700, 3000, 400) + asst("m4", "r4", "claude-haiku-5-5", 100, 200, 0, 0)
	f.append(f.main, more)
	c2, _ := f.run(1<<30, 100)
	want := parseClaudeTranscript(part1 + more)
	if c2.Cost != want.Cost || c2.Cost <= c1.Cost {
		t.Fatalf("incremental %v vs full %v (first %v)", c2.Cost, want.Cost, c1.Cost)
	}
	a := f.cc.Files[fkey("local", f.sid, "main")]
	if a.Off != int64(len(part1)+len(more)) {
		t.Fatalf("offset %d want %d", a.Off, len(part1)+len(more))
	}
	// the second run was handed the stored offset, i.e. it reads only the appended bytes
	if !strings.Contains(f.lastOpts.Offsets, "main\t"+strconv.Itoa(len(part1))+"\t") {
		t.Fatalf("offsets table: %q", f.lastOpts.Offsets)
	}
	// nothing new: unchanged, no re-read
	c3, _ := f.run(1<<30, 100)
	if c3.Cost != c2.Cost || strings.Contains(f.lastOut, "#M") {
		t.Fatalf("idle run must not re-read: %+v\n%s", c3, f.lastOut)
	}
	// a streamed message split across two runs (partial line first, completed later) counts once
	full := asst("m5", "r5", "claude-opus-5-5", 7, 900, 100, 50)
	f.append(f.main, full[:len(full)/2])
	f.run(1<<30, 100)
	f.append(f.main, full[len(full)/2:])
	c4, _ := f.run(1<<30, 100)
	if want := parseClaudeTranscript(part1 + more + full); c4.Cost != want.Cost {
		t.Fatalf("partial line: %v vs %v", c4.Cost, want.Cost)
	}
	// same message id re-streamed in a later run: the old value is taken back
	f.append(f.main, asst("m5", "r5", "claude-opus-5-5", 7, 2900, 100, 50))
	c5, _ := f.run(1<<30, 100)
	if want := parseClaudeTranscript(part1 + more + full + asst("m5", "r5", "claude-opus-5-5", 7, 2900, 100, 50)); c5.Cost != want.Cost {
		t.Fatalf("cross-run duplicate: %v vs %v", c5.Cost, want.Cost)
	}
}

func TestCostTruncationResets(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	f := newCtxFixture(t)
	big := asst("m1", "r1", "claude-opus-5-5", 10, 500, 0, 100000) + asst("m2", "r2", "claude-opus-5-5", 10, 500, 0, 100000)
	f.append(f.main, big)
	c1, _ := f.run(1<<30, 100)
	// the file shrinks (rotated / rewritten): must reset, not keep the old sums
	small := asst("n1", "q1", "claude-opus-5-5", 1, 1, 0, 10)
	os.WriteFile(f.main, []byte(small), 0o644)
	c2, _ := f.run(1<<30, 100)
	if want := parseClaudeTranscript(small); c2.Cost != want.Cost || c2.Cost >= c1.Cost {
		t.Fatalf("shrink: %v want %v (was %v)", c2.Cost, want.Cost, c1.Cost)
	}
	// rewritten with the same-or-larger size but different head: detected by the head signature
	other := strings.Repeat(" ", 300) + "\n" + asst("z1", "y1", "claude-opus-5-5", 3, 3, 0, 20000)
	os.WriteFile(f.main, []byte(other), 0o644)
	c3, _ := f.run(1<<30, 100)
	if want := parseClaudeTranscript(other); c3.Cost != want.Cost {
		t.Fatalf("rotation: %v want %v", c3.Cost, want.Cost)
	}
}

func TestCostIncludesSubagents(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	f := newCtxFixture(t)
	mainBody := asst("m1", "r1", "claude-opus-5-5", 10, 500, 0, 100000)
	sub1 := asst("s1", "t1", "claude-opus-5-5", 10, 800, 5000, 60000) + asst("s2", "t2", "claude-haiku-5-5", 400, 800, 0, 0)
	sub2 := asst("s3", "t3", "claude-sonnet-5-5", 100, 100, 0, 9000)
	f.append(f.main, mainBody)
	f.append(filepath.Join(f.subDir, "agent-a1.jsonl"), sub1)
	f.append(filepath.Join(f.subDir, "agent-b2.jsonl"), sub2)
	c, m := f.run(1<<30, 100)
	want := parseClaudeTranscript(mainBody + sub1 + sub2)
	if c.Cost != want.Cost || c.CostSrc != "transcript+sub" || len(m.Files) != 3 {
		t.Fatalf("main+subagents: %+v want %v files=%d", c, want.Cost, len(m.Files))
	}
	if only := parseClaudeTranscript(mainBody); only.Cost >= c.Cost {
		t.Fatal("fixture too small to tell")
	}
	// context still comes from the main transcript only (the subagents' usage is not the session's window)
	if c.Tokens != 100010 || c.Model != "claude-opus-5-5" {
		t.Fatalf("context must come from the main file: %+v", c)
	}
	// a subagent file that grows later is picked up incrementally
	f.append(filepath.Join(f.subDir, "agent-a1.jsonl"), asst("s9", "t9", "claude-opus-5-5", 1, 1000, 0, 0))
	c2, _ := f.run(1<<30, 100)
	if want := parseClaudeTranscript(mainBody + sub1 + sub2 + asst("s9", "t9", "claude-opus-5-5", 1, 1000, 0, 0)); c2.Cost != want.Cost {
		t.Fatalf("growing subagent: %v vs %v", c2.Cost, want.Cost)
	}
}

func TestCostBudgetCatchesUpInSteps(t *testing.T) {
	old := priceTable
	defer func() { priceTable = old }()
	priceTable = defaultPrices()
	f := newCtxFixture(t)
	var all strings.Builder
	for i := 0; i < 60; i++ {
		all.WriteString(asst(fmt.Sprintf("m%d", i), fmt.Sprintf("r%d", i), "claude-opus-5-5", 10, 100+i, 1000, 500))
	}
	f.append(f.main, all.String())
	f.append(filepath.Join(f.subDir, "agent-a1.jsonl"), asst("s1", "t1", "claude-opus-5-5", 5, 5, 5, 5000))
	budget := len(all.String()) / 4
	steps, pending := 0, true
	var c Ctx
	for pending && steps < 40 {
		c, _ = f.run(budget, 100)
		pending = c.CostPending
		steps++
		if pending && c.Cost >= 0 {
			t.Fatalf("a partial cost must not be shown: %+v", c)
		}
	}
	want := parseClaudeTranscript(all.String() + asst("s1", "t1", "claude-opus-5-5", 5, 5, 5, 5000))
	if pending || steps < 4 || c.Cost != want.Cost {
		t.Fatalf("steps=%d pending=%v cost=%v want %v", steps, pending, c.Cost, want.Cost)
	}
	// context is available from the very first (budget-limited) run
	if first, _ := newCtxFixtureRunFirst(t); first.Tokens == 0 {
		t.Fatal("context must not wait for the cost")
	}
}

func newCtxFixtureRunFirst(t *testing.T) (Ctx, ctxMeta) {
	f := newCtxFixture(t)
	f.append(f.main, strings.Repeat(asst("m", "r", "claude-opus-5-5", 10, 100, 1000, 500), 50))
	return f.run(100, 1)
}

func TestCtxCachePersists(t *testing.T) {
	cc := newCostCache()
	now := time.Now()
	cc.apply("h", "sid1", 1000, []fileDelta{{Name: "main", Size: 100, NewOff: 100, Sig: "123", Sums: map[string]tokUsage{"claude-opus-5-5": {1, 2, 3, 4}}, Rec: []recEnt{{"msg_1|req_1", "claude-opus-5-5", tokUsage{1, 2, 3, 4}}}}}, now)
	path := filepath.Join(t.TempDir(), "ctxcache.json")
	cc.save(path)
	back := loadCostCache(path)
	a := back.Files[fkey("h", "sid1", "main")]
	if a == nil || a.Off != 100 || a.Sig != "123" || a.Sums["claude-opus-5-5"].CC != 4 || len(a.Recent) != 1 {
		t.Fatalf("%+v", a)
	}
	if !strings.Contains(back.offsets("h", now), "=sid1\t1000\nmain\t100\t123\n") {
		t.Fatalf("%q", back.offsets("h", now))
	}
	// sessions not seen for a week are dropped
	cc.Sess["h|old"] = &sessAcc{Seen: now.Add(-10 * 24 * time.Hour).Unix(), Files: []string{"main"}}
	cc.Files[fkey("h", "old", "main")] = &fileAcc{Off: 1, Size: 1}
	cc.prune(now)
	if cc.Files[fkey("h", "old", "main")] != nil || cc.Sess["h|old"] != nil {
		t.Fatal("stale session kept")
	}
}

func TestCostPolicyPrecedence(t *testing.T) {
	p := Pane{Kind: "claude"}
	tr := Ctx{Pct: 10, Tokens: 1, Window: 10, Cost: 7.5, CostSrc: "transcript+sub", Weekly: -1, Session: -1, Source: "transcript", Model: "m"}
	// 1. complete statusline $ -> claude
	if m := mergeCtx(p, parseScreenCtx("claude", "Session 1% | Context 10% | $42.48"), tr); m.Cost != 42.48 || m.CostSrc != "claude" {
		t.Fatalf("1: %+v", m)
	}
	// 2. truncated "$3" or none -> transcript+sub
	for _, line := range []string{"Session 1% | Context 10% | cache 90% | $3", "Session 1% | Context 10%", ""} {
		if m := mergeCtx(p, parseScreenCtx("claude", line), tr); m.Cost != 7.5 || m.CostSrc != "transcript+sub" {
			t.Fatalf("2 %q: %+v", line, m)
		}
	}
	// 3. still computing -> pending, no number
	tp := tr
	tp.Cost, tp.CostSrc, tp.CostPending = -1, "", true
	if m := mergeCtx(p, naCtx(), tp); m.Cost != -1 || !m.CostPending || fmtCostShort(m) != "…" {
		t.Fatalf("3: %+v", m)
	}
	// 4. nothing known
	tn := tr
	tn.Cost, tn.CostSrc = -1, ""
	if m := mergeCtx(p, naCtx(), tn); m.Cost != -1 || m.CostPending || fmtCostShort(m) != "" {
		t.Fatalf("4: %+v", m)
	}
	// an uncertain cwd transcript never contributes cost
	tg := tr
	tg.Source = "transcript?"
	if m := mergeCtx(p, naCtx(), tg); m.Cost != -1 {
		t.Fatalf("5: %+v", m)
	}
}

func TestCtxWindowRounding(t *testing.T) {
	old := ctxWindowTable
	defer func() { ctxWindowTable = old }()
	ctxWindowTable = defaultContextWindows()
	// 86.6k/29% = 298.6k: within 1% of the table's 300k -> the table value wins
	if w := snapWindow(298600, "claude-opus-5-5"); w != 300000 {
		t.Fatalf("%d", w)
	}
	if w := snapWindow(301228, "claude-opus-5-5"); w != 300000 {
		t.Fatalf("%d", w)
	}
	if w := snapWindow(258400, "claude-x"); w != 258000 { // far from every table value: just nearest 1k
		t.Fatalf("%d", w)
	}
	if w := snapWindow(199500, "claude-x"); w != 200000 {
		t.Fatalf("%d", w)
	}
	m := newCtxMgr()
	m.calibrate("claude-opus-5-5", 171700, 57)
	if m.calibrated("claude-opus-5-5") != 300000 {
		t.Fatalf("calibrated %d", m.calibrated("claude-opus-5-5"))
	}
	// the table, --debug and the sidebar format windows identically
	if fmtWin(300000) != "300k" || fmtWin(301000) != "301k" || fmtWin(1000000) != "1M" || fmtWin(258400) != "258k" {
		t.Fatal("fmtWin")
	}
	if fmtTokens(Ctx{Tokens: 86600, Window: 300000}) != "86.6k/300k" {
		t.Fatal(fmtTokens(Ctx{Tokens: 86600, Window: 300000}))
	}
}
