package main

// `tade new <agent> --host H --dir D`: start an agent in any folder on an ssh host, and `tade dirs`:
// the folder browser feed for the Mac app. Remote agents live on the tmux socket "tade-remote" of that
// host (not the user's own tmux server), are found by normal linked discovery and are tade-OWNED:
// typing / keys / kill are allowed on them (Pane.Owned, agentRow.owned).

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// remoteSocket is the tmux -L name tade uses on remote hosts. Sessions on it are tade-owned.
const remoteSocket = "tade-remote"

const maxDirEntries = 500

func isLocalHost(h string) bool { return h == "" || h == "local" }

// remoteExpandDir is shell that turns the quoted dir variable $d into an absolute-ish path ("~", "~/x").
const remoteExpandDir = `case "$d" in "~") d=$HOME;; "~/"*) d=$HOME/${d#"~/"};; esac; `

// remoteNewScript builds the shell snippet (run through runOn, which prepends PATH + UTF-8 locale)
// that validates dir, then starts the agent in a detached session on the tade-remote socket.
// It prints the new pane id on success; a missing dir exits 3 with a clear message on stderr.
func remoteNewScript(dir, session, agentCmd string, sid ...string) string {
	mark := ""
	if len(sid) > 0 && sessIDRe().MatchString(sid[0]) {
		mark = `tmux -u -L ` + remoteSocket + ` set-option -p -t ` + shellQuote("="+session+":") + ` @tade_sid ` + sid[0] + ` >/dev/null 2>&1; `
	}
	return `d=` + shellQuote(dir) + `; ` + remoteExpandDir +
		`[ -d "$d" ] || { echo "tade: no such directory on host: $d" >&2; exit 3; }; ` +
		`tmux -u -L ` + remoteSocket + ` new-session -d -P -F '#{pane_id}' -s ` + shellQuote(session) + ` -c "$d" -x 200 -y 50 ` + shellQuote(agentCmd) +
		` || exit 4; tmux -u -L ` + remoteSocket + ` set-option -t ` + shellQuote("="+session) + ` @tade_owned 1 >/dev/null 2>&1; ` + mark + `exit 0`
}

const reusedMark = "TADE_REUSED|"

// movedMark stands in an agent command for movedName of the session it is started in.
const movedMark = "TADE_MOVED_NAME"

// remoteReuseScript starts agentCmd in the finished pane of conversation sid, if the host still lists one, so that
// its row and name stay. It prints nothing when there is none. respawn-pane without -k never touches a running one.
func remoteReuseScript(dir, sid, agentCmd string) string {
	if !sessIDRe().MatchString(sid) {
		return `true`
	}
	t := `tmux -u -L ` + remoteSocket + ` `
	cmd, name := shellQuote(agentCmd), ""
	if head, tail, ok := strings.Cut(agentCmd, movedMark); ok { // the name is known only once the pane is found
		name = `n=$(printf 'Tade-%s' "${l#*|}" | tr -c 'A-Za-z0-9._-' '-' | cut -c1-64); `
		cmd = shellQuote(head) + `"$n"` + shellQuote(tail)
	}
	return `l=$(` + t + `list-panes -a -F '#{pane_dead}|#{@tade_sid}|#{pane_id}|#{session_name}' 2>/dev/null | ` +
		`awk -F'|' '$1=="1" && $2=="` + sid + `" && index($4,"` + termSessPrefix + `")!=1 {print $3"|"$4; exit}'); [ -n "$l" ] || exit 0; ` +
		`d=` + shellQuote(dir) + `; ` + remoteExpandDir + name +
		t + `respawn-pane -t "${l%%|*}" -c "$d" ` + cmd + ` || exit 4; echo "` + reusedMark + `$l"`
}

// parseReused reads the line of remoteReuseScript: session name and pane id, or "" for both.
func parseReused(out string) (session, pane string) {
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), reusedMark); ok {
			pane, session, _ = strings.Cut(s, "|")
		}
	}
	return session, pane
}

// remoteSessionsScript lists the session names already on the host's tade-remote socket.
const remoteSessionsScript = `tmux -u -L ` + remoteSocket + ` list-sessions -F '#{session_name}' 2>/dev/null; true`

