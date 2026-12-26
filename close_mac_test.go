package main

// AC-CLOSE: the Mac app, checked in its source (it is compiled on a Mac).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloseMacSource(t *testing.T) {
	names, err := filepath.Glob("mac/Sources/Tade/*.swift")
	if err != nil || len(names) == 0 {
		t.Fatal("no Mac sources here")
	}
	src := map[string]string{}
	app := "" // the app without its test driver
	for _, f := range names {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src[filepath.Base(f)] = string(b)
		if filepath.Base(f) != "UITestDriver.swift" {
			app += string(b)
		}
	}
	has := func(file string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(src[file], w) {
				t.Errorf("%s lacks %q", file, w)
			}
		}
	}
	// the old words are gone
	for _, gone := range []string{`"Stop…"`, `"Stop agent"`, `"Stop"`, `"Stopped `, `"Hide from list"`, `"--linked"`, `["kill"`} {
		if strings.Contains(app, gone) {
			t.Errorf("Swift sources still have %s", gone)
		}
	}
	has("Sidebar.swift", `Button("Close") { closeFromMenu { engine.close(agent) } }`, `.keyboardShortcut(.delete, modifiers: .command)`,
		`Button("Delete conversation…", role: .destructive)`, `Button("Disconnect…", role: .destructive)`,
		`.help("Close")`, `.accessibilityLabel("Close \(name)")`, `.frame(width: 24, height: 24)`, "e.clickCount > 1",
		`!agent.isServer && (hover || engine.selection == agent.name)`,
		`!session.inProjects && (hover || engine.selectedElsewhere?.id == session.id)`,
		"engine.closing.contains(session.id) ? 0.4 : 1", ".opacity(busy ? 0.4 : 1)")
	// the slot takes no room of its own: the row keeps its height
	orInOrder(t, "closeSlot", src["Sidebar.swift"], "func closeSlot(", "opacity(shown ? 0 : 1)", ".overlay(alignment: .trailing)",
		"if shown { CloseButton(")
	has("ElsewhereViews.swift", `Button("Remove from list") { engine.hide(session) }`, `Button("Close")`,
		`Button("Delete conversation…", role: .destructive)`, `session.kindWord == "claude"`)
	has("Views.swift", `Label("Close", systemImage: "xmark.circle")`, `Label("Disconnect…", systemImage: "xmark.circle")`,
		`Button("Delete conversation…", role: .destructive)`, "Button(button.title) { engine.press(button) }")
	has("TadeApp.swift", `CommandMenu("Conversation")`, `"Disconnect…" : "Close"`, `Button("Delete conversation…")`)
	if strings.Contains(src["TadeApp.swift"], ".keyboardShortcut(.delete") {
		t.Error("a menu bar shortcut takes ⌘⌫ from terminals and fields")
	}
	has("History.swift", `Button("Delete conversation…", role: .destructive, action: delete)`, ".contextMenu { deleteItem }",
		"CloseTarget(ref: s.sessionID")

	// Cancel is the first and default button
	orInOrder(t, "question", src["Engine.swift"], `addButton(withTitle: "Cancel")`, `cancel.keyEquivalent = "\r"`,
		"addButton(withTitle: button)", "hasDestructiveAction = true")
	has("Engine.swift", `["close", target.ref, "--json"]`, `["close", target.ref, "--yes", "--json"]`,
		`["delete", target.ref]`, `base + ["--yes", "--json", "--pid", String(asked.pid ?? 0)]`,
		`button: "Move to Trash"`, `a.isServer ? "Disconnect" : "Close"`,
		`["history", "resume", session]`, `["--name", name]`, `ToastButton(title: "Undo")`,
		"flash(done.message, seconds: 10, button: button)", "toastButton?.id == button.id",
		"w.firstResponder is NSTableView", "event.keyCode == 51", "selection = nil", "selectedElsewhere = nil",
		"MoveReminders.shared.forget(", "MoveReminders.shared.add(agent: agent, moved)")
	// --pid stands for an answered question only
	orInOrder(t, "close", src["Engine.swift"], `["close", target.ref, "--yes", "--json"]`, "if asked.ask == true {",
		"EngineQuestion.confirm(", `args += ["--pid", String(asked.pid ?? 0)]`)

	// the driver and its made-up world
	has("UITestDriver.swift", `"close-and-undo"`, `"working-asks"`, `"delete"`, `"menu-words"`, `"command-delete"`,
		`env["TADE_TRASH"]`)
	scene, err := os.ReadFile("mac/uitest/scene.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(scene), `export TADE_TRASH="$d/trash"`) {
		t.Error("the UI test's world must have a Trash of its own")
	}
}
