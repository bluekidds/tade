//go:build tadenet

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------- fakes ----------

func fakeOps() (*ops, *[]string) {
	var mu sync.Mutex
	var log []string
	rows := []agentRow{
		{Name: "idle1", Agent: "claude", State: "idle", Project: "/p/a", Ctx: Ctx{Pct: 12, Cost: 1.5}},
		{Name: "wait1", Agent: "codex", State: "waiting", Project: "/p/a", Ctx: Ctx{Pct: 71, Cost: 3}},
		{Name: "mini/ext", Agent: "claude", State: "working", Ext: true, Host: "mini", Ctx: Ctx{Pct: -1, Cost: -1}},
	}
	panes := map[string]Pane{"idle1": {ID: "%1", Name: "idle1"}, "wait1": {ID: "%2", Name: "wait1"}, "mini/ext": {ID: "%3", Name: "mini/ext", Ext: true}}
	return &ops{
		Rows: func() []agentRow { return rows },
		Find: func(n string) (Pane, bool) { p, ok := panes[n]; return p, ok },
		Capture: func(p Pane, n int, ansi bool) string {
			s := ""
			for i := 0; i < 100; i++ {
				s += "\x1b[31mline\x1b[0m\n"
			}
			return s
		},
		Text: func(p Pane, text string) error {
			mu.Lock()
			log = append(log, "text:"+p.Name+":"+text)
			mu.Unlock()
			return nil
		},
		Key: func(p Pane, k string) error {
			mu.Lock()
			log = append(log, "key:"+p.Name+":"+k)
			mu.Unlock()
			return nil
		},
		Ask:    func(p Pane, q string, d time.Duration) (string, error) { return "answer", nil },
		Budget: func() BudgetStatus { return BudgetStatus{Day: "d", Spent: 5, Limit: 10, Pct: 50, Action: "warn"} },
	}, &log
}

// ---------- Telegram ----------

type tgFake struct {
	mu   sync.Mutex
	sent []map[string]any
	srv  *httptest.Server
}

