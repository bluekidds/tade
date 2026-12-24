import SwiftUI
import AppKit

/// One past Claude conversation from `tade history --json`.
struct PastSession: Identifiable, Equatable {
    let host: String
    let sessionID: String
    let cwd: String
    let title: String
    let updatedMs: Double
    let alive: Bool
    let liveRef: String
    let inTade: Bool       // true => liveRef is the Tade agent name
    var id: String { host + "/" + sessionID }

    var folder: String {
        let parts = cwd.split(separator: "/").suffix(2)
        return parts.isEmpty ? cwd : parts.joined(separator: "/")
    }
    /// Title, else the project folder (last path component of cwd), else "Conversation <short id>".
    var displayTitle: String {
        if !title.isEmpty { return title }
        let last = (cwd as NSString).lastPathComponent
        if !last.isEmpty && last != "/" { return last }
        return "Conversation " + String(sessionID.prefix(8))
    }
    var hostArg: String? { (host.isEmpty || host == "local" || host == "This Mac") ? nil : host }
    var hostLabel: String { hostArg == nil ? "This Mac" : host }
    var ago: String {
        let s = max(0, Date().timeIntervalSince1970 - updatedMs / 1000)
        if s < 60 { return "just now" }
        if s < 3600 { return "\(Int(s / 60))m ago" }
        if s < 86400 { return "\(Int(s / 3600))h ago" }
        if s < 86400 * 30 { return "\(Int(s / 86400))d ago" }
        return "\(Int(s / (86400 * 30)))mo ago"
    }

    init?(_ d: [String: Any]) {
        guard let sid = d["session_id"] as? String else { return nil }
        sessionID = sid
        host = d["host"] as? String ?? ""
        cwd = d["cwd"] as? String ?? ""
        title = d["title"] as? String ?? ""
        updatedMs = (d["updated_at"] as? NSNumber)?.doubleValue ?? 0
        alive = d["alive"] as? Bool ?? false
        liveRef = d["live_ref"] as? String ?? ""
        inTade = d["in_tade"] as? Bool ?? false
    }
}

enum HistoryCLI {
    static func parse(_ out: String) -> [PastSession]? {
        guard let a = out.firstIndex(of: "{"), let b = out.lastIndex(of: "}"), a < b,
              let obj = try? JSONSerialization.jsonObject(with: Data(out[a...b].utf8)) as? [String: Any],
              let items = obj["items"] as? [[String: Any]] else { return nil }
        return items.compactMap { PastSession($0) }
    }
}

@MainActor
final class HistoryModel: ObservableObject {
    @Published var query = ""
    @Published var items: [PastSession] = []
    @Published var loading = false
    @Published var error = ""
    @Published var busyID: String?
    private var token = 0
    private var debounce: DispatchWorkItem?

