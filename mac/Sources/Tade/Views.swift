import SwiftUI
import AppKit

// MARK: - Root

/// Test-instance marker: TADE_SOCKET starting with benchtest/tadetest => "tade — TEST".
let testInstanceTitle: String = {
    if AppDefaults.isolated { return "tade — TEST" }
    let sock = ProcessInfo.processInfo.environment["TADE_SOCKET"] ?? ""
    return (sock.hasPrefix("benchtest") || sock.hasPrefix("tadetest")) ? "tade — TEST" : "tade"
}()

struct ContentView: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        NavigationSplitView {
            SidebarView()
                .navigationSplitViewColumnWidth(min: 200, ideal: 270, max: 360)
        } detail: {
            if let s = engine.selectedElsewhere {
                ElsewhereDetailView(session: s).id(s.id)
            } else if let a = engine.selected {
                DetailView(agent: a)
            } else {
                EmptyStateView().navigationTitle(testInstanceTitle)
            }
        }
        .toolbar {
            ToolbarItem(placement: .principal) { TotalsBar() }
        }
        .overlay(alignment: .bottom) {
            ToastView().animation(reduceMotion ? nil : .easeOut(duration: 0.2), value: engine.toast)
        }
        // One dark theme everywhere (AC40.6): window, sidebar, detail and every sheet.
        .preferredColorScheme(.dark)
        .sheet(isPresented: $engine.showNew) { NewAgentSheet().preferredColorScheme(.dark) }
        .sheet(isPresented: $engine.showHeadless) { HeadlessSheet().preferredColorScheme(.dark) }
        .sheet(isPresented: $engine.showLink) { ConnectSheet().preferredColorScheme(.dark) }
        .sheet(isPresented: $engine.showHelp) { HelpSheet().preferredColorScheme(.dark) }
        .sheet(isPresented: $engine.showWall) { WallSheet().preferredColorScheme(.dark) }
        .sheet(isPresented: $engine.showHistory) { HistorySheet().preferredColorScheme(.dark) }
        .sheet(isPresented: $engine.showPalette) { PaletteSheet().preferredColorScheme(.dark) }
        .sheet(isPresented: $engine.showMessage) { MessageSheet().preferredColorScheme(.dark) }
    }
}

// MARK: - Detail

