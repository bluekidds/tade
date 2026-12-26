package main

// AC-ELSEWHERE: every conversation outside tade in one list (`tade elsewhere`, the "elsewhere" field of
// `tade watch`), and `tade continue` to move one here. What differs per AI is in provider.go.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

// ---- a project's session: title, project and thread -------------------------------------------------

const (
	rcMetaMark   = "rcmeta|"
	rcMetaWindow = 512 << 10
	projTitleMax = 80
	projFragMax  = 600
)

var (
	projIDRe     = lazyRe(`<project id="(chan_[A-Za-z0-9]{4,64})"`)
	projLinkRe   = lazyRe(`https://claude\.ai/code/project/(chan_[A-Za-z0-9]{4,64})\?thread=(cmsg_[A-Za-z0-9]{4,64})`)
	projThreadRe = lazyRe(`"hearthRelayThreadTs" *: *"(cmsg_[A-Za-z0-9]{4,64})"`)
)

// okTaggedID: prefix followed by 4 to 64 ASCII letters or digits. Only such an id goes into a URL.
func okTaggedID(s, prefix string) bool {
	id, ok := strings.CutPrefix(s, prefix)
	return ok && len(id) >= 4 && len(id) <= 64 && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) < 0
}

// projFacts is what the start of a transcript says about a project's session. note and msg are raw texts.
type projFacts struct {
	project           bool // a line carries projectsSession: true
	note, msg         string
	projectID, thread string
}

// projectURL is built by tade from validated ids only.
func projectURL(projectID, thread string) string {
	if !okTaggedID(projectID, "chan_") {
		return ""
	}
	u := rcURLBase + "project/" + projectID
	if okTaggedID(thread, "cmsg_") {
		u += "?thread=" + thread
	}
	return u
}

// firstSentence is the title made of a note or message.
func firstSentence(s string) string {
	s = strings.TrimSpace(rcUnescape(s))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = cleanText(s)
	for i, r := range s {
		end := i + len(string(r))
		if r == '。' || r == '！' || r == '？' || (r == '.' || r == '!' || r == '?') && (end == len(s) || s[end] == ' ') {
			s = s[:end]
			break
		}
	}
	s = strings.TrimRight(s, ".。 ")
	if r := []rune(s); len(r) > projTitleMax {
		s = string(r[:projTitleMax-1]) + "…"
	}
	return s
}

// title: the note, else the person's message of the wake, else "Task in <folder>". Never a cited text.
func (f projFacts) title(cwd string) string {
	if t := firstSentence(f.note); t != "" {
		return t
	}
	if t := firstSentence(f.msg); t != "" {
		return t
	}
	if d := rcFolder(cwd); d != "" {
		return "Task in " + d
	}
	return "Task"
}

// cutCited removes the quoted texts of a relay.
func cutCited(s string) string {
	for {
		a := strings.Index(s, "<cited")
		if a < 0 {
			return s
		}
		b := strings.Index(s[a:], "</cited>")
		if b < 0 {
			return s[:a]
		}
		s = s[:a] + s[a+b+len("</cited>"):]
	}
}

// parseProjFacts reads the first rcMetaWindow bytes of a transcript (this Mac). The awk in rcMetaAwk does the
// same on a host.
func parseProjFacts(head []byte) projFacts {
	var f projFacts
	relaySeen := false
	for _, l := range bytes.Split(head, []byte("\n")) {
		if !bytes.Contains(l, []byte(`"projectsSession"`)) {
			continue
		}
		var j struct {
			jline
			ProjectsSession bool `json:"projectsSession"`
		}
		if json.Unmarshal(bytes.TrimSpace(l), &j) != nil || !j.ProjectsSession {
			continue
		}
		f.project = true
		if j.Type != "user" {
			continue
		}
		t := strings.TrimSpace(userText(j.Message.Content))
		switch {
		case strings.HasPrefix(t, "<relay ") && !relaySeen:
			relaySeen = true
			if _, rest, ok := strings.Cut(cutCited(t), "<note>"); ok {
				if note, _, ok := strings.Cut(rest, "</note>"); ok {
					f.note = note
				}
			}
			if m := projThreadRe().FindSubmatch(l); m != nil {
				f.thread = string(m[1])
			}
		case strings.HasPrefix(t, "<wake"):
			if m := projIDRe().FindStringSubmatch(t); m != nil && f.projectID == "" {
				f.projectID = m[1]
			}
			if f.msg == "" {
				for _, m := range rcMessageRe().FindAllStringSubmatch(t, -1) {
					if strings.Contains(m[1], `from="human"`) {
						f.msg = m[2]
						break
					}
				}
			}
		}
	}
	if f.thread == "" && f.projectID != "" {
		for _, m := range projLinkRe().FindAllSubmatch(head, -1) {
			if string(m[1]) == f.projectID {
				f.thread = string(m[2])
				break
			}
		}
	}
	return f
}

