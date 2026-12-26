//go:build tadenet

package main

// AC35/AC36 — chat bridges. Telegram: two-way (long-poll). Slack: one-way alerts to an incoming webhook.
// Secrets come from the vault only and are scrubbed from every log line and error.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ops is everything the bridges and the web UI need from the engine; tests replace it with fakes.
type ops struct {
	Rows    func() []agentRow
	Find    func(name string) (Pane, bool)
	Capture func(p Pane, n int, ansi bool) string
	Text    func(p Pane, text string) error
	Key     func(p Pane, key string) error
	Ask     func(p Pane, q string, timeout time.Duration) (string, error)
	Budget  func() BudgetStatus
	Events  func() []alertEvent
}

func captureANSI(p Pane, n int) string {
	if !p.Ext {
		out, _ := tmux("capture-pane", "-p", "-e", "-J", "-t", p.ID, "-S", "-"+strconv.Itoa(n))
		return out
	}
	out, _ := runOn(p.Host, p.tmuxCmd("capture-pane", "-p", "-e", "-J", "-t", p.ID, "-S", "-"+strconv.Itoa(n)))
	return out
}

func keyToErr(p Pane, key string) error {
	var err error
	if p.Ext {
		_, err = runOn(p.Host, p.tmuxCmd("send-keys", "-t", p.ID, key)+" && "+p.tmuxCmd("set-option", "-p", "-t", p.ID, repliedOpt, strconv.FormatInt(nowMs(), 10)))
	} else {
		_, err = tmux(append([]string{"send-keys", "-t", p.ID, key}, stampArgs(p.ID)...)...)
	}
	return err
}

var allowedKeys = map[string]bool{"Enter": true, "Escape": true, "C-c": true, "Up": true, "Down": true, "Left": true, "Right": true,
	"Tab": true, "y": true, "n": true, "1": true, "2": true, "3": true, "Space": true, "BSpace": true}

// realOps builds the live implementation. One Tracker keeps state detection warm; the snapshot is cached ~1.5 s
// so any number of clients costs one scan.
func realOps(cfg Config) *ops {
	tr := newTracker()
	var mu sync.Mutex
	var ext []Pane
	var extAt, snapAt time.Time
	var rows []agentRow
	snap := func() []agentRow {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		if now.Sub(snapAt) < 1500*time.Millisecond && rows != nil {
			return rows
		}
		as, _ := agents()
		if now.Sub(extAt) > 3*time.Second {
			ext, extAt = discoverAll(false), now
		}
		panes := append(as, ext...)
		sts := make([]State, len(panes))
		for i, a := range panes {
			sts[i] = tr.Update(a, cfg, now)
		}
		tr.RefreshCtx(panes, now, false)
		rows = make([]agentRow, 0, len(panes))
		hid := loadHidden()
		for i, a := range panes {
			if !hid.has(a) {
				rows = append(rows, toRow(a, sts[i], tr.Ctx(a).roundedCost()))
			}
		}
		snapAt = now
		return rows
	}
	w := newAlertWatcher()
	var started bool
	o := &ops{
		Rows: snap,
		Find: findAgent,
		Capture: func(p Pane, n int, ansi bool) string {
			if ansi {
				return captureANSI(p, n)
			}
			return capturePane(p, n)
		},
		Text: sendTextPane,
		Key:  keyToErr,
		Ask: func(p Pane, q string, timeout time.Duration) (string, error) {
			if p.Ext {
				return askScreen(p, q, timeout)
			}
			m, err := askLive(me(), p.Name, q, timeout)
			return m.Body, err
		},
		Budget: func() BudgetStatus {
			bc := loadExtraCfg().Budgets
			st, _ := budgetUpdate(bc, snap(), time.Now(), false, 20*time.Second)
			return st
		},
	}
	o.Events = func() []alertEvent {
		if !started {
			w.poll(cfg, time.Now()) // baseline
			started = true
			return nil
		}
		now := time.Now()
		return append(w.poll(cfg, now), budgetEvents(w, cfg, now)...)
	}
	return o
}

// canSend reports whether text/keys may be sent into p: tade-owned always, linked only with allow_linked_send.
func canSend(p Pane, allowLinked bool) bool { return !p.Ext || p.Owned || allowLinked }

// scrub removes every secret from s.
func scrub(s string, secrets ...string) string {
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "***")
		}
	}
	return s
}

