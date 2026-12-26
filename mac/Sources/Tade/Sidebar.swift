import SwiftUI
import AppKit

// MARK: - Design tokens (AC38): one spacing scale, SF Symbols only, system fonts (SF Pro UI, SF Mono terminal)

enum Space {
    static let xs: CGFloat = 4
    static let sm: CGFloat = 8
    static let md: CGFloat = 12
    static let lg: CGFloat = 16
    static let xl: CGFloat = 24
}

/// Colour of an agent state; the same mapping everywhere (sidebar, header, wall).
func stateColor(_ s: String) -> Color {
    switch s {
    case "working": return Theme.working
    case "waiting", "needs-input": return Theme.waiting
    case "done": return Theme.run
    case "error": return Theme.error
    default: return Theme.muted
    }
}

/// SF Symbol per CLI kind (claude, codex, …). Colour is never the only signal: the label stays next to it.
func kindSymbol(_ kind: String) -> String {
    switch kind {
    case "claude": return "sparkle"
    case "codex": return "chevron.left.forwardslash.chevron.right"
    case "grok": return "bolt.horizontal"
    case "agy", "gemini": return "diamond"
    case "muse": return "music.note"
    default: return "terminal"
    }
}

// MARK: - Grouping (host → project), computed from the watch fields; `group`/`attention` win when the engine sends them

/// "1 needs you", "2 need you", "0 need you".
func needYou(_ n: Int) -> String {
    n == 1 ? "1 needs you" : "\(n) need you"
}

/// Counts for one set of agents; drives "mini · 12 · 3 waiting".
struct Tally {
    var count = 0
    var needs = 0
    var working = 0
    var errors = 0
    var idle = 0
    init(_ agents: [Agent]) {
        for a in agents {
            count += 1
            if a.isIdle { idle += 1 }
            if a.state == "error" { errors += 1 }
            if a.attn { needs += 1 }
            if a.state == "working" { working += 1 }
        }
    }
    var worstColor: Color {
        if errors > 0 { return Theme.error }
        if needs > 0 { return Theme.waiting }
        if working > 0 { return Theme.working }
        return Theme.muted
    }
}

struct ProjectGroup: Identifiable {
    let key: String
    let title: String
    let all: [Agent]    // every agent of the project (for the counts)
    let rest: [Agent]   // every member, listed in the group even when also shown in Needs you / Pinned
    var id: String { key }
}

struct HostGroup: Identifiable {
    let key: String
    let title: String
    let all: [Agent]
    let projects: [ProjectGroup]
    var id: String { key }
}

struct AgentTree {
    let attention: [Agent]
    let pinned: [Agent]
    let hosts: [HostGroup]
    let matched: Int

    /// Errors first, then everything else that needs a human; the engine's order breaks ties.
    static func sortAttention(_ list: [Agent]) -> [Agent] {
        list.enumerated().sorted { l, r in
            let le = l.element.state == "error", re = r.element.state == "error"
            return le == re ? l.offset < r.offset : le
        }.map { $0.element }
    }

    static func matches(_ a: Agent, _ q: String) -> Bool {
        if q.isEmpty { return true }
        let hay = [a.name, a.agent, a.model, a.role, a.projectLabel, a.hostLabel, a.titleText ?? "", a.folder].joined(separator: " ").lowercased()
        return hay.contains(q)
    }

    init(agents: [Agent], query: String, sortByContext: Bool, filter: StatusFilter = .all, hideIdle: Bool = false, project: String? = nil) {
        let q = query.trimmingCharacters(in: .whitespaces).lowercased()
        let list = agents.filter { AgentTree.matches($0, q) && filter.accepts($0) && !(hideIdle && $0.isIdle) && (project == nil || $0.hostLabel + "/" + $0.projectLabel == project) }
        matched = list.count

        func ordered(_ l: [Agent]) -> [Agent] {
            guard sortByContext else { return l }
            return l.enumerated().sorted { a, b in
                let lp = a.element.ctxPercent ?? -1, rp = b.element.ctxPercent ?? -1
                return lp == rp ? a.offset < b.offset : lp > rp
            }.map { $0.element }
        }

        attention = AgentTree.sortAttention(ordered(list.filter { $0.attn }))
        pinned = ordered(list.filter { $0.pinned && !$0.attn })

        var hostOrder: [String] = []
        var byHost: [String: [Agent]] = [:]
        for a in list {
            let h = a.hostLabel
            if byHost[h] == nil { hostOrder.append(h) }
            byHost[h, default: []].append(a)
        }
        hostOrder.sort { l, r in
            if l == "This Mac" || r == "This Mac" { return l == "This Mac" && r != "This Mac" }
            return l < r
        }
        hosts = hostOrder.map { h in
            let inHost = byHost[h] ?? []
            var projOrder: [String] = []
            var byProj: [String: [Agent]] = [:]
            for a in inHost {
                let p = a.projectLabel
                if byProj[p] == nil { projOrder.append(p) }
                byProj[p, default: []].append(a)
            }
            // tade projects first, linked tmux sessions after
            projOrder.sort { l, r in
                let lt = l.hasSuffix("PROTECTED"), rt = r.hasSuffix("PROTECTED")
                return lt == rt ? l.localizedCaseInsensitiveCompare(r) == .orderedAscending : !lt
            }
            let projects = projOrder.map { p -> ProjectGroup in
                let all = byProj[p] ?? []
                return ProjectGroup(key: h + "/" + p, title: p, all: all,
                                    rest: ordered(all))
            }
            return HostGroup(key: h, title: h, all: inHost, projects: projects)
        }
    }

    var isEmpty: Bool { matched == 0 }
}

extension Engine {
    /// Agents that need a human, in sidebar order (errors first).
    var attentionList: [Agent] { AgentTree.sortAttention(agents.filter { $0.attn }) }

    /// ⌘J: select the next agent that needs you (wraps) AND put the keyboard in its terminal; says so when nobody does.
    /// `excluding` skips an agent that was just answered but may still report waiting for a moment. Returns false when there was nothing to jump to.
    @discardableResult
    func jumpToNextAttention(excluding: String? = nil) -> Bool {
        let list = attentionList
        let start = list.firstIndex(where: { $0.name == selection }) ?? -1
        for off in 1...max(list.count, 1) where !list.isEmpty {
            let a = list[(start + off) % list.count]
            if a.name == excluding { continue }
            select(a.name, focus: true)
            return true
        }
        if excluding == nil { flash("Nothing needs you right now") }
        return false
    }
}

// MARK: - Flat sidebar model
//
// The sidebar List used to mix Sections and DisclosureGroups, and the same `.tag(agent.name)` moved between them.
// On macOS 15 that makes AppKit reuse an outline cell of the wrong class (SIGABRT in swift_dynamicCastClassUnconditional).
// So the List now holds ONE ForEach over a flat array of plain rows; collapsed groups just omit their children.

enum SidebarRow: Identifiable {
    case header(id: String, title: String, tally: Tally, level: Int, collapsible: Bool, key: String)
    case agent(Agent, section: String, level: Int)
    case connection(Agent)
    case elsewhere(ElsewhereSession)
    case hiddenAgent(Agent)
    case hiddenElsewhere(ElsewhereSession)
    case empty

