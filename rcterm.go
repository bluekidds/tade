package main

// AC-RCTERM: a session started from Claude as a terminal. `tade follow` prints the transcript and keeps following it,
// strictly read-only. `tade takeover` stops the background copy and continues the conversation as a tade agent.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
)

const (
	followWindow  = 1 << 20 // how much of the end of an existing transcript is read (shown, and for the state words)
	followLineMax = 4 << 20 // a longer line (pictures) is skipped
	followMark    = "tadefollow "
)

var (
	followPoll     = 500 * time.Millisecond
	takeoverSettle = 2 * time.Second  // time for Claude to start a new copy of what was just stopped
	takeoverReady  = 20 * time.Second // the longest wait for the new session to take input
	takeoverPoll   = 250 * time.Millisecond
)

// compiled on first use (see lazyRe)
var (
	// whole escape sequences (CSI, OSC, DCS/APC/PM, two-byte), so that no "[31m" is left behind
	escSeqRe = lazyRe(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[P^_][^\x1b]*(?:\x1b\\)?|\x1b.?`)
	// system reminders inside an otherwise human message
	reminderRe = lazyRe(`(?s)<system-reminder[^>]*>.*?</system-reminder[^>]*>`)
	// a message from another Claude session
	peerTagRe = lazyRe(`(?s)<(?:cross-session-message|agent-message)(?:\s[^>]*)?>(.*?)</(?:cross-session-message|agent-message)>`)
	useErrRe  = lazyRe(`</?tool_use_error>`)
)

const peerPrefix = "Another Claude session sent a message"

// ---- finding the session ----------------------------------------------------------------------------

// savedHost turns the label of a saved host (the "host" of a row) into its ssh destination.
func savedHost(h string) string {
	hs := loadHosts()
	if h == "" || contains(hs, h) {
		return h
	}
	for _, s := range hs {
		if hostLabel(s) == h {
			return s
		}
	}
	return h
}

// findRemote resolves a ref of `tade rc`.
func findRemote(target, hostFlag string) (remoteRow, error) {
	hostFlag = savedHost(hostFlag)
	if label, _, ok := strings.Cut(target, "/"); ok && hostFlag == "" { // only that host is asked
		if label == "local" {
			hostFlag = "local"
		} else if h := savedHost(label); contains(loadHosts(), h) {
			hostFlag = h
		}
	}
	var match []remoteRow
	for _, r := range listRemoteAll(hostFlag) {
		if r.Ref == target {
			match = append(match, r)
		}
	}
	switch len(match) {
	case 0:
		return remoteRow{}, fmt.Errorf("no session %q started from Claude (see `tade rc`)", target)
	case 1:
		return match[0], nil
	}
	return remoteRow{}, fmt.Errorf("%q is ambiguous (%d matches); nothing changed", target, len(match))
}

// ---- rendering --------------------------------------------------------------------------------------

// viewState is what the renderer carries from line to line.
type viewState struct {
	width   int
	started bool
	n       int                // lines seen
	said    map[string]saidMsg // recent messages, to show a queued one only once
}

type saidMsg struct {
	queued bool
	n      int
}

// how many transcript lines apart a queued command and a user line with the same text are still one message
const sameMessage = 20

// again reports whether this message was just shown in its other form (queued command / user line).
func (st *viewState) again(text string, queued bool) bool {
	key := collapseWS(text)
	if old, ok := st.said[key]; ok && old.queued != queued && st.n-old.n <= sameMessage {
		delete(st.said, key)
		return true
	}
	if st.said == nil {
		st.said = map[string]saidMsg{}
	}
	for k, old := range st.said {
		if st.n-old.n > sameMessage {
			delete(st.said, k)
		}
	}
	st.said[key] = saidMsg{queued, st.n}
	return false
}

type vline struct {
	Type              string `json:"type"`
	IsMeta            bool   `json:"isMeta"`
	IsSidechain       bool   `json:"isSidechain"`
	IsCompactSummary  bool   `json:"isCompactSummary"`
	IsTranscriptExtra bool   `json:"isVisibleInTranscriptOnly"`
	Message           struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// queuedCommand is a message sent while a turn was running.
type queuedCommand struct {
	Attachment struct {
		Type   string          `json:"type"`
		Prompt json.RawMessage `json:"prompt"`
		Origin struct {
			Kind string `json:"kind"`
		} `json:"origin"`
	} `json:"attachment"`
}

type vblock struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   map[string]any  `json:"input"`
	IsError bool            `json:"is_error"`
	Content json.RawMessage `json:"content"`
}

func contentBlocks(raw json.RawMessage) []vblock {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []vblock{{Type: "text", Text: s}}
	}
	var bs []vblock
	if json.Unmarshal(raw, &bs) != nil {
		return nil
	}
	return bs
}

// plainText removes escape sequences and control characters; line breaks stay.
func plainText(s string) string {
	s = escSeqRe().ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\t", "    ")
	s = strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.Trim(strings.TrimRight(s, " \n"), "\n")
}

func oneLine(s string) string { return collapseWS(plainText(s)) }

// otherAttachment: an attachment line that is not a queued command. Claude writes these with 190 KB and more, so
// they are dropped before any parsing. Quotes inside JSON strings are escaped, so these bytes are always structure;
// a line that also names a user or assistant type is left to the parser. rcStateAwk has the same test.
func otherAttachment(line []byte) bool {
	has := func(s string) bool { return bytes.Contains(line, []byte(s)) }
	return has(`"type":"attachment"`) && !has(`"queued_command"`) && !has(`"type":"user"`) && !has(`"type":"assistant"`)
}

// renderLine turns one transcript line into terminal text ("" = nothing to show). Lines end with "\n".
func renderLine(line []byte, st *viewState) string {
	if otherAttachment(line) {
		return ""
	}
	var j vline
	if json.Unmarshal(line, &j) != nil || j.IsSidechain || j.IsCompactSummary || j.IsTranscriptExtra {
		return ""
	}
	st.n++
	var out strings.Builder
	switch j.Type {
	case "attachment":
		var q queuedCommand
		if json.Unmarshal(line, &q) != nil || q.Attachment.Type != "queued_command" {
			return ""
		}
		kind := q.Attachment.Origin.Kind
		if kind != "human" && kind != "peer" {
			return ""
		}
		for _, b := range contentBlocks(q.Attachment.Prompt) {
			if b.Type == "text" {
				renderUser(&out, st, b.Text, kind == "peer", kind, true)
			}
		}
	case "user":
		for _, b := range contentBlocks(j.Message.Content) {
			switch b.Type {
			case "text":
				renderUser(&out, st, b.Text, j.IsMeta, "", false)
			case "tool_result":
				if b.IsError && !j.IsMeta {
					msg := oneLine(useErrRe().ReplaceAllString(userText(b.Content), " "))
					if msg == "" {
						msg = "error"
					}
					out.WriteString(truncCells("  ⎿ "+msg, st.width) + "\n")
					st.started = true
				}
			}
		}
	case "assistant":
		if j.IsMeta {
			return ""
		}
		for _, b := range contentBlocks(j.Message.Content) {
			switch b.Type {
			case "text":
				st.entry(&out, "⏺ ", b.Text)
			case "tool_use":
				if t := sentText(b.Name, b.Input); t != "" {
					st.entry(&out, "⏺ ", t)
					continue
				}
				st.gap(&out)
				call := oneLine(b.Name)
				if arg := shortArg(b.Input); arg != "" {
					call += "(" + arg + ")"
				}
				out.WriteString(truncCells("⏺ "+call, st.width) + "\n")
			}
		}
	}
	return out.String()
}

// renderUser shows one text block of a user line: the person, another Claude session, or nothing.
// kind is the origin of a queued command ("" for a user line).
func renderUser(out *strings.Builder, st *viewState, text string, meta bool, kind string, queued bool) {
	t := strings.TrimSpace(reminderRe().ReplaceAllString(text, ""))
	if kind == "peer" || strings.HasPrefix(t, peerPrefix) || strings.HasPrefix(t, "<cross-session-message") || strings.HasPrefix(t, "<agent-message") {
		if m := peerTagRe().FindStringSubmatch(t); m != nil {
			t = m[1]
		} else {
			t = strings.TrimLeft(strings.TrimPrefix(t, peerPrefix), ": \n")
		}
		if t = strings.TrimSpace(rcUnescape(t)); !st.again(t, queued) {
			st.entry(out, "↪ from Claude: ", t)
		}
		return
	}
	if meta {
		return
	}
	wrapped := strings.HasPrefix(t, "<") && (strings.Contains(t, "<message ") || strings.Contains(t, "<cited "))
	if wrapped || noisePrompt(t) {
		t = wrappedHumanAs(t, func(s string) string { return strings.TrimSpace(plainText(s)) })
	}
	if t != "" && !st.again(t, queued) {
		st.entry(out, "❯ ", t)
	}
}

func (st *viewState) gap(out *strings.Builder) {
	if st.started {
		out.WriteByte('\n')
	}
	st.started = true
}

// entry writes one block of text behind a marker, wrapped to the width.
func (st *viewState) entry(out *strings.Builder, mark, text string) {
	text = plainText(text)
	if strings.TrimSpace(text) == "" {
		return
	}
	st.gap(out)
	wrapCells(out, mark, text, st.width)
}

func cellWidth(s string) (n int) {
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

// truncCells cuts s to at most w cells, with "…".
func truncCells(s string, w int) string {
	if cellWidth(s) <= w {
		return s
	}
	n := 0
	for i, r := range s {
		if n+runeWidth(r) > w-1 {
			return s[:i] + "…"
		}
		n += runeWidth(r)
	}
	return s
}

// wrapCells wraps text by display cells; the first line starts with mark, the others are indented by two.
// Words stay whole where they fit; wide (CJK) characters may break anywhere.
func wrapCells(out *strings.Builder, mark, text string, width int) {
	width = max(width, 20)
	prefix := mark
	for _, line := range strings.Split(text, "\n") {
		var cur strings.Builder
		cur.WriteString(prefix)
		cells, empty := cellWidth(prefix), true
		flush := func() {
			out.WriteString(strings.TrimRight(cur.String(), " ") + "\n")
			cur.Reset()
			cur.WriteString("  ")
			cells, empty = 2, true
		}
		put := func(unit string, w int) {
			cur.WriteString(unit)
			cells += w
			empty = false
		}
		for i := 0; i < len(line); {
			// the next unit: one space, one wide character, or a run of other characters
			j, w := i, 0
			for k, r := range line[i:] {
				rw := runeWidth(r)
				if k > 0 && (r == ' ' || rw > 1) {
					break
				}
				j, w = i+k+len(string(r)), w+rw
				if r == ' ' || rw > 1 {
					break
				}
			}
			unit := line[i:j]
			i = j
			if cells+w > width && !empty {
				flush()
				if unit == " " {
					continue
				}
			}
			if cells+w <= width {
				put(unit, w)
				continue
			}
			for _, r := range unit { // longer than a whole line
				if cells+runeWidth(r) > width && !empty {
					flush()
				}
				put(string(r), runeWidth(r))
			}
		}
		out.WriteString(strings.TrimRight(cur.String(), " ") + "\n")
		prefix = "  "
	}
}

// shortArg is the one argument shown with a tool call.
func shortArg(in map[string]any) string {
	keys := []string{"command", "file_path", "path", "notebook_path", "pattern", "query", "url", "description", "prompt", "skill"}
	rest := make([]string, 0, len(in))
	for k := range in {
		rest = append(rest, k)
	}
	sort.Strings(rest)
	for _, k := range append(keys, rest...) {
		if s, ok := in[k].(string); ok {
			if s = oneLine(s); s != "" {
				return truncRunes(s, 200)
			}
		}
	}
	return ""
}

// sentText is what a session says to the person through a tool; "" = an ordinary tool call.
// wrap_up is shown as its recap, the question (ask) and the labels of its actions.
func sentText(tool string, in map[string]any) string {
	var keys []string
	list := "options"
	switch {
	case strings.HasSuffix(tool, "post_message"):
		keys = []string{"text"}
	case strings.HasSuffix(tool, "request_decision"):
		keys = []string{"question"}
	case strings.HasSuffix(tool, "wrap_up"):
		keys, list = []string{"recap", "ask"}, "actions"
	default:
		return ""
	}
	var parts []string
	for _, k := range keys {
		if s, ok := in[k].(string); ok && strings.TrimSpace(s) != "" {
			parts = append(parts, s)
		}
	}
	if !strings.HasSuffix(tool, "post_message") {
		opts, _ := in[list].([]any)
		for _, o := range opts {
			label, ok := o.(string)
			if m, isMap := o.(map[string]any); isMap {
				label, ok = m["label"].(string)
			}
			if ok && label != "" {
				parts = append(parts, "• "+label)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// ---- following --------------------------------------------------------------------------------------

// lineSplitter cuts a byte stream into lines of at most followLineMax bytes; longer ones are dropped.
type lineSplitter struct {
	buf  []byte
	skip bool // drop everything up to the next newline
	emit func([]byte)
}

func (ls *lineSplitter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part = p[:i]
		}
		if !ls.skip && len(ls.buf)+len(part) > followLineMax {
			ls.buf, ls.skip = nil, true
		}
		if !ls.skip {
			ls.buf = append(ls.buf, part...)
		}
		if i < 0 {
			break
		}
		p = p[i+1:]
		line, skipped := ls.buf, ls.skip
		ls.skip = false
		if !skipped {
			ls.emit(line)
		}
		if ls.buf = ls.buf[:0]; cap(ls.buf) > 64<<10 {
			ls.buf = nil
		}
	}
	return n, nil
}

func (ls *lineSplitter) reset(skip bool) { ls.buf, ls.skip = nil, skip }

type follower struct {
	out   io.Writer
	width func() int
	stop  <-chan struct{}
	st    viewState
}

func (fw *follower) line(l []byte) {
	select {
	case <-fw.stop:
		return
	default:
	}
	fw.st.width = fw.width()
	if s := renderLine(l, &fw.st); s != "" {
		_, _ = io.WriteString(fw.out, s)
	}
}

// transcriptPath is the newest transcript file of sid on this Mac.
func transcriptPath(sid string) string {
	m, _ := filepath.Glob(filepath.Join(projectsDir(), "*", sid+".jsonl"))
	best, at := "", time.Time{}
	for _, p := range m {
		if fi, err := os.Stat(p); err == nil && (best == "" || fi.ModTime().After(at)) {
			best, at = p, fi.ModTime()
		}
	}
	return best
}

var errNoTranscript = errors.New("no conversation file for that session (nothing has been said yet, or it was removed)")

// run follows the transcript of sid on host until stop is closed.
func (fw *follower) run(host, sid string) error {
	if !sessIDRe().MatchString(sid) {
		return fmt.Errorf("bad session id")
	}
	if isLocalHost(host) {
		return fw.local(sid)
	}
	return fw.remote(host, sid)
}

func (fw *follower) local(sid string) error {
	path := transcriptPath(sid)
	if path == "" {
		return errNoTranscript
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	ls := &lineSplitter{emit: fw.line}
	var off int64
	// seek starts reading at byte `from`; unless it is the start of the file, the first line is cut and dropped
	seek := func(from int64) error {
		off = max(from, 0)
		ls.reset(off > 0)
		_, err := f.Seek(off, io.SeekStart)
		return err
	}
	// one byte before the window: when that byte is a newline, no whole line is lost
	if err := seek(info.Size() - followWindow - 1); err != nil {
		return err
	}
	chunk := make([]byte, 32<<10)
	tick := time.NewTicker(followPoll)
	defer tick.Stop()
	for {
		for {
			select {
			case <-fw.stop:
				return nil
			default:
			}
			n, err := f.Read(chunk)
			off += int64(n)
			_, _ = ls.Write(chunk[:n])
			if err != nil || n == 0 {
				break
			}
		}
		select {
		case <-fw.stop:
			return nil
		case <-tick.C:
		}
		now, err := os.Stat(path)
		if err != nil {
			continue // being replaced
		}
		if !os.SameFile(now, info) {
			nf, err := os.Open(path)
			if err != nil {
				continue
			}
			f.Close()
			f, info = nf, now
		} else if now.Size() >= off {
			continue
		}
		// replaced or shortened: go on from its end
		if err := seek(now.Size() - 1); err != nil {
			return err
		}
	}
}

// remoteFollowScript prints "tadefollow <bytes skipped>" and then the transcript as it grows. It runs under sh or zsh
// (the login shell). It reads the new bytes with tail once a second instead of `tail -f`: that one starts a rewritten
// file from the top. ssh's stdin is held open by the viewer: at end of file the loop is stopped and waited for, so
// nothing stays behind on the host. A replaced or shortened file goes on from its end.
func remoteFollowScript(sid string) string {
	w, w1 := strconv.Itoa(followWindow), strconv.Itoa(followWindow+1)
	return `[ -n "$ZSH_VERSION" ] && setopt nonomatch; d="${TADE_CLAUDE_PROJECTS:-$HOME/.claude/projects}"; f=; ` +
		`for x in "$d"/*/` + sid + `.jsonl; do [ -f "$x" ] && { [ -z "$f" ] || [ "$x" -nt "$f" ]; } && f=$x; done; ` +
		`[ -n "$f" ] || { echo "` + followMark + `none"; exit 0; }; ` +
		`( q=; trap 'q=1' TERM; n=$(($(wc -c < "$f"))); c=0; [ "$n" -gt ` + w + ` ] && c=$((n-` + w1 + `)); i=$(ls -i "$f"); echo "` + followMark + `$c"; ` +
		`while [ -z "$q" ]; do if [ -f "$f" ]; then m=$(($(wc -c < "$f"))); j=$(ls -i "$f"); ` +
		`if [ "$m" -lt "$c" ] || [ "$j" != "$i" ]; then i=$j; c=0; [ "$m" -gt 0 ] && c=$((m-1)); echo; echo "` + followMark + `$c"; fi; ` +
		`[ "$m" -gt "$c" ] && tail -c +$((c+1)) "$f" | head -c $((m-c)); c=$m; fi; sleep 1; done ) </dev/null & w=$!; ` +
		`cat >/dev/null; kill $w 2>/dev/null; wait $w 2>/dev/null; true`
}

// followSSH is the one child of a remote follow (replaced in tests). Not -tt: stdin must reach the script as a pipe.
var followSSH = func(host, script string) *exec.Cmd {
	alive := []string{"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3"}
	return exec.Command("ssh", append(alive, sshArgs(host, pathFix+script)...)...)
}

func (fw *follower) remote(host, sid string) error {
	c := followSSH(host, remoteFollowScript(sid))
	in, err := c.StdinPipe()
	if err != nil {
		return err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	quit := make(chan struct{})
	chunks := make(chan []byte)
	go func() {
		defer close(chunks)
		r := bufio.NewReader(out)
		for {
			b := make([]byte, 32<<10)
			n, err := r.Read(b)
			if n > 0 {
				select {
				case chunks <- b[:n]:
				case <-quit:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() {
		close(quit)
		in.Close() // the script sees end of file and stops its tail
		done := make(chan struct{})
		go func() { _ = c.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = c.Process.Kill()
			<-done
		}
	}()
	var missing bool
	ls := &lineSplitter{}
	ls.emit = func(l []byte) {
		rest, ok := strings.CutPrefix(string(l[:min(len(l), 64)]), followMark)
		if !ok {
			fw.line(l)
			return
		}
		if rest == "none" {
			missing = true
		} else if o, err := strconv.ParseInt(rest, 10, 64); err == nil {
			ls.skip = o > 0
		}
	}
	for {
		select {
		case <-fw.stop:
			return nil
		case b, ok := <-chunks:
			if !ok {
				return fmt.Errorf("the connection to %s ended", hostLabel(host))
			}
			_, _ = ls.Write(b)
			if missing {
				return errNoTranscript
			}
		}
	}
}

// crlfWriter adds the carriage returns a raw terminal does not.
type crlfWriter struct{ w io.Writer }

func (c crlfWriter) Write(p []byte) (int, error) {
	if _, err := c.w.Write(bytes.ReplaceAll(p, []byte("\n"), []byte("\r\n"))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// readQuitKeys reads and discards typed keys; q, Ctrl-C and Ctrl-D quit.
func readQuitKeys(r io.Reader, quit func()) {
	b := make([]byte, 64)
	for {
		n, err := r.Read(b)
		if slices.ContainsFunc(b[:n], func(k byte) bool { return k == 'q' || k == 3 || k == 4 }) || err != nil || n == 0 {
			quit()
			return
		}
	}
}

// followTerminal runs the viewer on this process's terminal. The tty mode is restored on every way out.
func followTerminal(host, sid string) error {
	stop := make(chan struct{})
	var once sync.Once
	quit := func() { once.Do(func() { close(stop) }) }
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	go func() {
		select {
		case <-sigs:
			quit()
		case <-stop:
		}
	}()
	defer quit()

	var width atomic.Int32
	width.Store(80)
	if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n > 0 {
		width.Store(int32(n))
	}
	var out io.Writer = os.Stdout
	if fi, err := os.Stdout.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
			if saved := stty(tty, "-g"); saved != "" {
				winch := make(chan os.Signal, 1)
				signal.Notify(winch, syscall.SIGWINCH)
				defer signal.Stop(winch)
				size := func() { w, _ := termSize(); width.Store(int32(w)) }
				size()
				stty(tty, "raw", "-echo")
				defer stty(tty, saved)
				out = crlfWriter{os.Stdout}
				go readQuitKeys(tty, quit)
				go func() {
					for {
						select {
						case <-winch:
							size()
						case <-stop:
							return
						}
					}
				}()
			}
		}
	}
	fw := &follower{out: out, width: func() int { return int(width.Load()) }, stop: stop}
	return fw.run(host, sid)
}

func cmdFollow(f flags) int {
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade follow <ref|session-id> [--host H]"))
	}
	target, host := f.pos[0], savedHost(f.get("host"))
	sid := target
	if !sessIDRe().MatchString(target) {
		r, err := findRemote(target, host)
		if err != nil {
			return die(err)
		}
		host, sid = r.rawHost, r.SessionID
	}
	if err := followTerminal(host, sid); err != nil {
		return die(err)
	}
	return 0
}

// ---- tade takeover ----------------------------------------------------------------------------------

// sessionsOn reads the session files of host.
func sessionsOn(host string) ([]sessEntry, error) {
	if isLocalHost(host) {
		if _, err := os.ReadDir(sessionsDir()); err != nil {
			return nil, err
		}
		return readLocalSessions(), nil
	}
	out, err := protRunOn(host, remoteLooseScript)
	if err != nil {
		return nil, err
	}
	return parseLooseOutput(out), nil
}

// sessionHolder returns the pid of a live process whose session file names sid (0 = none).
func sessionHolder(host, sid string) (int, error) {
	es, err := sessionsOn(host)
	if err != nil {
		return 0, err
	}
	for _, e := range es {
		if e.alive && e.sf.SessionID == sid {
			// one that has ended and is not collected yet holds nothing (see confirmAlive); unsure counts as alive
			if alive, err := aliveOn(host, e.sf.Pid); err != nil || alive {
				return e.sf.Pid, nil
			}
		}
	}
	return 0, nil
}

// waitReady waits until the terminal session of sid can take input: its session file, a live process and a status
// other than busy. A copy hosted in the background does not count. status is that of the session found.
func waitReady(host, sid string) (status string, ready bool) {
	deadline := time.Now().Add(takeoverReady)
	for {
		es, _ := sessionsOn(host) // unreadable for a moment: asked again
		for _, e := range es {
			hosted := e.sf.Entrypoint == "sdk-cli" || e.sf.Entrypoint == "claude-desktop"
			if e.alive && !hosted && e.sf.SessionID == sid && e.sf.Status != "busy" {
				return e.sf.Status, true
			}
		}
		if !time.Now().Before(deadline) {
			return "", false
		}
		time.Sleep(takeoverPoll)
	}
}

// findDesktop resolves a ref of a live desktop-hosted session that has no Claude app entry.
func findDesktop(target, hostFlag string) (remoteRow, bool) {
	host, pid, sid, err := findLoose(target, savedHost(hostFlag))
	if err != nil || sid == "" {
		return remoteRow{}, false
	}
	rows, err := listLooseHost(host)
	if err != nil {
		return remoteRow{}, false
	}
	for _, l := range rows {
		if l.Pid == pid && l.SessionID == sid && l.Alive && l.Entrypoint == "claude-desktop" && l.bridge == "" {
			return remoteRow{Ref: l.Ref, Host: l.Host, Pid: l.Pid, SessionID: l.SessionID, Cwd: l.Cwd, Name: l.Name, Project: l.Project, rawHost: host}, true
		}
	}
	return remoteRow{}, false
}

// notReady is part of both notes of takeover.
const notReady = "is not ready for typing"

// withRemoteControl adds --remote-control unless the kept flags already have it.
func withRemoteControl(kept []string) []string {
	for _, k := range kept {
		if k == "--remote-control" || strings.HasPrefix(k, "--remote-control=") {
			return kept
		}
	}
	return append(kept, "--remote-control")
}

// runTakeover is `tade takeover`. The confirmation text goes to w.
func runTakeover(cfg Config, target, hostFlag string, yes bool, w io.Writer, project ...bool) (res protectResult, err error) {
	fail := func(err error) (protectResult, error) { return protectResult{Code: 1}, err }
	row, err := findRemote(target, hostFlag)
	if err != nil {
		// hosted by the Claude desktop app without an entry in the Claude app (AC-ELSEWHERE)
		r, ok := findDesktop(target, hostFlag)
		if !ok {
			return fail(err)
		}
		row = r
	}
	entry := row.BridgeID != ""
	host, pid := row.rawHost, row.Pid
	if row.CopyOf != "" {
		return fail(fmt.Errorf("Claude started this conversation a second time; continue in %s; nothing changed", row.CopyOf))
	}
	e, err := readSessionOn(host, pid)
	if err != nil {
		return fail(err)
	}
	sf := e.sf
	var anc map[int]bool
	if isLocalHost(host) {
		anc = localAncestors()
	}
	switch {
	case sf.SessionID != row.SessionID:
		return fail(otherConversation(sf, row.SessionID))
	case entry && !isRemoteSession(sessEntry{sf, true}), !entry && (sf.Entrypoint != "claude-desktop" || !isInteractive(sf)):
		return fail(fmt.Errorf("pid %d is no longer a session started from Claude; nothing changed", pid))
	case anc[pid]:
		return fail(fmt.Errorf("cannot take over the session that runs this command"))
	}
	hasTr, err := hasTranscriptOn(host, sf.SessionID)
	if err != nil {
		return fail(fmt.Errorf("could not check the conversation on %s: %v; nothing changed", hostLabel(host), err))
	}
	if !hasTr {
		return fail(fmt.Errorf("nothing to resume: session %s has no messages; nothing changed", sf.SessionID))
	}
	if anyway := len(project) > 0 && project[0]; !anyway {
		switch {
		case row.Project == nil:
			return fail(fmt.Errorf("cannot tell whether a Claude project runs this one; nothing changed (--project takes it over anyway)"))
		case *row.Project:
			return fail(fmt.Errorf("a Claude project runs this one; taking it over would cut the project off; nothing changed (--project does it anyway)"))
		}
	}
	if !yes {
		flag := ""
		if entry {
			flag = " --remote-control"
		}
		fmt.Fprintf(w, "take over %s (pid %d on %s): the background copy stops, and the conversation continues here as a Tade agent (claude --resume %s%s).\n",
			row.Name, pid, hostLabel(host), shortSID(sf.SessionID), flag)
		if entry || row.Project == nil || *row.Project {
			fmt.Fprintln(w, "Messages from the Claude project that started it will very likely no longer arrive, although they look sent.")
		}
		fmt.Fprintln(w, "Only --model, --effort and --remote-control are carried over; permission flags are not carried over, and the session starts in the permission mode that is the default on that machine, which may ask less or more than before.")
		if sf.Status == "busy" || sf.Status == "shell" {
			fmt.Fprintln(w, "It is working now: the work it is doing, background jobs included, is interrupted.")
		}
		if entry {
			fmt.Fprintln(w, "On your phone and on claude.ai it continues under a new entry. Do not use the old one.")
		}
		if sf.Entrypoint == "claude-desktop" {
			fmt.Fprintln(w, "The Claude desktop app may start its own copy again when it gets a new message; close it there to avoid two copies.")
		}
		fmt.Fprintln(w, "re-run with --yes to continue")
		return protectResult{Code: 2}, nil
	}
	kept, err := stopOriginal(host, sf, e.alive)
	if err != nil {
		return fail(err)
	}
	if entry {
		kept = withRemoteControl(kept)
	}
	hand := "claude " + strings.Join(append([]string{"--resume", sf.SessionID}, kept...), " ")
	time.Sleep(takeoverSettle)
	other, err := sessionHolder(host, sf.SessionID)
	if err != nil {
		return fail(fmt.Errorf("original stopped, but could not check that no new copy runs: %v; nothing started (by hand: %s)", err, hand))
	}
	if other != 0 {
		return fail(fmt.Errorf("original stopped, but Claude started it again (pid %d); nothing started, so there are never two copies", other))
	}
	sf.Name = row.Name
	if row.autoName {
		sf.Name = movedBase(row.title, sf.Cwd)
	}
	name, id, err := startResumed(cfg, host, sf, kept, false, entry)
	if err != nil {
		return fail(fmt.Errorf("original stopped, but the new session did not start: %v (start by hand: %s)", err, hand))
	}
	switch status, ready := waitReady(host, sf.SessionID); {
	case !ready:
		fmt.Fprintf(w, "note: %s %s yet (no ready report within %d s)\n", name, notReady, int(takeoverReady.Seconds()))
	case status == "waiting":
		fmt.Fprintf(w, "note: %s %s yet (it asks you something first)\n", name, notReady)
	}
	return protectResult{Name: name, PaneID: id}, nil
}

func cmdTakeover(cfg Config, f flags) int {
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade takeover <ref> [--host H] [--yes] [--project]"))
	}
	res, err := runTakeover(cfg, f.pos[0], f.get("host"), f.on("yes"), os.Stdout, f.on("project"))
	if err != nil {
		return die(err)
	}
	if res.Code == 0 {
		fmt.Println(res.Name)
	}
	return res.Code
}
