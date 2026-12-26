// Command fakeclaude stands in for Claude Code in the Mac UI test (mac/uitest). It is built as a file
// named "claude" and does only what tade looks at.
//
//	claude remote-control   a server: starts TADE_FAKE_CHILDREN idle children, writes their pids, waits
//	TADE_FAKE_IDLE=1        a conversation outside tade: waits until it is stopped
//	claude [--resume <id>]  an agent in a terminal: echoes its input lines; with --resume it writes the
//	                        session file that tells tade it takes input
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGHUP)
	if len(os.Args) > 1 && os.Args[1] == "remote-control" {
		server(stop)
		return
	}
	if os.Getenv("TADE_FAKE_IDLE") != "" {
		<-stop
		return
	}
	go func() {
		<-stop
		os.Exit(0)
	}()

	sid := ""
	for i, a := range os.Args {
		if a == "--resume" && i+1 < len(os.Args) {
			sid = os.Args[i+1]
		}
	}
	d := os.Getenv("TADE_CLAUDE_SESSIONS")
	// the session file that tells tade the conversation of this process
	writeSession := func(sid string) {
		cwd, _ := os.Getwd()
		j := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"kind":"interactive","entrypoint":"cli","tmux":"a:@1.%%1","status":"idle"}`, os.Getpid(), sid, cwd)
		_ = os.WriteFile(filepath.Join(d, strconv.Itoa(os.Getpid())+".json"), []byte(j), 0o600)
	}
	if sid != "" && d != "" {
		writeSession(sid)
		fmt.Println("Fake Claude, resumed conversation " + sid[:8])
	} else {
		fmt.Println("Fake Claude, ready")
	}
	cwd, _ := os.Getwd()
	fmt.Print("\033]0;✳ " + filepath.Base(cwd) + "\007") // Claude Code names its terminal
	if filepath.Base(cwd) == "billing" {
		fmt.Print("\n Bash command\n   make invoices\n\n Do you want to run this command?\n ❯ 1. Yes\n   2. No, tell Claude what to do instead\n")
	} else if filepath.Base(cwd) == "reports" { // at work: the box and the footer that offers to stop it
		rule := strings.Repeat("─", 40)
		fmt.Print("\n· Working… (esc to interrupt)\n" + rule + "\n❯ \n" + rule + "\n  esc to interrupt\n")
	} else {
		fmt.Println("Type a message and press Return.")
		if sid == "" { // an idle input box, so that tade can tell that nothing runs
			rule := strings.Repeat("─", 40)
			fmt.Print(rule + "\n❯ \n" + rule + "\n  ? for shortcuts\n")
		}
	}
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		l := strings.TrimSpace(in.Text())
		if l == "/clear" && d != "" { // the same process goes on with a new conversation
			writeSession("0000000c-1111-4222-8333-444455556666")
		}
		if l != "" {
			fmt.Println("got: " + l)
		}
	}
	select {}
}

// server is a fake `claude remote-control`.
func server(stop chan os.Signal) {
	n, _ := strconv.Atoi(os.Getenv("TADE_FAKE_CHILDREN"))
	self, _ := os.Executable()
	var kids []*exec.Cmd
	var pids []string
	for i := 0; i < n; i++ {
		c := exec.Command(self, "--print", "--sdk-url", "x")
		c.Args[0] = "claude"
		c.Env = append(os.Environ(), "TADE_FAKE_IDLE=1")
		if c.Start() == nil {
			kids = append(kids, c)
			pids = append(pids, strconv.Itoa(c.Process.Pid))
			go func() { _ = c.Wait() }()
		}
	}
	if f := os.Getenv("TADE_FAKE_PIDS"); f != "" {
		_ = os.WriteFile(f+".tmp", []byte(strings.Join(pids, " ")), 0o600)
		_ = os.Rename(f+".tmp", f)
	}
	fmt.Println("Fake remote control is on.")
	<-stop
	for _, c := range kids {
		_ = c.Process.Signal(syscall.SIGTERM)
	}
}
