package main

// AC-PUSH: the sidebar learns from tmux which pane printed, instead of capturing every pane each 1.2 s.
//
// One `tmux -C` child, attached to a session of its own (watchSession). That session's current window is an
// empty pane without a process; the windows of tade's agents are linked into it (`link-window -d`). tmux
// reports output per pane (%output) for every window of the client's session, so one connection hears all
// agents; only panes that printed are captured, over the same connection, so the regular refresh starts no
// process. Whenever the connection is not there, the sidebar's 1.2 s polling does the work as before.
//
// Terminal focus: tmux counts a control client as a focused terminal on the current window of its session.
// That window is the empty one, so no program sees a focus event because of this client (AC-PUSH11). The
// current window is therefore never changed.
//
// The session has destroy-unattached set, so it goes when the sidebar ends or crashes, and the links with it.
//
// Panes the connection should not report (the sidebar itself, helpers) are PAUSED, never switched "off": when
// every attached client has a pane off, tmux stops reading that pane, which would freeze a detached sidebar.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	quietGap    = 300 * time.Millisecond // output after this long counts as "was quiet"
	coalesce    = 8 * time.Millisecond   // wait before capturing a pane that was quiet
	settleGap   = 60 * time.Millisecond  // the second capture after that
	silentGap   = 150 * time.Millisecond // a printing pane that stops this long is captured
	hintDelay   = 4 * time.Millisecond   // output that looks like a question
	hintEvery   = 200 * time.Millisecond // ... at most this often per pane
	busyEvery   = 2 * time.Second
	listEvery   = 1500 * time.Millisecond // consistency pass: added, renamed, killed, dead, inbox, stage
	noticeDelay = 5 * time.Millisecond    // a notification brings the pass forward
	newDelay    = 60 * time.Millisecond   // a new window gets its name a moment after it appears
	samePaint   = time.Second             // Tracker: two transcript changes closer than this are one
	replyWait   = 2 * time.Second
	floodWindow = 100 * time.Millisecond
	floodBytes  = 128 << 10 // more than this per floodWindow and the pane is paused for a moment
	floodRest   = 200 * time.Millisecond
	backoffMin  = 500 * time.Millisecond
	backoffMax  = 30 * time.Second
)

// ---- debug log (TADE_PUSH_LOG=file; used by the tests) ----

