package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Secret is one credential plus its access policy. The policy is stored encrypted
// together with the value, so it cannot be widened by editing a plain file.
type Secret struct {
	Name   string   `json:"name"`
	Env    string   `json:"env"`    // env var the agent receives, e.g. ANTHROPIC_API_KEY
	Agents []string `json:"agents"` // agent kinds allowed to receive it, e.g. ["claude"]
	Value  string   `json:"value"`
}

func (s Secret) Allows(kind string) bool {
	for _, a := range s.Agents {
		if a == kind || a == "*" {
			return true
		}
	}
	return false
}

var (
	secretNameRe = lazyRe(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	secretEnvRe  = lazyRe(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// validSecret is checked before anything is stored: the name becomes part of a `security -i` command line.
func validSecret(s Secret) error {
	if !secretNameRe().MatchString(s.Name) {
		return fmt.Errorf("vault: invalid name %q (letters, digits, _ . - ; starts with a letter or digit; at most 64)", s.Name)
	}
	if !secretEnvRe().MatchString(s.Env) {
		return fmt.Errorf("vault: invalid variable name %q (letters, digits, _ ; not starting with a digit)", s.Env)
	}
	return nil
}

type Vault interface {
	List() ([]Secret, error) // full secrets, values included
	Set(Secret) error
	Del(name string) error
	Kind() string
}

func openVault() Vault {
	if os.Getenv("TADE_VAULT") == "file" || runtime.GOOS != "darwin" {
		return &fileVault{path: filepath.Join(homeDir(), "vault.enc")}
	}
	return &keychainVault{service: "tade-vault"}
}

// knownKeyEnvs are scrubbed from agents in strict mode unless the vault grants them.
var knownKeyEnvs = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", "CODEX_API_KEY", "XAI_API_KEY",
	"GROK_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY", "META_API_KEY", "MUSE_API_KEY",
	"CURSOR_API_KEY", "MOONSHOT_API_KEY", "KIMI_API_KEY", "OPENROUTER_API_KEY", "COPILOT_GITHUB_TOKEN", "GOOGLE_GENERATIVE_AI_API_KEY"}

// agentEnv computes the environment for an agent: grants its secrets, strips everyone else's.
func agentEnv(base []string, kind string, secrets []Secret, strict bool) []string {
	deny := map[string]bool{"TADE_VAULT_PASS": true}
	if strict {
		for _, k := range knownKeyEnvs {
			deny[k] = true
		}
	}
	grant := map[string]string{}
	for _, s := range secrets {
		if s.Allows(kind) {
			grant[s.Env] = s.Value
		} else {
			deny[s.Env] = true
		}
	}
	var env []string
	for _, e := range base {
		k := e
		if i := strings.IndexByte(e, '='); i >= 0 {
			k = e[:i]
		}
		if _, g := grant[k]; g || deny[k] {
			continue
		}
		env = append(env, e)
	}
	for k, v := range grant {
		env = append(env, k+"="+v)
	}
	return env
}

// ---------- macOS Keychain backend (uses /usr/bin/security; secrets never touch argv) ----------

type keychainVault struct{ service string }

func (k *keychainVault) Kind() string { return "macOS Keychain (service " + k.service + ")" }

// securityBin is a variable only so tests can put a fake in its place.
var securityBin = "/usr/bin/security"

func (k *keychainVault) securityStdin(cmdline string) error {
	c := exec.Command(securityBin, "-i")
	c.Stdin = strings.NewReader(cmdline + "\n")
	out, err := c.CombinedOutput()
	if err != nil || bytes.Contains(out, []byte("error")) {
		return fmt.Errorf("keychain: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (k *keychainVault) get(acct string) (string, error) {
	out, err := exec.Command(securityBin, "find-generic-password", "-s", k.service, "-a", acct, "-w").Output()
	if err != nil {
		return "", err
	}
	b, err := hex.DecodeString(strings.TrimSpace(string(out)))
	return string(b), err
}

func (k *keychainVault) put(acct, val string) error {
	// hex keeps the value free of quotes; it is passed on stdin, so `ps` never sees it.
	if err := k.securityStdin(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s", k.service, acct, hex.EncodeToString([]byte(val)))); err != nil {
		return err
	}
	// `security -i` can exit 0 without storing (or store a truncated value): read it back.
	got, err := k.get(acct)
	if err != nil {
		return fmt.Errorf("keychain: cannot read %q back after writing it: %v", acct, err)
	}
	if got != val {
		return fmt.Errorf("keychain: %q read back differs from what was written", acct)
	}
	return nil
}

func (k *keychainVault) index() []string {
	s, err := k.get("__index__")
	if err != nil {
		return nil
	}
	var names []string
	_ = json.Unmarshal([]byte(s), &names)
	return names
}

func (k *keychainVault) List() ([]Secret, error) {
	var out []Secret
	for _, n := range k.index() {
		v, err := k.get(n)
		if err != nil {
			continue
		}
		var s Secret
		if json.Unmarshal([]byte(v), &s) == nil {
			out = append(out, s)
		}
	}
	return out, nil
}

func (k *keychainVault) Set(s Secret) error {
	if err := validSecret(s); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	if err := k.put(s.Name, string(b)); err != nil {
		return err
	}
	names := k.index()
	for _, n := range names {
		if n == s.Name {
			return nil
		}
	}
	ib, _ := json.Marshal(append(names, s.Name))
	return k.put("__index__", string(ib))
}

func (k *keychainVault) Del(name string) error {
	_ = exec.Command(securityBin, "delete-generic-password", "-s", k.service, "-a", name).Run()
	var keep []string
	for _, n := range k.index() {
		if n != name {
			keep = append(keep, n)
		}
	}
	ib, _ := json.Marshal(keep)
	return k.put("__index__", string(ib))
}

// ---------- encrypted file backend: AES-256-GCM, key = PBKDF2-SHA256(passphrase, 600k rounds) ----------

type fileVault struct{ path string }

type sealed struct {
	Salt  []byte `json:"salt"`
	Nonce []byte `json:"nonce"`
	CT    []byte `json:"ct"`
}

const pbkdfRounds = 600_000

func (f *fileVault) Kind() string {
	return "encrypted file " + f.path + " (AES-256-GCM, PBKDF2-SHA256)"
}

func vaultPass() (string, error) {
	if p := os.Getenv("TADE_VAULT_PASS"); p != "" {
		return p, nil
	}
	p, err := readSecretTTY("vault passphrase: ")
	if err != nil || p == "" {
		return "", errors.New("vault passphrase required (set TADE_VAULT_PASS or run in a terminal)")
	}
	return p, nil
}

func gcmFor(pass string, salt []byte) (cipher.AEAD, error) {
	key, err := pbkdf2.Key(sha256.New, pass, salt, pbkdfRounds, 32)
	if err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

func (f *fileVault) load() ([]Secret, string, error) {
	b, err := os.ReadFile(f.path)
	if os.IsNotExist(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	pass, err := vaultPass()
	if err != nil {
		return nil, "", err
	}
	var s sealed
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, "", err
	}
	g, err := gcmFor(pass, s.Salt)
	if err != nil {
		return nil, "", err
	}
	pt, err := g.Open(nil, s.Nonce, s.CT, []byte("tade-vault-v1"))
	if err != nil {
		return nil, "", errors.New("vault: wrong passphrase or tampered file")
	}
	var out []Secret
	err = json.Unmarshal(pt, &out)
	return out, pass, err
}

func (f *fileVault) save(secrets []Secret, pass string) error {
	if pass == "" {
		var err error
		if pass, err = vaultPass(); err != nil {
			return err
		}
	}
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(nonce)
	g, err := gcmFor(pass, salt)
	if err != nil {
		return err
	}
	pt, _ := json.Marshal(secrets)
	b, _ := json.Marshal(sealed{Salt: salt, Nonce: nonce, CT: g.Seal(nil, nonce, pt, []byte("tade-vault-v1"))})
	_ = os.MkdirAll(filepath.Dir(f.path), 0o700)
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, f.path)
}

func (f *fileVault) List() ([]Secret, error) {
	s, _, err := f.load()
	return s, err
}

func (f *fileVault) Set(n Secret) error {
	if err := validSecret(n); err != nil {
		return err
	}
	ss, pass, err := f.load()
	if err != nil {
		return err
	}
	out := []Secret{n}
	for _, s := range ss {
		if s.Name != n.Name {
			out = append(out, s)
		}
	}
	return f.save(out, pass)
}

func (f *fileVault) Del(name string) error {
	ss, pass, err := f.load()
	if err != nil {
		return err
	}
	var out []Secret
	for _, s := range ss {
		if s.Name != name {
			out = append(out, s)
		}
	}
	return f.save(out, pass)
}

// readSecretTTY reads a line from the terminal with echo off.
func readSecretTTY(prompt string) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer tty.Close()
	fmt.Fprint(tty, prompt)
	stty(tty, "-echo")
	defer func() { stty(tty, "echo"); fmt.Fprintln(tty) }()
	var buf [1]byte
	var line []byte
	for {
		n, err := tty.Read(buf[:])
		if err != nil || n == 0 || buf[0] == '\n' || buf[0] == '\r' {
			break
		}
		line = append(line, buf[0])
	}
	return string(line), nil
}

func stty(tty *os.File, args ...string) string {
	c := exec.Command("stty", args...)
	c.Stdin = tty
	out, _ := c.Output()
	return strings.TrimSpace(string(out))
}

func mask(v string) string {
	if len(v) <= 8 {
		return "****"
	}
	return v[:4] + "…" + v[len(v)-2:]
}
