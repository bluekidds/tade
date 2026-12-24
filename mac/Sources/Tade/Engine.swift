import Foundation
import SwiftUI
import AppKit
import Darwin

// MARK: - Model (mirrors `tade watch` JSON)

/// Context / token usage of one session (`ctx` in the watch JSON). -1 means unknown; older tade builds omit it.
struct AgentCtx: Codable, Hashable {
    let pct: Double?
    let tokens: Int?
    let window: Int?
    let total: Int?
    let cost: Double?
    let model: String?
    let source: String?
    let weekly: Double?
    let session: Double?
    let costSrc: String?      // claude (statusline, official) | transcript+sub | transcript
    let costPending: Bool?    // transcript cost still being accumulated in the background

    enum CodingKeys: String, CodingKey {
        case pct, tokens, window, total, cost, model, source, weekly, session
        case costSrc = "cost_src"
        case costPending = "cost_pending"
    }

    /// Cost label for the compact sidebar line: "$279", "≈$279" (derived from transcripts), "…" (still computing), nil (unknown).
    var costLabel: String? {
        if let c = costValue {
            let approx = (costSrc ?? "").hasPrefix("transcript")
            return (approx ? "≈$" : "$") + String(Int(c.rounded()))
        }
        return costPending == true ? "…" : nil
    }

    /// 0...100, nil when unknown.
    var percent: Double? {
        guard let p = pct, p >= 0 else { return nil }
        return min(p, 100)
    }
    var costValue: Double? {
        guard let c = cost, c >= 0 else { return nil }
        return c
    }
    var weeklyValue: Double? {
        guard let w = weekly, w >= 0 else { return nil }
        return w
    }
}

struct Agent: Codable, Identifiable, Hashable {
    let name: String
    let agent: String
    let role: String
    let model: String
    let state: String
    let mode: String
    let dir: String
    let project: String
    let host: String
    let ext: Bool
    let owned: Bool?     // remote session created by tade (decode optional; absent = false)
    let pinned: Bool
    let worktree: String?
    let title: String?   // pane title the CLI sets (current task); absent from older tade builds
    let ctx: AgentCtx?   // context usage; absent from older tade builds
    let group: Flex?     // engine-provided project group (optional; falls back to the cwd basename)
    let attention: Flex? // engine-provided "needs you" flag (optional; bool or reason string)

    var ctxPercent: Double? { ctx?.percent }
    /// Linked sessions that tade did not create stay read-only for quick actions; `owned` remote sessions behave like local ones.
    var readOnly: Bool { ext && owned != true }
    /// Internal helper sessions (terminal bridges) never show in the UI.
    var hidden: Bool { name.hasPrefix("_tadeterm_") || displayName.hasPrefix("_tadeterm_") }

    var id: String { name }
    /// The title without surrounding whitespace, nil when empty.
    var titleText: String? {
        guard let t = title?.trimmingCharacters(in: .whitespacesAndNewlines), !t.isEmpty else { return nil }
        return t
    }
    /// Second line of a sidebar row: the task title, falling back to the project.
    var subtitle: String { titleText ?? groupTitle }
    var displayName: String {
        if ext, let i = name.firstIndex(of: "/") { return String(name[name.index(after: i)...]) }
        return name
    }
    var tag: String {
        if ext { return (dir as NSString).lastPathComponent } // linked sessions: show the project folder
        return model.isEmpty ? agent : model
    }
    var needsYou: Bool { state == "waiting" || state == "error" }
    /// Sidebar "Needs you": the engine's `attention` field when present, otherwise waiting/error/needs-input.
    var attn: Bool {
        if let a = attention, a.isSet { return true }
        return needsYou || state == "needs-input"
    }
    /// Project label for grouping: the engine's `group` when present, else the cwd basename.
    var projectLabel: String {
        if let g = group?.text?.trimmingCharacters(in: .whitespacesAndNewlines), !g.isEmpty { return g }
        return groupTitle
    }
    /// Host label: "local" reads as "This Mac".
    var hostLabel: String { host.isEmpty || host == "local" ? "This Mac" : host }
    var groupTitle: String {
        if project.hasSuffix(" · tmux") { return String(project.dropLast(7)).uppercased() + " · PROTECTED" }
        return (project as NSString).lastPathComponent
    }
}

/// One row of `tade hosts inspect --json`.
struct SessionInfo: Codable, Identifiable, Hashable {
    let machine: String
    let name: String
    let session: String
    let window: String
    let command: String
    let agent: String
    let dir: String
    let repo: String
    let project: String
    let remote: String
    let title: String?
    var id: String { name }
}

struct UsageTotals: Codable, Equatable {
    let input: Int
    let output: Int
    let cache_read: Int
    let cache_write: Int
    var all: Int { input + output + cache_read + cache_write }
}

struct UsageReport: Codable {
    let total: UsageTotals
}

struct ReviewLine: Codable {
    let n: Int
    let kind: String
    let text: String
}

struct ReviewFile: Codable {
    let file: String
    let lines: [ReviewLine]?
}

