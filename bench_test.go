package main

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

// TADE_BENCH=/tmp/bench/home go test -run TestCostBench -v
func TestCostBench(t *testing.T) {
	home := os.Getenv("TADE_BENCH")
	if home == "" {
		t.Skip("set TADE_BENCH to a fake HOME with a big transcript")
	}
	reqs := []ctxReq{{0, "claude", "/w", 300}}
	bin := t.TempDir()
	os.WriteFile(bin+"/ps", []byte("#!/bin/sh\ncat <<'EOF'\n    1     0 -zsh\n  300     1 -zsh\n  301   300 claude\nEOF\n"), 0o755)
	cc := newCostCache()
	run := func() time.Duration {
		st := time.Now()
		o := ctxOpts{Cost: true, Budget: costBudget, MaxFiles: costMaxFiles, Offsets: cc.offsets("local", time.Now())}
		c := exec.Command("sh", "-c", ctxScriptOpt(reqs, o))
		c.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=", "PATH="+bin+":"+os.Getenv("PATH"), "TMPDIR="+t.TempDir())
		out, err := c.Output()
		if err != nil {
			t.Fatal(err)
		}
		d := time.Since(st)
		got, _ := parseCtxOutputCost(string(out), reqs, "local", cc, true, time.Now())
		t.Logf("run %v pending=%v cost=%.2f tokens=%d", d.Round(time.Millisecond), got[0].CostPending, got[0].Cost, got[0].Tokens)
		return d
	}
	for i := 0; i < 30; i++ {
		run()
		if _, p, _, _, _ := cc.cost("local", "99999999-9999-9999-9999-999999999999"); !p {
			break
		}
	}
	t.Log("--- warm ---")
	for i := 0; i < 3; i++ {
		run()
	}
	cc.save(t.TempDir() + "/c.json")
}
