package main

// OSS-14: install.sh from a checkout with dist/, from a checkout with Go only,
// and from a release download (also piped). Everything runs in temp folders:
// HOME and TADE_PREFIX point there, and PATH holds only the tools listed here.

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type ossEnv struct {
	t                            *testing.T
	root, tools, prefix, release string
	script                       []byte
}

func ossSetup(t *testing.T) *ossEnv {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("install.sh is for macOS and Linux")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("no release for this CPU")
	}
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	e := &ossEnv{t: t, root: root, script: script,
		tools:   filepath.Join(root, "tools"),
		prefix:  filepath.Join(root, "prefix"),
		release: filepath.Join(root, "releases")}
	e.mkdir(e.tools)
	e.mkdir(filepath.Join(root, "home"))
	for _, name := range []string{"sh", "uname", "tr", "dirname", "mktemp", "mkdir", "install",
		"curl", "sed", "awk", "tar", "gzip", "cat", "chmod"} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s not found", name)
		}
		e.link(p, name)
	}
	// rm keeps the caller's PATH: on some machines it is a wrapper that runs the next rm on PATH
	e.write(filepath.Join(e.tools, "rm"), "#!/bin/sh\nPATH='"+os.Getenv("PATH")+"'\nexec rm \"$@\"\n", 0o755)
	sum := false
	for _, name := range []string{"sha256sum", "shasum"} {
		if p, err := exec.LookPath(name); err == nil {
			e.link(p, name)
			sum = true
		}
	}
	if !sum {
		t.Skip("no sha256 tool")
	}
	// tmux that is present and has no server, so no real session is looked at
	e.write(filepath.Join(e.tools, "tmux"), "#!/bin/sh\nexit 1\n", 0o755)
	return e
}

func (e *ossEnv) mkdir(p string) {
	e.t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *ossEnv) link(target, name string) {
	e.t.Helper()
	if err := os.Symlink(target, filepath.Join(e.tools, name)); err != nil {
		e.t.Fatal(err)
	}
}

func (e *ossEnv) write(p, body string, mode os.FileMode) {
	e.t.Helper()
	e.mkdir(filepath.Dir(p))
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		e.t.Fatal(err)
	}
}

// ossFake is a stand-in binary that says which build it is.
func ossFake(tag string) string { return "#!/bin/sh\necho 'fake " + tag + "'\n" }

func ossNames() (string, string) {
	s := runtime.GOOS + "-" + runtime.GOARCH
	return "tade-" + s, "tade-net-" + s
}

// publish puts a release for this machine under releases/, the way GitHub serves it.
func (e *ossEnv) publish(ver string, latest bool) {
	e.t.Helper()
	bin, net := ossNames()
	stage := filepath.Join(e.root, "stage-"+ver)
	e.write(filepath.Join(stage, bin), ossFake(ver), 0o755)
	e.write(filepath.Join(stage, net), ossFake("net "+ver), 0o755)
	dir := filepath.Join(e.release, "download", "v"+ver)
	e.mkdir(dir)
	asset := "tade-" + ver + "-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	if out, err := exec.Command("tar", "-C", stage, "-czf", filepath.Join(dir, asset), bin, net).CombinedOutput(); err != nil {
		e.t.Fatalf("tar: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(dir, asset))
	if err != nil {
		e.t.Fatal(err)
	}
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256(data), asset)
	e.write(filepath.Join(dir, "SHA256SUMS"), sums, 0o644)
	if latest {
		e.write(filepath.Join(e.release, "latest", "download", "SHA256SUMS"), sums, 0o644)
	}
}

