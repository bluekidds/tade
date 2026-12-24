package main

// F4 — fan-out: the same task in K parallel worktrees, then compare and pick one.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

type fanRun struct {
	N      int     `json:"run"`
	Agent  string  `json:"agent"`
	Model  string  `json:"model"`
	Branch string  `json:"branch"`
	Tree   string  `json:"worktree"`
	State  string  `json:"state"` // running | done | error
	Exit   int     `json:"exit"`
	Secs   float64 `json:"seconds"`
	Files  int     `json:"files"`
	Ins    int     `json:"insertions"`
	Del    int     `json:"deletions"`
	Stat   string  `json:"diffstat"`
	Note   string  `json:"note,omitempty"` // why the run's work is not on its branch
	kind   string
}

type fanMeta struct {
	ID      string   `json:"id"`
	Task    string   `json:"task"`
	Project string   `json:"project"`
	Base    string   `json:"base"`
	Runs    []fanRun `json:"runs"`
}

func fanDir(id string) string { return filepath.Join(homeDir(), "fanout", cleanName(id)) }

func (m *fanMeta) save() {
	_ = os.MkdirAll(fanDir(m.ID), 0o700)
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := filepath.Join(fanDir(m.ID), "fanout.json.tmp")
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(fanDir(m.ID), "fanout.json"))
	}
}

func loadFan(id string) (*fanMeta, error) {
	b, err := os.ReadFile(filepath.Join(fanDir(id), "fanout.json"))
	if err != nil {
		return nil, fmt.Errorf("no such fanout %q", id)
	}
	m := &fanMeta{}
	return m, json.Unmarshal(b, m)
}

