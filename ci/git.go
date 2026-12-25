package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// line is one line added since the base.
type line struct {
	n    int
	text string
}

// change is the repository compared with a base commit: everything committed since, plus what is
// not committed yet, so that the same command answers before and after `git commit`.
type change struct {
	root     string
	base     string // the merge base
	baseName string
	files    []string          // changed paths, both sides of a rename
	added    map[string][]line // path -> added lines
	err      error             // first git failure after load
}

var reZeros = regexp.MustCompile(`^0{40,}$`)

func gitIn(root string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.quotepath=off"}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func (c *change) git(args ...string) string {
	out, err := gitIn(c.root, args...)
	if err != nil && c.err == nil {
		c.err = err
	}
	return out
}

// resolveBase finds the merge base of HEAD and ref. Without ref it tries origin/main, then main.
func resolveBase(root, ref string) (base, name string, err error) {
	if reZeros.MatchString(ref) {
		ref = "HEAD^" // the first push of a branch has no "before"
	}
	refs := []string{"origin/main", "main"}
	if ref != "" {
		refs = []string{ref}
	}
	for _, r := range refs {
		out, err := gitIn(root, "merge-base", r, "HEAD")
		if err == nil {
			return strings.TrimSpace(out), r, nil
		}
	}
	return "", "", fmt.Errorf("no merge base between HEAD and %s; give one (sh ci.sh rules <base-ref>), "+
		"or fetch it (git fetch origin main; in a shallow clone: git fetch --unshallow)", strings.Join(refs, " or "))
}

func zlist(s string) []string {
	var res []string
	for _, f := range strings.Split(s, "\x00") {
		if f != "" {
			res = append(res, f)
		}
	}
	return res
}

var reHunk = regexp.MustCompile(`^@@ -\S+ \+(\d+)(?:,(\d+))? @@`)

func load(root, ref string) (*change, error) {
	base, name, err := resolveBase(root, ref)
	if err != nil {
		return nil, err
	}
	c := &change{root: root, base: base, baseName: name, added: map[string][]line{}}

	seen := map[string]bool{}
	add := func(p string) {
		if !seen[p] {
			seen[p] = true
			c.files = append(c.files, p)
		}
	}
	for _, p := range zlist(c.git("diff", "--name-only", "--no-renames", "-z", base)) {
		add(p)
	}

	// Added lines, with renames detected so that moving a file adds nothing.
	path, n, left := "", 0, 0
	diff := c.git("diff", "-U0", "-M", "--no-color", "--no-ext-diff", "--src-prefix=a/", "--dst-prefix=b/", base)
	for _, l := range strings.Split(diff, "\n") {
		if left > 0 && strings.HasPrefix(l, "+") {
			c.added[path] = append(c.added[path], line{n, l[1:]})
			n++
			left--
			continue
		}
		if m := reHunk.FindStringSubmatch(l); m != nil {
			n, _ = strconv.Atoi(m[1])
			left = 1
			if m[2] != "" {
				left, _ = strconv.Atoi(m[2])
			}
		} else if strings.HasPrefix(l, "+++ b/") {
			path = strings.TrimSuffix(l[len("+++ b/"):], "\t")
		} else if strings.HasPrefix(l, "diff --git ") {
			path, left = "", 0
		}
	}

	for _, p := range zlist(c.git("ls-files", "--others", "--exclude-standard", "-z")) {
		add(p)
		b, err := os.ReadFile(filepath.Join(root, p))
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			continue
		}
		for i, t := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			c.added[p] = append(c.added[p], line{i + 1, t})
		}
	}
	return c, c.err
}

// What a changed path needs checked.
const (
	scopeDocs = "docs" // only the tests that read documents
	scopeMac  = "mac"  // those, and the tests that read mac/
	scopeAll  = "all"
)

var scriptExt = map[string]bool{".sh": true, ".py": true, ".js": true, ".ts": true, ".go": true, ".rb": true, ".swift": true}

func pathScope(p string) string {
	switch {
	case strings.HasSuffix(p, ".md") || p == "LICENSE" || (strings.HasPrefix(p, "docs/") && !scriptExt[filepath.Ext(p)]):
		return scopeDocs
	case strings.HasPrefix(p, "mac/"):
		return scopeMac
	}
	return scopeAll // anything unknown
}

// scope is the widest of the changed paths. No change at all means the base is not what we think.
func (c *change) scope() string {
	res := ""
	for _, p := range c.files {
		switch s := pathScope(p); {
		case s == scopeAll:
			return scopeAll
		case s == scopeMac:
			res = scopeMac
		case res == "":
			res = scopeDocs
		}
	}
	if res == "" {
		return scopeAll
	}
	return res
}

// macChanged says whether the Mac app, or what builds it in CI, differs from the base.
func (c *change) macChanged() bool {
	for _, p := range c.files {
		if pathScope(p) == scopeMac || p == ".github/workflows/ci.yml" || p == "ci.sh" {
			return true
		}
	}
	return false
}