    var id: String {
        switch self {
        case .header(let id, _, _, _, _, _): return id
        case .agent(let a, let section, _): return "a:" + section + ":" + a.name
        case .connection(let a): return "n:" + a.name
        case .elsewhere(let s): return "e:" + s.id
        case .hiddenAgent(let a): return "x:" + a.name
        case .hiddenElsewhere(let s): return "xe:" + s.id
        case .empty: return "empty"
        }
    }

    /// Agent name of an "a:<section>:<name>" id. Names may contain ':' or '/', so split only on the first two ':'.
    static func agentName(fromID id: String) -> String? {
        guard id.hasPrefix("a:") else { return nil }
        let parts = id.split(separator: ":", maxSplits: 2, omittingEmptySubsequences: false)
        guard parts.count == 3 else { return nil }
        return String(parts[2])
    }

    /// `collapsed` holds explicit choices: "c:<id>" = collapsed, "o:<id>" = expanded; no entry = the default
    /// (project groups collapsed when there are more than 8 of them, everything else open). Searching opens all.
    static func isOpen(_ id: String, collapsed: Set<String>, searching: Bool, defaultCollapsed: Bool) -> Bool {
        if searching { return true }
        if collapsed.contains("o:" + id) { return true }
        if collapsed.contains("c:" + id) { return false }
        if id == "hdr:projects" || id == "hdr:links" || id == "hdr:hidden" { return false }
        return !(defaultCollapsed && id.hasPrefix("hdr:p:"))
    }

    /// Order: Needs you, Pinned, Agents, Elsewhere, Claude projects, Connections, Hidden. Empty groups are left out.
    /// `elsewhere`, `connections` and the hidden lists come in already filtered by search and status.
    static func build(tree: AgentTree, searching: Bool, collapsed: Set<String>, noAgents: Bool, defaultCollapsed: Bool = false,
                       elsewhere: [ElsewhereSession] = [], connections: [Agent] = [], filter: StatusFilter = .all,
                       hidden: [Agent] = [], hiddenElsewhere: [ElsewhereSession] = []) -> [SidebarRow] {
        var rows: [SidebarRow] = []
        let others: Bool = !elsewhere.isEmpty || !connections.isEmpty
        if (noAgents && !searching && filter == .all) || (tree.isEmpty && !others) { rows.append(.empty) }

        func open(_ id: String) -> Bool { isOpen(id, collapsed: collapsed, searching: searching, defaultCollapsed: defaultCollapsed) }

        if !tree.attention.isEmpty {
            rows.append(.header(id: "hdr:needs", title: "Needs you", tally: Tally(tree.attention), level: 0, collapsible: true, key: ""))
            if open("hdr:needs") { for a in tree.attention { rows.append(.agent(a, section: "needs", level: 0)) } }
        }
        if !tree.pinned.isEmpty {
            rows.append(.header(id: "hdr:pinned", title: "Pinned", tally: Tally(tree.pinned), level: 0, collapsible: false, key: ""))
            for a in tree.pinned { rows.append(.agent(a, section: "pinned", level: 0)) }
        }
        if !tree.hosts.isEmpty {
            rows.append(.header(id: "hdr:agents", title: "Agents", tally: Tally([]), level: 0, collapsible: false, key: ""))
            let multi = tree.hosts.count > 1
            for host in tree.hosts {
                var pLevel = 0
                var showProjects = true
                if multi {
                    let hid = "hdr:h:" + host.key
                    let t = Tally(host.all)
                    rows.append(.header(id: hid, title: host.title, tally: t, level: 0, collapsible: true, key: ""))
                    showProjects = open(hid)
                    pLevel = 1
                }
                guard showProjects else { continue }
                for p in host.projects {
                    let pid = "hdr:p:" + p.key
                    let t = Tally(p.all)
                    rows.append(.header(id: pid, title: p.title, tally: t, level: pLevel, collapsible: true, key: p.key))
                    if open(pid) {
                        for a in p.rest { rows.append(.agent(a, section: "g", level: pLevel + 1)) }
                    }
                }
            }
        }

        /// A group of conversations from elsewhere; its header says when one of them waits.
        func group(_ id: String, _ title: String, _ list: [ElsewhereSession]) {
            if list.isEmpty { return }
            var tally = Tally([])
            tally.needs = list.filter { $0.waiting }.count
            rows.append(.header(id: id, title: "\(title) (\(list.count))", tally: tally, level: 0, collapsible: true, key: ""))
            if open(id) { for s in list { rows.append(.elsewhere(s)) } }
        }
        group("hdr:elsewhere", "Elsewhere", elsewhere.filter { !$0.inProjects })
        group("hdr:projects", "Claude projects · view only", elsewhere.filter { $0.inProjects })

        if !connections.isEmpty {
            rows.append(.header(id: "hdr:links", title: "Connections (\(connections.count))", tally: Tally([]), level: 0, collapsible: true, key: ""))
            if open("hdr:links") { for a in connections { rows.append(.connection(a)) } }
        }
        let hiddenCount: Int = hidden.count + hiddenElsewhere.count
        if hiddenCount > 0 {
            rows.append(.header(id: "hdr:hidden", title: "Hidden (\(hiddenCount))", tally: Tally([]), level: 0, collapsible: true, key: ""))
            if open("hdr:hidden") {
                for a in hidden { rows.append(.hiddenAgent(a)) }
                for s in hiddenElsewhere { rows.append(.hiddenElsewhere(s)) }
            }
        }
        return rows
    }
}

// MARK: - Sidebar

@MainActor
struct SidebarView: View {
    @EnvironmentObject var engine: Engine
    @State private var query = ""
    @AppStorage("groupState") private var collapsedRaw = ""
    /// The row last chosen. An agent can be listed twice ("Needs you" and its group), and the selection stays on the
    /// copy that was chosen, so the arrow keys can pass it.
    @State private var chosen: String?

    private var collapsed: Set<String> { Set(collapsedRaw.split(separator: "\n").map(String.init)) }

    /// Record the explicit choice (opposite of the current state) so it survives a change of the default.
    private func toggle(_ id: String, wasOpen: Bool) {
        var c = collapsed
        c.remove("o:" + id); c.remove("c:" + id)
        c.insert((wasOpen ? "c:" : "o:") + id)
        collapsedRaw = c.sorted().joined(separator: "\n")
    }

