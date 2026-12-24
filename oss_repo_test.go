package main

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The checks of OSS-13 are generic: they know the shapes of personal data, not anybody's names.
// Names of people, hosts, projects and folders have no shape, so a reviewer has to look for those.

var (
	// Made-up user names that the tree uses in home paths.
	ossHomeUsers = map[string]bool{"x": true, "u": true, "dev": true, "Dev": true, "code": true}
	// Name endings that are reserved, or not real top-level domains (used for made-up ssh hosts).
	ossMailDomains = []string{"example.com", "example.org", "example.net", "example", "test", "invalid", "localhost", "local", "tail", "tailnet"}
)

type ossRule struct {
	kind   string
	expr   string
	madeUp func(m []string) bool // the match and its groups; nil: every match counts
}

var ossRules = []ossRule{
	{"e-mail address", `([A-Za-z0-9._%+-]+)@([A-Za-z0-9.-]+\.[A-Za-z]{2,})`, func(m []string) bool {
		user, domain := strings.ToLower(m[1]), strings.ToLower(m[2])
		if user == "git" || user == "noreply" || user == "no-reply" || strings.HasSuffix(domain, "noreply.github.com") {
			return true
		}
		for _, d := range ossMailDomains {
			if domain == d || strings.HasSuffix(domain, "."+d) {
				return true
			}
		}
		return false
	}},
	{"home path", `(?:/Users|/home)/([\p{L}\p{N}_][\p{L}\p{N}_.-]*)`, func(m []string) bool {
		return ossHomeUsers[strings.TrimRight(m[1], ".")]
	}},
	// Made-up cloud session ids start with TEST after the version number.
	{"cloud session id", `(?:session|cse)_01([A-Za-z0-9]{20,})`, func(m []string) bool {
		return strings.HasPrefix(m[1], "TEST")
	}},
	{"private key", `-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`, nil},
	{"API key", `\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,}` +
		`|\bgh[pousr]_[A-Za-z0-9]{36,}` +
		`|\bgithub_pat_[A-Za-z0-9_]{40,}` +
		`|\bAKIA[0-9A-Z]{16}\b` +
		`|\bAIza[0-9A-Za-z_-]{35}` +
		`|\bxox[abprs]-[0-9A-Za-z-]{20,}` +
		`|\bxai-[A-Za-z0-9]{40,}` +
		`|\b[0-9]{8,10}:AA[A-Za-z0-9_-]{33}` +
		`|hooks\.slack\.com/services/T[A-Z0-9]{6,}/B[A-Z0-9]{6,}/[A-Za-z0-9]{20,}`, nil},
}

// ossScanner returns a function that names what in a line looks like personal data or a secret.
func ossScanner() func(line string) (kind, match string) {
	res := make([]*regexp.Regexp, len(ossRules))
	for i, r := range ossRules {
		res[i] = regexp.MustCompile(r.expr)
	}
	return func(line string) (string, string) {
		for i, r := range ossRules {
			for _, m := range res[i].FindAllStringSubmatch(line, -1) {
				if r.madeUp == nil || !r.madeUp(m) {
					return r.kind, m[0]
				}
			}
		}
		return "", ""
	}
}

func TestOSSNoPersonalData(t *testing.T) {
	out, err := exec.Command("git", "ls-files", "-z").Output()
	if err != nil {
		t.Skip("not a git checkout")
	}
	scan := ossScanner()
	for _, f := range strings.Split(string(out), "\x00") {
		if f == "" || strings.HasPrefix(f, "dist/") {
			continue
		}
		b, err := os.ReadFile(f)
		if os.IsNotExist(err) {
			continue // removed, not yet committed
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.IndexByte(b, 0) >= 0 {
			continue // binary
		}
		for i, line := range strings.Split(string(b), "\n") {
			if kind, m := scan(line); kind != "" {
				if kind == "private key" || kind == "API key" {
					m = "(not printed)" // test logs can be public
				}
				t.Errorf("%s:%d: %s: %s", f, i+1, kind, m)
			}
		}
	}
}

func TestOSSPatterns(t *testing.T) {
	scan := ossScanner()
	// The hits are assembled from pieces, so that this file passes its own check.
	long := strings.Repeat("a1B2", 10)
	for _, s := range []string{
		"jane.doe" + "@" + "corp.io",
		"dev@mini.local, then jane" + "@" + "mail.example.co",
		"/Users/" + "janedoe/src",
		"cd /home/" + "jane-doe",
		"/Users/x/a and /Users/" + "jane/b",
		"session" + "_01" + long,
		"https://claude.ai/code/cse" + "_01" + long,
		"-----BEGIN " + "OPENSSH PRIVATE KEY-----",
		"-----BEGIN " + "PRIVATE KEY-----",
		"sk-" + "ant-" + long,
		"ghp" + "_" + long,
		"github" + "_pat_" + long + long,
		"AKIA" + strings.Repeat("Q7", 8),
		"AIza" + long[:35],
		"xox" + "b-" + long,
		"123456789" + ":AA" + long[:33],
	} {
		if kind, _ := scan(s); kind == "" {
			t.Errorf("not caught: %q", s)
		}
	}
	for _, s := range []string{
		"git@github.com:bluekidds/tade.git", "noreply@anthropic.com", "1+a@users.noreply.github.com",
		"jane@example.com", "dev@mini.local", "you@mac-mini.tailnet", "setup-go@d8cbb8045d7f",
		"github.com/bluekidds/tade", "com.bluekidds.tade",
		"/Users/x/api", "/Users/dev/webapp", "/Users/Dev Two/", "/home/u", "$work/home/code/api", "$work/home/.tade", "/Users/<name>",
		"session_01TESTbusy00000000000000", "session_0123456789abcdef", "^session_[A-Za-z0-9]{8,64}$",
		"sk-ant-SECRET123", "task-notification-and-more-words", "BEGIN PRIVATE KEY",
	} {
		if kind, m := scan(s); kind != "" {
			t.Errorf("false alarm: %q (%s: %s)", s, kind, m)
		}
	}
}
