import SwiftUI
import AppKit
import SwiftTerm

// MARK: - Live terminal (SwiftTerm running a `tade` command on a real PTY)

/// Container that hosts SwiftTerm's `LocalProcessTerminalView` unsubclassed (SwiftTerm's members are `public`,
/// not `open`, so they can't be overridden from this module). It adds two things from the outside:
///  - focus reporting (window key state + window.firstResponder, observed via KVO) so the view can draw a ring;
///  - ⌘-shortcuts (⌘K ⌘J ⌘F ⌘⇧M ⌘.) go to the app menu instead of the PTY, via a local key-down monitor;
///  - optionally, it is read-only: keys and ⌘V never reach the program, typed characters are only reported.
final class TermHost: NSView {
    let terminal: LocalProcessTerminalView
    var onFocusChange: ((Bool) -> Void)?
    /// Set before the view is in a window (⌘J / reply-and-advance): take keyboard focus as soon as it is mounted.
    var focusOnMount = false
    /// Set for the read-only viewer: a typed q, Ctrl-C or Ctrl-D would end it, so no key reaches it. Called for a
    /// typed character.
    var onTypedKey: (() -> Void)?

    private var frObservation: NSKeyValueObservation?
    private var notifTokens: [NSObjectProtocol] = []
    private var monitor: Any?
    private var lastFocused = false

    init(terminal: LocalProcessTerminalView) {
        self.terminal = terminal
        super.init(frame: NSRect(x: 0, y: 0, width: 800, height: 500))
        terminal.frame = bounds
        terminal.autoresizingMask = [.width, .height]
        addSubview(terminal)
    }

    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    deinit { teardown() }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        teardown()
        guard let w = window else { return }
        frObservation = w.observe(\.firstResponder, options: [.new]) { [weak self] _, _ in
            DispatchQueue.main.async { self?.updateFocus() }
        }
        let nc = NotificationCenter.default
        for name in [NSWindow.didBecomeKeyNotification, NSWindow.didResignKeyNotification] {
            notifTokens.append(nc.addObserver(forName: name, object: w, queue: .main) { [weak self] _ in
                self?.updateFocus()
            })
        }
        monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] (event: NSEvent) -> NSEvent? in
            guard let self else { return event }
            return self.route(event)
        }
        updateFocus()
        if focusOnMount {
            focusOnMount = false
            DispatchQueue.main.async { [weak self] in self?.focusTerminal() }
        }
    }

    /// Put the keyboard in the terminal (typing works immediately after ⌘J).
    func focusTerminal() {
        guard let w = window else { return }
        w.makeFirstResponder(terminal)
    }

    private func teardown() {
        frObservation?.invalidate()
        frObservation = nil
        for t in notifTokens { NotificationCenter.default.removeObserver(t) }
        notifTokens.removeAll()
        if let m = monitor { NSEvent.removeMonitor(m) }
        monitor = nil
    }

    private func updateFocus() {
        var f = false
        if let w = window, w.isKeyWindow, let r = w.firstResponder as? NSView {
            f = (r === terminal) || r.isDescendant(of: terminal)
        }
        if f != lastFocused {
            lastFocused = f
            onFocusChange?(f)
        }
    }

    private func route(_ event: NSEvent) -> NSEvent? {
        if swallowed(event) { return nil }
        return routeCommandKey(event)
    }

    private func swallowed(_ event: NSEvent) -> Bool {
        guard let typed = onTypedKey, let w = window, event.window === w, lastFocused else { return false }
        let flags: NSEvent.ModifierFlags = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        if flags.contains(.command) {
            // Pasted text would reach the viewer too; the other shortcuts go their usual way.
            return (event.charactersIgnoringModifiers ?? "").lowercased() == "v"
        }
        if TermHost.isTyping(event) { typed() }
        return true
    }

    /// A character, not a shortcut, a control key, an arrow or a function key.
    static func isTyping(_ event: NSEvent) -> Bool {
        let m: NSEvent.ModifierFlags = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        if m.contains(.command) || m.contains(.control) { return false }
        guard let first = event.characters?.unicodeScalars.first else { return false }
        let code: UInt32 = first.value
        let functionKeys: ClosedRange<UInt32> = 0xF700...0xF8FF
        return code >= 0x20 && code != 0x7F && !functionKeys.contains(code)
    }

    /// App-level shortcuts must not reach the PTY. Copy/paste/select-all/cut are left to the terminal.
    private func routeCommandKey(_ event: NSEvent) -> NSEvent? {
        guard let w = window, event.window === w, lastFocused else { return event }
        let m = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        guard m.contains(.command) else { return event }
        let key = (event.charactersIgnoringModifiers ?? "").lowercased()
        if ["c", "v", "a", "x"].contains(key) { return event }
        if ["k", "j", "f", "m", ".", "y", "1", "2", "3", "4", "5", "0", "-", "=", "+"].contains(key) {
            if NSApp.mainMenu?.performKeyEquivalent(with: event) == true { return nil }
        }
        return event
    }
}

