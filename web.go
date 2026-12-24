//go:build tadenet

package main

// AC37 — `tade web`: one embedded page + a small JSON API. A separate process; nothing here runs at default startup.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html
var webIndex []byte

// webCSP is the policy of the page (OSS-21): its own inline script and style element, named by
// hash, style attributes, and same-origin fetches. Nothing else loads.
func webCSP() string {
	hash := func(tag string) string {
		_, rest, _ := bytes.Cut(webIndex, []byte("<"+tag+">"))
		body, _, _ := bytes.Cut(rest, []byte("</"+tag+">"))
		sum := sha256.Sum256(body)
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return "default-src 'none'; script-src " + hash("script") + "; style-src " + hash("style") +
		"; style-src-attr 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

func webTokenPath() string { return filepath.Join(homeDir(), "web_token") }

// loadWebToken returns the stored token, creating a random one (0600) when missing.
func loadWebToken() (string, error) {
	if b, err := os.ReadFile(webTokenPath()); err == nil {
		if t := strings.TrimSpace(string(b)); len(t) >= 16 {
			return t, nil
		}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	t := hex.EncodeToString(raw)
	if err := os.MkdirAll(homeDir(), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(webTokenPath(), []byte(t+"\n"), 0o600); err != nil {
		return "", err
	}
	_ = os.Chmod(webTokenPath(), 0o600)
	return t, nil
}

type webServer struct {
	token       string
	o           *ops
	allowLinked bool
}

func (s *webServer) authed(r *http.Request) bool {
	got := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		got = strings.TrimSpace(h[7:])
	} else {
		got = r.URL.Query().Get("token")
	}
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) == 1
}

func jsonOut(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func jerr(w http.ResponseWriter, code int, msg string) {
	jsonOut(w, code, map[string]string{"error": msg})
}

type webRow struct {
	agentRow
	CanSend bool `json:"can_send"`
}

func (s *webServer) handler() http.Handler {
	mux := http.NewServeMux()
	csp := webCSP()
	guard := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !s.authed(r) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="tade"`)
				jerr(w, http.StatusUnauthorized, "unauthorized: pass the token as Authorization: Bearer or ?token=")
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("/", guard(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", csp)
		_, _ = w.Write(webIndex)
	}))
	mux.HandleFunc("/api/agents", guard(func(w http.ResponseWriter, r *http.Request) {
		rows := s.o.Rows()
		out := make([]webRow, len(rows))
		for i, rw := range rows {
			out[i] = webRow{rw, !rw.Ext || rw.Owned || s.allowLinked}
		}
		jsonOut(w, 200, map[string]any{"agents": out, "budget": s.o.Budget(), "ts": time.Now().Unix()})
	}))
	mux.HandleFunc("/api/budget", guard(func(w http.ResponseWriter, r *http.Request) {
		jsonOut(w, 200, s.o.Budget())
	}))
	mux.HandleFunc("/api/capture", guard(func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.o.Find(r.URL.Query().Get("agent"))
		if !ok {
			jerr(w, 404, "no such agent")
			return
		}
		n := 200
		if v, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && v > 0 {
			n = min(v, 1000)
		}
		jsonOut(w, 200, map[string]any{"agent": p.Name, "text": s.o.Capture(p, n, true), "can_send": canSend(p, s.allowLinked)})
	}))
	post := func(h func(w http.ResponseWriter, p Pane, body map[string]string)) http.HandlerFunc {
		return guard(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				jerr(w, 405, "POST only")
				return
			}
			var body map[string]string
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
				jerr(w, 400, "bad JSON")
				return
			}
			p, ok := s.o.Find(body["agent"])
			if !ok {
				jerr(w, 404, "no such agent")
				return
			}
			if !canSend(p, s.allowLinked) {
				jerr(w, 403, p.Name+" is a linked session (read-only); set web.allow_linked_send in config.json to allow input")
				return
			}
			h(w, p, body)
		})
	}
	mux.HandleFunc("/api/send", post(func(w http.ResponseWriter, p Pane, body map[string]string) {
		if body["text"] == "" {
			jerr(w, 400, "empty text")
			return
		}
		if err := s.o.Text(p, body["text"]); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		jsonOut(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("/api/key", post(func(w http.ResponseWriter, p Pane, body map[string]string) {
		if !allowedKeys[body["key"]] {
			jerr(w, 400, "key not allowed")
			return
		}
		if err := s.o.Key(p, body["key"]); err != nil {
			jerr(w, 500, err.Error())
			return
		}
		jsonOut(w, 200, map[string]bool{"ok": true})
	}))
	// OSS-21: on every response, also 401 and 404.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		mux.ServeHTTP(w, r)
	})
}

func cmdWeb(cfg Config, f flags) int {
	addr := f.get("addr")
	if addr == "" {
		addr = "127.0.0.1:7766"
	}
	if f.on("public") {
		if !strings.Contains(f.get("addr"), ":") || f.get("addr") == "" {
			addr = "0.0.0.0:7766"
		}
		if h, _, _ := net.SplitHostPort(addr); h == "127.0.0.1" || h == "localhost" {
			_, port, _ := net.SplitHostPort(addr)
			addr = "0.0.0.0:" + port
		}
	} else if h, _, err := net.SplitHostPort(addr); err != nil || !(h == "127.0.0.1" || h == "localhost" || h == "::1") {
		return die(fmt.Errorf("refusing to bind %q without --public (default 127.0.0.1:7766)", addr))
	}
	tok, err := loadWebToken()
	if err != nil {
		return die(err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return die(err)
	}
	s := &webServer{token: tok, o: realOps(cfg), allowLinked: loadExtraCfg().Web.AllowLinkedSend || loadExtraCfg().Bridge.AllowLinkedSend}
	host := ln.Addr().String()
	if f.on("public") {
		_, port, _ := net.SplitHostPort(host)
		host = "<this-machine>:" + port
	}
	fmt.Printf("tade web → http://%s/?token=%s\n", host, tok)
	if f.on("public") {
		fmt.Println("  --public: reachable from your network; anyone with this URL controls your agents. Prefer Tailscale/SSH tunnel.")
	}
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second}
	if err := srv.Serve(ln); err != nil {
		return die(err)
	}
	return 0
}