func newTgFake(t *testing.T, token string, updates string) *tgFake {
	f := &tgFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/bot" + token + "/getUpdates":
			io.WriteString(w, `{"ok":true,"result":`+updates+`}`)
		case "/bot" + token + "/sendMessage":
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			f.mu.Lock()
			f.sent = append(f.sent, m)
			f.mu.Unlock()
			io.WriteString(w, `{"ok":true,"result":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *tgFake) texts(chat float64) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sb strings.Builder
	for _, m := range f.sent {
		if m["chat_id"] == chat {
			sb.WriteString(m["text"].(string) + "\n---\n")
		}
	}
	return sb.String()
}

func TestTelegramAllowedIgnoredAndNoTokenLeak(t *testing.T) {
	budHome(t)
	const tok = "123456:SECRET-TOKEN-xyz"
	ups := `[
 {"update_id":10,"message":{"chat":{"id":111},"text":"/list"}},
 {"update_id":11,"message":{"chat":{"id":111},"text":"/tail idle1 500"}},
 {"update_id":12,"message":{"chat":{"id":111},"text":"/send idle1 hello there"}},
 {"update_id":13,"message":{"chat":{"id":111},"text":"/send mini/ext nope"}},
 {"update_id":14,"message":{"chat":{"id":999},"text":"/list TOP-SECRET-CONTENT"}},
 {"update_id":15,"message":{"chat":{"id":111},"text":"/waiting"}},
 {"update_id":16,"message":{"chat":{"id":111},"text":"/budget"}},
 {"update_id":17,"message":{"chat":{"id":111},"text":"/ask wait1 what now"}},
 {"update_id":18,"message":{"chat":{"id":111},"text":"/status wait1"}}]`
	fk := newTgFake(t, tok, ups)
	o, log := fakeOps()
	var logs bytes.Buffer
	ec := extraCfg{}
	ec.Bridge.Telegram.APIBase = fk.srv.URL
	ec.Bridge.Telegram.Allow = []int64{111}
	b := newTgBot(tok, ec, o, &logs)
	if err := b.run(true, nil); err != nil {
		t.Fatal(err)
	}
	out := fk.texts(111)
	if fk.texts(999) != "" {
		t.Fatal("answered a chat that is not allowed")
	}
	// /list: waiting agent first
	if i, j := strings.Index(out, "wait1"), strings.Index(out, "idle1"); i < 0 || j < 0 || i > j {
		t.Fatalf("list not attention-first:\n%s", out)
	}
	if !strings.Contains(out, "71%") || !strings.Contains(out, "$3.00") {
		t.Fatalf("ctx/cost missing:\n%s", out)
	}
	// /tail capped at 60 lines and ANSI stripped
	if strings.Contains(out, "\x1b") || strings.Count(out, "line\n") != 60 {
		t.Fatalf("tail not stripped/capped")
	}
	if strings.Join(*log, "|") != "text:idle1:hello there" {
		t.Fatalf("send log: %v (linked must be refused)", *log)
	}
	if !strings.Contains(out, "read-only") || !strings.Contains(out, "answer") || !strings.Contains(out, "$5.00") && !strings.Contains(out, "50%") {
		t.Fatalf("missing replies:\n%s", out)
	}
	if strings.Contains(logs.String(), tok) || strings.Contains(logs.String(), "TOP-SECRET-CONTENT") || !strings.Contains(logs.String(), "999") {
		t.Fatalf("log must name the chat but never the token or content: %q", logs.String())
	}
	if b.offset != 19 {
		t.Fatalf("offset %d", b.offset)
	}
	// linked send allowed by config
	ec.Bridge.AllowLinkedSend = true
	b2 := newTgBot(tok, ec, o, &logs)
	b2.handle(111, "/send mini/ext ok")
	if got := strings.Join(*log, "|"); !strings.HasSuffix(got, "text:mini/ext:ok") {
		t.Fatalf("allow_linked_send ignored: %s", got)
	}
	// push alerts go to allowed chats only
	b.push(alertEvent{Name: "wait1", State: Waiting})
	b.push(alertEvent{Name: "budget", State: Errored, Msg: "budget: daily at 80%"})
	if o := fk.texts(111); !strings.Contains(o, "wait1 needs you") || !strings.Contains(o, "budget: daily at 80%") {
		t.Fatalf("push missing:\n%s", o)
	}
}

func TestTelegramErrorsNeverContainToken(t *testing.T) {
	budHome(t)
	const tok = "777:LEAKME"
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // connection refused → url.Error would normally embed the full URL
	o, _ := fakeOps()
	var logs bytes.Buffer
	ec := extraCfg{}
	ec.Bridge.Telegram.APIBase = url
	ec.Bridge.Telegram.Allow = []int64{1}
	b := newTgBot(tok, ec, o, &logs)
	err := b.run(true, nil)
	if err == nil || strings.Contains(err.Error(), "LEAKME") {
		t.Fatalf("err=%v", err)
	}
	b.logf("x %s", tok)
	if strings.Contains(logs.String(), "LEAKME") {
		t.Fatal("log leaked token")
	}
	if err := (&tgBot{allow: map[int64]bool{}}).run(true, nil); err == nil {
		t.Fatal("empty allow list must refuse to run")
	}
}

func TestSlackPayloadAndPost(t *testing.T) {
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got, _ = io.ReadAll(r.Body) }))
	defer srv.Close()
	p := slackPayload(alertEvent{Name: "wait1", State: Waiting})
	if err := slackPost(srv.Client(), srv.URL+"/hook/SECRETPATH", p); err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if json.Unmarshal(got, &m) != nil || !strings.Contains(m["text"], "wait1 needs you") {
		t.Fatalf("payload %s", got)
	}
	if !strings.Contains(string(slackPayload(alertEvent{Name: "budget", State: Errored, Msg: "budget: daily at 80%"})), "budget: daily at 80%") {
		t.Fatal("budget payload")
	}
	url := srv.URL + "/hook/SECRETPATH"
	srv.Close()
	if err := slackPost(&http.Client{Timeout: time.Second}, url, p); err == nil || strings.Contains(err.Error(), "SECRETPATH") {
		t.Fatalf("webhook leaked in error: %v", err)
	}
}

// ---------- web ----------

func webGet(t *testing.T, h http.Handler, method, path, tok, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestWebAuthAPIAndLinkedReadOnly(t *testing.T) {
	budHome(t)
	tok, err := loadWebToken()
	if err != nil {
		t.Fatal(err)
	}
	if t2, _ := loadWebToken(); t2 != tok {
		t.Fatal("token must be stable")
	}
	if fi, _ := os.Stat(webTokenPath()); fi.Mode().Perm() != 0o600 {
		t.Fatalf("web_token perms %v", fi.Mode())
	}
	o, log := fakeOps()
	s := &webServer{token: tok, o: o}
	h := s.handler()
	for _, p := range []string{"/", "/api/agents", "/api/budget", "/api/capture?agent=idle1"} {
		if c := webGet(t, h, "GET", p, "", "").Code; c != 401 {
			t.Fatalf("%s without token = %d", p, c)
		}
		if c := webGet(t, h, "GET", p, "wrong", "").Code; c != 401 {
			t.Fatalf("%s wrong token = %d", p, c)
		}
	}
	if c := webGet(t, h, "POST", "/api/send", "", `{"agent":"idle1","text":"x"}`).Code; c != 401 {
		t.Fatalf("send unauth = %d", c)
	}
	if w := webGet(t, h, "GET", "/?token="+tok, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "<title>tade</title>") {
		t.Fatalf("index %d", w.Code)
	}
	w := webGet(t, h, "GET", "/api/agents", tok, "")
	var res struct {
		Agents []map[string]any `json:"agents"`
		Budget map[string]any   `json:"budget"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || len(res.Agents) != 3 {
		t.Fatalf("agents json: %v %s", err, w.Body)
	}
	for _, k := range []string{"name", "state", "ctx", "host", "ext", "can_send", "title", "project"} {
		if _, ok := res.Agents[0][k]; !ok {
			t.Fatalf("agent json lacks %q: %v", k, res.Agents[0])
		}
	}
	if res.Agents[2]["can_send"] != false || res.Agents[0]["can_send"] != true || res.Budget["pct"].(float64) != 50 {
		t.Fatalf("can_send/budget wrong: %v", res)
	}
	cw := webGet(t, h, "GET", "/api/capture?agent=idle1&n=5", tok, "")
	if !strings.Contains(cw.Body.String(), `"text"`) || cw.Code != 200 {
		t.Fatalf("capture %d %s", cw.Code, cw.Body)
	}
	if webGet(t, h, "GET", "/api/capture?agent=nope", tok, "").Code != 404 {
		t.Fatal("unknown agent must 404")
	}
	if c := webGet(t, h, "POST", "/api/send", tok, `{"agent":"idle1","text":"hi"}`).Code; c != 200 {
		t.Fatalf("send = %d", c)
	}
	if c := webGet(t, h, "POST", "/api/key", tok, `{"agent":"wait1","key":"Enter"}`).Code; c != 200 {
		t.Fatalf("key = %d", c)
	}
	if c := webGet(t, h, "POST", "/api/key", tok, `{"agent":"wait1","key":"rm -rf"}`).Code; c != 400 {
		t.Fatalf("bad key = %d", c)
	}
	// linked panes are read-only by default
	if c := webGet(t, h, "POST", "/api/send", tok, `{"agent":"mini/ext","text":"x"}`).Code; c != 403 {
		t.Fatalf("linked send = %d", c)
	}
	if c := webGet(t, h, "POST", "/api/key", tok, `{"agent":"mini/ext","key":"Enter"}`).Code; c != 403 {
		t.Fatalf("linked key = %d", c)
	}
	if got := strings.Join(*log, "|"); got != "text:idle1:hi|key:wait1:Enter" {
		t.Fatalf("log %s", got)
	}
	s.allowLinked = true
	if c := webGet(t, s.handler(), "POST", "/api/send", tok, `{"agent":"mini/ext","text":"x"}`).Code; c != 200 {
		t.Fatalf("allow_linked_send ignored = %d", c)
	}
}

func TestWebIndexSizeAndNoCDN(t *testing.T) {
	if len(webIndex) >= 40*1024 {
		t.Fatalf("index.html is %d bytes (limit 40 KB)", len(webIndex))
	}
	s := string(webIndex)
	if strings.Contains(s, "http://") || strings.Contains(s, "https://") || strings.Contains(s, "//cdn") {
		t.Fatal("index.html must not load anything from the network")
	}
	for _, want := range []string{"/api/agents", "/api/capture", "/api/send", "/api/key", "Needs you", "Approve"} {
		if !strings.Contains(s, want) {
			t.Fatalf("index.html lacks %q", want)
		}
	}
}
