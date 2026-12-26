package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// AC-ELSEWHERE: the Mac app, checked in its source (it is compiled by CI).
func TestElsewhereMacSource(t *testing.T) {
	names, err := filepath.Glob("mac/Sources/Tade/*.swift")
	if err != nil || len(names) == 0 {
		t.Fatal("no Swift sources")
	}
	src, all := map[string]string{}, ""
	for _, f := range names {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src[filepath.Base(f)] = string(b)
		all += string(b)
	}
	has := func(file string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(src[file], w) {
				t.Errorf("%s lacks %q", file, w)
			}
		}
	}

	// the three old sections, their rows and the window of "Move to Tade" are gone
	for _, gone := range []string{"Not protected", "In Claude desktop", "From Claude", "Move to Tade",
		"LooseSession", "RemoteSession", "LooseRow", "RemoteRow", "RemoteChatView", "TakeoverAction"} {
		if strings.Contains(all, gone) {
			t.Errorf("Swift sources still have %q", gone)
		}
	}
	if _, ok := src["RemoteChat.swift"]; ok {
		t.Error("RemoteChat.swift is back")
	}

	// one list, decoded tolerantly
	has("Engine.swift", `elsewhere = try? c.decodeIfPresent([ElsewhereSession].self, forKey: .elsewhere)`,
		`(s.elsewhere ?? [])`)
	has("Elsewhere.swift", `projectURL = "project_url"`, `sessionID = "session_id"`, `waitingFor = "waiting_for"`,
		`canView = "can_view"`, `canFocus = "can_focus"`, `oldEntry = "old_entry"`, `copyOf = "copy_of"`,
		`var inProjects: Bool { project != false }`)

	// the sidebar: the groups in order, three of them closed at first
	orInOrder(t, "SidebarRow.build", src["Sidebar.swift"], `title: "Needs you"`, `title: "Pinned"`, `title: "Agents"`,
		`group("hdr:elsewhere", "Elsewhere"`, `group("hdr:projects", "Claude projects · view only"`,
		`"Connections (\(connections.count))"`, `"Hidden (\(hiddenCount))"`)
	has("Sidebar.swift", `if id == "hdr:projects" || id == "hdr:links" || id == "hdr:hidden" { return false }`,
		`tally.needs = list.filter { $0.waiting }.count`, `a.isServer && filter == .all`,
		`Button("Open in Terminal")`)
	has("Elsewhere.swift", `"stops if SSH drops"`, `"stops if the window closes"`, `"Claude app"`,
		`"Claude desktop"`, `"Terminal window"`)

	// the follow terminal never takes the keyboard and shows no caret and no ring
	term, views := src["Terminal.swift"], src["ElsewhereViews.swift"]
	orInOrder(t, "updateFocus", term, "private func updateFocus()", "if f && passive {", "giveUpKeyboard()")
	orInOrder(t, "passive viewer", term, "if passive {", "t.caretColor = NSColor.clear", `t.feed(text: "\u{1b}[?25l")`)
	has("Terminal.swift", "if !passive && engine.focusPending", "if !passive && c.lastToken != engine.focusToken",
		"w.makeFirstResponder(nil)")
	has("ElsewhereViews.swift", "passive: true", `session.followArgs`)
	if strings.Contains(views, "strokeBorder(") || strings.Contains(views, "takesKeyboard") {
		t.Error("the conversation has a focus ring or takes the keyboard")
	}

	// other AIs are not listed, so there is nothing for them
	for _, gone := range []string{"QuietPanel", "session.pick", "forKey: .pick)", "aiName", "isClaude", "own list", "latest conversation"} {
		if strings.Contains(all, gone) {
			t.Errorf("Swift sources still have %q", gone)
		}
	}

	// no modal window for continuing
	for _, f := range []string{"Elsewhere.swift", "ElsewhereViews.swift", "DraftField.swift"} {
		for _, w := range []string{"NSAlert", ".sheet(", ".alert(", "confirmationDialog", "runModal", "NSPanel"} {
			if strings.Contains(src[f], w) {
				t.Errorf("%s opens a window: %s", f, w)
			}
		}
	}

	// the field: a native one, Return and Esc belong to a composing input method
	has("DraftField.swift", "NSTextView", "NSViewRepresentable", "override func setMarkedText",
		"insertNewlineIgnoringFieldEditor", "if !tv.hasMarkedText() && tv.string != text")
	orInOrder(t, "Return", src["DraftField.swift"], "insertNewline(_:))",
		"if textView.hasMarkedText() { return false }", "parent.onReturn()", "cancelOperation(_:))",
		"if textView.hasMarkedText() { return false }", "parent.onCancel()")
	orInOrder(t, "Return while working", src["Elsewhere.swift"], "func pressReturn", "if !isAsking(s.id)",
		"if s.working { return }", "continueHere(s, engine: engine)")
	// Return and the button are the only ways to continue
	if n := strings.Count(all, "continueHere(s") + strings.Count(all, "continueHere(session"); n != 3 {
		t.Errorf("continueHere occurs %d times, want the func, Return and the button", n)
	}
	// (⌘⌫ beside "Close" in a row's menu is no key of an input method)
	if strings.Contains(strings.ReplaceAll(views, ".keyboardShortcut(.delete, modifiers: .command)", ""), "keyboardShortcut") {
		t.Error("a button takes a key from the input method")
	}

	// the terminal keeps an inset in its own colour and no scroller strip; a click in the inset focuses it
	has("Terminal.swift", "static let insetX: CGFloat = 12", "static let insetY: CGFloat = 8", "placeTerminal()",
		"terminal.nativeBackgroundColor.setFill()", "case let scroller as NSScroller in terminal.subviews",
		"override func mouseDown")
	// no "⏎" while an input method composes
	has("DraftField.swift", "override func unmarkText", "self.onMarked?(self.hasMarkedText())")
	has("ElsewhereViews.swift", "!session.working && !composing", `returnKey ? "Continue here ⏎" : "Continue here"`,
		"composing: composing")
	// "1 needs you": one helper says it
	has("Sidebar.swift", `n == 1 ? "1 needs you" : "\(n) need you"`)
	if n := strings.Count(all, `) need you`); n != 1 {
		t.Errorf(`") need you" occurs %d times, want only needYou`, n)
	}
	// cut titles have a tooltip
	has("ElsewhereViews.swift", ".help(session.fullText)")
	has("Views.swift", ".help(agent.displayName)")

	// the commands of the engine
	has("Elsewhere.swift", `["continue", s.ref]`, `["--draft", text]`, `["--yes", "--json"]`)
	has("Engine.swift", `["hide", s.ref]`, `["unhide", s.ref]`, `["focus", s.ref]`, `["close", target.ref, "--json"]`,
		`["close", target.ref, "--yes", "--json"]`)

	// the texts
	has("ElsewhereViews.swift", `"Type to continue here…"`, `"Continue this conversation in Tade?"`,
		`"All history comes along. The Claude app gets a new entry; archive the old one there."`,
		`"All history comes along. The copy in the other window stops."`, `"All history comes along."`,
		`"Its current work is interrupted."`, `"Continue here"`, `"Cancel"`,
		`"View only"`, `"A Claude project runs this one, so you can only read it here."`,
		`"To answer, open it in the project."`, `Button("Open in project")`, `Button("Continue in Tade")`,
		`Button("Show its window")`, `Button("Open in browser")`, `Button("Remove from list")`,
		`Button("Delete conversation…", role: .destructive)`, "accessibilityReduceMotion", "Engine.announce(", `"Continuing…"`)
	has("Elsewhere.swift", `Button("Copy")`, `Button("Insert")`, "Last step: archive the old entry", "if s.oldEntry")
	orInOrder(t, "view-only actions", views, "if session.inProjects {", `Button("Open in project")`,
		`Button("Remove from list")`, "} else {", `Button("Delete conversation…"`)

	// counters: connections and hidden ones are not agents
	has("Sidebar.swift", `!a.isServer && f.accepts(a)`, `engine.listedElsewhere.filter`,
		`Tally(engine.agents.filter { !$0.isServer })`)
	has("Engine.swift", `var listedElsewhere: [ElsewhereSession] { elsewhere.filter { !$0.hidden } }`,
		`env["TADE_HOME"]`, `env["TADE_SOCKET"]`, `UserDefaults(suiteName:`, "$0.ref == ref")
	for name, s := range src {
		if strings.Contains(s, "UserDefaults.standard") {
			t.Errorf("%s writes the owner's preferences from any instance", name)
		}
	}

	// no user-visible "tmux" (comments may name it)
	literal := regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	for name, s := range src {
		for _, l := range strings.Split(s, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "//") {
				continue
			}
			for _, q := range literal.FindAllString(l, -1) {
				if strings.Contains(strings.ToLower(q), "tmux") && q != `"TMUX"` && q != `" · tmux"` {
					t.Errorf("%s: user-visible tmux: %s", name, q)
				}
			}
		}
	}
}
