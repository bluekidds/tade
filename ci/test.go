package main

// The test runner behind `sh ci.sh test`. Most tests spend their time waiting for tmux, so the
// package's test binary is compiled once per variant and run in several processes at a time. Each
// process has its own TMPDIR and TMUX_TMPDIR, so the tmux servers of one are invisible to another.
//
// What has to hold, and is checked: every selected test reports pass, fail or skip (from the
// binary's own -test.v output), no process ends with an error, and nothing is run a second time.
//
// A test that can not share the machine (it measures time, or has to use a shared place) carries
// the line `//ci:serial <reason>` in its doc comment and runs alone, after all the others.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	timesFile   = "ci/test-times.txt" // "TestName seconds" per line; only orders and groups the tests
	unknownTime = 3.0                 // seconds assumed for a test that is not in timesFile
	aloneTime   = 3.0                 // a test this slow gets a process of its own
	groupTime   = 6.0                 // shorter tests share a process up to about this long
	procTimeout = "10m"               // go test's default, which the bare binary does not have
)

// testModes are what `go run ./ci test <mode>` runs.
//
// tadenet: only bridge.go, web.go (with the tag) and net_stub.go (without it) differ between the
// variants. Only code behind the tag can call bridge.go and web.go, and the tests that call into
// net_stub.go are !tadenet themselves (TestCITadenetSubsetIsEnough keeps both true). The tests that
// start a tade binary build it without tags in either variant. So on a pull request the variant adds
// only the tests in files that exist with the tag. Main and releases run all of it (tadenet-full).
var testModes = map[string]struct {
	tags   string
	others bool // also run the other packages of the module
	pick   func(dir string) (map[string]bool, error)
}{
	"full":         {others: true},
	"tadenet":      {tags: "tadenet", pick: taggedTests},
	"tadenet-full": {tags: "tadenet"},
	"docs":         {pick: docsTests},
	"mac":          {pick: macTests},
}

type outcome struct {
	status  string // PASS, FAIL, SKIP
	seconds float64
	reason  string // the last line logged, shown for a skip
}

var (
	reFrame = regexp.MustCompile(`(=== RUN|=== CONT|=== NAME|--- PASS:|--- FAIL:|--- SKIP:) +(\S+)(?: \(([0-9.]+)s\))?`)
	reLog   = regexp.MustCompile(`^\s+[\w.-]+\.go:\d+: (.*)`)
)

// parseResults reads the output of a test binary run with -test.v=test2json, which puts a ^V in
// front of its own lines, so that text a test prints can not pass for a result.
func parseResults(out string) map[string]outcome {
	res := map[string]outcome{}
	logged := map[string]string{}
	cur := ""
	for _, l := range strings.Split(out, "\n") {
		if i := strings.LastIndexByte(l, 0x16); i >= 0 {
			m := reFrame.FindStringSubmatch(l[i:])
			if m == nil {
				continue
			}
			cur = m[2]
			if s, ok := strings.CutPrefix(m[1], "--- "); ok {
				sec, _ := strconv.ParseFloat(m[3], 64)
				res[cur] = outcome{strings.TrimSuffix(s, ":"), sec, logged[cur]}
			}
		} else if m := reLog.FindStringSubmatch(l); m != nil {
			logged[cur] = m[1]
		}
	}
	return res
}

// judge compares what was asked for with what one process reported.
func judge(names []string, out string, runErr error) (res map[string]outcome, problems []string) {
	res = parseResults(out)
	for _, n := range names {
		if _, ok := res[n]; !ok {
			problems = append(problems, n+": listed, but it neither passed, failed nor skipped")
		}
	}
	for n, r := range res {
		if top, _, sub := strings.Cut(n, "/"); !slices.Contains(names, top) {
			problems = append(problems, n+": ran, but was not asked for")
		} else if r.status == "FAIL" && !sub {
			problems = append(problems, n+": failed")
		}
	}
	if runErr != nil {
		problems = append(problems, "the test process failed: "+runErr.Error())
	}
	slices.Sort(problems)
	return res, problems
}

func readTimes(path string) map[string]float64 {
	times := map[string]float64{}
	b, _ := os.ReadFile(path)
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			if s, err := strconv.ParseFloat(f[1], 64); err == nil {
				times[f[0]] = s
			}
		}
	}
	return times
}

