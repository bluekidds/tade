import SwiftUI
import AppKit

// AC-ELSEWHERE: the detail area of a conversation from elsewhere. Header, the conversation, and
// below it the field, or the "view only" bar. Nothing here opens a window of its own.

@MainActor
struct ElsewhereDetailView: View {
    @EnvironmentObject var engine: Engine
    let session: ElsewhereSession
    @State private var fieldRef = FieldRef()
    /// Keys typed into a view-only conversation; the bar flashes once for them.
    @State private var blocked = 0

    /// Written out: the memberwise one would be private because of the private state.
    init(session: ElsewhereSession) {
        self.session = session
    }

    /// It left the list: the last known row stays readable.
    private var gone: Bool {
        !engine.elsewhere.contains { (s: ElsewhereSession) -> Bool in s.id == session.id }
    }

    var body: some View {
        VStack(spacing: 0) {
            ConnectionBanner()
            ElsewhereHeader(session: session, gone: gone)
            Divider().overlay(Theme.line)
            ElsewhereConversation(session: session, gone: gone, fieldRef: fieldRef)
            bottom
        }
        .background(Theme.canvas)
        .background(KeyCatcher(fieldRef: fieldRef, viewOnly: session.inProjects, onBlocked: blockedKey))
        .navigationTitle(session.shownName)
    }

    private var blockedKey: () -> Void {
        let count: Binding<Int> = $blocked
        return { () -> Void in count.wrappedValue += 1 }
    }

    @ViewBuilder private var bottom: some View {
        if session.inProjects {
            ViewOnlyBar(session: session, blocked: blocked)
        } else if !session.copyOf.isEmpty {
            NoteBar(text: "The old entry was used again, so Claude started a second copy. Continue in \(session.copyOf).",
                    button: "Show \(session.copyOf)") { engine.select(session.copyOf, focus: true) }
        } else if !session.why.isEmpty {
            NoteBar(text: session.why, button: session.canFocus ? "Show its window" : nil) { engine.showWindow(session) }
        } else {
            ContinueBox(session: session, fieldRef: fieldRef)
        }
    }
}

@MainActor
struct ElsewhereHeader: View {
    @EnvironmentObject var engine: Engine
    let session: ElsewhereSession
    let gone: Bool

    private var chip: String {
        if session.inProjects { return "View only" }
        return session.placeWord
    }

    var body: some View {
        HStack(spacing: Space.sm + 2) {
            StateIcon(state: gone ? "idle" : session.iconState)
            Text(session.shownName)
                .font(.system(size: 14, weight: .semibold))
                .foregroundStyle(Theme.text)
                .lineLimit(1)
                .layoutPriority(1)
                .help(session.fullText)
            if !chip.isEmpty { Chip(chip).fixedSize() }
            Chip(session.hostName, icon: "desktopcomputer").fixedSize() // the title gives way, not the chips
            if gone {
                Text("No longer listed").font(.caption).foregroundStyle(Theme.muted)
            } else if session.waiting || session.isWorking || (session.ended && session.inProjects) {
                // An ended one that can be continued already says "Ended" in its chip.
                Text(session.stateWord)
                    .font(.caption.weight(.medium))
                    .foregroundStyle(stateColor(session.iconState))
                    .help(session.waitingFor.isEmpty ? session.stateWord : session.stateWord + ": " + session.waitingFor)
            }
            Spacer(minLength: Space.sm)
            Menu {
                ElsewhereActions(engine: engine, session: session)
            } label: {
                Image(systemName: "ellipsis.circle")
            }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .fixedSize()
            .help("Actions")
            .accessibilityLabel("Actions for \(session.shownName)")
        }
        .padding(.horizontal, Space.lg)
        .padding(.vertical, Space.sm)
        .background(Theme.panel)
    }
}

/// The actions of a row: its context menu and the "…" in the header.
@MainActor
struct ElsewhereActions: View {
    /// Passed in: a context menu does not reliably get the environment.
    let engine: Engine
    let session: ElsewhereSession
    /// The row's menu shows ⌘⌫ beside "Close".
    var inRowMenu = false

    @ViewBuilder private var close: some View {
        let button = Button("Close") { closeFromMenu { engine.close(session) } }
        if inRowMenu {
            button.keyboardShortcut(.delete, modifiers: .command)
        } else {
            button
        }
    }