struct DetailView: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let agent: Agent
    @State private var showReview = false
    @State private var terminalFocused = false
    @State private var disconnected = false
    @State private var session = 0
    @State private var reading = true
    @AppStorage("termFontSize") private var fontSize = 13.0

    /// Linked (ext) sessions are the user's own tmux: quick actions that send keys stay off until they type there themselves.
    private var canSend: Bool { !agent.readOnly }

    var body: some View {
        VStack(spacing: 0) {
            ConnectionBanner()
            topBar
            if agent.isServer { ConnectionLine(host: agent.hostLabel) }
            MoveReminderLine(agent: agent.name)
            LeftoverLine(agent: agent.name)
            Divider().overlay(Theme.line)
            if agent.state == "waiting" { approvalBar }
            terminalArea
            typingStrip
        }
        .background(Theme.canvas)
        .navigationTitle(agent.displayName)
        .toolbar {
            ToolbarItemGroup {
                Button { engine.openInTerminal(agent) } label: { Label("Open in Terminal", systemImage: "terminal") }
                    .help("Open this agent in Terminal")
                if !agent.readOnly {
                    Button { engine.pin(agent) } label: { Label(agent.pinned ? "Unpin" : "Pin", systemImage: agent.pinned ? "pin.slash" : "pin") }
                }
                if agent.isServer {
                    Button(role: .destructive) { engine.close(agent) } label: { Label("Disconnect…", systemImage: "xmark.circle") }
                        .help("Disconnect. It asks first.")
                } else {
                    Button { engine.close(agent) } label: { Label("Close", systemImage: "xmark.circle") }
                        .help("Close")
                        .disabled(engine.closing.contains(agent.name))
                }
                if agent.canDelete {
                    Menu {
                        Button("Close") { engine.close(agent) }
                        Button("Delete conversation…", role: .destructive) { engine.delete(CloseTarget(agent)) }
                    } label: { Label("Actions", systemImage: "ellipsis.circle") }
                        .help("Actions")
                }
            }
        }
        .sheet(isPresented: $showReview) { ReviewSheet(agent: agent) }
        .onChange(of: agent.name) { _ in terminalFocused = false; disconnected = false; session = 0 }
    }

    @ViewBuilder private var terminalArea: some View {
        if engine.terminalPaused {
            TerminalPausedView { engine.resumeTerminal() }
                .onAppear { terminalFocused = false }
        } else {
            LiveTerminalView(args: ["term", agent.name], fontSize: CGFloat(fontSize), focused: $terminalFocused, disconnected: $disconnected,
                             agentName: agent.name)
                .id("\(agent.name)#\(session)")
                .overlay {
                    // "Reading …" until the terminal has had time to attach (one-shot task, no timer; cancelled when the id changes).
                    if reading {
                        HStack(spacing: Space.sm) {
                            ProgressView().controlSize(.small)
                            Text("Reading \(agent.displayName)…").font(.callout).foregroundStyle(Theme.muted)
                        }
                        .padding(.horizontal, Space.md).padding(.vertical, Space.sm)
                        .background(Capsule().fill(Theme.panel.opacity(0.95)))
                        .transition(.opacity)
                        .accessibilityElement(children: .combine)
                    }
                }
                .task(id: "\(agent.name)#\(session)") {
                    await MainActor.run { reading = true }
                    try? await Task.sleep(nanoseconds: 700_000_000)
                    if !Task.isCancelled { await MainActor.run { withAnimation(reduceMotion ? nil : .easeOut(duration: 0.2)) { reading = false } } }
                }
                    .overlay {
                        if disconnected {
                            DisconnectedCard { disconnected = false; session += 1 }
                        }
                    }
                    .overlay(
                        RoundedRectangle(cornerRadius: 6)
                            .strokeBorder(terminalFocused ? (agent.ext ? Theme.waiting : Theme.working) : Color.clear, lineWidth: 2)
                            .allowsHitTesting(false)
                    )
                    .animation(reduceMotion ? nil : .easeOut(duration: 0.15), value: terminalFocused)
                    .accessibilityLabel("Terminal of \(agent.displayName)")
        }
    }

    private var typingStrip: some View {
        HStack(spacing: 8) {
            if terminalFocused {
                let tint = agent.ext ? Theme.waiting : Theme.working
                Image(systemName: "keyboard").foregroundStyle(tint)
                Text(agent.ext ? "Typing into \(agent.displayName) (your session)" : "Typing into \(agent.displayName)")
                    .font(.caption.weight(.semibold)).foregroundStyle(tint)
                Spacer()
                Text("⌘. or click the sidebar to leave").font(.caption).foregroundStyle(Theme.muted)
            } else {
                Image(systemName: "cursorarrow.click").foregroundStyle(Theme.muted)
                Text(agent.ext ? "Click the terminal to type into \(agent.displayName) (your session)" : "Click the terminal to type")
                    .font(.caption).foregroundStyle(Theme.muted)
                Spacer()
                Text("⌘J next needing you · ⌘Y yes · ⇧⌘Y no · ⌘⇧M message").font(.caption).foregroundStyle(Theme.muted)
            }
        }
        .padding(.horizontal, Space.lg).padding(.vertical, 6)
        .background(Theme.panel)
    }

    /// Slim bar: identity + metrics on the left, quick actions on the right. Falls back to icon-only buttons when narrow.
    private var topBar: some View {
        ViewThatFits(in: .horizontal) {
            bar(compact: false)
            bar(compact: true)
            bar(compact: true, showHost: false) // narrowest: here a long name is cut off
        }
        .padding(.horizontal, Space.lg).padding(.vertical, Space.sm)
        .background(Theme.panel)
    }

    private func bar(compact: Bool, showHost: Bool = true) -> some View {
        HStack(spacing: Space.sm + 2) {
            StateIcon(state: agent.iconState)
            VStack(alignment: .leading, spacing: 1) {
                HStack(spacing: Space.sm) {
                    Text(agent.displayName).font(.system(size: 14, weight: .semibold)).foregroundStyle(Theme.text).lineLimit(1)
                        .help(agent.displayName)
                    Text(agent.isServer ? agent.connectionWords : agent.state.capitalized).font(.caption.weight(.medium)).foregroundStyle(stateColor(agent.state))
                        .fixedSize()
                }
                if !compact, let t = agent.titleText {
                    Text(t).font(.caption).foregroundStyle(Theme.muted).lineLimit(1).truncationMode(.tail).help(t)
                }
            }
            .layoutPriority(1)
            // chips never wrap; when space runs out they are left out and the name keeps the room
            if showHost { Chip(agent.hostLabel, icon: "desktopcomputer").fixedSize() }
            if !compact { Chip(agent.agent, icon: kindSymbol(agent.agent)).fixedSize() }
            if !compact && !agent.model.isEmpty { Chip(agent.model).fixedSize() }
            Spacer(minLength: Space.sm)
            if let pct = agent.ctxPercent {
                ContextMeter(pct: pct, width: 64).help(ctxHelp(agent.ctx))
            }
            if let cost = agent.ctx?.costValue {
                Text(((agent.ctx?.costSrc ?? "").hasPrefix("transcript") ? "≈" : "") + String(format: "$%.2f", cost))
                    .font(.caption.monospacedDigit()).foregroundStyle(Theme.muted)
            }
            actions(compact: compact)
        }
    }

    private func actions(compact: Bool) -> some View {
        HStack(spacing: Space.xs) {
            QuickAction(title: "Approve", symbol: "return", help: "Approve: send Enter", compact: compact, tint: Theme.run,
                        enabled: canSend) { engine.key("Enter", to: agent) }
            QuickAction(title: "Esc", symbol: "escape", help: "Send Escape", compact: compact,
                        enabled: canSend) { engine.key("Escape", to: agent) }
            QuickAction(title: "Interrupt", symbol: "stop.fill", help: "Interrupt: send Ctrl-C", compact: compact, tint: Theme.error,
                        enabled: canSend) { engine.key("C-c", to: agent) }
            if !agent.readOnly {
                QuickAction(title: "Review", symbol: "plusminus", help: "Review this agent's diff, leave notes, draft a commit",
                            compact: compact, enabled: true) { showReview = true }
            }
            QuickAction(title: "Message", symbol: "paperplane", help: "Send a bus message to this agent (⌘⇧M)",
                        compact: compact, enabled: true) { engine.showMessage = true }
        }
    }

    /// Waiting bar: the real prompt, and one button per answer (Yes (y) / No (n), numbered menu entries, or Enter / Esc).
    /// Every button sends its keys and then moves on to the next agent that needs you.
    private var approvalBar: some View {
        let opts = engine.replyOptions(for: agent)
        let line = engine.prompts[agent.name]?.line ?? ""
        return HStack(spacing: 10) {
            Image(systemName: "exclamationmark.circle.fill").foregroundStyle(Theme.waiting)
            VStack(alignment: .leading, spacing: 1) {
                Text("\(agent.displayName) is waiting for you").font(.callout.weight(.semibold)).foregroundStyle(Theme.text)
                if !line.isEmpty {
                    Text(line).font(.caption).foregroundStyle(Theme.muted).lineLimit(2).truncationMode(.tail)
                }
            }
            .layoutPriority(1)
            Spacer(minLength: Space.sm)
            ForEach(Array(opts.prefix(4))) { o in
                ReplyButton(option: o) { engine.reply(agent, o, advance: true) }
                    .opacity(canSend ? 1 : 0.45)
                    .disabled(!canSend)
            }
            Text("⌘Y / ⇧⌘Y").font(.caption).foregroundStyle(Theme.muted).help("⌘Y answers yes, ⇧⌘Y answers no, then jumps to the next agent that needs you")
        }
        .padding(.horizontal, Space.lg).padding(.vertical, Space.sm)
        .background(Theme.waiting.opacity(0.14))
        .accessibilityElement(children: .contain)
    }
}