// httpErr reduces a transport error to its cause (net/http's url.Error embeds the full URL, which holds the token).
func httpErr(err error, secrets ...string) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return errors.New(scrub(err.Error(), secrets...))
}

func vaultValue(name string) (string, error) {
	ss, err := openVault().List()
	if err != nil {
		return "", fmt.Errorf("vault: %v", scrub(err.Error()))
	}
	for _, s := range ss {
		if s.Name == name && s.Value != "" {
			return s.Value, nil
		}
	}
	return "", fmt.Errorf("no %q in the vault — store it with: printf '%%s' VALUE | tade vault set %s --env %s --agents none", name, name, strings.ToUpper(name))
}

// ---------- formatting ----------

var stateRank = map[string]int{"waiting": 0, "error": 1, "working": 2, "idle": 3, "done": 4}

func stateDot(s string) string {
	switch s {
	case "waiting":
		return "🟡"
	case "error":
		return "🔴"
	case "working":
		return "🔵"
	case "done":
		return "⚪"
	}
	return "🟢"
}

func sortAttentionFirst(rows []agentRow) []agentRow {
	out := append([]agentRow(nil), rows...)
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := stateRank[out[i].State], stateRank[out[j].State]
		if ri != rj {
			return ri < rj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func rowLine(r agentRow) string {
	ctx, cost := "—", "—"
	if r.Ctx.Pct >= 0 {
		ctx = fmt.Sprintf("%.0f%%", r.Ctx.Pct)
	}
	if r.Ctx.Cost >= 0 {
		cost = fmt.Sprintf("$%.2f", r.Ctx.Cost)
	}
	ext := ""
	if r.Ext {
		ext = " (linked)"
	}
	return fmt.Sprintf("%s %s%s — %s · ctx %s · %s", stateDot(r.State), r.Name, ext, r.State, ctx, cost)
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// ---------- Telegram ----------

type tgBot struct {
	base, token string
	allow       map[int64]bool
	allowLinked bool
	hc          *http.Client
	logf        func(format string, a ...any)
	o           *ops
	offset      int64
	pollSecs    int
	backoff     time.Duration
	wg          sync.WaitGroup
}

func newTgBot(token string, ec extraCfg, o *ops, logw io.Writer) *tgBot {
	b := &tgBot{base: ec.Bridge.Telegram.APIBase, token: token, allow: map[int64]bool{}, allowLinked: ec.Bridge.AllowLinkedSend,
		hc: &http.Client{Timeout: 70 * time.Second}, o: o, pollSecs: 50, backoff: 2 * time.Second}
	if b.base == "" {
		b.base = "https://api.telegram.org"
	}
	b.base = strings.TrimRight(b.base, "/")
	if ec.Bridge.Telegram.PollSecs > 0 {
		b.pollSecs = ec.Bridge.Telegram.PollSecs
	}
	if d, err := time.ParseDuration(ec.Bridge.Telegram.Backoff); err == nil && d > 0 {
		b.backoff = d
	}
	for _, id := range ec.Bridge.Telegram.Allow {
		b.allow[id] = true
	}
	b.logf = func(f string, a ...any) {
		if logw != nil {
			fmt.Fprintf(logw, "%s tade bridge: %s\n", time.Now().Format("15:04:05"), scrub(fmt.Sprintf(f, a...), token))
		}
	}
	return b
}

func (b *tgBot) call(method string, payload any) (json.RawMessage, error) {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", b.base+"/bot"+b.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return nil, httpErr(err, b.token)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telegram %s: %v", method, httpErr(err, b.token))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var env struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
	}
	if err := json.Unmarshal(data, &env); err != nil || !env.OK {
		return nil, fmt.Errorf("telegram %s: HTTP %d %s", method, resp.StatusCode, scrub(env.Description, b.token))
	}
	return env.Result, nil
}

func (b *tgBot) say(chat int64, text string) {
	if _, err := b.call("sendMessage", map[string]any{"chat_id": chat, "text": clip(text, 4000)}); err != nil {
		b.logf("send failed: %v", err)
	}
}

// push sends an alert to every allowed chat.
func (b *tgBot) push(ev alertEvent) {
	txt := alertText(ev)
	if ev.Msg == "" {
		txt = stateDot(ev.State.String()) + " " + txt
	} else {
		txt = "💸 " + txt
	}
	for id := range b.allow {
		b.say(id, txt)
	}
}

type tgUpdate struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"` // private | group | supergroup | channel
		} `json:"chat"`
		From *struct {
			ID int64 `json:"id"`
		} `json:"from"`
		Text string `json:"text"`
	} `json:"message"`
}