/// One live terminal running `tade <args>`: `term <agent>` for an agent, `follow <ref>` for a "From Claude" session.
/// An `.id(…)` on the call site makes SwiftUI build a fresh view (and terminate the old process) whenever the
/// selection changes or the user taps Reconnect, so at most one such client is alive at a time.
struct LiveTerminalView: NSViewRepresentable {
    @EnvironmentObject var engine: Engine
    let args: [String]
    var fontSize: CGFloat = 13
    @Binding var focused: Bool
    @Binding var disconnected: Bool
    var onTypedKey: (() -> Void)? = nil
    /// Take the keyboard when the view appears, unless the row was reached with a key press.
    var takesKeyboard: Bool = false

    /// Moving through the sidebar with the arrow keys must leave the keyboard there.
    static var selectedByKey: Bool {
        let type: NSEvent.EventType? = NSApp.currentEvent?.type
        return type == .keyDown || type == .keyUp
    }

    final class Coordinator: NSObject, LocalProcessTerminalViewDelegate {
        var parent: LiveTerminalView
        var closing = false
        var lastFont: CGFloat = 13
        var lastToken = 0
        init(_ p: LiveTerminalView) { parent = p }

        func sizeChanged(source: LocalProcessTerminalView, newCols: Int, newRows: Int) {}
        func setTerminalTitle(source: LocalProcessTerminalView, title: String) {}
        func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {}
        func processTerminated(source: TerminalView, exitCode: Int32?) {
            DispatchQueue.main.async {
                if self.closing { return }
                self.parent.disconnected = true
            }
        }
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    static func environment() -> [String] {
        var e = Shell.environment
        e["TERM"] = "xterm-256color"
        e["COLORTERM"] = "truecolor"
        e["LANG"] = "en_US.UTF-8"
        e["LC_ALL"] = "en_US.UTF-8"
        e.removeValue(forKey: "TMUX")
        return e.map { "\($0.key)=\($0.value)" }
    }

    static func terminalFont(_ size: CGFloat) -> NSFont {
        NSFont(name: "SFMono-Regular", size: size) ?? NSFont.monospacedSystemFont(ofSize: size, weight: .regular)
    }

    func makeNSView(context: Context) -> TermHost {
        let t = LocalProcessTerminalView(frame: NSRect(x: 0, y: 0, width: 800, height: 500))
        t.processDelegate = context.coordinator
        context.coordinator.lastFont = fontSize
        context.coordinator.lastToken = engine.focusToken
        t.font = LiveTerminalView.terminalFont(fontSize)
        t.nativeBackgroundColor = NSColor(Theme.canvas)
        t.nativeForegroundColor = NSColor(Theme.text)
        let host = TermHost(terminal: t)
        host.onTypedKey = onTypedKey
        if takesKeyboard && !LiveTerminalView.selectedByKey { host.focusOnMount = true }
        if engine.focusPending { host.focusOnMount = true; engine.focusPending = false }
        let binding = $focused
        host.onFocusChange = { f in
            DispatchQueue.main.async { if binding.wrappedValue != f { binding.wrappedValue = f } }
        }
        t.startProcess(executable: Shell.tadePath, args: args, environment: LiveTerminalView.environment())
        return host
    }

    func updateNSView(_ v: TermHost, context: Context) {
        let c = context.coordinator
        c.parent = self
        v.onTypedKey = onTypedKey
        if c.lastFont != fontSize {
            c.lastFont = fontSize
            v.terminal.font = LiveTerminalView.terminalFont(fontSize)
        }
        if c.lastToken != engine.focusToken {
            c.lastToken = engine.focusToken
            engine.focusPending = false
            DispatchQueue.main.async { v.focusTerminal() }
        }
    }

    static func dismantleNSView(_ v: TermHost, coordinator: Coordinator) {
        coordinator.closing = true
        v.onFocusChange = nil
        v.onTypedKey = nil
        defer { MemRelief.run() }
        v.terminal.process.terminate() // SIGTERM → tmux client exits → the grouped viewer session destroys itself
    }
}

// MARK: - Message sheet (agent-to-agent bus; ⌘⇧M)

struct MessageSheet: View {
    @EnvironmentObject var engine: Engine
    @Environment(\.dismiss) private var dismiss
    @State private var text = ""

    private var trimmed: String { text.trimmingCharacters(in: .whitespacesAndNewlines) }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let a = engine.selected {
                Text("Message \(a.displayName)").font(.title3.weight(.semibold))
                Text("Sent over the tade bus and kept in its inbox. To type into the agent itself, click its terminal.")
                    .font(.caption).foregroundStyle(.secondary)
                TextEditor(text: $text)
                    .font(.body)
                    .frame(minHeight: 110)
                    .overlay(RoundedRectangle(cornerRadius: 6).stroke(Theme.line))
                HStack {
                    Spacer()
                    Button("Cancel") { dismiss() }.keyboardShortcut(.cancelAction)
                    Button("Send") {
                        engine.message(trimmed, to: a)
                        dismiss()
                    }
                    .keyboardShortcut(.return, modifiers: .command)
                    .buttonStyle(RunButtonStyle())
                    .disabled(trimmed.isEmpty)
                }
            } else {
                Text("Select an agent first.")
                Button("Close") { dismiss() }
            }
        }
        .padding(20)
        .frame(width: 440)
    }
}