    /// Search and the status filter work on every group. A project filter is about agents only, so it leaves the
    /// other groups out. Connections are never waiting, working or idle: they show only without a status filter.
    private func makeRows(tree: AgentTree, searching: Bool, defaultCollapsed: Bool) -> [SidebarRow] {
        let q: String = query.trimmingCharacters(in: .whitespaces).lowercased()
        let filter: StatusFilter = engine.statusFilter
        let everything: Bool = engine.projectFilter == nil
        let found: [ElsewhereSession] = engine.elsewhere.filter { (s: ElsewhereSession) -> Bool in
            everything && s.matches(query) && filter.acceptsElsewhere(s)
        }
        let links: [Agent] = engine.agents.filter { (a: Agent) -> Bool in
            everything && a.isServer && filter == .all && AgentTree.matches(a, q)
        }
        let hidden: [Agent] = engine.hiddenAgents.filter { (a: Agent) -> Bool in
            everything && AgentTree.matches(a, q) && (filter == .all || filter.accepts(a))
        }
        return SidebarRow.build(tree: tree, searching: searching, collapsed: collapsed,
                                noAgents: !engine.agents.contains { !$0.isServer }, defaultCollapsed: defaultCollapsed,
                                elsewhere: found.filter { !$0.hidden }, connections: links, filter: filter,
                                hidden: hidden, hiddenElsewhere: found.filter { $0.hidden })
    }

    private func list(rows: [SidebarRow], selection: Binding<String?>, searching: Bool, defaultCollapsed: Bool) -> some View {
        ScrollViewReader { (proxy: ScrollViewProxy) in
            List(selection: selection) {
                Section {
                    ActionRow(icon: "plus", title: "New agent", shortcut: "⌘N") { engine.showNew = true }
                    ActionRow(icon: "clock", title: "Past conversations", shortcut: "⇧⌘H") { engine.showHistory = true }
                    ActionRow(icon: "bolt", title: "Headless job (-p)", shortcut: "⇧⌘J") { engine.showHeadless = true }
                    ActionRow(icon: "server.rack", title: "Connect a Mac (ssh)…", shortcut: "⇧⌘L") { engine.showLink = true }
                }
                Section {
                    ForEach(rows) { row in
                        SidebarRowView(row: row, query: query, collapsed: collapsed, searching: searching,
                                       defaultCollapsed: defaultCollapsed,
                                       toggle: { open in toggle(row.id, wasOpen: open) }, clear: { query = "" })
                            .tag(row.id)
                    }
                }
            }
            .onChange(of: engine.revealRequest?.token ?? 0) { _ in showRevealed(proxy) }
            .onAppear { showRevealed(proxy) }
        }
    }

    /// Open the groups of the row the program chose, drop what hides it, and scroll to it.
    private func showRevealed(_ proxy: ScrollViewProxy) {
        guard let request = engine.revealRequest, request.token != engine.revealHandled else { return }
        engine.revealHandled = request.token
        var target: String?
        if let name = request.agent { target = uncover(agent: name) }
        if let id = request.elsewhere { target = uncover(elsewhere: id) }
        guard let row = target else { return }
        chosen = row
        // The list needs a moment to build the rows of a group that just opened.
        Task { @MainActor in
            try? await Task.sleep(nanoseconds: 150_000_000)
            proxy.scrollTo(row, anchor: .center)
        }
    }

    private func uncover(agent name: String) -> String? {
        guard let a = engine.agents.first(where: { (x: Agent) -> Bool in x.name == name }) else { return nil }
        if !AgentTree.matches(a, query.trimmingCharacters(in: .whitespaces).lowercased()) { query = "" }
        if a.isServer {
            if engine.statusFilter != .all { engine.statusFilter = .all }
            if engine.projectFilter != nil { engine.projectFilter = nil }
            openGroups(["hdr:links"])
            return "n:" + name
        }
        if !engine.statusFilter.accepts(a) { engine.statusFilter = .all }
        if engine.hideIdle && a.isIdle { engine.hideIdle = false }
        if let project = engine.projectFilter, project != a.hostLabel + "/" + a.projectLabel { engine.projectFilter = nil }
        openGroups(["hdr:h:" + a.hostLabel, "hdr:p:" + a.hostLabel + "/" + a.projectLabel])
        return "a:g:" + name
    }

    private func uncover(elsewhere id: String) -> String? {
        guard let s = engine.elsewhere.first(where: { (x: ElsewhereSession) -> Bool in x.id == id }) else { return nil }
        if !s.matches(query) { query = "" }
        if !engine.statusFilter.acceptsElsewhere(s) { engine.statusFilter = .all }
        if engine.projectFilter != nil { engine.projectFilter = nil }
        if s.hidden {
            openGroups(["hdr:hidden"])
            return "xe:" + s.id
        }
        openGroups([s.inProjects ? "hdr:projects" : "hdr:elsewhere"])
        return "e:" + s.id
    }

    /// Only a closed group gets an explicit choice.
    private func openGroups(_ ids: [String]) {
        let projects: Int = engine.tree(query: "").hosts.reduce(0) { $0 + $1.projects.count }
        var c = collapsed
        for id in ids where !SidebarRow.isOpen(id, collapsed: c, searching: false, defaultCollapsed: projects > 8) {
            c.remove("c:" + id)
            c.insert("o:" + id)
        }
        if c != collapsed { collapsedRaw = c.sorted().joined(separator: "\n") }
    }

    var body: some View {
        let tree = engine.tree(query: query)
        let searching = !query.trimmingCharacters(in: .whitespaces).isEmpty
        let groupCount = tree.hosts.reduce(0) { $0 + $1.projects.count }
        let defaultCollapsed = groupCount > 8
        let rows = makeRows(tree: tree, searching: searching, defaultCollapsed: defaultCollapsed)
        let selection = Binding<String?>(
            get: {
                if let open = engine.selectedElsewhere {
                    for r in rows {
                        if case .elsewhere(let s) = r, s.id == open.id { return r.id }
                    }
                    return nil
                }
                guard let sel = engine.selection else { return nil }
                for r in rows where r.id == chosen {
                    if case .agent(let a, _, _) = r, a.name == sel { return r.id }
                }
                for r in rows {
                    if case .agent(let a, _, _) = r, a.name == sel { return r.id }
                    if case .connection(let a) = r, a.name == sel { return r.id }
                }
                return nil
            },
            set: { id in
                guard let id = id else { return }
                chosen = id
                if let name = SidebarRow.agentName(fromID: id) {
                    engine.selection = name
                } else if id.hasPrefix("n:") {
                    engine.selection = String(id.dropFirst(2))
                } else if let s = engine.elsewhere.first(where: { "e:" + $0.id == id }) {
                    // A click gives the field the keyboard; the arrow keys leave it in the list.
                    engine.openElsewhere(s, focus: !LiveTerminalView.selectedByKey)
                }
                // Header rows are Buttons (below); selecting one in the List does nothing.
            })
        list(rows: rows, selection: selection, searching: searching, defaultCollapsed: defaultCollapsed)
        .listStyle(.sidebar)
        .safeAreaInset(edge: .top, spacing: 0) {
            if !engine.agents.isEmpty || !engine.listedElsewhere.isEmpty {
                VStack(spacing: 0) {
                    SidebarSearchField(text: $query, findToken: engine.findToken)
                        .padding(.horizontal, Space.sm)
                        .padding(.top, Space.xs)
                    StatusChips()
                    if let pf = engine.projectFilter { ProjectFilterChip(key: pf) }
                }
            }
        }
        .safeAreaInset(edge: .bottom) { SidebarFooter() }
        .toolbar {
            ToolbarItem {
                Button { engine.showNew = true } label: { Label("New agent", systemImage: "square.and.pencil") }
                    .help("New agent (⌘N)")
            }
            ToolbarItem {
                Button { engine.jumpToNextAttention() } label: { Label("Next needing you", systemImage: "forward.end.circle") }
                    .help("Jump to the next agent that needs you (⌘J)")
                    .disabled(engine.attentionList.isEmpty)
            }
            ToolbarItem {
                Menu {
                    Picker("Density", selection: $engine.density) {
                        Text("Comfortable").tag("comfortable")
                        Text("Compact").tag("compact")
                    }
                    Toggle("Hide idle agents", isOn: $engine.hideIdle)
                    Toggle("Highest context first", isOn: $engine.sortByContext)
                } label: { Label("View", systemImage: "line.3.horizontal.decrease.circle") }
                    .help("Density, hide idle, sort order")
            }
            ToolbarItem {
                Button { engine.showWall = true } label: { Label("Wall", systemImage: "square.grid.3x3") }
                    .help("Wall: every agent's live screen (⇧⌘W)")
            }
            ToolbarItem {
                Button { engine.showPalette = true } label: { Label("Jump to…", systemImage: "magnifyingglass") }
                    .help("Jump to an agent, host or action (⌘K)")
            }
            ToolbarItem {
                Button { engine.showHelp = true } label: { Label("How to use", systemImage: "questionmark.circle") }
                    .help("How to use tade")
            }
        }
    }
}

