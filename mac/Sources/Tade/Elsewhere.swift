import SwiftUI
import AppKit

// AC-ELSEWHERE: one model for every conversation outside tade. The engine merges the lists (`elsewhere` in
// `tade watch`); the app only groups them, shows them and runs `tade continue`, `hide`, `kill --linked` and `focus`.

/// One live (or just ended) conversation outside tade. Decoded tolerantly: a missing field gets a safe default.
struct ElsewhereSession: Codable, Equatable, Identifiable {
    let ref: String
    let kind: String          // claude; other AIs come later
    let place: String         // app | desktop | window | ended
    let host: String
    let name: String
    let title: String         // the conversation's own; "" = not known
    let autoName: Bool        // `name` is one Claude made up
    let cwd: String
    let status: String
    let waitingFor: String
    let working: Bool
    let risk: String          // ssh | window | ""
    /// A Claude project runs it; nil = the engine could not tell.
    let project: Bool?
    let projectURL: String
    let url: String
    let sessionID: String
    let canView: Bool
    let canFocus: Bool
    let oldEntry: Bool        // the Claude app has an entry that has to be archived
    let copyOf: String
    let hidden: Bool
    let why: String           // why it can not be continued; "" = it can

    enum CodingKeys: String, CodingKey {
        case ref, kind, place, host, name, title, cwd, status, working, risk, project, url, hidden, why
        case waitingFor = "waiting_for", projectURL = "project_url", sessionID = "session_id"
        case autoName = "auto_name"
        case canView = "can_view", canFocus = "can_focus", oldEntry = "old_entry", copyOf = "copy_of"
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: CodingKeys.self)
        ref = (try? c.decode(String.self, forKey: .ref)) ?? ""
        kind = (try? c.decode(String.self, forKey: .kind)) ?? ""
        place = (try? c.decode(String.self, forKey: .place)) ?? ""
        host = (try? c.decode(String.self, forKey: .host)) ?? ""
        name = (try? c.decode(String.self, forKey: .name)) ?? ""
        title = (try? c.decode(String.self, forKey: .title)) ?? ""
        autoName = (try? c.decode(Bool.self, forKey: .autoName)) ?? false
        cwd = (try? c.decode(String.self, forKey: .cwd)) ?? ""
        status = (try? c.decode(String.self, forKey: .status)) ?? ""
        waitingFor = (try? c.decode(String.self, forKey: .waitingFor)) ?? ""
        working = (try? c.decode(Bool.self, forKey: .working)) ?? false
        risk = (try? c.decode(String.self, forKey: .risk)) ?? ""
        project = try? c.decode(Bool.self, forKey: .project)
        projectURL = (try? c.decode(String.self, forKey: .projectURL)) ?? ""
        url = (try? c.decode(String.self, forKey: .url)) ?? ""
        sessionID = (try? c.decode(String.self, forKey: .sessionID)) ?? ""
        canView = (try? c.decode(Bool.self, forKey: .canView)) ?? false
        canFocus = (try? c.decode(Bool.self, forKey: .canFocus)) ?? false
        oldEntry = (try? c.decode(Bool.self, forKey: .oldEntry)) ?? false
        copyOf = (try? c.decode(String.self, forKey: .copyOf)) ?? ""
        hidden = (try? c.decode(Bool.self, forKey: .hidden)) ?? false
        why = (try? c.decode(String.self, forKey: .why)) ?? ""
    }

    var id: String { host + "|" + ref }
    var kindWord: String { kind.isEmpty ? "claude" : kind }
    var isLocal: Bool { host.isEmpty || host == "local" || host == "This Mac" }
    var hostName: String { isLocal ? "This Mac" : host }
    var folder: String { (cwd as NSString).lastPathComponent }
    /// The large text of the row. A name Claude made up gives way to the conversation's title.
    var shownName: String {
        if autoName && !title.isEmpty { return title }
        if !name.isEmpty { return name }
        return folder.isEmpty ? ref : folder
    }
    /// Tooltip: the large text, the title, the name and the folder, each once.
    var fullText: String {
        var lines: [String] = []
        for line in [shownName, title, name, cwd] where !line.isEmpty && !lines.contains(line) { lines.append(line) }
        return lines.joined(separator: "\n")
    }
    var ended: Bool { place == "ended" }
    var waiting: Bool { status == "waiting" && !ended }
    var isWorking: Bool { working && !ended && !waiting }
    /// Listed under "Claude projects · view only": a project runs it, or it is not known whether one does.
    var inProjects: Bool { project != false }
    var canContinue: Bool { !inProjects && why.isEmpty && copyOf.isEmpty }
    /// State name understood by StateIcon.
    var iconState: String {
        if waiting { return "waiting" }
        return isWorking ? "working" : "idle"
    }
    var stateWord: String {
        if ended { return "Ended" }
        if waiting { return "Waiting" }
        return working ? "Working" : "Idle"
    }
    var placeWord: String {
        switch place {
        case "app": return "Claude app"
        case "desktop": return "Claude desktop"
        case "window": return "Terminal window"
        case "ended": return "Ended"
        default: return place
        }
    }
    var riskText: String {
        if ended { return "" }
        switch risk {
        case "ssh": return "stops if SSH drops"
        case "window": return "stops if the window closes"
        default: return ""
        }
    }
    /// Second line of an Elsewhere row, without the risk: where it runs, the host, and the state when it works or waits.
    var whereLine: String {
        var parts: [String] = []
        if !placeWord.isEmpty { parts.append(placeWord) }
        parts.append(hostName)
        if waiting || isWorking { parts.append(stateWord) }
        return parts.joined(separator: " · ")
    }

    /// Only claude.ai links are ever opened.
    var webURL: URL? {
        guard url.hasPrefix("https://claude.ai/code/") else { return nil }
        return URL(string: url)
    }
    /// The project thread when the engine knows it, else the conversation itself.
    var projectLink: URL? {
        if projectURL.hasPrefix("https://claude.ai/code/project/"), let u = URL(string: projectURL) { return u }
        return webURL
    }
    /// By full session id and host, so that Reconnect still works after the session has left the list.
    var followArgs: [String] {
        if sessionID.isEmpty { return ["follow", ref] }
        return ["follow", sessionID, "--host", isLocal ? "local" : host]
    }

    func matches(_ query: String) -> Bool {
        let q: String = query.trimmingCharacters(in: .whitespaces).lowercased()
        if q.isEmpty { return true }
        let fields: [String] = [shownName, title, name, host, hostName, folder, kindWord, placeWord]
        return fields.contains { (f: String) -> Bool in f.lowercased().contains(q) }
    }
}

