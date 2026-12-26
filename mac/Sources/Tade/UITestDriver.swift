// The in-process twin of mac/uitest/drive.swift, for a Mac where no terminal may control another app. It is in the
// app only when built with -Xswiftc -DUITEST (see mac/uitest/inproc/run.sh) and runs only when TADE_UITEST names a
// picture folder. It posts events to the app's own queue, reads the app's own accessibility tree and draws its own
// windows into pictures, so it needs neither Accessibility nor Screen Recording. It does not move the real pointer.
#if UITEST
import AppKit
import SwiftUI

enum UITestDriver {
    static func startIfAsked() {
        guard let out = ProcessInfo.processInfo.environment["TADE_UITEST"], !out.isEmpty else { return }
        standIn()
        let t = Thread { Run(out: out).all() }
        t.stackSize = 4 << 20
        t.start()
    }
}

/// With the screen locked no app becomes active, and the first click on a window that is not key is dropped. For the
/// test the main window says it is key, and takes that first click.
private func standIn() {
    let isKey: @convention(block) (NSWindow) -> Bool = { w in
        if let dialog = NSApp.modalWindow { return w === dialog }
        return w.styleMask.contains(.resizable) && !(w is NSPanel) && w.isVisible
    }
    if let m = class_getInstanceMethod(NSWindow.self, #selector(getter: NSWindow.isKeyWindow)) {
        method_setImplementation(m, imp_implementationWithBlock(isKey))
    }
    // A posted key that no view takes makes AppKit beep, and someone near the Mac hears it. The test build stays quiet.
    let quiet: @convention(block) (NSResponder, Selector) -> Void = { _, _ in }
    let unhandled = NSSelectorFromString("noResponderFor:")
    for c in [NSResponder.self, NSWindow.self] as [AnyClass] {
        if let m = class_getInstanceMethod(c, unhandled) { method_setImplementation(m, imp_implementationWithBlock(quiet)) }
    }
}