    func queryChanged() {
        debounce?.cancel()
        let w = DispatchWorkItem { [weak self] in self?.load() }
        debounce = w
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.3, execute: w)
    }

    func load() {
        token += 1
        let mine = token
        let q = query.trimmingCharacters(in: .whitespaces)
        var args = ["history"]
        if !q.isEmpty { args.append(q) }
        args += q.isEmpty ? ["--limit", "50"] : []
        args.append("--json")
        loading = true
        error = ""
        DispatchQueue.global().async {
            let r = Shell.tade(args)
            DispatchQueue.main.async {
                guard mine == self.token else { return }
                self.loading = false
                if let list = HistoryCLI.parse(r.out) {
                    self.items = list
                } else {
                    self.items = []
                    let t = r.out.trimmingCharacters(in: .whitespacesAndNewlines)
                    self.error = t.isEmpty ? "Could not load past conversations" : t
                }
            }
        }
    }

    func open(_ s: PastSession, engine: Engine, done: @escaping () -> Void) {
        if s.inTade {
            engine.select(s.liveRef, focus: true)
            done()
            return
        }
        var args = ["focus", s.liveRef]
        if let h = s.hostArg { args += ["--host", h] }
        DispatchQueue.global().async {
            let r = Shell.tade(args)
            DispatchQueue.main.async {
                if r.code != 0 { Self.alert("Could not open the window", r.out) }
            }
        }
    }

    func resume(_ s: PastSession, engine: Engine, force: Bool = false, done: @escaping () -> Void) {
        var args = ["history", "resume", s.sessionID]
        if let h = s.hostArg { args += ["--host", h] }
        if force { args.append("--force") }
        busyID = s.id
        DispatchQueue.global().async {
            let r = Shell.tade(args)
            DispatchQueue.main.async {
                self.busyID = nil
                let text = r.out.trimmingCharacters(in: .whitespacesAndNewlines)
                if r.code == 0 {
                    let last = text.split(whereSeparator: \.isNewline).last.map(String.init) ?? ""
                    engine.flash("Resumed → \(last)")
                    if !last.isEmpty { engine.selectWhenAppears(last) }
                    done()
                } else if r.code == 3 {
                    let a = NSAlert()
                    a.messageText = "This conversation may be in use"
                    a.informativeText = text
                    a.addButton(withTitle: "Resume anyway")
                    a.addButton(withTitle: "Cancel")
                    if a.runModal() == .alertFirstButtonReturn {
                        self.resume(s, engine: engine, force: true, done: done)
                    }
                } else {
                    Self.alert("Could not resume", text)
                }
            }
        }
    }

    static func alert(_ title: String, _ text: String) {
        let a = NSAlert()
        a.messageText = title
        a.informativeText = text.trimmingCharacters(in: .whitespacesAndNewlines)
        a.addButton(withTitle: "OK")
        a.runModal()
    }
}

struct HistoryRow: View {
    let s: PastSession
    let busy: Bool
    let action: () -> Void

    private var verb: String { s.alive ? "Open" : "Resume" }

    private var info: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(s.displayTitle).font(.callout).lineLimit(1).truncationMode(.tail)
            HStack(spacing: 6) {
                Text(s.hostLabel)
                Text("·")
                Text(s.folder).help(s.cwd).lineLimit(1).truncationMode(.head)
                Text("·")
                Text(s.ago)
                if s.alive { Text("· running").foregroundStyle(Theme.waiting) }
            }
            .font(.caption).foregroundStyle(.secondary)
        }
    }

    var body: some View {
        HStack(spacing: Space.sm) {
            info
            Spacer(minLength: Space.sm)
            if busy { ProgressView().controlSize(.small) }
            Button(verb, action: action)
                .controlSize(.small)
                .disabled(busy)
                .accessibilityLabel("\(verb) \(s.title)")
        }
        .padding(.vertical, 3)
        .accessibilityElement(children: .contain)
    }
}

struct HistorySheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    @StateObject private var model = HistoryModel()

    private var header: some View {
        HStack {
            Text("Past conversations").font(.title3.weight(.semibold))
            Spacer()
            Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
        }
    }

    @ViewBuilder private var content: some View {
        if model.loading && model.items.isEmpty {
            VStack(spacing: Space.sm) {
                ProgressView().controlSize(.small)
                Text("Loading…").font(.caption).foregroundStyle(.secondary)
            }.frame(maxWidth: .infinity, maxHeight: .infinity)
        } else if !model.error.isEmpty {
            Label(model.error, systemImage: "exclamationmark.triangle.fill")
                .font(.caption).foregroundStyle(Theme.error).textSelection(.enabled)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else if model.items.isEmpty {
            Text("No past conversations").font(.callout).foregroundStyle(.secondary)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            list
        }
    }

    private var list: some View {
        List(model.items) { s in
            HistoryRow(s: s, busy: model.busyID == s.id) { act(s) }
        }
        .listStyle(.inset)
    }

    private func act(_ s: PastSession) {
        if s.alive {
            model.open(s, engine: engine) { dismiss() }
        } else {
            model.resume(s, engine: engine) { dismiss() }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            header
            HStack {
                TextField("Search past conversations", text: $model.query)
                    .textFieldStyle(.roundedBorder)
                if model.loading && !model.items.isEmpty { ProgressView().controlSize(.small) }
            }
            content
        }
        .padding(20)
        .frame(width: 640, height: 480)
        .onAppear { model.load() }
        .onChange(of: model.query) { _ in model.queryChanged() }
    }
}
