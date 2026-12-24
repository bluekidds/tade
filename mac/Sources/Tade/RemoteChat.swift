import SwiftUI
import AppKit

// AC-RCTERM / AC-ONEROW: a session started from Claude is watched with `tade follow`, which is read-only. "Move to
// Tade" (`tade takeover`) makes it a terminal like every other agent.

/// Detail area for a "From Claude" row: header, one slim line, then the live conversation in a terminal.
@MainActor
struct RemoteChatView: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let session: RemoteSession
    @ObservedObject private var mover: SessionMover
    @State private var terminalFocused = false
    @State private var disconnected = false
    @State private var generation = 0
    /// The read-only line is shown for a few seconds after a typed key; counts the keys.
    @State private var typed = 0
    @AppStorage("termFontSize") private var fontSize = 13.0

    init(session: RemoteSession) {
        self.session = session
        _mover = ObservedObject(wrappedValue: SessionMover.shared)
    }

    /// Only a claude.ai conversation link is ever opened.
    private var pageURL: URL? {
        guard session.url.hasPrefix("https://claude.ai/code/session_") else { return nil }
        return URL(string: session.url)
    }

    private var ended: Bool {
        !engine.remote.contains { (r: RemoteSession) -> Bool in r.bridgeID == session.bridgeID }
    }

    private var moving: Bool { engine.takingOver.contains(session.bridgeID) }
    private var isCopy: Bool { !session.copyOf.isEmpty }
    /// A project runs it, or it is not known whether one does.
    private var projectHeld: Bool { session.project != false }
    private var iconState: String { ended ? "idle" : session.iconState }
    private var stateWord: String {
        if moving { return "Moving to Tade" }
        return ended ? "Ended" : session.statusWord
    }

    private static let projectText: String = "A Claude project runs this one. Moving it would cut the project off."

    var body: some View {
        VStack(spacing: 0) {
            ConnectionBanner()
            header
            statusLine
            Divider().overlay(Theme.line)
            terminalArea
        }
        .background(Theme.canvas)
        .navigationTitle(session.shownName)
        .onChange(of: session.bridgeID) { (_: String) in
            terminalFocused = false
            disconnected = false
            generation = 0
            typed = 0
        }
        .task(id: typed) {
            if typed == 0 { return }
            try? await Task.sleep(nanoseconds: 4_000_000_000)
            if !Task.isCancelled { typed = 0 }
        }
    }

    // MARK: header

    private var header: some View {
        HStack(spacing: Space.sm + 2) {
            StateIcon(state: iconState)
            Text(session.shownName)
                .font(.system(size: 14, weight: .semibold))
                .foregroundStyle(Theme.text)
                .lineLimit(1)
                .layoutPriority(1)
            Chip(session.hostName, icon: "desktopcomputer")
            if !session.folder.isEmpty { Chip(session.folder, icon: "folder") }
            stateLabel
            Spacer(minLength: Space.sm)
            if !ended && !isCopy {
                Button("Move to Tade") { mover.move(session, engine: engine) }
                    .disabled(moving || projectHeld)
                    .help(projectHeld ? RemoteChatView.projectText : "Continue this conversation here as a terminal you can type in")
            }
            moreMenu
        }
        .padding(.horizontal, Space.lg)
        .padding(.vertical, Space.sm)
        .background(Theme.panel)
    }

    private var stateLabel: some View {
        let detail: String = session.waitingFor.isEmpty || ended ? stateWord : stateWord + ": " + session.waitingFor
        return Text(stateWord)
            .font(.caption.weight(.medium))
            .foregroundStyle(stateColor(iconState))
            .lineLimit(1)
            .help(detail)
    }

    private var moreMenu: some View {
        Menu {
            Button("Open in browser") { openInBrowser() }.disabled(pageURL == nil)
        } label: {
            Image(systemName: "ellipsis.circle")
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .help("More actions")
        .accessibilityLabel("More actions")
    }

    // MARK: the line under the header

    @ViewBuilder private var statusLine: some View {
        if isCopy {
            line {
                Text("The old entry was used again, so Claude started a second copy. Continue in \(session.copyOf).")
                    .foregroundStyle(Theme.waiting)
                Button("Show \(session.copyOf)") { engine.select(session.copyOf, focus: true) }
            }
        } else if moving {
            line {
                ProgressView().controlSize(.small)
                Text("Moving to Tade…").foregroundStyle(Theme.text)
            }
        } else if let message = mover.failures[session.bridgeID] {
            line {
                Text(message).foregroundStyle(Theme.error).lineLimit(2).help(message).textSelection(.enabled)
                Button("OK") { mover.forgetFailure(session.bridgeID) }
            }
        } else if typed > 0 && !ended {
            line {
                Text(projectHeld ? RemoteChatView.projectText : "This one is read-only. Move it to Tade to type.")
                    .foregroundStyle(Theme.muted)
            }
        }
    }

    private func line<Content: View>(@ViewBuilder _ content: () -> Content) -> some View {
        HStack(spacing: Space.sm) {
            content()
            Spacer(minLength: 0)
        }
        .font(.caption)
        .padding(.horizontal, Space.lg)
        .padding(.vertical, Space.xs)
        .background(Theme.panel)
    }

    // MARK: the terminal

    @ViewBuilder private var terminalArea: some View {
        // An ended session keeps its terminal (and so its text) even while the app is in the background.
        if engine.terminalPaused && !ended {
            TerminalPausedView { engine.resumeTerminal() }
                .onAppear { terminalFocused = false }
        } else {
            liveTerminal
        }
    }

    private var liveTerminal: some View {
        LiveTerminalView(args: followArgs, fontSize: CGFloat(fontSize), focused: $terminalFocused, disconnected: $disconnected,
                         onTypedKey: typedKey, takesKeyboard: true)
            .id("\(session.bridgeID)#\(generation)")
            .overlay {
                if disconnected {
                    DisconnectedCard { disconnected = false; generation += 1 }
                }
            }
            .overlay(
                RoundedRectangle(cornerRadius: 6)
                    .strokeBorder(terminalFocused ? Theme.working : Color.clear, lineWidth: 2)
                    .allowsHitTesting(false)
            )
            .animation(reduceMotion ? nil : .easeOut(duration: 0.15), value: terminalFocused)
            .accessibilityLabel("Live conversation of \(session.shownName), read-only")
    }

    /// Typing changes nothing; it only says why.
    private var typedKey: () -> Void {
        let count: Binding<Int> = $typed
        return { () -> Void in count.wrappedValue += 1 }
    }

    /// By full session id and host, so that Reconnect still works after the session has left the list.
    private var followArgs: [String] {
        if session.sessionID.isEmpty { return ["follow", session.ref] }
        let host: String = session.host.isEmpty ? "local" : session.host
        return ["follow", session.sessionID, "--host", host]
    }

    private func openInBrowser() {
        if let url = pageURL { NSWorkspace.shared.open(url) }
    }
}