/// The answer of `tade continue --json`.
struct ContinueAnswer: Decodable {
    let name: String?
    let ready: Bool?
    let drafted: Bool?
    let note: String?
    /// The conversation that was moved, and the name of its new Claude app entry.
    let session_id: String?
    let keep: String?

    static func parse(_ output: String) -> ContinueAnswer? {
        for line in output.split(separator: "\n").reversed() where line.hasPrefix("{") {
            if let a = try? JSONDecoder().decode(ContinueAnswer.self, from: Data(line.utf8)) { return a }
        }
        return decodeJSON(ContinueAnswer.self, from: output)
    }
}

/// What the person typed and asked for, by conversation, while the app runs.
@MainActor
final class ElsewhereStore: ObservableObject {
    static let shared = ElsewhereStore()

    @Published private(set) var drafts: [String: String] = [:]
    /// The question was asked for ("Continue in Tade", or Return).
    @Published private(set) var asked: Set<String> = []
    /// Closed with Cancel: stays closed, the text stays.
    @Published private(set) var cancelled: Set<String> = []
    @Published private(set) var busy: Set<String> = []
    @Published private(set) var failures: [String: String] = [:]
    /// Text that was not put into the new agent's input line, by agent name.
    @Published private(set) var leftovers: [String: String] = [:]