/// The sidebar's own search field: `.searchable(placement: .sidebar)` puts no field into the window here
/// (seen on macOS 15). Esc clears it.
private struct SidebarSearchField: NSViewRepresentable {
    @Binding var text: String
    /// Changes when "Find in Sidebar" (⌘F) asks for the keyboard.
    let findToken: Int

    final class Coordinator: NSObject, NSSearchFieldDelegate {
        var text: Binding<String>
        var lastFindToken = 0
        init(_ text: Binding<String>) { self.text = text }
        func controlTextDidChange(_ note: Notification) { if let f = note.object as? NSSearchField { changed(f) } }
        @objc func changed(_ f: NSSearchField) { text.wrappedValue = f.stringValue }
    }

    func makeCoordinator() -> Coordinator { Coordinator($text) }

    func makeNSView(context: Context) -> NSSearchField {
        let f = NSSearchField()
        f.placeholderString = "Search title, name, folder, host"
        f.delegate = context.coordinator
        f.target = context.coordinator
        f.action = #selector(Coordinator.changed(_:))
        f.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        f.setAccessibilityLabel("Search the sidebar")
        context.coordinator.lastFindToken = findToken
        return f
    }

    func updateNSView(_ f: NSSearchField, context: Context) {
        context.coordinator.text = $text
        if context.coordinator.lastFindToken != findToken {
            context.coordinator.lastFindToken = findToken
            Task { @MainActor in _ = f.window?.makeFirstResponder(f) }
        }
        // Setting the text would break off what an input method is composing.
        if let editor = f.currentEditor() as? NSTextView, editor.hasMarkedText() { return }
        if f.stringValue != text { f.stringValue = text }
    }
}

/// One kind of plain row (an HStack) for every flat entry, so AppKit never swaps cell classes.
struct SidebarRowView: View {
    let row: SidebarRow
    let query: String
    let collapsed: Set<String>
    let searching: Bool
    let defaultCollapsed: Bool
    let toggle: (Bool) -> Void
    let clear: () -> Void
    @EnvironmentObject var engine: Engine

    var body: some View {
        switch row {
        case .header(let id, let title, let tally, let level, let collapsible, let key):
            let isOpen = SidebarRow.isOpen(id, collapsed: collapsed, searching: searching, defaultCollapsed: defaultCollapsed)
            HeaderRow(id: id, title: title, tally: tally, level: level, collapsible: collapsible && !searching,
                      isOpen: isOpen, projectKey: key, toggle: { toggle(isOpen) })
        case .agent(let a, let section, let level):
            HStack(spacing: 0) {
                AgentRow(agent: a, showWhere: section != "g")
            }
            .padding(.leading, CGFloat(level) * Space.md)
        case .connection(let a):
            ConnectionRow(agent: a)
        case .elsewhere(let s):
            ElsewhereRow(session: s)
        case .hiddenAgent(let a):
            HiddenRow(agent: a)
        case .hiddenElsewhere(let s):
            HiddenElsewhereRow(session: s)
        case .empty:
            HStack(spacing: 0) {
                SidebarEmpty(query: query, clear: clear)
            }
        }
    }
}

/// A group header: the whole row is one Button (chevron + icon + title + counts) that expands/collapses; project groups
/// also get a trailing "⋯" menu. Never relies on List selection.
struct HeaderRow: View {
    @EnvironmentObject var engine: Engine
    let id: String
    let title: String
    let tally: Tally
    let level: Int
    let collapsible: Bool
    let isOpen: Bool
    let projectKey: String
    let toggle: () -> Void
    @State private var hover = false

    private var isNeeds: Bool { id == "hdr:needs" }

    private var chevron: some View {
        let angle: Double = isOpen ? 90 : 0
        let alpha: Double = collapsible ? 1 : 0
        return Image(systemName: "chevron.right")
            .font(.system(size: Theme.fMicro, weight: .semibold))
            .foregroundStyle(Theme.muted)
            .rotationEffect(.degrees(angle))
            .frame(minWidth: 24, minHeight: 24)
            .contentShape(Rectangle())
            .opacity(alpha)
    }

    private var iconView: some View {
        let tint: Color = tally.needs > 0 ? Theme.waiting : Theme.muted
        return Image(systemName: Self.icon(id)).font(.caption)
            .foregroundStyle(tint).frame(width: 14)
    }

    private var stats: some View {
        HStack(spacing: Space.xs + 2) {
            if tally.needs > 0 && !isNeeds { HeaderStat(symbol: "exclamationmark.circle.fill", text: "\(tally.needs) waiting", tint: Theme.waiting) }
            if tally.working > 0 && !isNeeds { HeaderStat(symbol: "circle.fill", text: "\(tally.working) working", tint: Theme.working) }
            if tally.count > 0 { Text("\(tally.count)").font(.system(size: Theme.fSecondary).monospacedDigit()).foregroundStyle(.secondary) }
        }
        .lineLimit(1)
        .layoutPriority(1)
    }

    private var labelContent: some View {
        HStack(spacing: Space.xs + 2) {
            chevron
            iconView
            Text(title).font(.system(size: Theme.fSection, weight: .semibold)).foregroundStyle(Theme.muted).lineLimit(1).truncationMode(.middle)
            Spacer(minLength: Space.xs)
            stats
        }
        .contentShape(Rectangle())
    }

    private var labelButton: some View {
        let helpText: String = collapsible ? "Click to expand/collapse" : title
        return Button(action: { if collapsible { toggle() } }) { labelContent }
            .buttonStyle(.plain)
            .help(helpText)
    }

    private var actionsMenu: some View {
        Menu {
            Button("Show only this project") { engine.projectFilter = projectKey }
            Button("New agent here") {
                let f = engine.folder(ofProject: projectKey)
                engine.openNew(host: f?.host, dir: f?.dir)
            }
        } label: { Image(systemName: "ellipsis").font(.caption.weight(.semibold)).frame(minWidth: 24, minHeight: 24).contentShape(Rectangle()) }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .fixedSize()
            .help("Project actions")
            .accessibilityLabel("Actions for \(title)")
    }

