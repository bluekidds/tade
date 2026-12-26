package main

// AC-RCTERM "State words": `busy` in a session file can stay for hours after the turn has ended, so for listed rows
// the end of the transcript decides. Each relevant line becomes one letter, in line order:
//
//	h  input from the person          p  another prompt, or an assistant line that does not end the turn
//	e  assistant line ending the turn  a  wrap_up with a question      c  wrap_up without one
//
// and, before the letter of its line or alone, j: a message from a Claude project (AC-ONEROW). A long conversation can
// hold those only at its start, so its first rcHeadWindow bytes are read for j as well.
//
// This Mac makes the letters here; a host makes the same ones in remoteStateScript (the text never leaves it).
// reduceState reads both.

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
)

const (
	rcStateMark = "rcstate|"
	yourAnswer  = "your answer"
)

const rcHeadWindow = 256 << 10

// fromProject: a text of this content starts like a message of a Claude project.
func fromProject(content json.RawMessage) bool {
	return slices.ContainsFunc(contentBlocks(content), func(b vblock) bool {
		t := strings.TrimLeft(b.Text, " \t\r\n")
		return b.Type == "text" && (strings.HasPrefix(t, "<wake") || strings.HasPrefix(t, "<coordinator-relay") || strings.HasPrefix(t, `<relay from="coordinator"`))
	})
}