    var body: some View {
        if session.inProjects {
            Button("Open in project") { engine.openProject(session) }.disabled(session.projectLink == nil)
            Button("Remove from list") { engine.hide(session) }
        } else {
            if session.canContinue {
                Button("Continue in Tade") {
                    ElsewhereStore.shared.ask(session.id)
                    engine.openElsewhere(session, focus: true)
                }
            }
            if session.canFocus {
                Button("Show its window") { engine.showWindow(session) }
            }
            if session.webURL != nil {
                Button("Open in browser") { engine.openInBrowser(session) }
            }
            Divider()
            close
            if session.kindWord == "claude" {
                Button("Delete conversation…", role: .destructive) { engine.delete(CloseTarget(session)) }
            }
        }
    }
}

/// The conversation: `tade follow`, which only reads. It never has the keyboard and shows no caret and no ring.
@MainActor
struct ElsewhereConversation: View {
    @EnvironmentObject var engine: Engine
    let session: ElsewhereSession
    let gone: Bool
    let fieldRef: FieldRef
    @State private var disconnected = false
    @State private var generation = 0
    @AppStorage("termFontSize") private var fontSize = 13.0

    var body: some View {
        if !session.canView {
            Text("tade can not show this conversation yet.").foregroundStyle(Theme.muted)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else if engine.terminalPaused && !gone && !session.ended {
            TerminalPausedView { engine.resumeTerminal() }
        } else {
            follow
        }
    }

    private var follow: some View {
        let ref: FieldRef = fieldRef
        return LiveTerminalView(args: session.followArgs, fontSize: CGFloat(fontSize), focused: .constant(false),
                                disconnected: $disconnected, passive: true, onPassiveFocus: { () -> Void in _ = ref.focus() })
            .id("\(session.id)#\(generation)")
            .overlay {
                if disconnected {
                    DisconnectedCard { disconnected = false; generation += 1 }
                }
            }
            .accessibilityLabel("Conversation of \(session.shownName), read-only")
    }
}

/// The input box under a conversation that can be continued, with the question in place.
@MainActor
struct ContinueBox: View {
    @EnvironmentObject var engine: Engine
    let session: ElsewhereSession
    let fieldRef: FieldRef
    @ObservedObject private var store: ElsewhereStore
    @State private var fieldHeight: CGFloat = 22
    @State private var focused = false
    /// An input method is composing in the field.
    @State private var composing = false

    init(session: ElsewhereSession, fieldRef: FieldRef) {
        self.session = session
        self.fieldRef = fieldRef
        _store = ObservedObject(wrappedValue: ElsewhereStore.shared)
    }

    private var busy: Bool { store.busy.contains(session.id) }

    var body: some View {
        VStack(alignment: .leading, spacing: Space.sm) {
            if let failure = store.failures[session.id] {
                Text(failure).font(.caption).foregroundStyle(Theme.error).textSelection(.enabled)
            }
            inputLine
            if busy {
                HStack(spacing: Space.sm) {
                    ProgressView().controlSize(.small)
                    Text("Continuing…").font(.callout).foregroundStyle(Theme.text)
                }
            } else if store.isAsking(session.id) {
                ContinueQuestion(session: session, composing: composing,
                                 onContinue: { store.continueHere(session, engine: engine) },
                                 onCancel: { store.cancel(session.id) })
            }
        }
        .padding(Space.md)
        .background(RoundedRectangle(cornerRadius: 10).fill(Theme.panel))
        // The border is coloured only while the field has the keyboard, so it says where typing goes.
        .overlay(RoundedRectangle(cornerRadius: 10).stroke(focused ? Theme.working.opacity(0.7) : Theme.line))
        .padding(Space.sm)
    }

    private var inputLine: some View {
        let id: String = session.id
        let text: String = store.draft(id)
        let s: ElsewhereSession = session
        let st: ElsewhereStore = store
        let eng: Engine = engine
        return HStack(alignment: .top, spacing: Space.sm) {
            Text("❯").font(.system(size: 13, design: .monospaced)).foregroundStyle(Theme.muted).padding(.top, 2)
                .accessibilityHidden(true)
            ZStack(alignment: .topLeading) {
                DraftField(fieldRef: fieldRef, text: text, editable: !busy,
                           label: "Type to continue \(session.shownName) here",
                           onText: { (t: String) -> Void in st.edit(id, t) },
                           onReturn: { () -> Void in st.pressReturn(s, engine: eng) },
                           onCancel: { () -> Void in st.cancel(id) },
                           onFocus: { (on: Bool) -> Void in focused = on },
                           onMarked: { (on: Bool) -> Void in if composing != on { composing = on } },
                           height: $fieldHeight)
                    .frame(height: fieldHeight)
                if text.isEmpty {
                    Text("Type to continue here…")
                        .font(.system(size: 13, design: .monospaced))
                        .foregroundStyle(Theme.muted)
                        .padding(.leading, 5).padding(.top, 2)
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                }
            }
        }
    }
}

/// "Continue this conversation in Tade?" with what happens. No keyboard shortcuts on the buttons: Return and Esc are
/// read by the field, so that they stay with an input method while it composes.
struct ContinueQuestion: View {
    let session: ElsewhereSession
    /// Return belongs to the input method then, so the button does not offer it.
    let composing: Bool
    let onContinue: () -> Void
    let onCancel: () -> Void