/// Says what a `claude remote-control` pane is for (AC-LINKSTOP).
struct ConnectionLine: View {
    let host: String

    var body: some View {
        let place: String = host == "This Mac" ? "this Mac" : host
        let text: String = "This lets your phone and Claude projects start conversations on \(place). The conversations are listed under Elsewhere and Claude projects."
        return HStack(spacing: Space.sm) {
            Image(systemName: "antenna.radiowaves.left.and.right")
            Text(text).lineLimit(2)
            Spacer(minLength: 0)
        }
        .font(.caption)
        .foregroundStyle(Theme.muted)
        .padding(.horizontal, Space.lg).padding(.vertical, 6)
        .background(Theme.panel)
        .accessibilityElement(children: .combine)
    }
}

/// Stands in for the live terminal while it is unmounted (app in the background).
struct TerminalPausedView: View {
    let resume: () -> Void
    var body: some View {
        VStack(spacing: Space.sm) {
            Image(systemName: "pause.circle").font(.title2).foregroundStyle(Theme.muted)
            Text("Paused — click to reconnect").font(.callout.weight(.semibold)).foregroundStyle(Theme.text)
            Button("Reconnect") { resume() }.buttonStyle(RunButtonStyle())
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Theme.canvas)
        .contentShape(Rectangle())
        .onTapGesture { resume() }
        .accessibilityLabel("Terminal paused")
    }
}

/// Shown over a terminal whose process ended by itself.
struct DisconnectedCard: View {
    let reconnect: () -> Void
    var body: some View {
        VStack(spacing: Space.sm) {
            Image(systemName: "bolt.horizontal.circle").font(.title2).foregroundStyle(Theme.muted)
            Text("Disconnected").font(.callout.weight(.semibold)).foregroundStyle(Theme.text)
            Button("Reconnect") { reconnect() }
                .buttonStyle(RunButtonStyle())
        }
        .padding(Space.lg)
        .background(RoundedRectangle(cornerRadius: 10).fill(Theme.panel.opacity(0.95)))
    }
}

/// Small bordered action for the top bar: icon + word when there is room, icon only (with a tooltip and a VoiceOver label) when not.
struct QuickAction: View {
    let title: String
    let symbol: String
    let help: String
    let compact: Bool
    var tint: Color = Theme.text
    let enabled: Bool
    /// Tooltip when disabled; the default is the linked-session explanation.
    var disabledHelp: String? = nil
    let action: () -> Void
    @State private var hover = false

    var body: some View {
        Button(action: action) {
            HStack(spacing: 4) {
                Image(systemName: symbol).font(.system(size: 11, weight: .semibold))
                if !compact { Text(title).font(.caption.weight(.medium)) }
            }
            .foregroundStyle(enabled ? tint : Theme.dim)
            .padding(.horizontal, compact ? 7 : 9).padding(.vertical, 5)
            .frame(minHeight: 26)
            .background(RoundedRectangle(cornerRadius: 6).fill(hover && enabled ? Theme.line : Theme.canvas.opacity(0.6)))
            .overlay(RoundedRectangle(cornerRadius: 6).stroke(Theme.line))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .disabled(!enabled)
        .onHover { hover = $0 }
        .help(enabled ? help : (disabledHelp ?? help + " — unavailable for linked sessions (type in the terminal instead)"))
        .accessibilityLabel(title)
    }
}

/// Shown above the detail when the engine stopped answering (the watch stream restarts itself every 2 s).
struct ConnectionBanner: View {
    @EnvironmentObject var engine: Engine
    var body: some View {
        if engine.loaded && !engine.server {
            HStack(spacing: Space.sm) {
                ProgressView().controlSize(.small)
                Text("tade engine is not responding — reconnecting…").font(.caption.weight(.medium))
                Spacer()
            }
            .foregroundStyle(Theme.error)
            .padding(.horizontal, Space.lg).padding(.vertical, 6)
            .background(Theme.error.opacity(0.14))
            .accessibilityElement(children: .combine)
        }
    }
}

/// Fixed-layout context line for a sidebar row: [bar 44pt] [pct, never truncated, "—" when unknown] [cost].
/// It has a higher layout priority than the subtitle, so a long project chip truncates instead of this line.
struct ContextLine: View {
    let ctx: AgentCtx?