private func takeFirstClick(_ view: NSView?) {
    var v = view
    let yes: @convention(block) (NSView, NSEvent?) -> Bool = { _, _ in true }
    while let x = v {
        class_replaceMethod(type(of: x), #selector(NSView.acceptsFirstMouse(for:)), imp_implementationWithBlock(yes), "B@:@")
        v = x.superview
    }
}

extension Notification.Name { static let uitestHover = Notification.Name("tade.uitest.hover") }

private struct Stop: Error { let why: String }

private struct Node {
    let role: String
    let texts: [String]
    let value: String
    let help: String // accessibility hint
    let frame: NSRect // screen coordinates, origin at the bottom
    let window: NSWindow
    var text: String { texts.joined(separator: " | ") }
    func has(_ s: String) -> Bool { texts.contains { $0.contains(s) } }
}

/// Runs on the main thread, also while a menu or a dialog holds the run loop.
private func onMain<T>(_ body: @escaping () -> T) -> T {
    if Thread.isMainThread { return body() }
    var result: T?
    let done = DispatchSemaphore(value: 0)
    CFRunLoopPerformBlock(CFRunLoopGetMain(), CFRunLoopMode.commonModes.rawValue) {
        result = body()
        done.signal()
    }
    CFRunLoopWakeUp(CFRunLoopGetMain())
    done.wait()
    return result!
}

private func pause(_ seconds: Double) { Thread.sleep(forTimeInterval: seconds) }

private let question = "Continue this conversation in Tade?"

private struct SecondCopy {
    let process: Process
    let file: String
    func stop() {
        try? FileManager.default.removeItem(atPath: file)
        if process.isRunning { process.terminate() }
    }
}

private final class Run {
    let out: String
    var lines: [String] = []
    var results: [(String, Bool, String)] = []
    var problems: [String] = []
    var current = ""
    var announcements: [String] = []
    var menu: NSMenu?
    let tadeBin = ProcessInfo.processInfo.environment["TADE_BIN"] ?? ""

    init(out: String) { self.out = out }

    func log(_ s: String) {
        lines.append(s)
        try? (lines.joined(separator: "\n") + "\n").write(toFile: out + "/log.txt", atomically: true, encoding: .utf8)
    }

    func tade(_ args: [String]) -> String {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: tadeBin)
        p.arguments = args
        let pipe = Pipe()
        p.standardOutput = pipe
        p.standardError = pipe
        do { try p.run() } catch { return "cannot run tade: \(error)" }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        p.waitUntilExit()
        return String(decoding: data, as: UTF8.self)
    }

    @discardableResult
    func waitFor(_ seconds: Double = 10, _ cond: () -> Bool) -> Bool {
        let end = Date().addingTimeInterval(seconds)
        while true {
            if cond() { return true }
            if Date() > end { return false }
            pause(0.2)
        }
    }

    // MARK: windows and the accessibility tree (main thread)

    var mainWindow: NSWindow? {
        NSApp.windows.filter { $0.isVisible && $0.styleMask.contains(.titled) && $0.styleMask.contains(.resizable) && !($0 is NSPanel) }
            .max { $0.frame.width * $0.frame.height < $1.frame.width * $1.frame.height }
    }
    /// The window that takes keys: a dialog, else a sheet, else the key window, else the main one.
    var keyTarget: NSWindow? {
        NSApp.modalWindow ?? mainWindow?.attachedSheet ?? NSApp.keyWindow ?? mainWindow
    }

    private func read(_ o: NSObject, _ name: String) -> Any? {
        o.responds(to: NSSelectorFromString(name)) ? o.value(forKey: name) : nil
    }

    private func walk(_ any: Any, _ window: NSWindow, _ depth: Int, _ into: inout [Node], _ seen: inout Set<ObjectIdentifier>) {
        guard depth < 60, into.count < 4000, let o = any as? NSObject, seen.insert(ObjectIdentifier(o)).inserted else { return }
        let role = (read(o, "accessibilityRole") as? String) ?? ""
        let value = (read(o, "accessibilityValue") as? String) ?? ""
        let texts = [read(o, "accessibilityTitle") as? String ?? "", read(o, "accessibilityLabel") as? String ?? "", value]
            .filter { !$0.isEmpty }
        let frame = (read(o, "accessibilityFrame") as? NSValue)?.rectValue ?? .zero
        let help = (read(o, "accessibilityHelp") as? String) ?? ""
        into.append(Node(role: role, texts: texts, value: value, help: help, frame: frame, window: window))
        for c in (read(o, "accessibilityChildren") as? [Any]) ?? [] { walk(c, window, depth + 1, &into, &seen) }
        // the rows of the sidebar's table are reached through the views
        for c in (o as? NSView)?.subviews ?? [] { walk(c, window, depth + 1, &into, &seen) }
    }

    private func tree(of window: NSWindow? = nil) -> [Node] {
        onMain {
            var into: [Node] = []
            var seen = Set<ObjectIdentifier>()
            let windows: [NSWindow] = window.map { [$0] } ?? NSApp.windows.filter { $0.isVisible }
            for w in windows {
                self.walk(w, w, 0, &into, &seen)
                if let v = w.contentView?.superview { self.walk(v, w, 1, &into, &seen) }
            }
            return into
        }
    }
    private func find(_ role: String? = nil, _ text: String) -> Node? {
        tree().first { (role == nil || $0.role == role!) && $0.has(text) }
    }
    func shows(_ text: String) -> Bool { find(nil, text) != nil }
    func dump() {
        for n in tree().prefix(400) where !n.text.isEmpty {
            log("     \(n.role) [\(Int(n.frame.minX)),\(Int(n.frame.minY)) \(Int(n.frame.width))x\(Int(n.frame.height))] \(n.text.prefix(120))")
        }
    }
    private func need(_ text: String, role: String? = nil, _ seconds: Double = 10) throws -> Node {
        var found: Node?
        waitFor(seconds) { found = find(role, text); return found != nil }
        guard let n = found else { throw Stop(why: "not on screen: \(role ?? "") \"\(text)\"") }
        return n
    }

    // MARK: state from the app's own objects

    var responder: NSResponder? { onMain { self.mainWindow?.firstResponder } }
    var fieldHasKeyboard: Bool { onMain { self.mainWindow?.firstResponder is DraftTextView } }
    var terminalHasKeyboard: Bool {
        onMain {
            var v = self.mainWindow?.firstResponder as? NSView
            while let x = v {
                if let host = x as? TermHost { return !host.passive }
                v = x.superview
            }
            return false
        }
    }
    var searchHasKeyboard: Bool {
        onMain { (self.mainWindow?.firstResponder as? NSTextView)?.delegate is NSSearchField }
    }
    var responderName: String { onMain { self.mainWindow?.firstResponder.map { String(describing: type(of: $0)) } ?? "-" } }

    private func views<T: NSView>(_ type: T.Type, _ root: NSView?) -> [T] {
        guard let root else { return [] }
        var found: [T] = []
        if let v = root as? T { found.append(v) }
        for s in root.subviews { found += views(type, s) }
        return found
    }
    var fieldView: DraftTextView? { onMain { self.views(DraftTextView.self, self.mainWindow?.contentView).first } }
    var fieldValue: String { onMain { self.views(DraftTextView.self, self.mainWindow?.contentView).first?.string ?? "<no field>" } }
    var fieldLabel: String { onMain { self.views(DraftTextView.self, self.mainWindow?.contentView).first?.accessibilityLabel() ?? "" } }

    // MARK: the embedded terminal

    var terminalHost: TermHost? { onMain { self.views(TermHost.self, self.mainWindow?.contentView).first } }

    /// The text keeps its distance from the edges, and no scroller shows while there is nothing to scroll.
    func checkTerminalLook() {
        waitFor(5) { terminalHost != nil }
        guard let host = terminalHost else { check(false, "no embedded terminal"); return }
        onMain {
            let outer = host.bounds
            let inner = host.terminal.frame
            let inset = min(inner.minX - outer.minX, outer.maxX - inner.maxX, inner.minY - outer.minY, outer.maxY - inner.maxY)
            self.check(inset >= 8, "terminal inset is \(inset) pt: \(inner) in \(outer)")
            let shown = self.views(NSScroller.self, host.terminal).filter { !$0.isHiddenOrHasHiddenAncestor && $0.alphaValue > 0 }
            self.check(shown.isEmpty || host.terminal.canScroll, "a scroller shows with nothing to scroll")
        }
    }

    /// Whether a button "Continue here" says that Return presses it.
    private func continueTakesReturn() -> Bool {
        tree().contains { $0.has("Continue here") && $0.help.contains("Return continues") }
    }

    /// A click left of the text, inside the inset.
    func clickTerminalInset() {
        guard let host = terminalHost else { check(false, "no embedded terminal"); return }
        let at: NSPoint? = onMain {
            guard let w = host.window else { return nil }
            return w.convertPoint(toScreen: host.convert(NSPoint(x: 4, y: host.bounds.midY), to: nil))
        }
        if let at { click(at) }
    }

    // MARK: events

    private func post(_ e: NSEvent?) {
        guard let e else { log("   ✗ could not make an event"); return }
        onMain { NSApp.postEvent(e, atStart: false) }
    }

    /// Screen coordinates.
    func click(_ p: NSPoint, in window: NSWindow? = nil, right: Bool = false) {
        guard let w = window ?? onMain({ self.mainWindow }) else { return }
        let at = onMain { w.convertPoint(fromScreen: p) }
        onMain { takeFirstClick(w.contentView?.superview?.hitTest(at)) }
        log("   click \(right ? "right " : "")at \(Int(at.x)),\(Int(at.y)) hits \(onMain { (w.contentView?.superview?.hitTest(at)).map { String(describing: type(of: $0)).prefix(60) } ?? "-" }), key window \(onMain { w.isKeyWindow }), selected \(selected())")
        let kinds: [NSEvent.EventType] = right ? [.rightMouseDown, .rightMouseUp] : [.leftMouseDown, .leftMouseUp]
        for kind in kinds {
            post(NSEvent.mouseEvent(with: kind, location: at, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                                    windowNumber: onMain { w.windowNumber }, context: nil, eventNumber: 0, clickCount: 1,
                                    pressure: kind == .leftMouseDown || kind == .rightMouseDown ? 1 : 0))
        }
        pause(0.5)
    }
    private func click(_ n: Node, right: Bool = false) {
        click(NSPoint(x: n.frame.midX, y: n.frame.midY), in: n.window, right: right)
    }

    func key(_ code: UInt16, _ chars: String, _ flags: NSEvent.ModifierFlags = [], plain: String? = nil) {
        let number = onMain { self.keyTarget?.windowNumber ?? 0 }
        for kind in [NSEvent.EventType.keyDown, .keyUp] {
            post(NSEvent.keyEvent(with: kind, location: .zero, modifierFlags: flags, timestamp: ProcessInfo.processInfo.systemUptime,
                                  windowNumber: number, context: nil, characters: chars,
                                  charactersIgnoringModifiers: plain ?? chars, isARepeat: false, keyCode: code))
            pause(0.02)
        }
        pause(0.12)
    }
    func ret() { key(36, "\r") }
    func esc() { key(53, "\u{1b}") }
    func down() { key(125, "\u{F701}", [.numericPad, .function]) }
    func typeText(_ s: String) {
        let codes: [Character: UInt16] = ["a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11,
                                          "q": 12, "w": 13, "e": 14, "r": 15, "y": 16, "t": 17, "o": 31, "u": 32, "i": 34,
                                          "p": 35, "l": 37, "j": 38, "k": 40, "n": 45, "m": 46, " ": 49]
        for c in s { key(codes[c] ?? 0, String(c)) }
    }

    // MARK: pictures

    /// The whole window, title bar included, at 2x, drawn by the views themselves. Drawing the window in one go leaves
    /// the detail area empty, so it is drawn apart and laid on top; both lie on the canvas colour (a terminal's
    /// background belongs to its layer and is not drawn).
    private func draw(_ w: NSWindow, _ name: String, detail: Bool = true) {
        onMain {
            guard let v = w.contentView?.superview ?? w.contentView, v.bounds.width > 1, v.bounds.height > 1,
                  let whole = self.bitmap(v.bounds.size), let rep = self.bitmap(v.bounds.size),
                  let ctx = NSGraphicsContext(bitmapImageRep: rep) else { return }
            w.displayIfNeeded()
            v.cacheDisplay(in: v.bounds, to: whole)
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = ctx
            NSColor(Theme.canvas).setFill()
            NSRect(origin: .zero, size: v.bounds.size).fill()
            _ = whole.draw(in: v.bounds, from: .zero, operation: .sourceOver, fraction: 1, respectFlipped: false, hints: nil)
            if detail, let split = self.views(NSSplitView.self, w.contentView).first,
               let host = split.subviews.last(where: { $0.frame.width > 300 })?.subviews.first,
               host.bounds.height > 1, let own = self.bitmap(host.bounds.size) {
                host.cacheDisplay(in: host.bounds, to: own)
                var at = host.convert(host.bounds, to: v)
                if v.isFlipped { at.origin.y = v.bounds.height - at.maxY }
                _ = own.draw(in: at, from: .zero, operation: .sourceOver, fraction: 1, respectFlipped: false, hints: nil)
            }
            NSGraphicsContext.restoreGraphicsState()
            try? rep.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: self.out + "/" + name + ".png"))
        }
    }
    private func bitmap(_ size: NSSize) -> NSBitmapImageRep? {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(size.width * 2), pixelsHigh: Int(size.height * 2),
                                   bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
                                   colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)
        rep?.size = size
        return rep
    }
    func picture(_ name: String) {
        if let w = onMain({ self.mainWindow }) { draw(w, name) } else { log("no window to take a picture of") }
    }
    func otherPictures(_ name: String) {
        let others = onMain { NSApp.windows.filter { $0.isVisible && $0 !== self.mainWindow && $0.frame.width > 100 && $0.frame.height > 50 } }
        for (i, w) in others.enumerated() { draw(w, "\(name)-window\(i + 1)") }
    }

    // MARK: steps

    func check(_ ok: Bool, _ what: String) {
        if !ok {
            problems.append(what)
            log("   ✗ " + what)
        }
    }
    func note(_ s: String) { log("   note: " + s) }

    func step(_ id: String, _ name: String, _ body: () throws -> Void) {
        current = "\(id)-\(name)"
        problems = []
        log("== \(current)")
        do { try body() } catch let s as Stop { check(false, s.why) } catch { check(false, "\(error)") }
        pause(0.3)
        log("   sizes: \(onMain { () -> String in guard let w = self.mainWindow, let t = self.table, let sc = t.enclosingScrollView else { return "-" }; return "window \(Int(w.frame.width))x\(Int(w.frame.height)) content \(Int(w.contentView?.frame.height ?? 0)) list \(sc.convert(sc.bounds, to: nil)) screen \(w.screen?.frame.size ?? .zero) min \(w.contentMinSize)" })")
        picture(current)
        if !problems.isEmpty {
            otherPictures(current)
            log("   responder: \(responderName), field: \(fieldValue)")
            log("   tree at the failure:")
            dump()
            esc()
            onMain { if NSApp.modalWindow != nil { NSApp.abortModal() } } // a dialog left open would fail every later step
        }
        results.append((current, problems.isEmpty, problems.joined(separator: "; ")))
    }

    // MARK: helpers for this app

    /// A sidebar row or header by the start of its accessibility text, searched in the list itself (the filter chips
    /// above it have the same words). The list builds only the rows near the view, so it is scrolled when needed.
    private func sidebar(_ start: String) -> Node? {
        if let n = listRow(start) { return n }
        for fraction in [0.0, 0.5, 1.0] {
            onMain {
                guard let t = self.table, t.numberOfRows > 0 else { return }
                t.scrollRowToVisible(Int(Double(t.numberOfRows - 1) * fraction))
            }
            pause(0.25)
            if let n = listRow(start) { return n }
        }
        return nil
    }
    var table: NSTableView? { views(NSTableView.self, mainWindow?.contentView).first }
    private func listRow(_ start: String) -> Node? {
        onMain {
            guard let t = self.table, let w = t.window else { return nil }
            var into: [Node] = []
            var seen = Set<ObjectIdentifier>()
            self.walk(t, w, 0, &into, &seen)
            return into.first { $0.frame.height > 0 && $0.texts.contains { $0.hasPrefix(start) } }
        }
    }
    private func rowIndex(_ n: Node) -> Int {
        onMain {
            guard let t = self.table, let w = t.window else { return -1 }
            return t.row(at: t.convert(w.convertPoint(fromScreen: NSPoint(x: n.frame.midX, y: n.frame.midY)), from: nil))
        }
    }
    /// The row is in the visible part of the list as it stands: nothing is scrolled here.
    private func rowOnScreen(_ start: String) -> Bool {
        guard let n = listRow(start) else { return false }
        let row = rowIndex(n)
        return onMain {
            guard let t = self.table, row >= 0 else { return false }
            return t.rows(in: t.visibleRect).contains(row)
        }
    }
    private func needRow(_ start: String, _ seconds: Double = 10) throws -> Node {
        var found: Node?
        waitFor(seconds) { found = sidebar(start); return found != nil }
        guard let n = found else { throw Stop(why: "no sidebar row \"\(start)\"") }
        return n
    }
    /// The row well inside the window (not under the footer), ready to be clicked.
    private func clickableRow(_ start: String) throws -> Node {
        let row = rowIndex(try needRow(start))
        onMain {
            guard let t = self.table, row >= 0 else { return }
            guard let scroll = t.enclosingScrollView else { return }
            let clip = scroll.contentView
            let end = t.frame.height - clip.bounds.height + scroll.contentInsets.bottom
            let y = max(-scroll.contentInsets.top, min(t.rect(ofRow: row).midY - clip.bounds.height / 2, end))
            self.log("   scroll row \(row) of \(t.numberOfRows): table \(t.frame.height), clip \(clip.bounds), insets \(scroll.contentInsets), to \(y)")
            clip.scroll(to: NSPoint(x: clip.bounds.minX, y: y))
            scroll.reflectScrolledClipView(clip)
        }
        pause(0.3)
        return try needRow(start)
    }
    func open(_ start: String) throws { click(try clickableRow(start)) }
    func openConversation(_ name: String) throws {
        try open(name + ", ")
        guard waitFor(8, { fieldLabel == "Type to continue \(name) here" }) else { throw Stop(why: "no field for \(name)") }
        pause(0.6)
    }
    func resize(_ width: CGFloat, _ height: CGFloat) {
        onMain {
            guard let w = self.mainWindow else { return }
            let screen = w.screen?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1280, height: 800)
            w.setFrame(NSRect(x: screen.minX, y: max(screen.minY, screen.maxY - height), width: width, height: height), display: true)
        }
        pause(1.2)
    }

    // MARK: the run

    func all() {
        pause(1)
        onMain {
            // SwiftUI builds its accessibility tree only for a listener.
            NSApp.accessibilitySetValue(true, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
            NSApp.activate(ignoringOtherApps: true)
        }
        guard waitFor(40, { onMain { self.mainWindow != nil } }) else {
            log("no window. windows: \(onMain { NSApp.windows.map { "\($0)" } })")
            exit(1)
        }
        NotificationCenter.default.addObserver(forName: NSMenu.didBeginTrackingNotification, object: nil, queue: nil) { n in
            self.menu = n.object as? NSMenu
        }
        onMain { self.mainWindow?.makeKeyAndOrderFront(nil) }
        resize(1280, 860)
        log("active: \(onMain { NSApp.isActive }), key window: \(onMain { NSApp.keyWindow != nil }), window: \(onMain { self.mainWindow?.frame ?? .zero }), scale: \(onMain { self.mainWindow?.backingScaleFactor ?? 0 })")
        steps()
        log("")
        log("== result")
        for (name, ok, why) in results { log((ok ? "PASS " : "FAIL ") + name + (ok ? "" : ": " + why)) }
        log("done")
        exit(results.allSatisfy { $0.1 } ? 0 : 1)
    }

    func steps() {
        let names = ["Plan the herb beds", "整理發票匯出的欄位", "Sort holiday photos", "Compare train routes", "Bike spare parts"]
        let herb = names[0]

        step("01", "start") {
            _ = try needRow(herb + ", ", 40)
            _ = try needRow("Connections (1)", 40) // the server is an ordinary agent until its conversations are seen
            // The list is taller than the window: each half is compared while all of it is on screen.
            for (headers, end) in [(["Needs you", "Agents", "Elsewhere (7)"], 0.0),
                                   (["Elsewhere (7)", "Claude projects · view only (2)", "Connections (1)"], 1.0)] {
                onMain {
                    guard let t = self.table, t.numberOfRows > 0 else { return }
                    t.scrollRowToVisible(Int(Double(t.numberOfRows - 1) * end))
                }
                pause(1)
                var above = CGFloat.greatestFiniteMagnitude
                for header in headers {
                    guard let n = listRow(header) else { check(false, "no header \(header)"); continue }
                    log("   \(header): y \(Int(n.frame.midY))")
                    check(n.frame.midY < above, "\(header) is out of order") // screen y grows upwards
                    above = n.frame.midY
                }
            }
            for name in names { check(sidebar(name + ", ") != nil, "no Elsewhere row \(name)") }
            check(sidebar("Check the overdue library loans") == nil, "a project row shows although the group is closed")
            check(sidebar("phone") == nil, "the connection row shows although the group is closed")
            check(sidebar("Hidden") == nil, "an empty Hidden group shows")
            check(!shows("OLD QUOTED"), "a quoted old message is on screen")
            check(sidebar("billing-export, ") != nil, "no agent billing-export")
            check(sidebar("shop-checkout, ") != nil, "no agent shop-checkout")
        }

        step("02", "open-app-row") {
            try openConversation(herb)
            check(waitFor(5) { fieldHasKeyboard }, "the field does not have the keyboard: \(responderName)")
            check(shows("Conversation of \(herb), read-only"), "no conversation above the field")
            check(!shows(question), "the question is open before anything was typed")
            pause(2)
            checkTerminalLook()
        }

        step("03", "type-hello") {
            typeText("hello")
            check(waitFor(5) { fieldValue == "hello" }, "field holds \"\(fieldValue)\", not \"hello\"")
            _ = try need(question)
            check(shows("The Claude app gets a new entry; archive the old one there."), "the line about the old entry is missing")
            check(shows("Continue here"), "no Continue here button")
            check(waitFor(3) { continueTakesReturn() }, "Continue here does not offer Return")
            check(shows("Cancel"), "no Cancel button")
        }

        step("04", "esc-keeps-text") {
            esc()
            check(waitFor(5) { !shows(question) }, "the question is still open")
            check(fieldValue == "hello", "text after Esc: \"\(fieldValue)\"")
            check(fieldHasKeyboard, "the field lost the keyboard")
        }

        step("05", "return-continues") {
            ret()
            _ = try need(question, 5) // the first Return asks again after Cancel
            ret()
            picture(current + "-continuing")
            check(waitFor(30) { sidebar("Plan-the-herb-beds, ") != nil }, "no new agent in the sidebar")
            check(waitFor(20) { shows("Terminal of Plan-the-herb-beds") || shows("Typing into Plan-the-herb-beds") }, "the new agent is not selected")
            check(waitFor(10) { terminalHasKeyboard }, "the new agent's terminal does not have the keyboard: \(responderName)")
            pause(1.5)
            let screen = tade(["capture", "Plan-the-herb-beds", "--lines", "20"])
            log("   screen of the new agent: \(screen.debugDescription)")
            check(screen.contains("hello"), "the draft is not in the input line")
            check(!screen.contains("got: hello"), "the draft was sent")
        }

        let lastStep = "Last step: in the Claude app, archive \"\(herb)\". Keep \"Tade-Plan-the-herb-beds\""
        let twice = "so this conversation runs twice"
        let cleared = "This agent has started a new conversation. The earlier one, \"\(herb)\", is not lost."

        step("06", "moved-runs-twice-done") {
            _ = try need(lastStep)
            picture(current + "-before")
            let copy = try secondCopy()
            defer { copy.stop() }
            check(waitFor(45) { shows(twice) }, "no line for the second copy")
            check(!shows(lastStep), "two lines at once")
            check(sidebar("Plan-the-herb-beds, ")?.has("runs twice") == true, "the row does not say runs twice")
            picture(current + "-twice")
            // the longest amber line at the smallest window: wrapped, and everything stays inside the window
            resize(720, 612)
            let window = onMain { self.mainWindow?.frame ?? .zero }
            if let show = find("AXButton", "Show it") {
                check(window.contains(show.frame), "Show it is outside the narrow window: \(show.frame) in \(window)")
            } else {
                check(false, "no Show it at the narrow width")
            }
            picture(current + "-twice-narrow")
            resize(1280, 860)
            copy.stop()
            check(waitFor(45) { !shows(twice) }, "the line stays after the copy ended")
            click(try need("Done", role: "AXButton"))
            check(waitFor(5) { !shows(lastStep) }, "the reminder stays after Done")
        }

        step("06b", "moved-cleared") {
            try open("Plan-the-herb-beds, ")
            let terminal = try need("Terminal of Plan-the-herb-beds")
            click(terminal)
            check(waitFor(5) { terminalHasKeyboard }, "the terminal did not take the keyboard: \(responderName)")
            ret() // the draft of step 05 is still in the input line
            pause(0.5)
            typeText("/clear")
            ret()
            _ = try need(cleared, 75)
            picture(current + "-line")
            click(try need("Show it", role: "AXButton"))
            check(waitFor(10) { (shows("Past conversations") && onMain({ self.mainWindow?.attachedSheet != nil })) || selectedIsElsewhere() },
                  "Show it went nowhere")
            picture(current + "-shown")
            if onMain({ self.mainWindow?.attachedSheet != nil }) { esc() }
            try open("Plan-the-herb-beds, ")
            click(try need("Dismiss", role: "AXButton", 10))
            check(waitFor(5) { !shows(cleared) }, "the line stays after Dismiss")
        }

        step("06c", "moved-recognised") {
            // Named after the computer by the Claude app: the titles are shown instead.
            let title = "整理 storefront 的版面"
            let other = "清理舊的下載檔案"
            _ = try needRow(title + ", ")
            check(sidebar(other + ", ") != nil, "no title on the second one")
            // The folder the agent will join is closed.
            if try needRow("local/website, ").has("expanded") { try open("local/website, ") }
            check(waitFor(5) { sidebar("site-notes, ") == nil }, "the folder did not close")
            guard let search = onMain({ self.views(NSSearchField.self, self.mainWindow?.contentView?.superview).first }) else {
                throw Stop(why: "no search field")
            }
            let placeholder = onMain { search.placeholderString ?? "" }
            check(placeholder == "Search title, name, folder, host", "placeholder: \(placeholder)")
            key(3, "f", .command)
            check(waitFor(5) { searchHasKeyboard }, "⌘F does not focus the search field: \(responderName)")
            if !searchHasKeyboard { onMain { _ = self.mainWindow?.makeFirstResponder(search) } }
            typeText("storefront")
            check(waitFor(5) { sidebar(title + ", ") != nil && sidebar(other + ", ") == nil }, "the search by title does not find it")
            picture(current + "-search")
            esc()
            check(waitFor(5) { sidebar(other + ", ") != nil }, "the search was not cleared")
            try openConversation(title)
            typeText("x")
            _ = try need(question)
            ret()
            check(waitFor(30) { shows("Terminal of website") || shows("Typing into website") }, "no agent named after the folder")
            check(waitFor(10) { rowOnScreen("website, claude, ") }, "the moved agent is not on screen")
            picture(current + "-moved")
            check(sidebar("local/website, ")?.has("expanded") == true, "its folder stayed closed")
        }

        step("07", "working-return-does-nothing") {
            try openConversation("整理發票匯出的欄位")
            typeText("wait")
            _ = try need(question)
            check(shows("Its current work is interrupted."), "no warning that work is interrupted")
            picture(current + "-before")
            ret()
            pause(4)
            check(!shows("Continuing…"), "Return continued a working conversation")
            check(shows(question), "the question closed")
            check(fieldValue == "wait", "field: \"\(fieldValue)\"")
            check(tade(["elsewhere"]).contains("整理發票匯出的欄位"), "the working conversation left the list")
        }

        step("08a", "terminal-window-row") {
            try openConversation("Compare train routes")
            typeText("x")
            _ = try need(question)
            check(shows("All history comes along. The copy in the other window stops."), "wrong line for a terminal window")
            check(shows("stops if the window closes"), "no warning on the row")
        }

        step("08b", "ended-row") {
            try openConversation("Bike spare parts")
            typeText("y")
            _ = try need(question)
            check(shows("All history comes along.") && !shows("The copy in"), "wrong line for an ended one")
            check(shows("Ended"), "not marked Ended")
        }

        step("09", "typing-over-conversation") {
            try openConversation("Sort holiday photos")
            pause(1.5)
            click(try need("Conversation of Sort holiday photos, read-only"))
            typeText("q")
            key(8, "\u{3}", .control, plain: "c")
            typeText("z")
            check(waitFor(5) { fieldValue == "qz" }, "field holds \"\(fieldValue)\", not \"qz\"")
            check(fieldHasKeyboard, "the field does not have the keyboard: \(responderName)")
            pause(1)
            check(!shows("Disconnected"), "q or Ctrl-C ended the conversation")
        }

        step("09b", "click-selected-row-again") {
            onMain { _ = self.mainWindow?.makeFirstResponder(self.table) } // the list has the keyboard, the row stays
            pause(0.5)
            check(!fieldHasKeyboard, "⌘. left the field focused")
            picture(current + "-unfocused")
            try open("Sort holiday photos, ")
            check(waitFor(3) { fieldHasKeyboard }, "clicking the selected row does not give the field the keyboard: \(responderName)")
        }

        step("10", "project-view-only") {
            try open("Claude projects · view only (2)")
            _ = try needRow("Check the overdue library loans, ")
            check(sidebar("Draft the weekly newsletter, ") != nil, "no title from the wake's message")
            check(sidebar("an older message") == nil && sidebar("OLD QUOTED") == nil, "an old message is a title")
            picture(current + "-group")
            try open("Check the overdue library loans, ")
            _ = try need("A Claude project runs this one, so you can only read it here.")
            _ = try need("Open in project")
            check(shows("View only"), "no View only chip")
            check(fieldView == nil, "a field on a view-only conversation")
            pause(1)
            key(0, "a")
            pause(0.2)
            picture(current + "-flash")
        }

        step("11", "connection-disconnect-cancel") {
            try open("Connections (1)")
            let row = try needRow("phone")
            check(row.has("conversation"), "row text: \(row.text)")
            click(row)
            _ = try need("This lets your phone and Claude projects start conversations on")
            pause(1)
            picture(current + "-row")
            click(try need("Disconnect", role: "AXButton"))
            let text = try dialogQuestion(button: "Disconnect")
            check(text.contains("整理發票匯出的欄位"), "the question does not list the conversations")
            ret()
            check(waitFor(5) { !asking }, "the dialog is still open")
            pause(2)
            check(sidebar("phone") != nil, "the connection is gone after Cancel")
        }

        step("12", "remove-from-list-and-show") {
            let name = "Check the overdue library loans"
            if sidebar(name + ", ") == nil { try open("Claude projects · view only (2)") }
            let menu = try rowMenu(name + ", ")
            otherPictures(current + "-menu")
            let titles = close(menu, choosing: "Remove from list")
            check(titles.contains("Remove from list") && !titles.contains("Close"), "menu of a view-only row: \(titles)")
            _ = try needRow("Hidden (1)", 15)
            check(sidebar(name + ", ") == nil, "the row is still listed")
            pause(0.5)
            picture(current + "-removed")
            try open("Hidden (1)")
            let show = try need("Show " + name, 5)
            picture(current + "-hidden")
            click(show)
            check(waitFor(15) { sidebar("Hidden (1)") == nil && sidebar(name + ", ") != nil }, "Show does not bring the row back")
        }

        step("13", "settings") {
            key(43, ",", .command)
            let label = "New Claude agents are also on my phone and claude.ai"
            _ = try need(label, 8)
            pause(1)
            otherPictures(current)
            onMain { NSApp.windows.first { $0.isVisible && $0 !== self.mainWindow && $0.styleMask.contains(.titled) }?.performClose(nil) }
            check(waitFor(5) { !shows(label) }, "the Settings window stays open")
            onMain { self.mainWindow?.makeKeyAndOrderFront(nil) }
        }

        step("14", "arrow-keys-stay-in-sidebar") {
            try open("shop-checkout, ")
            pause(1)
            var path: [String] = []
            var seen = false
            for i in 1...9 {
                down()
                pause(0.8)
                path.append(selected())
                check(!fieldHasKeyboard, "arrow \(i) moved the keyboard into a field")
                check(!terminalHasKeyboard, "arrow \(i) moved the keyboard into a terminal")
                if fieldView != nil { seen = true; break }
            }
            log("   arrows selected: \(path), responder: \(responderName)")
            check(seen, "the arrows never reached a conversation with a field")
            guard seen else { return }
            let first = fieldLabel
            down()
            pause(0.8)
            check(!fieldHasKeyboard, "the next arrow moved the keyboard into the field")
            check(fieldLabel != first, "the next arrow did not move on in the sidebar")
            if fieldView != nil {
                ret()
                check(waitFor(5) { fieldHasKeyboard }, "Return does not move to the field: \(responderName)")
                check(!shows("Continuing…"), "that Return continued something")
            }
        }

        step("15", "agent-terminal-takes-typing") {
            try open("shop-checkout, ")
            let terminal = try need("Terminal of shop-checkout")
            pause(1.5)
            checkTerminalLook()
            onMain { _ = self.mainWindow?.makeFirstResponder(self.table) }
            pause(0.3)
            clickTerminalInset()
            check(waitFor(3) { terminalHasKeyboard }, "a click in the inset does not focus the terminal: \(responderName)")
            onMain { _ = self.mainWindow?.makeFirstResponder(self.table) }
            pause(0.3)
            click(terminal)
            check(waitFor(5) { terminalHasKeyboard }, "the terminal did not take the keyboard: \(responderName)")
            typeText("ping")
            ret()
            var screen = ""
            check(waitFor(8) { screen = tade(["capture", "shop-checkout", "--lines", "20"]); return screen.contains("got: ping") },
                  "the agent did not get the line: \(screen.debugDescription)")
        }

        step("15b", "waiting-agent") {
            try open("billing-export, ")
            _ = try need("billing-export is waiting for you", 10)
            pause(1.5)
        }

        step("16", "narrow-window") {
            resize(720, 600)
            check(onMain { (self.mainWindow?.frame.width ?? 0) <= 760 }, "the window did not get narrow: \(onMain { self.mainWindow?.frame ?? .zero })")
            try openConversation("Compare train routes")
            if fieldValue.isEmpty { typeText("x") }
            _ = try need(question)
            pause(1)
            picture(current + "-question")
            try open("Sort holiday photos, ")
            pause(1)
            picture(current + "-desktop")
            if sidebar("Check the overdue library loans, ") == nil { try open("Claude projects · view only (2)") }
            try open("Check the overdue library loans, ")
            pause(1)
            picture(current + "-viewonly")
            try open("billing-export, ")
            pause(1.5)
            // a chip squeezed to one letter per line is tall
            for n in tree() where n.role == "AXStaticText" && (n.texts.contains("This Mac") || n.texts.contains("claude")) {
                check(n.frame.height <= 30, "a chip wraps in the narrow window: \(n.text) is \(Int(n.frame.height)) pt tall")
            }
            picture(current + "-agent")
            resize(1280, 860)
        }

        step("17", "chinese-marked-text") {
            try openConversation("整理發票匯出的欄位")
            // Not a working one: a Return that goes through must be seen to matter.
            try openConversation("Sort holiday photos")
            onMain { if let f = self.fieldView { f.selectAll(nil); f.insertText("", replacementRange: f.selectedRange()) } }
            check(waitFor(3) { fieldValue.isEmpty }, "could not empty the field: \(fieldValue)")
            let none = NSRange(location: NSNotFound, length: 0)
            onMain { self.fieldView?.setMarkedText("ㄓㄨㄥ", selectedRange: NSRange(location: 3, length: 0), replacementRange: none) }
            pause(0.8)
            picture(current + "-composing")
            check(onMain { self.fieldView?.hasMarkedText() == true }, "no marked text")
            _ = try need(question)
            check(!continueTakesReturn(), "Continue here offers Return while composing")
            ret()
            pause(2)
            check(!shows("Continuing…") && sidebar("Sort-holiday-photos, ") == nil, "Return while composing continued")
            onMain { self.fieldView?.insertText("中文", replacementRange: none) }
            pause(0.8)
            // No input method is behind the simulated text, so that Return also reaches the text view as a new line; a
            // real one keeps the key to itself.
            let typed = fieldValue.trimmingCharacters(in: .newlines)
            check(typed == "中文", "committed text: \(fieldValue)")
            _ = try need(question)
            check(waitFor(3) { continueTakesReturn() }, "no Return hint after composing ended")
            log("   marked after commit: \(onMain { self.fieldView?.hasMarkedText() == true })")
            picture(current + "-committed")
        }

        closeSteps()
    }

    // MARK: Close and Delete (AC-CLOSE)

    /// ✕ under a resting pointer needs the real pointer, which this driver does not move: the selected row shows it
    /// too (mac/uitest/drive.swift looks at the pointer).
    func closeSteps() {
        step("18", "menu-words") {
            let agent = close(try rowMenu("shop-checkout, "))
            let other = close(try rowMenu("Compare train routes, "))
            let connection = close(try rowMenu("phone"))
            for titles in [agent, other] {
                check(titles.contains("Close") && titles.contains("Delete conversation…"), "menu of a row: \(titles)")
            }
            check(connection.contains("Disconnect…") && !connection.contains("Close"), "menu of a connection: \(connection)")
            for title in agent + other + connection {
                check(!title.hasPrefix("Stop") && !title.hasPrefix("Hide"), "an old word in a menu: \(title)")
            }
            let bar: [String] = onMain { NSApp.mainMenu?.item(withTitle: "Conversation")?.submenu?.items.map { $0.title } ?? [] }
            check(bar.contains("Delete conversation…"), "menu bar: \(bar)")
        }

        step("19", "close-and-undo") {
            let start = "website, claude, "
            let before = rowHeight(try clickableRow(start))
            try open(start)
            let cross = try need("Close website", role: "AXButton")
            check(cross.frame.width >= 24 && cross.frame.height >= 24, "✕ is \(cross.frame.size)")
            check(rowHeight(try needRow(start)) == before, "✕ changes the height of the row")
            picture(current + "-selected")
            click(cross)
            check(!asking, "an idle agent asks")
            check(waitFor(15) { sidebar(start) == nil }, "the row stays")
            _ = try need("Closed “website”")
            check(shows("Select an agent"), "not the start page")
            check(!terminalHasKeyboard, "a terminal took the keyboard")
            picture(current + "-toast")
            // the toast lies over the detail, which `picture` draws on top: once more without it
            if let w = onMain({ self.mainWindow }) { draw(w, current + "-toast-window", detail: false) }
            click(try need("Undo", role: "AXButton", 5))
            check(waitFor(30) { sidebar(start) != nil }, "Undo does not bring it back")
            check(waitFor(20) { shows("Terminal of website") || shows("Typing into website") }, "not selected after Undo")
        }

        step("20", "working-asks") {
            guard let sessions = ProcessInfo.processInfo.environment["TADE_CLAUDE_SESSIONS"] else { throw Stop(why: "no sessions folder") }
            let folder = URL(fileURLWithPath: sessions).deletingLastPathComponent().appendingPathComponent("work/reports").path
            log("   new: \(tade(["new", "claude", "--name", "report-run", "--dir", folder]))")
            let start = "report-run, claude, Working"
            _ = try needRow(start, 30)
            try open(start)
            click(try need("Close report-run", role: "AXButton"))
            let text = try dialogQuestion(button: "Close")
            check(text.contains("is working"), "the question: \(text)")
            ret() // the default: Cancel
            check(waitFor(5) { !asking }, "the dialog is still open")
            pause(2)
            check(sidebar(start) != nil, "gone after Cancel")
            click(try need("Close report-run", role: "AXButton"))
            _ = try dialogQuestion(button: "Close")
            press("Close")
            check(waitFor(15) { sidebar("report-run, ") == nil }, "the row stays after Close")
            _ = try need("Closed “report-run”.")
            check(find("AXButton", "Undo") == nil, "Undo for a conversation with nothing in it")
        }

        step("21", "command-delete") {
            try open("docs-site, ")
            let terminal = try need("Terminal of docs-site")
            pause(1)
            click(terminal)
            check(waitFor(5) { terminalHasKeyboard }, "the terminal did not take the keyboard: \(responderName)")
            key(51, "\u{7f}", .command)
            pause(3)
            check(sidebar("docs-site, ") != nil, "⌘⌫ in a terminal closed the agent")
            onMain { _ = self.mainWindow?.makeFirstResponder(self.table) }
            pause(0.5)
            key(51, "\u{7f}", .command)
            check(waitFor(15) { sidebar("docs-site, ") == nil }, "⌘⌫ in the sidebar does not close")
        }

        step("22", "ended-closes-at-once") {
            _ = close(try rowMenu("Bike spare parts, "), choosing: "Close")
            check(waitFor(15) { sidebar("Bike spare parts, ") == nil }, "the ended one stays")
            check(!asking, "an ended one asks")
        }

        step("23", "delete") {
            let env = ProcessInfo.processInfo.environment
            // never a real Trash
            guard let trash = env["TADE_TRASH"], let projects = env["TADE_CLAUDE_PROJECTS"],
                  URL(fileURLWithPath: trash).deletingLastPathComponent() == URL(fileURLWithPath: projects).deletingLastPathComponent()
            else { throw Stop(why: "no made-up trash") }
            let file = "00000003-1111-4222-8333-444455556666.jsonl"
            let original = projects + "/-made-up/" + file
            let start = "Sort holiday photos, "
            _ = close(try rowMenu(start), choosing: "Delete conversation…")
            let text = try dialogQuestion(button: "Move to Trash")
            check(text.contains("Delete the conversation") && text.contains("Trash"), "the question: \(text)")
            ret() // the default: Cancel
            check(waitFor(5) { !asking }, "the dialog is still open")
            pause(2)
            check(FileManager.default.fileExists(atPath: original) && sidebar(start) != nil, "Cancel deleted it")
            _ = close(try rowMenu(start), choosing: "Delete conversation…")
            _ = try dialogQuestion(button: "Move to Trash")
            press("Move to Trash")
            check(waitFor(30) { sidebar(start) == nil }, "the row stays")
            _ = try need("to the Trash on")
            check(!FileManager.default.fileExists(atPath: original), "the file is still in its place")
            let moved = (FileManager.default.enumerator(atPath: trash)?.allObjects as? [String]) ?? []
            check(moved.contains { $0.hasSuffix(file) }, "not in the trash folder: \(moved)")
        }

        step("24", "command-delete-in-a-field") {
            // A monitor added now runs after the app's own: it sees the key only if the app did not keep it.
            var passed = 0
            let watch = onMain { NSEvent.addLocalMonitorForEvents(matching: .keyDown) { e in
                if e.keyCode == 51 && e.modifierFlags.contains(.command) { passed += 1 }
                return e
            } }
            defer { onMain { if let watch { NSEvent.removeMonitor(watch) } } }
            func commandDelete() { key(51, "\u{7f}", .command); pause(2) }

            try openConversation("Compare train routes")
            onMain { if let f = self.fieldView { f.selectAll(nil); f.insertText("", replacementRange: f.selectedRange()) } }
            typeText("abc")
            check(waitFor(5) { fieldValue == "abc" }, "field holds \"\(fieldValue)\"")
            commandDelete()
            check(passed == 1, "⌘⌫ in the message field was swallowed")
            check(fieldValue.isEmpty, "⌘⌫ did not delete the line of the field: \"\(fieldValue)\"")
            check(sidebar("Compare train routes, ") != nil && !asking, "⌘⌫ in the message field closed the row")

            key(3, "f", .command)
            check(waitFor(5) { searchHasKeyboard }, "⌘F does not focus the search field: \(responderName)")
            typeText("compare")
            commandDelete()
            check(passed == 2, "⌘⌫ in the search field was swallowed")
            let typed = onMain { (self.mainWindow?.firstResponder as? NSTextView)?.string ?? "<no text>" }
            check(typed.isEmpty, "⌘⌫ did not delete the line of the search field: \"\(typed)\"")
            check(sidebar("Compare train routes, ") != nil && !asking, "⌘⌫ in the search field closed the row")
            esc()

            try open("shop-checkout, ")
            let terminal = try need("Terminal of shop-checkout")
            pause(1)
            click(terminal)
            check(waitFor(5) { terminalHasKeyboard }, "the terminal did not take the keyboard: \(responderName)")
            commandDelete()
            check(passed == 3, "⌘⌫ in the terminal was swallowed")
            check(sidebar("shop-checkout, ") != nil && !asking, "⌘⌫ in the terminal closed the agent")
        }

        step("25", "cross-under-the-pointer") {
            try open("billing-export, ")
            pause(1)
            let start = "shop-checkout, "
            let row = rowIndex(try clickableRow(start))
            let selection = selected()
            check(selection != "row \(row)", "the row to hover is the selected one")
            check(find("AXButton", "Close shop-checkout") == nil, "✕ on a row that is neither selected nor under the pointer")
            let before = rowHeight(try needRow(start))
            hover("shop-checkout")
            guard waitFor(5, { find("AXButton", "Close shop-checkout") != nil }) else {
                throw Stop(why: "no ✕ on the row under the pointer")
            }
            let cross = try need("Close shop-checkout", role: "AXButton")
            let line = onMain { () -> NSRect in
                guard let t = self.table, let w = t.window else { return .zero }
                return w.convertToScreen(t.convert(t.rect(ofRow: row), to: nil))
            }
            log("   row \(line), ✕ \(cross.frame)")
            check(line.contains(cross.frame), "✕ is outside its row")
            check(cross.frame.midX > line.midX && cross.frame.midY > line.midY, "✕ is not at the end of the title line")
            check(cross.frame.width >= 24 && cross.frame.height >= 24, "✕ is \(cross.frame.size)")
            check(rowHeight(try needRow(start)) == before, "✕ changes the height of the row")
            check(selected() == selection, "hovering moved the selection")
            picture(current + "-hover")
            click(cross)
            check(selected() == selection, "clicking ✕ selected the row: \(selected()), was \(selection)")
            check(waitFor(15) { sidebar(start) == nil }, "✕ did not close the row")
            check(selected() == selection, "the selection moved after closing: \(selected()), was \(selection)")
        }
    }

    private var asking: Bool { onMain { NSApp.modalWindow != nil || self.mainWindow?.attachedSheet != nil } }

    /// Waits for the question window, takes its picture, checks Cancel and the other button; returns its text.
    private func dialogQuestion(button: String) throws -> String {
        guard waitFor(20, { asking }), let dialog = onMain({ NSApp.modalWindow ?? self.mainWindow?.attachedSheet }) else {
            throw Stop(why: "no question")
        }
        pause(0.5)
        draw(dialog, current + "-dialog")
        let buttons = onMain { self.views(NSButton.self, dialog.contentView).map { $0.title } }
        let text = onMain { self.views(NSTextField.self, dialog.contentView).map { $0.stringValue }.joined(separator: " / ") }
        log("   dialog: \(text) | buttons \(buttons)")
        check(buttons.contains(button), "no button \(button): \(buttons)")
        // a modal alert clears the key equivalents on macOS 27; the default button stays
        let preferred = onMain { dialog.defaultButtonCell?.title ?? "" }
        check(preferred == "Cancel", "the default button is not Cancel: \(preferred)")
        return text
    }

    private func press(_ title: String) {
        onMain {
            let dialog = NSApp.modalWindow ?? self.mainWindow?.attachedSheet
            self.views(NSButton.self, dialog?.contentView).first { $0.title == title }?.performClick(nil)
        }
        pause(0.5)
    }

    private func rowMenu(_ start: String) throws -> NSMenu {
        menu = nil
        click(try clickableRow(start), right: true)
        guard waitFor(5, { onMain { self.menu != nil } }), let m = onMain({ self.menu }) else { throw Stop(why: "no context menu") }
        pause(0.5)
        return m
    }

    /// Closes the menu, chooses an item of it when asked to, and returns the words it had.
    @discardableResult
    private func close(_ m: NSMenu, choosing title: String? = nil) -> [String] {
        let titles = onMain { m.items.map { $0.title } }
        log("   menu: \(titles)")
        onMain {
            m.cancelTracking()
            if let title, let i = m.items.firstIndex(where: { $0.title == title }) { m.performActionForItem(at: i) }
        }
        if let title { check(titles.contains(title), "no \"\(title)\" in the menu: \(titles)") }
        pause(0.3)
        return titles
    }

    private func rowHeight(_ n: Node) -> CGFloat {
        let row = rowIndex(n)
        return onMain {
            guard let t = self.table, row >= 0 else { return -1 }
            return t.rect(ofRow: row).height
        }
    }

    /// A made-up pointer does not reach SwiftUI's hover, and the real one stays where it is: the agent row is told that
    /// the pointer rests on it, which sets the same state as `.onHover` does.
    private func hover(_ agent: String) {
        onMain { NotificationCenter.default.post(name: .uitestHover, object: agent) }
        pause(0.5)
    }

    private func selectedIsElsewhere() -> Bool { onMain { self.fieldView != nil } }

    /// The old entry of the moved conversation, opened again: a second process with its session file.
    private func secondCopy() throws -> SecondCopy {
        let env = ProcessInfo.processInfo.environment
        guard let sessions = env["TADE_CLAUDE_SESSIONS"] else { throw Stop(why: "no sessions folder") }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: tadeBin).deletingLastPathComponent().appendingPathComponent("claude")
        p.environment = env.merging(["TADE_FAKE_IDLE": "1"]) { _, new in new }
        try p.run()
        let pid: Int32 = p.processIdentifier
        let file = sessions + "/\(pid).json"
        let work = URL(fileURLWithPath: sessions).deletingLastPathComponent().appendingPathComponent("work/garden").path
        let entry: [String: Any] = ["pid": Int(pid), "sessionId": "00000001-1111-4222-8333-444455556666", "cwd": work,
                                    "name": "Plan the herb beds", "nameSource": "user", "kind": "interactive",
                                    "entrypoint": "sdk-cli", "status": "idle", "bridgeSessionId": "session_fake00000001",
                                    "updatedAt": Int(Date().timeIntervalSince1970 * 1000)]
        try JSONSerialization.data(withJSONObject: entry).write(to: URL(fileURLWithPath: file))
        return SecondCopy(process: p, file: file)
    }

    /// The sidebar selection, from the list itself.
    func selected() -> String {
        onMain {
            guard let table = self.views(NSTableView.self, self.mainWindow?.contentView).first else { return "?" }
            return "row \(table.selectedRow)"
        }
    }
}
#endif