struct ReviewResult: Codable {
    let files: [ReviewFile]?
}

/// A watch field whose JSON type is not fixed (bool, string or number). Never throws, so an unexpected
/// shape can not break the whole snapshot.
struct Flex: Codable, Hashable {
    let flag: Bool?
    let text: String?
    init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if let b = try? c.decode(Bool.self) { flag = b; text = nil }
        else if let s = try? c.decode(String.self) { flag = nil; text = s }
        else if let n = try? c.decode(Double.self) { flag = n != 0; text = nil }
        else { flag = nil; text = nil }
    }
    func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        if let flag { try c.encode(flag) } else if let text { try c.encode(text) } else { try c.encodeNil() }
    }
    /// True only for the engine's attention categories that mean "needs you" (needs_you / needs_input / waiting / error)
    /// or a true flag. "working", "idle", "done", "none" and unknown values are not set.
    var isSet: Bool {
        if let flag { return flag }
        guard let raw = text else { return false }
        let t = raw.trimmingCharacters(in: .whitespaces).lowercased().replacingOccurrences(of: "-", with: "_")
        return ["needs_you", "needs_input", "waiting", "error", "true", "yes", "1"].contains(t)
    }
}

/// Optional `budget` object of the watch JSON (shape not fixed yet): decodes whatever of
/// pct / spent / limit is there; a bare number is read as the percentage.
struct BudgetInfo: Codable, Equatable {
    let pct: Double?
    let spent: Double?
    let limit: Double?
    enum CodingKeys: String, CodingKey { case pct, spent, limit }
    init(from decoder: Decoder) throws {
        if let c = try? decoder.container(keyedBy: CodingKeys.self) {
            var p = try? c.decode(Double.self, forKey: .pct)
            let s = try? c.decode(Double.self, forKey: .spent)
            let l = try? c.decode(Double.self, forKey: .limit)
            if p == nil, let s, let l, l > 0 { p = s / l * 100 }
            pct = p; spent = s; limit = l
        } else if let c = try? decoder.singleValueContainer(), let d = try? c.decode(Double.self) {
            pct = d; spent = nil; limit = nil
        } else { pct = nil; spent = nil; limit = nil }
    }
    /// 0...100+, nil when unknown.
    var percent: Double? { pct.flatMap { $0 >= 0 ? $0 : nil } }
}

/// A Claude session running outside tmux (AC-PROTECT). Decoded tolerantly: any missing field gets a safe default.
struct LooseSession: Codable, Equatable, Identifiable {
    let ref: String
    let host: String
    let name: String
    let status: String
    let entrypoint: String
    let risk: String
    let alive: Bool
    let isSelf: Bool
    var id: String { ref }
    var ended: Bool { risk == "ended" }

    enum CodingKeys: String, CodingKey { case ref, host, name, status, entrypoint, risk, alive, isSelf = "self" }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: CodingKeys.self)
        ref = (try? c.decode(String.self, forKey: .ref)) ?? ""
        host = (try? c.decode(String.self, forKey: .host)) ?? ""
        name = (try? c.decode(String.self, forKey: .name)) ?? ""
        status = (try? c.decode(String.self, forKey: .status)) ?? ""
        entrypoint = (try? c.decode(String.self, forKey: .entrypoint)) ?? ""
        risk = (try? c.decode(String.self, forKey: .risk)) ?? ""
        alive = (try? c.decode(Bool.self, forKey: .alive)) ?? true
        isSelf = (try? c.decode(Bool.self, forKey: .isSelf)) ?? false
    }
}

/// A session started from Claude (AC-RC: projects, phone, web). Decoded tolerantly.
struct RemoteSession: Codable, Equatable, Identifiable {
    let ref: String
    let host: String
    let sessionID: String
    let bridgeID: String
    let url: String
    let cwd: String
    let name: String
    let status: String
    /// With status "waiting": what it waits for, e.g. "permission prompt".
    let waitingFor: String
    /// What hosts it, e.g. "claude-desktop".
    let entrypoint: String
    /// The session file's own state word; `status` may be corrected from the conversation (AC-RCTERM).
    let fileStatus: String
    /// Started by a Claude project; nil = the engine could not tell (AC-ONEROW).
    let project: Bool?
    /// The agent that already runs this conversation; "" for almost every row (AC-ONEROW).
    let copyOf: String
    var id: String { bridgeID }

    var hostName: String { host == "local" || host.isEmpty ? "This Mac" : host }
    var folder: String { (cwd as NSString).lastPathComponent }
    var shownName: String { name.isEmpty ? ref : name }
    /// State name understood by StateIcon.
    var iconState: String {
        if status == "waiting" { return "waiting" }
        return status == "busy" ? "working" : "idle"
    }
    var statusWord: String {
        if !copyOf.isEmpty { return "Second copy" }
        if status == "waiting" { return "Waiting for you" }
        if status == "busy" { return "Working" }
        if status == "shell" { return "Background task" }
        return "Idle"
    }

