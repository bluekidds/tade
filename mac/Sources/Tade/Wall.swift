import SwiftUI
import AppKit

// MARK: - Wall (F2, AC38): attention-first grid of live mini terminals, built for 20+ agents.
// Cost control: only tiles on screen are polled (LazyVGrid appear/disappear), at most `batch` captures per tick,
// agents that need you refresh fastest, nothing runs while the app is in the background, and 18 lines per tile.

final class WallModel: ObservableObject {
    @Published var screens: [String: AttributedString] = [:]
    private var plain: [String: String] = [:]
    private var visible = Set<String>()
    private var lastFetch: [String: Date] = [:]
    private var timer: Timer?
    private var busy = false
    weak var engine: Engine?
    private var obs: [NSObjectProtocol] = []

    private let batch = 6
    private let urgentEvery: TimeInterval = 1.4
    private let calmEvery: TimeInterval = 3.5

    func start(engine: Engine) {
        stop()
        self.engine = engine
        resume()
        let nc = NotificationCenter.default
        obs.append(nc.addObserver(forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main) { [weak self] _ in self?.resume() })
        obs.append(nc.addObserver(forName: NSApplication.didResignActiveNotification, object: nil, queue: .main) { [weak self] _ in
            self?.timer?.invalidate(); self?.timer = nil
        })
    }

    private func resume() {
        timer?.invalidate()
        timer = Timer.scheduledTimer(withTimeInterval: 1.5, repeats: true) { [weak self] _ in self?.tick() }
        timer?.tolerance = 0.5
        tick()
    }

    func stop() {
        timer?.invalidate(); timer = nil
        obs.forEach { NotificationCenter.default.removeObserver($0) }; obs = []
        // release capture buffers while the wall is hidden
        screens = [:]; plain = [:]; lastFetch = [:]; visible = []
    }

    func appeared(_ name: String) { visible.insert(name); tick() }
    func disappeared(_ name: String) { visible.remove(name) }

    private func tick() {
        guard !busy, NSApp.isActive, !visible.isEmpty else { return }
        let urgent = Set((engine?.agents ?? []).filter { $0.attn }.map { $0.name })
        let now = Date()
        let ranked = visible.sorted { l, r in
            let lu = urgent.contains(l), ru = urgent.contains(r)
            if lu != ru { return lu }
            return (lastFetch[l] ?? .distantPast) < (lastFetch[r] ?? .distantPast)
        }
        let names = ranked.prefix(batch).filter {
            now.timeIntervalSince(lastFetch[$0] ?? .distantPast) >= (urgent.contains($0) ? urgentEvery : calmEvery)
        }
        guard !names.isEmpty else { return }
        for n in names { lastFetch[n] = now }
        busy = true
        DispatchQueue.global(qos: .utility).async {
            var raw: [String: String] = [:]
            for n in names { raw[n] = Shell.tade(["capture", "--ansi", "--lines", "18", n]).out }
            DispatchQueue.main.async {
                self.busy = false
                for (n, out) in raw where self.plain[n] != out {
                    self.plain[n] = out
                    self.screens[n] = ANSI.parse(out)
                }
            }
        }
    }
}