    private var pctText: String {
        guard let p = ctx?.percent else { return "—" }
        let n = Int(p.rounded())
        return p > 80 ? "\(n)%!" : "\(n)%"
    }

    var body: some View {
        let pct = ctx?.percent
        let tint: Color = pct.map { $0 > 80 ? Theme.error : ($0 >= 60 ? Theme.waiting : Theme.muted) } ?? Theme.muted
        HStack(spacing: 5) {
            ZStack(alignment: .leading) {
                Capsule().fill(Theme.line)
                Capsule().fill(tint).frame(width: max(2, 44 * CGFloat((pct ?? 0) / 100)))
                    .opacity(pct == nil ? 0 : 1)
            }
            .frame(width: 44, height: 3)
            Text(pctText)
                .font(.system(size: Theme.fSecondary).monospacedDigit())
                .foregroundStyle(tint)
                .lineLimit(1)
                .fixedSize(horizontal: true, vertical: false)
                .frame(minWidth: 30, alignment: .leading)
            if let label = ctx?.costLabel {
                Text(label)
                    .font(.system(size: Theme.fSecondary).monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .fixedSize(horizontal: true, vertical: false)
            }
        }
        .layoutPriority(2)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(pct.map { "Context \(Int($0.rounded())) percent" } ?? "Context unknown")
        .help(ctxHelp(ctx))
    }
}

/// Thin context bar + "57%". Over 80% it turns red and gains a "!" so colour is never the only signal.
struct ContextMeter: View {
    let pct: Double
    var width: CGFloat = 44

    private var tint: Color { pct > 80 ? Theme.error : (pct >= 60 ? Theme.waiting : Theme.muted) }

    var body: some View {
        HStack(spacing: 4) {
            ZStack(alignment: .leading) {
                Capsule().fill(Theme.line)
                Capsule().fill(tint).frame(width: max(2, width * CGFloat(pct / 100)))
            }
            .frame(width: width, height: 3)
            Text("\(Int(pct.rounded()))%" + (pct > 80 ? "!" : ""))
                .font(.system(size: Theme.fSecondary).monospacedDigit())
                .foregroundStyle(tint)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Context \(Int(pct.rounded())) percent")
    }
}

/// Tooltip text for a session's context data.
func ctxHelp(_ c: AgentCtx?) -> String {
    guard let c else { return "Context unknown" }
    var parts: [String] = []
    if let p = c.percent { parts.append("Context \(Int(p.rounded()))%") }
    if let t = c.tokens, t > 0 {
        parts.append(c.window.map { $0 > 0 ? "\(t) / \($0) tokens" : "\(t) tokens" } ?? "\(t) tokens")
    }
    if let cost = c.costValue {
        parts.append(String(format: "Cost $%.2f", cost) + ((c.costSrc ?? "").hasPrefix("transcript") ? " (≈ from transcripts, since file start)" : ""))
    }
    if let w = c.weeklyValue { parts.append("Weekly \(Int(w.rounded()))%") }
    if let s = c.source, !s.isEmpty { parts.append("source: \(s)") }
    return parts.isEmpty ? "Context unknown" : parts.joined(separator: " · ")
}

struct Chip: View {
    let text: String
    let icon: String?
    init(_ text: String, icon: String? = nil) { self.text = text; self.icon = icon }
    var body: some View {
        HStack(spacing: 4) {
            if let icon { Image(systemName: icon) }
            Text(text)
        }
        .font(.caption)
        .foregroundStyle(Theme.muted)
        .padding(.horizontal, 7).padding(.vertical, 2)
        .background(Capsule().stroke(Theme.line))
    }
}

struct EmptyStateView: View {
    @EnvironmentObject var engine: Engine
    /// ⌘J goes through agents only, so waiting conversations from elsewhere are counted apart (AC-PHONESET).
    private var waitingElsewhere: String {
        let waiting: [ElsewhereSession] = engine.waitingElsewhere
        let free: Int = waiting.filter { !$0.inProjects }.count
        let held: Int = waiting.count - free
        var text: String = free > 0 ? " · \(free) waiting under Elsewhere" : ""
        if held > 0 { text += " · \(held) waiting under Claude projects" }
        return text
    }