// jsonFragment decodes a piece of a JSON string as it stands in the transcript; a cut escape at its end goes.
func jsonFragment(s string) string {
	for i := 0; i < 8 && s != ""; i++ {
		var out string
		if json.Unmarshal([]byte(`"`+s+`"`), &out) == nil {
			return strings.ToValidUTF8(out, "")
		}
		s = s[:len(s)-1]
	}
	return ""
}

// parseRemoteMeta reads the "rcmeta|<session id>|<letter>|<value>" lines of the feed script.
func parseRemoteMeta(out string) map[string]projFacts {
	m := map[string]projFacts{}
	for _, l := range strings.Split(out, "\n") {
		s, ok := strings.CutPrefix(strings.TrimSpace(l), rcMetaMark)
		if !ok {
			continue
		}
		p := strings.SplitN(s, "|", 3)
		if len(p) != 3 || !sessIDRe().MatchString(p[0]) {
			continue
		}
		f := m[p[0]]
		f.project = true
		switch p[1] {
		case "n":
			f.note = jsonFragment(p[2])
		case "m":
			f.msg = jsonFragment(p[2])
		case "p":
			if okTaggedID(p[2], "chan_") {
				f.projectID = p[2]
			}
		case "t":
			if okTaggedID(p[2], "cmsg_") {
				f.thread = p[2]
			}
		}
		m[p[0]] = f
	}
	return m
}

// rcMetaAwk prints the rcmeta lines of one transcript start. The fragments stay JSON-escaped, so they hold no
// line break or control character. No single quotes in here.
const rcMetaAwk = `function frag(s, op, cl,    a, b) { a = index(s, op); if (!a) return ""; s = substr(s, a + length(op)); b = index(s, cl); if (!b) return ""; return substr(s, 1, (b - 1 < 600 ? b - 1 : 600)) }
function ident(s,    i) { for (i = 1; i <= length(s); i++) if (substr(s, i, 1) !~ /[A-Za-z0-9_]/) break; return substr(s, 1, i - 1) }
{
  s = $0; k = "https://claude.ai/code/project/"
  while ((a = index(s, k)) > 0) { s = substr(s, a + length(k)); c = ident(s); r = substr(s, length(c) + 1, 64); if (index(r, "?thread=") == 1 && !(c in link)) link[c] = ident(substr(r, 9)) }
}
index($0, "\"projectsSession\":true") && index($0, "\"type\":\"user\"") {
  s = $0
  if (index(s, "\\u003")) { gsub(/\\u003[cC]/, "<", s); gsub(/\\u003[eE]/, ">", s) }
  seen = 1
  if (!relay && index(s, "<relay ")) {
    relay = 1
    while ((a = index(s, "<cited")) > 0) { b = index(substr(s, a), "</cited>"); if (!b) { s = substr(s, 1, a - 1); break }; s = substr(s, 1, a - 1) substr(s, a + b + 7) }
    note = frag(s, "<note>", "</note>")
    a = index($0, "\"hearthRelayThreadTs\":\""); if (a) thread = ident(substr($0, a + 23))
  } else if (index(s, "<wake")) {
    if (pid == "") { a = index(s, "<project id=\\\""); if (a) pid = ident(substr(s, a + 14)) }
    while (msg == "" && (a = index(s, "<message ")) > 0) {
      s = substr(s, a + 9); b = index(s, ">"); if (!b) break
      if (index(substr(s, 1, b), "from=\\\"human\\\"")) { c = index(s, "</message>"); if (c) msg = substr(s, b + 1, (c - b - 1 < 600 ? c - b - 1 : 600)) }
    }
  }
}
END {
  if (!seen) exit
  print head "s|1"
  if (note != "") print head "n|" note
  if (msg != "") print head "m|" msg
  if (pid != "") print head "p|" pid
  if (thread == "" && pid != "" && (pid in link)) thread = link[pid]
  if (thread != "") print head "t|" thread
}`

// loadMarks is transcriptMarks, with "-" when there is no conversation file at all.
func loadMarks(sid string) string {
	if sessIDRe().MatchString(sid) && transcriptPath(sid) == "" {
		return "-"
	}
	return transcriptMarks(sid)
}