func cmdFanout(cfg Config, f flags) int {
	task := strings.Join(f.pos, " ")
	if task == "" || f.get("agents") == "" {
		return die(fmt.Errorf("usage: tade fanout \"task\" --agents claude,codex,grok [--n K] [--dir d] [--bg]"))
	}
	specs := strings.Split(f.get("agents"), ",")
	n := len(specs)
	if v := f.get("n"); v != "" {
		k, err := strconv.Atoi(v)
		if err != nil || k < 1 || k > 16 {
			return die(fmt.Errorf("--n must be 1..16"))
		}
		n = k
	}
	id := f.get("id")
	if id == "" {
		id = fmt.Sprintf("%s-%03d", stamp(), time.Now().Nanosecond()/1e6)
	}
	dir := absDir(f.get("dir"))
	if f.on("bg") { // detach: same command in a new session, output to the fanout log
		_ = os.MkdirAll(fanDir(id), 0o700)
		lf, err := os.OpenFile(filepath.Join(fanDir(id), "fanout.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return die(err)
		}
		var kinds []string
		for i := 0; i < n; i++ {
			if kind, _, _, _, err := cfg.Resolve(specs[i%len(specs)], ""); err == nil {
				kinds = append(kinds, kind)
			}
		}
		warnSkips(cfg, "fanout", kinds...)
		c := exec.Command(selfPath(), "fanout", "--agents", f.get("agents"), "--n", strconv.Itoa(n), "--dir", dir, "--id", id, "--", task)
		c.Stdout, c.Stderr, c.SysProcAttr = lf, lf, &syscall.SysProcAttr{Setsid: true}
		if err := c.Start(); err != nil {
			return die(err)
		}
		_ = c.Process.Release()
		for i := 0; i < 50; i++ { // wait until the worktrees exist so `compare` works right away
			if _, err := loadFan(id); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		fmt.Println(id)
		return 0
	}
	project := gitRoot(dir)
	base, err := git(project, "rev-parse", "HEAD")
	if err != nil {
		return die(fmt.Errorf("fanout needs a git repo with at least one commit: %s", base))
	}
	m := &fanMeta{ID: id, Task: task, Project: project, Base: base}
	for i := 1; i <= n; i++ {
		spec := specs[(i-1)%len(specs)]
		kind, mdl, _, _, err := cfg.Resolve(spec, "")
		if err != nil {
			return die(err)
		}
		m.Runs = append(m.Runs, fanRun{N: i, Agent: kind, Model: mdl, State: "running", kind: kind})
	}
	var kinds []string
	for _, r := range m.Runs {
		kinds = append(kinds, r.kind)
	}
	warnSkips(cfg, "fanout", kinds...)
	for i := range m.Runs { // git worktree add takes a lock: sequential
		r := &m.Runs[i]
		name := fmt.Sprintf("fan-%s-%d", id, r.N)
		r.Branch = "tade/" + name
		if r.Tree, err = makeWorktree(project, name, r.Branch); err != nil {
			return die(err)
		}
	}
	m.save()
	fmt.Printf("fanout %s: %d runs\n", id, n)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range m.Runs {
		wg.Add(1)
		go func(r fanRun) {
			defer wg.Done()
			start := time.Now()
			code, err := runAgent(r.kind, cfg.HeadlessArgv(r.kind, task, r.Model, false, true), r.Tree, nil, io.Discard,
				filepath.Join(fanDir(id), fmt.Sprintf("run-%d.log", r.N)))
			if err != nil {
				code = 127
			}
			cerr := commitRun(r.Tree, fmt.Sprintf("tade fanout %s run %d (%s): %s", id, r.N, r.Agent, firstLine(task)))
			mu.Lock()
			defer mu.Unlock()
			cur := &m.Runs[r.N-1]
			cur.Exit, cur.Secs, cur.State = code, time.Since(start).Seconds(), "done"
			if code != 0 {
				cur.State = "error"
			}
			if cerr != nil {
				cur.State, cur.Note = "error", "snapshot commit failed, work kept in "+r.Tree+": "+cerr.Error()
				fmt.Printf("run %d: %s\n", r.N, cur.Note)
			}
			m.save()
		}(m.Runs[i])
	}
	wg.Wait()
	printCompare(m, false)
	fmt.Printf("\nnext: tade compare %s · tade pick %s <run>\n", id, id)
	return 0
}

func firstLine(s string) string {
	return cutUTF8(strings.SplitN(strings.TrimSpace(s), "\n", 2)[0], 60)
}

// cutUTF8 cuts s to at most n bytes without splitting a character.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// commitRun snapshots whatever the agent left in its worktree onto the run's branch (local only).
func commitRun(tree, msg string) error {
	if out, err := git(tree, "add", "-A"); err != nil {
		return fmt.Errorf("git add: %s", out)
	}
	if _, err := git(tree, "diff", "--cached", "--quiet"); err == nil {
		return nil
	}
	if out, err := git(tree, append(gitIdent(tree), "commit", "-q", "-m", msg)...); err != nil {
		return fmt.Errorf("git commit: %v: %s", err, out)
	}
	return nil
}

var shortstatRe = lazyRe(`(\d+) files? changed(?:, (\d+) insertions?\(\+\))?(?:, (\d+) deletions?\(-\))?`)

// fill computes each run's diffstat against the base commit.
func (m *fanMeta) fill() {
	for i := range m.Runs {
		r := &m.Runs[i]
		r.Stat, _ = git(m.Project, "diff", "--stat", "--no-color", m.Base, r.Branch)
		ss, _ := git(m.Project, "diff", "--shortstat", m.Base, r.Branch)
		if mm := shortstatRe().FindStringSubmatch(ss); mm != nil {
			r.Files, _ = strconv.Atoi(mm[1])
			r.Ins, _ = strconv.Atoi(mm[2])
			r.Del, _ = strconv.Atoi(mm[3])
		}
	}
}

func printCompare(m *fanMeta, withStat bool) {
	m.fill()
	fmt.Printf("fanout %s — %s\n", m.ID, firstLine(m.Task))
	fmt.Printf("%-4s %-7s %-8s %-8s %-5s %-7s %-6s %-6s %s\n", "RUN", "AGENT", "MODEL", "STATE", "EXIT", "TIME", "FILES", "+/-", "BRANCH")
	for _, r := range m.Runs {
		fmt.Printf("%-4d %-7s %-8s %-8s %-5d %-7s %-6d +%d/-%d  %s\n", r.N, r.Agent, r.Model, r.State, r.Exit,
			(time.Duration(r.Secs * float64(time.Second))).Round(100*time.Millisecond), r.Files, r.Ins, r.Del, r.Branch)
	}
	for _, r := range m.Runs {
		fmt.Printf("\n── run %d (%s)\n%s\n", r.N, r.Agent, r.Stat)
		if r.Note != "" {
			fmt.Println(r.Note)
		}
	}
}

func cmdCompare(f flags) int {
	if len(f.pos) < 1 {
		return die(fmt.Errorf("usage: tade compare <id> [--json]"))
	}
	m, err := loadFan(f.pos[0])
	if err != nil {
		return die(err)
	}
	if f.on("json") {
		m.fill()
		b, _ := json.MarshalIndent(m, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	printCompare(m, true)
	return 0
}

func cmdPick(f flags) int {
	if len(f.pos) < 2 {
		return die(fmt.Errorf("usage: tade pick <id> <run>"))
	}
	m, err := loadFan(f.pos[0])
	if err != nil {
		return die(err)
	}
	n, err := strconv.Atoi(f.pos[1])
	if err != nil || n < 1 || n > len(m.Runs) {
		return die(fmt.Errorf("run must be 1..%d", len(m.Runs)))
	}
	r := m.Runs[n-1]
	if r.State == "running" {
		return die(fmt.Errorf("run %d is still running", n))
	}
	if _, err := git(m.Project, "rev-parse", "-q", "--verify", "MERGE_HEAD"); err == nil {
		return die(fmt.Errorf("a merge is already in progress in %s: finish it or run `git merge --abort` there, then pick again", m.Project))
	}
	args := append(gitIdent(m.Project), "merge", "--no-ff", "-m", fmt.Sprintf("tade pick %s run %d (%s)", m.ID, n, r.Agent), r.Branch)
	if out, err := git(m.Project, args...); err != nil {
		// abort only a merge this call started: MERGE_HEAD is the branch we just tried
		head, herr := git(m.Project, "rev-parse", "-q", "--verify", "MERGE_HEAD")
		if ours, oerr := git(m.Project, "rev-parse", r.Branch); herr == nil && oerr == nil && head == ours {
			_, _ = git(m.Project, "merge", "--abort")
		}
		return die(fmt.Errorf("merge failed (project must be clean): %s", out))
	}
	var kept []string
	for _, x := range m.Runs { // work stays on the branches; only clean checkouts go
		if x.State == "running" {
			kept = append(kept, fmt.Sprintf("kept %s (run %d is still running)", x.Tree, x.N))
		} else if err := removeWorktree(m.Project, x.Tree); err != nil {
			kept = append(kept, err.Error())
		}
	}
	br, _ := git(m.Project, "branch", "--show-current")
	fmt.Printf("merged %s into %s (not pushed); clean worktrees removed, branches kept\n", r.Branch, br)
	if r.Note != "" {
		fmt.Printf("warning: run %d %s\n", r.N, r.Note)
	}
	for _, k := range kept {
		fmt.Println(k)
	}
	return 0
}
