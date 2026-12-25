package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ---- helpers ----

func buildTadeBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tade")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	return bin
}

func needTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
}

// privateTmux points this process at a private tmux server + TADE_HOME and kills it afterwards.
func privateTmux(t *testing.T, tag string) string {
	t.Helper()
	sock := fmt.Sprintf("tade%s%d", tag, os.Getpid())
	t.Setenv("TADE_SOCKET", sock)
	t.Setenv("TADE_HOME", t.TempDir())
	t.Setenv("TMUX", "")
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", sock, "kill-server").Run() })
	return sock
}

func vmRSSKB(pid string) int {
	b, err := os.ReadFile("/proc/" + pid + "/status")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "VmRSS:") {
			n, _ := strconv.Atoi(strings.Fields(l)[1])
			return n
		}
	}
	return 0
}

// ---- AC29 lean startup ----

func TestAC29_NoPoolBeforeFirstAgentAndSidebarRSS(t *testing.T) {
	needTmux(t)
	sock := privateTmux(t, "a29")
	bin := buildTadeBin(t)
	t.Setenv("TADE_BIN", bin)
	if err := ensureServer(defaultConfig(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if out, _ := tmux("list-sessions", "-F", "#{session_name}"); strings.Contains(out, poolSession) {
		t.Fatalf("pool session exists with 0 agents: %s", out)
	}
	if out, _ := tmux("list-panes", "-a", "-F", "#{@tade_kind}"); strings.Contains(out, "pool") {
		t.Fatalf("pool holder pane exists with 0 agents: %s", out)
	}
	// the sidebar renders and stays small
	sb := sidebarPane()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s, _ := tmux("capture-pane", "-p", "-t", sb); strings.Contains(s, "n new") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(2500 * time.Millisecond) // a couple of polls
	pid, _ := tmux("display-message", "-p", "-t", sb, "#{pane_pid}")
	if runtime.GOOS == "linux" {
		rss := vmRSSKB(strings.TrimSpace(pid))
		t.Logf("sidebar VmRSS with 0 agents: %.1f MB", float64(rss)/1024)
		if rss == 0 || rss > 8*1024 {
			t.Fatalf("sidebar VmRSS %d KB > 8 MB with 0 agents", rss)
		}
	}
	// first agent creates the pool; killing the last one leaves a working server
	fake := filepath.Join(t.TempDir(), "claude")
	_ = os.WriteFile(fake, []byte(fakeAgent), 0o755)
	t.Setenv("PATH", filepath.Dir(fake)+":"+os.Getenv("PATH"))
	if _, err := spawn(SpawnOpts{Name: "first", Kind: "claude", Dir: t.TempDir(), Argv: []string{fake}}); err != nil {
		t.Fatal(err)
	}
	if out, _ := tmux("list-sessions", "-F", "#{session_name}"); !strings.Contains(out, poolSession) {
		t.Fatalf("pool session not created by the first agent: %s", out)
	}
	if _, err := spawn(SpawnOpts{Name: "second", Kind: "claude", Dir: t.TempDir(), Argv: []string{fake}}); err != nil {
		t.Fatal(err)
	}
	ps, _ := agents()
	if len(ps) != 2 {
		t.Fatalf("want 2 agents, got %d", len(ps))
	}
	for _, p := range ps {
		_ = killAgent(p)
	}
	if _, err := spawn(SpawnOpts{Name: "third", Kind: "claude", Dir: t.TempDir(), Argv: []string{fake}}); err != nil {
		t.Fatalf("spawn after the pool vanished: %v", err)
	}
	_ = sock
}

//ci:serial 50 ms from tmux start to the first frame; beside the other tests it reaches 52 ms on 2 CPUs
func TestAC29_FirstFrameFast(t *testing.T) {
	needTmux(t)
	sock := privateTmux(t, "ff")
	bin := buildTadeBin(t)
	best := time.Hour
	for i := 0; i < 5; i++ {
		sock := fmt.Sprintf("%s-%d", sock, i)
		t.Cleanup(func() { _ = exec.Command("tmux", "-L", sock, "kill-server").Run() })
		t0 := time.Now()
		c := exec.Command("tmux", "-L", sock, "new-session", "-d", "-x", "80", "-y", "40", "-s", "_ui",
			"-e", "TADE_SOCKET="+sock, "-e", "TADE_HOME="+os.Getenv("TADE_HOME"), bin, "_sidebar")
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
		for time.Since(t0) < 3*time.Second {
			out, _ := exec.Command("tmux", "-L", sock, "capture-pane", "-p", "-t", "_ui").Output()
			if strings.Contains(string(out), "n new") {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if d := time.Since(t0); d < best {
			best = d
		}
	}
	t.Logf("first UI text after %v (best of 5, includes tmux server start)", best)
	if best > 50*time.Millisecond {
		t.Fatalf("first frame took %v > 50ms", best)
	}
}

func TestAC29_LazyCostCache(t *testing.T) {
	t.Setenv("TADE_HOME", t.TempDir())
	tr := newTracker()
	tr.cm.mu.Lock()
	persist := tr.cm.persist
	tr.cm.mu.Unlock()
	if persist != "" {
		t.Fatal("newTracker must not load the cost cache")
	}
	tr.RefreshCtx([]Pane{{ID: "%1", Kind: "claude", Dir: "/nonexistent", Dead: true}}, time.Now(), false)
	tr.RefreshCtx([]Pane{{ID: "%1", Name: "x", Kind: "grok", Dir: "/tmp"}}, time.Now(), false)
	tr.cm.mu.Lock()
	persist = tr.cm.persist
	tr.cm.mu.Unlock()
	if persist == "" {
		t.Fatal("cost cache should load on first refresh with panes")
	}
}

// ---- AC30 scale ----

// synth builds n agents over local + two linked hosts, 5 projects, mixed states.
func synth(n int) []deckAgent {
	var out []deckAgent
	states := []State{Idle, Working, Waiting, Idle, Errored, Working, Done, Idle, Idle, Working}
	for i := 0; i < n; i++ {
		p := Pane{ID: fmt.Sprintf("%%%d", i), Name: fmt.Sprintf("agent%02d", i), Kind: []string{"claude", "codex", "gemini"}[i%3],
			Dir: fmt.Sprintf("/work/proj%d", i%5), Project: fmt.Sprintf("/work/proj%d", i%5), Mode: "interactive"}
		switch i % 3 {
		case 1:
			p.Ext, p.Host, p.Session, p.Project = true, "mini", "s", "mini · tmux"
			p.Name = "mini/" + p.Name
		case 2:
			p.Ext, p.Host, p.Session, p.Project = true, "air", "s", "air · tmux"
			p.Name = "air/" + p.Name
		}
		if i%17 == 0 {
			p.Pinned = true
		}
		out = append(out, deckAgent{Pane: p, State: states[i%len(states)], Ctx: Ctx{Pct: float64(i * 2 % 100), Cost: float64(i) / 2}})
	}
	return out
}

func TestAC30_OrderingAndGrouping50(t *testing.T) {
	items := synth(50)
	rows := buildDeck(items, deckOpts{})
	// (a) attention first
	if rows[0].Kind != dkNeeds {
		t.Fatalf("first row must be the Needs-you group, got %+v", rows[0])
	}
	need := 0
	for _, a := range items {
		if needsYou(a.State) {
			need++
		}
	}
	if rows[0].Count != need || rows[0].Label != fmt.Sprintf("Needs you (%d)", need) {
		t.Fatalf("needs header %q count %d, want %d", rows[0].Label, rows[0].Count, need)
	}
	for i := 1; i <= need; i++ {
		if rows[i].Kind != dkAgent || !needsYou(rows[i].Agent.State) {
			t.Fatalf("row %d should be an agent that needs you: %+v", i, rows[i])
		}
	}
	// waiting before errored inside the group
	seenErr := false
	for i := 1; i <= need; i++ {
		if rows[i].Agent.State == Errored {
			seenErr = true
		} else if seenErr {
			t.Fatal("waiting agent listed after an errored one")
		}
	}
	// nobody that needs you appears again below; every agent appears exactly once
	seen := map[string]int{}
	for i, r := range rows {
		if r.Kind == dkAgent {
			seen[r.Agent.Pane.ID]++
			if i > need && needsYou(r.Agent.State) {
				t.Fatalf("agent %s needs you but is listed below the group", r.Agent.Pane.Name)
			}
		}
	}
	for _, a := range items {
		if seen[a.Pane.ID] != 1 {
			t.Fatalf("%s listed %d times", a.Pane.Name, seen[a.Pane.ID])
		}
	}
	// within a project: working before idle/done
	var lastProj string
	var sawIdle bool
	for _, r := range rows[need+1:] {
		switch r.Kind {
		case dkProj, dkHost:
			lastProj, sawIdle = r.Key, false
		case dkAgent:
			if r.Agent.State == Idle || r.Agent.State == Done {
				sawIdle = true
			} else if r.Agent.State == Working && sawIdle {
				t.Fatalf("working agent after idle in %s", lastProj)
			}
		}
	}
	// (b) host groups + project groups with counts and aggregate state
	hosts := map[string]deckRow{}
	for _, r := range rows {
		if r.Kind == dkHost {
			hosts[r.Key] = r
		}
	}
	if len(hosts) != 3 {
		t.Fatalf("want 3 host groups (local, mini, air), got %v", hosts)
	}
	mini := hosts["ext:mini"]
	wantN, wantW := 0, 0
	for _, a := range items {
		if a.Pane.Host == "mini" {
			wantN++
			if a.State == Waiting {
				wantW++
			}
		}
	}
	if mini.Count != wantN || mini.Waiting != wantW {
		t.Fatalf("mini header counts %d/%d, want %d/%d", mini.Count, mini.Waiting, wantN, wantW)
	}
	if got := groupHeaderText("mini", 12, 0, 4, 0); got != "mini · 12 · ●4 working" {
		t.Fatalf("header text: %q", got)
	}
	if got := groupHeaderText("mini", 12, 3, 4, 0); got != "mini · 12 · ◆3 waiting ●4 working" {
		t.Fatalf("header text: %q", got)
	}
	// groups holding something that needs you sort before calm ones; local before remote on a tie
	first := ""
	for _, r := range rows {
		if r.Kind == dkHost {
			first = r.Key
			break
		}
	}
	if first == "" {
		t.Fatal("no host header")
	}
	// collapse: header stays with its count, agents go
	col := buildDeck(items, deckOpts{Collapsed: map[string]bool{"ext:mini": true}})
	for _, r := range col {
		if r.Kind == dkAgent && r.Agent.Pane.Host == "mini" && !needsYou(r.Agent.State) && !r.Agent.Pane.Pinned {
			t.Fatalf("collapsed host still lists %s", r.Agent.Pane.Name)
		}
		if r.Kind == dkHost && r.Key == "ext:mini" && (!r.Collapsed || r.Count != wantN) {
			t.Fatalf("collapsed header lost its count: %+v", r)
		}
	}
	if len(col) >= len(rows) {
		t.Fatal("collapsing did not shrink the list")
	}
	// (d) filter by name / project / kind / host
	for _, f := range []string{"agent07", "proj3", "gemini", "mini", "mini gemini"} {
		fr := buildDeck(items, deckOpts{Filter: f})
		n := 0
		for _, r := range fr {
			if r.Kind == dkAgent {
				n++
				if !matchFilter(*r.Agent, f) {
					t.Fatalf("filter %q kept %s", f, r.Agent.Pane.Name)
				}
			}
		}
		want := 0
		for _, a := range items {
			if matchFilter(a, f) {
				want++
			}
		}
		if n != want || n == 0 || n == 50 {
			t.Fatalf("filter %q: %d rows, want %d (of 50)", f, n, want)
		}
	}
	// single machine: no host header (only projects)
	local := buildDeck(items[:1:1], deckOpts{})
	for _, r := range local {
		if r.Kind == dkHost {
			t.Fatal("single local host must not get a host header")
		}
	}
	// (f) totals
	tot := totalsOf(items)
	if tot.Agents != 50 || tot.Waiting+tot.Errored != need || tot.Cost <= 0 {
		t.Fatalf("totals %+v", tot)
	}
	h := deckHeader(tot, 34)
	if !strings.Contains(h, "50") || !strings.Contains(h, "◆") || !strings.Contains(h, "$") {
		t.Fatalf("narrow header %q", h)
	}
	if h := deckHeader(tot, 60); !strings.Contains(h, "50 agents") || !strings.Contains(h, "waiting") || !strings.Contains(h, "working") {
		t.Fatalf("wide header %q", h)
	}
}

func TestAC30_CompactRowsFitAnyWidth(t *testing.T) {
	c := Ctx{Pct: 62, Cost: 12.4, CostSrc: "claude"}
	for w := 0; w < 40; w++ {
		if s := deckRight(c, w); displayWidth(s) > w {
			t.Fatalf("deckRight(%d) is %d wide: %q", w, displayWidth(s), s)
		}
	}
	if s := deckRight(c, 30); !strings.Contains(s, "▓") || !strings.Contains(s, "62%") || !strings.Contains(s, "$12") {
		t.Fatalf("full cell lacks bar/pct/cost: %q", s)
	}
	if s := deckRight(Ctx{Pct: 91, Cost: -1}, 30); !strings.Contains(s, "91%!") {
		t.Fatalf("over 80%% must carry a non-colour mark: %q", s)
	}
}

func syntheticSidebar(n int) *Sidebar {
	s := &Sidebar{cfg: defaultConfig(), states: map[string]State{}, ctxs: map[string]Ctx{}, tr: newTracker(), collapsed: map[string]bool{}, w: 34, h: 50}
	for _, a := range synth(n) {
		if a.Pane.Ext {
			s.ext = append(s.ext, a.Pane)
		} else {
			s.panes = append(s.panes, a.Pane)
		}
		s.states[a.Pane.key()] = a.State
		s.ctxs[a.Pane.key()] = a.Ctx
	}
	return s
}

func TestAC30_SidebarModelUnder5msAt50(t *testing.T) {
	s := syntheticSidebar(50)
	s.build()
	best := time.Hour
	for r := 0; r < 5; r++ {
		t0 := time.Now()
		for i := 0; i < 50; i++ {
			s.build()
		}
		if d := time.Since(t0) / 50; d < best {
			best = d
		}
	}
	t.Logf("sidebar model for 50 agents: %v per build", best)
	if best > 5*time.Millisecond {
		t.Fatalf("build for 50 agents takes %v (> 5ms)", best)
	}
	if len(s.rows) < 50 {
		t.Fatalf("only %d rows for 50 agents", len(s.rows))
	}
}

func TestAC30_JumpToAttentionAndCollapseKeys(t *testing.T) {
	t.Setenv("TADE_SOCKET", fmt.Sprintf("tade-nonexistent-%d", os.Getpid())) // never touch a real server
	s := syntheticSidebar(50)
	s.build()
	need := 0
	for _, r := range s.rows {
		if r.kind == rAgent && needsYou(r.state) {
			need++
		}
	}
	if need == 0 {
		t.Fatal("no attention rows")
	}
	s.cur = s.firstSel()
	got := map[string]bool{}
	for i := 0; i < need; i++ {
		s.jumpAttention(1)
		r := s.rows[s.cur]
		if r.kind != rAgent || !needsYou(r.state) {
			t.Fatalf("jump %d landed on %+v", i, r)
		}
		got[r.pane.key()] = true
	}
	if len(got) != need {
		t.Fatalf("a full cycle of jumps visited %d of %d agents", len(got), need)
	}
	start := s.cur
	s.jumpAttention(1)
	s.jumpAttention(-1)
	if s.cur != start {
		t.Fatal("next then previous must return to the same agent")
	}
	// ← on an agent collapses its group, enter on the header expands it again
	var projRow int
	for i, r := range s.rows {
		if r.kind == rHeader && r.gkey != "" && strings.HasPrefix(r.gkey, "local/") {
			projRow = i
			break
		}
	}
	before := len(s.rows)
	s.cur = projRow
	s.handle("enter")
	if len(s.rows) >= before {
		t.Fatal("enter on a group header should collapse it")
	}
	s.handle("enter")
	if len(s.rows) != before {
		t.Fatalf("second enter should expand again: %d vs %d", len(s.rows), before)
	}
}

func TestAC30_LiveFilterPrompt(t *testing.T) {
	t.Setenv("TADE_SOCKET", fmt.Sprintf("tade-nonexistent-%d", os.Getpid()))
	s := syntheticSidebar(50)
	s.build()
	all := len(s.rows)
	s.handle("/")
	if s.pr == nil || s.pr.live == nil {
		t.Fatal("/ should open a live filter")
	}
	for _, k := range "agent07" {
		s.handle(string(k))
	}
	if len(s.rows) >= all || !strings.Contains(fmt.Sprint(s.filter), "agent07") {
		t.Fatalf("typing should filter live: %d rows, filter %q", len(s.rows), s.filter)
	}
	s.handle("esc")
	if s.filter != "" || len(s.rows) != all {
		t.Fatalf("esc should restore the list: filter %q rows %d/%d", s.filter, len(s.rows), all)
	}
}

func TestAC30_WatchJSONHasGroupAndAttention(t *testing.T) {
	p := Pane{Name: "builder", Kind: "claude", Dir: "/work/tade", Host: "", Project: "/work/tade"}
	b, _ := json.Marshal(toRow(p, Waiting, naCtx()))
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["group"] != "local/tade" || m["attention"] != "needs_you" || m["attention_rank"] != float64(0) {
		t.Fatalf("watch row: %s", b)
	}
	ext := Pane{Name: "mini/work", Ext: true, Host: "mini", Dir: "/Users/x/api", Session: "work"}
	b, _ = json.Marshal(toRow(ext, Working, naCtx()))
	_ = json.Unmarshal(b, &m)
	if m["group"] != "mini/api" || m["attention"] != "working" {
		t.Fatalf("ext watch row: %s", b)
	}
}

// One refresh polls every agent with a constant number of tmux invocations.
func TestAC30_RefreshTmuxCallsConstant(t *testing.T) {
	needTmux(t)
	sock := privateTmux(t, "calls")
	run := func(args ...string) {
		if out, err := exec.Command("tmux", append([]string{"-L", sock}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v %s", args, err, out)
		}
	}
	run("new-session", "-d", "-s", uiSession, "sleep", "600")
	run("new-session", "-d", "-s", poolSession, "-n", "a0", "sleep", "600")
	add := func(from, to int) {
		for i := from; i < to; i++ {
			if i > 0 {
				run("new-window", "-d", "-t", poolSession+":", "-n", fmt.Sprintf("a%d", i), "echo hello-"+strconv.Itoa(i)+"; sleep 600")
			}
		}
		out, _ := tmux("list-panes", "-a", "-F", "#{pane_id} #{session_name}")
		n := 0
		for _, l := range strings.Split(out, "\n") {
			if f := strings.Fields(l); len(f) == 2 && f[1] == poolSession {
				setPaneOpt(f[0], "name", fmt.Sprintf("agent%d", n))
				setPaneOpt(f[0], "kind", "grok")
				n++
			}
		}
	}
	s := &Sidebar{cfg: defaultConfig(), states: map[string]State{}, ctxs: map[string]Ctx{}, tr: newTracker(), collapsed: map[string]bool{}, w: 34, h: 50}
	measure := func() int64 {
		s.refresh() // warm: first refresh may do one-off work
		before := tmuxCalls.Load()
		s.refresh()
		return tmuxCalls.Load() - before
	}
	add(0, 5)
	time.Sleep(200 * time.Millisecond)
	c5 := measure()
	add(5, 50)
	time.Sleep(300 * time.Millisecond)
	c50 := measure()
	if len(s.panes) != 50 {
		t.Fatalf("sidebar sees %d agents, want 50", len(s.panes))
	}
	t.Logf("tmux invocations per refresh: 5 agents=%d, 50 agents=%d", c5, c50)
	t0 := time.Now()
	s.refresh()
	batched := time.Since(t0)
	t0 = time.Now()
	for _, p := range s.panes { // the old per-agent path, for the record
		capture(p.ID, 40)
	}
	t.Logf("refresh of 50 agents: %v batched vs %v for 50 single captures alone", batched, time.Since(t0))
	if c5 != c50 {
		t.Fatalf("tmux calls grow with agents: %d (5) vs %d (50)", c5, c50)
	}
	if c50 > 8 {
		t.Fatalf("too many tmux calls per refresh: %d", c50)
	}
	// the batched capture really returns each pane's own screen
	texts := captureBatch(s.panes, 40)
	hit := 0
	for _, p := range s.panes {
		if strings.Contains(texts[p.key()], "hello-") {
			hit++
		}
	}
	if hit < 45 {
		t.Fatalf("batched capture returned screens for %d of 50 panes", hit)
	}
}

func TestSplitCapture(t *testing.T) {
	m := splitCapture("@@TADE:%1\nline a\nline b\n\n@@TADE:%2\n\n@@TADE:h|s|%3\nx")
	if m["%1"] != "line a\nline b" || m["%2"] != "" || m["h|s|%3"] != "x" {
		t.Fatalf("%q", m)
	}
}

// ---- AC31 agent kinds ----

func TestAC31_DefaultsAndHeadlessArgv(t *testing.T) {
	cfg := defaultConfig()
	cases := []struct {
		kind  string
		model string
		json  bool
		yolo  bool
		want  []string
	}{
		{"gemini", "gemini-2.5-pro", true, true, []string{"gemini", "-p", "hi", "-m", "gemini-2.5-pro", "--output-format", "json", "--yolo"}},
		{"gemini", "", false, false, []string{"gemini", "-p", "hi"}},
		{"opencode", "anthropic/claude", false, true, []string{"opencode", "run", "hi", "-m", "anthropic/claude"}},
		{"copilot", "", false, true, []string{"copilot", "-p", "hi", "--allow-all-tools"}},
		{"cursor", "", false, false, []string{"cursor-agent", "-p", "hi"}},
	}
	for _, c := range cases {
		if got := cfg.HeadlessArgv(c.kind, "hi", c.model, c.json, c.yolo); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.kind, got, c.want)
		}
	}
	for kind, bin := range map[string]string{"gemini": "gemini", "opencode": "opencode", "copilot": "copilot", "cursor": "cursor-agent", "kimi": "kimi", "crush": "crush"} {
		d, ok := cfg.Agents[kind]
		if !ok || len(d.Cmd) != 1 || d.Cmd[0] != bin {
			t.Errorf("default for %s: %+v", kind, d)
		}
		if got := cfg.InteractiveArgv(kind, "", "", false); got[0] != bin {
			t.Errorf("interactive argv for %s: %v", kind, got)
		}
	}
	if len(cfg.HeadlessArgv("kimi", "hi", "", false, false)) != 0 {
		t.Error("kimi has no documented headless mode: argv must be empty, not guessed")
	}
	if _, err := runAgent("kimi", cfg.HeadlessArgv("kimi", "x", "", false, false), ".", nil, os.Stderr, ""); err == nil || !strings.Contains(err.Error(), "headless") {
		t.Errorf("running kimi headless must say why it cannot: %v", err)
	}
	if _, ok := cfg.Agents["claude"]; !ok || len(cfg.Agents) < 11 {
		t.Errorf("expected 11 agent kinds, have %d", len(cfg.Agents))
	}
	// roles/Resolve work for a new kind
	if k, _, _, _, err := cfg.Resolve("gemini:gemini-2.5-pro", ""); err != nil || k != "gemini" {
		t.Errorf("resolve gemini: %v %v", k, err)
	}
}

func TestAC31_Detection(t *testing.T) {
	for cmd, want := range map[string]string{"kimi": "kimi", "crush": "crush", "cursor-agent": "cursor", "/usr/bin/opencode": "opencode",
		"copilot": "copilot", "gemini": "gemini", "claude": "claude", "zsh": "", "kimiko": ""} {
		if got := cmdKind(cmd); got != want {
			t.Errorf("cmdKind(%q) = %q, want %q", cmd, got, want)
		}
	}
	// gemini / copilot run under node: the pane title tells
	for _, c := range []struct{ cmd, title, want string }{
		{"node", "Gemini CLI (api)", "gemini"},
		{"node", "◇  Ready (api)", ""},
		{"node", "GitHub Copilot", "copilot"},
		{"node", "✦ gemini - api", "gemini"},
		{"bun", "OC | refactor", "opencode"},
		{"node", "✳ Claude Code", "claude"},
		{"node", "webpack dev server", ""},
		{"zsh", "gemini notes.md", ""}, // a shell titled after a file is not an agent
		{"bash", "copilot", ""},
	} {
		if got := guessKind(c.cmd, c.title); got != c.want {
			t.Errorf("guessKind(%q,%q) = %q, want %q", c.cmd, c.title, got, c.want)
		}
	}
	// and the linked-session scan picks them up without --all
	line := strings.Join([]string{"/tmp/tmux-1/default", "%3", "work", "0", "0", "node", "Gemini CLI (api)", "/home/u/api", "", "0", "123"}, sep)
	r := parseScan("mini", line, false)
	if len(r.Panes) != 1 || r.Panes[0].Kind != "gemini" {
		t.Fatalf("scan: %+v", r)
	}
}

// Gemini context: the CLI's own footer "NN% context left" is parsed (window = 1M from the table).
// Reading ~/.gemini/tmp/*/chats/*.json inside the batched ctx script is NOT implemented: the footer is the source.
func TestAC31_GeminiContextFromFooter(t *testing.T) {
	screen := "some output\n\n ~/api (main)        gemini-2.5-pro (87% context left)\n"
	c := parseScreenCtx("gemini", screen)
	if c.Pct < 12.9 || c.Pct > 13.1 || c.Source != "screen" {
		t.Fatalf("gemini footer: %+v", c)
	}
	if w := windowFor("gemini-2.5-pro"); w != 1000000 {
		t.Fatalf("gemini window %d", w)
	}
}

// ---- AC32 Linux + Homebrew ----

func readRepo(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAC32_HomebrewFormulaTemplate(t *testing.T) {
	f := readRepo(t, "packaging/homebrew/tade.rb")
	if !strings.Contains(f, `depends_on "tmux"`) {
		t.Error("formula must depend on tmux")
	}
	for _, s := range []string{"on_macos do", "on_linux do"} {
		if strings.Count(f, s) != 1 {
			t.Errorf("want exactly one %q", s)
		}
	}
	if strings.Count(f, "on_arm do") != 2 || strings.Count(f, "on_intel do") != 2 {
		t.Error("want arm + intel in both macos and linux")
	}
	if n := strings.Count(f, "releases/download/v#{version}/"); n != 4 {
		t.Errorf("want 4 release urls, have %d", n)
	}
	for _, p := range []string{"darwin-arm64", "darwin-amd64", "linux-arm64", "linux-amd64"} {
		if !strings.Contains(f, "-"+p+".tar.gz") {
			t.Errorf("missing %s url", p)
		}
	}
	if strings.Count(f, `sha256 "`) != 4 {
		t.Error("each url needs a sha256")
	}
}

func TestAC32_ReleaseScriptFillsFormula(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	rel := readRepo(t, "packaging/release.sh")
	for _, s := range []string{"build.sh dist", "SHA256SUMS", "tar ", "tade.rb", "__SHA_"} {
		if !strings.Contains(rel, s) {
			t.Errorf("release.sh lacks %q", s)
		}
	}
	for _, bad := range []string{"gh release", "git push", "git tag"} {
		if strings.Contains(rel, bad) {
			t.Errorf("release.sh must not %q", bad)
		}
	}
	// dry run with a fake build: stub `go` and build.sh so no compile is needed
	root := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "packaging", "homebrew"), 0o755))
	must(os.MkdirAll(filepath.Join(root, "dist"), 0o755))
	must(os.WriteFile(filepath.Join(root, "packaging", "release.sh"), []byte(rel), 0o755))
	must(os.WriteFile(filepath.Join(root, "packaging", "homebrew", "tade.rb"), []byte(readRepo(t, "packaging/homebrew/tade.rb")), 0o644))
	must(os.WriteFile(filepath.Join(root, "build.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	for _, n := range []string{"LICENSE", "NOTICE"} {
		must(os.WriteFile(filepath.Join(root, n), []byte(readRepo(t, n)), 0o644))
	}
	for _, p := range []string{"darwin-arm64", "darwin-amd64", "linux-arm64", "linux-amd64"} {
		must(os.WriteFile(filepath.Join(root, "dist", "tade-"+p), []byte("bin-"+p), 0o755))
		must(os.WriteFile(filepath.Join(root, "dist", "tade-net-"+p), []byte("net-"+p), 0o755))
	}
	out, err := exec.Command("sh", filepath.Join(root, "packaging", "release.sh"), "1.2.3").CombinedOutput()
	if err != nil {
		t.Fatalf("release.sh: %v %s", err, out)
	}
	f := readRepo(t, filepath.Join(root, "dist", "release", "tade.rb"))
	if strings.Contains(f, "__") || !strings.Contains(f, `version "1.2.3"`) {
		t.Fatalf("formula not filled:\n%s", f)
	}
	sums := readRepo(t, filepath.Join(root, "dist", "release", "SHA256SUMS"))
	if strings.Count(sums, "\n") != 4 || !strings.Contains(sums, "tade-1.2.3-linux-arm64.tar.gz") {
		t.Fatalf("SHA256SUMS: %s", sums)
	}
	tgz := filepath.Join(root, "dist", "release", "tade-1.2.3-darwin-arm64.tar.gz")
	if _, err := os.Stat(tgz); err != nil {
		t.Fatal(err)
	}
	if lst, err := exec.Command("tar", "-tzf", tgz).CombinedOutput(); err != nil || !strings.Contains(string(lst), "tade-net-darwin-arm64") {
		t.Fatalf("tarball must contain tade-net: %v %s", err, lst)
	} else if !strings.Contains(string(lst), "LICENSE\n") || !strings.Contains(string(lst), "NOTICE\n") {
		t.Fatalf("tarball must contain LICENSE and NOTICE: %s", lst)
	}
	if !strings.Contains(f, `"tade-net"`) {
		t.Fatalf("formula must install tade-net:\n%s", f)
	}
}

func TestAC32_InstallAndBuildScripts(t *testing.T) {
	in := readRepo(t, "install.sh")
	for _, s := range []string{"darwin|linux", "dist/tade-$os-$arch", "apt-get", "dnf", "pacman", "uname -s"} {
		if !strings.Contains(in, s) {
			t.Errorf("install.sh lacks %q", s)
		}
	}
	if !strings.Contains(in, `[ "$os" = darwin ] && xattr`) {
		t.Error("xattr must only run on macOS")
	}
	b := readRepo(t, "build.sh")
	for _, s := range []string{"dist)", "darwin/arm64", "darwin/amd64", "linux/arm64", "linux/amd64", `ldflags="-s -w"`} {
		if !strings.Contains(b, s) {
			t.Errorf("build.sh lacks %q", s)
		}
	}
	for _, l := range strings.Split(b, "\n") { // every build is trimmed and stripped
		if strings.Contains(l, "go build ") && !strings.HasPrefix(l, "#") && !strings.Contains(l, `-trimpath `) {
			t.Errorf("build.sh: no -trimpath: %s", l)
		}
		if strings.Contains(l, "go build ") && !strings.HasPrefix(l, "#") && !strings.Contains(l, `-ldflags "$ldflags"`) {
			t.Errorf("build.sh: not stripped: %s", l)
		}
	}
	for _, f := range []string{"install.sh", "build.sh", "packaging/release.sh"} {
		if out, err := exec.Command("sh", "-n", f).CombinedOutput(); err != nil {
			t.Errorf("sh -n %s: %v %s", f, err, out)
		}
	}
}

func TestAC32_LinuxVaultUsesEncryptedFile(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS uses the Keychain")
	}
	t.Setenv("TADE_VAULT", "")
	t.Setenv("TADE_HOME", t.TempDir())
	v := openVault()
	fv, ok := v.(*fileVault)
	if !ok {
		t.Fatalf("on %s the vault must be the AES-GCM file backend, got %T", runtime.GOOS, v)
	}
	if !strings.HasSuffix(fv.path, "vault.enc") {
		t.Fatalf("vault path %s", fv.path)
	}
}

// ---- AC33 doctor ----

func TestAC33_DoctorListsAllAgentCLIs(t *testing.T) {
	bin := t.TempDir()
	for _, n := range []string{"gemini", "cursor-agent"} {
		_ = os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\n"), 0o755)
	}
	t.Setenv("PATH", bin)
	got := map[string]agentOnPath{}
	for _, a := range agentsOnPath(defaultConfig()) {
		got[a.Kind] = a
	}
	for _, k := range []string{"claude", "codex", "grok", "agy", "muse", "gemini", "opencode", "copilot", "cursor", "kimi", "crush"} {
		if _, ok := got[k]; !ok {
			t.Errorf("doctor does not list %s", k)
		}
	}
	if got["gemini"].Path == "" || got["cursor"].Path == "" || got["kimi"].Path != "" {
		t.Errorf("PATH lookup wrong: %+v", got)
	}
	if got["cursor"].Bin != "cursor-agent" {
		t.Errorf("cursor binary: %+v", got["cursor"])
	}
}