    var body: some View {
        VStack(spacing: Space.md + 2) {
            if !engine.loaded {
                ProgressView().controlSize(.regular)
                Text("Connecting to tade…").font(.title3).foregroundStyle(Theme.text)
            } else if !engine.server {
                Image(systemName: "exclamationmark.triangle").font(.system(size: 36)).foregroundStyle(Theme.error)
                Text("tade engine is not running").font(.title3).foregroundStyle(Theme.text)
                Text("Retrying automatically. If it keeps failing, run `tade up` in a terminal.")
                    .foregroundStyle(Theme.muted).multilineTextAlignment(.center).frame(maxWidth: 380)
            } else if engine.agents.isEmpty {
                Image(systemName: "rectangle.3.group").font(.system(size: 42)).foregroundStyle(Theme.muted)
                Text("No agents yet").font(.title3).foregroundStyle(Theme.text)
                Text("Start Claude, Codex, Grok, Antigravity or Muse — or link the sessions you already have.")
                    .foregroundStyle(Theme.muted).multilineTextAlignment(.center).frame(maxWidth: 380)
                HStack {
                    Button("New agent") { engine.showNew = true }.buttonStyle(RunButtonStyle())
                    Button("Connect a Mac (ssh mini)") { engine.showLink = true }
                }
            } else {
                Image(systemName: "sidebar.left").font(.system(size: 42)).foregroundStyle(Theme.muted)
                Text("Select an agent").font(.title3).foregroundStyle(Theme.text)
                Text("\(needYou(engine.attentionList.count)) · ⌘J jumps to the next one · ⇧⌘W opens the wall" + waitingElsewhere)
                    .foregroundStyle(Theme.muted)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Theme.canvas)
        .accessibilityElement(children: .combine)
    }
}

struct ToastView: View {
    @EnvironmentObject var engine: Engine
    var body: some View {
        if let t = engine.toast {
            HStack(spacing: Space.sm) {
                Image(systemName: engine.toastIsError ? "exclamationmark.triangle.fill" : "checkmark.circle.fill")
                    .foregroundStyle(engine.toastIsError ? Theme.error : Theme.run)
                Text(t)
                    .font(.callout)
                    .lineLimit(6)
                    .foregroundStyle(engine.toastIsError ? Theme.error : Theme.text)
                if let button = engine.toastButton {
                    Button(button.title) { engine.press(button) }
                        .controlSize(.small)
                        .padding(.leading, Space.sm)
                }
            }
            .frame(maxWidth: 560)
            .padding(.horizontal, 14).padding(.vertical, 8)
            .background(Capsule().fill(Theme.panel).shadow(radius: 6))
            .padding(.bottom, 70)
            .transition(.opacity)
            .accessibilityElement(children: .contain)
        }
    }
}

// MARK: - Sheets

let targets = ["claude", "dev", "planner", "ops", "codex", "gemini", "grok", "agy", "muse"]
let roleNames: Set<String> = ["dev", "planner", "ops"]

func targetLabel(_ t: String) -> String {
    switch t {
    case "dev": return "dev — Sonnet (main coding)"
    case "planner": return "planner — Opus (plans, specs)"
    case "ops": return "ops — Haiku (files, shell, git)"
    case "agy": return "agy — Antigravity"
    case "muse": return "muse — Muse Code"
    default: return t
    }
}

struct DirField: View {
    @Binding var dir: String
    var body: some View {
        HStack {
            TextField("Folder", text: $dir)
            Button("Choose…") {
                let p = NSOpenPanel()
                p.canChooseDirectories = true
                p.canChooseFiles = false
                p.directoryURL = URL(fileURLWithPath: (dir as NSString).expandingTildeInPath)
                if p.runModal() == .OK, let u = p.url { dir = u.path }
            }
        }
    }
}

struct SheetFrame<Content: View>: View {
    let title: String
    let action: String
    let enabled: Bool
    let onAction: () -> Void
    @ViewBuilder let content: Content
    @Environment(\.dismiss) private var dismiss
    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(title).font(.title3.weight(.semibold))
            Form { content }.formStyle(.grouped)
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                Button(action) { onAction(); dismiss() }
                    .keyboardShortcut(.defaultAction)
                    .buttonStyle(RunButtonStyle())
                    .disabled(!enabled)
            }
        }
        .padding(20)
        .frame(width: 520)
    }
}

/// `tade dirs --recent --host H --json` → {"dirs":[...]}
struct DirsRecent: Decodable { let dirs: [String] }
/// `tade dirs --host H --json <path>` → {"path":"/abs","dirs":["a","b"]}
struct DirsListing: Decodable { let path: String; let dirs: [String] }

/// Decode the first JSON object in a command's output (stderr is merged into it, so skip any leading noise).
func decodeJSON<T: Decodable>(_ type: T.Type, from out: String) -> T? {
    guard let i = out.firstIndex(of: "{") else { return nil }
    return try? JSONDecoder().decode(T.self, from: Data(out[i...].utf8))
}

/// The Settings window (⌘,): what a new agent starts with (AC-PHONESET).
struct SettingsView: View {
    @AppStorage("newAgentPhoneOn") private var phoneDefault = true

