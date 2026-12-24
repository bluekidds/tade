package main

// AC-DISK: tade does not keep rewriting its usage record.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

const diskSid = "77777777-7777-7777-7777-777777777777"

// diskCount counts the writes and bytes of both cache files.
type diskCount struct{ big, small, bigBytes, smallBytes int }

func (d *diskCount) String() string {
	return fmt.Sprintf("big %d write(s) %d B, small %d write(s) %d B", d.big, d.bigBytes, d.small, d.smallBytes)
}

type diskEnv struct {
	t    *testing.T
	tr   string // the made-up transcript
	msgs int
	n    *diskCount
}

// newDiskEnv makes a private TADE_HOME and claude config dir. The cache already holds 200 old
// conversations, so the big file has a realistic weight.
func newDiskEnv(t *testing.T) *diskEnv {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TADE_HOME", t.TempDir())
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	dir := filepath.Join(cfg, "projects", "-made-up")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cc := newCostCache()
	now := time.Now().Unix()
	for i := 0; i < 200; i++ {
		sid := fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
		cc.Sess["local|"+sid] = &sessAcc{Seen: now, Files: []string{"main"}}
		cc.Files[fkey("local", sid, "main")] = &fileAcc{Off: 9, Size: 9, Sums: map[string]tokUsage{"claude-opus-5-5": {Out: i}}}
	}
	cc.save(ctxCachePath())
	e := &diskEnv{t: t, tr: filepath.Join(dir, diskSid+".jsonl"), n: &diskCount{}}
	old := onCacheWrite
	onCacheWrite = func(path string, n int) {
		if path == ctxCachePath() {
			e.n.big, e.n.bigBytes = e.n.big+1, e.n.bigBytes+n
		} else {
			e.n.small, e.n.smallBytes = e.n.small+1, e.n.smallBytes+n
		}
	}
	t.Cleanup(func() { onCacheWrite = old })
	return e
}

// claude starts a process that looks like `claude --resume <sid>` to the host script.
func (e *diskEnv) claude() Pane {
	c := exec.Command("/bin/sh")
	c.Args = []string{"claude", "-c", "read x", "--resume", diskSid}
	in, err := c.StdinPipe()
	if err != nil {
		e.t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { in.Close(); _ = c.Wait() })
	return Pane{ID: "%1", Kind: "claude", Dir: "/made/up", PID: c.Process.Pid, Sock: "s"}
}

// say appends one reply of 100 output tokens to the transcript.
func (e *diskEnv) say() {
	f, err := os.OpenFile(e.tr, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	e.msgs++
	fmt.Fprintf(f, `{"type":"assistant","timestamp":"%s","requestId":"req_%d","message":{"id":"msg_%d","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":100}}}`+"\n",
		time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), e.msgs, e.msgs)
}

func diskMgr() *ctxMgr {
	m := newCtxMgr()
	m.usePersistentCache(ctxCachePath())
	return m
}

// read is one poll with the cost scan.
func (e *diskEnv) read(m *ctxMgr, p Pane) {
	m.lastCost = map[string]time.Time{}
	m.fetch("", []Pane{p})
}

// due makes both files writable again, as if the intervals had passed.
func due(m *ctxMgr) { m.lastBig, m.lastSmall = time.Time{}, time.Time{} }

func (e *diskEnv) out(m *ctxMgr) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.cc.Files[fkey("local", diskSid, "main")]
	if a == nil {
		return 0
	}
	return a.Sums["claude-opus-5-5"].Out
}

func TestDiskNoChangeNoWrites(t *testing.T) {
	e := newDiskEnv(t)
	p := e.claude()
	e.say()
	m := diskMgr()
	e.read(m, p)
	due(m)
	m.save()
	if e.out(m) != 100 || e.n.big != 1 {
		t.Fatalf("setup: out=%d %v", e.out(m), e.n)
	}
	*e.n = diskCount{}
	for i := 0; i < 20; i++ {
		due(m)
		e.read(m, p)
	}
	m.flush()
	t.Logf("20 reads with no change: %v", e.n)
	if e.n.big != 0 || e.n.small != 0 {
		t.Fatalf("nothing changed: %v", e.n)
	}
	// only the stored time of reading ages: the small file alone is written, once
	for _, x := range m.cc.Panes {
		x.stored -= int64(agentsFresh/time.Second)/2 + 1
	}
	due(m)
	e.read(m, p)
	due(m)
	e.read(m, p)
	if e.n.big != 0 || e.n.small != 1 {
		t.Fatalf("old time of reading: %v", e.n)
	}
	// a day later the "last seen" time is stored although no sum changed
	m.cc.Sess["local|"+diskSid].stored -= 86400
	due(m)
	e.read(m, p)
	if e.n.big != 1 {
		t.Fatalf("last seen must be stored daily: %v", e.n)
	}
}

func TestDiskGrowthThrottled(t *testing.T) {
	e := newDiskEnv(t)
	p := e.claude()
	m := diskMgr()
	for i := 0; i < 10; i++ {
		e.say()
		e.read(m, p)
	}
	t.Logf("10 reads of a growing transcript: %v", e.n)
	if e.n.big != 0 || e.n.small > 1 {
		t.Fatalf("inside the intervals: %v", e.n)
	}
	m.lastBig = time.Now().Add(-bigEvery)
	m.save()
	m.save()
	if e.n.big != 1 {
		t.Fatalf("due: %v", e.n)
	}
}