    private var rowBackground: some View {
        let fill: Color = (hover && collapsible) ? Color.primary.opacity(0.08) : Color.clear
        return RoundedRectangle(cornerRadius: 5).fill(fill).padding(.horizontal, -4)
    }

    private var a11yText: String {
        var t: String = tally.count > 0 ? "\(title), \(tally.count) agents" : title
        if tally.needs > 0 { t += ", \(needYou(tally.needs))" }
        if tally.working > 0 { t += ", \(tally.working) working" }
        if tally.idle > 0 { t += ", \(tally.idle) idle" }
        if collapsible { t += isOpen ? ", expanded" : ", collapsed" }
        return t
    }

    var body: some View {
        HStack(spacing: Space.xs) {
            labelButton
            if !projectKey.isEmpty { actionsMenu }
        }
        .padding(.leading, CGFloat(level) * Space.md)
        .padding(.vertical, 2)
        .background(rowBackground)
        .onHover { hover = $0 }
        .accessibilityElement(children: .contain)
        .accessibilityLabel(a11yText)
    }

    static func icon(_ id: String) -> String {
        if id == "hdr:needs" { return "exclamationmark.circle.fill" }
        if id == "hdr:elsewhere" { return "arrow.up.forward.app" }
        if id == "hdr:projects" { return "cloud" }
        if id == "hdr:links" { return "antenna.radiowaves.left.and.right" }
        if id == "hdr:pinned" { return "pin.fill" }
        if id == "hdr:hidden" { return "eye.slash" }
        if id == "hdr:agents" { return "rectangle.3.group" }
        if id.hasPrefix("hdr:p:") { return "folder" }
        return id == "hdr:h:This Mac" ? "laptopcomputer" : "server.rack"
    }
}

/// A hidden agent under "Hidden": its name and "Show".
struct HiddenRow: View {
    @EnvironmentObject var engine: Engine
    let agent: Agent

    var body: some View {
        HStack(spacing: Space.xs + 2) {
            Text(agent.name)
                .font(.system(size: Theme.fSecondary))
                .foregroundStyle(Theme.muted)
                .lineLimit(1)
                .truncationMode(.middle)
            Spacer(minLength: Space.xs)
            Button("Show") { engine.unhide(agent) }
                .controlSize(.small)
                .buttonStyle(.bordered)
                .fixedSize()
                .accessibilityLabel("Show \(agent.name)")
        }
        .padding(.vertical, 1)
    }
}

/// A hidden conversation from elsewhere: its name and "Show".
struct HiddenElsewhereRow: View {
    @EnvironmentObject var engine: Engine
    let session: ElsewhereSession

    var body: some View {
        HStack(spacing: Space.xs + 2) {
            Text(session.shownName)
                .font(.system(size: Theme.fSecondary))
                .foregroundStyle(Theme.muted)
                .lineLimit(1)
                .truncationMode(.middle)
            Spacer(minLength: Space.xs)
            Button("Show") { engine.unhide(session) }
                .controlSize(.small)
                .buttonStyle(.bordered)
                .fixedSize()
                .accessibilityLabel("Show \(session.shownName)")
        }
        .padding(.vertical, 1)
    }
}

/// "✕" of a row (AC-CLOSE). The second click of a double click does nothing, so it can not close the next row.
struct CloseButton: View {
    let name: String
    let busy: Bool
    let action: () -> Void

    var body: some View {
        Button {
            if let e = NSApp.currentEvent, e.type == .leftMouseUp || e.type == .leftMouseDown, e.clickCount > 1 { return }
            action()
        } label: {
            Image(systemName: "xmark")
                .font(.system(size: Theme.fSecondary, weight: .semibold))
                .foregroundStyle(Theme.text)
                .frame(width: 24, height: 24)
                .background(RoundedRectangle(cornerRadius: 5).fill(Color.primary.opacity(0.14)))
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .disabled(busy)
        .help("Close")
        .accessibilityLabel("Close \(name)")
    }
}

extension View {
    /// The state word or kind gives its place to "✕". The button lies over it, so the row keeps its height.
    func closeSlot(_ shown: Bool, name: String, busy: Bool, action: @escaping () -> Void) -> some View {
        opacity(shown ? 0 : 1)
            .frame(minWidth: 24, alignment: .trailing)
            .overlay(alignment: .trailing) {
                if shown { CloseButton(name: name, busy: busy, action: action) }
            }
    }
}

/// ⌘⌫ beside "Close" in a row's menu. The key itself is read by `Engine.closeKey`, which knows who has the keyboard;
/// should the menu item get it too, it does nothing.
@MainActor func closeFromMenu(_ action: () -> Void) {
    if let e = NSApp.currentEvent, e.type == .keyDown, e.keyCode == 51 { return }
    action()
}

/// One conversation from elsewhere (AC-ELSEWHERE): a plain selectable row like an agent row, with "✕" under the
/// pointer and when selected. Its other actions are in the context menu.
@MainActor
struct ElsewhereRow: View {
    @EnvironmentObject var engine: Engine
    let session: ElsewhereSession
    @State private var hover = false

    private var showClose: Bool {
        !session.inProjects && (hover || engine.selectedElsewhere?.id == session.id)
    }

    /// Under "Claude projects" the host and the state; elsewhere also where it runs.
    private var secondary: String {
        let line: String = session.inProjects ? session.hostName + " · " + session.stateWord.lowercased() : session.whereLine
        return twin && !session.folder.isEmpty ? line + " · " + session.folder : line
    }
    /// Another row of the same group has the same large text: the folder tells them apart.
    private var twin: Bool {
        engine.listedElsewhere.filter { (s: ElsewhereSession) -> Bool in
            s.inProjects == session.inProjects && s.shownName == session.shownName
        }.count > 1
    }
    private var risk: String { session.inProjects ? "" : session.riskText }

    private var titleLine: some View {
        HStack(spacing: 6) {
            StateIcon(state: session.iconState)
            Text(session.shownName)
                .font(.system(size: Theme.fRow, weight: .medium))
                .foregroundStyle(Theme.text)
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: 4)
            HStack(spacing: 6) {
                Image(systemName: kindSymbol(session.kindWord)).font(.system(size: Theme.fMicro)).foregroundStyle(.secondary)
                Text(session.kindWord).font(.system(size: Theme.fMicro)).foregroundStyle(.secondary).lineLimit(1)
            }
            .closeSlot(showClose, name: session.shownName, busy: engine.closing.contains(session.id)) { engine.close(session) }
        }
    }

    private var secondLine: some View {
        let tint: Color = session.waiting ? Theme.waiting : Theme.muted
        var line: Text = Text(secondary).foregroundColor(tint)
        if !risk.isEmpty { line = line + Text(" · " + risk).foregroundColor(Theme.waiting) }
        return line
            .font(.system(size: Theme.fSecondary))
            .lineLimit(2)
            .truncationMode(.tail)
            .padding(.leading, 22)
    }

