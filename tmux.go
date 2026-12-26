package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	uiSession   = "_ui"
	poolSession = "_pool"
	sep         = "|^|"
)

func socket() string {
	if s := os.Getenv("TADE_SOCKET"); s != "" {
		return s
	}
	return "tade"
}

func selfPath() string {
	if b := os.Getenv("TADE_BIN"); b != "" {
		return b
	}
	p, err := os.Executable()
	if err != nil {
		return "tade"
	}
	return p
}

func tmux(args ...string) (string, error) {
	tmuxCalls.Add(1)
	cmd := exec.Command("tmux", append([]string{"-u", "-L", socket()}, args...)...)
	cmd.Env = cleanTmuxEnv()
	out, err := cmd.CombinedOutput()
	s := strings.TrimRight(string(out), "\n")
	if err != nil {
		return s, fmt.Errorf("tmux %s: %v: %s", strings.Join(args, " "), err, s)
	}
	return s, nil
}

// cleanTmuxEnv drops $TMUX so that we can talk to our own server from inside any other tmux.
func cleanTmuxEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "TMUX=") {
			continue
		}
		env = append(env, e)
	}
	return env
}

func serverUp() bool {
	_, err := tmux("has-session", "-t", uiSession)
	return err == nil
}

// insideTade reports whether this process runs in a pane of our own server.
func insideTade() bool {
	t := os.Getenv("TMUX")
	return t != "" && strings.Contains(strings.SplitN(t, ",", 2)[0], "/"+socket())
}

// ensureServer boots the dedicated tmux server with the sidebar + stage layout.
func ensureServer(cfg Config, cwd string) error {
	if serverUp() {
		return nil
	}
	self := selfPath()
	cols, rows := startSize(cfg.SidebarWidth)
	sid, err := tmux("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", uiSession, "-n", "tade", "-x", cols, "-y", rows, "-c", cwd,
		"-e", "TADE_SOCKET="+socket(), "-e", "TADE_HOME="+homeDir(), self, "_sidebar")
	if err != nil {
		return err
	}
	wid, err := tmux("split-window", "-h", "-d", "-P", "-F", "#{pane_id}", "-t", sid, "-l", rightWidth(cols, cfg.SidebarWidth), "-c", cwd, self, "_welcome")
	if err != nil {
		return err
	}
	// AC29: no pool/spare holder here — the _pool session is created by the first spawn().
	setPaneOpt(sid, "kind", "sidebar")
	setPaneOpt(wid, "kind", "welcome")
	opts := [][]string{
		{"set", "-g", "mouse", "on"},
		{"set", "-g", "remain-on-exit", "on"},
		{"set", "-g", "history-limit", "5000"},
		{"set", "-g", "escape-time", "10"},
		{"set", "-g", "focus-events", "on"},
		{"set", "-g", "status-style", "bg=colour235,fg=colour250"},
		{"set", "-g", "status-left", " tade "},
		{"set", "-g", "status-right", " " + cfg.Prefix + ": sidebar · C-b d: detach "},
		{"set", "-g", "pane-active-border-style", "fg=colour39"},
		{"set", "-g", "@tade_sidebar", sid},
		{"set", "-g", "@tade_buildid", buildID()},
		{"bind-key", "-n", cfg.Prefix, "select-pane", "-t", sid},
		{"bind-key", "s", "select-pane", "-t", sid},
	}
	for _, h := range []string{"client-resized", "after-resize-window", "window-resized"} {
		opts = append(opts, []string{"set-hook", "-g", h, resizeHook(sid, cfg.SidebarWidth)})
	}
	for _, o := range opts {
		_, _ = tmux(o...)
	}
	_, _ = tmux("resize-pane", "-t", sid, "-x", strconv.Itoa(cfg.SidebarWidth))
	return nil
}

