package main

// F7 — today's Claude Code token usage per project, from ~/.claude/projects/**/*.jsonl.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type usageTotals struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

type usageProject struct {
	Project string `json:"project"`
	usageTotals
}

type usageReport struct {
	Projects []usageProject `json:"projects"`
	Total    usageTotals    `json:"total"`
}

func claudeProjectsDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "projects")
	}
	return filepath.Join(homeDirUser(), ".claude", "projects")
}

type usageLine struct {
	Timestamp string `json:"timestamp"`
	Cwd       string `json:"cwd"`
	RequestID string `json:"requestId"`
	Message   struct {
		ID    string `json:"id"`
		Usage *struct {
			In  int64 `json:"input_tokens"`
			Out int64 `json:"output_tokens"`
			CW  int64 `json:"cache_creation_input_tokens"`
			CR  int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// usageFrom sums the usage of every assistant entry written on `day` (local time) under root.
// Streamed duplicates (same message id + request id) are counted once.
func usageFrom(root string, day time.Time) usageReport {
	y, m, d := day.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, day.Location())
	type acc struct {
		label string
		t     usageTotals
	}
	byDir := map[string]*acc{}
	seen := map[string]bool{}
	_ = filepath.WalkDir(root, func(path string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if fi, err := de.Info(); err != nil || fi.ModTime().Before(start) {
			return nil // untouched since before today
		}
		rel, _ := filepath.Rel(root, path)
		dir := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
		fh, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer fh.Close()
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 64*1024), 32<<20)
		for sc.Scan() {
			if !bytes.Contains(sc.Bytes(), []byte(`"usage"`)) {
				continue
			}
			var ln usageLine
			if json.Unmarshal(sc.Bytes(), &ln) != nil || ln.Message.Usage == nil {
				continue
			}
			ts, err := time.Parse(time.RFC3339, ln.Timestamp)
			if err != nil || ts.Local().Format("2006-01-02") != start.Format("2006-01-02") {
				continue
			}
			if ln.Message.ID != "" {
				k := ln.Message.ID + "|" + ln.RequestID
				if seen[k] {
					continue
				}
				seen[k] = true
			}
			a := byDir[dir]
			if a == nil {
				a = &acc{label: dir}
				byDir[dir] = a
			}
			if ln.Cwd != "" {
				a.label = filepath.Base(ln.Cwd)
			}
			u := ln.Message.Usage
			a.t.Input += u.In
			a.t.Output += u.Out
			a.t.CacheRead += u.CR
			a.t.CacheWrite += u.CW
		}
		return nil
	})
	rep := usageReport{Projects: []usageProject{}}
	for _, a := range byDir {
		rep.Projects = append(rep.Projects, usageProject{a.label, a.t})
		rep.Total.Input += a.t.Input
		rep.Total.Output += a.t.Output
		rep.Total.CacheRead += a.t.CacheRead
		rep.Total.CacheWrite += a.t.CacheWrite
	}
	sort.Slice(rep.Projects, func(i, j int) bool {
		a, b := rep.Projects[i], rep.Projects[j]
		if x, y := a.Input+a.Output, b.Input+b.Output; x != y {
			return x > y
		}
		return a.Project < b.Project
	})
	return rep
}

func cmdUsage(f flags) int {
	day := time.Now()
	if v := f.get("day"); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, time.Local)
		if err != nil {
			return die(fmt.Errorf("--day must be YYYY-MM-DD"))
		}
		day = t
	}
	root := f.get("root")
	if root == "" {
		root = claudeProjectsDir()
	}
	rep := usageFrom(root, day)
	if f.on("json") && f.on("summary") {
		// compact: only the totals (what the Mac app shows)
		b, _ := json.Marshal(struct {
			Total usageTotals `json:"total"`
		}{rep.Total})
		fmt.Println(string(b))
		return 0
	}
	if f.on("json") {
		b, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	fmt.Printf("%-28s %10s %10s %12s %12s\n", "PROJECT ("+day.Format("2006-01-02")+")", "INPUT", "OUTPUT", "CACHE READ", "CACHE WRITE")
	for _, p := range rep.Projects {
		fmt.Printf("%-28.28s %10d %10d %12d %12d\n", p.Project, p.Input, p.Output, p.CacheRead, p.CacheWrite)
	}
	t := rep.Total
	fmt.Printf("%-28s %10d %10d %12d %12d\n", "TOTAL", t.Input, t.Output, t.CacheRead, t.CacheWrite)
	return 0
}
