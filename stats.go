package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type proc struct {
	pid, ppid, rss int
	comm           string
}

func procTable() map[int]proc {
	out, _ := exec.Command("ps", "-A", "-o", "pid=,ppid=,rss=,comm=").Output()
	t := map[int]proc{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		rss, _ := strconv.Atoi(f[2])
		t[pid] = proc{pid, ppid, rss, strings.Join(f[3:], " ")}
	}
	return t
}

// treeRSS sums RSS (KB) of pid and all descendants.
func treeRSS(t map[int]proc, pid int) int {
	sum := t[pid].rss
	for _, p := range t {
		if p.ppid == pid && p.pid != pid {
			sum += treeRSS(t, p.pid)
		}
	}
	return sum
}

func cmdStats() int {
	t := procTable()
	srv, _ := tmux("display-message", "-p", "#{pid}")
	sp, _ := strconv.Atoi(strings.TrimSpace(srv))
	ps, err := listPanes()
	if err != nil {
		fmt.Println("tade server not running")
		return 0
	}
	fmt.Println("tade memory (RSS)")
	fmt.Printf("  %-22s %8s\n", "tmux server", kb(t[sp].rss))
	ui := 0
	for _, p := range ps {
		if p.Kind == "sidebar" || p.Kind == "welcome" || p.Kind == "pool" {
			r := treeRSS(t, p.PID)
			ui += r
			fmt.Printf("  %-22s %8s\n", p.Kind, kb(r))
		}
	}
	fmt.Printf("  %-22s %8s   ← ADE overhead (tmux + sidebar + helpers)\n", "= ADE total", kb(t[sp].rss+ui))
	fmt.Println("\nagents (process trees — the AI CLIs themselves)")
	for _, p := range ps {
		if p.Name != "" && !p.Ext {
			fmt.Printf("  %-22s %8s  %s\n", p.Name, kb(treeRSS(t, p.PID)), p.Kind)
		}
	}
	printLinkedStats(t)
	fmt.Printf("\nthis tade CLI process: %s\n", kb(t[os.Getpid()].rss))
	return 0
}

func kb(k int) string { return fmt.Sprintf("%.1f MB", float64(k)/1024) }

// linkedStats summarises linked (external) sessions: count, hosts, and the process-tree RSS of the
// local ones (their pane_pid is known). Remote memory is not measured — no ssh here.
func linkedStats(t map[int]proc, ps []Pane) (sessions, hosts, localRSS int, local map[string]int) {
	hs := map[string]bool{}
	local = map[string]int{}
	for _, p := range ps {
		sessions++
		hs[p.Host] = true
		if p.Host == "" && p.PID > 0 {
			r := treeRSS(t, p.PID)
			local[p.Name] = r
			localRSS += r
		}
	}
	return sessions, len(hs), localRSS, local
}

func printLinkedStats(t map[int]proc) {
	ps := discoverAll(false)
	n, m, total, local := linkedStats(t, ps)
	fmt.Printf("\nlinked: %d sessions on %d hosts (memory not counted — remote)\n", n, m)
	if len(local) > 0 {
		var names []string
		for k := range local {
			names = append(names, k)
		}
		sortStrings(names)
		fmt.Println("  local linked agents (process trees)")
		for _, k := range names {
			fmt.Printf("  %-22s %8s\n", truncW(k, 22), kb(local[k]))
		}
		fmt.Printf("  %-22s %8s\n", "= local linked total", kb(total))
	}
}
