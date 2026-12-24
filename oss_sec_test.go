package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// ---------- OSS-9 ----------

func TestOSSVaultRejectsBadNames(t *testing.T) {
	t.Setenv("TADE_VAULT_PASS", "p")
	dir := t.TempDir()
	log := filepath.Join(dir, "called")
	ossFakeSecurity(t, dir, "#!/bin/sh\ncat >/dev/null\necho x >> "+log+"\n")
	bad := []Secret{
		{Name: "a -w evil", Env: "K"}, {Name: "a\nadd-generic-password", Env: "K"}, {Name: `a"b`, Env: "K"},
		{Name: "__index__", Env: "K"}, {Name: "-a", Env: "K"}, {Name: "", Env: "K"}, {Name: strings.Repeat("a", 65), Env: "K"},
		{Name: "ok", Env: ""}, {Name: "ok", Env: "1K"}, {Name: "ok", Env: "A=B"}, {Name: "ok", Env: "A B"},
	}
	fv := &fileVault{path: filepath.Join(dir, "vault.enc")}
	kv := &keychainVault{service: "tade-test"}
	for _, s := range bad {
		s.Value = "v"
		for _, v := range []Vault{fv, kv} {
			if err := v.Set(s); err == nil {
				t.Errorf("%T accepted name=%q env=%q", v, s.Name, s.Env)
			}
		}
	}
	for _, p := range []string{fv.path, log} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("something was stored or security was run: %s", p)
		}
	}
	if err := fv.Set(Secret{Name: "A.b_c-9" + strings.Repeat("a", 57), Env: "_X9", Value: "v"}); err != nil {
		t.Fatal(err)
	}
}

func ossFakeSecurity(t *testing.T, dir, script string) {
	p := filepath.Join(dir, "security")
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := securityBin
	securityBin = p
	t.Cleanup(func() { securityBin = old })
}

func TestOSSKeychainReadBack(t *testing.T) {
	// a fake `security` that keeps one file per account; with $KEEP set it silently drops writes
	dir := t.TempDir()
	ossFakeSecurity(t, dir, `#!/bin/sh
d=`+dir+`
if [ "$1" = -i ]; then read -r cmd u s svc a acct w val; [ -f "$d/drop" ] || printf '%s\n' "$val" > "$d/item.$acct"; exit 0; fi
[ -f "$d/item.$5" ] || exit 44
cat "$d/item.$5"
`)
	kv := &keychainVault{service: "tade-test"}
	s := Secret{Name: "one", Env: "K", Agents: []string{"claude"}, Value: "v1"}
	if err := kv.Set(s); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "drop"), nil, 0o600)
	s.Value = "v2"
	if err := kv.Set(s); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("a write that did not stick must be an error: %v", err)
	}
	s.Name = "two"
	if err := kv.Set(s); err == nil {
		t.Fatal("a missing item after a write must be an error")
	}
}

// ---------- OSS-10 ----------

func TestOSSStrictRemovesNewKeys(t *testing.T) {
	keys := []string{"CURSOR_API_KEY", "MOONSHOT_API_KEY", "KIMI_API_KEY", "OPENROUTER_API_KEY", "COPILOT_GITHUB_TOKEN", "GOOGLE_GENERATIVE_AI_API_KEY"}
	base := []string{"KEEP=1"}
	for _, k := range keys {
		base = append(base, k+"=x")
	}
	if got := agentEnv(base, "claude", nil, true); len(got) != 1 || got[0] != "KEEP=1" {
		t.Fatalf("strict: %v", got)
	}
	if got := agentEnv(base, "claude", nil, false); len(got) != len(base) {
		t.Fatalf("not strict: %v", got)
	}
}

// ---------- OSS-11 ----------

func ossShells() []string {
	var out []string
	for _, s := range []string{"sh", "bash", "dash", "zsh"} {
		if _, err := exec.LookPath(s); err == nil {
			out = append(out, s)
		}
	}
	return out
}

type ossCtxEnv struct {
	home, tmp, bin, seen, script string
	env                          []string
}

// ossCtx builds a host with a claude, a codex and an agy pane, so every temporary file of the script is used.
// The fake sqlite3 runs late in the script: it records what is in TMPDIR then, and sleeps when asked to.
func ossCtx(t *testing.T) *ossCtxEnv {
	e := &ossCtxEnv{home: t.TempDir(), tmp: t.TempDir(), bin: t.TempDir()}
	e.seen = filepath.Join(e.bin, "seen")
	write := func(p, s string, mode os.FileMode) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	sid := "11111111-0000-0000-0000-000000000000"
	write(filepath.Join(e.home, ".claude", "projects", "-w", sid+".jsonl"),
		`{"type":"assistant","timestamp":"2020-01-01T00:00:00.000Z","requestId":"r","message":{"id":"msg_1","model":"claude-x","usage":{"input_tokens":1000,"output_tokens":1,"cache_read_input_tokens":19000,"cache_creation_input_tokens":0}}}`+"\n", 0o644)
	write(filepath.Join(e.home, ".claude", "sessions", "11.json"), `{"sessionId":"`+sid+`"}`, 0o644)
	write(filepath.Join(e.home, ".claude.json"), "{}\n", 0o644)
	write(filepath.Join(e.home, ".codex", "sessions", "rollout-a.jsonl"), `{"type":"session_meta","payload":{"cwd":"/w"}}`+"\n", 0o644)
	write(filepath.Join(e.home, ".gemini", "antigravity-cli", "conversations", "c.db"), "x", 0o644)
	write(filepath.Join(e.bin, "ps"), "#!/bin/sh\ncase \"$*\" in *pid=,etime=*) echo '11 01:00';; *etime*) echo 01:00;; *) printf '10 1 zsh\\n11 10 claude\\n20 1 codex\\n30 1 agy\\n';; esac\n", 0o755)
	write(filepath.Join(e.bin, "lsof"), "#!/bin/sh\nexit 1\n", 0o755)
	write(filepath.Join(e.bin, "sqlite3"), `#!/bin/sh
ls -ld "$TMPDIR"/* "$TMPDIR"/.[!.]* "$TMPDIR"/*/* > `+e.seen+` 2>/dev/null
[ -z "$OSS_SLEEP" ] || { : > `+e.seen+`.ready; sleep 1; }
echo 0
`, 0o755)
	e.script = ctxScript([]ctxReq{{0, "claude", "/w", 10}, {1, "codex", "/w", 20}, {2, "agy", "/w", 30}})
	e.env = append(os.Environ(), "HOME="+e.home, "CLAUDE_CONFIG_DIR=", "TADE_TD="+e.home, "TMPDIR="+e.tmp, "PATH="+e.bin+":"+os.Getenv("PATH"))
	return e
}

