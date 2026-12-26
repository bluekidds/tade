import SwiftUI
import AppKit
import SwiftTerm

// MARK: - Live terminal (SwiftTerm running a `tade` command on a real PTY)

/// Container that hosts SwiftTerm's `LocalProcessTerminalView` unsubclassed (SwiftTerm's members are `public`,
/// not `open`, so they can't be overridden from this module). It keeps an inset around the terminal in the terminal's
/// background colour and hides its scroller, and adds two things from the outside:
///  - focus reporting (window key state + window.firstResponder, observed via KVO) so the view can draw a ring;
///  - ⌘-shortcuts (⌘K ⌘J ⌘F ⌘⇧M ⌘.) go to the app menu instead of the PTY, via a local key-down monitor;
///  - optionally, it is passive (a conversation from elsewhere): it never keeps the keyboard, so no key and no paste
///    reaches the program; its text can still be selected and copied.
final class TermHost: NSView {
    /// Space between the text and the edge of the pane (and the focus ring).
    static let insetX: CGFloat = 12
    static let insetY: CGFloat = 8

    let terminal: LocalProcessTerminalView
    var onFocusChange: ((Bool) -> Void)?
    /// Set before the view is in a window (⌘J / reply-and-advance): take keyboard focus as soon as it is mounted.
    var focusOnMount = false
    /// Set for the read-only viewer: a typed q, Ctrl-C or Ctrl-D would end it, so it never keeps the keyboard.
    var passive: Bool = false
    /// The passive viewer was clicked and gave the keyboard away: the owner may put it somewhere.
    var onPassiveFocus: (() -> Void)?

    private var frObservation: NSKeyValueObservation?
    private var notifTokens: [NSObjectProtocol] = []
    private var monitor: Any?
    private var lastFocused = false

    init(terminal: LocalProcessTerminalView) {
        self.terminal = terminal
        super.init(frame: NSRect(x: 0, y: 0, width: 800, height: 500))
        hideScroller() // before the first layout: a hidden scroller takes no columns
        addSubview(terminal)
        placeTerminal()
    }

    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    deinit { teardown() }

    /// SwiftTerm's own NSScroller is private; it is reached as a subview. The pinned 1.x versions that build with
    /// Swift 6.1 show it as a grey strip and keep columns free for it, unless it is hidden. The wheel scrolls
    /// without it. Newer versions hide it themselves and show it only while scrolling.
    private func hideScroller() {
        for case let scroller as NSScroller in terminal.subviews { scroller.isHidden = true }
    }

    /// The terminal takes its columns and rows from its own frame, so they follow the inset.
    private func placeTerminal() {
        let w: CGFloat = bounds.width - 2 * TermHost.insetX
        let h: CGFloat = bounds.height - 2 * TermHost.insetY
        guard w > 0, h > 0 else { return }
        terminal.frame = NSRect(x: TermHost.insetX, y: TermHost.insetY, width: w, height: h)
    }

    override func setFrameSize(_ newSize: NSSize) {
        super.setFrameSize(newSize)
        placeTerminal()
    }

    /// The inset has the terminal's background colour.
    override func draw(_ dirtyRect: NSRect) {
        terminal.nativeBackgroundColor.setFill()
        bounds.intersection(dirtyRect).fill()
    }