var pushLogFile = sync.OnceValue(func() *os.File {
	p := os.Getenv("TADE_PUSH_LOG")
	if p == "" {
		return nil
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	return f
})

func pushLog(format string, a ...any) {
	if f := pushLogFile(); f != nil {
		fmt.Fprintf(f, "%d "+format+"\n", append([]any{time.Now().UnixMilli()}, a...)...)
	}
}

// ---- hint scanner ----

// hints are what a question on screen tends to contain, lower case and without spaces (a full-screen program
// may move the cursor between words instead of printing spaces).
//
// Nothing a working agent keeps redrawing may be in here, or its pane is read five times a second (AC-PUSH10):
// Claude Code repaints its input box ("❯") with every spinner frame, so only the arrow on a numbered option counts.
var hints = []string{"❯1.", "doyouwant", "doyoutrust", "proceed", "(y/n)", "[y/n]", "tocancel", "toconfirm",
	"approve", "permissionrequired", "pressenterto"}

const hintTail = 24 // at least the longest hint

// hintScan reads a pane's raw output as it arrives in a %output line: tmux's octal escapes are decoded and
// terminal escape sequences dropped. All state carries over, so a sequence or word may be split anywhere.
type hintScan struct {
	oct  int // octal digits still expected
	val  byte
	esc  int // 0 text, 1 after ESC, 2 in CSI, 3 in a string (OSC …), 4 ESC inside a string
	tail [hintTail]byte
	n    int
}

// feed reports whether a hint ends inside b.
func (h *hintScan) feed(b []byte) bool {
	hit := false
	for _, c := range b {
		if h.oct > 0 {
			h.val = h.val<<3 | (c - '0')
			if h.oct--; h.oct > 0 {
				continue
			}
			c = h.val
		} else if c == '\\' { // tmux writes backslash and control bytes as \ooo
			h.oct, h.val = 3, 0
			continue
		}
		switch h.esc {
		case 1:
			switch c {
			case '[':
				h.esc = 2
			case ']', 'P', '_', '^', 'X':
				h.esc = 3
			default:
				h.esc = 0
				if c >= 0x20 && c <= 0x2f { // ESC ( B and friends: one more byte
					h.esc = 2
				}
			}
			continue
		case 2:
			if c >= 0x40 && c <= 0x7e {
				h.esc = 0
			}
			continue
		case 3:
			if c == 0x07 {
				h.esc = 0
			} else if c == 0x1b {
				h.esc = 4
			}
			continue
		case 4:
			h.esc = 0
			if c != '\\' {
				h.esc = 3
			}
			continue
		}
		if c == 0x1b {
			h.esc = 1
			continue
		}
		if c <= ' ' || c == 0x7f {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if h.n == len(h.tail) {
			copy(h.tail[:], h.tail[1:])
			h.n--
		}
		h.tail[h.n] = c
		h.n++
		switch c { // the last byte of some hint
		case '.', 't', 'd', ')', ']', 'l', 'm', 'e', 'o':
			for _, w := range hints {
				if len(w) <= h.n && string(h.tail[h.n-len(w):h.n]) == w {
					hit = true
				}
			}
		}
	}
	return hit
}

// ---- capture schedule ----

// paneFeed is what is known about one pane's output, and when it was last captured.
type paneFeed struct {
	lastOut time.Time
	burstAt time.Time // the latest output that came after quietGap of silence
	hintAt  time.Time
	capAt   time.Time // when the latest capture was asked for
	hintCap time.Time
	silent  time.Time // latest capture for a short silence
	settle  bool      // the latest capture was the first one after silence
	force   bool      // capture now
	seen    bool      // output counted for the flood rule
	winAt   time.Time
	winN    int
	flood   bool
	scan    hintScan
}

// output records n bytes of output; it reports whether the schedule has to be looked at again.
func (f *paneFeed) output(now time.Time, data []byte) bool {
	wake := !f.lastOut.After(f.capAt)
	if now.Sub(f.lastOut) > quietGap {
		f.burstAt, wake = now, true
	}
	f.lastOut = now
	if f.scan.feed(data) {
		if !f.hintAt.After(f.capAt) {
			wake = true
		}
		f.hintAt = now
	}
	if now.Sub(f.winAt) > floodWindow {
		f.winAt, f.winN = now, 0
	}
	if f.winN += len(data); f.winN > floodBytes && !f.flood {
		f.flood, wake = true, true
	}
	return wake
}

// due is when the pane has to be captured next, and why ("" = no capture is owed).
func (f *paneFeed) due() (time.Time, string) {
	if f.force {
		return f.capAt, "full"
	}
	if !f.lastOut.After(f.capAt) {
		return time.Time{}, ""
	}
	// A pane that was quiet is read at once; one that goes on printing every busyEvery.
	at, why := f.capAt.Add(busyEvery), "busy"
	if f.burstAt.After(f.capAt) {
		at, why = f.burstAt.Add(coalesce), "first"
	}
	pick := func(t time.Time, w string) {
		if t.Before(at) {
			at, why = t, w
		}
	}
	if f.hintAt.After(f.capAt) {
		t := f.hintAt.Add(hintDelay)
		if m := f.hintCap.Add(hintEvery); m.After(t) {
			t = m
		}
		pick(t, "hint")
	}
	if f.settle {
		pick(f.lastOut.Add(settleGap), "settle")
	} else {
		t := f.lastOut.Add(silentGap)
		if m := f.silent.Add(busyEvery); m.After(t) {
			t = m
		}
		pick(t, "silent")
	}
	pick(f.lastOut.Add(quietGap), "end")
	return at, why
}

// captured notes that a capture for reason why was asked for at now.
func (f *paneFeed) captured(now time.Time, why string) {
	f.capAt, f.force, f.settle = now, false, why == "first"
	switch why {
	case "hint":
		f.hintCap = now
	case "silent":
		f.silent = now
	}
}

// ---- one control-mode connection ----

type ctlReply struct {
	out string
	err bool
}

type ctlConn struct {
	sess  string
	in    io.WriteCloser
	proc  *os.Process
	born  time.Time
	empty string // window id of the session's own, empty window

	mu      sync.Mutex
	waiting []chan ctlReply // one per command line sent, oldest first (nil: nobody reads the answer)
	dead    bool
	paused  map[string]bool // panes paused on this connection (main goroutine only)
}

const (
	maxLine  = 1 << 20 // a longer line of a reply is cut
	maxReply = 4 << 20
)

// watchSession is the control client's own session. The prefix keeps it out of every list of tade.
const watchSession = termSessPrefix + "watch"

// dialCtl attaches to watchSession, creating it if needed; -N: never start a server.
func dialCtl(onNote func(*ctlConn, string), onOutput func(string, []byte)) (*ctlConn, error) {
	cmd := exec.Command("tmux", "-u", "-N", "-L", socket(), "-C", "new-session", "-A", "-s", watchSession,
		"-f", "ignore-size,pause-after=1", "exit 0")
	cmd.Env = cleanTmuxEnv()
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &ctlConn{sess: watchSession, in: in, proc: cmd.Process, born: time.Now(), paused: map[string]bool{}}
	go func() {
		c.read(out, onNote, onOutput)
		c.close()
		_ = cmd.Wait()
		onNote(c, "%exit")
	}()
	// remain-on-exit (global, set by ensureServer) keeps the empty window once its command has ended
	r, err := c.do("set-option destroy-unattached on", "display-message -p '#{window_id}'")
	if err != nil || r[0].err || r[1].err {
		c.close()
		return nil, fmt.Errorf("no control connection: %v", err)
	}
	c.empty = r[1].out
	return c, nil
}

func (c *ctlConn) isDead() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dead
}

// close ends the connection: the tmux client exits when its input closes.
func (c *ctlConn) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead {
		return
	}
	c.dead = true
	_ = c.in.Close()
	for _, w := range c.waiting {
		if w != nil {
			close(w)
		}
	}
	c.waiting = nil
}

