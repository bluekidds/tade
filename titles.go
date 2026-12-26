package main

// AC-MOVED "Rows that can be recognised": the conversation's own title, the mark of a name Claude made up, and the
// agent name of a moved conversation.

import (
	"io"
	"os"
	"strings"
	"time"
	"unicode"
)

// localHostname is this Mac's name (replaced in tests).
var localHostname = os.Hostname

var (
	slugSepRe      = lazyRe(`[^a-z0-9]+`)
	machineWordsRe = lazyRe(`^[a-z]+-[a-z]+$`)
	machineShapeRe = lazyRe(`^[a-z0-9-]+-[a-z]+-[a-z]+$`)
)

// computerSlug is the computer's name as `claude remote-control` puts it into a conversation's name.
func computerSlug(hostname string) string {
	h, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(hostname)), ".")
	return strings.Trim(slugSepRe().ReplaceAllString(h, "-"), "-")
}

// autoName: name is exactly "<computer>-<word>-<word>". A name in doubt is not one.
func autoName(name, hostname string) bool {
	p := computerSlug(hostname)
	rest, ok := strings.CutPrefix(name, p+"-")
	return p != "" && ok && machineWordsRe().MatchString(rest)
}

// ---- titles, this Mac -------------------------------------------------------------------------------

// titleRecheck is read again before the old end of a grown transcript, for a title line that was still being written.
const titleRecheck = 8 << 10

type titleEnt struct {
	size  int64
	mtime time.Time
	h     headInfo
}

// localTitle is the title of this Mac's conversation sid as Past conversations finds it. A transcript that has not
// changed is not opened again, and of one that grew only the new end is read for a new title.
func localTitle(old titleEnt, sid string) (titleEnt, string) {
	path := ""
	if sessIDRe().MatchString(sid) {
		path = transcriptPath(sid)
	}
	if path == "" {
		return titleEnt{}, ""
	}
	fi, err := os.Stat(path)
	if err != nil {
		return titleEnt{}, ""
	}
	e := old
	if fi.Size() != old.size || !fi.ModTime().Equal(old.mtime) {
		from := old.size - titleRecheck
		if fi.Size() < old.size || from < 0 {
			from = 0
		}
		if fi.Size() < old.size {
			e = titleEnt{}
		}
		if e.h.prompt == "" && e.size < histScanHead {
			h := scanHead(readHead(path))
			e.h.prompt = h.prompt
		}
		f, err := os.Open(path)
		if err != nil {
			return old, ""
		}
		defer f.Close()
		if _, err := f.Seek(from, io.SeekStart); err != nil {
			return old, ""
		}
		custom, summary := scanTitleLines(f)
		if custom != "" {
			e.h.custom = custom
		}
		if summary != "" {
			e.h.summary = summary
		}
		e.size, e.mtime = fi.Size(), fi.ModTime()
	}
	_, title := e.h.finish()
	return e, title
}

// ---- titles, a host ---------------------------------------------------------------------------------

const (
	rcHostMark  = "rchost|"
	rcTitleMark = "rctitle|"
)

// remoteHostScript prints the computer's name with builtins; `hostname` runs only for a shell that knows none.
const remoteHostScript = `h=${HOSTNAME:-$HOST}; [ -n "$h" ] || read -r h 2>/dev/null </proc/sys/kernel/hostname; [ -n "$h" ] || h=$(hostname 2>/dev/null); echo "` + rcHostMark + `$h"; `

func parseRemoteHostname(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), rcHostMark); ok {
			return stripControl(s)
		}
	}
	return ""
}

// parseRemoteTitles reads the "rctitle|<session id>|<c, s or p>|<value>" lines of the feed script (printed by
// rcStateAwk) and applies the same clean-up as Past conversations.
func parseRemoteTitles(out string) map[string]string {
	heads := map[string]headInfo{}
	for _, l := range strings.Split(out, "\n") {
		s, ok := strings.CutPrefix(strings.TrimSpace(l), rcTitleMark)
		if !ok {
			continue
		}
		p := strings.SplitN(s, "|", 3)
		if len(p) != 3 || !sessIDRe().MatchString(p[0]) {
			continue
		}
		h := heads[p[0]]
		switch p[1] {
		case "c":
			h.custom = cleanText(jsonFragment(p[2]))
		case "s":
			h.summary = cleanText(jsonFragment(p[2]))
		case "p":
			if h.prompt == "" {
				h.prompt = promptFromUserLine(p[2])
			}
		}
		heads[p[0]] = h
	}
	titles := map[string]string{}
	for sid, h := range heads {
		if _, t := h.finish(); t != "" {
			titles[sid] = t
		}
	}
	return titles
}

// ---- rows -------------------------------------------------------------------------------------------

// describe gives the rows of one host their title and marks the made-up names. A project's session keeps the name
// it has. lf.mu is not held: only the fetch of this Mac reads files here.
func (lf *looseFeed) describe(host string, sc scan, remote []remoteRow, loose []looseRow) {
	computer, title := sc.computer, func(sid string) string { return sc.titles[sid] }
	if isLocalHost(host) {
		computer, _ = localHostname()
		lf.headsMu.Lock()
		defer lf.headsMu.Unlock()
		heads := map[string]titleEnt{}
		title = func(sid string) string {
			e, t := localTitle(lf.heads[sid], sid)
			heads[sid] = e
			return t
		}
		defer func() { lf.heads = heads }()
	}
	mine := func(name string, project *bool) bool {
		return (project == nil || !*project) && autoName(name, computer)
	}
	for i := range remote {
		r := &remote[i]
		r.title, r.autoName = title(r.SessionID), mine(r.Name, r.Project)
	}
	for i := range loose {
		l := &loose[i]
		l.title, l.autoName = title(l.SessionID), mine(l.Name, l.Project)
	}
}

// ---- the agent's name after a move ------------------------------------------------------------------

const movedBaseMax = 40

// movedBase is the agent name of a conversation with a made-up name: its title when that leaves a usable name (at
// least 3 letters or digits, at most 40 characters, cut at a word), else the folder's name. A title with a letter
// outside ASCII also gives the folder's name: cleaning would leave a rest that means nothing.
func movedBase(title, cwd string) string {
	if strings.IndexFunc(title, func(r rune) bool { return r > unicode.MaxASCII && unicode.IsLetter(r) }) >= 0 {
		return cleanName(rcFolder(cwd))
	}
	name := ""
	for _, w := range strings.Split(cleanName(title), "-") {
		next := w
		if name != "" {
			next = name + "-" + w
		}
		if len(next) > movedBaseMax {
			if name == "" {
				name = next[:movedBaseMax]
			}
			break
		}
		name = next
	}
	name = strings.Trim(name, "-.")
	n := 0
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	if n >= 3 {
		return name
	}
	return cleanName(rcFolder(cwd))
}

// protectBase is movedBase for a conversation that `tade protect` moves, "" when its name is not a made-up one. The
// host is read once more only for a name that has the shape of one.
func protectBase(host string, sf sessFile) string {
	if !machineShape(sf.Name) {
		return ""
	}
	lf := &looseFeed{}
	if lf.fetch(host, time.Now()) != nil {
		return ""
	}
	for _, r := range lf.snapshot() {
		if r.SessionID == sf.SessionID && r.autoName {
			return movedBase(r.title, sf.Cwd)
		}
	}
	return ""
}

func machineShape(name string) bool { return machineShapeRe().MatchString(name) }
