package main

// AC-ELSEWHERE: what tade needs to know about each AI for conversations outside tade. The merged list, `tade
// elsewhere`, `tade continue`, stop, hide and restore know only this interface.
//
// To add an AI (see ROADMAP.md for each one's own commands): write a type with the four jobs below, as
// claudeProvider does, and put it in `providers` in the place of its unsupported entry. The other files stay as
// they are. A provider that reads files or processes does so in the feed (looseFeed.fetch), which runs off the
// screen's loop; find only picks up what was read.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

type provider interface {
	// kind is the agent kind, as in the config: "claude".
	kind() string
	// find lists the conversations outside tade, one item each. It is called often and must not be slow.
	// Each item carries its Kind, how to stop it (stop, or noStop), and Why when it can not be continued.
	// Project must point to false for one that can be continued: unset means "view only".
	find(lf *looseFeed) []elseItem
	// question says what continuing will do. It is asked before anything changes.
	question(it elseItem) string
	// continueHere ends the other copy and starts it as a tade agent; the person has said yes. asks: the new
	// agent asks something first. res.Name and res.paneID name the agent, res.Ready says it takes input.
	continueHere(cfg Config, it elseItem) (res continueResult, asks bool, err error)
	// resume turns argv, the command of a new agent, into the one that brings back a saved agent's
	// conversation after `tade restore`, and gives its session id if known. errNoResume: start it fresh.
	resume(cfg Config, a savedAgent, argv []string) (run []string, sid string, err error)
}

// providers, in the order they are listed.
var providers = []provider{
	claudeProvider{},
	unsupported("codex"),
	unsupported("grok"),
	unsupported("agy"),
	unsupported("muse"),
}

func findProvider(kind string) (provider, bool) {
	i := slices.IndexFunc(providers, func(p provider) bool { return p.kind() == kind })
	if i < 0 {
		return nil, false
	}
	return providers[i], true
}

// providerFor is findProvider for a caller that needs an answer: an unknown kind is not supported.
func providerFor(kind string) provider {
	if p, ok := findProvider(kind); ok {
		return p
	}
	return unsupported(kind)
}

// ---- not supported yet ------------------------------------------------------------------------------

var errNoResume = errors.New("tade can not resume this kind yet")

// unsupported is an AI that tade starts and watches, but can not find or continue outside itself yet.
type unsupported string

func unsupportedKinds() []string {
	var out []string
	for _, p := range providers {
		if u, ok := p.(unsupported); ok {
			out = append(out, string(u))
		}
	}
	return out
}

func (u unsupported) why() string {
	return "tade can not continue " + string(u) + " conversations yet (see ROADMAP.md)."
}

func (u unsupported) kind() string               { return string(u) }
func (u unsupported) find(*looseFeed) []elseItem { return nil }
func (u unsupported) question(elseItem) string   { return u.why() }

func (u unsupported) continueHere(Config, elseItem) (continueResult, bool, error) {
	return continueResult{}, false, fmt.Errorf("%s Nothing changed", u.why())
}

func (u unsupported) resume(Config, savedAgent, []string) ([]string, string, error) {
	return nil, "", errNoResume
}

// ---- Claude -----------------------------------------------------------------------------------------

// A session a Claude project runs, or one for which that is not known, is never continued or stopped.
type claudeProvider struct{}

func (claudeProvider) kind() string { return "claude" }

func (claudeProvider) find(lf *looseFeed) []elseItem {
	return claudeItems(lf.snapshot(), lf.remoteSnapshot())
}

// claudeItems merges the rows of `tade rc` and `tade loose`: one conversation, one row.
func claudeItems(loose []looseRow, remote []remoteRow) []elseItem {
	out := []elseItem{}
	seen := map[string]bool{} // host + session id
	for _, r := range remote {
		place := placeApp
		if r.Entrypoint == "claude-desktop" {
			place = placeDesktop
		}
		it := elseItem{Ref: r.Ref, Kind: "claude", Place: place, Host: r.Host, Name: r.Name, Title: r.title, AutoName: r.autoName, Cwd: r.Cwd, Status: r.Status,
			WaitingFor: r.WaitingFor, Working: r.Status == "busy", Project: r.Project, URL: r.URL, SessionID: r.SessionID,
			UpdatedAt: r.UpdatedAt, CanView: r.canView, OldEntry: true, CopyOf: r.CopyOf, rawHost: r.rawHost, pid: r.Pid}
		if r.Project != nil && *r.Project {
			it.ProjectID, it.ThreadID, it.ProjectURL = r.projectID, r.thread, projectURL(r.projectID, r.thread)
		}
		it.Why = claudeWhy(r.Project, r.CopyOf)
		seen[r.rawHost+"\x00"+r.SessionID] = true
		out = append(out, it)
	}
	for _, l := range loose {
		if l.Self || seen[l.rawHost+"\x00"+l.SessionID] {
			continue
		}
		seen[l.rawHost+"\x00"+l.SessionID] = true
		place := placeWindow
		switch {
		case !l.Alive:
			place = placeEnded
		case l.Entrypoint == "claude-desktop":
			place = placeDesktop
		}
		it := elseItem{Ref: l.Ref, Kind: "claude", Place: place, Host: l.Host, Name: l.Name, Title: l.title, AutoName: l.autoName, Cwd: l.Cwd, Status: l.Status,
			WaitingFor: l.waitingFor, Project: l.Project, SessionID: l.SessionID, UpdatedAt: l.UpdatedAt, CanView: l.canView,
			Risk: riskOf(l.rawHost, place), rawHost: l.rawHost, pid: l.Pid,
			CanFocus: place == placeWindow && isLocalHost(l.rawHost) && focusGOOS == "darwin",
			OldEntry: place == placeDesktop && l.bridge != ""}
		if l.bridge != "" {
			it.URL = rcURLBase + l.bridge
		}
		if !l.Alive {
			it.Status, it.WaitingFor = "", ""
		}
		it.Working = it.Status == "busy"
		if l.Project != nil && *l.Project {
			it.ProjectID, it.ThreadID, it.ProjectURL = l.projectID, l.thread, projectURL(l.projectID, l.thread)
		}
		it.Why = claudeWhy(l.Project, "")
		out = append(out, it)
	}
	for i := range out {
		it := out[i]
		switch {
		case it.Project == nil:
			out[i].noStop = fmt.Errorf("%s Nothing changed", whyUnknown)
		case *it.Project:
			out[i].noStop = errors.New("a Claude project runs this one; nothing changed")
		default:
			out[i].stop = func() error { return stopClaude(it) }
		}
	}
	return out
}