    var body: some View {
        Form {
            Toggle("New Claude agents are also on my phone and claude.ai", isOn: $phoneDefault)
            Text("Agents that already run do not change. You can still choose per agent in the New agent sheet.")
                .font(.caption).foregroundStyle(.secondary)
        }
        .formStyle(.grouped)
        .frame(width: 440)
        .fixedSize(horizontal: false, vertical: true)
    }
}

struct NewAgentSheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    @AppStorage("lastDir") private var lastDir = NSHomeDirectory()
    @State private var host = ""            // "" = This Mac
    @State private var target = "claude"
    @State private var dir = ""
    @State private var name = ""
    @State private var model = ""
    @State private var worktree = false
    @State private var yolo = false
    // AC-PHONESET: the sheet only reads the setting; its switch counts for this one agent.
    @AppStorage("newAgentPhoneOn") private var phoneDefault = true
    @State private var phone = true
    @State private var recent: [String] = []
    @State private var browsing = false
    @State private var browsePath = ""
    @State private var browseDirs: [String] = []
    @State private var browseBusy = false
    @State private var busy = false
    @State private var error = ""

    private var canCreate: Bool { !busy && (!host.isEmpty || !dir.trimmingCharacters(in: .whitespaces).isEmpty) }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("New agent").font(.title3.weight(.semibold))
            Form {
                Picker("Host", selection: $host) {
                    Text("This Mac").tag("")
                    ForEach(engine.hosts, id: \.self) { Text($0).tag($0) }
                }
                Picker("Agent", selection: $target) { ForEach(targets, id: \.self) { Text(targetLabel($0)).tag($0) } }
                folderSection
                TextField("Name (optional)", text: $name)
                TextField("Model override (optional)", text: $model)
                Toggle("Own git worktree + branch", isOn: $worktree)
                Toggle("Auto-approve tools (yolo)", isOn: $yolo)
                if target == "claude" { Toggle("Also on my phone and claude.ai", isOn: $phone) }
            }
            .formStyle(.grouped)
            if !error.isEmpty {
                Label(error, systemImage: "exclamationmark.triangle.fill")
                    .font(.caption).foregroundStyle(Theme.error).textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
            }
            HStack {
                if busy { ProgressView().controlSize(.small); Text("Starting…").font(.caption).foregroundStyle(.secondary) }
                Button("Past conversations…") {
                    dismiss()
                    DispatchQueue.main.asyncAfter(deadline: .now() + 0.4) { engine.showHistory = true }
                }.buttonStyle(.link)
                Spacer()
                Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Create", action: create)
                    .keyboardShortcut(.defaultAction)
                    .buttonStyle(RunButtonStyle())
                    .disabled(!canCreate)
            }
        }
        .padding(20)
        .frame(width: 540)
        .onAppear {
            phone = phoneDefault
            if let p = engine.newPrefill {
                host = p.host
                if !p.dir.isEmpty { dir = p.dir }
                engine.newPrefill = nil
            }
            if dir.isEmpty && host.isEmpty { dir = lastDir }
            loadRecent()
        }
        .onChange(of: host) { _ in
            browsing = false; error = ""
            if host.isEmpty && dir.isEmpty { dir = lastDir }
            loadRecent()
        }
    }

    @ViewBuilder private var folderSection: some View {
        HStack {
            TextField(host.isEmpty ? "Folder" : "Folder on \(host) (empty = its home)", text: $dir)
            Button("Browse…") { browse() }
        }
        if !recent.isEmpty {
            Menu("Recent folders") {
                ForEach(recent.prefix(12), id: \.self) { d in Button(d) { dir = d } }
            }
            .menuStyle(.borderlessButton).fixedSize()
        }
        if browsing { remoteBrowser }
    }

    private var remoteBrowser: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 6) {
                Button { up() } label: { Label("Up", systemImage: "arrow.up") }.disabled(browsePath.isEmpty || browsePath == "/")
                Text(browsePath.isEmpty ? "…" : browsePath).font(.system(.caption, design: .monospaced))
                    .lineLimit(1).truncationMode(.head)
                Spacer()
                if browseBusy { ProgressView().controlSize(.small) }
                Button("Use this folder") { dir = browsePath; browsing = false }.disabled(browsePath.isEmpty)
                Button { browsing = false } label: { Image(systemName: "xmark").frame(minWidth: 24, minHeight: 24).contentShape(Rectangle()) }.help("Close browser").accessibilityLabel("Close folder browser")
            }
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 0) {
                    ForEach(browseDirs, id: \.self) { d in
                        Button { list(browsePath.hasSuffix("/") ? browsePath + d : browsePath + "/" + d) } label: {
                            HStack { Image(systemName: "folder").foregroundStyle(.secondary); Text(d); Spacer() }
                                .padding(.vertical, 3).contentShape(Rectangle())
                        }.buttonStyle(.plain)
                    }
                    if browseDirs.isEmpty && !browseBusy { Text("No subfolders").font(.caption).foregroundStyle(.secondary) }
                }
            }
            .frame(height: 150)
        }
    }

    private func loadRecent() {
        let h = host
        var a = ["dirs", "--recent", "--json"]
        if !h.isEmpty { a += ["--host", h] }
        engine.runResult(a) { ok, out in
            guard h == host else { return }
            recent = ok ? (decodeJSON(DirsRecent.self, from: out)?.dirs ?? []) : []
        }
    }

    private func browse() {
        if host.isEmpty {
            let p = NSOpenPanel()
            p.canChooseDirectories = true
            p.canChooseFiles = false
            if !dir.isEmpty { p.directoryURL = URL(fileURLWithPath: (dir as NSString).expandingTildeInPath) }
            if p.runModal() == .OK, let u = p.url { dir = u.path }
        } else {
            browsing = true
            list(dir)
        }
    }

    private func list(_ path: String) {
        let h = host
        browseBusy = true; error = ""
        var a = ["dirs", "--host", h, "--json"]
        if !path.isEmpty { a.append(path) }
        engine.runResult(a) { ok, out in
            guard h == host else { return }
            browseBusy = false
            if ok, let l = decodeJSON(DirsListing.self, from: out) {
                browsePath = l.path; browseDirs = l.dirs.sorted()
            } else {
                error = out.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? "Cannot list folders on \(h)" : out.trimmingCharacters(in: .whitespacesAndNewlines)
            }
        }
    }

    private func up() {
        let parent = (browsePath as NSString).deletingLastPathComponent
        list(parent.isEmpty ? "/" : parent)
    }

    private func create() {
        var a = ["new", target]
        if !host.isEmpty { a += ["--host", host] }
        let d = dir.trimmingCharacters(in: .whitespaces)
        if !d.isEmpty { a += ["--dir", d] }
        let n = name.trimmingCharacters(in: .whitespaces)
        if !n.isEmpty { a += ["--name", n] }
        if !model.isEmpty { a += ["--model", model] }
        if worktree { a.append("--worktree") }
        if yolo { a.append("--yolo") }
        if phone && target == "claude" { a.append("--phone") }
        busy = true; error = ""
        engine.runResult(a) { ok, out in
            busy = false
            let text = out.trimmingCharacters(in: .whitespacesAndNewlines)
            guard ok else { error = text.isEmpty ? "tade new failed" : text; return }
            if host.isEmpty && !d.isEmpty { lastDir = d }
            // stdout: "<name> <id>" (last non-empty line); select + focus it once it shows up in the watch stream.
            let line = text.split(separator: "\n").last.map(String.init) ?? ""
            let created = line.split(separator: " ").first.map(String.init) ?? n
            if !created.isEmpty { engine.selectWhenAppears(created) }
            engine.flash("Started \(created.isEmpty ? target : created)")
            dismiss()
        }
    }
}