// send writes command lines; reply[i] is nil when the answer is not wanted.
func (c *ctlConn) send(lines []string, reply []chan ctlReply) error {
	c.mu.Lock()
	if c.dead {
		c.mu.Unlock()
		return errors.New("connection closed")
	}
	c.waiting = append(c.waiting, reply...)
	c.mu.Unlock()
	_, err := io.WriteString(c.in, strings.Join(lines, "\n")+"\n")
	return err
}

// do runs one command per line and returns their answers in order.
func (c *ctlConn) do(lines ...string) ([]ctlReply, error) {
	chs := make([]chan ctlReply, len(lines))
	for i := range chs {
		chs[i] = make(chan ctlReply, 1)
	}
	t := time.AfterFunc(replyWait, func() { // a stuck server must not freeze the sidebar
		c.close()
		_ = c.proc.Kill()
	})
	defer t.Stop()
	if err := c.send(lines, chs); err != nil {
		return nil, err
	}
	out := make([]ctlReply, len(lines))
	for i, ch := range chs {
		r, ok := <-ch
		if !ok {
			return nil, errors.New("connection closed")
		}
		out[i] = r
	}
	return out, nil
}

// tell runs commands without waiting for them.
func (c *ctlConn) tell(lines ...string) {
	if len(lines) > 0 {
		_ = c.send(lines, make([]chan ctlReply, len(lines)))
	}
}