func claudeWhy(project *bool, copyOf string) string {
	switch {
	case copyOf != "":
		return "Claude started this conversation a second time; continue in " + copyOf + "."
	case project == nil:
		return whyUnknown
	case *project:
		return whyProject
	}
	return ""
}

// stopClaude checks that the process still holds the listed conversation, then sends SIGTERM and waits.
// Never SIGKILL.
func stopClaude(it elseItem) error {
	e, err := readSessionOn(it.rawHost, it.pid)
	if err != nil {
		return err
	}
	if e.sf.SessionID != it.SessionID {
		return otherConversation(e.sf, it.SessionID)
	}
	if isLocalHost(it.rawHost) && localAncestors()[it.pid] {
		return fmt.Errorf("cannot close the session that runs this command")
	}
	alive, _, err := verifyOriginal(it.rawHost, e.sf)
	if err != nil {
		return err
	}
	if !alive {
		return fmt.Errorf("%s has already ended", it.Ref)
	}
	if err := termOn(it.rawHost, it.pid); err != nil {
		return fmt.Errorf("could not stop pid %d: %v", it.pid, err)
	}
	if err := waitGone(it.rawHost, it.pid); err != nil {
		return fmt.Errorf("%s is still running (pid %d) or can not be checked; tade does not force it", it.Ref, it.pid)
	}
	return nil
}

func (claudeProvider) question(it elseItem) string {
	q := "Continue this conversation in Tade? All history comes along."
	switch {
	case it.OldEntry:
		q += " The Claude app gets a new entry; archive the old one there."
	case it.Place == placeDesktop:
		q += " The copy in Claude desktop stops."
	case it.Place == placeWindow:
		q += " The copy in the other window stops."
	}
	if it.Working {
		q += " Its current work is interrupted."
	}
	return q
}

// continueHere is `tade protect` for a terminal window or an ended session, else `tade takeover`.
func (claudeProvider) continueHere(cfg Config, it elseItem) (res continueResult, asks bool, err error) {
	def := cfg.Agents["claude"]
	if it.Place == placeWindow || it.Place == placeEnded {
		r, err := runProtect(cfg, it.Ref, it.rawHost, true, io.Discard)
		if err != nil {
			return res, false, err
		}
		res.Name, res.paneID = r.Name, r.PaneID
		status, ready := "", true
		if it.CanView { // a session without messages starts empty, under a new id
			status, ready = waitReady(it.rawHost, it.SessionID)
		}
		if ready && status != "waiting" {
			res.Ready, asks = screenReady(it.rawHost, r.PaneID, def)
		} else {
			asks = status == "waiting"
		}
		return res, asks, nil
	}
	var buf bytes.Buffer
	r, err := runTakeover(cfg, it.Ref, it.rawHost, true, &buf)
	if err != nil {
		return res, false, err
	}
	res.Name, res.paneID = r.Name, r.PaneID
	if s := buf.String(); strings.Contains(s, notReady) {
		asks = strings.Contains(s, "asks you something")
	} else {
		res.Ready, asks = screenReady(it.rawHost, r.PaneID, def)
	}
	return res, asks, nil
}

func (claudeProvider) resume(cfg Config, a savedAgent, argv []string) ([]string, string, error) {
	if a.Phone {
		argv = phoneArgv(argv, len(cfg.Agents[a.Agent].Cmd), phoneName(a.SessionID, a.Name))
	}
	// a configured command that already picks a conversation is left as it was
	_, free := withSessionID(argv)
	if free == "" || !sessIDRe().MatchString(a.SessionID) {
		return append(argv, "--continue"), "", nil
	}
	has, err := hasTranscriptOn("", a.SessionID)
	if err != nil {
		return nil, "", err
	}
	if has {
		return append(argv, "--resume", a.SessionID), a.SessionID, nil
	}
	// nothing was said yet: nothing to resume, and --continue could pick another one
	return append(argv, "--session-id", a.SessionID), a.SessionID, nil
}
