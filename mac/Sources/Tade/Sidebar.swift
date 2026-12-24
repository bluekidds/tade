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
        let hay = [a.name, a.agent, a.model, a.role, a.projectLabel, a.hostLabel, a.titleText ?? ""].joined(separator: " ").lowercased()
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
    case loose(LooseSession)
    case remote(RemoteSession)
    case empty

    var id: String {
        switch self {
        case .header(let id, _, _, _, _, _): return id
        case .agent(let a, let section, _): return "a:" + section + ":" + a.name
        case .loose(let l): return "l:" + l.ref
        case .remote(let r): return "r:" + r.id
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
        if id == "hdr:desktop" { return false }
        return !(defaultCollapsed && id.hasPrefix("hdr:p:"))
    }

    static func build(tree: AgentTree, searching: Bool, collapsed: Set<String>, noAgents: Bool, defaultCollapsed: Bool = false,
                       loose: [LooseSession] = [], remote: [RemoteSession] = [], filter: StatusFilter = .all) -> [SidebarRow] {
        var rows: [SidebarRow] = []
        let listed: [RemoteSession] = remote.filter { (r: RemoteSession) -> Bool in filter.acceptsRemote(r) }
        // A search or filter that only matches sessions started from Claude is not "no match".
        let onlyRemoteMatches: Bool = (searching || filter != .all) && !listed.isEmpty
        if (noAgents || tree.isEmpty) && !onlyRemoteMatches { rows.append(.empty) }

        func open(_ id: String) -> Bool { isOpen(id, collapsed: collapsed, searching: searching, defaultCollapsed: defaultCollapsed) }

        if !tree.attention.isEmpty {
            rows.append(.header(id: "hdr:needs", title: "Needs you", tally: Tally(tree.attention), level: 0, collapsible: true, key: ""))
            if open("hdr:needs") { for a in tree.attention { rows.append(.agent(a, section: "needs", level: 0)) } }
        }
        // A desktop-app session listed under "From Claude" is not shown a second time (AC-RC).
        let remoteRefs: Set<String> = Set(remote.map { (r: RemoteSession) -> String in r.ref })
        let shown: [LooseSession] = loose.filter { (l: LooseSession) -> Bool in
            !(l.entrypoint == "claude-desktop" && remoteRefs.contains(l.ref))
        }
        let unprotected = shown.filter { $0.risk != "desktop" }
        let desktop = shown.filter { $0.risk == "desktop" }
        if !unprotected.isEmpty {
            rows.append(.header(id: "hdr:loose", title: "Not protected (\(unprotected.count))", tally: Tally([]), level: 0, collapsible: true, key: ""))
            if open("hdr:loose") { for l in unprotected { rows.append(.loose(l)) } }
        }
        if !desktop.isEmpty {
            // Collapsed unless the user opened it ("o:" entry); searching never shows loose rows.
            rows.append(.header(id: "hdr:desktop", title: "In Claude desktop (\(desktop.count))", tally: Tally([]), level: 0, collapsible: true, key: ""))
            if collapsed.contains("o:hdr:desktop") { for l in desktop { rows.append(.loose(l)) } }
        }
        if !listed.isEmpty {
            rows.append(.header(id: "hdr:claude", title: "From Claude (\(listed.count))", tally: Tally([]), level: 0, collapsible: true, key: ""))
            if open("hdr:claude") { for r in listed { rows.append(.remote(r)) } }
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
        return rows
    }
}

// MARK: - Sidebar

struct SidebarView: View {
    @EnvironmentObject var engine: Engine
    @State private var query = ""
    @AppStorage("groupState") private var collapsedRaw = ""

    private var collapsed: Set<String> { Set(collapsedRaw.split(separator: "\n").map(String.init)) }

    /// Record the explicit choice (opposite of the current state) so it survives a change of the default.
    private func toggle(_ id: String, wasOpen: Bool) {
        var c = collapsed
        c.remove("o:" + id); c.remove("c:" + id)
        c.insert((wasOpen ? "c:" : "o:") + id)
        collapsedRaw = c.sorted().joined(separator: "\n")
    }

    var body: some View {
        let tree = engine.tree(query: query)
        let searching = !query.trimmingCharacters(in: .whitespaces).isEmpty
        let groupCount = tree.hosts.reduce(0) { $0 + $1.projects.count }
        let defaultCollapsed = groupCount > 8
        let rows = SidebarRow.build(tree: tree, searching: searching, collapsed: collapsed, noAgents: engine.agents.isEmpty,
                                    defaultCollapsed: defaultCollapsed,
                                    loose: searching ? [] : engine.loose,
                                    remote: engine.remote.filter { $0.matches(query) },
                                    filter: engine.statusFilter)
        let selection = Binding<String?>(
            get: {
                if let remoteSel = engine.selectedRemote {
                    for r in rows {
                        if case .remote(let s) = r, s.bridgeID == remoteSel.bridgeID { return r.id }
                    }
                    return nil
                }
                guard let sel = engine.selection else { return nil }
                for r in rows {
                    if case .agent(let a, _, _) = r, a.name == sel { return r.id }
                }
                return nil
            },
            set: { id in
                guard let id = id else { return }
                if let name = SidebarRow.agentName(fromID: id) {
                    engine.selection = name
                } else if let s = engine.remote.first(where: { "r:" + $0.id == id }) {
                    engine.selectedRemote = s
                }
                // Header rows are Buttons (below); selecting one in the List does nothing.
            })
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
        .listStyle(.sidebar)
        .searchable(text: $query, placement: .sidebar, prompt: "Search name, project, kind, host")
        .safeAreaInset(edge: .top, spacing: 0) {
            if !engine.agents.isEmpty || !engine.remote.isEmpty {
                VStack(spacing: 0) {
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
        case .loose(let l):
            LooseRow(session: l)
        case .remote(let r):
            RemoteRow(session: r)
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
        let helpText: String = id == "hdr:desktop" ? "These run inside the Claude desktop app, which keeps them alive. Nothing to protect."
            : (collapsible ? "Click to expand/collapse" : title)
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
        var t: String = "\(title), \(tally.count) agents"
        if tally.needs > 0 { t += ", \(tally.needs) need you" }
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
        if id == "hdr:loose" { return "exclamationmark.triangle.fill" }
        if id == "hdr:desktop" { return "desktopcomputer" }
        if id == "hdr:claude" { return "cloud" }
        if id == "hdr:pinned" { return "pin.fill" }
        if id == "hdr:agents" { return "rectangle.3.group" }
        if id.hasPrefix("hdr:p:") { return "folder" }
        return id == "hdr:h:This Mac" ? "laptopcomputer" : "server.rack"
    }
}

/// One unprotected Claude session (AC-PROTECT): warning glyph, name, host, risk badge and a Protect / Resume button.
struct LooseRow: View {
    @EnvironmentObject var engine: Engine
    let session: LooseSession

    private var badge: String {
        switch session.risk {
        case "ssh": return "SSH drop kills it"
        case "window": return "Window close kills it"
        case "desktop": return "Claude desktop"
        case "ended": return "Ended"
        default: return session.risk
        }
    }
    private var verb: String { session.ended ? "Resume" : "Protect" }
    private var isDesktop: Bool { session.risk == "desktop" }
    private var tint: Color { session.ended || isDesktop ? Theme.muted : Theme.waiting }
    private var shownName: String { session.name.isEmpty ? session.ref : session.name }

    private var secondary: String {
        if isDesktop { return "Runs inside the Claude app" }
        if session.isSelf { return "This is the Claude session you're using now" }
        return "\(session.host) · \(badge)"
    }

    private var glyph: some View {
        let sym: String = isDesktop ? "desktopcomputer" : (session.ended ? "arrow.counterclockwise.circle" : "exclamationmark.triangle.fill")
        return Image(systemName: sym).font(.caption).foregroundStyle(tint).frame(width: 14)
    }

    private var labels: some View {
        VStack(alignment: .leading, spacing: 1) {
            HStack(spacing: Space.xs + 2) {
                glyph
                Text(shownName).font(.system(size: Theme.fRow, weight: .medium)).foregroundStyle(Theme.text).lineLimit(1).truncationMode(.middle)
            }
            Text(secondary).font(.system(size: Theme.fSecondary)).foregroundStyle(isDesktop || session.isSelf ? Theme.muted : tint).lineLimit(1)
                .padding(.leading, 14 + Space.xs + 2)
        }
        .accessibilityElement(children: .combine)
    }

    private var button: some View {
        let help: String = session.isSelf ? "This is the session running tade" : "\(verb) \(shownName): keep it running in Tade"
        return Button(verb) { LooseAction.confirm(session, engine: engine) }
            .controlSize(.small)
            .buttonStyle(.bordered)
            .fixedSize()
            .help(help)
            .accessibilityLabel("\(verb) \(shownName)")
    }

    private var windowButton: some View {
        Button("Open") { openWindow() }
            .controlSize(.small)
            .buttonStyle(.bordered)
            .fixedSize()
            .help("Bring the terminal window running this session to the front")
    }

    private func openWindow() {
        if session.ended || session.isSelf { return }
        var args = ["focus", session.ref]
        if session.host != "This Mac" && session.host != "local" && !session.host.isEmpty { args += ["--host", session.host] }
        DispatchQueue.global().async {
            let r = Shell.tade(args)
            DispatchQueue.main.async {
                if r.code != 0 { HistoryModel.alert("Could not open the window", r.out) }
            }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            labels
            if !isDesktop && !session.isSelf {
                HStack(spacing: Space.xs + 2) {
                    Spacer(minLength: 0)
                    if !session.ended { windowButton }
                    button
                }
            }
        }
        .padding(.vertical, 2)
        .contentShape(Rectangle())
        .onTapGesture(count: 2) { if !isDesktop { openWindow() } }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("\(shownName) on \(session.host), \(badge)")
        .accessibilityAction(named: "Open its window") { if !isDesktop { openWindow() } }
        .accessibilityAction(named: verb) { if !session.isSelf && !isDesktop { LooseAction.confirm(session, engine: engine) } }
    }
}

/// One session started from Claude (AC-RC): state, name, host, folder. A plain selectable row like an agent row;
/// selecting it shows the live conversation in the detail area (AC-RCTERM).
struct RemoteRow: View {
    let session: RemoteSession

    private var waiting: Bool { session.status == "waiting" }

    /// "Waiting for you" comes first so a narrow sidebar never cuts it off.
    private var secondary: String {
        var parts: [String] = [session.hostName]
        if !session.folder.isEmpty { parts.append(session.folder) }
        if waiting {
            parts.insert(session.statusWord, at: 0)
        } else {
            parts.append(session.statusWord)
        }
        return parts.joined(separator: " · ")
    }

    private var titleLine: some View {
        HStack(spacing: 6) {
            StateIcon(state: session.iconState)
            Text(session.shownName)
                .font(.system(size: Theme.fRow, weight: .medium))
                .foregroundStyle(Theme.text)
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: 4)
        }
    }

    private var labels: some View {
        let tint: Color = waiting ? Theme.waiting : Theme.muted
        return VStack(alignment: .leading, spacing: 2) {
            titleLine
            Text(secondary)
                .font(.system(size: Theme.fSecondary))
                .foregroundStyle(tint)
                .lineLimit(1)
                .truncationMode(.tail)
                .padding(.leading, 22)
        }
        .padding(.vertical, 1)
        .contentShape(Rectangle())
    }

    var body: some View {
        let label: String = "Show the live conversation: \(session.shownName), \(secondary)"
        return labels
            .help("Open the live conversation")
            .accessibilityElement(children: .combine)
            .accessibilityLabel(label)
    }
}

enum LooseAction {
    static func message(_ l: LooseSession) -> String {
        let name: String = l.name.isEmpty ? l.ref : l.name
        var t = "Keep \(name) running in Tade? It will keep running after its window closes. The old window stops, and the conversation continues here."
        if l.risk == "desktop" { t += "\n\nClaude desktop may restart this session; close it there to avoid two copies." }
        return t
    }

    @MainActor static func confirm(_ l: LooseSession, engine: Engine) {
        let alert = NSAlert()
        alert.messageText = l.ended ? "Resume here?" : "Keep this session running?"
        alert.informativeText = message(l)
        alert.addButton(withTitle: "OK")
        alert.addButton(withTitle: "Cancel")
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        run(l, engine: engine)
    }

    @MainActor static func run(_ l: LooseSession, engine: Engine) {
        engine.runResult(["protect", "--yes", l.ref]) { ok, out in
            let text: String = out.trimmingCharacters(in: .whitespacesAndNewlines)
            let last: String = text.split(whereSeparator: \.isNewline).last.map(String.init) ?? ""
            if ok, !last.isEmpty {
                engine.flash("Protected → \(last)")
                engine.selectWhenAppears(last)
            } else {
                engine.flash(text.isEmpty ? "Protect failed" : text, error: true, seconds: 8)
            }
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
        .accessibilityLabel("\(title), \(tally.count) agents" + (tally.needs > 0 ? ", \(tally.needs) need you" : ""))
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
            } else if engine.agents.isEmpty {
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
    private var showReply: Bool { agent.attn && !agent.readOnly && (hover || engine.selection == agent.name) }
    private var promptText: String { engine.prompts[agent.name]?.line ?? "" }

    private var ctxColor: Color {
        guard let p = agent.ctxPercent else { return Color.secondary }
        if p > 80 { return Theme.error }
        return p >= 60 ? Theme.waiting : Color.secondary
    }

    @ViewBuilder private var compactCtx: some View {
        if isCompact, let p = agent.ctxPercent {
            let label: String = "\(Int(p.rounded()))%" + (p > 80 ? "!" : "")
            Text(label).font(.system(size: Theme.fSecondary).monospacedDigit()).foregroundStyle(ctxColor)
        }
    }

    @ViewBuilder private var modeIcons: some View {
        if agent.mode == "headless" { Image(systemName: "bolt.fill").font(.system(size: Theme.fMicro)).foregroundStyle(.secondary) }
        if agent.mode == "flow" { Image(systemName: "arrow.triangle.branch").font(.system(size: Theme.fMicro)).foregroundStyle(.secondary) }
        if agent.worktree != nil { Image(systemName: "arrow.triangle.pull").font(.system(size: Theme.fMicro)).foregroundStyle(.secondary) }
    }

    private var stateWordView: some View {
        Text(agent.stateWord)
            .font(.system(size: Theme.fSecondary, weight: .semibold))
            .foregroundStyle(stateColor(agent.state))
            .lineLimit(1)
            .fixedSize(horizontal: true, vertical: false)
            .layoutPriority(1)
    }

    private var titleLine: some View {
        let weight: Font.Weight = agent.attn ? .semibold : .medium
        return HStack(spacing: 6) {
            StateIcon(state: agent.state, pulse: true)
            Text(agent.displayName)
                .font(.system(size: Theme.fRow, weight: weight))
                .foregroundStyle(Theme.text)
                .lineLimit(1)
            modeIcons
            Spacer(minLength: 4)
            compactCtx
            stateWordView
            Image(systemName: kindSymbol(agent.agent)).font(.system(size: Theme.fMicro)).foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private var detailText: some View {
        if agent.attn && !promptText.isEmpty {
            Text(promptText).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.text).lineLimit(1).truncationMode(.tail)
        } else {
            Text(secondLine).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted).lineLimit(1).truncationMode(.tail)
        }
    }

    @ViewBuilder private var detailTrailing: some View {
        if showReply {
            InlineReply(agent: agent).layoutPriority(2)
        } else {
            ContextLine(ctx: agent.ctx)
        }
    }

    private var detailLine: some View {
        let minH: CGFloat = agent.attn ? 22 : 0
        return HStack(spacing: 6) {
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
            Divider()
            Button("Stop agent", role: .destructive) { engine.kill(agent) }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            titleLine
            if !isCompact { detailLine }
        }
        .padding(.vertical, 1)
        .background(rowBackground)
        .onHover { hover = $0 }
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

    /// Agents plus "From Claude" rows.
    private func count(_ f: StatusFilter) -> Int {
        let agents: Int = engine.agents.filter { (a: Agent) -> Bool in f.accepts(a) }.count
        let remote: Int = engine.remote.filter { (r: RemoteSession) -> Bool in f.acceptsRemote(r) }.count
        return agents + remote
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
        let t = Tally(engine.agents)
        let cost = engine.agents.reduce(0.0) { $0 + ($1.ctx?.costValue ?? 0) }
        // "From Claude" rows count as waiting / working (as in the filter chips); "agents" stays agents only.
        let waiting: Int = t.needs + engine.remote.filter { (r: RemoteSession) -> Bool in StatusFilter.needs.acceptsRemote(r) }.count
        let working: Int = t.working + engine.remote.filter { (r: RemoteSession) -> Bool in StatusFilter.working.acceptsRemote(r) }.count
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