func (c *ctlConn) read(r io.Reader, onNote func(*ctlConn, string), onOutput func(string, []byte)) {
	br := bufio.NewReaderSize(r, 32<<10)
	var block strings.Builder
	var guard string // "<time> <number> <flags>" of the open reply block
	inBlock := false
	for {
		b, err := br.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			return
		}
		more := err == bufio.ErrBufferFull
		if !inBlock && len(b) > 2 && b[0] == '%' {
			if pane, data, ok := outputLine(b); ok {
				for { // a long line is handled in pieces, never collected
					if !more && len(data) > 0 && data[len(data)-1] == '\n' {
						data = data[:len(data)-1]
					}
					onOutput(pane, data)
					if !more {
						break
					}
					data, err = br.ReadSlice('\n')
					if err != nil && err != bufio.ErrBufferFull {
						return
					}
					more = err == bufio.ErrBufferFull
				}
				continue
			}
		}
		line := append([]byte(nil), b...)
		for more {
			b, err = br.ReadSlice('\n')
			if err != nil && err != bufio.ErrBufferFull {
				return
			}
			if len(line) < maxLine {
				line = append(line, b...)
			}
			more = err == bufio.ErrBufferFull
		}
		s := strings.TrimSuffix(string(line), "\n")
		if inBlock {
			end, isEnd := strings.CutPrefix(s, "%end ")
			bad, isErr := strings.CutPrefix(s, "%error ")
			if (isEnd && end == guard) || (isErr && bad == guard) {
				inBlock = false
				if strings.HasSuffix(guard, " 1") { // 1: a command of ours, not one tmux ran on its own
					c.answer(ctlReply{strings.TrimSuffix(block.String(), "\n"), isErr})
				}
				block.Reset()
				continue
			}
			if block.Len() < maxReply {
				block.WriteString(s)
				block.WriteByte('\n')
			}
			continue
		}
		if g, ok := strings.CutPrefix(s, "%begin "); ok {
			guard, inBlock = g, true
			continue
		}
		if strings.HasPrefix(s, "%") {
			onNote(c, s)
		}
	}
}

// outputLine splits "%output %3 data" and "%extended-output %3 age … : data".
func outputLine(b []byte) (pane string, data []byte, ok bool) {
	s := b
	ext := false
	switch {
	case len(s) > 8 && string(s[:8]) == "%output ":
		s = s[8:]
	case len(s) > 17 && string(s[:17]) == "%extended-output ":
		s, ext = s[17:], true
	default:
		return "", nil, false
	}
	i := 0
	for i < len(s) && s[i] != ' ' {
		i++
	}
	if i == len(s) {
		return "", nil, false
	}
	pane, s = string(s[:i]), s[i+1:]
	if ext {
		for j := 0; j+1 < len(s); j++ {
			if s[j] == ':' && s[j+1] == ' ' {
				return pane, s[j+2:], true
			}
		}
		return "", nil, false
	}
	return pane, s, true
}

func (c *ctlConn) answer(r ctlReply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.waiting) == 0 {
		return
	}
	w := c.waiting[0]
	c.waiting = c.waiting[1:]
	if w != nil {
		w <- r
	}
}

// ctlQuote quotes one argument of a control-mode command line.
func ctlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }

// ---- the sidebar's side ----

type push struct {
	s    *Sidebar
	self string // the sidebar's own pane
	wake chan struct{}

	// shared with the readers
	mu      sync.Mutex
	feeds   map[string]*paneFeed // by pane id
	listAt  time.Time            // next consistency pass
	stopped []string             // panes tmux paused by itself (we were too slow)

	timer   *time.Timer
	conn    *ctlConn
	all     []Pane // the latest list
	seen    map[string]paneSeen
	named   map[string]bool      // the agents of the latest pass
	resting map[string]time.Time // flooding panes: paused until
	fails   int
	nextTry time.Time
	sidebar string
	off     bool // TADE_PUSH=0: always poll

	lastList string // the list of the latest pass: the same again needs no work
	listed   bool   // the latest pass found something new
	gen      int    // ctxMgr generation the rows were built with
}

// paneSeen is what of a listed pane can change its screen without output.
type paneSeen struct {
	session, replied, size string
	pid                    int
	dead                   bool
}

func newPush(s *Sidebar) *push {
	p := &push{s: s, self: os.Getenv("TMUX_PANE"), wake: make(chan struct{}, 1), feeds: map[string]*paneFeed{},
		seen: map[string]paneSeen{}, resting: map[string]time.Time{}, off: os.Getenv("TADE_PUSH") == "0"}
	p.timer = time.NewTimer(time.Hour)
	p.timer.Stop()
	return p
}

func (p *push) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *push) live() bool { return p != nil && p.conn != nil }

func (p *push) onOutput(pane string, data []byte) {
	if pane == p.self {
		pushLog("own-output %s", pane)
	}
	p.mu.Lock()
	f := p.feeds[pane]
	if f == nil {
		f = &paneFeed{}
		p.feeds[pane] = f
	}
	wake := f.output(time.Now(), data)
	p.mu.Unlock()
	if wake {
		p.signal()
	}
}

