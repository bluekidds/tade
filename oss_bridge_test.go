//go:build tadenet

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// OSS-12: in a group, an allowed chat is not enough.
func TestOSSTelegramGroupSender(t *testing.T) {
	budHome(t)
	const tok = "1:T"
	ups := `[
 {"update_id":1,"message":{"chat":{"id":-500,"type":"group"},"from":{"id":999},"text":"/send idle1 from-stranger"}},
 {"update_id":2,"message":{"chat":{"id":-500,"type":"supergroup"},"text":"/send idle1 no-sender"}},
 {"update_id":3,"message":{"chat":{"id":-500},"from":{"id":999},"text":"/send idle1 negative-id"}},
 {"update_id":4,"message":{"chat":{"id":-500,"type":"group"},"from":{"id":111},"text":"/send idle1 from-owner"}},
 {"update_id":5,"message":{"chat":{"id":111,"type":"private"},"from":{"id":111},"text":"/send idle1 private"}}]`
	fk := newTgFake(t, tok, ups)
	o, _ := fakeOps()
	var sent []string
	o.Text = func(_ Pane, s string) error { sent = append(sent, s); return nil }
	var logs bytes.Buffer
	ec := extraCfg{}
	ec.Bridge.Telegram.APIBase = fk.srv.URL
	ec.Bridge.Telegram.Allow = []int64{111, -500}
	if err := newTgBot(tok, ec, o, &logs).run(true, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sent, ","); got != "from-owner,private" {
		t.Fatalf("sent %q\n%s", got, logs.String())
	}
	if n := strings.Count(fk.texts(-500), "---"); n != 1 {
		t.Fatalf("rejected messages must get no reply: %q", fk.texts(-500))
	}
	if n := strings.Count(logs.String(), "ignored message"); n != 3 {
		t.Fatalf("rejected messages must be logged: %s", logs.String())
	}
}

// OSS-4: /ask goes through askLive, so the question carries its id.
func TestOSSBridgeAskCarriesID(t *testing.T) {
	budHome(t)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	o := realOps(Config{})
	got := make(chan string, 1)
	go func() {
		a, err := o.Ask(Pane{Name: "oss-peer"}, "ping?", 10*time.Second)
		if err != nil {
			a = err.Error()
		}
		got <- a
	}()
	var q Msg
	for i := 0; i < 500 && q.ID == ""; i++ {
		if ms, _ := readInbox("oss-peer"); len(ms) > 0 {
			q = ms[0]
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !strings.Contains(q.Body, "ping? (reply with: tade send "+q.From+" --re "+q.ID+" ") {
		t.Fatalf("hint: %q", q.Body)
	}
	for _, r := range []Msg{{Re: "another", Body: "wrong"}, {Re: q.ID, Body: "pong"}} {
		r.TS, r.From, r.To, r.ID = time.Now(), "oss-peer", q.From, msgID()
		if err := appendMsg(r); err != nil {
			t.Fatal(err)
		}
	}
	if a := <-got; a != "pong" {
		t.Fatalf("answer %q", a)
	}
}

// OSS-21: security headers of `tade web`.
func TestOSSWebSecurityHeaders(t *testing.T) {
	o, _ := fakeOps()
	h := (&webServer{token: "0123456789abcdef", o: o}).handler()
	for _, url := range []string{"/?token=0123456789abcdef", "/api/agents?token=0123456789abcdef", "/api/agents", "/nope?token=0123456789abcdef"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", url, nil))
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s: headers %v", url, w.Header())
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/?token=0123456789abcdef", nil))
	csp := w.Header().Get("Content-Security-Policy")
	for _, tag := range []string{"script", "style"} {
		els := regexp.MustCompile(`(?s)<`+tag+`[^>]*>(.*?)</`+tag+`>`).FindAllStringSubmatch(w.Body.String(), -1)
		if len(els) != 1 {
			t.Fatalf("the policy covers one <%s>, the page has %d", tag, len(els))
		}
		sum := sha256.Sum256([]byte(els[0][1]))
		if want := tag + "-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"; !strings.Contains(csp, want) {
			t.Fatalf("CSP %q lacks %q", csp, want)
		}
	}
	for _, want := range []string{"default-src 'none'", "connect-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "script-src 'unsafe-inline'") || regexp.MustCompile(`<[^>]+\son[a-z]+=`).Match(webIndex) {
		t.Fatalf("inline event handlers or unsafe scripts: %q", csp)
	}
}
