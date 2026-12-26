package main

// F1 — attention alerts: tell the human when an agent starts waiting, finishes or fails.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// candState is a state seen on consecutive polls but not yet committed (debounce: a pane that has
// just died can read as error for one poll before its real exit status shows).
type candState struct {
	st State
	n  int
}

type alertEvent struct {
	Name, Host string
	State      State
	Msg        string // free-form text (budget alerts); empty = derived from Name/State
}

// alertWatcher turns successive polls into transition events (at most one per agent per state change).
type alertWatcher struct {
	tr    *Tracker
	prev  map[string]State // last committed state per pane
	cand  map[string]candState
	seen  bool // a baseline poll has happened
	ext   []Pane
	extAt time.Time
}

func newAlertWatcher() *alertWatcher {
	return &alertWatcher{tr: newTracker(), prev: map[string]State{}, cand: map[string]candState{}}
}

func isAlertState(s State) bool { return s == Waiting || s == Done || s == Errored }

// poll returns the transitions since the previous poll. The first call only records a baseline,
// so agents that were already waiting when `alerts` started do not fire. Linked sessions that
// first appear later are baselined silently too; only tade-owned agents start from idle.
func (w *alertWatcher) poll(cfg Config, now time.Time) []alertEvent {
	as, err := agents()
	if err != nil {
		return nil // server down: keep what we know, no spurious events on return
	}
	if now.Sub(w.extAt) > 3*time.Second {
		w.ext, w.extAt = discoverAll(false), now
	}
	var evs []alertEvent
	cur, cands := map[string]State{}, map[string]candState{}
	for _, p := range append(as, w.ext...) {
		st := w.tr.Update(p, cfg, now)
		k := p.key()
		old, had := w.prev[k]
		if !had {
			if !w.seen || p.Ext {
				old = st
			} else {
				old = Idle
			}
		}
		cur[k] = old
		if st != old {
			c := w.cand[k]
			if c.st != st || c.n == 0 {
				c = candState{st, 0}
			}
			c.n++
			if c.n >= 2 || !w.seen {
				cur[k] = st
				if isAlertState(st) && !w.muted(p, st, now) {
					evs = append(evs, alertEvent{Name: p.Name, Host: hostLabel(p.Host), State: st})
				}
			} else {
				cands[k] = c
			}
		}
	}
	w.prev, w.cand, w.seen = cur, cands, true
	return evs
}

// muted: hidden agents never alert, and a connection never needs you (AC-LINKSTOP). The host is only read
// for the second test when an alert is about to fire.
func (w *alertWatcher) muted(p Pane, st State, now time.Time) bool {
	if loadHidden().has(p) {
		return true
	}
	if st != Waiting || p.Kind != "claude" {
		return false
	}
	w.tr.RefreshCtx([]Pane{p}, now, true)
	return isServer(p, w.tr.Ctx(p))
}

func parseInterval(v string, def time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d, nil
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil && n > 0 {
		return time.Duration(n * float64(time.Second)), nil
	}
	return 0, fmt.Errorf("bad duration %q (use 2s, 500ms or seconds)", v)
}

func cmdAlerts(cfg Config, f flags) int {
	interval, err := parseInterval(f.get("interval"), 2*time.Second)
	if err != nil {
		return die(err)
	}
	limit, err := parseInterval(f.get("timeout"), 60*time.Second)
	if err != nil {
		return die(err)
	}
	ntfy, cmd, once := f.get("ntfy"), f.get("cmd"), f.on("once")
	w := newAlertWatcher()
	w.poll(cfg, time.Now()) // baseline
	deadline := time.Now().Add(limit)
	for {
		time.Sleep(interval)
		evs := w.poll(cfg, time.Now())
		evs = append(evs, budgetEvents(w, cfg, time.Now())...)
		for _, ev := range evs {
			fireAlert(ev, ntfy, cmd)
		}
		if once && len(evs) > 0 {
			return 0
		}
		if once && time.Now().After(deadline) {
			fmt.Fprintln(os.Stderr, "tade: no alert before timeout")
			return 1
		}
	}
}

func alertText(ev alertEvent) string {
	if ev.Msg != "" {
		return ev.Msg
	}
	n := ev.Name
	switch ev.State {
	case Waiting:
		return n + " needs you"
	case Done:
		return n + " finished"
	}
	return n + " failed"
}

// fireAlert delivers one alert: always one stdout line; then --cmd, --ntfy, or (macOS default) a notification.
func fireAlert(ev alertEvent, ntfy, cmd string) {
	fmt.Printf("%s %s %s\n", time.Now().Format("15:04:05"), ev.Name, ev.State)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if cmd != "" {
		c := exec.CommandContext(ctx, "sh", "-c", cmd)
		c.Env = append(os.Environ(), "TADE_AGENT="+ev.Name, "TADE_STATE="+ev.State.String(), "TADE_HOST="+ev.Host)
		c.Stdout, c.Stderr = os.Stderr, os.Stderr
		if err := c.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "tade: alert --cmd:", err)
		}
	}
	if ntfy != "" {
		// the URL (a semi-secret topic) goes through curl's stdin config, not argv
		c := exec.CommandContext(ctx, "curl", "-sS", "-m", "10", "-K", "-")
		c.Stdin = strings.NewReader("url = " + curlQ(ntfy) + "\nheader = " + curlQ("Title: tade · "+alertTitle(ev)) +
			"\ndata = " + curlQ(alertText(ev)) + "\n")
		if out, err := c.CombinedOutput(); err != nil {
			fmt.Fprintln(os.Stderr, "tade: alert --ntfy:", err, strings.TrimSpace(string(out)))
		}
	}
	if cmd == "" && ntfy == "" && runtime.GOOS == "darwin" {
		// the text is an argv item of the script, never spliced into AppleScript source
		c := exec.CommandContext(ctx, "osascript", "-e", "on run argv", "-e",
			`display notification (item 1 of argv) with title "tade"`, "-e", "end run", alertText(ev))
		_ = c.Run()
	}
}

func curlQ(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", "").Replace(s)
	return `"` + s + `"`
}

func alertTitle(ev alertEvent) string {
	if ev.Msg != "" {
		return "budget"
	}
	return ev.State.String()
}
