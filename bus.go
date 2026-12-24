package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Msg is one message on the agent bus. Every recipient has an append-only JSONL inbox.
type Msg struct {
	TS   time.Time `json:"ts"`
	From string    `json:"from"`
	To   string    `json:"to"`
	Body string    `json:"body"`
	ID   string    `json:"id"`
	Re   string    `json:"re,omitempty"` // id of the question this message answers
}

func busDir() string { return filepath.Join(homeDir(), "bus") }

func me() string {
	if n := os.Getenv("TADE_NAME"); n != "" {
		return n
	}
	return "you"
}

func appendMsg(m Msg) error {
	if err := os.MkdirAll(busDir(), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(busDir(), cleanName(m.To)+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	b, _ := json.Marshal(m)
	_, err = f.Write(append(b, '\n'))
	return err
}

// send delivers a message: always to the inbox file, and live into the pane if the agent is interactive.
func send(from, to, body string) (Msg, error) {
	return deliver(Msg{TS: time.Now(), From: from, To: to, Body: body, ID: msgID()})
}

func msgID() string { return fmt.Sprintf("%d", time.Now().UnixNano()) }

// askLive sends a question to a live agent and waits for the answer. The question carries its own id in the
// reply hint, so an answer to another question is never taken for this one.
func askLive(from, to, q string, timeout time.Duration) (Msg, error) {
	since := time.Now()
	id := msgID()
	body := q + " (reply with: tade send " + from + " --re " + id + " \"<answer>\")"
	if _, err := deliver(Msg{TS: since, From: from, To: to, Body: body, ID: id}); err != nil {
		return Msg{}, err
	}
	return waitReplyTo(from, to, id, since, timeout)
}

// deliver stores a ready-made message and types it into the recipient's pane.
func deliver(m Msg) (Msg, error) {
	from, to, body := m.From, m.To, m.Body
	if err := appendMsg(m); err != nil {
		return m, err
	}
	if p, ok := findAgent(to); ok && !p.Dead && p.Mode == "interactive" {
		line := "[tade from " + from + "] " + strings.ReplaceAll(body, "\n", " ")
		if err := sendTextPane(p, line); err != nil {
			return m, err
		}
	}
	return m, nil
}

func readInbox(name string) ([]Msg, error) {
	f, err := os.Open(filepath.Join(busDir(), cleanName(name)+".jsonl"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var ms []Msg
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	for sc.Scan() {
		var m Msg
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			ms = append(ms, m)
		}
	}
	return ms, sc.Err()
}

func allInboxes() ([]Msg, error) {
	files, _ := filepath.Glob(filepath.Join(busDir(), "*.jsonl"))
	var all []Msg
	for _, f := range files {
		ms, err := readInbox(strings.TrimSuffix(filepath.Base(f), ".jsonl"))
		if err != nil {
			return nil, err
		}
		all = append(all, ms...)
	}
	for i := 1; i < len(all); i++ {
		for j := i; j > 0 && all[j].TS.Before(all[j-1].TS); j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
	return all, nil
}

// waitReply blocks until `from` sends a message to `to` after `since`.
func waitReply(to, from string, since time.Time, timeout time.Duration) (Msg, error) {
	return waitReplyTo(to, from, "", since, timeout)
}

// waitReplyTo waits for the answer to question `id`. A message whose re is id wins; one without re is also
// accepted (agents forget it); one whose re names another question never is. id "" accepts anything.
func waitReplyTo(to, from, id string, since time.Time, timeout time.Duration) (Msg, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ms, _ := readInbox(to)
		var plain *Msg
		for i, m := range ms {
			if m.From != from || !m.TS.After(since) {
				continue
			}
			if id == "" || m.Re == id {
				return m, nil
			}
			if m.Re == "" && plain == nil {
				plain = &ms[i]
			}
		}
		if plain != nil {
			return *plain, nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	return Msg{}, fmt.Errorf("timeout waiting for reply from %s", from)
}

func formatMsg(m Msg) string {
	return fmt.Sprintf("%s  %s → %s: %s", m.TS.Local().Format("01-02 15:04:05"), m.From, m.To, m.Body)
}