struct HeadlessSheet: View {
    @EnvironmentObject var engine: Engine
    @AppStorage("lastDir") private var dir = NSHomeDirectory()
    @State private var target = "ops"
    @State private var prompt = ""
    @State private var yolo = false
    var body: some View {
        SheetFrame(title: "Headless job", action: "Run", enabled: !prompt.isEmpty, onAction: start) {
            Picker("Agent", selection: $target) { ForEach(targets, id: \.self) { Text(targetLabel($0)).tag($0) } }
            DirField(dir: $dir)
            TextField("Prompt", text: $prompt, axis: .vertical).lineLimit(3...8)
            Toggle("Auto-approve tools (yolo)", isOn: $yolo)
        }
    }
    private func start() {
        var a = ["-p", prompt, roleNames.contains(target) ? "--role" : "--agent", target, "--dir", dir, "--bg"]
        if yolo { a.append("--yolo") }
        engine.run(a, ok: "Job started")
    }
}

// MARK: - Connect a Mac over SSH (type "ssh mini", see its tmux sessions and projects, link them)

struct ConnectSheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    @State private var input = ""
    @State private var checking = false
    @State private var report = ""
    @State private var ok = false
    @State private var sessions: [SessionInfo] = []

    private var host: String {
        var f = input.split(separator: " ").map(String.init)
        if f.first == "ssh" { f.removeFirst() }
        return f.last(where: { !$0.hasPrefix("-") }) ?? ""
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Connect a Mac").font(.title2.weight(.semibold))
            Text("Type how you normally ssh to it. tade logs in, finds every session there and the project each one is working in.")
                .foregroundStyle(.secondary)
            HStack {
                Image(systemName: "terminal").foregroundStyle(.secondary)
                TextField("ssh mini", text: $input)
                    .textFieldStyle(.roundedBorder)
                    .font(.system(.body, design: .monospaced))
                    .onSubmit(connect)
                Button(action: connect) {
                    if checking { ProgressView().controlSize(.small) } else { Text("Connect") }
                }
                .buttonStyle(RunButtonStyle())
                .disabled(host.isEmpty || checking)
                Button("This Mac") { input = ""; inspect(host: "") }
                    .help("List the sessions on this Mac")
            }
            if !report.isEmpty {
                VStack(alignment: .leading, spacing: 3) {
                    ForEach(report.split(separator: "\n").map(String.init), id: \.self) { line in
                        Text(line)
                            .font(.system(.callout, design: .monospaced))
                            .foregroundStyle(line.hasPrefix("✗") ? Theme.error : line.hasPrefix("✓") ? Theme.run : .secondary)
                    }
                }
                .textSelection(.enabled)
            }
            if !sessions.isEmpty {
                Table(sessions) {
                    TableColumn("Session") { s in Text(s.session + (s.window.isEmpty ? "" : "  ·" + s.window)) }
                    TableColumn("Runs") { s in
                        HStack(spacing: 4) {
                            if !s.agent.isEmpty { Image(systemName: "sparkles").foregroundStyle(Theme.working) }
                            Text(s.command)
                        }
                    }.width(90)
                    TableColumn("Project") { s in Text(s.project).fontWeight(.medium).help(s.remote.isEmpty ? s.repo : s.remote) }
                    TableColumn("Title") { s in Text(s.title ?? "").foregroundStyle(.secondary).lineLimit(1) }
                    TableColumn("Folder") { s in
                        Text((s.dir as NSString).abbreviatingWithTildeInPath).foregroundStyle(.secondary).lineLimit(1).truncationMode(.head)
                    }
                }
                .frame(minHeight: 220)
            }
            if !engine.hosts.isEmpty {
                HStack(spacing: 8) {
                    Text("Linked:").foregroundStyle(.secondary)
                    ForEach(engine.hosts, id: \.self) { h in
                        HStack(spacing: 4) {
                            Text(h).font(.system(.caption, design: .monospaced))
                            Button { engine.run(["hosts", "rm", h], ok: "Unlinked \(h)"); DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { engine.loadHosts() } } label: {
                                Image(systemName: "xmark.circle.fill").frame(minWidth: 24, minHeight: 24).contentShape(Rectangle())
                            }.buttonStyle(.plain).foregroundStyle(.secondary).help("Unlink \(h)").accessibilityLabel("Unlink \(h)")
                        }
                        .padding(.horizontal, 7).padding(.vertical, 2)
                        .background(Capsule().stroke(Theme.line))
                    }
                }
            }
            HStack {
                Toggle("Show every terminal, not only AI agents", isOn: $engine.showAll)
                Spacer()
                Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Add all to sidebar") {
                    engine.run(["hosts", "add", host], ok: "Linked \(host) — its sessions appear in a few seconds")
                    if sessions.contains(where: { $0.agent.isEmpty }) && !sessions.contains(where: { !$0.agent.isEmpty }) {
                        engine.showAll = true // nothing AI-shaped there: show the plain sessions instead of nothing
                    }
                    DispatchQueue.main.asyncAfter(deadline: .now() + 1) { engine.loadHosts() }
                    dismiss()
                }
                .keyboardShortcut(.defaultAction)
                .buttonStyle(RunButtonStyle())
                .disabled(!ok || host.isEmpty)
            }
        }
        .padding(22)
        .frame(width: 760)
    }

    private func connect() {
        guard !host.isEmpty else { return }
        checking = true
        ok = false
        sessions = []
        report = "Connecting to \(host)…"
        engine.runCapture(["hosts", "test", host]) { out in
            report = out.trimmingCharacters(in: .whitespacesAndNewlines)
            ok = !out.contains("✗")
            if ok { inspect(host: host) } else { checking = false }
        }
    }

    private func inspect(host: String) {
        checking = true
        var args = ["hosts", "inspect"]
        if !host.isEmpty { args.append(host) }
        args.append("--json")
        engine.runCapture(args) { out in
            checking = false
            if let data = out.data(using: .utf8), let list = try? JSONDecoder().decode([SessionInfo].self, from: data) {
                sessions = list
                if host.isEmpty { report = "✓ \(list.count) terminals on this Mac (they are linked automatically)" }
            } else {
                report += "\n✗ " + out
            }
        }
    }
}