/// "Move to Tade": ask, run `tade takeover`, show the new agent and remember the last step.
@MainActor
final class SessionMover: ObservableObject {
    static let shared = SessionMover()

    /// Why the last try failed, by bridge id.
    @Published private(set) var failures: [String: String] = [:]

    func forgetFailure(_ id: String) {
        failures[id] = nil
    }

    func move(_ session: RemoteSession, engine: Engine) {
        let id: String = session.bridgeID
        if session.project != false || engine.takingOver.contains(id) { return }
        if !TakeoverAction.confirm(session) { return }
        failures[id] = nil
        engine.takingOver.insert(id)
        Engine.announce("Moving to Tade.")
        TakeoverAction.run(session, engine: engine) { [weak self] (ok: Bool, out: String) in
            self?.finished(session, ok: ok, out: out, engine: engine)
        }
    }

    private func finished(_ session: RemoteSession, ok: Bool, out: String, engine: Engine) {
        let id: String = session.bridgeID
        engine.takingOver.remove(id)
        let text: String = out.trimmingCharacters(in: .whitespacesAndNewlines)
        let last: String = text.split(whereSeparator: \.isNewline).last.map(String.init) ?? ""
        let shown: Bool = engine.selectedRemote?.bridgeID == id
        guard ok, !last.isEmpty else {
            let why: String = text.isEmpty ? "Move to Tade failed" : text
            failures[id] = why // shown in the line under the header
            if shown { Engine.announce(why) } else { engine.flash(why, error: true, seconds: 8) }
            return
        }
        MoveReminders.shared.add(agent: last, oldName: session.shownName, url: session.url)
        // The person may be somewhere else by now: stay there.
        if shown { engine.selectWhenAppears(last) }
        engine.flash("Moved to Tade → \(last)")
    }
}

