package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func gate(t *testing.T, env string) (bool, string) {
	t.Helper()
	cmd := exec.Command("sh", "../ci.sh", "gate")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, strings.Fields(env)...)
	out, err := cmd.CombinedOutput()
	return err == nil, string(out)
}

func TestCIGate(t *testing.T) {
	const ready = "EVENT=pull_request DRAFT=false RULES=success LINUX=success MAC=skipped MAC_NEEDED=false SCOPE=all"
	for _, c := range []struct {
		env  string // later settings win
		pass bool
		say  string
	}{
		{ready, true, "gate: ok"},
		{ready + " MAC=success MAC_NEEDED=true", true, "gate: ok"},
		{ready + " EVENT=push DRAFT=", true, "gate: ok"},
		{ready + " EVENT=workflow_dispatch DRAFT=", true, "gate: ok"},
		{ready + " SCOPE=docs", true, "gate: ok"},
		{ready + " SCOPE=mac MAC=success MAC_NEEDED=true", true, "gate: ok"},
		{ready + " SCOPE=mac", false, "contradicts"},
		{ready + " SCOPE=docs MAC=success MAC_NEEDED=true", false, "contradicts"},
		{ready + " SCOPE=", false, "not known"},
		{ready + " SCOPE=docs LINUX=skipped", false, "linux tests: skipped"},
		{ready + " DRAFT=true LINUX=skipped", false, "draft: full tests not run"},
		{ready + " DRAFT=true", false, "draft: full tests not run"},
		{ready + " DRAFT=", false, "draft state unknown"},
		{ready + " RULES=failure LINUX=skipped", false, "rules: failure"},
		{ready + " LINUX=skipped", false, "linux tests: skipped"},
		{ready + " LINUX=failure", false, "linux tests: failure"},
		{ready + " LINUX=cancelled", false, "linux tests: cancelled"},
		{ready + " MAC_NEEDED=true", false, "Mac app build: skipped"},
		{ready + " MAC_NEEDED=true MAC=failure", false, "Mac app build: failure"},
		{ready + " MAC=failure", false, "Mac app build: failure"},
		{ready + " MAC_NEEDED=", false, "not known"},
		{ready + " EVENT=push LINUX=skipped", false, "linux tests: skipped"},
		{"", false, "unknown event"},
	} {
		if ok, out := gate(t, c.env); ok != c.pass || !strings.Contains(out, c.say) {
			t.Errorf("%s:\n got pass=%v %q, want pass=%v %q", c.env, ok, out, c.pass, c.say)
		}
	}
}

// The workflow keeps the two properties the gate depends on: it waits for every job and always
// runs, and no `run:` script has GitHub text substituted into it.
func TestCIWorkflowShape(t *testing.T) {
	b, err := os.ReadFile("../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	_, jobs, _ := strings.Cut(s, "\njobs:\n")
	needs := regexp.MustCompile(`(?m)^  gate:\n(?:    .*\n)*?    needs: \[(.*)\]`).FindStringSubmatch(jobs)
	if needs == nil || !regexp.MustCompile(`(?m)^  gate:\n(?:    .*\n)*?    if: always\(\)`).MatchString(jobs) {
		t.Fatal("the gate job needs `needs: [...]` and `if: always()`")
	}
	for _, m := range regexp.MustCompile(`(?m)^  ([A-Za-z0-9_-]+):$`).FindAllStringSubmatch(jobs, -1) {
		if m[1] != "gate" && !strings.Contains(", "+needs[1]+",", ", "+m[1]+",") {
			t.Errorf("job %q is not in gate's needs", m[1])
		}
	}
	for _, f := range []string{"../.github/workflows/ci.yml", "../.github/workflows/release.yml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		block := -1 // indentation of an open `run: |`
		for i, l := range strings.Split(string(b), "\n") {
			indent := len(l) - len(strings.TrimLeft(l, " -"))
			if block >= 0 && strings.TrimSpace(l) != "" && indent <= block {
				block = -1
			}
			_, after, isRun := strings.Cut(l, "run:")
			if isRun && strings.HasPrefix(strings.TrimSpace(after), "|") {
				block = indent
			}
			if (isRun || block >= 0) && strings.Contains(l, "${{") {
				t.Errorf("%s:%d: pass the value through env: instead of putting ${{ }} into the script", f, i+1)
			}
		}
	}
}