struct WallSheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    @StateObject private var model = WallModel()
    @State private var onlyAttention = false
    @State private var cursor: String?
    @State private var gridWidth: CGFloat = 1200
    private let minTile: CGFloat = 340

    /// Needs-you first (errors on top), then working, then the rest, each in the engine's order.
    private var shown: [Agent] {
        let all = engine.agents
        let attn = AgentTree.sortAttention(all.filter { $0.attn })
        if onlyAttention { return attn }
        let working = all.filter { !$0.attn && $0.state == "working" }
        let rest = all.filter { !$0.attn && $0.state != "working" }
        return attn + working + rest
    }

    var body: some View {
        let t = Tally(engine.agents)
        VStack(spacing: 0) {
            HStack(spacing: Space.md) {
                Text("Wall").font(.title3.weight(.semibold)).foregroundStyle(Theme.text)
                Text("\(t.count) agents · \(needYou(t.needs)) · \(t.working) working")
                    .font(.callout.monospacedDigit()).foregroundStyle(Theme.muted)
                Spacer()
                Text("⌥⌘Y Yes · ⌥⌘N No").font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted)
                    .help("Answer the highlighted tile that needs you")
                Picker("Show", selection: $onlyAttention) {
                    Text("All").tag(false)
                    Text("Needs you").tag(true)
                }
                .pickerStyle(.segmented).labelsHidden().frame(width: 180)
                .accessibilityLabel("Filter tiles")
                Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
            }
            .padding(Space.md + 2)
            .background(Theme.panel)
            Divider().overlay(Theme.line)
            if !engine.loaded {
                wallEmpty("Connecting to tade…", symbol: nil)
            } else if engine.agents.isEmpty {
                wallEmpty("No agents yet", symbol: "rectangle.3.group")
            } else if shown.isEmpty {
                wallEmpty("Nothing needs you right now", symbol: "checkmark.circle")
            } else {
                ScrollViewReader { proxy in
                    ScrollView {
                        LazyVGrid(columns: [GridItem(.adaptive(minimum: minTile), spacing: Space.md)], spacing: Space.md) {
                            ForEach(shown) { a in
                                WallTile(agent: a, screen: model.screens[a.name], highlighted: cursor == a.name,
                                         open: { openTile(a) },
                                         reply: { o in answer(a, o) })
                                .id(a.name)
                                .onAppear { model.appeared(a.name) }
                                .onDisappear { model.disappeared(a.name) }
                            }
                        }
                        .padding(Space.md + 2)
                    }
                    .background(GeometryReader { g in
                        Color.clear
                            .onAppear { gridWidth = g.size.width }
                            .onChange(of: g.size.width) { gridWidth = $0 }
                    })
                    .onChange(of: cursor) { c in if let c { proxy.scrollTo(c) } }
                }
            }
            keyboardNavigation
        }
        .background(Theme.canvas)
        .frame(minWidth: 900, idealWidth: 1200, minHeight: 560, idealHeight: 760)
        .onAppear { model.start(engine: engine) }
        .onDisappear { model.stop() }
    }

    // MARK: keyboard (arrows move between tiles, ⏎ opens, y / n answer a waiting tile)

    private var columns: Int { max(1, Int((gridWidth - 2 * (Space.md + 2) + Space.md) / (minTile + Space.md))) }

    private func move(_ dx: Int, _ dy: Int) {
        let list = shown
        guard !list.isEmpty else { return }
        guard let i = list.firstIndex(where: { $0.name == cursor }) else { cursor = list[0].name; return }
        cursor = list[min(max(i + dx + dy * columns, 0), list.count - 1)].name
    }

    private func openTile(_ a: Agent) {
        engine.select(a.name, focus: true)
        dismiss()
    }

    /// Answer a tile without leaving the wall, then park the cursor on the next tile that needs you.
    private func answer(_ a: Agent, _ o: ReplyOption) {
        engine.reply(a, o, advance: false)
        cursor = shown.drop(while: { $0.name != a.name }).dropFirst().first(where: { $0.attn })?.name ?? a.name
    }

    private func answerCursor(yes: Bool) {
        guard let a = shown.first(where: { $0.name == cursor }), a.attn, !a.readOnly else { return }
        let opts = engine.replyOptions(for: a)
        let pick: ReplyOption? = yes ? (opts.first { $0.kind == .yes } ?? opts.first) : (opts.first { $0.kind == .no } ?? ReplyOption.deny)
        if let o = pick { answer(a, o) }
    }

    /// Invisible buttons carry the shortcuts (same trick as the palette).
    private var keyboardNavigation: some View {
        HStack(spacing: 0) {
            Button("") { move(-1, 0) }.keyboardShortcut(.leftArrow, modifiers: [])
            Button("") { move(1, 0) }.keyboardShortcut(.rightArrow, modifiers: [])
            Button("") { move(0, -1) }.keyboardShortcut(.upArrow, modifiers: [])
            Button("") { move(0, 1) }.keyboardShortcut(.downArrow, modifiers: [])
            Button("") { if let a = shown.first(where: { $0.name == cursor }) { openTile(a) } }.keyboardShortcut(.return, modifiers: [])
            Button("") { answerCursor(yes: true) }.keyboardShortcut("y", modifiers: [.command, .option])
            Button("") { answerCursor(yes: false) }.keyboardShortcut("n", modifiers: [.command, .option])
        }
        .frame(width: 0, height: 0).opacity(0).accessibilityHidden(true)
    }

    private func wallEmpty(_ text: String, symbol: String?) -> some View {
        VStack(spacing: Space.sm) {
            if let symbol { Image(systemName: symbol).font(.system(size: 32)).foregroundStyle(Theme.muted) }
            else { ProgressView().controlSize(.small) }
            Text(text).foregroundStyle(Theme.muted)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

struct WallTile: View {
    @EnvironmentObject var engine: Engine
    let agent: Agent
    let screen: AttributedString?
    let highlighted: Bool
    let open: () -> Void
    let reply: (ReplyOption) -> Void
    @State private var hover = false

    private var footerText: String {
        if agent.attn, let l = engine.prompts[agent.name]?.line, !l.isEmpty { return agent.stateWord + " · " + l }
        return agent.titleText ?? agent.projectLabel
    }

    var body: some View {
        // Not a Button: it holds inline Yes / No buttons, and nested buttons would swallow each other's clicks.
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                StateIcon(state: agent.iconState, pulse: true)
                Text(agent.displayName).font(.system(size: 12, weight: .semibold)).foregroundStyle(Theme.text).lineLimit(1)
                Text(agent.stateWord).font(.system(size: Theme.fSecondary, weight: .semibold)).foregroundStyle(stateColor(agent.state)).lineLimit(1)
                Spacer(minLength: 4)
                if let pct = agent.ctxPercent {
                    ContextMeter(pct: pct, width: 36)
                }
                if let cost = agent.ctx?.costValue {
                    Text("$\(Int(cost.rounded()))").font(.system(size: Theme.fSecondary).monospacedDigit()).foregroundStyle(Theme.muted)
                }
            }
            .padding(.horizontal, 10).padding(.vertical, 5)
            .background(Theme.panel)
            Text(screen ?? AttributedString("…"))
                .font(.system(size: 11, design: .monospaced))
                .lineLimit(15)
                .frame(maxWidth: .infinity, alignment: .bottomLeading)
                .padding(Space.sm)
                .frame(height: 190, alignment: .bottomLeading)
                .clipped()
                .background(Theme.canvas)
            HStack(spacing: 6) {
                Text(footerText).font(.system(size: Theme.fSecondary)).foregroundStyle(agent.attn ? Theme.text : Theme.muted).lineLimit(1).truncationMode(.tail)
                Spacer(minLength: 4)
                if agent.attn && !agent.readOnly {
                    InlineReply(agent: agent, advance: false)
                } else {
                    Text(agent.hostLabel).font(.system(size: Theme.fSecondary)).foregroundStyle(Theme.muted).lineLimit(1)
                }
            }
            .padding(.horizontal, 10).padding(.vertical, 3)
            .frame(minHeight: 26)
            .background(Theme.panel)
        }
        .clipShape(RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(agent.attn ? stateColor(agent.state) : (hover ? Theme.muted : Theme.line), lineWidth: agent.attn ? 2 : 1))
        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Theme.text, lineWidth: highlighted ? 2 : 0).padding(-3))
        .contentShape(Rectangle())
        .onTapGesture(perform: open)
        .onHover { hover = $0 }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("\(agent.displayName), \(agent.stateWord), \(agent.titleText ?? agent.projectLabel), \(agent.hostLabel)")
        .accessibilityAddTraits(.isButton)
        .accessibilityAction { open() }
        .help("\(agent.name) · \(agent.state)\n" + (agent.titleText.map { $0 + "\n" } ?? "") + agent.dir)
    }
}