// sidebarCols is the sidebar width for a window `total` columns wide: the configured width clamped to
// [24, total-20] (the stage keeps at least 20 columns; the sidebar never gets narrower than 24).
func sidebarCols(want, total int) int {
	if want < 24 {
		want = 24
	}
	if hi := total - 20; want > hi {
		want = hi
	}
	if want < 24 {
		want = 24
	}
	return want
}

// resizeHook is the tmux hook command that pins the sidebar to an absolute width after ANY resize. tmux
// shrinks panes proportionally when the window gets narrower (200 -> 80 columns left the sidebar 1 column wide);
// resize-pane does not expand formats in -x, so the clamp is computed by sh from the expanded window width.
func resizeHook(sid string, want int) string {
	tm, err := exec.LookPath("tmux")
	if err != nil {
		tm = "tmux"
	}
	if strings.ContainsAny(tm+socket(), " '\"\\$`") {
		tm = "tmux" // keep the hook free of quoting; PATH finds it
	}
	sh := fmt.Sprintf(`w=#{window_width}; x=%d; m=$((w-20)); [ "$x" -gt "$m" ] && x=$m; [ "$x" -lt 24 ] && x=24; exec %s -L %s resize-pane -t %s -x "$x"`,
		want, tm, socket(), sid)
	return "run-shell -b -t " + sid + " " + shellQuote(sh)
}

// startSize returns the size for the new server's first window. When tade runs in a real terminal
// we use its size, so the attaching client does not force a resize: tmux defers the resulting pty
// resize by ~250 ms (its resize timer), which left the sidebar blank for a quarter second at start.
func startSize(sidebarW int) (cols, rows string) {
	cols, rows = "220", "55"
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return
	}
	f := strings.Fields(stty(os.Stdin, "size"))
	if len(f) == 2 {
		r, _ := strconv.Atoi(f[0])
		c, _ := strconv.Atoi(f[1])
		if r >= 10 && c >= 40 && r <= 500 && c <= 1000 {
			return f[1], strconv.Itoa(r - 1) // one row goes to the status line once a client attaches
		}
	}
	return
}

// rightWidth is the stage width so the sidebar gets exactly sidebarW columns (1 column border).
func rightWidth(cols string, sidebarW int) string {
	c, _ := strconv.Atoi(cols)
	if c-sidebarW-1 < 20 || sidebarW < 10 {
		return "80%"
	}
	return strconv.Itoa(c - sidebarW - 1)
}

func setPaneOpt(pane, k, v string) {
	_, _ = tmux("set-option", "-p", "-t", pane, "@tade_"+k, v)
}

// Pane is one agent (or helper) pane, wherever it currently lives.
type Pane struct {
	ID, Name, Project, Kind, Role, Model, Dir, Mode, Tree string
	Pinned, Dead                                          bool
	Exit, PID                                             int
	Window, Session                                       string
	Ext                                                   bool   // a tmux pane tade did not start
	Host, Sock, Link                                      string // ssh host ("" = this Mac), tmux socket, linked ext name
	Title                                                 string // pane title (what the CLI sets: current task)
	Owned                                                 bool   // an Ext pane tade itself started (remote tade-remote socket): input/keys/kill allowed
}

func (p Pane) key() string { return p.Host + "|" + p.Sock + "|" + p.ID }

const paneFmt = "#{pane_id}" + sep + "#{@tade_name}" + sep + "#{@tade_project}" + sep + "#{@tade_kind}" + sep +
	"#{@tade_role}" + sep + "#{@tade_model}" + sep + "#{@tade_pin}" + sep + "#{pane_dead}" + sep +
	"#{pane_dead_status}" + sep + "#{pane_pid}" + sep + "#{window_id}" + sep + "#{@tade_dir}" + sep +
	"#{@tade_mode}" + sep + "#{session_name}" + sep + "#{@tade_tree}" + sep + "#{@tade_link}" + sep + "#{pane_dead_signal}" + sep + "#{pane_title}"

