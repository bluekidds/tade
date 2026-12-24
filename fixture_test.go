package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestFixtureBench times the ctx host script on a synthetic HOME (TADE_FIXTURE=<dir with panes.json>,
// built like a busy Mac: big transcripts, a multi-MB ~/.claude.json). Skipped when the variable is unset.
func TestFixtureBench(t *testing.T) {
	fx := os.Getenv("TADE_FIXTURE")
	if fx == "" {
		t.Skip("TADE_FIXTURE not set")
	}
	var panes []struct {
		Sid, Dir string
		Pid      int
	}
	b, _ := os.ReadFile(fx + "/panes.json")
	if json.Unmarshal(b, &panes) != nil {
		t.Fatal("panes.json")
	}
	t.Setenv("HOME", fx)
	var reqs []ctxReq
	for i, p := range panes {
		reqs = append(reqs, ctxReq{i, "claude", p.Dir, p.Pid})
	}
	cc := newCostCache()
	run := func(label string, o ctxOpts) string {
		t0 := time.Now()
		ob, err := exec.Command("sh", "-c", pathFix+ctxScriptOpt(reqs, o)).Output()
		out := string(ob)
		d := time.Since(t0)
		fmt.Printf("%-28s %7.1f ms  (%d bytes out, err=%v)\n", label, float64(d.Microseconds())/1000, len(out), err)
		return out
	}
	now := time.Now()
	o := ctxOpts{Cost: true, Budget: costBudget, MaxFiles: costMaxFiles}
	for i := 0; i < 12; i++ { // cold + catch-up
		o.Offsets = cc.offsets("local", now)
		out := run(fmt.Sprintf("cold/catch-up %d", i), o)
		parseCtxOutputCost(out, reqs, "local", cc, true, now)
		if i >= 3 {
			break
		}
	}
	o.Offsets = cc.offsets("local", now)
	if d := os.Getenv("TADE_DUMP"); d != "" { // scripts for strace / sh -x
		os.WriteFile(d+".cost", []byte(ctxScriptOpt(reqs, o)), 0o644)
		oc := o
		oc.Cost, oc.CtxOnly = false, true
		os.WriteFile(d+".ctx", []byte(ctxScriptOpt(reqs, oc)), 0o644)
	}
	for i := 0; i < 3; i++ {
		run("warm cost=true", o)
	}
	o.Cost = false
	run("warm cost=false", o)
	o.CtxOnly = true
	for i := 0; i < 2; i++ {
		run("warm ctx-only (agents)", o)
	}
}