    func matches(_ query: String) -> Bool {
        let q: String = query.trimmingCharacters(in: .whitespaces).lowercased()
        if q.isEmpty { return true }
        let fields: [String] = [shownName, host, hostName, folder]
        return fields.contains { (f: String) -> Bool in f.lowercased().contains(q) }
    }

    enum CodingKeys: String, CodingKey {
        case ref, host, url, cwd, name, status, entrypoint, project
        case copyOf = "copy_of"
        case sessionID = "session_id", bridgeID = "bridge_id", waitingFor = "waiting_for", fileStatus = "file_status"
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: CodingKeys.self)
        ref = (try? c.decode(String.self, forKey: .ref)) ?? ""
        host = (try? c.decode(String.self, forKey: .host)) ?? ""
        bridgeID = (try? c.decode(String.self, forKey: .bridgeID)) ?? ""
        url = (try? c.decode(String.self, forKey: .url)) ?? ""
        cwd = (try? c.decode(String.self, forKey: .cwd)) ?? ""
        name = (try? c.decode(String.self, forKey: .name)) ?? ""
        status = (try? c.decode(String.self, forKey: .status)) ?? ""
        waitingFor = (try? c.decode(String.self, forKey: .waitingFor)) ?? ""
        sessionID = (try? c.decode(String.self, forKey: .sessionID)) ?? ""
        entrypoint = (try? c.decode(String.self, forKey: .entrypoint)) ?? ""
        fileStatus = (try? c.decode(String.self, forKey: .fileStatus)) ?? ""
        project = try? c.decode(Bool.self, forKey: .project)
        copyOf = (try? c.decode(String.self, forKey: .copyOf)) ?? ""
    }
}

struct Snapshot: Codable {
    let server: Bool
    let agents: [Agent]?
    let inbox: Int
    let budget: BudgetInfo?
    let loose: [LooseSession]?
    let remote: [RemoteSession]?

    enum CodingKeys: String, CodingKey { case server, agents, inbox, budget, loose, remote }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: CodingKeys.self)
        server = try c.decode(Bool.self, forKey: .server)
        agents = try c.decodeIfPresent([Agent].self, forKey: .agents)
        inbox = try c.decode(Int.self, forKey: .inbox)
        budget = try c.decodeIfPresent(BudgetInfo.self, forKey: .budget)
        loose = try? c.decodeIfPresent([LooseSession].self, forKey: .loose)
        remote = try? c.decodeIfPresent([RemoteSession].self, forKey: .remote)
    }
}

// MARK: - Shell helpers (no actor isolation: safe to call from background queues)

enum Shell {
    static let environment: [String: String] = {
        var e = ProcessInfo.processInfo.environment
        let home = NSHomeDirectory()
        let extra = ["\(home)/.local/bin", "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"]
        e["PATH"] = (extra + [(e["PATH"] ?? "")]).joined(separator: ":")
        if e["LANG"] == nil { e["LANG"] = "en_US.UTF-8" }
        e.removeValue(forKey: "TMUX")
        return e
    }()

    static let tadePath: String = {
        let home = NSHomeDirectory()
        for p in ["\(home)/.local/bin/tade", "/usr/local/bin/tade", "/opt/homebrew/bin/tade"] {
            if FileManager.default.isExecutableFile(atPath: p) { return p }
        }
        return "/usr/local/bin/tade"
    }()

    @discardableResult
    static func tade(_ args: [String]) -> (code: Int32, out: String) {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: tadePath)
        p.arguments = args
        p.environment = environment
        let pipe = Pipe()
        p.standardOutput = pipe
        p.standardError = pipe
        do { try p.run() } catch { return (127, "cannot run \(tadePath): \(error.localizedDescription)") }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        return (p.terminationStatus, String(decoding: data, as: UTF8.self))
    }
}

/// Hands freed malloc pages back to the OS (large one-off blocks stay dirty otherwise). `run()` is debounced to once per 30 s.
/// `soon()` schedules a forced relief ~3 s after sidebar data last changed (at most one per 10 s); launch sweeps cover startup.
enum MemRelief {
    private static let q = DispatchQueue(label: "tade.memrelief", qos: .utility)
    private static var last = Date.distantPast
    // Main-thread only: pending trailing relief and the time the last `soon()` relief fired.
    private static var pending: DispatchWorkItem?
    private static var lastSoon = Date.distantPast
    /// Forced reliefs after launch: a big one-off startup allocation (MALLOC_LARGE, ~22 MB) is freed some seconds after
    /// the first snapshot but stays dirty until a relief runs after that point, so sweep several times.
    static func scheduleLaunchSweeps() {
        for s in [5.0, 12, 20, 30, 45, 60, 120, 180] {
            DispatchQueue.main.asyncAfter(deadline: .now() + s) { run(force: true) }
        }
    }
    /// Trailing relief ~3 s after the latest call; never more than one forced relief per 10 s (late ones are deferred, not dropped).
    static func soon() {
        pending?.cancel()
        let item = DispatchWorkItem {
            pending = nil
            let wait = 10 - Date().timeIntervalSince(lastSoon)
            if wait > 0 { reschedule(after: wait); return }
            lastSoon = Date()
            run(force: true)
        }
        pending = item
        DispatchQueue.main.asyncAfter(deadline: .now() + 3, execute: item)
    }
    private static func reschedule(after delay: TimeInterval) {
        let item = DispatchWorkItem {
            pending = nil
            lastSoon = Date()
            run(force: true)
        }
        pending = item
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: item)
    }
    static func run(force: Bool = false) {
        q.async {
            let now = Date()
            guard force || now.timeIntervalSince(last) >= 30 else { return }
            last = now
            _ = malloc_zone_pressure_relief(nil, 0)
        }
    }
}