func (e *ossCtxEnv) left(t *testing.T) []string {
	es, err := os.ReadDir(e.tmp)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range es {
		out = append(out, x.Name())
	}
	return out
}

func TestOSSCtxTempFiles(t *testing.T) {
	for _, sh := range ossShells() {
		t.Run(sh, func(t *testing.T) {
			e := ossCtx(t)
			// plant a symlink on every name the old script used ($$ survives exec)
			victim := filepath.Join(e.home, "victim")
			os.WriteFile(victim, []byte("precious"), 0o600)
			plant := `for n in off agy cr cr.et cx cl al ag ae cj cs cs.w; do ln -s "$1" "$TMPDIR/.tade-$n.$$"; done; exec "$2" -c "$3"`
			c := exec.Command("sh", "-c", plant, "sh", victim, sh, e.script)
			c.Env = e.env
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatal(err, string(out))
			}
			for _, w := range []string{"@@SRC session 11", "@@SRC cwd 20", "@@SRC session 30"} {
				if !strings.Contains(string(out), w) {
					t.Fatalf("script did not work: no %q\n%s", w, out)
				}
			}
			if b, _ := os.ReadFile(victim); string(b) != "precious" {
				t.Fatalf("a predictable name was written through a symlink: %q", b)
			}
			// during the run: one private directory and nothing else of ours
			seen, _ := os.ReadFile(e.seen)
			var dirs, files int
			for _, l := range strings.Split(string(seen), "\n") {
				f := strings.Fields(l)
				if len(f) == 0 || strings.HasPrefix(f[0], "l") { // the planted links
					continue
				}
				switch {
				case strings.HasPrefix(f[0], "drwx------") && strings.Contains(l, e.tmp+"/tade."):
					dirs++
				case strings.Contains(l, e.tmp+"/tade."):
					files++
				default:
					t.Fatalf("unexpected entry in TMPDIR: %s", l)
				}
			}
			if dirs != 1 || files == 0 {
				t.Fatalf("want one 0700 directory holding the files, got %d dirs %d files:\n%s", dirs, files, seen)
			}
			for _, n := range e.left(t) {
				if !strings.HasPrefix(n, ".tade-") { // only the links the test planted remain
					t.Fatalf("left behind: %v", e.left(t))
				}
			}
			if _, err := os.Stat(e.home); err != nil {
				t.Fatal("an inherited TADE_TD was removed")
			}
		})
	}
}

func TestOSSCtxCleanupOnSignal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals")
	}
	for _, sh := range ossShells() {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT} {
			t.Run(sh+"/"+sig.String(), func(t *testing.T) {
				e := ossCtx(t)
				c := exec.Command(sh, "-c", e.script)
				c.Env = append(e.env, "OSS_SLEEP=1")
				if err := c.Start(); err != nil {
					t.Fatal(err)
				}
				for i := 0; ; i++ {
					if _, err := os.Stat(e.seen + ".ready"); err == nil {
						break
					}
					if i > 500 {
						c.Process.Kill()
						t.Fatal("script never reached sqlite3")
					}
					time.Sleep(10 * time.Millisecond)
				}
				if len(e.left(t)) == 0 {
					t.Fatal("nothing in TMPDIR while running")
				}
				c.Process.Signal(sig)
				if err := c.Wait(); err == nil {
					t.Fatal("the signal must end the script")
				}
				if l := e.left(t); len(l) != 0 {
					t.Fatalf("left behind after %v: %v", sig, l)
				}
			})
		}
	}
}

func TestOSSCtxMktempFails(t *testing.T) {
	for _, sh := range ossShells() {
		t.Run(sh, func(t *testing.T) {
			e := ossCtx(t)
			os.WriteFile(filepath.Join(e.bin, "mktemp"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
			c := exec.Command(sh, "-c", e.script)
			c.Env = e.env
			out, err := c.Output()
			if err == nil || len(out) != 0 {
				t.Fatalf("must stop: err=%v out=%q", err, out)
			}
			if l := e.left(t); len(l) != 0 {
				t.Fatalf("wrote without a temporary directory: %v", l)
			}
			if _, err := os.Stat(e.seen); err == nil {
				t.Fatal("the script went on after mktemp failed")
			}
		})
	}
}