// run executes install.sh: from the file checkout/install.sh, or piped into sh when checkout is "".
func (e *ossEnv) run(checkout, cwd string, env ...string) (string, error) {
	e.t.Helper()
	sh := filepath.Join(e.tools, "sh")
	cmd := exec.Command(sh)
	if checkout != "" {
		e.write(filepath.Join(checkout, "install.sh"), string(e.script), 0o755)
		cmd.Args = append(cmd.Args, filepath.Join(checkout, "install.sh"))
		cmd.Dir = e.root
	} else {
		cmd.Args = []string{"sh"}
		cmd.Stdin = strings.NewReader(string(e.script))
		cmd.Dir = cwd
	}
	cmd.Env = append([]string{
		"PATH=" + e.tools,
		"HOME=" + filepath.Join(e.root, "home"),
		"TMPDIR=" + e.root,
		"TADE_PREFIX=" + e.prefix,
		"TADE_RELEASE_BASE=file://" + e.release,
		"TADE_SOCKET=oss-install-test",
	}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *ossEnv) installed(tag string) {
	e.t.Helper()
	for name, want := range map[string]string{"tade": ossFake(tag), "tade-net": ossFake("net " + tag)} {
		p := filepath.Join(e.prefix, "bin", name)
		got, err := os.ReadFile(p)
		if err != nil {
			e.t.Fatalf("%s not installed: %v", name, err)
		}
		if string(got) != want {
			e.t.Fatalf("%s = %q, want %q", name, got, want)
		}
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o755 {
			e.t.Fatalf("%s mode = %v", name, fi.Mode())
		}
	}
	e.noLeftovers()
}

func (e *ossEnv) nothingInstalled() {
	e.t.Helper()
	for _, name := range []string{"tade", "tade-net"} {
		if _, err := os.Lstat(filepath.Join(e.prefix, "bin", name)); !os.IsNotExist(err) {
			e.t.Fatalf("%s must not be installed (err=%v)", name, err)
		}
	}
	e.noLeftovers()
}

func (e *ossEnv) noLeftovers() {
	e.t.Helper()
	if m, _ := filepath.Glob(filepath.Join(e.root, "tade-install.*")); len(m) != 0 {
		e.t.Fatalf("temp folders left behind: %v", m)
	}
}

func TestOSSInstallDownload(t *testing.T) {
	e := ossSetup(t)
	e.publish("1.0.0", false)
	e.publish("1.2.3", true)
	// a checkout without dist/ and without Go
	out, err := e.run(filepath.Join(e.root, "checkout"), "")
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	e.installed("1.2.3")

	for _, v := range []string{"1.0.0", "v1.0.0"} {
		out, err = e.run(filepath.Join(e.root, "checkout"), "", "TADE_VERSION="+v)
		if err != nil {
			t.Fatalf("TADE_VERSION=%s: %v\n%s", v, err, out)
		}
		e.installed("1.0.0")
	}
}

func TestOSSInstallRefusesBadDownload(t *testing.T) {
	asset := "tade-1.2.3-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	for _, c := range []struct{ name, sums, want string }{
		{"wrong checksum", strings.Repeat("0", 64) + "  " + asset + "\n", "checksum mismatch"},
		{"no checksum line", strings.Repeat("0", 64) + "  other.tar.gz\n", "no checksum for"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := ossSetup(t)
			e.publish("1.2.3", true)
			e.write(filepath.Join(e.release, "download", "v1.2.3", "SHA256SUMS"), c.sums, 0o644)
			out, err := e.run("", e.root, "TADE_VERSION=1.2.3")
			if err == nil || !strings.Contains(out, c.want) {
				t.Fatalf("want failure with %q, got err=%v\n%s", c.want, err, out)
			}
			e.nothingInstalled()
		})
	}
}

func TestOSSInstallPiped(t *testing.T) {
	e := ossSetup(t)
	e.publish("1.2.3", true)
	// piped is never a checkout, even when the current folder holds a dist/
	cwd := filepath.Join(e.root, "cwd")
	bin, net := ossNames()
	e.write(filepath.Join(cwd, "dist", bin), ossFake("stray"), 0o755)
	e.write(filepath.Join(cwd, "dist", net), ossFake("stray"), 0o755)
	out, err := e.run("", cwd)
	if err != nil {
		t.Fatalf("piped install: %v\n%s", err, out)
	}
	e.installed("1.2.3")
	if !strings.Contains(out, "fake 1.2.3") { // doctor ran
		t.Fatalf("doctor did not run:\n%s", out)
	}
}

func TestOSSInstallDist(t *testing.T) {
	e := ossSetup(t)
	bin, net := ossNames()
	co := filepath.Join(e.root, "checkout")
	e.write(filepath.Join(co, "dist", bin), ossFake("dist"), 0o644)
	e.write(filepath.Join(co, "dist", net), ossFake("net dist"), 0o644)
	e.write(filepath.Join(e.tools, "go"), "#!/bin/sh\necho 'go must not be used' >&2\nexit 9\n", 0o755)
	out, err := e.run(co, "", "TADE_RELEASE_BASE=file:///nonexistent")
	if err != nil {
		t.Fatalf("dist install: %v\n%s", err, out)
	}
	e.installed("dist")
	if !strings.Contains(out, "installed "+filepath.Join(e.prefix, "bin", "tade")) || strings.Contains(out, "download") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestOSSInstallDistIncomplete(t *testing.T) {
	e := ossSetup(t)
	bin, net := ossNames()
	co := filepath.Join(e.root, "checkout")
	e.write(filepath.Join(co, "dist", bin), ossFake("dist"), 0o755)
	out, err := e.run(co, "")
	if err == nil || !strings.Contains(out, "dist/"+net+" not found") {
		t.Fatalf("err=%v\n%s", err, out)
	}
	e.nothingInstalled()
}

// ossGo writes a `go` that reports the given version and "builds" a fake binary.
func (e *ossEnv) ossGo(version string) {
	e.write(filepath.Join(e.tools, "go"), `#!/bin/sh
if [ "$1" = version ]; then echo "go version go`+version+` linux/amd64"; exit 0; fi
tag=source out=
while [ $# -gt 0 ]; do
  case "$1" in -tags) tag="net source"; shift ;; -o) out=$2; shift ;; esac
  shift
done
printf '#!/bin/sh\necho '\''fake %s'\''\n' "$tag" > "$out"
`, 0o755)
}

func TestOSSInstallBuildsWithGo(t *testing.T) {
	for _, c := range []struct{ version, want string }{
		{"1.24.7", "source"}, {"1.26.0", "source"}, {"1.23.9", "1.2.3"},
	} {
		t.Run(c.version, func(t *testing.T) {
			e := ossSetup(t)
			e.publish("1.2.3", true)
			e.ossGo(c.version)
			co := filepath.Join(e.root, "checkout")
			e.write(filepath.Join(co, "go.mod"), "module x\n", 0o644)
			e.write(filepath.Join(co, "main.go"), "package main\n", 0o644)
			out, err := e.run(co, "")
			if err != nil {
				t.Fatalf("install: %v\n%s", err, out)
			}
			e.installed(c.want)
		})
	}
}