// pollOnce fetches and handles one batch of updates.
func (b *tgBot) pollOnce(timeout int) error {
	res, err := b.call("getUpdates", map[string]any{"offset": b.offset, "timeout": timeout, "allowed_updates": []string{"message"}})
	if err != nil {
		return err
	}
	var ups []tgUpdate
	if err := json.Unmarshal(res, &ups); err != nil {
		return err
	}
	for _, u := range ups {
		if u.UpdateID >= b.offset {
			b.offset = u.UpdateID + 1
		}
		if u.Message == nil {
			continue
		}
		chat := u.Message.Chat.ID
		if !b.allow[chat] {
			b.logf("ignored message from chat %d (not in bridge.telegram.allow)", chat)
			continue
		}
		// in a group an allowed chat is not enough: every member can write there
		if t := u.Message.Chat.Type; chat < 0 || (t != "" && t != "private") {
			var from int64
			if u.Message.From != nil {
				from = u.Message.From.ID
			}
			if from == 0 || !b.allow[from] {
				b.logf("ignored message from sender %d in chat %d (sender not in bridge.telegram.allow)", from, chat)
				continue
			}
		}
		b.handle(chat, strings.TrimSpace(u.Message.Text))
	}
	return nil
}

func (b *tgBot) handle(chat int64, text string) {
	if !strings.HasPrefix(text, "/") {
		return
	}
	f := strings.Fields(text)
	cmd := strings.ToLower(f[0])
	if i := strings.IndexByte(cmd, '@'); i > 0 {
		cmd = cmd[:i]
	}
	args := f[1:]
	rest := func(skip int) string {
		parts := strings.SplitN(text, " ", skip+1)
		if len(parts) <= skip {
			return ""
		}
		return strings.TrimSpace(parts[skip])
	}
	switch cmd {
	case "/start", "/help":
		b.say(chat, "tade bridge\n/list · /waiting · /status <agent> · /tail <agent> [n] · /send <agent> <text> · /ask <agent> <text> · /budget")
	case "/list":
		rows := sortAttentionFirst(b.o.Rows())
		if len(rows) == 0 {
			b.say(chat, "no agents")
			return
		}
		var sb strings.Builder
		for _, r := range rows {
			sb.WriteString(rowLine(r) + "\n")
		}
		b.say(chat, sb.String())
	case "/waiting":
		var sb strings.Builder
		for _, r := range sortAttentionFirst(b.o.Rows()) {
			if r.State == "waiting" {
				sb.WriteString(rowLine(r) + "\n")
			}
		}
		if sb.Len() == 0 {
			sb.WriteString("nobody is waiting for you ✓")
		}
		b.say(chat, sb.String())
	case "/budget":
		b.say(chat, fmtBudget(b.o.Budget()))
	case "/status", "/tail", "/send", "/ask":
		if len(args) == 0 {
			b.say(chat, "usage: "+cmd+" <agent>"+map[string]string{"/tail": " [n]", "/send": " <text>", "/ask": " <text>"}[cmd])
			return
		}
		p, ok := b.o.Find(args[0])
		if !ok {
			b.say(chat, "no such agent: "+args[0])
			return
		}
		b.agentCmd(chat, cmd, p, args[1:], rest(2))
	default:
		b.say(chat, "unknown command; try /help")
	}
}

func (b *tgBot) agentCmd(chat int64, cmd string, p Pane, args []string, body string) {
	switch cmd {
	case "/status":
		for _, r := range b.o.Rows() {
			if r.Name == p.Name {
				b.say(chat, rowLine(r)+"\n"+clip(r.Title, 200)+"\n"+r.Dir)
				return
			}
		}
		b.say(chat, p.Name+": not listed")
	case "/tail":
		n := 20
		if len(args) > 0 {
			if v, err := strconv.Atoi(args[0]); err == nil && v > 0 {
				n = v
			}
		}
		if n > 60 {
			n = 60
		}
		out := strings.TrimRight(stripANSI(b.o.Capture(p, n, false)), "\n ")
		lines := strings.Split(out, "\n")
		if len(lines) > n {
			lines = lines[len(lines)-n:]
		}
		b.say(chat, p.Name+":\n"+strings.Join(lines, "\n"))
	case "/send", "/ask":
		if body == "" {
			b.say(chat, "usage: "+cmd+" <agent> <text>")
			return
		}
		if !canSend(p, b.allowLinked) {
			b.say(chat, p.Name+" is a linked session (read-only). Set bridge.allow_linked_send in config.json to allow it.")
			return
		}
		if cmd == "/send" {
			if err := b.o.Text(p, body); err != nil {
				b.say(chat, "send failed: "+err.Error())
				return
			}
			b.say(chat, "sent to "+p.Name)
			return
		}
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			ans, err := b.o.Ask(p, body, 5*time.Minute)
			if err != nil {
				b.say(chat, p.Name+": "+err.Error())
				return
			}
			b.say(chat, p.Name+":\n"+stripANSI(ans))
		}()
		b.say(chat, "asked "+p.Name+" …")
	}
}

