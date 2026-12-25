package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Regression (bench dccb160): cold start to first UI text was bimodal, ~40 ms or ~290 ms. tmux defers the
// pty resize caused by an attaching client by 250 ms, so a sidebar that was first drawn at the wrong size
// stayed blank/stale until that timer fired. The server is now created at the client's size and the
// sidebar registers for SIGWINCH before it measures the terminal.
//
//ci:serial 150 ms start-up time; beside the other tests the median is several times what it is alone
func TestStartupFirstUITextFast(t *testing.T) {
	needTmux(t)
	bin := buildTadeBin(t)
	var ds []time.Duration
	for i := 0; i < 7; i++ {
		home := t.TempDir()
		sock := fmt.Sprintf("st%d-%d", os.Getpid(), i)
		drv := sock + "-drv"
		t.Cleanup(func() {
			_ = exec.Command("tmux", "-L", sock, "kill-server").Run()
			_ = exec.Command("tmux", "-L", drv, "kill-server").Run()
		})
		t0 := time.Now()
		c := exec.Command("tmux", "-L", drv, "new-session", "-d", "-s", "drv", "-x", "200", "-y", "50",
			"env -u TMUX TADE_SOCKET="+sock+" TADE_HOME="+home+" "+bin+"; sleep 30")
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
		ok := false
		for time.Since(t0) < 3*time.Second {
			out, _ := exec.Command("tmux", "-L", sock, "capture-pane", "-p", "-t", "_ui").Output()
			if strings.Contains(string(out), "n new") {
				ok = true
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		if !ok {
			t.Fatalf("run %d: no UI text within 3s", i)
		}
		ds = append(ds, time.Since(t0))
	}
	sort.Slice(ds, func(a, b int) bool { return ds[a] < ds[b] })
	t.Logf("cold start to first UI text: %v", ds)
	if med := ds[len(ds)/2]; med > 150*time.Millisecond {
		t.Fatalf("median first UI text %v > 150ms (the 250ms tmux resize timer is back?)", med)
	}
}

// No fixed sleep of 100 ms or more may sit on the start-up path.
func TestStartupPathHasNoLongSleep(t *testing.T) {
	re := regexp.MustCompile(`time\.Sleep\(([^)]*)\)`)
	for file, funcs := range map[string][]string{
		"main.go":    {"func attach(", "func run("},
		"tmux.go":    {"func ensureServer(", "func startSize(", "func serverUp("},
		"sidebar.go": {"func runSidebar(", "func termSize("},
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, f := range funcs {
			i := strings.Index(src, f)
			if i < 0 {
				t.Fatalf("%s: %s not found", file, f)
			}
			body := src[i:]
			if j := strings.Index(body[1:], "\nfunc "); j >= 0 {
				body = body[:j+1]
			}
			for _, m := range re.FindAllStringSubmatch(body, -1) {
				arg := m[1]
				ms := 0
				switch {
				case strings.Contains(arg, "time.Second"), strings.Contains(arg, "time.Minute"), strings.Contains(arg, "time.Hour"):
					ms = 1000
				case strings.Contains(arg, "time.Millisecond"):
					ms, _ = strconv.Atoi(strings.TrimSpace(strings.Split(arg, "*")[0]))
				}
				if ms >= 100 {
					t.Errorf("%s %s: sleep %q on the start-up path", file, f, arg)
				}
			}
		}
	}
}

// `tade agents --json` with 20 plain-shell agents must stay fast (bench: 813 ms at 50 agents, caused by a
// tmux spawn per stale socket in the discovery script).
func TestAgentsJSONFastWith20Shells(t *testing.T) {
	needTmux(t)
	bin := buildTadeBin(t)
	home := t.TempDir()
	sock := fmt.Sprintf("ag%d", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", sock, "kill-server").Run() })
	if err := os.WriteFile(home+"/config.json", []byte(`{"agents":{"bash":{"cmd":["bash"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(cleanTmuxEnv(), "TADE_SOCKET="+sock, "TADE_HOME="+home)
	for i := 0; i < 20; i++ {
		c := exec.Command(bin, "new", "bash", "--name", fmt.Sprintf("b%d", i))
		c.Env, c.Dir = env, home
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("new: %v %s", err, out)
		}
	}
	var best time.Duration = time.Hour
	for i := 0; i < 3; i++ {
		c := exec.Command(bin, "agents", "--json")
		c.Env = env
		t0 := time.Now()
		out, err := c.Output()
		if d := time.Since(t0); d < best {
			best = d
		}
		if err != nil || strings.Count(string(out), `"name"`) < 20 {
			t.Fatalf("agents --json: %v, %d names", err, strings.Count(string(out), `"name"`))
		}
	}
	t.Logf("agents --json with 20 shells: %v", best)
	if best > 400*time.Millisecond {
		t.Fatalf("agents --json took %v > 400ms", best)
	}
}

// shortTmp is where directories with unix sockets go: their paths are limited to about 100 bytes,
// which the usual temporary directory of a Mac nearly fills. ci/test.go gives each process its own.
func shortTmp() string {
	if d := os.Getenv("TADE_TEST_TMP"); d != "" {
		return d
	}
	return "/tmp"
}

// Stale sockets (dead tmux servers) must be skipped by a connect(), never by spawning tmux.
func TestLiveSocketsSkipsStale(t *testing.T) {
	needTmux(t)
	dir, err := os.MkdirTemp(shortTmp(), "ls")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	// a stale socket: bind then close without unlinking
	stale := dir + "/stale"
	ln, err := netListenUnix(stale)
	if err != nil {
		t.Skip(err)
	}
	ln.Close()
	os.Remove(stale + ".live")
	live := dir + "/live"
	ln2, err := netListenUnix(live)
	if err != nil {
		t.Skip(err)
	}
	defer ln2.Close()
	got := liveSockets([]string{dir})
	if len(got) != 1 || got[0] != live {
		t.Fatalf("liveSockets = %v, want only %s", got, live)
	}
}

func netListenUnix(path string) (*net.UnixListener, error) {
	a, err := net.ResolveUnixAddr("unix", path)
	if err != nil {
		return nil, err
	}
	l, err := net.ListenUnix("unix", a)
	if err != nil {
		return nil, err
	}
	l.SetUnlinkOnClose(false)
	return l, nil
}

// discoverLocal must list the same panes as the shell script it replaces.
func TestDiscoverLocalMatchesScript(t *testing.T) {
	needTmux(t)
	dir, _ := os.MkdirTemp(shortTmp(), "dl")
	defer os.RemoveAll(dir)
	t.Setenv("TMUX_TMPDIR", dir)
	sock := fmt.Sprintf("dl%d", os.Getpid())
	if err := exec.Command("tmux", "-L", sock, "new-session", "-d", "-s", "one", "sleep 30").Run(); err != nil {
		t.Skip(err)
	}
	defer exec.Command("tmux", "-L", sock, "kill-server").Run()
	_ = exec.Command("tmux", "-L", sock, "new-session", "-d", "-s", "two", "sleep 30").Run()
	c := exec.Command("sh", "-c", discoverScript)
	c.Env = cleanTmuxEnv()
	want, _ := c.Output()
	got := discoverLocal()
	if strings.TrimRight(string(want), "\n") != got || strings.Count(got, "\n") < 1 {
		t.Fatalf("script:\n%s\nlocal:\n%s", want, got)
	}
}
