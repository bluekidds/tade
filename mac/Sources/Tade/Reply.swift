import SwiftUI
import AppKit

// MARK: - Prompt-aware reply (AC40.1): read the waiting prompt, offer the matching answers, send, advance.

/// One answer the user can send to a waiting agent.
struct ReplyOption: Identifiable, Equatable, Hashable {
    enum Kind { case yes, no, other }
    let label: String       // "Yes (y)", "2. Yes, and don't ask again"
    let short: String       // "Yes", "No", "2"
    let keys: [String]      // arguments for `tade key <agent> …`
    let kind: Kind
    var id: String { label + "|" + keys.joined(separator: " ") }

    static let approve = ReplyOption(label: "Approve (Enter)", short: "Yes", keys: ["Enter"], kind: .yes)
    static let deny = ReplyOption(label: "Deny (Esc)", short: "No", keys: ["Escape"], kind: .no)
    static let fallback: [ReplyOption] = [approve, deny]
}

struct PromptInfo: Equatable {
    enum Style { case yesNo, menu, generic }
    let line: String            // the question itself, truncated, for the row / bar
    let options: [ReplyOption]
    let style: Style
}

/// Pure text → prompt parser (no I/O), fed with the last ~6 lines of the pane.
enum PromptParser {
    private static let boxChars = CharacterSet(charactersIn: "│┃╭╮╰╯─━┌┐└┘╎ \t\r")
    private static let yesNoRegex = try? NSRegularExpression(pattern: "[\\[(]\\s*[yY](?:es)?\\s*/\\s*[nN](?:o)?\\s*[\\])]")
    private static let optionRegex = try? NSRegularExpression(pattern: "^[❯›▶>●○◉\\s]*(\\d{1,2})[.)]\\s+(.+)$")
    private static let hintWords = ["esc to", "enter to", "shift+tab", "ctrl+", "tab to", "↑/↓", "to navigate", "to cycle"]

    static func clean(_ s: String) -> String { s.trimmingCharacters(in: boxChars) }

    static func parse(_ text: String) -> PromptInfo {
        let lines = text.split(separator: "\n", omittingEmptySubsequences: true)
            .map { clean(String($0)) }
            .filter { !$0.isEmpty }
        guard !lines.isEmpty else { return PromptInfo(line: "", options: ReplyOption.fallback, style: .generic) }

        // 1. Numbered menu: "1. Yes", "2. Yes, and don't ask again", "3. No".
        var menu: [(idx: Int, num: String, text: String)] = []
        if let re = optionRegex {
            for (i, l) in lines.enumerated() {
                let ns = l as NSString
                if let m = re.firstMatch(in: l, range: NSRange(location: 0, length: ns.length)), m.numberOfRanges == 3 {
                    menu.append((i, ns.substring(with: m.range(at: 1)), ns.substring(with: m.range(at: 2))))
                }
            }
        }
        if menu.count >= 2, menu.first?.num == "1" {
            var opts: [ReplyOption] = []
            for (n, m) in menu.enumerated() {
                let low = m.text.lowercased()
                let kind: ReplyOption.Kind
                if low.hasPrefix("no") || low.hasPrefix("reject") || low.hasPrefix("deny") || low.hasPrefix("cancel") { kind = .no }
                else if n == 0 || low.hasPrefix("yes") || low.hasPrefix("allow") || low.hasPrefix("approve") || low.hasPrefix("proceed") { kind = .yes }
                else { kind = .other }
                let shortWord = kind == .yes && n == 0 ? "Yes" : (kind == .no ? "No" : m.num)
                opts.append(ReplyOption(label: m.num + ". " + truncate(m.text, 40), short: shortWord, keys: [m.num], kind: kind))
            }
            // The question is the closest non-option, non-hint line above the first option.
            var q = ""
            var i = menu[0].idx - 1
            while i >= 0 {
                if !isHint(lines[i]) { q = lines[i]; break }
                i -= 1
            }
            if q.isEmpty { q = menu[0].text }
            return PromptInfo(line: truncate(q, 140), options: opts, style: .menu)
        }

        // 2. [y/n] style.
        if let re = yesNoRegex {
            for l in lines.reversed() {
                let r = NSRange(location: 0, length: (l as NSString).length)
                if re.firstMatch(in: l, range: r) != nil {
                    let opts = [
                        ReplyOption(label: "Yes (y)", short: "Yes", keys: ["y", "Enter"], kind: .yes),
                        ReplyOption(label: "No (n)", short: "No", keys: ["n", "Enter"], kind: .no),
                    ]
                    return PromptInfo(line: truncate(l, 140), options: opts, style: .yesNo)
                }
            }
        }

        // 3. Anything else: show the last meaningful line, offer Enter / Esc.
        let meaningful = lines.reversed().first { !isHint($0) } ?? lines[lines.count - 1]
        return PromptInfo(line: truncate(meaningful, 140), options: ReplyOption.fallback, style: .generic)
    }