/// Line buffer for the watch stream (a class so the readability handler can mutate it).
final class LineBuffer {
    var data = Data()
    var last: Data?
}

/// The sidebar-relevant projection of an Agent: the engine republishes `agents` only when one of these changes.
/// Cost is rounded to cents and context to whole percent so tiny drifts do not redraw the UI.
struct AgentSig: Equatable {
    let name, agent, role, model, state, mode, dir, project, host: String
    let title: String?
    let ext, pinned: Bool
    let owned: Bool?
    let group: Flex?
    let attention: Flex?
    let pct: Int?
    let cents: Int?
    let worktree: String?

    init(_ a: Agent) {
        name = a.name; agent = a.agent; role = a.role; model = a.model; state = a.state
        mode = a.mode; dir = a.dir; project = a.project; host = a.host
        title = a.title; ext = a.ext; owned = a.owned; pinned = a.pinned
        group = a.group; attention = a.attention; worktree = a.worktree
        pct = a.ctxPercent.map { Int($0.rounded()) }
        cents = a.ctx?.costValue.map { Int(($0 * 100).rounded()) }
    }
}

// MARK: - Engine

/// For screenshot/QA runs only. Reads TADE_DEBUG_OPEN (new|history|wall|palette|help|link|headless|message)
/// and TADE_DEBUG_SELECT (agent name) from the environment. Does nothing when the variables are unset.
enum DebugLaunch {
    private static let env = ProcessInfo.processInfo.environment
    static let open: String? = env["TADE_DEBUG_OPEN"]
    static let select: String? = env["TADE_DEBUG_SELECT"].flatMap { $0.isEmpty ? nil : $0 }
    /// Onboarding help auto-show is suppressed whenever TADE_DEBUG_OPEN is set, unless it is "help".
    static var allowsOnboarding: Bool { open == nil || open == "help" }
}

final class Engine: ObservableObject {
    @Published var agents: [Agent] = []
    @Published var server = false
    @Published var inbox = 0
    @Published var budget: BudgetInfo?
    /// Claude sessions outside tmux (AC-PROTECT); published only when the visible set changes.
    @Published var loose: [LooseSession] = []
    /// Sessions started from Claude (AC-RC); published only when they change.
    @Published var remote: [RemoteSession] = []
    /// False until the first snapshot arrives (drives the loading state).
    @Published var loaded = false
    @Published var selection: String? {
        didSet {
            if selection != nil && selectedRemote != nil { selectedRemote = nil }
            if let n = selection, n != oldValue { refreshPrompt(n) }
        }
    }
    /// Bridge ids of "From Claude" sessions with a move to Tade running (AC-RCTERM, AC-ONEROW).
    @Published var takingOver: Set<String> = []
    /// The "From Claude" session shown in the detail area (AC-RCTERM). Exclusive with `selection`.
    /// Holds the last known row, so a session that leaves the list stays readable.
    @Published var selectedRemote: RemoteSession? {
        didSet { if selectedRemote != nil && selection != nil { selection = nil } }
    }
    /// Last prompt read from each agent that needs you (fetched once per transition / selection, never polled).
    @Published var prompts: [String: PromptInfo] = [:]
    /// Sidebar filters (AC40.4/5), persisted.
    @Published var statusFilter = StatusFilter(rawValue: UserDefaults.standard.string(forKey: "statusFilter") ?? "") ?? .all {
        didSet { UserDefaults.standard.set(statusFilter.rawValue, forKey: "statusFilter") }
    }
    @Published var hideIdle = UserDefaults.standard.bool(forKey: "hideIdle") {
        didSet { UserDefaults.standard.set(hideIdle, forKey: "hideIdle") }
    }
    /// "comfortable" | "compact"
    @Published var density = UserDefaults.standard.string(forKey: "sidebarDensity") ?? "comfortable" {
        didSet { UserDefaults.standard.set(density, forKey: "sidebarDensity") }
    }
    /// ⌘J / reply-and-advance ask the terminal to take keyboard focus: `focusPending` is read once by the terminal view
    /// that mounts for the new selection; `focusToken` wakes an already-mounted terminal.
    @Published var focusToken = 0
    var focusPending = false
    @Published var toast: String?
    @Published var toastIsError = false
    @Published var showNew = false
    /// Set by "New agent here" on a group; the New Agent sheet reads and clears it. host "" = This Mac.
    var newPrefill: (host: String, dir: String)?
    /// Sidebar project filter: a project group key ("<host label>/<project>"), shown as a removable chip.
    @Published var projectFilter: String?
    /// Name printed by `tade new`; selected + focused as soon as an agent with that name (or "<host>/<name>") appears.
    private var pendingSelect: String?
    func selectWhenAppears(_ name: String) {
        pendingSelect = name
        if !trySelectPending() {
            DispatchQueue.main.asyncAfter(deadline: .now() + 20) { [weak self] in
                if self?.pendingSelect == name { self?.pendingSelect = nil }
            }
        }
    }
    @discardableResult private func trySelectPending() -> Bool {
        guard let n = pendingSelect,
              let a = agents.first(where: { $0.name == n || $0.name.hasSuffix("/" + n) }) else { return false }
        pendingSelect = nil
        select(a.name, focus: true)
        return true
    }
    func openNew(host: String? = nil, dir: String? = nil) {
        newPrefill = (host ?? "", dir ?? "")
        showNew = true
    }
    @Published var showHeadless = false
    @Published var showLink = false
    @Published var showHelp = false
    @Published var showWall = false { didSet { if !showWall { MemRelief.run() } } }
    @Published var showPalette = false
    @Published var showHistory = false
    @Published var showMessage = false
    @Published var usage: UsageTotals?
    @Published var notifyEnabled: Bool = (UserDefaults.standard.object(forKey: "notify") as? Bool) ?? true {
        didSet { UserDefaults.standard.set(notifyEnabled, forKey: "notify") }
    }
    @Published var hosts: [String] = []
    /// Sidebar order: busiest context window first.
    @Published var sortByContext = UserDefaults.standard.bool(forKey: "sortByContext") {
        didSet { UserDefaults.standard.set(sortByContext, forKey: "sortByContext") }
    }
    @Published var showAll = UserDefaults.standard.bool(forKey: "showAll") {
        didSet {
            UserDefaults.standard.set(showAll, forKey: "showAll")
            watch?.terminate() // restarts with the new flag
        }
    }