// remoteAgentCmd is the interactive command line as one shell string (tade's wrapper is not on the remote).
func remoteAgentCmd(cfg Config, kind, model string, yolo bool, phoneName ...string) string {
	argv := cfg.InteractiveArgv(kind, model, "", yolo)
	if len(phoneName) > 0 && phoneName[0] != "" {
		argv = phoneArgv(argv, len(cfg.Agents[kind].Cmd), phoneName[0])
	}
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

// checkPhone refuses `--phone` for anything but Claude Code, before anything starts.
func checkPhone(cfg Config, target string) error {
	kind, _, _, _, err := cfg.Resolve(target, "")
	if err != nil {
		return err
	}
	if kind != "claude" {
		return fmt.Errorf("--phone works with Claude agents only, not %s; nothing started", kind)
	}
	return nil
}

// phoneArgv inserts `--remote-control <name>` right after the program (the first n words of argv). The place
// matters: the name is the flag's optional value, so it must follow the flag directly, and keepFlags stops at
// the first positional word, which the multi-word system prompt further on would be in `ps` output.
// name is an already cleaned agent name (never empty, never starting with "-"); it is cut to the 64
// characters keepFlags accepts.
func phoneArgv(argv []string, n int, name string) []string {
	for _, a := range argv {
		if a == "--remote-control" || strings.HasPrefix(a, "--remote-control=") {
			return argv // already set in the configured command
		}
	}
	if len(name) > 64 {
		name = strings.TrimRight(name[:64], "-.")
	}
	out := append([]string{}, argv[:n]...)
	out = append(out, "--remote-control", name)
	return append(out, argv[n:]...)
}

// withSessionID gives a new phone conversation an id that Tade chooses, so that it can be recorded. id is "" when
// the configured command already says which conversation to use; argv is then unchanged.
func withSessionID(argv []string) (out []string, id string) {
	for _, a := range argv {
		switch name, _, _ := strings.Cut(a, "="); name {
		case "--session-id", "--resume", "-r", "--continue", "-c":
			return argv, ""
		}
	}
	a, b := rand.Uint64(), rand.Uint64()
	id = fmt.Sprintf("%08x-%04x-4%03x-%04x-%012x", a>>32, a>>16&0xffff, a&0xfff, 0x8000|b>>48&0x3fff, b&0xffffffffffff)
	// at the end: keepFlags reads a command line only up to the first word that is not a flag
	return append(argv[:len(argv):len(argv)], "--session-id", id), id
}

// hasRemoteControl: argv or kept flags ask for Remote Control.
func hasRemoteControl(argv []string) bool {
	return slices.ContainsFunc(argv, func(a string) bool { return a == "--remote-control" || strings.HasPrefix(a, "--remote-control=") })
}

// The record of conversations Tade started (or continued) with --remote-control: one "<session id> <name>" per line.
func phoneRecordPath() string { return filepath.Join(homeDir(), "phone-sessions") }

func recordPhone(sid, name string) {
	if name = cleanName(name); !sessIDRe().MatchString(sid) || name == "" {
		return
	}
	if old, ok := phoneRecord(sid); ok && old == name {
		return
	}
	_ = os.MkdirAll(homeDir(), 0o700)
	f, err := os.OpenFile(phoneRecordPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "%s %s\n", sid, name)
}

// phoneRecord: the newest name recorded for sid.
func phoneRecord(sid string) (name string, ok bool) {
	b, err := os.ReadFile(phoneRecordPath())
	if err != nil {
		return "", false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if id, n, found := strings.Cut(l, " "); found && id == sid {
			name, ok = n, true
		}
	}
	return name, ok
}

// phoneName is the Remote Control name recorded for sid, else fallback.
func phoneName(sid, fallback string) string {
	if n, ok := phoneRecord(sid); ok {
		return n
	}
	return fallback
}

// movedName is the Remote Control name of a moved conversation (AC-MOVED), in the form keepFlags accepts.
func movedName(agent string) string {
	n := cleanName("Tade-" + agent)
	return n[:min(len(n), 64)]
}

// withPhoneName replaces any --remote-control flag of the kept flags by one with this name.
func withPhoneName(kept []string, name string) []string {
	var out []string
	for i := 0; i < len(kept); i++ {
		switch k := kept[i]; {
		case k == "--remote-control":
			if i+1 < len(kept) && !strings.HasPrefix(kept[i+1], "-") {
				i++
			}
		case !strings.HasPrefix(k, "--remote-control="):
			out = append(out, k)
		}
	}
	return append(out, "--remote-control", name)
}

// defaultSessionName is "<agent>-<basename(dir)>" (basename of "~" / "/" falls back to "home" / "root").
func defaultSessionName(kind, dir string) string {
	b := filepath.Base(strings.TrimRight(dir, "/"))
	switch b {
	case "~":
		b = "home"
	case "/", ".", "":
		b = "root"
	}
	return cleanName(kind + "-" + b)
}

// uniqueIn returns base, or base-2, base-3… until it is not in used.
func uniqueIn(base string, used []string) string {
	base = cleanName(base)
	if base == "" {
		base = "agent"
	}
	m := map[string]bool{}
	for _, u := range used {
		m[u] = true
	}
	if !m[base] {
		return base
	}
	for i := 2; ; i++ {
		if n := fmt.Sprintf("%s-%d", base, i); !m[n] {
			return n
		}
	}
}

// newRemote starts the agent on host and returns the tade name (host/session) and tmux pane id.
func newRemote(cfg Config, target, name, dir, model, host string, yolo bool, phone ...bool) (string, string, error) {
	kind, mdl, _, _, err := cfg.Resolve(target, model)
	if err != nil {
		return "", "", err
	}
	if dir == "" {
		dir = "~"
	}
	if name == "" {
		name = defaultSessionName(kind, dir)
	}
	out, _ := runOn(host, remoteSessionsScript)
	session := uniqueIn(name, strings.Split(out, "\n"))
	rc := ""
	if len(phone) > 0 && phone[0] {
		rc = session
	}
	cmd, sid := remoteAgentCmd(cfg, kind, mdl, yolo, rc), ""
	if rc != "" {
		var extra []string
		if extra, sid = withSessionID(nil); hasRemoteControl(cfg.Agents[kind].Cmd) || sid == "" {
			sid = ""
		} else {
			cmd += " " + shellJoin(extra)
		}
	}
	id, err := runOnErr(host, remoteNewScript(dir, session, cmd, sid))
	if err != nil {
		return "", "", err
	}
	recordPhone(sid, rc)
	rememberDir(host, dir)
	return hostLabel(host) + "/" + session, strings.TrimSpace(id), nil
}

// runOnErr is runOn that keeps the remote's stderr message in the error.
func runOnErr(host, script string) (string, error) {
	out, err := runOn(host, `( `+script+` ) 2>&1`)
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", msg)
	}
	return out, nil
}