    func draft(_ id: String) -> String { drafts[id] ?? "" }

    /// The question is open as soon as the field holds text.
    func isAsking(_ id: String) -> Bool {
        if asked.contains(id) { return true }
        return !draft(id).isEmpty && !cancelled.contains(id)
    }

    func edit(_ id: String, _ text: String) {
        if draft(id) == text { return }
        drafts[id] = text
        if text.isEmpty {
            asked.remove(id)
            cancelled.remove(id)
        }
    }

    func ask(_ id: String) {
        cancelled.remove(id)
        asked.insert(id)
    }

    func cancel(_ id: String) {
        asked.remove(id)
        cancelled.insert(id)
    }

    /// Return in the field. It never continues a conversation that works right now: the button has to be clicked.
    func pressReturn(_ s: ElsewhereSession, engine: Engine) {
        if busy.contains(s.id) { return }
        if !isAsking(s.id) {
            ask(s.id)
            return
        }
        if s.working { return }
        continueHere(s, engine: engine)
    }

    func continueHere(_ s: ElsewhereSession, engine: Engine) {
        let id: String = s.id
        if !s.canContinue || busy.contains(id) { return }
        let text: String = draft(id)
        busy.insert(id)
        failures[id] = nil
        Engine.announce("Continuing in Tade.")
        var args: [String] = ["continue", s.ref]
        if !text.isEmpty { args += ["--draft", text] }
        args += ["--yes", "--json"]
        engine.runResult(args) { (ok: Bool, out: String) in
            Task { @MainActor in self.finished(s, text: text, ok: ok, out: out, engine: engine) }
        }
    }

    private func finished(_ s: ElsewhereSession, text: String, ok: Bool, out: String, engine: Engine) {
        let id: String = s.id
        busy.remove(id)
        let answer: ContinueAnswer? = ContinueAnswer.parse(out)
        let note: String = answer?.note ?? ""
        let agent: String = answer?.name ?? ""
        let shown: Bool = engine.selectedElsewhere?.id == id
        guard ok, !agent.isEmpty else {
            var why: String = note.isEmpty ? out.trimmingCharacters(in: .whitespacesAndNewlines) : note
            if why.isEmpty { why = "Continue in Tade failed" }
            failures[id] = why // shown above the field; the text stays
            if shown { Engine.announce(why) } else { engine.flash(why, error: true, seconds: 8) }
            return
        }
        if !text.isEmpty && answer?.drafted != true { leftovers[agent] = text }
        drafts[id] = nil
        asked.remove(id)
        cancelled.remove(id)
        let moved: String = answer?.session_id ?? s.sessionID
        if s.oldEntry || !moved.isEmpty {
            MoveReminders.shared.add(agent: agent, MoveRecord(oldName: s.shownName, url: s.url, keep: answer?.keep ?? "",
                                                             sessionID: moved, oldEntry: s.oldEntry))
        }
        // The person may be somewhere else by now: stay there.
        if shown { engine.selectWhenAppears(agent) }
        engine.flash(note.isEmpty ? "Continued in Tade → \(agent)" : note, seconds: note.isEmpty ? 4 : 8)
    }

    /// The key of the leftover text of an agent ("<host>/<name>" matches "<name>").
    func leftoverKey(_ agent: String) -> String? {
        if leftovers[agent] != nil { return agent }
        return leftovers.keys.first { (k: String) -> Bool in agent.hasSuffix("/" + k) }
    }

    func dropLeftover(_ key: String) {
        leftovers[key] = nil
    }
}

/// Under the new agent's header: the text that was not typed, with "Copy" and "Insert".
@MainActor
struct LeftoverLine: View {
    @EnvironmentObject var engine: Engine
    let agent: String
    @ObservedObject private var store: ElsewhereStore