    /// True while the live terminal is unmounted (app in the background for a while, or window hidden/minimized).
    @Published var terminalPaused = false

    private static let tsKey = Data(",\"ts\":".utf8)
    private static let decoder = JSONDecoder() // used only from the watch readability handler (serial)

    private var watch: Process?
    private var watchIn: FileHandle?
    private var pauseWork: DispatchWorkItem?
    private var sigs: [AgentSig] = []
    private var agentsRev = 0
    private var cachedTree: AgentTree?
    private var cachedTreeKey: (rev: Int, query: String, sort: Bool, filter: StatusFilter, hide: Bool, project: String?)?
    private var promptState: [String: String] = [:]   // agent → state signature the cached prompt belongs to
    private let promptQ = DispatchQueue(label: "tade.prompt", qos: .userInitiated)
    private var usageTimer: Timer?
    private var appActive = true
    private var obs: [NSObjectProtocol] = []
    private var lastStates: [String: String] = [:]
    private var remoteStates: [String: String] = [:]  // bridge id → status in the previous snapshot
    private var seeded = false
    private var ctxHigh = Set<String>() // agents currently above 80% context (alert once per crossing)

    init() {
        Notifier.shared.onSelect = { [weak self] name in
            self?.selection = name
            NSApp.activate(ignoringOtherApps: true)
            NSApp.windows.first { $0.canBecomeMain }?.makeKeyAndOrderFront(nil)
        }
        Notifier.shared.onSelectRemote = { [weak self] id in
            if let r = self?.remote.first(where: { $0.bridgeID == id }) { self?.selectedRemote = r }
            NSApp.activate(ignoringOtherApps: true)
            NSApp.windows.first { $0.canBecomeMain }?.makeKeyAndOrderFront(nil)
        }
        Notifier.shared.start()
        MemRelief.scheduleLaunchSweeps()
        refreshUsage()
        appActive = NSApp?.isActive ?? true
        startUsageTimer()
        let nc = NotificationCenter.default
        obs.append(nc.addObserver(forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main) { [weak self] _ in
            self?.setActive(true)
        })
        obs.append(nc.addObserver(forName: NSApplication.didResignActiveNotification, object: nil, queue: .main) { [weak self] _ in
            self?.setActive(false)
            MemRelief.run()
        })
        obs.append(nc.addObserver(forName: NSWindow.didChangeOcclusionStateNotification, object: nil, queue: .main) { [weak self] n in
            guard let self, let w = n.object as? NSWindow, w.canBecomeMain else { return }
            if w.occlusionState.contains(.visible) { if self.appActive { self.resumeTerminal() } } else { self.schedulePause(after: 10); MemRelief.run() }
        })
        obs.append(nc.addObserver(forName: NSWindow.didMiniaturizeNotification, object: nil, queue: .main) { [weak self] _ in
            self?.schedulePause(after: 10)
            MemRelief.run()
        })
        obs.append(nc.addObserver(forName: NSWindow.didDeminiaturizeNotification, object: nil, queue: .main) { [weak self] _ in
            if self?.appActive == true { self?.resumeTerminal() }
        })
        DispatchQueue.global().async {
            Shell.tade(["up"])
            DispatchQueue.main.async { self.startWatch() }
        }
        loadHosts()
        if !UserDefaults.standard.bool(forKey: "onboarded") && DebugLaunch.allowsOnboarding {
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.6) { self.showHelp = true }
        }
        if let n = DebugLaunch.select { pendingSelect = n }
        if let o = DebugLaunch.open {
            DispatchQueue.main.asyncAfter(deadline: .now() + 2.5) { [weak self] in self?.debugOpen(o) }
        }
    }

    private func debugOpen(_ what: String) {
        switch what {
        case "new": showNew = true
        case "history": showHistory = true
        case "wall": showWall = true
        case "palette": showPalette = true
        case "help": showHelp = true
        case "link": showLink = true
        case "headless": showHeadless = true
        case "message": showMessage = true
        default: break
        }
    }

    /// Idle-cost control: 2 s watch + usage polling while active, 10 s watch and no usage polling while in the background.
    private func setActive(_ on: Bool) {
        appActive = on
        sendWatch("interval \(on ? 2 : 10)\n")
        if on { refreshUsage(); startUsageTimer(); resumeTerminal() } else {
            usageTimer?.invalidate(); usageTimer = nil
            schedulePause(after: 60)
        }
    }

    /// Unmount the live terminal (kills its `tade term` client + SwiftTerm buffers) after a delay in the background.
    private func schedulePause(after s: Double) {
        pauseWork?.cancel()
        let w = DispatchWorkItem { [weak self] in
            self?.terminalPaused = true
            DispatchQueue.main.asyncAfter(deadline: .now() + 1) { MemRelief.run() }
        }
        pauseWork = w
        DispatchQueue.main.asyncAfter(deadline: .now() + s, execute: w)
    }

    func resumeTerminal() {
        pauseWork?.cancel(); pauseWork = nil
        if terminalPaused { terminalPaused = false }
    }

    /// Sidebar tree, recomputed only when the agent list, the query or the sort mode changed.
    func tree(query: String) -> AgentTree {
        if let t = cachedTree, let k = cachedTreeKey, k.rev == agentsRev, k.query == query, k.sort == sortByContext,
           k.filter == statusFilter, k.hide == hideIdle, k.project == projectFilter { return t }
        let t = AgentTree(agents: agents, query: query, sortByContext: sortByContext, filter: statusFilter, hideIdle: hideIdle, project: projectFilter)
        cachedTree = t
        cachedTreeKey = (agentsRev, query, sortByContext, statusFilter, hideIdle, projectFilter)
        return t
    }

    private func startUsageTimer() {
        usageTimer?.invalidate()
        usageTimer = Timer.scheduledTimer(withTimeInterval: 300, repeats: true) { [weak self] _ in
            self?.refreshUsage()
        }
        usageTimer?.tolerance = 30
    }

    private func sendWatch(_ cmd: String) {
        if let d = cmd.data(using: .utf8) { try? watchIn?.write(contentsOf: d) }
    }

    var selected: Agent? { agents.first { $0.name == selection } }
    var waiting: [Agent] { agents.filter { $0.needsYou } }
    var workingCount: Int { agents.filter { $0.state == "working" }.count }

    // MARK: watch stream

    func startWatch() {
        seeded = false // a restarted stream must not alert for what already existed
        remoteStates = [:]
        let p = Process()
        p.executableURL = URL(fileURLWithPath: Shell.tadePath)
        p.arguments = (showAll ? ["watch", "--all"] : ["watch"]) + ["--interval", appActive ? "2" : "10"]
        let inPipe = Pipe()
        p.standardInput = inPipe
        watchIn = inPipe.fileHandleForWriting

        p.environment = Shell.environment
        let pipe = Pipe()
        p.standardOutput = pipe
        p.standardError = FileHandle.nullDevice
        let buf = LineBuffer()
        let rh = pipe.fileHandleForReading
        rh.readabilityHandler = { [weak self] h in
            let d = h.availableData
            if d.isEmpty { h.readabilityHandler = nil; return } // EOF: stop the handler spinning
            buf.data.append(d)
            while let nl = buf.data.firstIndex(of: 0x0A) {
                // The Go side encodes keys sorted, "ts" last: compare everything before it and skip decoding when unchanged.
                // `line`/`body` are slices (no copy); only a changed body is copied into buf.last.
                let line = buf.data[buf.data.startIndex..<nl]
                let end = buf.data.range(of: Engine.tsKey, options: .backwards, in: buf.data.startIndex..<nl)?.lowerBound ?? nl
                let body = buf.data[buf.data.startIndex..<end]
                if let last = buf.last, last == body {
                    buf.data.removeSubrange(buf.data.startIndex...nl)
                    continue
                }
                buf.last = Data(body)
                let snap = try? Engine.decoder.decode(Snapshot.self, from: line)
                buf.data.removeSubrange(buf.data.startIndex...nl)
                if let snap { DispatchQueue.main.async { self?.apply(snap) } }
            }
        }
        p.terminationHandler = { [weak self] proc in
            rh.readabilityHandler = nil
            try? rh.close()
            DispatchQueue.main.async {
                guard let self else { return }
                if self.watch === proc {
                    try? self.watchIn?.close()
                    self.watchIn = nil
                    self.watch = nil
                }
                DispatchQueue.main.asyncAfter(deadline: .now() + 2) { [weak self] in self?.startWatch() }
            }
        }
        do { try p.run(); watch = p } catch { flash("Cannot start tade: \(error.localizedDescription)", error: true) }
    }

    private func apply(_ s: Snapshot) {
        if server != s.server { server = s.server }
        if inbox != s.inbox { inbox = s.inbox }
        if s.budget != budget { budget = s.budget }
        let nextLoose = (s.loose ?? []).filter { !$0.ref.isEmpty }
        if nextLoose != loose { loose = nextLoose; MemRelief.soon() }
        let nextRemote: [RemoteSession] = (s.remote ?? []).filter { !$0.bridgeID.isEmpty }
        if nextRemote != remote { remote = nextRemote; MemRelief.soon() }
        if let sel = selectedRemote, let fresh = nextRemote.first(where: { $0.bridgeID == sel.bridgeID }), fresh != sel {
            selectedRemote = fresh
        }
        notifyRemote(nextRemote)
        if !loaded { loaded = true }
        let next = (s.agents ?? []).filter { !$0.hidden }
        notifyTransitions(next)
        syncPrompts(next)
        let nextSigs = next.map(AgentSig.init)
        if nextSigs != sigs {
            sigs = nextSigs
            MemRelief.soon()
            agentsRev += 1
            agents = next
            if pendingSelect != nil { trySelectPending() }
        }
    }

    /// One alert per transition into waiting/done/error (compares with the previous snapshot).
    private func notifyTransitions(_ next: [Agent]) {
        var states: [String: String] = [:]
        for a in next { states[a.name] = a.state }
        if seeded {
            for a in next where a.state != lastStates[a.name] && (a.state == "waiting" || a.state == "error") {
                Engine.announce(a.state == "waiting" ? "\(a.displayName) needs you" : "\(a.displayName) hit an error")
            }
        }
        if seeded && notifyEnabled {
            for a in next where a.state != lastStates[a.name] {
                guard ["waiting", "done", "error"].contains(a.state) else { continue }
                if NSApp.isActive && selection == a.name { continue } // already looking at it
                let title: String
                switch a.state {
                case "waiting": title = "\(a.displayName) needs you"
                case "error": title = "\(a.displayName) hit an error"
                default: title = "\(a.displayName) finished"
                }
                Notifier.shared.post(title: title, body: a.groupTitle, agent: a.name)
            }
        }
        notifyContext(next)
        lastStates = states
        seeded = true
    }

    /// One alert when a listed session started from Claude turns waiting. A session that is already waiting when it
    /// is first seen (at launch, or a host that answers later) does not alert.
    private func notifyRemote(_ next: [RemoteSession]) {
        var states: [String: String] = [:]
        for r in next {
            states[r.bridgeID] = r.status
            guard r.status == "waiting", let before = remoteStates[r.bridgeID], before != "waiting" else { continue }
            let title: String = "\(r.shownName) needs you"
            Engine.announce(title)
            let watching: Bool = NSApp.isActive && selectedRemote?.bridgeID == r.bridgeID
            if notifyEnabled && !watching {
                Notifier.shared.postRemote(title: title, body: r.hostName + " · " + r.folder, bridgeID: r.bridgeID)
            }
        }
        remoteStates = states
    }

    /// One alert each time an agent's context crosses 80% (re-armed after it drops below 75%).
    private func notifyContext(_ next: [Agent]) {
        var live = Set<String>()
        for a in next {
            live.insert(a.name)
            guard let pct = a.ctxPercent else { continue }
            if pct > 80 {
                if !ctxHigh.contains(a.name) {
                    ctxHigh.insert(a.name)
                    if seeded && notifyEnabled && !(NSApp.isActive && selection == a.name) {
                        Notifier.shared.post(title: "\(a.displayName) context \(Int(pct.rounded()))%",
                                             body: "Context is nearly full: compact it or start a fresh session",
                                             agent: a.name)
                    }
                }
            } else if pct < 75 {
                ctxHigh.remove(a.name)
            }
        }
        ctxHigh = ctxHigh.intersection(live)
    }

    // MARK: usage (F7)

    func refreshUsage() {
        DispatchQueue.global().async {
            let r = Shell.tade(["usage", "--json", "--summary"])
            var totals: UsageTotals?
            if r.code == 0, let d = r.out.data(using: .utf8),
               let rep = try? JSONDecoder().decode(UsageReport.self, from: d) { totals = rep.total }
            // `tade usage` takes ~30 s at launch and frees a ~22 MB buffer; a plain run() is throttled by the launch sweeps, so use the forced trailing relief.
            DispatchQueue.main.async { self.usage = totals; MemRelief.soon() }
        }
    }

    // MARK: prompts + VoiceOver (AC40)

    /// VoiceOver announcement (the equivalent of aria-live). Main thread.
    static func announce(_ text: String) {
        guard let app = NSApp else { return }
        NSAccessibility.post(element: app, notification: .announcementRequested,
                             userInfo: [.announcement: text, .priority: NSAccessibilityPriorityLevel.high.rawValue])
    }

    /// Read the prompt of every agent that just started needing you (one `tade capture --lines 6` each, serial queue).
    /// Nothing is polled: an agent is read again only when its state/attention changes, when it is selected, or after a reply.
    private func syncPrompts(_ next: [Agent]) {
        var live = Set<String>()
        for a in next where a.attn {
            live.insert(a.name)
            let sig = a.state + "|" + (a.attention?.text ?? (a.attention?.flag == true ? "1" : ""))
            if promptState[a.name] != sig {
                promptState[a.name] = sig
                fetchPrompt(a.name)
            }
        }
        for k in Array(promptState.keys) where !live.contains(k) { promptState[k] = nil }
        for k in Array(prompts.keys) where !live.contains(k) { prompts[k] = nil }
    }

    func refreshPrompt(_ name: String) {
        guard let a = agents.first(where: { $0.name == name }), a.attn else { return }
        fetchPrompt(name)
    }

    private func fetchPrompt(_ name: String) {
        promptQ.async { [weak self] in
            let r = Shell.tade(["capture", name, "--lines", "6"])
            guard r.code == 0 else { return }
            let info = PromptParser.parse(r.out)
            DispatchQueue.main.async {
                guard let self, self.prompts[name] != info else { return }
                self.prompts[name] = info
            }
        }
    }

    /// Select an agent; with `focus` its terminal takes the keyboard as soon as it is mounted.
    func select(_ name: String, focus: Bool) {
        if focus { focusPending = true; focusToken += 1; resumeTerminal() }
        selection = name
    }

    // MARK: actions

    func run(_ args: [String], ok: String? = nil) {
        DispatchQueue.global().async {
            let r = Shell.tade(args)
            DispatchQueue.main.async {
                if r.code != 0 {
                    self.flash(r.out.trimmingCharacters(in: .whitespacesAndNewlines), error: true)
                } else if let ok { self.flash(ok) }
            }
        }
    }

    func runCapture(_ args: [String], done: @escaping (String) -> Void) {
        DispatchQueue.global().async {
            let r = Shell.tade(args)
            DispatchQueue.main.async { done(r.out) }
        }
    }

    /// Like runCapture but also reports success.
    func runResult(_ args: [String], done: @escaping (Bool, String) -> Void) {
        DispatchQueue.global().async {
            let r = Shell.tade(args)
            DispatchQueue.main.async { done(r.code == 0, r.out) }
        }
    }

    /// Folder of the first agent in a project group (for "New agent here").
    func folder(ofProject key: String) -> (host: String, dir: String)? {
        guard let a = agents.first(where: { $0.hostLabel + "/" + $0.projectLabel == key }) else { return nil }
        let wt = a.worktree.map { _ in a.dir } ?? a.dir
        return (a.hostLabel == "This Mac" ? "" : a.hostLabel, wt)
    }

    func loadHosts() {
        runCapture(["hosts"]) { out in
            self.hosts = out.split(separator: "\n")
                .filter { $0.hasPrefix("  ") }
                .map { $0.trimmingCharacters(in: .whitespaces) }
        }
    }

    func flash(_ s: String, error: Bool = false, seconds: Double = 4) {
        toast = s
        toastIsError = error
        Engine.announce(s)
        DispatchQueue.main.asyncAfter(deadline: .now() + seconds) { [weak self] in
            if self?.toast == s { self?.toast = nil }
        }
    }

    func type(_ text: String, into a: Agent) { run(["type", a.name, text], ok: "Sent to \(a.displayName)") }
    func message(_ text: String, to a: Agent) { run(["send", a.name, text], ok: "Message → \(a.displayName)") }
    func key(_ k: String, to a: Agent) { run(["key", a.name, k]) }
    func kill(_ a: Agent) { run(["kill", a.name], ok: "Stopped \(a.displayName)") }
    func pin(_ a: Agent) { run(["pin", a.name]) }

    func openInTerminal(_ a: Agent) {
        let cmd = "\(Shell.tadePath) show '\(a.name)' --focus; exec \(Shell.tadePath)"
        let src = "tell application \"Terminal\"\nactivate\ndo script \"\(cmd.replacingOccurrences(of: "\"", with: "\\\""))\"\nend tell"
        var err: NSDictionary?
        NSAppleScript(source: src)?.executeAndReturnError(&err)
        if let err { flash("Terminal: \(err)", error: true) }
    }
}