    /// A click in the inset does what a click on the text does.
    override func mouseDown(with event: NSEvent) {
        if terminal.frame.contains(convert(event.locationInWindow, from: nil)) {
            super.mouseDown(with: event) // passed on by the terminal, which has handled it
        } else if passive {
            onPassiveFocus?()
        } else {
            focusTerminal()
        }
    }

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
        if f && passive {
            giveUpKeyboard()
            f = false
        }
        if f != lastFocused {
            lastFocused = f
            onFocusChange?(f)
        }
    }

    private func route(_ event: NSEvent) -> NSEvent? {
        if passive { return routePassive(event) }
        return routeCommandKey(event)
    }

    private var holdsKeyboard: Bool {
        guard let r = window?.firstResponder as? NSView else { return false }
        return r === terminal || r.isDescendant(of: terminal)
    }

    private func giveUpKeyboard() {
        guard holdsKeyboard, let w = window else { return }
        w.makeFirstResponder(nil)
        onPassiveFocus?()
    }

    /// No key reaches the viewer. ⌘C copies its selection when the field has none of its own.
    private func routePassive(_ event: NSEvent) -> NSEvent? {
        guard let w = window, event.window === w, w.attachedSheet == nil else { return event }
        let flags: NSEvent.ModifierFlags = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        if flags.contains(.command) {
            let key: String = (event.charactersIgnoringModifiers ?? "").lowercased()
            if key == "c" && copySelection(w) { return nil }
            if key == "v" && holdsKeyboard { giveUpKeyboard() } // pasted text goes to the field, never to the viewer
            return event
        }
        if holdsKeyboard {
            giveUpKeyboard()
            // Only a typed character follows the keyboard; q, Ctrl-C and the like are dropped.
            return TermHost.isTyping(event) && !holdsKeyboard ? event : nil
        }
        return event
    }

    private func copySelection(_ w: NSWindow) -> Bool {
        if let field = w.firstResponder as? NSTextView, field.selectedRange().length > 0 { return false }
        guard let text = terminal.getSelection(), !text.isEmpty else { return false }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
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

/// One live terminal running `tade <args>`: `term <agent>` for an agent, `follow <ref>` for a conversation elsewhere.
/// An `.id(…)` on the call site makes SwiftUI build a fresh view (and terminate the old process) whenever the
/// selection changes or the user taps Reconnect, so at most one such client is alive at a time.
struct LiveTerminalView: NSViewRepresentable {
    @EnvironmentObject var engine: Engine
    let args: [String]
    var fontSize: CGFloat = 13
    @Binding var focused: Bool
    @Binding var disconnected: Bool
    /// Read-only: no caret, never first responder.
    var passive: Bool = false
    var onPassiveFocus: (() -> Void)? = nil
    /// The agent shown, for `Engine.insert`.
    var agentName: String? = nil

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
        var lastInsert = 0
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
        #if UITEST
        t.bellStyle = .none
        #endif
        context.coordinator.lastFont = fontSize
        context.coordinator.lastToken = engine.focusToken
        t.font = LiveTerminalView.terminalFont(fontSize)
        t.nativeBackgroundColor = NSColor(Theme.canvas)
        t.nativeForegroundColor = NSColor(Theme.text)
        let host = TermHost(terminal: t)
        host.passive = passive
        host.onPassiveFocus = onPassiveFocus
        if !passive && engine.focusPending { host.focusOnMount = true; engine.focusPending = false }
        context.coordinator.lastInsert = engine.pendingInsert?.id ?? 0
        let binding = $focused
        host.onFocusChange = { f in
            DispatchQueue.main.async { if binding.wrappedValue != f { binding.wrappedValue = f } }
        }
        t.startProcess(executable: Shell.tadePath, args: args, environment: LiveTerminalView.environment())
        if passive {
            // Nothing to type into: hide the cursor (the viewer prints plain text and never shows it again).
            t.caretColor = NSColor.clear
            t.feed(text: "\u{1b}[?25l")
        }
        return host
    }

    func updateNSView(_ v: TermHost, context: Context) {
        let c = context.coordinator
        c.parent = self
        v.onPassiveFocus = onPassiveFocus
        if c.lastFont != fontSize {
            c.lastFont = fontSize
            v.terminal.font = LiveTerminalView.terminalFont(fontSize)
        }
        if !passive && c.lastToken != engine.focusToken {
            c.lastToken = engine.focusToken
            engine.focusPending = false
            DispatchQueue.main.async { v.focusTerminal() }
        }
        if let p = engine.pendingInsert, p.id != c.lastInsert {
            c.lastInsert = p.id
            if !passive && p.agent == agentName {
                // A bracketed paste without Enter: the text lands in the input line and is not sent.
                let clean: String = String(String.UnicodeScalarView(p.text.unicodeScalars.filter { (u: Unicode.Scalar) -> Bool in
                    u == "\n" || u == "\t" || (u.value >= 0x20 && !(0x7F...0x9F).contains(u.value))
                })).replacingOccurrences(of: "\n", with: "\r")
                DispatchQueue.main.async {
                    v.terminal.send(txt: "\u{1b}[200~" + clean + "\u{1b}[201~")
                    v.focusTerminal()
                }
            }
        }
    }

    static func dismantleNSView(_ v: TermHost, coordinator: Coordinator) {
        coordinator.closing = true
        v.onFocusChange = nil
        v.onPassiveFocus = nil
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
