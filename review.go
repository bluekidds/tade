package main

// F5 review notes, F6 commit drafting.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type diffLine struct {
	N    int    `json:"n"`    // new-file line (old-file line for "-")
	Kind string `json:"kind"` // "+", "-" or " "
	Text string `json:"text"`
}

type diffFile struct {
	File  string     `json:"file"`
	Lines []diffLine `json:"lines"`
}

var hunkRe = lazyRe(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// parseDiff turns `git diff -U<n>` output into files with numbered lines.
func parseDiff(s string) []diffFile {
	files := []diffFile{}
	var cur *diffFile
	inHunk := false
	oldN, newN := 0, 0
	for _, l := range strings.Split(s, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			files = append(files, diffFile{Lines: []diffLine{}})
			cur, inHunk = &files[len(files)-1], false
			if i := strings.LastIndex(l, " b/"); i >= 0 {
				cur.File = l[i+3:]
			}
		case cur == nil:
		case !inHunk && strings.HasPrefix(l, "+++ "):
			if n := strings.TrimRight(strings.TrimPrefix(l, "+++ "), "\t"); n != "/dev/null" {
				cur.File = strings.TrimPrefix(n, "b/")
			}
		case hunkRe().MatchString(l):
			m := hunkRe().FindStringSubmatch(l)
			oldN, _ = strconv.Atoi(m[1])
			newN, _ = strconv.Atoi(m[2])
			inHunk = true
		case !inHunk || l == "" || l[0] == '\\':
		case l[0] == '+':
			cur.Lines = append(cur.Lines, diffLine{newN, "+", l[1:]})
			newN++
		case l[0] == '-':
			cur.Lines = append(cur.Lines, diffLine{oldN, "-", l[1:]})
			oldN++
		case l[0] == ' ':
			cur.Lines = append(cur.Lines, diffLine{newN, " ", l[1:]})
			oldN++
			newN++
		}
	}
	return files
}

// reviewFiles = tracked changes vs HEAD plus new (untracked) files as all-added.
func reviewFiles(dir string) []diffFile {
	out, _ := exec.Command("git", "-C", dir, "-c", "core.quotepath=off", "diff", "HEAD", "--no-color", "-U3").Output()
	files := parseDiff(string(out))
	un, _ := exec.Command("git", "-C", dir, "-c", "core.quotepath=off", "ls-files", "--others", "--exclude-standard").Output()
	for _, name := range strings.Split(strings.TrimSpace(string(un)), "\n") {
		if name == "" || len(files) > 500 {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || len(b) > 512<<10 || bytes.IndexByte(b, 0) >= 0 {
			files = append(files, diffFile{File: name, Lines: []diffLine{}})
			continue
		}
		df := diffFile{File: name, Lines: []diffLine{}}
		for i, t := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			df.Lines = append(df.Lines, diffLine{i + 1, "+", t})
		}
		files = append(files, df)
	}
	return files
}

// ownAgent finds a tade-owned agent; linked sessions are read-only by default.
func ownAgent(name string) (Pane, error) {
	p, ok := findAgent(name)
	if !ok {
		return p, fmt.Errorf("no such agent %q", name)
	}
	if p.Ext {
		return p, fmt.Errorf("%s is a linked session (read-only for tade)", name)
	}
	if p.Dir == "" {
		return p, fmt.Errorf("%s has no directory", name)
	}
	return p, nil
}

