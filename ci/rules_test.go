package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// skip is a call that R3 looks for, written in two pieces so that this file does not contain it.
const skip = "t.Sk" + "ipf("

type repo struct {
	t   *testing.T
	dir string
}

func (r repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=dev", "GIT_AUTHOR_EMAIL=dev@example.com",
		"GIT_COMMITTER_NAME=dev", "GIT_COMMITTER_EMAIL=dev@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (r repo) write(path, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, path)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r repo) append(path, content string) {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, path))
	if err != nil && !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
	r.write(path, string(b)+content)
}

func (r repo) commit(msg string) {
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
}

const (
	fxSpec = "# spec\n\n| # | Criterion | Test |\n|---|---|---|\n| AC1 | it adds | `TestAdd`, `AC2_*`, `AC3` (`a_test.go`) |\n"
	fxTest = "package main\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tt.Run(\"AC2_two\", func(t *testing.T) {})\n\tt.Run(\"AC3_three words\", func(t *testing.T) {\n\t\tt.Fatalf(\"AC2: %d KB PSS exceeds 20 MB\", 1)\n\t})\n}\n"
)

// newRepo is a small repository that passes every rule, with the branch "work" on top of main.
func newRepo(t *testing.T) repo {
	t.Helper()
	r := repo{t, t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.write("go.mod", "module x\n\ngo 1.24.7\n")
	r.write("ci.sh", "#!/bin/sh\nGOTOOLCHAIN=go1.24.7\n")
	r.write("build.sh", "export GOTOOLCHAIN=\"${GOTOOLCHAIN:-go1.24.7}\"\n")
	r.write(".github/workflows/ci.yml", "env:\n  GOTOOLCHAIN: go1.24.7\n")
	r.write("main.go", "package main\n\nfunc main() {}\n")
	r.write("web/index.html", "<p>x</p>\n")
	r.write("SPEC.md", fxSpec)
	r.write("a_test.go", fxTest)
	r.commit("start")
	r.git("checkout", "-q", "-b", "work")
	return r
}

func (r repo) check() (errors, exempt string) {
	r.t.Helper()
	c, err := load(r.dir, "main")
	if err != nil {
		r.t.Fatal(err)
	}
	res := c.check()
	if c.err != nil {
		r.t.Fatal(c.err)
	}
	return strings.Join(res.errors, "\n"), strings.Join(res.exempt, "\n")
}

func (r repo) pass() {
	r.t.Helper()
	if e, _ := r.check(); e != "" {
		r.t.Errorf("want no failure, got:\n%s", e)
	}
}

func (r repo) fail(want ...string) {
	r.t.Helper()
	e, _ := r.check()
	for _, w := range want {
		if !strings.Contains(e, w) {
			r.t.Errorf("want %q in:\n%s", w, e)
		}
	}
}

func TestCIRulesCleanRepo(t *testing.T) {
	newRepo(t).pass()
}

func TestCIProductNeedsSpecAndTest(t *testing.T) {
	for _, product := range []string{"main.go", "new.go", "web/index.html", "mac/Sources/Tade/A.swift"} {
		r := newRepo(t)
		r.append(product, "\n// changed\n")
		r.fail("R1:", product, "SPEC.md has no new line", "no *_test.go has a new line") // not committed yet
		r.commit("change")
		r.fail("R1:", product)
		r.append("SPEC.md", "- a criterion\n")
		r.fail("R1:", "no *_test.go has a new line")
		r.append("a_test.go", "\nfunc TestMore(t *testing.T) {}\n")
		r.pass()
	}
	r := newRepo(t)
	r.append("README.md", "words\n")
	r.append("ci/x.go", "package main\n")
	r.pass()
	r.git("rm", "-q", "main.go") // removing product code changes behaviour too
	r.fail("main.go: R1:")
}

func TestCINoBehaviorChangeTrailer(t *testing.T) {
	r := newRepo(t)
	r.append("main.go", "// tidied\n")
	r.commit("tidy\n\nNo-Behavior-Change: comment only")
	e, x := r.check()
	if e != "" || !strings.Contains(x, "comment only") || !strings.Contains(x, "main.go") {
		t.Errorf("want a loud exemption, got errors %q exemption %q", e, x)
	}
	r.append("new.go", "package main\n") // the trailer excuses its own commit, not the rest
	r.commit("feature")
	r.fail("new.go:1: R1:")

	r = newRepo(t)
	r.append("main.go", "// tidied\n")
	r.commit("tidy\n\nNo-Behavior-Change:")
	r.fail("R1:")
}

func TestCISpecNamesExist(t *testing.T) {
	r := newRepo(t)
	r.append("SPEC.md", "Also `TestGone`, `AC9_*`, TestAd* and `gone_test.go`.\n")
	r.fail(`SPEC.md:6: R2: names the test "TestGone"`, `"AC9_*"`, `"gone_test.go"`)
	if e, _ := r.check(); strings.Contains(e, `"TestAd*"`) {
		t.Errorf("a wildcard that matches was reported:\n%s", e)
	}
	r = newRepo(t)
	r.write("a_test.go", strings.Replace(fxTest, "TestAdd", "TestSum", 1)) // a rename breaks the spec
	r.fail(`names the test "TestAdd"`)
}

func TestCINewCriterionNamesATest(t *testing.T) {
	r := newRepo(t)
	r.append("SPEC.md", "| AC-X1 | it `a \\| b` works (`TestAdd`) | manual |\n")
	r.fail("SPEC.md:6: R2: the new criterion AC-X1 names no test")
	r.write("SPEC.md", fxSpec+"| AC-X1 | it works | `TestAdd` |\n")
	r.pass()

	r = newRepo(t)
	r.git("checkout", "-q", "main")
	r.append("SPEC.md", "| AC9 | old | manual |\n")
	r.commit("an old row without a test")
	r.git("checkout", "-q", "-B", "work")
	r.write("SPEC.md", fxSpec+"| AC9 | old, reworded | manual |\n")
	r.pass()
}

func TestCIAddedSkipFails(t *testing.T) {
	r := newRepo(t)
	// the real case: a budget that was not met became a skip and the suite was green
	r.write("a_test.go", strings.Replace(fxTest, `t.Fatalf("AC2: %d KB PSS exceeds 20 MB"`, skip+`"AC2 NOT MET: %d KB"`, 1))
	r.fail("a_test.go:8: R3:", "skip-ok")
	r.commit("make it green")
	r.fail("a_test.go:8: R3:")
	r.write("a_test.go", strings.Replace(fxTest, `t.Fatalf("AC2: %d KB PSS exceeds 20 MB", 1)`, skip+`"no PSS here") // skip-ok: only Linux has PSS`, 1))
	r.pass()
	r.write("new_test.go", "package main\n\nimport \"testing\"\n\nfunc TestN(t *testing.T) {\n\tt.Sk"+"ipNow()\n}\n")
	r.fail("new_test.go:6: R3:")

	r = newRepo(t)
	r.append(".github/workflows/ci.yml", "    continue-on-error: true\n    run: go test ./... || true\n")
	r.append("run.sh", "swift build || :\nrm -f x || true\n")
	r.append("mac/Tests/A.swift", "throw XCTSkip(\"later\")\n")
	r.fail("ci.yml:3: R3: continue-on-error", "ci.yml:4: R3: `|| true`", "run.sh:1: R3:", "A.swift:1: R3:")
	if e, _ := r.check(); strings.Contains(e, "run.sh:2") {
		t.Errorf("`|| true` after rm was reported:\n%s", e)
	}
}

func TestCIOneToolchainNoModules(t *testing.T) {
	for _, c := range []struct{ file, content, want string }{
		{"go.mod", "module x\n\ngo 1.24.7\n\nrequire a.b/c v1.0.0\n", "go.mod:5: R4: tade has no third-party"},
		{"go.mod", "module x\n\ngo 1.25.0\n", "go.mod:3: R4: go 1.25.0 differs"},
		{"go.mod", "module x\n\ngo 1.24.7\ntoolchain go1.27.0\n", "go.mod:4: R4: toolchain"},
		{"build.sh", "go build\n", "build.sh:1: R4: does not pin"},
		{"build.sh", "export GOTOOLCHAIN=go1.24.7\nGOTOOLCHAIN=go1.26.1 go build\n", "build.sh:2: R4: Go 1.26.1"},
		{".github/workflows/ci.yml", "env:\n  GOTOOLCHAIN: go1.23.0\n", "ci.yml:2: R4: Go 1.23.0"},
		{".github/workflows/x.yml", "with:\n  go-version: '1.26'\n", "x.yml:2: R4: Go 1.26"},
		{"ci.sh", "#!/bin/sh\n", "ci.sh:1: R4: no line"},
	} {
		r := newRepo(t)
		r.write(c.file, c.content)
		r.fail(c.want)
	}
}

func TestCIMacChanged(t *testing.T) {
	for path, want := range map[string]bool{
		"mac/Sources/A.swift": true, "mac/Package.swift": true, ".github/workflows/ci.yml": true, "ci.sh": true,
		"mac/UI-SPEC.md": false, "main.go": false, ".github/workflows/release.yml": false,
	} {
		r := newRepo(t)
		r.append(path, "\n")
		r.commit("x")
		c, err := load(r.dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		if got := c.macChanged(); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

func TestCIScope(t *testing.T) {
	for paths, want := range map[string]string{
		"README.md": "docs", "LICENSE": "docs", "docs/a.png": "docs", "mac/UI-SPEC.md": "docs",
		"mac/Sources/A.swift": "mac", "mac/build.sh README.md": "mac",
		"main.go": "all", "docs/gen.sh": "all", "web/index.html": "all", "ci.sh": "all", "NOTICE": "all",
		"something.new": "all", "README.md main.go": "all", "mac/Package.swift go.mod": "all",
		"": "all", // no difference from the base: the base is not what we think
	} {
		r := newRepo(t)
		for _, p := range strings.Fields(paths) {
			r.append(p, "\n")
		}
		if paths != "" {
			r.commit("x")
		}
		c, err := load(r.dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		if got := c.scope(); got != want {
			t.Errorf("%q: %s, want %s", paths, got, want)
		}
	}
}

func TestCIBaseRef(t *testing.T) {
	r := newRepo(t)
	r.append("main.go", "// x\n")
	r.commit("x")
	for ref, name := range map[string]string{"": "main", "main": "main", strings.Repeat("0", 40): "HEAD^"} {
		if _, got, err := resolveBase(r.dir, ref); err != nil || got != name {
			t.Errorf("ref %q: %q %v, want %q", ref, got, err, name)
		}
	}
	if _, _, err := resolveBase(r.dir, "nosuch"); err == nil || !strings.Contains(err.Error(), "no merge base") {
		t.Errorf("unknown ref: %v", err)
	}
}