// sessionProject says whether a project runs a session, from its marks. hosted: the Claude app or desktop runs it.
// nil = not known. A session in a terminal window without a conversation file has said nothing yet.
func sessionProject(marks string, hosted bool) *bool {
	if hosted && (marks == "" || marks == "-") {
		return nil
	}
	v := strings.Contains(marks, "j")
	return &v
}

type factEnt struct {
	size  int64
	facts projFacts
}

// localFacts reads the start of this Mac's transcript of sid, again only while it is still growing into the
// window and something is missing.
func localFacts(cache map[string]factEnt, sid string) projFacts {
	e, ok := cache[sid]
	if ok && (e.size >= rcMetaWindow || e.facts.thread != "" && e.facts.note != "") {
		return e.facts
	}
	path := transcriptPath(sid)
	if path == "" {
		return projFacts{}
	}
	fi, err := os.Stat(path)
	if err != nil || ok && fi.Size() == e.size {
		return e.facts
	}
	fd, err := os.Open(path)
	if err != nil {
		return e.facts
	}
	defer fd.Close()
	head, err := io.ReadAll(io.LimitReader(fd, rcMetaWindow))
	if err != nil {
		return e.facts
	}
	f := parseProjFacts(head)
	cache[sid] = factEnt{fi.Size(), f}
	return f
}

// ---- the merged list ---------------------------------------------------------------------------------

const (
	placeApp     = "app"
	placeDesktop = "desktop"
	placeWindow  = "window"
	placeEnded   = "ended"
)

// elseItem is one conversation outside tade (JSON shape of `tade elsewhere --json` and watch's "elsewhere").
type elseItem struct {
	Ref        string `json:"ref"`
	Kind       string `json:"kind"`
	Place      string `json:"place"`
	Host       string `json:"host"`
	Name       string `json:"name"`
	Title      string `json:"title,omitempty"`     // the conversation's own (AC-MOVED)
	AutoName   bool   `json:"auto_name,omitempty"` // Name is one Claude made up
	Cwd        string `json:"cwd"`
	Status     string `json:"status"`
	WaitingFor string `json:"waiting_for"`
	Working    bool   `json:"working"`
	Risk       string `json:"risk"`
	Project    *bool  `json:"project,omitempty"`
	ProjectID  string `json:"project_id"`
	ThreadID   string `json:"thread_id"`
	ProjectURL string `json:"project_url"`
	URL        string `json:"url"`
	SessionID  string `json:"session_id"`
	UpdatedAt  int64  `json:"updated_at"`
	CanView    bool   `json:"can_view"`
	CanFocus   bool   `json:"can_focus"`
	OldEntry   bool   `json:"old_entry"`
	CopyOf     string `json:"copy_of,omitempty"`
	Hidden     bool   `json:"hidden"`
	Why        string `json:"why,omitempty"`

	rawHost string
	pid     int
	// set by the provider that found it
	stop   func() error // ends the process, after checking that it is still this conversation
	noStop error        // why it may never be stopped
}

// projectsGroup: listed under "Claude projects · view only" (a project runs it, or that is not known).
func (it elseItem) projectsGroup() bool { return it.Project == nil || *it.Project }

const (
	whyProject = "A Claude project runs this one, so you can only read it here."
	whyUnknown = "tade can not tell yet whether a Claude project runs this one."
)

func riskOf(host, place string) string {
	switch {
	case place != placeWindow:
		return ""
	case isLocalHost(host):
		return placeWindow
	}
	return "ssh"
}

// buildElsewhere is the list made of the given Claude rows alone, as the feed's elsewhere makes it of everything.
func buildElsewhere(loose []looseRow, remote []remoteRow, hidden hiddenList) []elseItem {
	return arrangeElsewhere(claudeItems(loose, remote), hidden)
}

// arrangeElsewhere leaves out what is closed, marks what is hidden and sorts: ended ones last, then by state and age.
func arrangeElsewhere(out []elseItem, hidden hiddenList) []elseItem {
	out = dropClosed(out, hidden)
	hid := map[string]bool{}
	for _, h := range hidden {
		if h.SID != "" {
			hid[h.key()] = true
		}
	}
	for i := range out {
		out[i].Hidden = hid[out[i].hiddenEnt().key()]
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Place == placeEnded) != (b.Place == placeEnded) {
			return b.Place == placeEnded
		}
		ra, rb := rcRank(a.Status), rcRank(b.Status)
		switch {
		case ra != rb:
			return ra < rb
		case a.UpdatedAt != b.UpdatedAt:
			return a.UpdatedAt > b.UpdatedAt
		}
		return a.Ref < b.Ref
	})
	return out
}