    static func isHint(_ l: String) -> Bool {
        let low = l.lowercased()
        return hintWords.contains { low.contains($0) }
    }

    static func truncate(_ s: String, _ n: Int) -> String {
        s.count <= n ? s : String(s.prefix(n - 1)) + "…"
    }
}

// MARK: - Status filter (AC40.4)

enum StatusFilter: String, CaseIterable, Identifiable {
    case all, needs, working, idle, error
    var id: String { rawValue }
    var title: String {
        switch self {
        case .all: return "All"
        case .needs: return "Needs you"
        case .working: return "Working"
        case .idle: return "Idle"
        case .error: return "Error"
        }
    }
    var symbol: String {
        switch self {
        case .all: return "rectangle.3.group"
        case .needs: return "exclamationmark.circle.fill"
        case .working: return "circle.fill"
        case .idle: return "circle"
        case .error: return "xmark.octagon.fill"
        }
    }
    var tint: Color {
        switch self {
        case .all, .idle: return Theme.muted
        case .needs: return Theme.waiting
        case .working: return Theme.working
        case .error: return Theme.error
        }
    }
    /// ⌘1…⌘5
    var key: Character {
        switch self {
        case .all: return "1"
        case .needs: return "2"
        case .working: return "3"
        case .idle: return "4"
        case .error: return "5"
        }
    }
    /// Chips are filters, not a partition: Error ⊂ Needs you, and an agent flagged by the engine can also be working.
    func accepts(_ a: Agent) -> Bool {
        switch self {
        case .all: return true
        case .needs: return a.attn
        case .working: return a.state == "working"
        case .idle: return a.isIdle
        case .error: return a.state == "error"
        }
    }
    /// The same filter for a conversation from elsewhere, by the state its icon shows. Those have no error state.
    func acceptsElsewhere(_ s: ElsewhereSession) -> Bool {
        switch self {
        case .all: return true
        case .needs: return s.iconState == "waiting"
        case .working: return s.iconState == "working"
        case .idle: return s.iconState == "idle"
        case .error: return false
        }
    }
}

extension Agent {
    /// A `claude remote-control` server: never working, never waiting (AC-LINKSTOP).
    var isServer: Bool { server == true }
    var iconState: String { isServer ? "link" : state }
    var connectionWords: String {
        guard let n = children else { return "Connection" }
        if n == 0 { return "Connection · no conversations" }
        return n == 1 ? "Connection · 1 conversation" : "Connection · \(n) conversations"
    }
    var connectionShort: String { children.map { "link \($0)" } ?? "link" }

    /// Nothing to do with it right now: not waiting for you and not working.
    var isIdle: Bool { !attn && state != "working" }

    /// The state as a word (colour and symbol are never the only signal).
    var stateWord: String {
        if isServer { return connectionWords }
        switch state {
        case "waiting": return "Waiting"
        case "needs-input": return "Needs input"
        case "error": return "Error"
        case "working": return attn ? "Needs you" : "Working"
        case "done": return attn ? "Needs you" : "Done"
        case "idle": return attn ? "Needs you" : "Idle"
        default: return attn ? "Needs you" : state.capitalized
        }
    }
}

// MARK: - Buttons