    var body: some View {
        let extra: String = risk.isEmpty ? "" : ", " + risk
        let label: String = "\(session.shownName), \(session.kindWord), \(secondary)\(extra)"
        return VStack(alignment: .leading, spacing: 2) {
            titleLine
            secondLine
        }
        .padding(.vertical, 1)
        .contentShape(Rectangle())
        .opacity(engine.closing.contains(session.id) ? 0.4 : 1)
        .onHover { hover = $0 }
        .help(session.fullText)
        .accessibilityElement(children: .contain)
        .accessibilityLabel(label)
        .contextMenu { ElsewhereActions(engine: engine, session: session, inRowMenu: true) }
    }
}

/// A `claude remote-control` server under "Connections" (AC-LINKSTOP, AC-ELSEWHERE).
struct ConnectionRow: View {
    @EnvironmentObject var engine: Engine
    let agent: Agent

    private var secondary: String {
        guard let n = agent.children else { return agent.hostLabel + " · connection" }
        return agent.hostLabel + " · " + (n == 1 ? "1 conversation" : "\(n) conversations")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            HStack(spacing: 6) {
                StateIcon(state: agent.iconState)
                Text(agent.displayName)
                    .font(.system(size: Theme.fRow, weight: .medium))
                    .foregroundStyle(Theme.text)
                    .lineLimit(1)
                Spacer(minLength: 4)
            }
            Text(secondary).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted).lineLimit(1)
                .padding(.leading, 22)
        }
        .padding(.vertical, 1)
        .contentShape(Rectangle())
        .help(agent.name + "\n" + agent.dir)
        .accessibilityElement(children: .combine)
        .accessibilityLabel("\(agent.displayName), \(secondary)")
        .opacity(engine.closing.contains(agent.name) ? 0.4 : 1)
        .contextMenu {
            Button("Open in Terminal") { engine.openInTerminal(agent) }
            Divider()
            Button("Disconnect…", role: .destructive) { engine.close(agent) }
        }
    }
}

/// Removable chip shown above the list while a project filter is active.
struct ProjectFilterChip: View {
    @EnvironmentObject var engine: Engine
    let key: String
    var body: some View {
        HStack(spacing: Space.xs) {
            Image(systemName: "folder").font(.system(size: Theme.fMicro)).foregroundStyle(.secondary)
            Text(key).font(.system(size: Theme.fSecondary, weight: .medium)).lineLimit(1).truncationMode(.middle)
            Button { engine.projectFilter = nil } label: { Image(systemName: "xmark.circle.fill").font(.caption).frame(minWidth: 24, minHeight: 24).contentShape(Rectangle()) }
                .buttonStyle(.plain).foregroundStyle(.secondary).help("Show all projects")
                .accessibilityLabel("Remove project filter")
            Spacer()
        }
        .padding(.horizontal, 10).padding(.vertical, 4)
        .background(.bar)
        .accessibilityElement(children: .contain)
    }
}

/// "mini · 12 · 3 waiting": name, agent count, and the count that needs you.
struct GroupLabel: View {
    let icon: String
    let title: String
    let tally: Tally
    var body: some View {
        HStack(spacing: Space.xs + 2) {
            Image(systemName: icon).font(.caption).foregroundStyle(tally.worstColor).frame(width: 14)
            Text(title).font(.system(size: Theme.fSection, weight: .semibold)).lineLimit(1).truncationMode(.middle)
            Spacer(minLength: Space.xs)
            Text("\(tally.count)").font(.system(size: Theme.fSecondary).monospacedDigit()).foregroundStyle(.secondary)
            if tally.needs > 0 {
                Text("\(tally.needs) waiting").font(.system(size: Theme.fSecondary, weight: .medium)).foregroundStyle(Theme.waiting).lineLimit(1)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(title), \(tally.count) agents" + (tally.needs > 0 ? ", \(needYou(tally.needs))" : ""))
    }
}

struct SidebarEmpty: View {
    @EnvironmentObject var engine: Engine
    let query: String
    let clear: () -> Void
    var body: some View {
        VStack(spacing: Space.sm) {
            if !engine.loaded {
                ProgressView().controlSize(.small)
                Text("Connecting to tade…").font(.callout).foregroundStyle(.secondary)
            } else if !engine.server && engine.agents.isEmpty {
                Image(systemName: "exclamationmark.triangle").foregroundStyle(Theme.error)
                Text("tade engine is not running").font(.callout.weight(.medium))
                Text("Retrying automatically. Run `tade up` in a terminal if it keeps failing.")
                    .font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted).multilineTextAlignment(.center)
            } else if !engine.agents.contains(where: { !$0.isServer }) {
                Image(systemName: "rectangle.3.group").foregroundStyle(.secondary)
                Text("No agents yet").font(.callout.weight(.medium))
                Button("New agent") { engine.showNew = true }.controlSize(.small)
            } else if query.trimmingCharacters(in: .whitespaces).isEmpty {
                Image(systemName: "line.3.horizontal.decrease.circle").foregroundStyle(.secondary)
                Text(engine.hideIdle && engine.statusFilter == .all ? "Only idle agents here" : "No \(engine.statusFilter.title.lowercased()) agents")
                    .font(.callout).lineLimit(2)
                Button("Show all") { engine.statusFilter = .all; engine.hideIdle = false }.controlSize(.small)
            } else {
                Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
                Text("No match for “\(query)”").font(.callout).lineLimit(2)
                Button("Clear search", action: clear).controlSize(.small)
            }
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, Space.md)
        .accessibilityElement(children: .combine)
    }
}

struct ActionRow: View {
    let icon: String
    let title: String
    let shortcut: String
    let action: () -> Void
    @State private var hover = false
    var body: some View {
        Button(action: action) {
            HStack(spacing: 10) {
                Image(systemName: icon).frame(width: 18).foregroundStyle(.secondary)
                Text(title)
                Spacer()
                Text(shortcut).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted)
            }
            .contentShape(Rectangle())
            .background(RoundedRectangle(cornerRadius: 5).fill(hover ? Color.primary.opacity(0.10) : Color.clear).padding(.horizontal, -4).padding(.vertical, -2))
        }
        .buttonStyle(.plain)
        .onHover { hover = $0 }
        .accessibilityLabel(title)
    }
}

/// Row: [state] name … state word + kind / (prompt line for rows that need you | task) … ctx bar · % · cost.
/// Rows that need you show the state word and the real prompt on the second line, and inline Yes / No on hover or selection.
/// Compact density collapses rows that do not need you to a single ~22 pt line.
struct AgentRow: View {
    @EnvironmentObject var engine: Engine
    let agent: Agent
    var showWhere = false
    @State private var hover = false

    private var secondLine: String {
        guard showWhere else { return agent.subtitle }
        let host = agent.hostLabel == "This Mac" ? "" : " · " + agent.hostLabel
        if let t = agent.titleText { return t + " · " + agent.projectLabel + host }
        return agent.projectLabel + (host.isEmpty ? "" : host)
    }