// run is the long-poll loop; once = one getUpdates (timeout 0) then return.
func (b *tgBot) run(once bool, stop <-chan struct{}) error {
	if len(b.allow) == 0 {
		return fmt.Errorf("bridge.telegram.allow is empty in %s — add your chat id(s), e.g. \"bridge\":{\"telegram\":{\"allow\":[123456789]}}", configPath())
	}
	if once {
		err := b.pollOnce(0)
		b.wg.Wait()
		return err
	}
	if b.o.Events != nil {
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					for _, ev := range b.o.Events() {
						b.push(ev)
					}
				}
			}
		}()
	}
	delay := b.backoff
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		if err := b.pollOnce(b.pollSecs); err != nil {
			b.logf("poll error: %v (retry in %s)", err, delay)
			select {
			case <-stop:
				return nil
			case <-time.After(delay):
			}
			if delay *= 2; delay > time.Minute {
				delay = time.Minute
			}
			continue
		}
		delay = b.backoff
	}
}

// ---------- Slack ----------

func slackPayload(ev alertEvent) []byte {
	txt := alertText(ev)
	if ev.Msg == "" {
		txt = stateDot(ev.State.String()) + " " + txt
	} else {
		txt = ":money_with_wings: " + txt
	}
	b, _ := json.Marshal(map[string]string{"text": txt})
	return b
}

func slackPost(hc *http.Client, webhook string, body []byte) error {
	resp, err := hc.Post(webhook, "application/json", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("slack: %v", httpErr(err, webhook))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("slack: HTTP %d", resp.StatusCode)
	}
	return nil
}

// ---------- CLI ----------

func cmdBridge(cfg Config, f flags) int {
	if len(f.pos) == 0 || (f.pos[0] != "telegram" && f.pos[0] != "slack") {
		return die(fmt.Errorf("usage: tade bridge telegram [--once] | tade bridge slack [--once|--test]\n" +
			"  secrets live in the vault: printf '%%s' TOKEN | tade vault set telegram_token --env TELEGRAM_TOKEN --agents none\n" +
			"  Slack is alerts-only (incoming webhook, vault name slack_webhook); for interactive control use Telegram or `tade web`."))
	}
	ec := loadExtraCfg()
	switch f.pos[0] {
	case "telegram":
		tok, err := vaultValue("telegram_token")
		if err != nil {
			return die(err)
		}
		b := newTgBot(tok, ec, realOps(cfg), os.Stderr)
		if v := f.get("api"); v != "" {
			b.base = strings.TrimRight(v, "/")
		}
		if err := b.run(f.on("once"), nil); err != nil {
			return die(err)
		}
	case "slack":
		hook, err := vaultValue("slack_webhook")
		if err != nil {
			return die(err)
		}
		hc := &http.Client{Timeout: 15 * time.Second}
		if f.on("test") {
			if err := slackPost(hc, hook, slackPayload(alertEvent{Name: "tade", State: Done, Msg: "tade slack bridge test"})); err != nil {
				return die(err)
			}
			fmt.Println("sent test message")
			return 0
		}
		o := realOps(cfg)
		deadline := time.Now().Add(60 * time.Second)
		for {
			evs := o.Events()
			for _, ev := range evs {
				if err := slackPost(hc, hook, slackPayload(ev)); err != nil {
					fmt.Fprintln(os.Stderr, "tade:", err)
				}
			}
			if f.on("once") && (len(evs) > 0 || time.Now().After(deadline)) {
				return 0
			}
			time.Sleep(2 * time.Second)
		}
	}
	return 0
}