/// Primary button: dark text on run-green (7.8:1; white on #22C55E was 2.3:1).
struct RunButtonStyle: ButtonStyle {
    @Environment(\.isEnabled) private var enabled
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.body.weight(.semibold))
            .foregroundStyle(Theme.canvas)
            .padding(.horizontal, 12).padding(.vertical, 5)
            .frame(minHeight: 26)
            .background(RoundedRectangle(cornerRadius: 6).fill(Theme.run.opacity(configuration.isPressed ? 0.75 : 1)))
            .opacity(enabled ? 1 : 0.45)
            .contentShape(Rectangle())
    }
}

/// Reply button used in the approval bar (full) and in rows / wall tiles (compact).
struct ReplyButton: View {
    let option: ReplyOption
    var compact = false
    let action: () -> Void
    @State private var hover = false

    var body: some View {
        Button(action: action) {
            Text(compact ? option.short : option.label)
                .font(compact ? .caption2.weight(.semibold) : .caption.weight(.semibold))
                .lineLimit(1)
                .truncationMode(.tail)
                .foregroundStyle(fg)
                .padding(.horizontal, compact ? 8 : 10)
                .frame(minHeight: compact ? 20 : 26)
                .frame(maxWidth: compact ? 70 : 220)
                .background(RoundedRectangle(cornerRadius: 6).fill(bg))
                .overlay(RoundedRectangle(cornerRadius: 6).stroke(option.kind == .yes ? Color.clear : strokeColor, lineWidth: 1))
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hover = $0 }
        .help(option.label)
        .accessibilityLabel(option.label)
    }

    private var fg: Color {
        switch option.kind {
        case .yes: return Theme.canvas
        case .no: return Theme.error
        case .other: return Theme.text
        }
    }
    private var bg: Color {
        switch option.kind {
        case .yes: return Theme.run.opacity(hover ? 0.8 : 1)
        default: return hover ? Theme.line : Theme.canvas.opacity(0.6)
        }
    }
    private var strokeColor: Color { option.kind == .no ? Theme.error.opacity(0.7) : Theme.muted.opacity(0.6) }
}

/// Small Yes / No pair for sidebar rows and wall tiles.
struct InlineReply: View {
    @EnvironmentObject var engine: Engine
    let agent: Agent
    var advance = true
    var body: some View {
        let opts = engine.replyOptions(for: agent)
        let yes = opts.first { $0.kind == .yes }
        let no = opts.first { $0.kind == .no }
        HStack(spacing: 4) {
            if let yes { ReplyButton(option: yes, compact: true) { engine.reply(agent, yes, advance: advance) } }
            if let no { ReplyButton(option: no, compact: true) { engine.reply(agent, no, advance: advance) } }
        }
    }
}

// MARK: - Engine side

extension Engine {
    /// Options for a waiting agent: parsed from its last screen lines, else Enter / Esc.
    func replyOptions(for a: Agent) -> [ReplyOption] {
        prompts[a.name]?.options ?? ReplyOption.fallback
    }

    /// Send the option's keys; with `advance`, select + focus the next agent that needs you.
    func reply(_ a: Agent, _ option: ReplyOption, advance: Bool) {
        guard !a.readOnly else { flash("Linked sessions are yours: type in the terminal instead", error: true); return }
        run(["key", a.name] + option.keys)
        // The prompt may be followed by another one: re-read it shortly after.
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) { [weak self] in self?.refreshPrompt(a.name) }
        if advance {
            if !jumpToNextAttention(excluding: a.name) {
                flash("All caught up: nothing else needs you")
            }
        }
    }

    /// ⌘Y / ⇧⌘Y on the selected agent.
    func replySelected(yes: Bool) {
        guard let a = selected, a.attn, !a.readOnly else { flash("Nothing to answer on this agent"); return }
        let opts = replyOptions(for: a)
        let opt: ReplyOption?
        if yes { opt = opts.first { $0.kind == .yes } ?? opts.first }
        else { opt = opts.first { $0.kind == .no } ?? ReplyOption.deny }
        if let opt { reply(a, opt, advance: true) }
    }

    var canReplySelected: Bool {
        guard let a = selected else { return false }
        return a.attn && !a.readOnly
    }
}