// onNote handles a notification. It runs on the reader goroutine and never blocks.
func (p *push) onNote(c *ctlConn, line string) {
	name, rest, _ := strings.Cut(line, " ")
	var in time.Duration
	switch name {
	case "%exit":
		p.signal()
		return
	case "%pause":
		p.mu.Lock()
		p.stopped = append(p.stopped, rest)
		p.mu.Unlock()
		p.signal()
		return
	case "%session-changed": // our session is gone and tmux moved the client elsewhere
		if f := strings.Fields(rest); len(f) == 2 && f[1] != c.sess {
			c.close()
		}
		return
	case "%window-add", "%unlinked-window-add":
		in = newDelay
	case "%window-close", "%unlinked-window-close", "%layout-change", "%window-pane-changed":
		in = noticeDelay
	default:
		return
	}
	p.mu.Lock()
	if at := time.Now().Add(in); at.Before(p.listAt) {
		p.listAt = at
	}
	p.mu.Unlock()
	p.signal()
}

// drop closes the connection (the watch session goes with it); polling takes over.
func (p *push) drop(why string) {
	if p.conn == nil {
		return
	}
	pushLog("drop %s", why)
	p.conn.close()
	p.conn, p.lastList = nil, ""
	p.s.tr.samePaint = 0
	p.timer.Stop()
	p.mu.Lock()
	p.feeds, p.stopped = map[string]*paneFeed{}, nil
	p.mu.Unlock()
	p.seen, p.named, p.resting = map[string]paneSeen{}, nil, map[string]time.Time{}
}

// failed drops the connection and puts off the next attempt, longer each time.
func (p *push) failed(why string) {
	if p.conn != nil && time.Since(p.conn.born) > 5*time.Second {
		p.fails = 0
	}
	p.drop(why)
	d := backoffMin << min(p.fails, 10)
	if d > backoffMax {
		d = backoffMax
	}
	p.fails++
	p.nextTry = time.Now().Add(d)
	pushLog("retry-in %d", d.Milliseconds())
}

// maintain is called after a polling refresh: connect when there are agents to watch.
func (p *push) maintain() {
	if p == nil || p.off || p.conn != nil || len(p.s.panes) == 0 || time.Now().Before(p.nextTry) {
		return
	}
	c, err := dialCtl(p.onNote, p.onOutput)
	if err != nil {
		p.failed(err.Error())
		return
	}
	pushLog("connect %d", c.proc.Pid)
	p.conn = c
	p.s.tr.samePaint = samePaint
	p.listPass()
	p.run()
}

// sync is Sidebar.refresh over the connection. It reports false when polling has to do it.
func (p *push) sync() bool {
	if !p.live() {
		return false
	}
	p.mu.Lock()
	p.listAt = time.Time{}
	p.mu.Unlock()
	p.run()
	return p.live()
}

// tick is the 1.2 s timer while connected: no tmux call, only what changes without the panes.
func (p *push) tick() bool {
	if !p.live() {
		return false
	}
	p.s.tr.RefreshCtx(p.s.panes, time.Now(), false)
	ms, _ := readInbox("you")
	p.s.tr.cm.mu.Lock()
	gen := p.s.tr.cm.gen
	p.s.tr.cm.mu.Unlock()
	if gen != p.gen || len(ms) != p.s.inbox { // else nothing to rebuild: an idle sidebar stays idle
		p.gen, p.s.inbox = gen, len(ms)
		p.apply()
	}
	p.s.tr.cm.save() // a write that was not due at the last read (AC-DISK)
	return true
}

func (p *push) apply() {
	s := p.s
	tl := map[string]string{}
	for _, x := range s.panes {
		s.ctxs[x.key()] = s.tr.Ctx(x)
		tl[x.key()] = s.tr.Tail(x)
	}
	s.setTails(tl)
	s.build()
}