func listPanes() ([]Pane, error) {
	out, err := tmux("list-panes", "-a", "-F", paneFmt)
	if err != nil {
		return nil, err
	}
	var ps []Pane
	for _, line := range strings.Split(out, "\n") {
		if p, ok := parsePaneLine(line); ok {
			ps = append(ps, p)
		}
	}
	return ps, nil
}

// parsePaneLine reads one paneFmt line.
func parsePaneLine(line string) (Pane, bool) {
	f := strings.Split(line, sep)
	if len(f) < 17 {
		return Pane{}, false
	}
	if strings.HasPrefix(f[13], termSessPrefix) { // grouped viewer of `tade term`: same panes, not agents
		return Pane{}, false
	}
	p := Pane{ID: f[0], Name: f[1], Project: f[2], Kind: f[3], Role: f[4], Model: f[5], Pinned: f[6] == "1",
		Dead: f[7] == "1", Window: f[10], Dir: f[11], Mode: f[12], Session: f[13], Tree: f[14], Link: f[15]}
	if n, err := strconv.Atoi(f[8]); err == nil {
		p.Exit = n
	} else if p.Dead { // killed by a signal: tmux reports no exit status
		sig, _ := strconv.Atoi(f[16])
		p.Exit = 128 + sig
	}
	p.PID, _ = strconv.Atoi(f[9])
	if len(f) > 17 {
		p.Title = cleanTitle(f[17])
	}
	return p, true
}