    init(agent: String) {
        self.agent = agent
        _store = ObservedObject(wrappedValue: ElsewhereStore.shared)
    }

    var body: some View {
        if let key = store.leftoverKey(agent), let text = store.leftovers[key] {
            HStack(spacing: Space.sm) {
                Text("Not typed yet:").foregroundStyle(Theme.waiting)
                Text(text).foregroundStyle(Theme.text).lineLimit(3).textSelection(.enabled).help(text)
                Spacer(minLength: Space.sm)
                Button("Copy") { copy(text) }
                Button("Insert") {
                    engine.insert(text, into: agent)
                    store.dropLeftover(key)
                }
                .disabled(engine.terminalPaused)
                .help("Put the text into the input line without sending it")
                Button { store.dropLeftover(key) } label: { Image(systemName: "xmark") }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Discard the text")
            }
            .font(.caption)
            .padding(.horizontal, Space.lg)
            .padding(.vertical, Space.xs)
            .background(Theme.panel)
        }
    }

    private func copy(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }
}

/// What is remembered of one move, stored as a list of strings. Older versions stored [name, link] only.
struct MoveRecord: Equatable {
    var oldName: String
    var url: String
    /// Name of the new Claude app entry; "" = the move gave none.
    var keep: String
    /// The conversation that was moved; "" = not known.
    var sessionID: String
    /// The Claude app had an entry that has to be archived.
    var oldEntry: Bool
    var movedAt: Double = Date().timeIntervalSince1970
    var done: Bool = false
    var dismissed: Bool = false

    init(oldName: String, url: String, keep: String, sessionID: String, oldEntry: Bool) {
        self.oldName = oldName
        self.url = url
        self.keep = keep
        self.sessionID = sessionID
        self.oldEntry = oldEntry
    }

    init?(_ f: [String]) {
        if f.count == 2 {
            self.init(oldName: f[0], url: f[1], keep: "", sessionID: "", oldEntry: true)
            movedAt = 0
            return
        }
        if f.count != 8 { return nil }
        self.init(oldName: f[0], url: f[1], keep: f[2], sessionID: f[3], oldEntry: f[4] == "1")
        movedAt = Double(f[5]) ?? 0
        done = f[6] == "1"
        dismissed = f[7] == "1"
    }

    var fields: [String] {
        [oldName, url, keep, sessionID, oldEntry ? "1" : "", String(movedAt), done ? "1" : "", dismissed ? "1" : ""]
    }
}

/// The moves by the new agent's name (also after a restart).
@MainActor
final class MoveReminders: ObservableObject {
    static let shared = MoveReminders()
    private static let key: String = "moveReminders"

    @Published private(set) var items: [String: MoveRecord]

    private init() {
        let saved = AppDefaults.store.dictionary(forKey: MoveReminders.key)
        let lists: [String: [String]] = (saved as? [String: [String]]) ?? [:]
        items = lists.compactMapValues { (f: [String]) -> MoveRecord? in MoveRecord(f) }
    }

    func add(agent: String, _ record: MoveRecord) {
        items[agent] = record
        save()
    }

    /// "Done": the last step is over. The record stays to notice a new conversation.
    func done(_ agent: String) {
        items[agent]?.done = true
        save()
    }

    func dismiss(_ agent: String) {
        items[agent]?.dismissed = true
        save()
    }

    /// The agent was stopped: a later one with its name has nothing to do with this move.
    func forget(_ agent: String) {
        items[agent] = nil
        save()
    }

    private func save() {
        AppDefaults.store.set(items.mapValues { (r: MoveRecord) -> [String] in r.fields }, forKey: MoveReminders.key)
    }
}

/// The one line under a moved agent's header: opened again, else cleared, else the last step (AC-MOVED).
@MainActor
struct MoveReminderLine: View {
    /// A new process needs a moment until it names its conversation.
    private static let settle: Double = 30

