import SwiftUI
import AppKit

// MARK: - Review (F5/F6): numbered diff, click a line to leave a note for the agent

struct ReviewSheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    let agent: Agent
    @State private var files: [ReviewFile] = []
    @State private var raw: String?
    @State private var loading = true
    @State private var noteKey: String?
    @State private var noteText = ""
    @State private var drafting = false

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("Review · \(agent.displayName)").font(.headline).foregroundStyle(Theme.text)
                Spacer()
                Button {
                    drafting = true
                    engine.runResult(["commit", agent.name]) { ok, out in
                        drafting = false
                        let msg = out.trimmingCharacters(in: .whitespacesAndNewlines)
                        engine.flash(ok ? "Commit: " + msg : msg, error: !ok, seconds: 10)
                    }
                } label: {
                    if drafting { ProgressView().controlSize(.small) }
                    else { Label("Draft commit", systemImage: "text.badge.checkmark") }
                }
                .disabled(drafting)
                .help("Ask the ops agent for a commit message and commit in this worktree (never pushes)")
                Button("Close") { dismiss() }.keyboardShortcut(.cancelAction)
            }
            if !files.isEmpty {
                Text("Click a line to leave a note for \(agent.displayName).").font(.caption).foregroundStyle(Theme.muted)
            }
            Group {
                if loading {
                    ProgressView().frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if !files.isEmpty {
                    ScrollView {
                        LazyVStack(alignment: .leading, spacing: 0) {
                            ForEach(Array(files.enumerated()), id: \.offset) { _, f in
                                Text(f.file)
                                    .font(.system(size: 12, weight: .semibold, design: .monospaced))
                                    .foregroundStyle(Theme.text)
                                    .frame(maxWidth: .infinity, alignment: .leading)
                                    .padding(.horizontal, 10).padding(.vertical, 5)
                                    .background(Theme.panel)
                                ForEach(Array((f.lines ?? []).enumerated()), id: \.offset) { _, l in
                                    lineRow(file: f.file, line: l)
                                }
                            }
                        }
                    }
                } else if let raw, !raw.isEmpty {
                    ScrollView {
                        Text(ANSI.parse(raw))
                            .font(.system(size: 12, design: .monospaced))
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(10)
                    }
                } else {
                    Text("(no changes)").foregroundStyle(Theme.muted).frame(maxWidth: .infinity, maxHeight: .infinity)
                }
            }
            .background(Theme.canvas)
        }
        .padding(16)
        .background(Theme.canvas)
        .frame(width: 820, height: 600)
        .onAppear(perform: load)
    }

    private func color(_ kind: String) -> Color {
        switch kind {
        case "+": return Theme.run
        case "-": return Theme.error
        default: return Theme.muted
        }
    }

    private func lineRow(file: String, line l: ReviewLine) -> some View {
        let key = "\(file):\(l.n)"
        return Button {
            noteText = ""
            noteKey = key
        } label: {
            HStack(alignment: .top, spacing: 8) {
                Text(String(l.n))
                    .foregroundStyle(Theme.muted)
                    .frame(width: 48, alignment: .trailing)
                Text(l.kind.isEmpty ? " " : l.kind)
                    .fontWeight(.bold)
                    .foregroundStyle(color(l.kind))
                    .frame(width: 12)
                Text(l.text)
                    .foregroundStyle(l.kind == "+" || l.kind == "-" ? color(l.kind) : Theme.text)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .font(.system(size: 12, design: .monospaced))
            .padding(.horizontal, 10).padding(.vertical, 1)
            .background(l.kind == "+" ? Theme.run.opacity(0.10) : l.kind == "-" ? Theme.error.opacity(0.10) : Color.clear)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel("\(file) line \(l.n), \(l.kind == "+" ? "added" : l.kind == "-" ? "removed" : "context"): \(l.text)")
        .popover(isPresented: Binding(get: { noteKey == key }, set: { if !$0 && noteKey == key { noteKey = nil } })) {
            NoteField(title: key, text: $noteText) {
                let t = noteText.trimmingCharacters(in: .whitespacesAndNewlines)
                noteKey = nil
                guard !t.isEmpty else { return }
                engine.run(["note", agent.name, key, t], ok: "Note sent to \(agent.displayName)")
            }
        }
    }

    private func load() {
        loading = true
        engine.runResult(["review", agent.name, "--json"]) { ok, out in
            if ok, let d = out.data(using: .utf8), let r = try? JSONDecoder().decode(ReviewResult.self, from: d) {
                files = (r.files ?? []).filter { !($0.lines ?? []).isEmpty }
                loading = false
            } else {
                // engine without `review --json`: fall back to the plain diff
                engine.runCapture(["diff", agent.name]) { text in
                    raw = text
                    loading = false
                }
            }
        }
    }
}

struct NoteField: View {
    let title: String
    @Binding var text: String
    let send: () -> Void
    @FocusState private var focused: Bool
    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Note on \(title)").font(.caption).foregroundStyle(.secondary)
            HStack {
                TextField("What should change?", text: $text)
                    .textFieldStyle(.roundedBorder)
                    .focused($focused)
                    .frame(width: 280)
                    .onSubmit(send)
                Button("Send", action: send)
                    .buttonStyle(RunButtonStyle())
                    .disabled(text.trimmingCharacters(in: .whitespaces).isEmpty)
            }
        }
        .padding(12)
        .onAppear { focused = true }
    }
}