/// The last step of a move, by the new agent's name, until "Done" (also after a restart).
@MainActor
final class MoveReminders: ObservableObject {
    static let shared = MoveReminders()
    private static let key: String = "moveReminders"

    /// agent name → [old entry's name, old entry's link]
    @Published private(set) var items: [String: [String]]

    private init() {
        let saved = UserDefaults.standard.dictionary(forKey: MoveReminders.key)
        items = (saved as? [String: [String]]) ?? [:]
    }

    func add(agent: String, oldName: String, url: String) {
        items[agent] = [oldName, url]
        save()
    }

    func done(_ agent: String) {
        items[agent] = nil
        save()
    }

    private func save() {
        UserDefaults.standard.set(items, forKey: MoveReminders.key)
    }
}

/// The line under a moved agent's header. Nothing for every other agent.
@MainActor
struct MoveReminderLine: View {
    let agent: String
    @ObservedObject private var reminders: MoveReminders

    init(agent: String) {
        self.agent = agent
        _reminders = ObservedObject(wrappedValue: MoveReminders.shared)
    }

    var body: some View {
        if let item = reminders.items[agent], item.count == 2 {
            HStack(spacing: Space.sm) {
                Text("Last step: archive the old entry \"\(item[0])\" in the Claude app.").foregroundStyle(Theme.waiting)
                Button("Show it") { show(item[1]) }.disabled(!item[1].hasPrefix("https://claude.ai/code/"))
                Button("Done") { reminders.done(agent) }
                Spacer(minLength: 0)
            }
            .font(.caption)
            .padding(.horizontal, Space.lg)
            .padding(.vertical, Space.xs)
            .background(Theme.panel)
        }
    }

    /// The stored link is checked again: only a claude.ai conversation is ever opened.
    private func show(_ link: String) {
        guard link.hasPrefix("https://claude.ai/code/"), let url = URL(string: link) else { return }
        NSWorkspace.shared.open(url)
    }
}

/// Moving: the confirmation and `tade takeover`.
enum TakeoverAction {
    static let warning: String = "The conversation continues here with its whole history, as a terminal you can type in. The copy running in the background stops. It starts in the default permission mode of that machine.\n\nOn your phone and on claude.ai it gets a new entry, and you have to archive the old one by hand in the Claude app. Do not use the old one any more: that starts a second copy."
    static let interrupted: String = "The work it is doing now, background jobs included, is interrupted."

    static let desktop: String = "The Claude desktop app may start its own copy again when it gets a new message."

    static func message(_ r: RemoteSession) -> String {
        var parts: [String] = [warning]
        // A row that waits for an answer can still have background jobs: the session file says so.
        let working: [String] = ["busy", "shell"]
        let midWork: Bool = r.status == "waiting" && r.waitingFor != "your answer"
        if midWork || working.contains(r.status) || working.contains(r.fileStatus) { parts.append(interrupted) }
        if r.entrypoint == "claude-desktop" { parts.append(desktop) }
        return parts.joined(separator: "\n\n")
    }

    @MainActor static func confirm(_ r: RemoteSession) -> Bool {
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = "Move \(r.shownName) to Tade?"
        alert.informativeText = message(r)
        let move: NSButton = alert.addButton(withTitle: "Move")
        let cancel: NSButton = alert.addButton(withTitle: "Cancel")
        // Return must cancel: move the default from the first button to Cancel.
        move.keyEquivalent = ""
        move.hasDestructiveAction = true
        cancel.keyEquivalent = "\r"
        return alert.runModal() == .alertFirstButtonReturn
    }

    @MainActor static func run(_ r: RemoteSession, engine: Engine, done: @escaping @MainActor (Bool, String) -> Void) {
        engine.runResult(["takeover", "--yes", r.ref]) { (ok: Bool, out: String) in
            Task { @MainActor in done(ok, out) }
        }
    }
}