// killRemote ends a tade-owned remote session.
func killRemote(p Pane) error {
	_, err := runOnErr(p.Host, p.tmuxCmd("kill-session", "-t", "="+p.Session))
	return err
}

// ---- tade dirs ---------------------------------------------------------------------------------------

type dirsResult struct {
	Path      string   `json:"path"`
	Parent    string   `json:"parent"`
	Dirs      []string `json:"dirs"` // sub-folder NAMES (not paths), sorted, at most 500
	Truncated bool     `json:"truncated,omitempty"`
}

// remoteDirsScript prints the resolved path, then one sub-folder name per line (dotdirs included; the
// caller filters).
func remoteDirsScript(path string) string {
	return `d=` + shellQuote(path) + `; ` + remoteExpandDir +
		`cd "$d" 2>/dev/null || { echo "tade: no such directory on host: $d" >&2; exit 3; }; pwd; ` +
		`for e in .[!.]* *; do [ -d "$e" ] && printf '%s\n' "$e"; done; true`
}

// buildDirs filters/sorts/limits raw names.
func buildDirs(path string, names []string, all bool) dirsResult {
	var ds []string
	for _, n := range names {
		if n == "" || n == "." || n == ".." || strings.Contains(n, "/") || (!all && strings.HasPrefix(n, ".")) {
			continue
		}
		ds = append(ds, n)
	}
	sort.Slice(ds, func(i, j int) bool { return strings.ToLower(ds[i]) < strings.ToLower(ds[j]) })
	r := dirsResult{Path: path, Parent: filepath.Dir(path), Dirs: ds}
	if len(ds) > maxDirEntries {
		r.Dirs, r.Truncated = ds[:maxDirEntries], true
	}
	if r.Dirs == nil {
		r.Dirs = []string{}
	}
	return r
}