func TestDiskChangingCost(t *testing.T) {
	e := newDiskEnv(t)
	p := e.claude()
	e.say()
	m := diskMgr()
	e.read(m, p)
	due(m)
	m.save()
	*e.n = diskCount{}
	due(m)
	var why []string
	for i := 0; i < 100; i++ {
		c := Ctx{Cost: 1 + float64(i)/100, CostSrc: "claude"}
		m.rememberCost(p, &c, &why, time.Now())
		m.save()
	}
	t.Logf("cost changing on 100 polls: %v", e.n)
	if e.n.big != 0 || e.n.small != 1 {
		t.Fatalf("%v", e.n)
	}
	m.flush()
	m.flush()
	if o := loadCostCache(ctxCachePath()).Off["local|"+diskSid]; e.n.small != 2 || o == nil || o.Cost != 1.99 {
		t.Fatalf("end of command: %v %+v", e.n, o)
	}
}

func TestDiskKillAndReload(t *testing.T) {
	e := newDiskEnv(t)
	p := e.claude()
	e.say()
	m := diskMgr()
	e.read(m, p)
	m.flush()
	e.say()
	e.say()
	e.read(m, p) // not written: the process is "killed" here
	if e.out(m) != 300 || e.out(diskMgr()) != 100 {
		t.Fatalf("memory %d, disk %d", e.out(m), e.out(diskMgr()))
	}
	e.say()
	m2 := diskMgr()
	e.read(m2, p)
	e.read(m2, p)
	if e.out(m2) != 400 {
		t.Fatalf("after reload: %d, want 400", e.out(m2))
	}
}

func TestDiskOldOneFile(t *testing.T) {
	e := newDiskEnv(t)
	now := time.Now().Unix()
	old := newCostCache()
	old.Sess["local|x"] = &sessAcc{Seen: now, Files: []string{"main"}}
	old.Files[fkey("local", "x", "main")] = &fileAcc{Off: 5, Size: 5}
	old.Panes["k"] = &paneEnt{At: now, Sid: "x"}
	old.Off["local|x"] = &offEnt{Cost: 3, At: now}
	b, _ := json.Marshal(old) // the old format: all parts in one file
	if err := os.WriteFile(ctxCachePath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(ctxPanesPath(ctxCachePath()))
	m := diskMgr()
	if m.cc.Panes["k"] == nil || m.cc.Off["local|x"] == nil {
		t.Fatalf("old file not read: %+v", m.cc)
	}
	m.cc.bigDirty = true
	m.flush()
	big, _ := os.ReadFile(ctxCachePath())
	var parts map[string]any
	if json.Unmarshal(big, &parts) != nil || parts["panes"] != nil || parts["official"] != nil {
		t.Fatalf("big file keeps the small part: %s", big)
	}
	cc := loadCostCache(ctxCachePath())
	if cc.Panes["k"] == nil || cc.Off["local|x"] == nil || cc.Files[fkey("local", "x", "main")] == nil {
		t.Fatalf("lost in the split: %+v", cc)
	}
	for _, f := range []string{ctxCachePath(), ctxPanesPath(ctxCachePath())} {
		if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, st, err)
		}
	}
	if e.n.big != 1 || e.n.small != 1 {
		t.Fatalf("%v", e.n)
	}
}

// The one-shot commands, run whole against a private tmux server.
func TestDiskOneShotCommands(t *testing.T) {
	needTmux(t)
	sock := fmt.Sprintf("tadedisk%d", os.Getpid())
	e := newDiskEnv(t)
	t.Setenv("TADE_SOCKET", sock)
	t.Setenv("TMUX", "")
	t.Setenv("TADE_TMUX_DIR", t.TempDir())
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", sock, "kill-server").Run() })
	tmux := func(a ...string) {
		if out, err := exec.Command("tmux", append([]string{"-L", sock}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v %s", a, err, out)
		}
	}
	tmux("-f", "/dev/null", "new-session", "-d", "-s", "a", "-c", t.TempDir(),
		"exec bash -c 'exec -a claude /bin/sh -c \"read x\" --resume "+diskSid+"'")
	tmux("set-option", "-p", "-t", "a", "@tade_name", "made-up")
	tmux("set-option", "-p", "-t", "a", "@tade_kind", "claude")
	tmux("set-option", "-p", "-t", "a", "@tade_dir", "/made/up")
	time.Sleep(200 * time.Millisecond)
	e.say()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = null
	defer func() { os.Stdout = stdout; null.Close() }()

	before, _ := os.ReadFile(ctxCachePath())
	cmdAgents(loadConfig(), true)
	after, _ := os.ReadFile(ctxCachePath())
	if e.n.big != 0 || string(before) != string(after) || e.n.small != 1 {
		t.Fatalf("tade agents: %v", e.n)
	}
	cmdCtx(loadConfig(), flags{})
	if e.n.big != 1 || e.out(diskMgr()) != 100 {
		t.Fatalf("tade ctx must save at its end: %v out=%d", e.n, e.out(diskMgr()))
	}
	*e.n = diskCount{}
	cmdCtx(loadConfig(), flags{})
	if e.n.big != 0 {
		t.Fatalf("tade ctx with nothing new: %v", e.n)
	}
}