    private var isCompact: Bool { engine.density == "compact" && !agent.attn }
    /// The old entry of this moved conversation was opened again (AC-MOVED).
    private var runsTwice: Bool {
        engine.elsewhere.contains { (s: ElsewhereSession) -> Bool in s.copyOf == agent.name }
    }
    private var showClose: Bool { !agent.isServer && (hover || engine.selection == agent.name) }
    private var busy: Bool { engine.closing.contains(agent.name) }
    private var showReply: Bool { agent.attn && !agent.readOnly && (hover || engine.selection == agent.name) }
    private var promptText: String { engine.prompts[agent.name]?.line ?? "" }

    private var ctxColor: Color {
        guard let p = agent.ctxPercent else { return Color.secondary }
        if p > 80 { return Theme.error }
        return p >= 60 ? Theme.waiting : Color.secondary
    }

    @ViewBuilder private var compactCtx: some View {
        if isCompact && agent.isServer {
            Text(agent.connectionShort).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted)
        } else if isCompact, let p = agent.ctxPercent {
            let label: String = "\(Int(p.rounded()))%" + (p > 80 ? "!" : "")
            Text(label).font(.system(size: Theme.fSecondary).monospacedDigit()).foregroundStyle(ctxColor)
        }
    }

    @ViewBuilder private var modeIcons: some View {
        if agent.mode == "headless" { Image(systemName: "bolt.fill").font(.system(size: Theme.fMicro)).foregroundStyle(.secondary) }
        if agent.mode == "flow" { Image(systemName: "arrow.triangle.branch").font(.system(size: Theme.fMicro)).foregroundStyle(.secondary) }
        if agent.worktree != nil { Image(systemName: "arrow.triangle.pull").font(.system(size: Theme.fMicro)).foregroundStyle(.secondary) }
    }

    /// A connection says its words on the second line, where there is room.
    private var stateWordView: some View {
        Text(agent.isServer ? "" : agent.stateWord)
            .font(.system(size: Theme.fSecondary, weight: .semibold))
            .foregroundStyle(stateColor(agent.state))
            .lineLimit(1)
            .fixedSize(horizontal: true, vertical: false)
            .layoutPriority(1)
    }

    private var titleLine: some View {
        let weight: Font.Weight = agent.attn ? .semibold : .medium
        return HStack(spacing: 6) {
            StateIcon(state: agent.iconState, pulse: true)
            Text(agent.displayName)
                .font(.system(size: Theme.fRow, weight: weight))
                .foregroundStyle(Theme.text)
                .lineLimit(1)
            modeIcons
            Spacer(minLength: 4)
            compactCtx
            HStack(spacing: 6) {
                stateWordView
                Image(systemName: kindSymbol(agent.agent)).font(.system(size: Theme.fMicro)).foregroundStyle(.secondary)
            }
            .closeSlot(showClose, name: agent.displayName, busy: busy) { engine.close(agent) }
            .layoutPriority(1)
        }
    }

    @ViewBuilder private var detailText: some View {
        if agent.isServer {
            Text(agent.connectionWords).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted).lineLimit(1).truncationMode(.tail)
        } else if agent.attn && !promptText.isEmpty {
            Text(promptText).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.text).lineLimit(1).truncationMode(.tail)
        } else {
            Text(secondLine).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted).lineLimit(1).truncationMode(.tail)
        }
    }

    @ViewBuilder private var detailTrailing: some View {
        if showReply {
            InlineReply(agent: agent).layoutPriority(2)
        } else if !agent.isServer {
            ContextLine(ctx: agent.ctx)
        }
    }

    private var detailLine: some View {
        let minH: CGFloat = agent.attn ? 22 : 0
        return HStack(spacing: 6) {
            if runsTwice {
                Text("runs twice").font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.waiting).fixedSize()
            }
            detailText
            Spacer(minLength: 4)
            detailTrailing
        }
        .frame(minHeight: minH)
        .padding(.leading, 22)
    }

    private var rowBackground: some View {
        let fill: Color = hover ? Color.primary.opacity(0.07) : Color.clear
        return RoundedRectangle(cornerRadius: 5).fill(fill).padding(.horizontal, -4)
    }

    private var a11yText: String {
        var t: String = "\(agent.displayName), \(agent.agent), \(agent.stateWord), \(agent.projectLabel)"
        if agent.attn && !promptText.isEmpty { t += ", asking: \(promptText)" }
        if runsTwice { t += ", runs twice" }
        if let p = agent.ctxPercent { t += ", context \(Int(p.rounded())) percent" }
        return t
    }

    private var helpText: String {
        var t: String = "\(agent.name) · \(agent.agent) \(agent.model) · \(agent.state) · \(agent.hostLabel)\n"
        if let title = agent.titleText { t += title + "\n" }
        return t + agent.dir
    }

    @ViewBuilder private var menuItems: some View {
        if agent.attn && !agent.readOnly {
            ForEach(engine.replyOptions(for: agent)) { o in
                Button(o.label) { engine.reply(agent, o, advance: true) }
            }
            Button("Interrupt (Ctrl-C)") { engine.key("C-c", to: agent) }
            Divider()
        }
        Button("Open in Terminal") { engine.openInTerminal(agent) }
        if !agent.readOnly {
            Button(agent.pinned ? "Unpin" : "Pin") { engine.pin(agent) }
        }
        Divider()
        if agent.isServer {
            Button("Disconnect…", role: .destructive) { engine.close(agent) }
        } else {
            Button("Close") { closeFromMenu { engine.close(agent) } }
                .keyboardShortcut(.delete, modifiers: .command)
            if agent.canDelete {
                Button("Delete conversation…", role: .destructive) { engine.delete(CloseTarget(agent)) }
            }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            titleLine
            if !isCompact || runsTwice { detailLine }
        }
        .padding(.vertical, 1)
        .background(rowBackground)
        .opacity(busy ? 0.4 : 1)
        .onHover { hover = $0 }
#if UITEST
        .onReceive(NotificationCenter.default.publisher(for: .uitestHover)) { hover = ($0.object as? String) == agent.name }
#endif
        .accessibilityElement(children: .contain)
        .accessibilityLabel(a11yText)
        .help(helpText)
        .contextMenu { menuItems }
    }
}

struct HeaderStat: View {
    let symbol: String
    let text: String
    let tint: Color
    var body: some View {
        HStack(spacing: 2) {
            Image(systemName: symbol).font(.system(size: Theme.fMicro))
            Text(text).font(.system(size: Theme.fSecondary, weight: .medium))
        }
        .foregroundStyle(tint)
        .fixedSize(horizontal: true, vertical: false)
    }
}

/// Status filter chips with counts (All · Needs you · Working · Idle · Error); ⌘1…⌘5. Chips are filters, not a partition
/// (Error ⊂ Needs you). Symbol + word + count, so colour is never the only signal.
struct StatusChips: View {
    @EnvironmentObject var engine: Engine

    /// Agents plus conversations from elsewhere; connections and hidden ones are neither.
    private func count(_ f: StatusFilter) -> Int {
        let agents: Int = engine.agents.filter { (a: Agent) -> Bool in !a.isServer && f.accepts(a) }.count
        let others: Int = engine.listedElsewhere.filter { (s: ElsewhereSession) -> Bool in f.acceptsElsewhere(s) }.count
        return agents + others
    }