// hiddenEnt is how a hidden row is remembered: host and session id, so that it stays hidden when the process
// restarts. Without an id: its ref.
func (it elseItem) hiddenEnt() hiddenEnt {
	sid := it.SessionID
	if sid == "" {
		sid = it.Ref
	}
	return hiddenEnt{Host: it.rawHost, SID: sid, Name: it.Ref}
}

func (lf *looseFeed) elsewhere(hidden hiddenList) []elseItem {
	out := []elseItem{}
	for _, p := range providers {
		out = append(out, p.find(lf)...)
	}
	return arrangeElsewhere(out, hidden)
}

// gatherElsewhere reads the given hosts ("" = all) once.
func gatherElsewhere(hostFlag string) []elseItem {
	hs := []string{""}
	if hostFlag != "" {
		if !isLocalHost(hostFlag) {
			hs = []string{savedHost(hostFlag)}
		}
	} else {
		hs = append(hs, loadHosts()...)
	}
	lf := &looseFeed{}
	now := time.Now()
	errs := make([]error, len(hs))
	done := make(chan int, len(hs))
	for i, h := range hs {
		go func(i int, h string) { errs[i] = lf.fetch(h, now); done <- i }(i, h)
	}
	for range hs {
		<-done
	}
	for i, err := range errs {
		if err != nil {
			fmt.Fprintf(os.Stderr, "tade: %s: %v\n", hostLabel(hs[i]), err)
		}
	}
	return lf.elsewhere(loadHidden())
}

var errNoSuchElse = errors.New("no such conversation (see `tade elsewhere`)")

// findElsewhere resolves a ref of `tade elsewhere`, `tade rc` or `tade loose`; only its host is asked.
func findElsewhere(target, hostFlag string) (elseItem, error) {
	if label, _, ok := strings.Cut(target, "/"); ok && hostFlag == "" {
		if label == "local" {
			hostFlag = "local"
		} else if h := savedHost(label); contains(loadHosts(), h) {
			hostFlag = h
		}
	}
	var match []elseItem
	for _, it := range gatherElsewhere(hostFlag) {
		if it.Ref == target {
			match = append(match, it)
		}
	}
	switch len(match) {
	case 0:
		return elseItem{}, errNoSuchElse
	case 1:
		return match[0], nil
	}
	return elseItem{}, fmt.Errorf("%q is ambiguous (%d matches); nothing changed", target, len(match))
}

func elseWhere(it elseItem) string {
	switch it.Place {
	case placeApp:
		return "Claude app"
	case placeDesktop:
		return "Claude desktop"
	case placeEnded:
		return "Ended"
	}
	return "Terminal window"
}

func cmdElsewhere(f flags) int {
	items := gatherElsewhere(f.get("host"))
	if f.on("json") {
		b, _ := json.Marshal(items)
		fmt.Println(string(b))
		return 0
	}
	var tbl [][]string
	hidden := 0
	for _, it := range items {
		if it.Hidden {
			hidden++
			continue
		}
		state := it.Status
		switch {
		case it.CopyOf != "":
			state = secondCopy
		case it.projectsGroup():
			state = "view only"
		}
		tbl = append(tbl, []string{it.Ref, it.Name, it.Kind, elseWhere(it), it.Host, state, stripControl(it.Cwd)})
	}
	if names := unsupportedKinds(); len(names) > 0 {
		defer fmt.Printf("Not supported yet: %s (see ROADMAP.md).\n", strings.Join(names, ", "))
	}
	if len(tbl) == 0 && hidden == 0 {
		fmt.Println("(nothing outside tade)")
		return 0
	}
	printTable(os.Stdout, "", []string{"REF", "NAME", "KIND", "WHERE", "HOST", "STATE", "DIR"}, tbl, []int{26, 40, 8, 16, 14, len(secondCopy), 50})
	if hidden > 0 {
		fmt.Printf("%d hidden (tade hide --list)\n", hidden)
	}
	return 0
}

// ---- stopping one of them ----------------------------------------------------------------------------

func elseStopQuestion(it elseItem) string {
	return stopQuestion(it.Kind, it.Name, stopHost(it.rawHost), false, nil, false)
}

// stoppable refuses what may never be stopped.
func stoppable(it elseItem) error {
	switch {
	case it.noStop != nil:
		return it.noStop
	case it.Place == placeEnded:
		return fmt.Errorf("%s has already ended", it.Ref)
	case it.stop == nil:
		return fmt.Errorf("tade can not close %s", it.Ref)
	}
	return nil
}

