// standin: a fake Claude Code used by the benchmark. Built as a binary named "claude".
// SIGUSR1 = show a permission prompt, SIGUSR2 = idle prompt box, SIGALRM = start printing a line every 100 ms,
// SIGHUP = think: redraw only the spinner and the input box every 100 ms, like a working Claude Code (M4b).
// Typed characters are echoed in the input box.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

var (
	cols  = 100
	drawn int // lines of the live area (box or prompt) currently on screen
	input []rune
	mode  = "idle"
	n     int
)

func size() {
	var ws struct{ r, c, x, y uint16 }
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, 1, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); e == 0 && ws.c > 20 {
		cols = int(ws.c)
	}
}

func area() []string {
	rule := strings.Repeat("─", cols-1)
	switch mode {
	case "prompt":
		return []string{rule, " Bash command", "", "   rm -rf build", "   Remove the build directory", "",
			" Do you want to proceed?", " ❯ 1. Yes", "   2. Yes, and don't ask again for rm commands in this project",
			"   3. No, and tell Claude what to do differently (esc)", "", " Esc to cancel · Tab to amend"}
	case "busy":
		return []string{fmt.Sprintf("✽ Working… (%ds · esc to interrupt)", n/10), "", rule, "❯ " + string(input), rule, "  esc to interrupt"}
	case "think":
		return []string{fmt.Sprintf("%c Working… (%ds · esc to interrupt)", []rune("·✢✳✶✻✽")[n%6], n/10), "", rule, "❯ " + string(input), rule,
			"  ⏵⏵ accept edits on (shift+tab to cycle) · esc to interrupt"}
	}
	return []string{rule, "❯ " + string(input), rule, "  ? for shortcuts"}
}

// redraw rewrites the live area the way Claude Code does: up, clear, print (optionally after new transcript lines).
func redraw(transcript ...string) {
	var b strings.Builder
	b.WriteString("\r")
	if drawn > 1 {
		fmt.Fprintf(&b, "\x1b[%dA", drawn-1)
	}
	b.WriteString("\x1b[J")
	for _, l := range transcript {
		b.WriteString(l + "\r\n")
	}
	a := area()
	b.WriteString(strings.Join(a, "\r\n"))
	drawn = len(a)
	os.Stdout.WriteString(b.String())
}

func main() {
	c := exec.Command("stty", "raw", "-echo")
	c.Stdin = os.Stdin
	_ = c.Run()
	sig := make(chan os.Signal, 16)
	signal.Notify(sig, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGALRM, syscall.SIGWINCH, syscall.SIGHUP)
	size()
	os.Stdout.WriteString("\x1b]0;✳ Claude Code\x07\x1b[2J\x1b[H")
	redraw("⏺ Ready.", "")
	if d := os.Getenv("BENCH_CTL"); d != "" {
		_ = os.WriteFile(filepath.Join(d, fmt.Sprint(os.Getpid())), []byte(os.Getenv("TADE_NAME")+"|"+os.Getenv("HERDR_PANE_ID")+"|"+os.Getenv("TMUX_PANE")), 0o600)
	}
	keys := make(chan []byte, 64)
	go func() {
		buf := make([]byte, 256)
		for {
			k, err := os.Stdin.Read(buf)
			if err != nil {
				os.Exit(0)
			}
			keys <- append([]byte(nil), buf[:k]...)
		}
	}()
	var tick <-chan time.Time
	for {
		select {
		case k := <-keys:
			// keep only printable runes; escape sequences (focus, replies) are ignored
			if len(k) > 0 && k[0] == 0x1b {
				continue
			}
			for len(k) > 0 {
				r, s := utf8.DecodeRune(k)
				k = k[s:]
				if r >= 0x20 && r != 0x7f && r != utf8.RuneError {
					if len(input) >= 20 {
						input = input[:0]
					}
					input = append(input, r)
				}
			}
			redraw()
		case s := <-sig:
			switch s {
			case syscall.SIGUSR1:
				mode, tick = "prompt", nil
				redraw()
			case syscall.SIGUSR2:
				mode, tick = "idle", nil
				os.Stdout.WriteString("\x1b]0;✳ Claude Code\x07")
				redraw()
			case syscall.SIGALRM:
				mode, tick = "busy", time.NewTicker(100*time.Millisecond).C
				redraw()
			case syscall.SIGHUP:
				mode, tick = "think", time.NewTicker(100*time.Millisecond).C
				redraw()
			case syscall.SIGWINCH:
				size()
				os.Stdout.WriteString("\x1b[2J\x1b[H")
				drawn = 0
				redraw("⏺ Ready.", "")
			}
		case <-tick:
			n++
			os.Stdout.WriteString(fmt.Sprintf("\x1b]0;%c Working\x07", []rune("⠂⠐")[n/5%2]))
			if mode == "think" {
				redraw()
				continue
			}
			redraw(fmt.Sprintf("⏺ step %d: reading file_%d.go", n, n))
		}
	}
}