// lineMark is the letter of one transcript line (0 = none); project says that the line is a message of a Claude
// project.
func lineMark(line []byte) (mark byte, project bool) {
	line = bytes.Trim(line, " \t\r")
	if len(line) < 2 || line[0] != '{' || line[len(line)-1] != '}' || otherAttachment(line) {
		return 0, false
	}
	type origin struct {
		Kind string `json:"kind"`
	}
	var j struct {
		vline
		ProjectsSession bool   `json:"projectsSession"`
		Origin          origin `json:"origin"`
		Attachment      struct {
			Type   string          `json:"type"`
			Origin origin          `json:"origin"`
			Prompt json.RawMessage `json:"prompt"`
		} `json:"attachment"`
		Message struct {
			StopReason string          `json:"stop_reason"`
			Content    json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &j) != nil || j.IsSidechain {
		return 0, false
	}
	who := func(kind string) byte {
		if kind == "human" {
			return 'h'
		}
		return 'p'
	}
	var blocks []struct {
		Type  string          `json:"type"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	var text string
	hasText := json.Unmarshal(j.Message.Content, &text) == nil && len(j.Message.Content) > 0 && j.Message.Content[0] == '"'
	if !hasText {
		_ = json.Unmarshal(j.Message.Content, &blocks)
	}
	switch j.Type {
	case "attachment":
		if j.Attachment.Type == "queued_command" {
			return who(j.Attachment.Origin.Kind), fromProject(j.Attachment.Prompt)
		}
	case "user":
		if j.IsCompactSummary || j.IsTranscriptExtra {
			return 0, false
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				return 0, false
			}
			hasText = hasText || b.Type == "text"
		}
		project = j.ProjectsSession || fromProject(j.Message.Content)
		if j.Origin.Kind != "" {
			return who(j.Origin.Kind), project
		}
		if hasText && !j.IsMeta { // older versions write no origin
			return 'h', project
		}
		return 0, project
	case "assistant":
		wrap := byte(0)
		for _, b := range blocks {
			if b.Type == "tool_use" && strings.HasSuffix(b.Name, "wrap_up") {
				var in struct {
					Ask string `json:"ask"`
				}
				wrap = 'c'
				if json.Unmarshal(b.Input, &in) == nil && strings.TrimSpace(in.Ask) != "" {
					wrap = 'a'
				}
			}
		}
		switch {
		case wrap != 0:
			return wrap, false
		case j.Message.StopReason == "end_turn":
			return 'e', false
		}
		return 'p', false
	}
	return 0, false
}

// transcriptMarks reads the last followWindow bytes of this Mac's transcript of sid ("" = none or unreadable).
func transcriptMarks(sid string) string {
	if !sessIDRe().MatchString(sid) {
		return ""
	}
	path := transcriptPath(sid)
	if path == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	from := max(info.Size()-followWindow-1, 0)
	// line by line: the sidebar reads this for every listed session and must not hold the whole window
	var out []byte
	ls := &lineSplitter{emit: func(line []byte) {
		m, project := lineMark(line)
		if project {
			out = append(out, 'j')
		}
		if m != 0 {
			out = append(out, m)
		}
	}}
	ls.reset(from > 0) // the first line is cut
	if _, err := io.Copy(ls, io.NewSectionReader(f, from, followWindow+1)); err != nil {
		return ""
	}
	_, _ = ls.Write([]byte("\n")) // the last line may still lack its newline
	if from > 0 && !bytes.ContainsRune(out, 'j') {
		project := false
		head := &lineSplitter{emit: func(line []byte) {
			_, p := lineMark(line)
			project = project || p
		}} // a line cut by the window never gets its newline, so it is not read
		if _, err := io.Copy(head, io.NewSectionReader(f, 0, rcHeadWindow)); err != nil {
			return ""
		}
		if project {
			out = append([]byte{'j'}, out...)
		}
	}
	return string(out)
}

// reduceState: has the turn ended, and is a wrap_up question still unanswered.
func reduceState(marks string) (ended, open bool) {
	for _, m := range marks {
		switch m {
		case 'h':
			ended, open = false, false
		case 'p':
			ended = false
		case 'e':
			ended = true
		case 'a':
			ended, open = false, true
		case 'c':
			ended, open = false, false
		}
	}
	return ended, open
}

// applyState corrects the state words of rows from their marks (by session id). "waiting" from the file stays.
// Rows whose transcript was read also get `project`; without marks it stays unset (unknown).
func applyState(rows []remoteRow, marks map[string]string) {
	for i := range rows {
		r := &rows[i]
		if m := marks[r.SessionID]; m != "" && m != "-" {
			project := strings.Contains(m, "j")
			r.Project = &project
		}
		if r.Status != "busy" && r.Status != "idle" && r.Status != "shell" {
			continue
		}
		switch ended, open := reduceState(marks[r.SessionID]); {
		case ended && open:
			r.Status, r.WaitingFor = "waiting", yourAnswer
		case ended && r.Status == "busy":
			r.Status = "shell"
		}
	}
}

// parseRemoteMarks reads the "rcstate|<session id>|<letters>" lines of the feed script.
func parseRemoteMarks(out string) map[string]string {
	marks := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(l), rcStateMark); ok {
			if sid, m, ok := strings.Cut(s, "|"); ok && sessIDRe().MatchString(sid) {
				marks[sid] = m
			}
		}
	}
	return marks
}

// remoteStateScript follows remoteLooseScript (which sets $d and $recent): for every session started from Claude
// and every one outside tmux it prints the letters of the end of its transcript, with j from its start when the end
// has none ("-" = no transcript), and for a project's one the rcmeta lines. Runs in a subshell, under sh or zsh.
// 1048577 = followWindow + 1.
const remoteStateScript = `( pd="${TADE_CLAUDE_PROJECTS:-$HOME/.claude/projects}"; a='` + rcStateAwk + `'; b='` + rcMetaAwk + `'; ` +
	`for f in "$d"/*.json; do [ -f "$f" ] || continue; p=${f##*/}; p=${p%.json}; case "$p" in ''|*[!0-9]*) continue;; esac; ` +
	`kill -0 "$p" 2>/dev/null || case "$recent" in *"$f"*) ;; *) continue;; esac; j=$(tr -d '\n' < "$f"); ` +
	`case "$j" in *'"sdk-cli"'*|*'"claude-desktop"'*) ;; *) case "$j" in *'"tmux":""'*) ;; *'"tmux":'*) continue;; esac;; esac; ` +
	`sid=$(printf '%s\n' "$j" | LC_ALL=C sed -n 's/.*"sessionId" *: *"\([0-9a-fA-F-]*\)".*/\1/p'); [ ${#sid} -eq 36 ] || continue; ` +
	`tf=; for x in "$pd"/*/"$sid".jsonl; do [ -f "$x" ] && { [ -z "$tf" ] || [ "$x" -nt "$tf" ]; } && tf=$x; done; ` +
	`[ -n "$tf" ] || { echo "` + rcStateMark + `$sid|-"; continue; }; [ -r "$tf" ] || continue; ` +
	`n=$(($(wc -c < "$tf"))); cut=0; [ "$n" -gt 1048577 ] && cut=1; ` +
	`m=$(tail -c 1048577 "$tf" | LC_ALL=C awk -v cut="$cut" -v head="` + rcStateMark + `$sid|" -v th="` + rcTitleMark + `$sid|" -v tf="$tf" "$a"); l=${m##*|}; ` +
	`if [ "$cut" = 1 ]; then case "$l" in *j*) ;; *) case "$(head -c 262144 "$tf" | LC_ALL=C awk -v cut=0 -v head= "$a")" in *j*) m="${m%|*}|j$l";; esac;; esac; fi; ` +
	`[ -z "$m" ] || printf '%s\n' "$m"; case "${m##*|}" in *j*) head -c 524288 "$tf" | LC_ALL=C awk -v head="` + rcMetaMark + `$sid|" "$b";; esac; done ); true`

// rcStateAwk is lineMark for awk (macOS awk, gawk, mawk). The line is split at quotes, giving text outside strings
// and string contents in turn; a quote behind an odd number of backslashes is part of the string, so conversation text
// can never look like a key. The nesting is followed from the outside text. Regexes and gsub over a whole line are
// avoided (plain index first): macOS awk takes some 70 ms per pass over 1 MiB. No single quotes in here.
const rcStateAwk = `function jstr(s, k,    a, i, c) {
  a = index(s, k); if (!a) return ""
  s = substr(s, a + length(k), 600)
  for (i = 1; i <= length(s); i++) { c = substr(s, i, 1); if (c == "\\") i++; else if (c == "\"") return substr(s, 1, i - 1) }
  return s
}
function machine(s,    i, n, t) {
  n = split("command-,local-command,wake ,relay,coordinator-relay,system-reminder,task-notification,agent-message", t, ",")
  for (i = 1; i <= n; i++) if (index(s, "\"content\":\"<" t[i]) || index(s, "\"text\":\"<" t[i]) || index(s, "\"content\":\"\\u003c" t[i]) || index(s, "\"text\":\"\\u003c" t[i])) return 1
  return index(s, "\"content\":\"Caveat:") || index(s, "\"text\":\"Caveat:")
}
function titled(s,    v) {
  if (index(s, "\"type\":\"user\"") || index(s, "\"type\":\"assistant\"")) return
  if (index(s, "\"type\":\"custom-title\"")) { v = jstr(s, "\"customTitle\":\""); if (v != "") ctitle = v }
  if (index(s, "\"type\":\"summary\"")) { v = jstr(s, "\"summary\":\""); if (v != "") stitle = v }
}
function asked(s) {
  if (prompt == "" && index(s, "\"type\":\"user\"") && !index(s, "\"isMeta\":true") && !index(s, "tool_result") && !machine(s)) prompt = substr(s, 1, 3000)
}
BEGIN {
  if (th != "" && cut == 1) { n = 0; while (n < 262144 && (getline l < tf) > 0) { n += length(l) + 1; titled(l); asked(l) }; close(tf) }
}
th != "" && !(cut == 1 && NR == 1) { titled($0); if (cut == 0) asked($0) }
cut == 1 && NR == 1 { next }
index($0, "\"type\":\"attachment\"") && !index($0, "\"queued_command\"") && !index($0, "\"type\":\"user\"") && !index($0, "\"type\":\"assistant\"") { next }
!/^[ \t]*[{]/ { next }
substr($0, length($0)) != "}" && !/[}][ \t\r]*$/ { next }
!index($0, "\"type\":\"user\"") && !index($0, "\"type\":\"assistant\"") && !index($0, "\"type\":\"attachment\"") && !/"type"[ \t]*:[ \t]*"(user|assistant|attachment)"/ { next }
{
  n = split($0, a, "\"")
  d = 0; pj = 0; key = ""; ty = ""; kind = ""; at = ""; akind = ""; sr = ""; txt = 0; res = 0; wrap = ""; side = 0; meta = 0; extra = 0; bad = 0; ps = 0
  for (i = 1; i <= n; i++) {
    o = a[i]; gsub(/[^][{}]/, "", o)
    for (k = 1; k <= length(o); k++) {
      c = substr(o, k, 1)
      if (c == "{" || c == "[") {
        d++; nm[d] = key; key = ""
        if (d == 4) { bt = ""; bn = ""; ask = 0 }
      } else {
        if (d == 4 && nm[2] == "message" && nm[3] == "content" && bt == "tool_use" && bn ~ /wrap_up$/) wrap = ask ? "a" : "c"
        d--
      }
    }
    if (i == n) break
    v = a[++i]; p = v; q = 0
    while (i < n && substr(p, length(p)) == "\\") {
      len = length(p); b = 1
      while (b < len && substr(p, len - b, 1) == "\\") b++
      if (b % 2 == 0) break
      q = 1; p = a[++i]
    }
    if (i == n) { bad = 1; break }
    if (a[i+1] ~ /^[ \t]*:/) {
      key = v
      if (d == 1 && a[i+1] ~ /^[ \t]*:[ \t]*true/) {
        if (v == "isSidechain") side = 1
        if (v == "isMeta") meta = 1
        if (v == "projectsSession") ps = 1
        if (v == "isCompactSummary" || v == "isVisibleInTranscriptOnly") extra = 1
      }
      continue
    }
    if ((d == 2 && nm[2] == "message" && key == "content") || (d == 2 && nm[2] == "attachment" && key == "prompt") || (d == 4 && key == "text" && ((nm[2] == "message" && nm[3] == "content") || (nm[2] == "attachment" && nm[3] == "prompt")))) {
      if (substr(v, 1, 80) ~ /^( |\\[ntr])*(<|\\u003[cC])(wake|coordinator-relay|relay from=)/) pj = 1
    }
    if (d == 1 && key == "type") ty = v
    else if (d == 2 && nm[2] == "origin" && key == "kind") kind = v
    else if (d == 2 && nm[2] == "attachment" && key == "type") at = v
    else if (d == 3 && nm[2] == "attachment" && nm[3] == "origin" && key == "kind") akind = v
    else if (d == 2 && nm[2] == "message" && key == "stop_reason") sr = v
    else if (d == 2 && nm[2] == "message" && key == "content") txt = 1
    else if (d == 4 && nm[2] == "message" && nm[3] == "content" && key == "type") {
      bt = v
      if (v == "text") txt = 1
      if (v == "tool_result") res = 1
    } else if (d == 4 && nm[2] == "message" && nm[3] == "content" && key == "name") bn = v
    else if (d == 5 && nm[5] == "input" && key == "ask") {
      t = v; gsub(/\\[ntr]/, " ", t)
      if (q || t ~ /[^ ]/) ask = 1
    }
    key = ""
  }
  if (bad || side) next
  if (ty == "attachment") {
    if (at == "queued_command") out = out (pj ? "j" : "") (akind == "human" ? "h" : "p")
  } else if (ty == "user") {
    if (extra || res) next
    if (pj || ps) out = out "j"
    if (kind != "") out = out (kind == "human" ? "h" : "p")
    else if (txt && !meta) out = out "h"
  } else if (ty == "assistant") out = out (wrap != "" ? wrap : (sr == "end_turn" ? "e" : "p"))
}
END {
  if (th != "") { if (ctitle != "") print th "c|" ctitle; if (stitle != "") print th "s|" stitle; if (prompt != "") print th "p|" prompt }
  if (out != "" || th != "") print head out
}`
