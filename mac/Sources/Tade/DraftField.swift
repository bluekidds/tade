import SwiftUI
import AppKit

// AC-ELSEWHERE: the input field is a native NSTextView so that input methods (Chinese and others) work, and the
// keys typed over a conversation are handed to it.

/// Lets the key catcher and the conversation reach the field that is on screen.
final class FieldRef {
    weak var view: NSTextView?

    /// Put the keyboard into the field; false when there is none.
    @MainActor @discardableResult func focus() -> Bool {
        guard let v = view, v.isEditable, let w = v.window else { return false }
        return w.makeFirstResponder(v)
    }
}

/// NSTextView that also reports text an input method is still composing.
final class DraftTextView: NSTextView {
    var onComposing: (() -> Void)?
    var focusOnMount: Bool = false
    var onFocus: ((Bool) -> Void)?
    /// Whether an input method is composing: Return is its own then.
    var onMarked: ((Bool) -> Void)?

    override func becomeFirstResponder() -> Bool {
        let ok = super.becomeFirstResponder()
        if ok { report() }
        return ok
    }

    override func resignFirstResponder() -> Bool {
        let ok = super.resignFirstResponder()
        if ok { report() }
        return ok
    }

    /// Said on the next turn, when the window has its new first responder and no view update is running.
    private func report() {
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.onFocus?(self.window?.firstResponder === self)
        }
    }

    override func setMarkedText(_ string: Any, selectedRange: NSRange, replacementRange: NSRange) {
        super.setMarkedText(string, selectedRange: selectedRange, replacementRange: replacementRange)
        onComposing?()
        reportMarked()
    }

    override func unmarkText() {
        super.unmarkText()
        reportMarked()
    }

    override func insertText(_ string: Any, replacementRange: NSRange) {
        super.insertText(string, replacementRange: replacementRange)
        reportMarked()
    }

    override func didChangeText() {
        super.didChangeText()
        reportMarked()
    }

    /// Said on the next turn: AppKit may call these during a view update, where no state may change.
    private func reportMarked() {
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.onMarked?(self.hasMarkedText())
        }
    }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        if focusOnMount && window != nil {
            focusOnMount = false
            DispatchQueue.main.async { [weak self] in
                guard let self else { return }
                self.window?.makeFirstResponder(self)
            }
        }
    }
}

/// Return: `onReturn`; Shift-Return: new line; Esc: `onCancel`. While an input method composes, both keys are its own.
struct DraftField: NSViewRepresentable {
    @EnvironmentObject var engine: Engine
    let fieldRef: FieldRef
    let text: String
    let editable: Bool
    let label: String
    let onText: (String) -> Void
    let onReturn: () -> Void
    let onCancel: () -> Void
    var onFocus: (Bool) -> Void = { _ in }
    var onMarked: (Bool) -> Void = { _ in }
    @Binding var height: CGFloat

    @MainActor final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: DraftField
        var lastToken: Int = 0
        init(_ p: DraftField) { parent = p }

        func textDidChange(_ notification: Notification) {
            guard let tv = notification.object as? NSTextView else { return }
            changed(tv)
        }

        func changed(_ tv: NSTextView) {
            parent.onText(tv.string)
            measure(tv)
        }

        func measure(_ tv: NSTextView) {
            guard let manager = tv.layoutManager, let container = tv.textContainer else { return }
            manager.ensureLayout(for: container)
            let used: CGFloat = manager.usedRect(for: container).height + tv.textContainerInset.height * 2
            let next: CGFloat = min(max(used, 22), 110)
            let binding: Binding<CGFloat> = parent.$height
            DispatchQueue.main.async {
                if abs(binding.wrappedValue - next) > 0.5 { binding.wrappedValue = next }
            }
        }