// pack groups the tests into one unit per process, slowest first. Every name is in exactly one.
func pack(names []string, times map[string]float64) [][]string {
	est := func(n string) float64 {
		if s, ok := times[n]; ok {
			return s
		}
		return unknownTime
	}
	sorted := slices.Clone(names)
	slices.SortStableFunc(sorted, func(a, b string) int {
		switch x, y := est(a), est(b); {
		case x > y:
			return -1
		case x < y:
			return 1
		}
		return strings.Compare(a, b)
	})
	var units [][]string
	var group []string
	sum := 0.0
	for _, n := range sorted {
		if est(n) >= aloneTime {
			units = append(units, []string{n})
			continue
		}
		group, sum = append(group, n), sum+est(n)
		if sum >= groupTime || len(group) >= 40 {
			units, group, sum = append(units, group), nil, 0
		}
	}
	if len(group) > 0 {
		units = append(units, group)
	}
	return units
}

// runner runs units of one compiled test binary.
type runner struct {
	dir, bin, work string
	env            []string
	out            io.Writer

	mu     sync.Mutex
	n      int
	procs  map[*exec.Cmd]string // running ones, with their directory
	res    map[string]outcome
	failed []string
}

func (r *runner) run(names []string) {
	r.mu.Lock()
	r.n++
	d := filepath.Join(r.work, strconv.Itoa(r.n))
	r.mu.Unlock()
	tmp, sock := filepath.Join(d, "t"), filepath.Join(d, "s")
	err := errors.Join(os.MkdirAll(tmp, 0o700), os.MkdirAll(sock, 0o700))
	var out []byte
	if err == nil {
		var f *os.File
		if f, err = os.Create(filepath.Join(d, "out")); err == nil {
			cmd := exec.Command(r.bin, "-test.v=test2json", "-test.timeout="+procTimeout,
				"-test.run=^("+strings.Join(names, "|")+")$")
			cmd.Dir = r.dir
			cmd.Env = append(slices.Clone(r.env), "TMPDIR="+tmp, "TMUX_TMPDIR="+sock, "TADE_TEST_TMP="+tmp)
			cmd.Stdout, cmd.Stderr = f, f // a file, so that a left-over child can not hold up Wait
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			r.mu.Lock()
			if err = cmd.Start(); err == nil {
				r.procs[cmd] = d
			}
			r.mu.Unlock()
			if err == nil {
				err = cmd.Wait()
				r.mu.Lock()
				delete(r.procs, cmd)
				r.mu.Unlock()
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what it started and left behind
			}
			f.Close()
			out, _ = os.ReadFile(f.Name())
		}
	}
	res, problems := judge(names, string(out), err)
	sweep(d)

	r.mu.Lock()
	defer r.mu.Unlock()
	for n, v := range res {
		r.res[n] = v
	}
	label := names[0]
	if len(names) > 1 {
		label += fmt.Sprintf(" and %d more", len(names)-1)
	}
	if len(problems) == 0 {
		return
	}
	r.failed = append(r.failed, problems...)
	fmt.Fprintf(r.out, "---- FAILED: %s; full output of its process:\n%s\n---- end of %s\n",
		label, strings.ReplaceAll(string(out), "\x16", ""), label)
}

// sweep ends the tmux servers whose sockets are under d, and only those, then removes d.
func sweep(d string) {
	_ = filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type()&fs.ModeSocket != 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = exec.CommandContext(ctx, "tmux", "-S", p, "kill-server").Run()
		}
		return nil
	})
	_ = os.RemoveAll(d)
}

func (r *runner) abort() {
	r.mu.Lock() // not unlocked: nothing new may start
	for cmd, d := range r.procs {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		sweep(d)
	}
	_ = os.RemoveAll(r.work)
}

func goOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	var out, errb bytes.Buffer
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("go %s: %v: %s%s", strings.Join(args, " "), err, errb.String(), out.String())
	}
	return out.String(), nil
}

// workers is how many test processes run at once: twice the CPUs, because tests mostly wait.
// TADE_TEST_PROCS overrides it.
func workers() int {
	if n, err := strconv.Atoi(os.Getenv("TADE_TEST_PROCS")); err == nil && n > 0 {
		return n
	}
	return 2 * runtime.NumCPU()
}

