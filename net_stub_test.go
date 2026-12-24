//go:build !tadenet

package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The default binary must not link net/http (sidebar RSS budget, AC2/AC29).
func TestDefaultBuildHasNoNetHTTP(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not on PATH")
	}
	out, err := exec.Command(gobin, "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Skipf("go list failed: %v: %s", err, out)
	}
	for _, p := range strings.Fields(string(out)) {
		if p == "net/http" || p == "net/url" || p == "net" {
			t.Fatalf("default build depends on %s; keep it behind -tags tadenet", p)
		}
	}
}

func TestNetStubMissingBinaryPrintsInstallMessage(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no tade-net on PATH; none next to the test binary
	if findNetBinary() != "" {
		t.Skip("tade-net found next to the test executable")
	}
	r, w, _ := os.Pipe()
	old := os.Stderr
	os.Stderr = w
	code := cmdWeb(Config{}, flags{})
	w.Close()
	os.Stderr = old
	buf := make([]byte, 4096)
	n, _ := r.Read(buf)
	msg := string(buf[:n])
	if code == 0 || !strings.Contains(msg, "tade-net") || !strings.Contains(msg, "install.sh") {
		t.Fatalf("code=%d msg=%q", code, msg)
	}
}