        func textView(_ textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
            #if UITEST
            // A control key the field has no use for ends in noop:, and AppKit beeps.
            if commandSelector == NSSelectorFromString("noop:") { return true }
            #endif
            if commandSelector == #selector(NSResponder.insertNewline(_:)) {
                if textView.hasMarkedText() { return false } // the input method's Return
                if NSApp.currentEvent?.modifierFlags.contains(.shift) == true {
                    textView.insertNewlineIgnoringFieldEditor(nil)
                    return true
                }
                parent.onReturn()
                return true
            }
            if commandSelector == #selector(NSResponder.cancelOperation(_:)) {
                if textView.hasMarkedText() { return false }
                parent.onCancel()
                return true
            }
            return false
        }
    }

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    func makeNSView(context: Context) -> NSScrollView {
        let frame = NSRect(x: 0, y: 0, width: 400, height: 22)
        let scroll = NSScrollView(frame: frame)
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        scroll.borderType = .noBorder

        let tv = DraftTextView(frame: frame)
        tv.isRichText = false
        tv.importsGraphics = false
        tv.allowsUndo = true
        tv.drawsBackground = false
        tv.isVerticallyResizable = true
        tv.isHorizontallyResizable = false
        tv.autoresizingMask = [.width]
        tv.minSize = NSSize(width: 0, height: 0)
        tv.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        tv.textContainer?.widthTracksTextView = true
        tv.textContainerInset = NSSize(width: 0, height: 2)
        tv.font = NSFont.monospacedSystemFont(ofSize: 13, weight: .regular)
        tv.textColor = NSColor(Theme.text)
        tv.insertionPointColor = NSColor(Theme.text)
        tv.isAutomaticQuoteSubstitutionEnabled = false
        tv.isAutomaticDashSubstitutionEnabled = false
        tv.isAutomaticTextReplacementEnabled = false
        tv.string = text
        tv.isEditable = editable
        tv.setAccessibilityLabel(label)
        tv.delegate = context.coordinator
        let coordinator: Coordinator = context.coordinator
        tv.onComposing = { [weak tv, weak coordinator] in
            if let tv, let coordinator { coordinator.changed(tv) }
        }
        tv.onFocus = onFocus
        tv.onMarked = onMarked
        scroll.documentView = tv
        fieldRef.view = tv
        coordinator.lastToken = engine.fieldFocusToken
        if engine.fieldFocusPending {
            engine.fieldFocusPending = false
            tv.focusOnMount = true
        }
        coordinator.measure(tv)
        return scroll
    }

    func updateNSView(_ scroll: NSScrollView, context: Context) {
        let c: Coordinator = context.coordinator
        c.parent = self
        guard let tv = scroll.documentView as? DraftTextView else { return }
        fieldRef.view = tv
        tv.isEditable = editable
        // Never replace the text under an input method.
        if !tv.hasMarkedText() && tv.string != text {
            tv.string = text
            c.measure(tv)
        }
        if c.lastToken != engine.fieldFocusToken {
            c.lastToken = engine.fieldFocusToken
            engine.fieldFocusPending = false
            DispatchQueue.main.async { [weak tv] in
                if let tv { tv.window?.makeFirstResponder(tv) }
            }
        }
    }
}

/// Watches the keys of the window while a conversation from elsewhere is shown. No text field has the keyboard then:
/// Return goes into the field; a character typed with the pointer over the conversation goes into the field, the first
/// one included; for a view-only conversation the character is dropped and `onBlocked` says so.
final class KeyCatcherView: NSView {
    var fieldRef: FieldRef?
    var viewOnly: Bool = false
    var onBlocked: (() -> Void)?
    private var monitor: Any?
    private var clicks: Any?

    override func hitTest(_ point: NSPoint) -> NSView? { nil }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        remove()
        if window == nil { return }
        monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] (event: NSEvent) -> NSEvent? in
            guard let self else { return event }
            return self.route(event)
        }
        // A click on the row that is already selected changes no selection, so it is watched here.
        clicks = NSEvent.addLocalMonitorForEvents(matching: .leftMouseDown) { [weak self] (event: NSEvent) -> NSEvent? in
            self?.clicked(event)
            return event
        }
    }

    private func clicked(_ event: NSEvent) {
        guard !viewOnly, let w = window, event.window === w, w.attachedSheet == nil,
              !event.modifierFlags.contains(.control) else { return }
        var view: NSView? = w.contentView?.superview?.hitTest(event.locationInWindow)
        while let v = view, !(v is NSTableView) { view = v.superview }
        guard let table = view as? NSTableView else { return }
        let row = table.row(at: table.convert(event.locationInWindow, from: nil))
        guard row >= 0, row == table.selectedRow else { return }
        DispatchQueue.main.async { [weak self] in self?.fieldRef?.focus() } // after the list has taken the click
    }

    private func remove() {
        if let m = monitor { NSEvent.removeMonitor(m) }
        monitor = nil
        if let m = clicks { NSEvent.removeMonitor(m) }
        clicks = nil
    }

    private func route(_ event: NSEvent) -> NSEvent? {
        guard let w = window, event.window === w, w.attachedSheet == nil else { return event }
        let flags: NSEvent.ModifierFlags = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        if flags.contains(.command) || flags.contains(.control) { return event }
        // The field itself, or the search field, has the keyboard.
        if w.firstResponder is NSTextView { return event }
        let isReturn: Bool = event.keyCode == 36 || event.keyCode == 76
        if isReturn {
            if !viewOnly && fieldRef?.focus() == true { return nil }
            return event
        }
        if !TermHost.isTyping(event) { return event }
        if viewOnly {
            onBlocked?()
            return nil
        }
        let pointer: NSPoint = convert(w.mouseLocationOutsideOfEventStream, from: nil)
        if bounds.contains(pointer) { fieldRef?.focus() }
        return event // delivered to whoever has the keyboard now
    }
}

struct KeyCatcher: NSViewRepresentable {
    let fieldRef: FieldRef
    let viewOnly: Bool
    let onBlocked: () -> Void

    func makeNSView(context: Context) -> KeyCatcherView {
        let v = KeyCatcherView(frame: .zero)
        v.fieldRef = fieldRef
        v.viewOnly = viewOnly
        v.onBlocked = onBlocked
        return v
    }

    func updateNSView(_ v: KeyCatcherView, context: Context) {
        v.fieldRef = fieldRef
        v.viewOnly = viewOnly
        v.onBlocked = onBlocked
    }
}
