package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// secretsFor loads the vault only when one exists, so agents without secrets start instantly.
func secretsFor() []Secret {
	v := openVault()
	if fv, ok := v.(*fileVault); ok {
		if _, err := os.Stat(fv.path); err != nil {
			return nil
		}
	}
	ss, err := v.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tade vault:", err)
		return nil
	}
	return ss
}

func strictMode() bool { return os.Getenv("TADE_VAULT_STRICT") == "1" }

// runAgent runs argv with the vault-filtered environment. Output goes to out (and logFile).
func runAgent(kind string, argv []string, dir string, stdin io.Reader, out io.Writer, logFile string) (int, error) {
	if len(argv) == 0 {
		return 2, fmt.Errorf("no headless command configured for %q (set agents.%s.headless in ~/.tade/config.json)", kind, kind)
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Dir = dir
	c.Env = agentEnv(os.Environ(), kind, secretsFor(), strictMode())
	c.Stdin = stdin
	w := out
	if logFile != "" {
		_ = os.MkdirAll(filepath.Dir(logFile), 0o700)
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return 2, err
		}
		defer f.Close()
		w = io.MultiWriter(out, f)
	}
	c.Stdout, c.Stderr = w, w
	err := c.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 127, err
	}
	return 0, nil
}

// cmdExec is the in-pane wrapper: inject secrets, then become the agent (or tee to a log).
func cmdExec(args []string) int {
	var kind, logFile string
	i := 0
	for ; i < len(args); i++ {
		switch args[i] {
		case "--agent":
			i++
			kind = args[i]
		case "--log":
			i++
			logFile = args[i]
		case "--":
			i++
			goto done
		}
	}
done:
	argv := args[i:]
	if len(argv) == 0 {
		fmt.Fprintln(os.Stderr, "tade _exec: no command")
		return 2
	}
	if logFile == "" {
		path, err := exec.LookPath(argv[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "tade: %s not found on PATH (install it or edit %s)\n", argv[0], configPath())
			return 127
		}
		env := agentEnv(os.Environ(), kind, secretsFor(), strictMode())
		err = syscall.Exec(path, argv, env)
		fmt.Fprintln(os.Stderr, "tade exec:", err)
		return 126
	}
	start := time.Now()
	code, err := runAgent(kind, argv, "", os.Stdin, os.Stdout, logFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "tade:", err)
	}
	fmt.Printf("\n\x1b[2m── exit %d · %s · log %s\x1b[0m\n", code, time.Since(start).Round(time.Second), logFile)
	return code
}

func logDir() string { return filepath.Join(homeDir(), "logs") }

func stamp() string { return time.Now().Format("20060102-150405") }

// flowYolo: dev and ops must act without asking; the planner only if its role says so.
func flowYolo(role string, yolo bool) bool { return yolo || role != "planner" }

func warnFlowSkips(cfg Config) {
	var kinds []string
	for _, role := range []string{"planner", "dev", "ops"} {
		if kind, _, _, yolo, err := cfg.Resolve(role, ""); err == nil && flowYolo(role, yolo) {
			kinds = append(kinds, kind)
		}
	}
	warnSkips(cfg, "flow", kinds...)
}

// runFlow: planner writes a spec, dev implements it, ops commits. Each hand-off also goes on the bus.
func runFlow(cfg Config, dir, goal string, out io.Writer) int {
	id := stamp()
	fdir := filepath.Join(homeDir(), "flows", id)
	_ = os.MkdirAll(fdir, 0o700)
	warnFlowSkips(cfg)
	stage := func(role, prompt, file string) (string, int) {
		kind, model, _, yolo, err := cfg.Resolve(role, "")
		if err != nil {
			fmt.Fprintln(out, err)
			return "", 2
		}
		fmt.Fprintf(out, "\n\x1b[1;38;5;39m▶ %s\x1b[0m  (%s %s)\n", role, kind, model)
		var buf bytes.Buffer
		code, err := runAgent(kind, cfg.HeadlessArgv(kind, prompt, model, false, flowYolo(role, yolo)), dir, nil,
			io.MultiWriter(out, &buf), filepath.Join(fdir, file))
		if err != nil {
			fmt.Fprintln(out, err)
		}
		return buf.String(), code
	}
	_, _ = send("flow", "planner", goal)
	spec, code := stage("planner", "You are the planner. Write a concise implementation spec with numbered acceptance criteria and a test plan for this goal. Output markdown only.\n\nGOAL: "+goal, "spec.md")
	if code != 0 {
		return code
	}
	_, _ = send("planner", "dev", "spec ready: "+filepath.Join(fdir, "spec.md"))
	_, code = stage("dev", "You are the developer. Implement the following spec in the current directory and make its tests pass. Do not commit.\n\n"+spec, "dev.log")
	if code != 0 {
		return code
	}
	_, _ = send("dev", "ops", "implementation done in "+dir)
	_, code = stage("ops", "You are ops. In this git repo: show `git status`, stage all changes produced for this goal, and commit with a clear conventional-commit message. Do not push. Goal: "+goal, "ops.log")
	_, _ = send("ops", "you", fmt.Sprintf("flow %s finished with exit %d (%s)", id, code, fdir))
	fmt.Fprintf(out, "\n\x1b[2mflow %s · artifacts in %s\x1b[0m\n", id, fdir)
	return code
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
