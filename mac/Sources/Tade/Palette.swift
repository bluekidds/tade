import SwiftUI
import AppKit

// MARK: - ⌘K palette (F8)

struct PaletteItem: Identifiable {
    let id: String
    let title: String
    let subtitle: String
    let icon: String
    let haystack: String
    let run: () -> Void
}

/// Subsequence match: every query character appears in order. Lower score = better; nil = no match.
func fuzzyScore(_ query: String, in text: String) -> Int? {
    if query.isEmpty { return 0 }
    let q = Array(query.lowercased())
    let t = Array(text.lowercased())
    var qi = 0, score = 0, last = -1
    for (i, ch) in t.enumerated() where qi < q.count && ch == q[qi] {
        score += last < 0 ? i : (i - last - 1) // gaps cost
        last = i
        qi += 1
    }
    return qi == q.count ? score : nil
}

struct PaletteSheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""
    @State private var index = 0
    @State private var hoverID: String?
    @FocusState private var fieldFocused: Bool

    private var all: [PaletteItem] {
        var items: [PaletteItem] = []
        for a in engine.agents {
            items.append(PaletteItem(
                id: "agent:" + a.name, title: a.displayName,
                subtitle: "\(a.stateWord) · " + (a.titleText ?? a.groupTitle) + (a.hostLabel == "This Mac" ? "" : " · \(a.hostLabel)"),
                icon: "person.crop.square", haystack: "\(a.name) \(a.project) \(a.host) \(a.titleText ?? "")",
                run: { engine.selection = a.name }))
        }
        for h in engine.hosts {
            items.append(PaletteItem(id: "host:" + h, title: h, subtitle: "Linked host", icon: "server.rack",
                                     haystack: h, run: { engine.showLink = true }))
        }
        let actions: [(String, String, () -> Void)] = [
            ("New agent", "plus", { engine.showNew = true }),
            ("Headless job", "bolt", { engine.showHeadless = true }),
            ("Connect a Mac", "desktopcomputer", { engine.showLink = true }),
            ("Next agent needing you", "forward.end.circle", { engine.jumpToNextAttention() }),
            ("Past conversations", "clock", { engine.showHistory = true }),
            ("Wall", "square.grid.3x3", { engine.showWall = true }),
            ("Save session", "square.and.arrow.down", { engine.run(["save"], ok: "Session saved") }),
            ("Restore session", "arrow.counterclockwise", { engine.run(["restore"], ok: "Session restored") }),
            ("Help", "questionmark.circle", { engine.showHelp = true }),
        ]
        for (t, icon, f) in actions {
            items.append(PaletteItem(id: "action:" + t, title: t, subtitle: "Action", icon: icon, haystack: t, run: f))
        }
        return items
    }

    private var results: [PaletteItem] {
        if query.isEmpty { return all }
        let scored: [(PaletteItem, Int)] = all.compactMap { item in
            guard let s = fuzzyScore(query, in: item.haystack) else { return nil }
            return (item, s)
        }
        return scored.sorted { $0.1 < $1.1 }.map { $0.0 }
    }

    var body: some View {
        let list = results
        VStack(spacing: 0) {
            HStack(spacing: 10) {
                Image(systemName: "magnifyingglass").foregroundStyle(Theme.muted)
                TextField("Jump to an agent, host or action…", text: $query)
                    .textFieldStyle(.plain)
                    .font(.title3)
                    .foregroundStyle(Theme.text)
                    .focused($fieldFocused)
                    .onSubmit { choose(list) }
                    .onChange(of: query) { _ in index = 0 }
            }
            .padding(14)
            Divider().overlay(Theme.line)
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(spacing: 0) {
                        ForEach(Array(list.enumerated()), id: \.element.id) { i, item in
                            row(item, selected: i == index, hovered: hoverID == item.id)
                                .id(item.id)
                                .onTapGesture { index = i; choose(list) }
                                .onHover { inside in
                                    if inside { hoverID = item.id } else if hoverID == item.id { hoverID = nil }
                                }
                        }
                        if list.isEmpty {
                            Text("No matches").foregroundStyle(Theme.muted).padding(20)
                        }
                    }
                }
                .onChange(of: index) { i in
                    if i >= 0 && i < list.count { proxy.scrollTo(list[i].id) }
                }
            }
            // Arrow keys work while the text field has focus.
            HStack(spacing: 0) {
                Button("") { move(-1, list.count) }.keyboardShortcut(.upArrow, modifiers: [])
                Button("") { move(1, list.count) }.keyboardShortcut(.downArrow, modifiers: [])
                Button("") { dismiss() }.keyboardShortcut(.cancelAction)
            }
            .frame(width: 0, height: 0).opacity(0).accessibilityHidden(true)
        }
        .frame(width: 560, height: 420)
        .background(Theme.canvas)
        .onAppear { fieldFocused = true }
    }

    private func row(_ item: PaletteItem, selected: Bool, hovered: Bool) -> some View {
        HStack(spacing: 10) {
            Image(systemName: item.icon).frame(width: 20).foregroundStyle(selected ? Theme.text : Theme.muted)
            Text(item.title).foregroundStyle(Theme.text).lineLimit(1)
            Spacer()
            Text(item.subtitle).font(.caption).foregroundStyle(selected ? Theme.text : Theme.muted).lineLimit(1)
        }
        .padding(.horizontal, 14).padding(.vertical, 8)
        .background(selected ? Theme.line : (hovered ? Theme.panel : Color.clear))
        .contentShape(Rectangle())
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }

    private func move(_ d: Int, _ count: Int) {
        guard count > 0 else { return }
        index = min(max(index + d, 0), count - 1)
    }

    private func choose(_ list: [PaletteItem]) {
        guard index >= 0 && index < list.count else { return }
        let item = list[index]
        dismiss()
        // let the palette sheet close before presenting another sheet
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.35) { item.run() }
    }
}