// agents filters helper panes out.
func agents() ([]Pane, error) {
	ps, err := listPanes()
	if err != nil {
		return nil, err
	}
	var out []Pane
	for _, p := range ps {
		if p.Name != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

func findAgent(name string) (Pane, bool) {
	as, _ := agents()
	for _, a := range as {
		if a.Name == name {
			return a, true
		}
	}
	if strings.Contains(name, "/") { // host/session → linked external session
		for _, a := range discoverAll(true) {
			if a.Name == name {
				return a, true
			}
		}
	}
	return Pane{}, false
}

func sidebarPane() string {
	s, _ := tmux("show-option", "-gv", "@tade_sidebar")
	return s
}

// stagePane is the pane currently displayed next to the sidebar.
func stagePane() string {
	out, _ := tmux("list-panes", "-t", uiSession+":0", "-F", "#{pane_id}")
	sb := sidebarPane()
	for _, id := range strings.Split(out, "\n") {
		if id != "" && id != sb {
			return id
		}
	}
	return ""
}

// show swaps an agent pane into the stage next to the sidebar.
func show(paneID string, focus bool) error {
	st := stagePane()
	if st == "" || st == paneID {
		if focus && st != "" {
			_, err := tmux("select-pane", "-t", st)
			return err
		}
		return nil
	}
	args := []string{"swap-pane", "-s", paneID, "-t", st}
	if !focus {
		args = append(args, "-d")
	}
	if _, err := tmux(args...); err != nil {
		return err
	}
	if focus {
		_, err := tmux("select-pane", "-t", paneID)
		return err
	}
	_, err := tmux("select-pane", "-t", sidebarPane())
	return err
}

func welcomePane() string {
	ps, _ := listPanes()
	for _, p := range ps {
		if p.Kind == "welcome" {
			return p.ID
		}
	}
	return ""
}

func killAgent(p Pane) error {
	if stagePane() == p.ID {
		if w := welcomePane(); w != "" {
			_ = show(w, false)
		}
	}
	_, err := tmux("kill-pane", "-t", p.ID)
	if p.Tree != "" {
		if kept := removeWorktree(p.Project, p.Tree); kept != nil {
			err = kept
		}
	}
	autosaveSession()
	return err
}

// keptTree reports a worktree that git would not remove: it still holds work.
type keptTree struct{ tree, why string }

func (k *keptTree) Error() string { return "worktree kept at " + k.tree + " (" + k.why + ")" }

// removeWorktree removes a clean worktree. It never forces: uncommitted or untracked files keep the folder.
// status.showUntrackedFiles is pinned because a user setting of "no" would let git delete untracked files.
func removeWorktree(project, tree string) error {
	if _, err := os.Stat(tree); os.IsNotExist(err) {
		return nil
	}
	out, err := git(project, "-c", "status.showUntrackedFiles=normal", "worktree", "remove", tree)
	if err == nil {
		return nil
	}
	if out == "" {
		out = err.Error()
	}
	return &keptTree{tree, strings.ReplaceAll(out, "\n", " ")}
}

type SpawnOpts struct {
	Name, Kind, Role, Model, Dir, Project, Mode, Tree string
	Argv                                              []string
	LogFile                                           string
	NoWrap                                            bool
	Sid                                               string // Claude conversation id, when tade knows it
	Pane                                              string // finished agent whose pane, and so its row, is reused
}

// spawn starts an agent in its own hidden window; the vault wrapper (_exec) injects secrets.
func spawn(o SpawnOpts) (string, error) {
	if !serverUp() {
		return "", fmt.Errorf("tade server not running (run `tade` first)")
	}
	var perr error
	if o.Pane == "" {
		_, perr = tmux("has-session", "-t", poolSession)
	}
	common := []string{"-d", "-P", "-F", "#{pane_id}"}
	tail := []string{"-c", o.Dir,
		"-e", "TADE_NAME=" + o.Name, "-e", "TADE_SOCKET=" + socket(), "-e", "TADE_HOME=" + homeDir()}
	var args []string
	if o.Pane != "" { // without -k: tmux refuses when the pane still runs something
		args = []string{"respawn-pane", "-t", o.Pane}
	} else if perr != nil { // first agent: the pool session is born with it (AC29)
		args = append(append([]string{"new-session"}, common...), "-s", poolSession)
	} else {
		args = append(append([]string{"new-window"}, common...), "-t", poolSession+":")
	}
	if o.Pane == "" {
		args = append(args, "-n", o.Name)
	}
	args = append(args, tail...)
	if !o.NoWrap {
		args = append(args, selfPath(), "_exec", "--agent", o.Kind)
		if o.LogFile != "" {
			args = append(args, "--log", o.LogFile)
		}
		args = append(args, "--")
	}
	for _, a := range o.Argv { // a prompt is one of them
		args = append(args, tmuxArg(a))
	}
	id, err := tmux(args...)
	if o.Pane != "" {
		id = o.Pane // respawn-pane prints nothing
	}
	if err != nil && perr != nil { // lost a race creating the pool: add a window instead
		args[0], args[len(common)+1], args[len(common)+2] = "new-window", "-t", poolSession+":"
		id, err = tmux(args...)
	}
	if err != nil {
		return "", err
	}
	for k, v := range map[string]string{"name": o.Name, "kind": o.Kind, "role": o.Role, "model": o.Model,
		"dir": o.Dir, "project": o.Project, "mode": o.Mode, "tree": o.Tree, "sid": o.Sid} {
		if v != "" {
			setPaneOpt(id, k, v)
		}
	}
	if o.Pane != "" { // what belonged to the finished run; role, pin and worktree stay with the row
		for k, v := range map[string]string{"model": o.Model, "sid": o.Sid, "phone": "", "replied": ""} {
			if v == "" {
				_, _ = tmux("set-option", "-p", "-u", "-t", id, "@tade_"+k)
			}
		}
	}
	if o.Kind == "claude" && o.Mode == "interactive" && hasRemoteControl(o.Argv) {
		setPaneOpt(id, "phone", "1") // `tade restore` starts it with Remote Control again (AC-ONEROW)
	}
	return id, nil
}

func capture(paneID string, lines int) string {
	out, _ := tmux("capture-pane", "-p", "-J", "-t", paneID, "-S", "-"+strconv.Itoa(lines))
	return out
}

var bufSeq atomic.Uint64

// bufName is a tmux paste buffer name no other send uses, so two sends at once can not swap their texts.
// The time is in it because a remote tmux may serve tade processes of several machines.
func bufName() string {
	return fmt.Sprintf("tade_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), bufSeq.Add(1))
}

// tmuxArg protects a text argument of a tmux command: tmux reads a trailing ";" of any argument as the end
// of the command and drops it; "\;" at the end stands for a literal ";".
func tmuxArg(s string) string {
	if strings.HasSuffix(s, ";") {
		return s[:len(s)-1] + `\;`
	}
	return s
}

// sendText types text into a pane, then presses Enter.
func sendText(paneID, text string) error {
	buf := bufName()
	if _, err := tmux("set-buffer", "-b", buf, "--", tmuxArg(text)); err != nil {
		return err
	}
	if _, err := tmux("paste-buffer", "-p", "-d", "-b", buf, "-t", paneID); err != nil {
		_, _ = tmux("delete-buffer", "-b", buf)
		return err
	}
	_, err := tmux(append([]string{"send-keys", "-t", paneID, "Enter"}, stampArgs(paneID)...)...)
	return err
}

// repliedOpt is the pane option that records "tade just sent input here" (unix ms). The batched poll reads it
// back, so every process that polls (sidebar, bridge, CLI) treats the pane as working until its screen changes.
const repliedOpt = "@tade_replied"

func nowMs() int64 { return time.Now().UnixMilli() }

// stampArgs is a tmux command suffix (";" chained) that stamps the pane in the same invocation as the send.
func stampArgs(id string) []string {
	return []string{";", "set-option", "-p", "-t", id, repliedOpt, strconv.FormatInt(nowMs(), 10)}
}

// stampPane stamps a pane (local or external) after input was sent to it.
func stampPane(p Pane) {
	if !p.Ext {
		_, _ = tmux("set-option", "-p", "-t", p.ID, repliedOpt, strconv.FormatInt(nowMs(), 10))
		return
	}
	_, _ = runOn(p.Host, p.tmuxCmd("set-option", "-p", "-t", p.ID, repliedOpt, strconv.FormatInt(nowMs(), 10)))
}

func uniqueName(base string) string {
	base = cleanName(base)
	if base == "" {
		base = "agent"
	}
	as, _ := agents()
	used := map[string]bool{}
	for _, a := range as {
		used[a.Name] = true
	}
	if !used[base] {
		return base
	}
	for i := 2; ; i++ {
		n := fmt.Sprintf("%s-%d", base, i)
		if !used[n] {
			return n
		}
	}
}

// buildID identifies the running binary (short sha256 of the executable), so install.sh can tell
// whether a live tade server was started by an older build.
func buildID() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

const capMark = "@@TADE:"

// captureBatch captures the screens of many panes with ONE call per host: a single tmux invocation
// (commands chained with ";") for this server, one sh/ssh script per remote or linked host.
// The result is keyed by Pane.key(). Dead panes are skipped.
func captureBatch(ps []Pane, lines int) map[string]string {
	res, _ := captureBatchMeta(ps, lines)
	return res
}

// capMeta is what the batched poll learns about a pane besides its text (same tmux call, no extra
// round trip): where the cursor is and when tade last sent it input.
type capMeta struct {
	Known    bool  // cursor position is valid
	CurIdx   int   // index of the cursor's line in the (trailing-trimmed) capture text, may be >= number of lines
	CurX     int   // cursor column
	RepliedM int64 // unix ms of the last reply sent through tade (0 = never)
	W, H     int   // pane size (0 = unknown)
}

// metaFmt is appended to the pane id in the capture marker line.
const metaFmt = sep + "#{cursor_y}" + sep + "#{cursor_x}" + sep + "#{pane_height}" + sep + "#{@tade_replied}" + sep + "#{pane_width}"

func captureBatchMeta(ps []Pane, lines int) (map[string]string, map[string]capMeta) {
	res := map[string]string{}
	metas := map[string]capMeta{}
	var local []Pane
	byHost := map[string][]Pane{}
	for _, p := range ps {
		switch {
		case p.Dead:
		case !p.Ext:
			local = append(local, p)
		default:
			byHost[p.Host] = append(byHost[p.Host], p)
		}
	}
	span := "-" + strconv.Itoa(lines)
	for len(local) > 0 {
		n := len(local)
		if n > 200 {
			n = 200
		}
		chunk := local[:n]
		local = local[n:]
		var args []string
		for i, p := range chunk {
			if i > 0 {
				args = append(args, ";")
			}
			args = append(args, "display-message", "-p", "-t", p.ID, capMark+"#{pane_id}"+metaFmt, ";",
				"capture-pane", "-p", "-J", "-t", p.ID, "-S", span)
		}
		args = append(args, ";", "display-message", "-p", capMark+"END") // sentinel: no pane section is last, so blank rows survive
		out, _ := tmux(args...)
		byID, byMeta := splitCaptureMeta(out)
		for _, p := range chunk {
			res[p.key()] = byID[p.ID]
			if m, ok := byMeta[p.ID]; ok {
				metas[p.key()] = m
			}
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for h, group := range byHost {
		wg.Add(1)
		go func(h string, group []Pane) {
			defer wg.Done()
			var b strings.Builder
			for _, p := range group {
				fmt.Fprintf(&b, "printf '%%s' %s; %s 2>/dev/null || echo; %s 2>/dev/null; ", shellQuote(capMark+p.key()),
					p.tmuxCmd("display-message", "-p", "-t", p.ID, metaFmt),
					p.tmuxCmd("capture-pane", "-p", "-J", "-t", p.ID, "-S", span))
			}
			out, _ := runOn(h, b.String())
			m, mm := splitCaptureMeta(out)
			mu.Lock()
			for _, p := range group {
				res[p.key()] = m[p.key()]
				if x, ok := mm[p.key()]; ok {
					metas[p.key()] = x
				}
			}
			mu.Unlock()
		}(h, group)
	}
	wg.Wait()
	return res, metas
}

// splitCapture cuts "@@TADE:<id>\n<screen>" sections apart.
func splitCapture(out string) map[string]string {
	m, _ := splitCaptureMeta(out)
	return m
}

// splitCaptureMeta also parses the optional "<id>|^|cursor_y|^|cursor_x|^|pane_height|^|replied|^|pane_width" marker.
func splitCaptureMeta(out string) (map[string]string, map[string]capMeta) {
	m := map[string]string{}
	metas := map[string]capMeta{}
	var cur string
	var meta []string
	var buf []string
	flush := func() {
		if cur == "" {
			return
		}
		raw := buf // every row of the capture, blank ones included (the next marker / sentinel ends the section)
		m[cur] = strings.TrimRight(strings.Join(buf, "\n"), "\n")
		if len(meta) >= 4 {
			y, e1 := strconv.Atoi(meta[0])
			x, _ := strconv.Atoi(meta[1])
			h, e2 := strconv.Atoi(meta[2])
			rep, _ := strconv.ParseInt(strings.TrimSpace(meta[3]), 10, 64)
			cm := capMeta{CurX: x, RepliedM: rep, H: h}
			if len(meta) >= 5 {
				cm.W, _ = strconv.Atoi(strings.TrimSpace(meta[4]))
			}
			// Count from the bottom: -J joins wrapped rows, so only the rows below the cursor are reliable.
			if idx := len(raw) - 1 - (h - 1 - y); e1 == nil && e2 == nil && h > 0 && y >= 0 && y < h && idx >= 0 {
				cm.CurIdx = idx
				cm.Known = true
			}
			metas[cur] = cm
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, capMark) {
			flush()
			f := strings.Split(strings.TrimPrefix(l, capMark), sep)
			cur, meta, buf = f[0], f[1:], nil
			continue
		}
		buf = append(buf, l)
	}
	flush()
	delete(m, "END")
	return m, metas
}
