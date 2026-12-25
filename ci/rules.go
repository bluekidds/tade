package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type result struct {
	errors, exempt []string
}

func (r *result) errorf(format string, a ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, a...))
}

func (c *change) check() *result {
	r := &result{}
	c.r1(r)
	c.r2(r)
	c.r3(r)
	c.r4(r)
	sort.Strings(r.errors)
	return r
}

func (c *change) read(p string) string {
	b, err := os.ReadFile(filepath.Join(c.root, p))
	if err != nil && !os.IsNotExist(err) && c.err == nil {
		c.err = err
	}
	return string(b)
}

// ---- R1: product code comes with a criterion and a test ----

// isTool is true for code that ships in no product: these rules themselves.
func isTool(p string) bool { return strings.HasPrefix(p, "ci/") }

func isProduct(p string) bool {
	if isTool(p) {
		return false
	}
	return strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") ||
		strings.HasPrefix(p, "web/") || strings.HasPrefix(p, "mac/Sources/")
}

// exemptFiles returns the files touched only by commits with a No-Behavior-Change trailer.
func (c *change) exemptFiles(r *result) map[string]bool {
	exempt, other := map[string]bool{}, map[string]bool{}
	var notes []struct {
		head  string
		files []string
	}
	for _, sha := range strings.Fields(c.git("rev-list", "--no-merges", c.base+"..HEAD")) {
		meta := strings.SplitN(c.git("log", "-1",
			"--format=%h%x00%s%x00%(trailers:key=No-Behavior-Change,valueonly,separator=%x2C)", sha), "\x00", 3)
		if len(meta) != 3 {
			continue
		}
		reason := strings.TrimSpace(meta[2])
		files := zlist(c.git("diff-tree", "--no-commit-id", "--root", "-r", "--name-only", "--no-renames", "-z", sha))
		for _, f := range files {
			if reason != "" {
				exempt[f] = true
			} else {
				other[f] = true
			}
		}
		if reason != "" {
			notes = append(notes, struct {
				head  string
				files []string
			}{fmt.Sprintf("commit %s %q: No-Behavior-Change: %s", meta[0], meta[1], reason), files})
		}
	}
	for _, f := range zlist(c.git("diff", "--name-only", "--no-renames", "-z", "HEAD")) {
		other[f] = true
	}
	for f := range other {
		delete(exempt, f)
	}
	for _, n := range notes {
		var fs []string
		for _, f := range n.files {
			if exempt[f] && isProduct(f) {
				fs = append(fs, f)
			}
		}
		if len(fs) > 0 {
			r.exempt = append(r.exempt, n.head+"\n    product files not checked by R1: "+strings.Join(fs, ", "))
		}
	}
	return exempt
}

func (c *change) r1(r *result) {
	exempt := c.exemptFiles(r)
	var product []string
	for _, p := range c.files {
		if isProduct(p) && !exempt[p] {
			product = append(product, p)
		}
	}
	if len(product) == 0 {
		return
	}
	spec := len(c.added["SPEC.md"]) > 0
	test := false
	for p, l := range c.added {
		if strings.HasSuffix(p, "_test.go") && !isTool(p) && len(l) > 0 {
			test = true
		}
	}
	if spec && test {
		return
	}
	var missing []string
	if !spec {
		missing = append(missing, "SPEC.md has no new line (add an acceptance criterion that names its test)")
	}
	if !test {
		missing = append(missing, "no *_test.go has a new line (add a test that fails without the change)")
	}
	at := product[0]
	if l := c.added[at]; len(l) > 0 {
		at = fmt.Sprintf("%s:%d", at, l[0].n)
	}
	r.errorf("%s: R1: product code changed (%s) but %s. If behaviour really is unchanged, end the commit message "+
		"that touches these files with the trailer `No-Behavior-Change: <reason>`.",
		at, strings.Join(product, ", "), strings.Join(missing, " and "))
}

// ---- R2: every test named in SPEC.md exists ----

var (
	reTestName = regexp.MustCompile(`\bTest[A-Z0-9_][A-Za-z0-9_]*\*?|` + "`" + `AC\d+(?:_[A-Za-z0-9_]*)?\*?` + "`")
	reTestFile = regexp.MustCompile("`[A-Za-z0-9_]+_test\\.go`")
	reRow      = regexp.MustCompile(`^\|\s*((?:AC|OSS)[-A-Za-z0-9]*)\s*\|`)
)