    private var line: String {
        if session.ended { return "All history comes along." }
        if session.place == "window" { return "All history comes along. The copy in the other window stops." }
        if session.oldEntry {
            return "All history comes along. The Claude app gets a new entry; archive the old one there."
        }
        if session.place == "desktop" { return "All history comes along. The copy in Claude desktop stops." }
        return "All history comes along."
    }

    /// Return presses the button: not for a working one, and not while an input method composes.
    private var returnKey: Bool { !session.working && !composing }

    var body: some View {
        VStack(alignment: .leading, spacing: Space.xs) {
            Text("Continue this conversation in Tade?").font(.callout.weight(.semibold)).foregroundStyle(Theme.text)
            Text(line).font(.callout).foregroundStyle(Theme.muted)
            if session.working {
                Text("Its current work is interrupted.").font(.callout).foregroundStyle(Theme.waiting)
            }
            HStack(spacing: Space.sm) {
                Button(returnKey ? "Continue here ⏎" : "Continue here", action: onContinue)
                    .buttonStyle(RunButtonStyle())
                    .accessibilityLabel("Continue here")
                    .accessibilityHint(returnKey ? "Return continues" : "")
                Button("Cancel  esc", action: onCancel)
                    .accessibilityLabel("Cancel")
            }
            .padding(.top, Space.xs)
        }
        .accessibilityElement(children: .contain)
    }
}

/// The bar under a conversation a project runs. A typed key lights it once; with Reduce Motion it gets a border.
@MainActor
struct ViewOnlyBar: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let session: ElsewhereSession
    let blocked: Int
    @State private var lit = false

    private static let first: String = "A Claude project runs this one, so you can only read it here."
    private static let second: String = "To answer, open it in the project."

    /// While it is not known whether a project runs it, the engine's words say so.
    private var headline: String {
        session.project == nil && !session.why.isEmpty ? session.why : ViewOnlyBar.first
    }

    var body: some View {
        let fill: Color = lit && !reduceMotion ? Theme.line : Theme.panel
        let border: Color = lit && reduceMotion ? Theme.waiting : Color.clear
        return HStack(spacing: Space.md) {
            VStack(alignment: .leading, spacing: 2) {
                Text(headline).font(.callout.weight(.semibold)).foregroundStyle(Theme.text)
                Text(ViewOnlyBar.second).font(.callout).foregroundStyle(Theme.muted)
            }
            .accessibilityElement(children: .combine)
            Spacer(minLength: Space.sm)
            Button("Open in project") { engine.openProject(session) }
                .buttonStyle(RunButtonStyle())
                .disabled(session.projectLink == nil)
        }
        .padding(Space.md)
        .background(RoundedRectangle(cornerRadius: 10).fill(fill))
        .overlay(RoundedRectangle(cornerRadius: 10).stroke(border, lineWidth: 2))
        .padding(Space.sm)
        .animation(reduceMotion ? nil : .easeOut(duration: 0.2), value: lit)
        .task(id: blocked) {
            if blocked == 0 { return }
            if !lit { Engine.announce(headline + " " + ViewOnlyBar.second) }
            lit = true
            try? await Task.sleep(nanoseconds: 700_000_000)
            if !Task.isCancelled { lit = false }
        }
    }
}

/// Why there is no field.
struct NoteBar: View {
    let text: String
    let button: String?
    let action: () -> Void

    var body: some View {
        HStack(spacing: Space.md) {
            Text(text).font(.callout).foregroundStyle(Theme.text)
            Spacer(minLength: Space.sm)
            if let button { Button(button, action: action) }
        }
        .padding(Space.md)
        .background(RoundedRectangle(cornerRadius: 10).fill(Theme.panel))
        .padding(Space.sm)
    }
}