func listDirs(host, path string, all bool) (dirsResult, error) {
	if path == "" {
		path = "~"
	}
	if isLocalHost(host) {
		p := absDir(path)
		ents, err := os.ReadDir(p)
		if err != nil {
			return dirsResult{}, fmt.Errorf("cannot read %s: %v", p, err)
		}
		var names []string
		for _, e := range ents {
			if e.IsDir() {
				names = append(names, e.Name())
			} else if e.Type()&os.ModeSymlink != 0 {
				if fi, err := os.Stat(filepath.Join(p, e.Name())); err == nil && fi.IsDir() {
					names = append(names, e.Name())
				}
			}
		}
		return buildDirs(p, names, all), nil
	}
	out, err := runOnErr(host, remoteDirsScript(path))
	if err != nil {
		return dirsResult{}, err
	}
	lines := strings.Split(out, "\n")
	return buildDirs(strings.TrimSpace(lines[0]), lines[1:], all), nil
}

// ---- recent folders ------------------------------------------------------------------------------------

type recentEntry struct {
	Host string `json:"host"`
	Dir  string `json:"dir"`
	TS   int64  `json:"ts"`
}

func recentPath() string { return filepath.Join(homeDir(), "recent_dirs.json") }

func loadRecent() []recentEntry {
	b, err := os.ReadFile(recentPath())
	if err != nil {
		return nil
	}
	var r []recentEntry
	_ = json.Unmarshal(b, &r)
	return r
}

// rememberDir records a folder an agent was started in (newest first, at most 100).
func rememberDir(host, dir string) {
	if isLocalHost(host) {
		host = ""
	}
	r := []recentEntry{{host, dir, time.Now().Unix()}}
	for _, e := range loadRecent() {
		if !(e.Host == host && e.Dir == dir) {
			r = append(r, e)
		}
	}
	if len(r) > 100 {
		r = r[:100]
	}
	_ = os.MkdirAll(homeDir(), 0o700)
	b, _ := json.Marshal(r)
	_ = os.WriteFile(recentPath(), b, 0o600)
}

// mergeRecent: remembered folders for host first (newest first), then folders of live agents; deduped.
func mergeRecent(host string, log []recentEntry, live []string) []string {
	if isLocalHost(host) {
		host = ""
	}
	seen := map[string]bool{}
	out := []string{}
	add := func(d string) {
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sorted := append([]recentEntry{}, log...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].TS > sorted[j].TS })
	for _, e := range sorted {
		if e.Host == host {
			add(e.Dir)
		}
	}
	for _, d := range live {
		add(d)
	}
	return out
}

func recentDirs(host string) []string {
	var live []string
	if isLocalHost(host) {
		as, _ := agents()
		for _, a := range as {
			if !a.Dead && a.Mode == "interactive" {
				live = append(live, a.Dir)
			}
		}
	}
	if ps, _ := discover(host, false); ps != nil {
		for _, p := range ps {
			if !p.Dead {
				live = append(live, p.Dir)
			}
		}
	}
	return mergeRecent(host, loadRecent(), live)
}

// cmdDirs: tade dirs [--host H] [--all] [--json] [path]   |   tade dirs --recent [--host H] [--json]
func cmdDirs(f flags) int {
	host := f.get("host")
	asJSON := f.on("json")
	if f.on("recent") {
		ds := recentDirs(host)
		if asJSON {
			b, _ := json.Marshal(map[string]any{"host": host, "dirs": ds})
			fmt.Println(string(b))
		} else {
			for _, d := range ds {
				fmt.Println(d)
			}
		}
		return 0
	}
	path := ""
	if len(f.pos) > 0 {
		path = strings.Join(f.pos, " ")
	}
	r, err := listDirs(host, path, f.on("all"))
	if err != nil {
		return die(err)
	}
	if asJSON {
		b, _ := json.Marshal(r)
		fmt.Println(string(b))
		return 0
	}
	for _, d := range r.Dirs {
		fmt.Println(d)
	}
	return 0
}