    var body: some View {
        HStack(spacing: 4) {
            ForEach(StatusFilter.allCases) { f in
                StatusChip(filter: f, count: count(f), selected: engine.statusFilter == f) { engine.statusFilter = f }
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, 10).padding(.vertical, 6)
        .background(.bar)
    }
}

struct StatusChip: View {
    let filter: StatusFilter
    let count: Int
    let selected: Bool
    let action: () -> Void
    @State private var hover = false
    var body: some View {
        Button(action: action) {
            HStack(spacing: 3) {
                Image(systemName: filter.symbol).font(.system(size: Theme.fMicro)).foregroundStyle(count > 0 || filter == .all ? filter.tint : Color.secondary)
                if selected {
                    Text(filter.title).font(.system(size: Theme.fSecondary, weight: .semibold)).lineLimit(1)
                }
                Text("\(count)").font(.system(size: Theme.fSecondary).monospacedDigit().weight(.semibold))
            }
            .foregroundStyle(selected ? Color.primary : Color.secondary)
            .padding(.horizontal, 6).frame(minHeight: 22)
            .background(RoundedRectangle(cornerRadius: 6).fill(selected ? Color.primary.opacity(0.18) : (hover ? Color.primary.opacity(0.08) : Color.clear)))
            .overlay(RoundedRectangle(cornerRadius: 6).stroke(selected ? Color.primary.opacity(0.4) : Color.primary.opacity(0.15)))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hover = $0 }
        .help("\(filter.title): show \(filter.title.lowercased()) agents and sessions (⌘\(String(filter.key)))")
        .accessibilityLabel("\(filter.title), \(count)")
        .accessibilityAddTraits(selected ? .isSelected : [])
    }
}

/// Every state has its own SF Symbol *and* a word in the tooltip/accessibility label (colour is never the only signal).
/// Only `waiting` pulses (slow opacity fade, off when Reduce Motion is on): cheap, and it is the one state that should pull the eye.
struct StateIcon: View {
    let state: String
    var pulse = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @State private var dim = false

    private var symbol: String {
        switch state {
        case "working": return "circle.fill"
        case "waiting", "needs-input": return "exclamationmark.circle.fill"
        case "done": return "checkmark.circle.fill"
        case "error": return "xmark.octagon.fill"
        case "link": return "antenna.radiowaves.left.and.right"
        default: return "circle"
        }
    }

    private var pulsing: Bool { pulse && !reduceMotion && (state == "waiting" || state == "needs-input") }

    var body: some View {
        Image(systemName: symbol)
            .font(.system(size: state == "working" ? 10 : 12, weight: .semibold))
            .foregroundStyle(stateColor(state))
            .opacity(pulsing && dim ? 0.4 : 1)
            .frame(width: 16, height: 16)
            .onAppear { startPulse() }
            .onChange(of: state) { _ in startPulse() }
            .help(state)
            .accessibilityLabel(state)
    }

    private func startPulse() {
        guard pulsing else { dim = false; return }
        // A few cycles only (no endless animation = no idle CPU), and never while the app is in the background.
        guard NSApp.isActive else { dim = false; return }
        withAnimation(.easeInOut(duration: 1.0).repeatCount(4, autoreverses: true)) { dim = true }
        DispatchQueue.main.asyncAfter(deadline: .now() + 4.2) {
            var t = Transaction(); t.disablesAnimations = true
            withTransaction(t) { dim = false }
        }
    }
}

struct SidebarFooter: View {
    @EnvironmentObject var engine: Engine
    var body: some View {
        HStack(spacing: 10) {
            Circle().fill(engine.server ? Theme.run : Theme.error).frame(width: 7, height: 7)
            Text(engine.server ? "tade running" : (engine.loaded ? "engine offline" : "starting…"))
                .font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted)
            Spacer()
            if engine.inbox > 0 { Label("\(engine.inbox)", systemImage: "tray").font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted) }
            if let u = engine.usage {
                Label("\(Self.compact(u.all)) tok", systemImage: "chart.bar")
                    .font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted)
                    .help("Today: \(u.input) in · \(u.output) out · \(u.cache_read) cache read · \(u.cache_write) cache write")
                    .accessibilityLabel("Today \(u.all) tokens")
            }
        }
        .padding(.horizontal, 14).padding(.vertical, 9)
        .background(.bar)
    }

    static func compact(_ n: Int) -> String {
        switch n {
        case 1_000_000...: return String(format: "%.1fM", Double(n) / 1_000_000)
        case 10_000...: return "\(n / 1000)k"
        case 1000...: return String(format: "%.1fk", Double(n) / 1000)
        default: return "\(n)"
        }
    }
}

// MARK: - Header totals (toolbar): agents · waiting · working · $ · budget

struct TotalsBar: View {
    @EnvironmentObject var engine: Engine

    var body: some View {
        // Connections and hidden agents are not agents. Conversations from elsewhere count as waiting / working (as
        // in the filter chips), not as agents.
        let t = Tally(engine.agents.filter { !$0.isServer })
        let cost = engine.agents.reduce(0.0) { $0 + ($1.ctx?.costValue ?? 0) }
        let waiting: Int = t.needs + engine.waitingElsewhere.count
        let working: Int = t.working + engine.listedElsewhere.filter { $0.isWorking }.count
        HStack(spacing: Space.md) {
            stat("\(t.count)", "agents", "rectangle.3.group", .secondary)
            stat("\(waiting)", "waiting", "exclamationmark.circle.fill", waiting > 0 ? Theme.waiting : .secondary)
            stat("\(working)", "working", "circle.fill", working > 0 ? Theme.working : .secondary)
            if cost > 0 {
                stat("$\(Int(cost.rounded()))", "cost", "dollarsign.circle", .secondary)
                    .help("Sum of the live sessions' cost (≈ when derived from transcripts)")
            }
            if let b = engine.budget, let p = b.percent, (b.limit ?? 0) > 0 {
                let tint: Color = p > 90 ? Theme.error : (p >= 70 ? Theme.waiting : .secondary)
                stat("\(Int(p.rounded()))%", "budget", "gauge.with.dots.needle.33percent", tint)
                    .help("Budget used" + (b.spent.map { String(format: " · $%.0f", $0) } ?? "") + (b.limit.map { String(format: " of $%.0f", $0) } ?? ""))
            }
        }
        .font(.system(size: Theme.fSecondary).monospacedDigit())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(t.count) agents, \(waiting) waiting, \(working) working" + (cost > 0 ? ", cost \(Int(cost.rounded())) dollars" : ""))
    }

    private func stat(_ value: String, _ word: String, _ icon: String, _ tint: Color) -> some View {
        HStack(spacing: 4) {
            Image(systemName: icon).foregroundStyle(tint)
            Text(value).fontWeight(.semibold).foregroundStyle(tint == .secondary ? Color.primary : tint)
            Text(word).foregroundStyle(.secondary)
        }
        .lineLimit(1)
        .fixedSize()
    }
}