// testNames collects the test functions and the literal t.Run names of every *_test.go.
func (c *change) testNames() (names map[string]bool, files map[string]bool) {
	names, files = map[string]bool{}, map[string]bool{}
	for _, p := range zlist(c.git("ls-files", "--cached", "--others", "--exclude-standard", "-z")) {
		if !strings.HasSuffix(p, "_test.go") {
			continue
		}
		src := c.read(p)
		if src == "" {
			continue // removed, not yet committed
		}
		files[path.Base(p)] = true
		f, err := parser.ParseFile(token.NewFileSet(), p, src, 0)
		if err != nil {
			if c.err == nil {
				c.err = err
			}
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				if x.Recv == nil && strings.HasPrefix(x.Name.Name, "Test") {
					names[x.Name.Name] = true
				}
			case *ast.CallExpr:
				if s, ok := x.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Run" && len(x.Args) == 2 {
					if lit, ok := x.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil {
							names[strings.ReplaceAll(v, " ", "_")] = true
						}
					}
				}
			}
			return true
		})
	}
	return names, files
}

var reBareAC = regexp.MustCompile(`^AC\d+$`)

// exists matches `Name`, `Prefix*`, and `AC10` for the subtests AC10_….
func exists(names map[string]bool, want string) bool {
	if names[want] {
		return true
	}
	prefix := ""
	switch {
	case strings.HasSuffix(want, "*"):
		prefix = strings.TrimSuffix(want, "*")
	case reBareAC.MatchString(want):
		prefix = want + "_"
	default:
		return false
	}
	for n := range names {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// testCell is the last column of a table row ("\|" does not end a column).
func testCell(row string) string {
	row = strings.ReplaceAll(row, `\|`, "\x01")
	row = strings.TrimSuffix(strings.TrimSpace(row), "|")
	return row[strings.LastIndex(row, "|")+1:]
}

func (c *change) r2(r *result) {
	names, files := c.testNames()
	for i, l := range strings.Split(c.read("SPEC.md"), "\n") {
		for _, m := range reTestName.FindAllString(l, -1) {
			if m = strings.Trim(m, "`"); !exists(names, m) {
				r.errorf("SPEC.md:%d: R2: names the test %q, which no *_test.go has. Use the name of the test "+
					"that proves this criterion, or write that test.", i+1, m)
			}
		}
		for _, m := range reTestFile.FindAllString(l, -1) {
			if m = strings.Trim(m, "`"); !files[m] {
				r.errorf("SPEC.md:%d: R2: names the file %q, which does not exist. Name the test file that does.", i+1, m)
			}
		}
	}

	added := c.added["SPEC.md"]
	if len(added) == 0 {
		return
	}
	// Rows that already had no test in the base may be edited.
	old := map[string]bool{}
	if baseSpec, err := gitIn(c.root, "show", c.base+":SPEC.md"); err == nil {
		for _, l := range strings.Split(baseSpec, "\n") {
			if m := reRow.FindStringSubmatch(l); m != nil && !reTestName.MatchString(testCell(l)) {
				old[m[1]] = true
			}
		}
	}
	for _, l := range added {
		m := reRow.FindStringSubmatch(l.text)
		if m != nil && !old[m[1]] && !reTestName.MatchString(testCell(l.text)) {
			r.errorf("SPEC.md:%d: R2: the new criterion %s names no test. Put the test's name, in backticks, "+
				"in the last column.", l.n, m[1])
		}
	}
}

// ---- R3: no new way to skip or ignore a test without saying why ----

var (
	reSkip     = regexp.MustCompile(`\.Skip(f|Now)?\(`)
	reXCTSkip  = regexp.MustCompile(`\bXCTSkip`)
	reContinue = regexp.MustCompile(`continue-on-error\s*:\s*(true|\$\{\{)`)
	reOrTrue   = regexp.MustCompile(`\b(go\s+(test|vet|build)|swift\s+(build|test)|ci\.sh)\b.*\|\|\s*(true\b|:(\s|$|;))`)
	reSkipOK   = regexp.MustCompile(`(//|#)\s*skip-ok:\s*\S`)
)

func (c *change) r3(r *result) {
	for p, lines := range c.added {
		isTest := strings.HasSuffix(p, "_test.go")
		isSwift := strings.HasSuffix(p, ".swift")
		isWorkflow := strings.HasPrefix(p, ".github/")
		isShell := strings.HasSuffix(p, ".sh")
		for _, l := range lines {
			t := strings.TrimSpace(l.text)
			if reSkipOK.MatchString(t) || strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#") {
				continue
			}
			what := ""
			switch {
			case isTest && reSkip.MatchString(t):
				what = "a test skip was added. A requirement that is not met must fail (t.Fatalf / t.Errorf)"
			case isSwift && reXCTSkip.MatchString(t):
				what = "a test skip was added. A requirement that is not met must fail (XCTFail)"
			case isWorkflow && reContinue.MatchString(t):
				what = "continue-on-error hides a failing step. Remove it and fix the step"
			case (isWorkflow || isShell) && reOrTrue.MatchString(t):
				what = "`|| true` hides a failing test command. Remove it and fix the command"
			default:
				continue
			}
			mark := "//"
			if isWorkflow || isShell {
				mark = "#"
			}
			r.errorf("%s:%d: R3: %s. If it is right anyway, say why on the same line: `%s skip-ok: <reason>`.",
				p, l.n, what, mark)
		}
	}
}

// ---- R4: no third-party modules, one toolchain ----

var (
	rePin       = regexp.MustCompile(`(?m)^\s*GOTOOLCHAIN=go(\d+\.\d+\.\d+)\s*$`)
	reGoVersion = regexp.MustCompile(`\bgo(\d+\.\d+(?:\.\d+)?)\b`)
	reSetupGo   = regexp.MustCompile(`\bgo-version\s*:\s*["']?([^"'\s#]+)`)
)

func (c *change) r4(r *result) {
	m := rePin.FindStringSubmatch(c.read("ci.sh"))
	if m == nil {
		r.errorf("ci.sh:1: R4: no line `GOTOOLCHAIN=go<x.y.z>`; that line pins the toolchain.")
		return
	}
	pin := m[1]
	hasGo := false
	for i, l := range strings.Split(c.read("go.mod"), "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		switch {
		case strings.HasPrefix(f[0], "require"):
			r.errorf("go.mod:%d: R4: tade has no third-party Go modules. Remove the require and use the "+
				"standard library.", i+1)
		case (f[0] == "go" || f[0] == "toolchain") && len(f) > 1:
			hasGo = hasGo || f[0] == "go"
			if strings.TrimPrefix(f[1], "go") != pin {
				r.errorf("go.mod:%d: R4: %s %s differs from the pinned go%s in ci.sh. Use one version everywhere.",
					i+1, f[0], f[1], pin)
			}
		}
	}
	if !hasGo {
		r.errorf("go.mod:1: R4: no go line. Add `go %s`.", pin)
	}
	files := []string{"ci.sh", "build.sh", "install.sh"}
	for _, pat := range []string{".github/workflows/*.yml", ".github/workflows/*.yaml"} {
		found, _ := filepath.Glob(filepath.Join(c.root, pat))
		for _, f := range found {
			rel, _ := filepath.Rel(c.root, f)
			files = append(files, filepath.ToSlash(rel))
		}
	}
	for _, p := range files {
		src := c.read(p)
		if p == "build.sh" && !strings.Contains(src, "go"+pin) {
			r.errorf("build.sh:1: R4: does not pin go%s. Set GOTOOLCHAIN=\"${GOTOOLCHAIN:-go%s}\".", pin, pin)
		}
		for i, l := range strings.Split(src, "\n") {
			var got []string
			for _, m := range reGoVersion.FindAllStringSubmatch(l, -1) {
				got = append(got, m[1])
			}
			if m := reSetupGo.FindStringSubmatch(l); m != nil {
				got = append(got, strings.TrimPrefix(m[1], "go"))
			}
			for _, v := range got {
				if v != pin {
					r.errorf("%s:%d: R4: Go %s differs from the pinned go%s in ci.sh. Use go%s.", p, i+1, v, pin, pin)
				}
			}
		}
	}
}
