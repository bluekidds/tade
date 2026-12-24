//go:build !tadenet

package main

// `tade web` and `tade bridge` need net/http, which would double the binary and the sidebar's
// resident memory. They live in a separate build (-tags tadenet, installed as tade-net); this
// stub hands the command over to that sibling binary so the main binary stays small.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

const netInstallMsg = "tade: this command needs the tade-net binary, which was not found next to tade or on PATH.\n" +
	"  install it with:  sh install.sh   (installs tade and tade-net)\n" +
	"  or build it with: go build -tags tadenet -o tade-net .   (then put it on PATH next to tade)\n"

// findNetBinary looks for tade-net next to the running executable, then on PATH.
func findNetBinary() string {
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "tade-net")
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	if p, err := exec.LookPath("tade-net"); err == nil {
		return p
	}
	return ""
}

func execNet(sub string) int {
	bin := findNetBinary()
	if bin == "" {
		fmt.Fprint(os.Stderr, netInstallMsg)
		return 1
	}
	args := append([]string{"tade-net"}, os.Args[1:]...)
	if err := syscall.Exec(bin, args, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "tade: cannot run %s %s: %v\n", bin, sub, err)
	}
	return 1
}

func cmdWeb(cfg Config, f flags) int    { return execNet("web") }
func cmdBridge(cfg Config, f flags) int { return execNet("bridge") }
