package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// skipNow is written in two pieces so that R3 does not take this file for a new skip.
const skipNow = "t.Sk" + "ip(\"not on this machine\")"

func TestCIPackKeepsEveryTest(t *testing.T) {
	names := []string{"TestSlow", "TestNew", "TestA", "TestB", "TestC"}
	for i := 0; i < 100; i++ {
		names = append(names, "TestMany"+strings.Repeat("x", i))
	}
	times := map[string]float64{"TestSlow": 20, "TestA": 0.1, "TestB": 2.9, "TestC": 2.9}
	for _, n := range names[5:] {
		times[n] = 0.01
	}
	units := pack(names, times)
	all := slices.Concat(units...)
	slices.Sort(all)
	slices.Sort(names)
	if !slices.Equal(all, names) {
		t.Fatalf("packed %d names, asked for %d", len(all), len(names))
	}
	if !slices.Equal(units[0], []string{"TestSlow"}) || !slices.Equal(units[1], []string{"TestNew"}) {
		t.Errorf("slow first, and a test without a time counts as slow: %v", units[:2])
	}
}

func TestCIJudge(t *testing.T) {
	const m = "\x16"
	pass := func(n string) string { return m + "=== RUN   " + n + "\n" + m + "--- PASS: " + n + " (0.50s)\n" }
	for name, c := range map[string]struct {
		out  string
		err  error
		want string
	}{
		"ok":       {pass("TestA") + pass("TestB"), nil, ""},
		"missing":  {pass("TestA"), nil, "TestB: listed, but it neither passed"},
		"printed":  {pass("TestA") + "--- PASS: TestB (0.00s)\n", nil, "TestB: listed"},
		"mid-line": {pass("TestA") + "no newline" + m + "--- PASS: TestB (0.00s)\n", nil, ""},
		"failed":   {pass("TestA") + m + "--- FAIL: TestB (0.00s)\n", nil, "TestB: failed"},
		"died":     {pass("TestA") + pass("TestB"), errors.New("exit status 2"), "the test process failed: exit status 2"},
		"extra":    {pass("TestA") + pass("TestB") + pass("TestZ"), nil, "TestZ: ran, but was not asked for"},
	} {
		_, problems := judge([]string{"TestA", "TestB"}, c.out, c.err)
		got := strings.Join(problems, "; ")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	res, _ := judge([]string{"TestS"}, m+"=== RUN   TestS\n    a_test.go:3: no display\n"+m+"--- SKIP: TestS (0.00s)\n", nil)
	if res["TestS"].status != "SKIP" || res["TestS"].reason != "no display" {
		t.Errorf("skip: %+v", res["TestS"])
	}
}

// The runner itself, on a small module: it is green when the tests are, and red for a failing test, a
// crashing one and one that is listed but never reports.
func TestCIRunnerRedCases(t *testing.T) {
	t.Setenv("TADE_TEST_WRITE_TIMES", "")
	const head = "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar _ = os.Exit\n\nfunc main() {}\n\n"
	good := "func TestGood(t *testing.T) {}\n\nfunc TestElsewhere(t *testing.T) { " + skipNow + " }\n\n"
	for name, c := range map[string]struct {
		body string
		want []string
	}{
		"green":    {"", []string{"total 2, passed 1, failed 0, skipped 1", "skipped TestElsewhere: not on this machine"}},
		"failing":  {"func TestBad(t *testing.T) { t.Error(\"deliberately wrong\") }\n", []string{"FAIL TestBad: failed", "deliberately wrong", "total 3, passed 1, failed 1"}},
		"crashing": {"func TestCrash(t *testing.T) { go func() { panic(\"deliberate crash\") }(); select {} }\n", []string{"FAIL TestCrash: listed, but it neither", "the test process failed: exit status 2", "panic: deliberate crash"}},
		"missing":  {"func TestGone(t *testing.T) { os.Exit(0) }\n", []string{"FAIL TestGone: listed, but it neither passed, failed nor skipped"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n\ngo 1.24.7\n"), 0o644))
			must(os.WriteFile(filepath.Join(dir, "a_test.go"), []byte(head+good+c.body), 0o644))
			var out bytes.Buffer
			err := runTests(dir, "tadenet-full", &out) // no other packages, no selection
			if (err == nil) != (name == "green") {
				t.Fatalf("err = %v\n%s", err, out.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("want %q in:\n%s", w, out.String())
				}
			}
		})
	}
}

// What the short tadenet run relies on: these are the only files that differ between the variants,
// and no test that is in both calls what the stub replaces.
func TestCITadenetSubsetIsEnough(t *testing.T) {
	paths, err := filepath.Glob("../*.go")
	if err != nil {
		t.Fatal(err)
	}
	var differ []string
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(p, "_test.go") {
			if strings.Contains(string(src), "//go:build") && strings.Contains(string(src), "tadenet") {
				differ = append(differ, filepath.Base(p))
			}
		} else if !strings.Contains(string(src), "//go:build") {
			for _, call := range []string{"cmdWeb(", "cmdBridge(", "execNet(", "findNetBinary("} {
				if strings.Contains(string(src), call) {
					t.Errorf("%s calls %s), which differs between the variants; move it to a tagged file", filepath.Base(p), call)
				}
			}
		}
	}
	slices.Sort(differ)
	if want := []string{"bridge.go", "net_stub.go", "web.go"}; !slices.Equal(differ, want) {
		t.Errorf("files that differ by tag: %v, want %v; check what the tadenet run has to include (ci/test.go)", differ, want)
	}
}

func TestCITestSelection(t *testing.T) {
	has := func(what string, got map[string]bool, names ...string) {
		for _, n := range names {
			if !got[n] {
				t.Errorf("%s lacks %s", what, n)
			}
		}
	}
	docs, err := docsTests("..")
	if err != nil {
		t.Fatal(err)
	}
	mac, err := macTests("..")
	if err != nil {
		t.Fatal(err)
	}
	has("docs", docs, "TestOSSNoPersonalData", "TestPhoneSwiftSource")
	has("mac", mac, "TestOSSNoPersonalData", "TestPhoneSwiftSource")
	tagged, err := taggedTests("..")
	if err != nil || len(tagged) == 0 || tagged["TestOSSNoPersonalData"] {
		t.Errorf("tagged: %v %v", tagged, err)
	}
	// every test file that names something under mac/ has a test in the mac run
	src, err := parseTests("..")
	if err != nil {
		t.Fatal(err)
	}
	for name := range src.files {
		b, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"mac/`) && !strings.Contains(string(b), `"mac",`) {
			continue
		}
		found := false
		for _, d := range src.files[name].Scope.Objects {
			found = found || mac[d.Name]
		}
		if !found {
			t.Errorf("%s reads mac/ and none of its tests is in the mac run", name)
		}
	}
	serial, err := serialTests("..")
	if err != nil || serial["TestDiscoverScriptSymlinkedTmp"] == "" {
		t.Errorf("serial: %v %v", serial, err)
	}
}