// runTests tests the package in dir and returns an error unless every selected test passed or skipped.
func runTests(dir, mode string, out io.Writer) error {
	m, ok := testModes[mode]
	if !ok {
		return fmt.Errorf("unknown test mode %q", mode)
	}
	start := time.Now()
	if _, err := exec.LookPath("tmux"); err != nil {
		return errors.New("tmux is required for the tests") // without it most tests skip and the run passes
	}
	var failed []string
	// The other packages need no tmux, so they run beside the rest; their output is printed after it.
	var otherOut bytes.Buffer
	otherDone := make(chan error, 1)
	var pkgs []string
	if m.others {
		list, err := goOutput(dir, "list", "-tags", m.tags, "-f", "{{.ImportPath}}", "./...")
		if err != nil {
			return err
		}
		self, err := goOutput(dir, "list", "-tags", m.tags, "-f", "{{.ImportPath}}", ".")
		if err != nil {
			return err
		}
		pkgs = slices.DeleteFunc(strings.Fields(list), func(p string) bool { return p == strings.TrimSpace(self) })
		cmd := exec.Command("go", append([]string{"test", "-count=1", "-tags", m.tags}, pkgs...)...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &otherOut, &otherOut
		go func() { otherDone <- cmd.Run() }()
	}

	work, err := os.MkdirTemp("/tmp", "tt") // short: tmux socket paths are limited to about 100 bytes
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	bin := filepath.Join(work, "pkg.test")
	if _, err := goOutput(dir, "test", "-c", "-tags", m.tags, "-o", bin, "."); err != nil {
		return err
	}
	list := exec.Command(bin, "-test.list", ".")
	list.Dir = abs
	b, err := list.Output()
	if err != nil {
		return fmt.Errorf("listing the tests: %v", err)
	}
	var names []string
	for _, n := range strings.Fields(string(b)) {
		if !strings.HasPrefix(n, "Benchmark") { // go test does not run them either
			names = append(names, n)
		}
	}
	if m.pick != nil {
		want, err := m.pick(dir)
		if err != nil {
			return err
		}
		names = slices.DeleteFunc(names, func(n string) bool { return !want[n] })
		for n := range want {
			if !slices.Contains(names, n) {
				failed = append(failed, n+": in the source, but the test binary does not list it")
			}
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("no tests selected for %q", mode)
	}
	serialReason, err := serialTests(dir)
	if err != nil {
		return err
	}
	var parallel, serial []string
	for _, n := range names {
		if serialReason[n] != "" {
			serial = append(serial, n)
		} else {
			parallel = append(parallel, n)
		}
	}

	root, err := goOutput(dir, "env", "GOROOT")
	if err != nil {
		return err
	}
	env := slices.DeleteFunc(os.Environ(), func(e string) bool {
		return strings.HasPrefix(e, "TMUX=") || strings.HasPrefix(e, "TMUX_PANE=")
	})
	env = append(env, "PATH="+filepath.Join(strings.TrimSpace(root), "bin")+":"+os.Getenv("PATH")) // as go test does
	r := &runner{dir: abs, bin: bin, work: work, env: env, out: out, procs: map[*exec.Cmd]string{}, res: map[string]outcome{}}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	defer func() { signal.Stop(sig); close(done) }()
	go func() {
		select {
		case <-sig:
			r.abort()
			os.Exit(130)
		case <-done:
		}
	}()

	units := pack(parallel, readTimes(filepath.Join(dir, timesFile)))
	n := workers()
	fmt.Fprintf(out, "%d tests: %d in %d processes, %d at a time, then %d alone\n",
		len(names), len(parallel), len(units), n, len(serial))
	queue := make(chan []string)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range queue {
				r.run(u)
			}
		}()
	}
	for _, u := range units {
		queue <- u
	}
	close(queue)
	wg.Wait()
	parallelDone := time.Since(start)
	for _, name := range serial {
		r.run([]string{name})
	}

	if m.others {
		err := <-otherDone
		_, _ = out.Write(otherOut.Bytes())
		if err != nil {
			failed = append(failed, "go test "+strings.Join(pkgs, " ")+": "+err.Error())
		}
	}
	failed = append(failed, r.failed...)
	count := map[string]int{}
	var skips []string
	for name, v := range r.res {
		if !strings.Contains(name, "/") {
			count[v.status]++
		}
		if v.status == "SKIP" {
			skips = append(skips, name+": "+v.reason)
		}
	}
	slices.Sort(skips)
	for _, s := range skips {
		fmt.Fprintln(out, "skipped", s)
	}
	for _, s := range failed {
		fmt.Fprintln(out, "FAIL", s)
	}
	fmt.Fprintf(out, "total %d, passed %d, failed %d, skipped %d; wall time %.0f s (%.0f s before the tests that run alone)\n",
		len(names), count["PASS"], count["FAIL"], count["SKIP"], time.Since(start).Seconds(), parallelDone.Seconds())
	if path := os.Getenv("TADE_TEST_WRITE_TIMES"); path != "" && len(failed) == 0 {
		var lines []string
		for name, v := range r.res {
			if !strings.Contains(name, "/") {
				lines = append(lines, fmt.Sprintf("%s %.2f", name, v.seconds))
			}
		}
		slices.Sort(lines)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("tests: %d problem(s)", len(failed))
	}
	return nil
}