// run does what is due: the consistency pass, captures, time-dependent states; then sets the timer.
func (p *push) run() {
	if !p.live() {
		return
	}
	if p.conn.isDead() {
		p.failed("connection lost")
		p.s.refresh()
		return
	}
	now := time.Now()
	p.mu.Lock()
	listDue := !now.Before(p.listAt)
	stopped := p.stopped
	p.stopped = nil
	p.mu.Unlock()
	for _, id := range stopped { // a pane tmux paused counts as printed, and goes on
		if !p.conn.paused[id] {
			p.conn.tell("refresh-client -A " + ctlQuote(id+":continue"))
		}
		p.mu.Lock()
		if f := p.feeds[id]; f != nil {
			f.lastOut = now
		}
		p.mu.Unlock()
	}
	p.rest(now)
	if listDue {
		p.listPass()
		if !p.live() {
			return
		}
	}
	changed := false
	if listDue {
		changed, p.listed = p.listed, false
	}
	changed = p.capture(time.Now()) || changed
	if !p.live() {
		return
	}
	changed = p.deadlines(time.Now()) || changed
	if changed {
		p.apply()
	}
	p.arm()
}

// arm sets the timer to the next thing that is due.
func (p *push) arm() {
	p.mu.Lock()
	next := p.listAt
	sooner := func(t time.Time) {
		if t.Before(next) {
			next = t
		}
	}
	for _, x := range p.s.panes {
		if f := p.feeds[x.ID]; f != nil && !x.Dead {
			if at, why := f.due(); why != "" {
				sooner(at)
			}
		}
	}
	p.mu.Unlock()
	for _, x := range p.s.panes {
		if d := p.s.tr.due(x.key()); !d.IsZero() {
			sooner(d)
		}
	}
	for _, t := range p.resting {
		sooner(t)
	}
	d := time.Until(next)
	if d < time.Millisecond {
		d = time.Millisecond
	}
	p.timer.Reset(d)
}

// rest pauses flooding panes for a moment, so that neither tmux nor the sidebar spends itself on them.
func (p *push) rest(now time.Time) {
	var flooding, done []string
	p.mu.Lock()
	for id, f := range p.feeds {
		if f.flood {
			f.flood, f.winN = false, 0
			flooding = append(flooding, id)
		}
	}
	p.mu.Unlock()
	for _, id := range flooding {
		p.resting[id] = now.Add(floodRest)
	}
	for id, until := range p.resting {
		if !now.Before(until) {
			delete(p.resting, id)
			done = append(done, id)
		}
	}
	if len(flooding)+len(done) == 0 {
		return
	}
	p.pauses()
	p.mu.Lock()
	for _, id := range done {
		if f := p.feeds[id]; f != nil {
			f.lastOut, f.force = now, false // a rested pane is read on the usual schedule
		}
	}
	p.mu.Unlock()
}

// pauses brings the connection to report exactly the agents.
func (p *push) pauses() {
	c := p.conn
	var cmds []string
	for _, x := range p.all {
		_, rests := p.resting[x.ID]
		off := x.ID == p.sidebar || x.Name == "" || rests
		if off == c.paused[x.ID] {
			continue
		}
		act := "continue"
		if off {
			act = "pause"
			c.paused[x.ID] = true
		} else {
			delete(c.paused, x.ID)
			p.mu.Lock()
			if f := p.feeds[x.ID]; f != nil {
				f.force = true // what it printed meanwhile was never reported
			}
			p.mu.Unlock()
		}
		cmds = append(cmds, "refresh-client -A "+ctlQuote(x.ID+":"+act))
	}
	c.tell(cmds...)
}

// pushListFmt puts what the pane list needs besides paneFmt in front of it (the pane title, last in
// paneFmt, may contain anything).
const pushListFmt = "#{@tade_replied}" + sep + "#{pane_width}x#{pane_height}" + sep + "#{window_index}" + sep + "#{@tade_sidebar}" + sep +
	"#{window_id}" + sep + "#{session_name}" + sep + paneFmt