func stopElse(it elseItem) error {
	if err := stoppable(it); err != nil {
		return err
	}
	return it.stop()
}

// ---- tade continue ------------------------------------------------------------------------------------

type continueResult struct {
	Name    string `json:"name"`
	Ready   bool   `json:"ready"`
	Drafted bool   `json:"drafted"`
	Note    string `json:"note"`
	// AC-MOVED: the conversation that was moved, and the name of its new Claude app entry ("" = none was given)
	SessionID string `json:"session_id,omitempty"`
	Keep      string `json:"keep,omitempty"`
	paneID    string
}

// continueQuestion is asked before anything changes.
func continueQuestion(it elseItem) string { return providerFor(it.Kind).question(it) }

// draftText is what may be pasted: no control characters but line breaks.
func draftText(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return plainText(s)
}

// startedTmux is the tmux command of the server a continued agent runs on.
func startedTmux(host string, args ...string) (string, error) {
	if isLocalHost(host) {
		return tmux(args...)
	}
	q := []string{"tmux", "-u", "-L", remoteSocket}
	for _, a := range args {
		q = append(q, shellQuote(a))
	}
	return runOnErr(host, strings.Join(q, " "))
}

// screenReady waits until the screen of a started agent has something on it, stands still and asks nothing.
func screenReady(host, id string, def AgentDef) (ready, asks bool) {
	deadline := time.Now().Add(takeoverReady)
	last, same := "", 0
	for {
		text, _ := startedTmux(host, "capture-pane", "-p", "-J", "-t", id)
		if s := strings.TrimSpace(text); s != "" && s == last {
			same++
		} else {
			last, same = s, 0
		}
		if same >= 3 {
			asks = classify(text, def, false) == Waiting
			return !asks, asks
		}
		if !time.Now().Before(deadline) {
			return false, false
		}
		time.Sleep(takeoverPoll)
	}
}

// pasteDraft puts the text into the input line by bracketed paste: no Enter, and line breaks stay line breaks.
func pasteDraft(host, id, text string) error {
	buf := bufName()
	if _, err := startedTmux(host, "set-buffer", "-b", buf, "--", tmuxArg(text)); err != nil {
		return err
	}
	if _, err := startedTmux(host, "paste-buffer", "-p", "-r", "-d", "-b", buf, "-t", id); err != nil {
		_, _ = startedTmux(host, "delete-buffer", "-b", buf)
		return err
	}
	return nil
}

// continueItem moves the conversation here. The person has already said yes.
func continueItem(cfg Config, it elseItem, draft string) (continueResult, error) {
	if it.Why != "" {
		return continueResult{}, fmt.Errorf("%s Nothing changed", it.Why)
	}
	res, asks, err := providerFor(it.Kind).continueHere(cfg, it)
	if err != nil {
		return res, err
	}
	res.SessionID = it.SessionID
	if it.OldEntry {
		res.Keep, _ = phoneRecord(it.SessionID)
	}
	switch {
	case asks:
		res.Note = res.Name + " " + notReady + " yet (it asks you something first)"
	case !res.Ready:
		res.Note = res.Name + " " + notReady + " yet"
	}
	if draft = draftText(draft); draft != "" && res.Ready {
		if err := pasteDraft(it.rawHost, res.paneID, draft); err != nil {
			res.Note = "the text could not be put into the input line: " + err.Error()
		} else {
			res.Drafted = true
		}
	}
	return res, nil
}

func cmdContinue(cfg Config, f flags) int {
	if len(f.pos) != 1 {
		return die(fmt.Errorf("usage: tade continue <ref> [--draft TEXT] [--yes] [--json]"))
	}
	it, err := findElsewhere(f.pos[0], f.get("host"))
	if err != nil {
		return die(err)
	}
	if it.Why != "" {
		return die(fmt.Errorf("%s Nothing changed", it.Why))
	}
	if !f.on("yes") {
		if f.on("json") {
			b, _ := json.Marshal(map[string]any{"ref": it.Ref, "question": continueQuestion(it)})
			fmt.Println(string(b))
		} else {
			fmt.Println(continueQuestion(it))
			fmt.Printf("Nothing was changed. To do it: tade continue %s --yes\n", it.Ref)
		}
		return 2
	}
	res, err := continueItem(cfg, it, f.get("draft"))
	if err != nil {
		return die(err)
	}
	if f.on("json") {
		b, _ := json.Marshal(res)
		fmt.Println(string(b))
		return 0
	}
	if res.Note != "" {
		fmt.Println("note:", res.Note)
	}
	fmt.Println(res.Name)
	return 0
}