    let agent: String
    @EnvironmentObject var engine: Engine
    @ObservedObject private var reminders: MoveReminders
    @State private var now: Date = Date()

    init(agent: String) {
        self.agent = agent
        _reminders = ObservedObject(wrappedValue: MoveReminders.shared)
    }

    private var record: MoveRecord? { reminders.items[agent] }

    private var secondCopy: ElsewhereSession? {
        engine.elsewhere.first { (s: ElsewhereSession) -> Bool in s.copyOf == agent }
    }

    private var clearedShown: Bool {
        guard let item = record, !item.dismissed, !item.sessionID.isEmpty else { return false }
        guard let current = engine.agents.first(where: { $0.name == agent })?.session_id, !current.isEmpty else { return false }
        return current != item.sessionID && now.timeIntervalSince1970 - item.movedAt >= MoveReminderLine.settle
    }

    private var lastStep: MoveRecord? {
        guard let item = record, item.oldEntry, !item.done else { return nil }
        return item
    }

    var body: some View {
        VStack(spacing: 0) {
            if let copy = secondCopy {
                line("The old entry was opened again in the Claude app, so this conversation runs twice. Keep typing here and archive the old one.") {
                    if copy.webURL != nil { Button("Show it") { show(copy.url) } }
                }
            } else if clearedShown, let item = record {
                line("This agent has started a new conversation. The earlier one, \"\(item.oldName)\", is not lost.") {
                    Button("Show it") { showEarlier(item.sessionID) }
                    Button("Dismiss") { reminders.dismiss(agent) }
                }
            } else if let item = lastStep {
                line(lastStepText(item)) {
                    Button("Show it") { show(item.url) }.disabled(!item.url.hasPrefix("https://claude.ai/code/"))
                    Button("Done") { reminders.done(agent) }
                }
            } else {
                Color.clear.frame(height: 0)
            }
        }
        // Look again once the first seconds after the move are over.
        .task(id: "\(agent) \(record?.movedAt ?? 0)") {
            let left: Double = (record?.movedAt ?? 0) + MoveReminderLine.settle - Date().timeIntervalSince1970
            if left > 0 { try? await Task.sleep(nanoseconds: UInt64((left + 0.5) * 1_000_000_000)) }
            if !Task.isCancelled { now = Date() }
        }
    }

    private func lastStepText(_ item: MoveRecord) -> String {
        if !item.keep.isEmpty {
            return "Last step: in the Claude app, archive \"\(item.oldName)\". Keep \"\(item.keep)\", that is this one."
        }
        return "Last step: archive the old entry \"\(item.oldName)\" in the Claude app."
    }

    private func line<Buttons: View>(_ text: String, @ViewBuilder _ buttons: () -> Buttons) -> some View {
        let actions: Buttons = buttons()
        return HStack(spacing: Space.sm) {
            // The line limit bounds the height: without it, sizing at a tiny width wraps one letter per line
            // and the whole window content grows past the window.
            Text(text).foregroundStyle(Theme.waiting).lineLimit(3)
                .fixedSize(horizontal: false, vertical: true).help(text)
            actions
            Spacer(minLength: 0)
        }
        .font(.caption)
        .padding(.horizontal, Space.lg)
        .padding(.vertical, Space.xs)
        .background(Theme.panel)
    }

    /// Its row in Elsewhere, else Past conversations searching for it.
    private func showEarlier(_ sessionID: String) {
        if let row = engine.elsewhere.first(where: { $0.sessionID == sessionID }) {
            engine.openElsewhere(row, focus: false)
            engine.reveal(elsewhere: row.id)
            return
        }
        engine.historyQuery = sessionID
        engine.showHistory = true
    }

    /// The stored link is checked again: only a claude.ai conversation is ever opened.
    private func show(_ link: String) {
        guard link.hasPrefix("https://claude.ai/code/"), let url = URL(string: link) else { return }
        NSWorkspace.shared.open(url)
    }
}