// listPass reads all panes of the server: the only regular command while nothing prints. It also keeps the
// links of the watch session.
func (p *push) listPass() {
	now := time.Now()
	p.mu.Lock()
	p.listAt = now.Add(listEvery)
	p.mu.Unlock()
	r, err := p.conn.do("list-panes -a -F " + ctlQuote(pushListFmt))
	if err != nil || r[0].err {
		p.failed("list-panes")
		p.s.refresh()
		return
	}
	if r[0].out == p.lastList {
		return
	}
	p.lastList, p.listed = r[0].out, true
	var all, agents []Pane
	seen := map[string]paneSeen{}
	linked, real := map[string]bool{}, map[string]bool{} // window ids in the watch session / elsewhere
	var want []string                                    // windows that belong in the watch session
	window := map[string]string{}                        // pane id -> window id
	stage, poolThere := "", false
	for _, line := range strings.Split(r[0].out, "\n") {
		f := strings.SplitN(line, sep, 7)
		if len(f) < 7 {
			continue
		}
		p.sidebar = f[3]
		if f[5] == watchSession {
			linked[f[4]] = true
			continue
		}
		x, ok := parsePaneLine(f[6])
		if !ok {
			continue // a viewer of `tade term` shows windows that are listed under their own session too
		}
		real[f[4]] = true
		onUI := x.Session == uiSession && f[2] == "0"
		if onUI && x.ID != p.sidebar {
			stage = x.ID
		}
		poolThere = poolThere || x.Session == poolSession
		// all of the stage window and the pool, so that a swap never moves a pane out of the session
		if onUI || x.Session == poolSession || x.Name != "" {
			want = append(want, f[4])
		}
		all = append(all, x)
		window[x.ID] = f[4]
		seen[x.ID] = paneSeen{x.Session, f[0], f[1], x.PID, x.Dead}
		if x.Name != "" {
			agents = append(agents, x)
		}
	}
	s := p.s
	if len(agents) == 0 {
		s.panes = nil
		p.drop("no agents")
		s.refresh()
		return
	}
	p.all, s.panes = all, agents
	p.mu.Lock()
	for _, x := range agents {
		f := p.feeds[x.ID]
		if f == nil {
			f = &paneFeed{force: true}
			p.feeds[x.ID] = f
		}
		// new, moved, resized, restarted, replied to or not linked yet: the screen may differ without output
		if old, ok := p.seen[x.ID]; !ok || old != seen[x.ID] || !linked[window[x.ID]] || !p.named[x.ID] {
			f.force = true
		}
	}
	for id := range p.feeds {
		if _, ok := seen[id]; !ok {
			delete(p.feeds, id)
		}
	}
	p.mu.Unlock()
	p.seen = seen
	p.named = map[string]bool{}
	for _, x := range agents {
		p.named[x.ID] = true
	}
	p.pauses() // before the links: the sidebar's own window is one of them
	var cmds []string
	for _, w := range want {
		if !linked[w] {
			linked[w] = true
			cmds = append(cmds, "link-window -d -s "+ctlQuote(w)+" -t "+ctlQuote("="+watchSession+":"))
		}
	}
	// a window that only the watch session has was made there by a `tmux new-window` without a target: it
	// would end with the sidebar, so it moves to the pool
	for w := range linked {
		if w != p.conn.empty && !real[w] && poolThere {
			cmds = append(cmds, "move-window -d -s "+ctlQuote("="+watchSession+":"+w)+" -t "+ctlQuote("="+poolSession+":"))
		}
	}
	if len(cmds) > 0 {
		p.lastList = "" // look again: a link may have failed
		p.conn.tell(cmds...)
	}

	local := map[string]bool{}
	for _, x := range agents {
		local[x.key()] = true
		if x.Dead {
			s.states[x.key()] = s.tr.Update(x, s.cfg, now)
		}
	}
	for k := range s.states {
		if strings.HasPrefix(k, "||%") && !local[k] { // a local agent that is gone
			delete(s.states, k)
		}
	}
	if stage != "" && stage != s.shown {
		s.followStage(stage, all)
	}
	s.tr.RefreshCtx(agents, now, false)
	ms, _ := readInbox("you")
	s.inbox = len(ms)
}