// MARK: - First run / help

struct HelpSheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("tade in 4 steps").font(.title2.weight(.semibold))
            step(1, "server.rack", "Bring in your existing sessions",
                 "Sessions on this Mac show up by themselves. For another Mac, click “Connect a Mac (ssh)…” and type what you normally type, e.g. ssh mini.")
            step(2, "cursorarrow.click", "Click a session in the sidebar",
                 "Its real terminal opens on the right. Sessions that wait for you are listed on top under “Needs you”.")
            step(3, "keyboard", "Answer it from the box at the bottom",
                 "Click the terminal and type like in any terminal. ⌘⇧M sends a tade bus message instead. Waiting for approval? Use Approve / Deny.")
            step(4, "plus", "Start new agents",
                 "⌘N: Claude, Codex, Grok, Antigravity or Muse, or a role — planner (Opus), dev (Sonnet), ops (Haiku).")
            Text("Done with one? ✕ on its row (or ⌘⌫ in the sidebar) closes it; it stays in Past conversations. Need the full terminal? Toolbar › Open in Terminal. tade ends a session of your own only when you close or delete it and say yes.")
                .font(.callout).foregroundStyle(.secondary)
            HStack {
                Spacer()
                Button("Later") { finish() }.keyboardShortcut(.cancelAction)
                Button("Connect a Mac…") { finish(); DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) { engine.showLink = true } }
                    .keyboardShortcut(.defaultAction)
                    .buttonStyle(RunButtonStyle())
            }
        }
        .padding(24)
        .frame(width: 560)
    }

    private func finish() {
        AppDefaults.store.set(true, forKey: "onboarded")
        dismiss()
    }

    private func step(_ n: Int, _ icon: String, _ title: String, _ detail: String) -> some View {
        HStack(alignment: .top, spacing: 14) {
            ZStack {
                Circle().fill(Theme.run.opacity(0.15)).frame(width: 34, height: 34)
                Image(systemName: icon).foregroundStyle(Theme.run)
            }
            VStack(alignment: .leading, spacing: 3) {
                Text("\(n). \(title)").font(.headline)
                Text(detail).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
        }
    }
}