func cmdReview(f flags) int {
	if len(f.pos) < 1 {
		return die(fmt.Errorf("usage: tade review <agent> [--json]"))
	}
	p, err := ownAgent(f.pos[0])
	if err != nil {
		return die(err)
	}
	files := reviewFiles(p.Dir)
	if f.on("json") {
		b, _ := json.MarshalIndent(map[string]any{"files": files}, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	if len(files) == 0 {
		fmt.Println("(no changes)")
	}
	for _, fl := range files {
		fmt.Printf("\x1b[1m── %s\x1b[0m\n", fl.File)
		for _, l := range fl.Lines {
			fmt.Printf("%5d %s %s\n", l.N, l.Kind, l.Text)
		}
	}
	return 0
}

func cmdNote(f flags) int {
	if len(f.pos) < 3 {
		return die(fmt.Errorf("usage: tade note <agent> <file>:<line> \"comment\""))
	}
	i := strings.LastIndexByte(f.pos[1], ':')
	if i <= 0 {
		return die(fmt.Errorf("location must be <file>:<line>"))
	}
	if n, err := strconv.Atoi(f.pos[1][i+1:]); err != nil || n < 1 {
		return die(fmt.Errorf("bad line number in %q", f.pos[1]))
	}
	if _, ok := findAgent(f.pos[0]); !ok {
		return die(fmt.Errorf("no such agent %q", f.pos[0]))
	}
	body := "REVIEW " + f.pos[1] + " " + strings.Join(f.pos[2:], " ")
	if _, err := send(me(), f.pos[0], body); err != nil {
		return die(err)
	}
	return 0
}

// gitIdent supplies a fallback identity only when the repo has none configured.
func gitIdent(dir string) []string {
	if out, _ := exec.Command("git", "-C", dir, "config", "user.email").Output(); strings.TrimSpace(string(out)) != "" {
		return nil
	}
	return []string{"-c", "user.name=tade", "-c", "user.email=tade@localhost"}
}

func git(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func cleanCommitMsg(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "`")
	s = strings.TrimSpace(strings.TrimPrefix(s, "text"))
	s = cutUTF8(s, 4000)
	return strings.TrimSpace(s)
}

func cmdCommit(cfg Config, f flags) int {
	if len(f.pos) < 1 {
		return die(fmt.Errorf("usage: tade commit <agent>"))
	}
	if f.get("push") != "" && f.get("push") != "false" && f.get("push") != "0" {
		fmt.Fprintln(os.Stderr, "tade: commit never pushes")
	}
	p, err := ownAgent(f.pos[0])
	if err != nil {
		return die(err)
	}
	if out, err := git(p.Dir, "add", "-A"); err != nil {
		return die(fmt.Errorf("git add: %s", out))
	}
	if _, err := git(p.Dir, "diff", "--cached", "--quiet"); err == nil {
		return die(fmt.Errorf("nothing to commit in %s", p.Dir))
	}
	stat, _ := git(p.Dir, "diff", "--cached", "--stat")
	diff, _ := git(p.Dir, "diff", "--cached", "--no-color", "-U1")
	if len(diff) > 30000 {
		diff = cutUTF8(diff, 30000) + "\n…(truncated)"
	}
	kind, model, _, _, err := cfg.Resolve("ops", "")
	if err != nil {
		return die(err)
	}
	prompt := "Write a git commit message (conventional commits: one subject line under 72 chars, optional body) for this staged diff. " +
		"Output only the message text, no quotes or code fences.\n\n" + stat + "\n\n" + diff
	var buf bytes.Buffer
	code, err := runAgent(kind, cfg.HeadlessArgv(kind, prompt, model, false, false), p.Dir, nil, &buf, "")
	msg := cleanCommitMsg(buf.String())
	if err != nil || code != 0 || msg == "" {
		return die(fmt.Errorf("ops agent could not draft a message (exit %d): %s", code, strings.TrimSpace(buf.String())))
	}
	args := append(gitIdent(p.Dir), "commit", "-q", "-F", "-")
	c := exec.Command("git", append([]string{"-C", p.Dir}, args...)...)
	c.Stdin = strings.NewReader(msg + "\n")
	if out, err := c.CombinedOutput(); err != nil {
		return die(fmt.Errorf("git commit: %s", strings.TrimSpace(string(out))))
	}
	sha, _ := git(p.Dir, "rev-parse", "--short", "HEAD")
	br, _ := git(p.Dir, "branch", "--show-current")
	fmt.Println(msg)
	fmt.Fprintf(os.Stderr, "committed %s on %s (not pushed)\n", sha, br)
	return 0
}