// capture reads the screens that are due, in one write to the connection.
func (p *push) capture(now time.Time) bool {
	var due []Pane
	p.mu.Lock()
	for _, x := range p.s.panes {
		f := p.feeds[x.ID]
		if f == nil || x.Dead {
			continue
		}
		at, why := f.due()
		if why == "" || at.After(now.Add(time.Millisecond)) {
			continue
		}
		f.captured(now, why)
		pushLog("capture %s %s %s", x.ID, x.Name, why)
		due = append(due, x)
	}
	p.mu.Unlock()
	if len(due) == 0 {
		return false
	}
	changed := false
	for len(due) > 0 { // bounded replies in flight
		n := min(len(due), 25)
		chunk := due[:n]
		due = due[n:]
		cmds := make([]string, 0, 2*n)
		for _, x := range chunk {
			t := ctlQuote(x.ID)
			cmds = append(cmds, "display-message -p -t "+t+" "+ctlQuote(capMark+"#{pane_id}"+metaFmt),
				"capture-pane -p -J -t "+t+" -S -40")
		}
		r, err := p.conn.do(cmds...)
		if err != nil {
			p.failed("capture")
			p.s.refresh()
			return false
		}
		var b strings.Builder
		for i := 0; i+1 < len(r); i += 2 {
			if !r[i].err && !r[i+1].err {
				b.WriteString(r[i].out + "\n" + r[i+1].out + "\n")
			}
		}
		b.WriteString(capMark + "END")
		texts, metas := splitCaptureMeta(b.String())
		at := time.Now()
		for _, x := range chunk {
			if m, ok := metas[x.ID]; ok || texts[x.ID] != "" {
				k := x.key()
				old, tail, c := p.s.states[k], p.s.tr.Tail(x), p.s.tr.sc[k]
				p.s.states[k] = p.s.tr.updateText(x, p.s.cfg, at, texts[x.ID], m)
				changed = changed || old != p.s.states[k] || tail != p.s.tr.Tail(x) || c != p.s.tr.sc[k]
			}
		}
	}
	return changed
}

// deadlines re-reads the states that depend on time (Working falling back), from the last capture.
func (p *push) deadlines(now time.Time) bool {
	changed := false
	for _, x := range p.s.panes {
		k := x.key()
		if d := p.s.tr.due(k); x.Dead || d.IsZero() || now.Before(d) {
			continue
		}
		m := p.s.tr.memo[k]
		old := p.s.states[k]
		p.s.states[k] = p.s.tr.updateText(x, p.s.cfg, now, m.text, m.meta)
		changed = changed || old != p.s.states[k]
	}
	return changed
}

func (p *push) close() { p.drop("sidebar ends") }

// ---- the screen ----

// paint writes a frame, or only the lines that differ from the last one.
func (s *Sidebar) paint(frame string) {
	lines := strings.Split(strings.TrimPrefix(frame, "\x1b[H"), "\r\n")
	out := frame
	if len(s.painted) == len(lines) {
		var b strings.Builder
		for i, l := range lines {
			if l != s.painted[i] {
				b.WriteString("\x1b[" + strconv.Itoa(i+1) + ";1H" + l)
			}
		}
		out = b.String()
	}
	s.painted = lines
	if out != "" {
		os.Stdout.WriteString(out)
	}
}

// ---- clients of the server ----

// userClient is the most recently used client that is a person's terminal, preferably on session prefer.
// Control connections are attached clients to tmux, so a command without a client name could pick one.
func userClient(prefer string) string {
	out, err := tmux("list-clients", "-F", "#{client_control_mode}"+sep+"#{client_activity}"+sep+"#{client_session}"+sep+"#{client_name}")
	if err != nil {
		return ""
	}
	best, score := "", int64(-1)
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, sep)
		if len(f) != 4 || f[0] != "0" {
			continue
		}
		n, _ := strconv.ParseInt(f[1], 10, 64)
		if f[2] == prefer {
			n += 1 << 50
		}
		if n > score {
			best, score = f[3], n
		}
	}
	return best
}

// switchUserClient moves the person's terminal to target.
func switchUserClient(target string) {
	if c := userClient(uiSession); c != "" {
		_, _ = tmux("switch-client", "-c", c, "-t", target)
	}
}

// ---- external sessions ----

// extWait is how long to wait before looking for sessions tade did not start again (AC-PUSH9).
func extWait(found int) time.Duration {
	if found == 0 {
		return 10 * time.Second
	}
	return 3 * time.Second
}
