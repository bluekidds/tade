// Drives the Tade window through the accessibility tree and synthetic keys and clicks, and saves a picture of
// that window for every step. Usage: drive <Tade binary> <picture folder>, inside the environment of scene.sh.
import AppKit
import ApplicationServices
import Carbon

setvbuf(stdout, nil, _IOLBF, 0)
let arguments = CommandLine.arguments
let appBinary = arguments[1]
let outDir = arguments[2]
let tadeBin = ProcessInfo.processInfo.environment["TADE_BIN"]!

var logLines: [String] = []
func log(_ s: String) {
    print(s)
    logLines.append(s)
    try? (logLines.joined(separator: "\n") + "\n").write(toFile: outDir + "/log.txt", atomically: true, encoding: .utf8)
}

/// Waiting with the run loop running, so that accessibility notifications arrive.
func pause(_ seconds: Double) {
    let end = Date().addingTimeInterval(seconds)
    repeat { CFRunLoopRunInMode(.defaultMode, 0.05, false) } while Date() < end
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

// MARK: - the accessibility tree

struct Node {
    let element: AXUIElement
    let role: String
    let texts: [String]   // title, description, value
    let value: String
    let frame: CGRect
    let depth: Int
    var text: String { texts.joined(separator: " | ") }
    var center: CGPoint { CGPoint(x: frame.midX, y: frame.midY) }
    func has(_ s: String) -> Bool { texts.contains { $0.contains(s) } }
}

func attribute(_ e: AXUIElement, _ name: String) -> AnyObject? {
    var v: AnyObject?
    return AXUIElementCopyAttributeValue(e, name as CFString, &v) == .success ? v : nil
}
func string(_ e: AXUIElement, _ name: String) -> String { (attribute(e, name) as? String) ?? "" }
func frameOf(_ e: AXUIElement) -> CGRect {
    var origin = CGPoint.zero
    var size = CGSize.zero
    if let p = attribute(e, kAXPositionAttribute) { AXValueGetValue(p as! AXValue, .cgPoint, &origin) }
    if let s = attribute(e, kAXSizeAttribute) { AXValueGetValue(s as! AXValue, .cgSize, &size) }
    return CGRect(origin: origin, size: size)
}
func node(_ e: AXUIElement, _ depth: Int) -> Node {
    let value: String = (attribute(e, kAXValueAttribute) as? String) ?? ""
    let texts = [string(e, kAXTitleAttribute), string(e, kAXDescriptionAttribute), value].filter { !$0.isEmpty }
    return Node(element: e, role: string(e, kAXRoleAttribute), texts: texts, value: value, frame: frameOf(e), depth: depth)
}
func walk(_ e: AXUIElement, _ depth: Int = 0, _ into: inout [Node]) {
    if depth > 40 || into.count > 4000 { return }
    let n = node(e, depth)
    if n.role == "AXMenuBar" { return }
    into.append(n)
    for c in (attribute(e, kAXChildrenAttribute) as? [AXUIElement]) ?? [] { walk(c, depth + 1, &into) }
}

var appPid: pid_t = 0
var ax: AXUIElement!
func tree() -> [Node] {
    var out: [Node] = []
    walk(ax, 0, &out)
    return out
}
func find(_ role: String? = nil, _ text: String) -> Node? {
    tree().first { (role == nil || $0.role == role!) && $0.has(text) }
}
func shows(_ text: String) -> Bool { find(nil, text) != nil }
func dump() {
    for n in tree().prefix(500) {
        log(String(repeating: " ", count: n.depth) + "\(n.role) [\(Int(n.frame.minX)),\(Int(n.frame.minY)) \(Int(n.frame.width))x\(Int(n.frame.height))] \(n.text)")
    }
}
func focused() -> Node? {
    guard let f = attribute(ax, kAXFocusedUIElementAttribute) else { return nil }
    return node(f as! AXUIElement, 0)
}
func windows() -> [AXUIElement] { (attribute(ax, kAXWindowsAttribute) as? [AXUIElement]) ?? [] }
/// The window with the sidebar: the largest ordinary one (Settings is an ordinary window too).
func mainWindow() -> AXUIElement? {
    windows().filter { string($0, kAXSubroleAttribute) == "AXStandardWindow" }
        .max { frameOf($0).width * frameOf($0).height < frameOf($1).width * frameOf($1).height }
}

// MARK: - keys and clicks

let source = CGEventSource(stateID: .hidSystemState)
let keyCodes: [Character: CGKeyCode] = [
    "a": 0, "s": 1, "d": 2, "f": 3, "h": 4, "g": 5, "z": 6, "x": 7, "c": 8, "v": 9, "b": 11, "q": 12, "w": 13, "e": 14,
    "r": 15, "y": 16, "t": 17, "o": 31, "u": 32, "i": 34, "p": 35, "l": 37, "j": 38, "k": 40, "n": 45, "m": 46, " ": 49, ",": 43,
]
let kReturn: CGKeyCode = 36, kEscape: CGKeyCode = 53, kDown: CGKeyCode = 125

func key(_ code: CGKeyCode, _ flags: CGEventFlags = []) {
    for down in [true, false] {
        let e = CGEvent(keyboardEventSource: source, virtualKey: code, keyDown: down)!
        e.flags = flags
        e.post(tap: .cghidEventTap)
        pause(0.03)
    }
    pause(0.1)
}
func typeText(_ s: String) { for c in s { key(keyCodes[c]!) } }

func click(_ p: CGPoint, right: Bool = false) {
    let button: CGMouseButton = right ? .right : .left
    let kinds: [CGEventType] = right ? [.mouseMoved, .rightMouseDown, .rightMouseUp] : [.mouseMoved, .leftMouseDown, .leftMouseUp]
    for kind in kinds {
        CGEvent(mouseEventSource: source, mouseType: kind, mouseCursorPosition: p, mouseButton: button)!.post(tap: .cghidEventTap)
        pause(0.08)
    }
    pause(0.4)
}

// MARK: - pictures

func windowIDs() -> [(id: CGWindowID, frame: CGRect, layer: Int)] {
    let list = (CGWindowListCopyWindowInfo([.optionOnScreenOnly, .excludeDesktopElements], kCGNullWindowID) as? [[String: Any]]) ?? []
    return list.compactMap { w in
        guard (w[kCGWindowOwnerPID as String] as? pid_t) == appPid, let id = w[kCGWindowNumber as String] as? CGWindowID,
              let b = w[kCGWindowBounds as String] as? NSDictionary, let r = CGRect(dictionaryRepresentation: b as CFDictionary) else { return nil }
        return (id, r, (w[kCGWindowLayer as String] as? Int) ?? 0)
    }
}
func capture(_ id: CGWindowID, _ name: String) {
    let p = Process()
    p.executableURL = URL(fileURLWithPath: "/usr/sbin/screencapture")
    p.arguments = ["-x", "-o", "-l", String(id), outDir + "/" + name + ".png"]
    do { try p.run() } catch { log("screencapture: \(error)"); return }
    p.waitUntilExit()
    if p.terminationStatus != 0 { log("screencapture of window \(id) failed") }
}
/// The window that holds the sidebar: the widest of the app's ordinary windows.
func picture(_ name: String) {
    let ordinary = windowIDs().filter { $0.layer == 0 && $0.frame.width > 300 }
    if let w = ordinary.max(by: { $0.frame.width * $0.frame.height < $1.frame.width * $1.frame.height }) {
        capture(w.id, name)
    } else {
        log("no window to take a picture of")
    }
}
/// A dialog, sheet, settings window or menu: each other window of the app, on its own.
func otherPictures(_ name: String) {
    let all = windowIDs().filter { $0.frame.width > 100 && $0.frame.height > 50 }
    guard let main = all.filter({ $0.layer == 0 }).max(by: { $0.frame.width * $0.frame.height < $1.frame.width * $1.frame.height }) else { return }
    for (i, w) in all.filter({ $0.id != main.id }).enumerated() { capture(w.id, "\(name)-window\(i + 1)") }
}

// MARK: - announcements

var announcements: [String] = []
var observer: AXObserver?
func observeAnnouncements() {
    let callback: AXObserverCallbackWithInfo = { _, _, _, info, _ in
        let d = info as NSDictionary
        announcements.append((d[NSAccessibility.NotificationUserInfoKey.announcement.rawValue] as? String) ?? "\(d)")
    }
    guard AXObserverCreateWithInfoCallback(appPid, callback, &observer) == .success, let o = observer else { return }
    AXObserverAddNotification(o, ax, "AXAnnouncementRequested" as CFString, nil)
    CFRunLoopAddSource(CFRunLoopGetCurrent(), AXObserverGetRunLoopSource(o), .defaultMode)
}

// MARK: - steps

struct Stop: Error { let why: String }
var results: [(String, Bool, String)] = []
var problems: [String] = []
var current = ""

func check(_ ok: Bool, _ what: String) {
    if !ok {
        problems.append(what)
        log("   ✗ " + what)
    }
}
func need(_ text: String, role: String? = nil, _ seconds: Double = 10) throws -> Node {
    var found: Node?
    waitFor(seconds) { found = find(role, text); return found != nil }
    guard let n = found else { throw Stop(why: "not on screen: \(role ?? "") \"\(text)\"") }
    return n
}
func step(_ id: String, _ name: String, _ body: () throws -> Void) {
    current = "\(id)-\(name)"
    problems = []
    log("== \(current)")
    do { try body() } catch let s as Stop { check(false, s.why) } catch { check(false, "\(error)") }
    pause(0.3)
    picture(current)
    if !problems.isEmpty {
        otherPictures(current)
        log("   tree at the failure:")
        dump()
        // Leave no menu or dialog behind for the next step.
        key(kEscape)
    }
    results.append((current, problems.isEmpty, problems.joined(separator: "; ")))
}

// MARK: - helpers for this app

/// A sidebar row or header by the start of its accessibility label.
func sidebar(_ start: String) -> Node? {
    let width = mainWindow().map { frameOf($0).minX + 380 } ?? 500
    return tree().first { $0.frame.minX < width && $0.frame.height > 0 && $0.texts.contains { $0.hasPrefix(start) } }
}
func needRow(_ start: String, _ seconds: Double = 10) throws -> Node {
    var found: Node?
    waitFor(seconds) { found = sidebar(start); return found != nil }
    guard let n = found else { throw Stop(why: "no sidebar row \"\(start)\"") }
    return n
}
func open(_ start: String) throws { click(try needRow(start).center) }
func field() -> Node? { tree().first { $0.role == "AXTextArea" && $0.texts.contains { $0.hasPrefix("Type to continue ") } } }
func fieldValue() -> String { field()?.value ?? "<no field>" }
func fieldHasKeyboard() -> Bool { focused().map { $0.role == "AXTextArea" } ?? false }
let question = "Continue this conversation in Tade?"

/// Show a conversation from Elsewhere with an empty field.
func openConversation(_ name: String) throws {
    try open(name + ", ")
    guard waitFor(8, { field()?.has("Type to continue \(name) here") == true }) else { throw Stop(why: "no field for \(name)") }
    pause(0.5)
}

// MARK: - start

log("accessibility trusted: \(AXIsProcessTrusted())")
log("screen recording: \(CGPreflightScreenCaptureAccess())")
log("screen: \(NSScreen.main?.frame.size ?? .zero)")

let app = Process()
app.executableURL = URL(fileURLWithPath: appBinary)
var environment = ProcessInfo.processInfo.environment
environment["TADE_DEBUG_OPEN"] = "none" // no first-run help sheet
app.environment = environment
try app.run()
appPid = app.processIdentifier
ax = AXUIElementCreateApplication(appPid)
AXUIElementSetMessagingTimeout(ax, 5)

guard waitFor(40, { mainWindow() != nil }) else {
    log("no window. apps: \(windows().count)")
    dump()
    app.terminate()
    exit(1)
}
observeAnnouncements()
AXUIElementSetAttributeValue(ax, kAXFrontmostAttribute as CFString, kCFBooleanTrue)
NSRunningApplication(processIdentifier: appPid)?.activate(options: [.activateAllWindows])

func resize(_ width: CGFloat, _ height: CGFloat) {
    guard let w = mainWindow() else { return }
    var origin = CGPoint(x: 10, y: 40)
    var size = CGSize(width: width, height: height)
    AXUIElementSetAttributeValue(w, kAXPositionAttribute as CFString, AXValueCreate(.cgPoint, &origin)!)
    AXUIElementSetAttributeValue(w, kAXSizeAttribute as CFString, AXValueCreate(.cgSize, &size)!)
    pause(1)
}
let screen = NSScreen.main?.frame.size ?? CGSize(width: 1280, height: 800)
resize(min(1280, screen.width - 20), min(900, screen.height - 60))
log("window: \(mainWindow().map { frameOf($0) } ?? .zero)")

// MARK: - the steps

let elsewhereNames = ["Plan the herb beds", "整理發票匯出的欄位", "Sort holiday photos", "Compare train routes", "Bike spare parts"]
let herb = "Plan the herb beds"

step("01", "start") {
    _ = try needRow(herb + ", ", 40)
    let order = ["Needs you", "Agents", "Elsewhere (7)", "Claude projects · view only (2)", "Connections (1)"]
    var last: CGFloat = -1
    for header in order {
        let n = try needRow(header)
        check(n.frame.minY > last, "\(header) is out of order")
        last = n.frame.minY
    }
    for name in elsewhereNames { check(sidebar(name + ", ") != nil, "no Elsewhere row \(name)") }
    check(sidebar("Claude projects · view only (2)")?.has("collapsed") == true, "Claude projects is not closed")
    check(sidebar("Connections (1)")?.has("collapsed") == true, "Connections is not closed")
    check(sidebar("Check the overdue library loans") == nil, "a project row shows although the group is closed")
    check(sidebar("phone") == nil, "the connection row shows although the group is closed")
    check(sidebar("Hidden") == nil, "an empty Hidden group shows")
    check(!shows("OLD QUOTED"), "a quoted old message is on screen")
    check(sidebar("billing-export, ") != nil, "no agent billing-export")
    check(sidebar("shop-checkout, ") != nil, "no agent shop-checkout")
}

step("02", "open-app-row") {
    try openConversation(herb)
    check(waitFor(5) { fieldHasKeyboard() }, "the field does not have the keyboard: \(focused()?.role ?? "-") \(focused()?.text ?? "")")
    check(shows("Conversation of \(herb), read-only"), "no conversation above the field")
    check(shows("Type to continue here…") || field() != nil, "no placeholder")
    check(!shows(question), "the question is open before anything was typed")
    pause(1.5) // the conversation arrives
}

step("03", "type-hello") {
    typeText("hello")
    check(waitFor(5) { fieldValue() == "hello" }, "field holds \"\(fieldValue())\", not \"hello\"")
    _ = try need(question)
    check(shows("The Claude app gets a new entry; archive the old one there."), "the line about the old entry is missing")
    check(find("AXButton", "Continue here") != nil, "no Continue here button")
    check(find("AXButton", "Cancel") != nil, "no Cancel button")
}

step("04", "esc-keeps-text") {
    key(kEscape)
    check(waitFor(5) { !shows(question) }, "the question is still open")
    check(fieldValue() == "hello", "text after Esc: \"\(fieldValue())\"")
    check(fieldHasKeyboard(), "the field lost the keyboard")
}

step("05", "return-continues") {
    key(kReturn)
    _ = try need(question, 5) // the first Return asks again after Cancel
    key(kReturn)
    check(waitFor(30) { sidebar("Plan-the-herb-beds, ") != nil }, "no new agent in the sidebar")
    check(waitFor(20) { shows("Terminal of Plan-the-herb-beds") || shows("Typing into Plan-the-herb-beds") }, "the new agent is not selected")
    check(waitFor(10) { shows("Typing into Plan-the-herb-beds") }, "the new agent's terminal does not have the keyboard")
    pause(1.5)
    let screenText = tade(["capture", "Plan-the-herb-beds", "--lines", "20"])
    log("   screen of the new agent: \(screenText.debugDescription)")
    check(screenText.contains("hello"), "the draft is not in the input line")
    check(!screenText.contains("got: hello"), "the draft was sent")
}

step("06", "archive-reminder-done") {
    _ = try need("Last step: archive the old entry")
    picture(current + "-before")
    click(try need("Done", role: "AXButton").center)
    check(waitFor(5) { !shows("Last step: archive the old entry") }, "the reminder stays after Done")
}

step("07", "working-return-does-nothing") {
    try openConversation("整理發票匯出的欄位")
    typeText("wait")
    _ = try need(question)
    check(shows("Its current work is interrupted."), "no warning that work is interrupted")
    picture(current + "-before")
    key(kReturn)
    pause(4)
    check(!shows("Continuing…"), "Return continued a working conversation")
    check(shows(question), "the question closed")
    check(fieldValue() == "wait", "field: \"\(fieldValue())\"")
    check(tade(["elsewhere"]).contains("整理發票匯出的欄位"), "the working conversation left the list")
    check(sidebar("整理發票匯出的欄位, ") != nil, "the row is gone")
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
    check(find(nil, "All history comes along.")?.text == "All history comes along.", "wrong line for an ended one: \(find(nil, "All history")?.text ?? "-")")
    check(shows("Ended"), "not marked Ended")
}

step("09", "typing-over-conversation") {
    try openConversation("Sort holiday photos")
    pause(1.5)
    let conversation = try need("Conversation of Sort holiday photos, read-only")
    click(conversation.center)
    typeText("q")
    key(8, .maskControl) // Ctrl-C
    typeText("z")
    check(waitFor(5) { fieldValue() == "qz" }, "field holds \"\(fieldValue())\", not \"qz\"")
    check(fieldHasKeyboard(), "the field does not have the keyboard: \(focused()?.role ?? "-")")
    pause(1)
    check(!shows("Disconnected"), "q or Ctrl-C ended the conversation")
    check(shows("Conversation of Sort holiday photos, read-only"), "the conversation is gone")
}

step("10", "project-view-only") {
    try open("Claude projects · view only (2)")
    _ = try needRow("Check the overdue library loans, ")
    check(sidebar("Draft the weekly newsletter, ") != nil, "no title from the wake's message")
    check(sidebar("an older message") == nil && sidebar("OLD QUOTED") == nil, "an old message is a title")
    picture(current + "-group")
    try open("Check the overdue library loans, ")
    _ = try need("A Claude project runs this one, so you can only read it here.")
    _ = try need("Open in project", role: "AXButton")
    check(shows("View only"), "no View only chip")
    check(field() == nil, "a field on a view-only conversation")
    pause(1)
    announcements = []
    key(0) // "a"
    picture(current + "-flash")
    check(waitFor(3) { announcements.contains { $0.contains("A Claude project runs this one") } }, "typing is not answered; announced: \(announcements)")
}

step("11", "connection-disconnect-cancel") {
    try open("Connections (1)")
    let row = try needRow("phone")
    check(row.has("conversation"), "row text: \(row.text)")
    click(row.center)
    _ = try need("This lets your phone and Claude projects start conversations on")
    picture(current + "-row")
    click(try need("Disconnect", role: "AXButton").center)
    _ = try need("Cancel", role: "AXButton", 15)
    let dialog = windows().first { w in
        var nodes: [Node] = []
        walk(w, 0, &nodes)
        return nodes.contains { $0.role == "AXButton" && $0.has("Cancel") }
    }
    if let d = dialog, let b = attribute(d, kAXDefaultButtonAttribute) {
        let title = string(b as! AXUIElement, kAXTitleAttribute)
        check(title == "Cancel", "the default button is \"\(title)\"")
        var nodes: [Node] = []
        walk(d, 0, &nodes)
        check(nodes.contains { $0.has("整理發票匯出的欄位") }, "the question does not list the conversations")
    } else {
        check(false, "the dialog has no default button")
    }
    otherPictures(current)
    key(kReturn) // the default: Cancel
    check(waitFor(5) { find("AXButton", "Cancel") == nil }, "the dialog is still open")
    pause(2)
    check(sidebar("phone") != nil, "the connection is gone after Cancel")
}

step("12", "remove-from-list-and-show") {
    let name = "Check the overdue library loans"
    if sidebar(name + ", ") == nil { try open("Claude projects · view only (2)") }
    let row = try needRow(name + ", ")
    click(row.center, right: true)
    let item = try need("Remove from list", role: "AXMenuItem", 5)
    otherPictures(current + "-menu")
    click(item.center)
    _ = try needRow("Hidden (1)", 15)
    check(sidebar(name + ", ") == nil, "the row is still listed")
    try open("Hidden (1)")
    let show = try need("Show " + name, role: "AXButton", 5)
    picture(current + "-hidden")
    click(show.center)
    check(waitFor(15) { sidebar("Hidden (1)") == nil && sidebar(name + ", ") != nil }, "Show does not bring the row back")
}

step("12b", "cross-under-the-pointer") {
    let row = try needRow("Compare train routes, ")
    check(find("AXButton", "Close Compare train routes") == nil, "✕ shows without the pointer")
    CGEvent(mouseEventSource: source, mouseType: .mouseMoved, mouseCursorPosition: row.center, mouseButton: .left)!.post(tap: .cghidEventTap)
    let cross = try need("Close Compare train routes", role: "AXButton", 5)
    check(cross.frame.width >= 24 && cross.frame.height >= 24, "✕ is \(cross.frame.size)")
    check(sidebar("Compare train routes, ")?.frame.height == row.frame.height, "✕ changes the height of the row")
    picture(current + "-hover")
}

step("13", "settings") {
    key(43, .maskCommand) // ⌘,
    let label = "New Claude agents are also on my phone and claude.ai"
    _ = try need(label, 8)
    otherPictures(current)
    key(13, .maskCommand) // ⌘W
    check(waitFor(5) { !shows(label) }, "the Settings window stays open")
}

step("14", "arrow-keys-stay-in-sidebar") {
    try open("shop-checkout, ")
    pause(1)
    var seen = false
    for i in 1...8 {
        key(kDown)
        pause(0.8)
        check(!fieldHasKeyboard(), "arrow \(i) moved the keyboard into a field")
        check(!shows("Typing into "), "arrow \(i) moved the keyboard into a terminal")
        if field() != nil { seen = true; break }
    }
    check(seen, "the arrows never reached a conversation with a field")
    let first = field()?.text ?? ""
    key(kDown)
    pause(0.8)
    check(!fieldHasKeyboard(), "the next arrow moved the keyboard into the field")
    check((field()?.text ?? "") != first || !shows(first), "the next arrow did not move on in the sidebar")
    if field() != nil {
        key(kReturn)
        check(waitFor(5) { fieldHasKeyboard() }, "Return does not move to the field")
        check(!shows("Continuing…"), "that Return continued something")
    }
}

step("15", "agent-terminal-takes-typing") {
    try open("shop-checkout, ")
    let terminal = try need("Terminal of shop-checkout")
    pause(1.5)
    click(terminal.center)
    check(waitFor(5) { shows("Typing into shop-checkout") }, "the terminal did not take the keyboard")
    typeText("ping")
    key(kReturn)
    var screenText = ""
    check(waitFor(8) { screenText = tade(["capture", "shop-checkout", "--lines", "20"]); return screenText.contains("got: ping") },
          "the agent did not get the line: \(screenText.debugDescription)")
}

step("15b", "waiting-agent") {
    try open("billing-export, ")
    _ = try need("billing-export is waiting for you", 10)
    pause(1.5)
}

/// Every visible text, button and field of the window lies inside it and none covers another.
func checkLayout(_ what: String) {
    guard let w = mainWindow() else { return }
    let bounds = frameOf(w).insetBy(dx: -1, dy: -1)
    var nodes: [Node] = []
    walk(w, 0, &nodes)
    let kinds: Set<String> = ["AXStaticText", "AXButton", "AXTextArea", "AXTextField", "AXCheckBox", "AXMenuButton", "AXPopUpButton"]
    // the sidebar scrolls, so its rows below the window are not "cut off"
    let detail = bounds.minX + 370
    let leaves = nodes.filter { n in
        kinds.contains(n.role) && n.frame.width > 1 && n.frame.height > 1 && n.frame.minX >= detail
            && ((attribute(n.element, kAXChildrenAttribute) as? [AXUIElement])?.isEmpty ?? true)
    }
    log("   \(what): window \(frameOf(w)), \(leaves.count) elements checked")
    for n in leaves { check(bounds.contains(n.frame), "\(what): outside the window: \(n.role) \(n.text) \(n.frame)") }
    for (i, a) in leaves.enumerated() {
        for b in leaves.dropFirst(i + 1) {
            let cross = a.frame.intersection(b.frame)
            // the placeholder lies on the empty field on purpose
            if a.role == "AXTextArea" || b.role == "AXTextArea" { continue }
            if cross.width > 2 && cross.height > 2 { check(false, "\(what): overlap: \(a.role) \(a.text) and \(b.role) \(b.text)") }
        }
    }
}

step("16", "narrow-window") {
    resize(720, 600)
    check((mainWindow().map { frameOf($0).width } ?? 0) <= 760, "the window did not get narrow: \(mainWindow().map { frameOf($0) } ?? .zero)")
    try openConversation("Compare train routes")
    if fieldValue().isEmpty { typeText("x") }
    _ = try need(question)
    pause(1)
    checkLayout("question open")
    picture(current + "-question")
    try open("Sort holiday photos, ")
    pause(1)
    checkLayout("desktop conversation")
    picture(current + "-desktop")
    if sidebar("Check the overdue library loans, ") == nil { try open("Claude projects · view only (2)") }
    try open("Check the overdue library loans, ")
    pause(1)
    checkLayout("view only")
    picture(current + "-viewonly")
    try open("billing-export, ")
    pause(1.5)
    checkLayout("waiting agent")
}

// Chinese input with the real input method, when the machine lets it be switched on. Not counted as passed
// or failed when it does not; marked.swift checks the field's own logic either way.
func inputSource(_ id: String) -> TISInputSource? {
    let filter = [kTISPropertyInputSourceID as String: id] as CFDictionary
    return ((TISCreateInputSourceList(filter, true)?.takeRetainedValue() as NSArray?) as? [TISInputSource])?.first
}
resize(min(1280, screen.width - 20), min(900, screen.height - 60))
let previousSource = TISCopyCurrentKeyboardInputSource()?.takeRetainedValue()
var chinese = "not automated: no Pinyin input method on this machine"
let pinyin = "com.apple.inputmethod.SCIM.ITABC"
if let parent = inputSource("com.apple.inputmethod.SCIM"), let mode = inputSource(pinyin) {
    let a = TISEnableInputSource(parent), b = TISEnableInputSource(mode), c = TISSelectInputSource(mode)
    log("input method: enable \(a) \(b), select \(c)")
    step("17", "chinese-input") {
        try openConversation("Sort holiday photos")
        // whatever was typed before goes
        key(0, .maskCommand)
        key(51)
        pause(2)
        typeText("zhongwen")
        pause(1)
        picture(current + "-composing")
        otherPictures(current + "-composing")
        let composed = fieldValue()
        key(49) // space takes the first candidate
        pause(1)
        let value = fieldValue()
        log("   composing \"\(composed)\", after space \"\(value)\"")
        if value.unicodeScalars.contains(where: { $0.value > 0x2E80 }) {
            chinese = "ran with the Pinyin input method"
            key(0, .maskCommand)
            key(51)
            typeText("nihao")
            pause(1)
            key(kReturn) // the input method's Return: the letters, not "Continue"
            pause(2)
            check(!shows("Continuing…") && fieldValue() == "nihao", "Return while composing: field \"\(fieldValue())\"")
        } else {
            chinese = "not automated: the input method can be selected but does not compose here (field: \"\(value)\")"
        }
    }
    if let p = previousSource { TISSelectInputSource(p) }
    TISDisableInputSource(mode)
}
log("chinese input: \(chinese)")

app.terminate()
log("")
log("== result")
for (name, ok, why) in results { log((ok ? "PASS " : "FAIL ") + name + (ok ? "" : ": " + why)) }
exit(results.allSatisfy { $0.1 } ? 0 : 1)
