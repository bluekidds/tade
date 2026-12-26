import SwiftUI
import AppKit

// Palette "Developer Tool / IDE": code dark + run green.
enum Theme {
    static let canvas = Color(red: 0x0F / 255, green: 0x17 / 255, blue: 0x2A / 255)   // #0F172A
    static let panel = Color(red: 0x1E / 255, green: 0x29 / 255, blue: 0x3B / 255)    // #1E293B
    static let line = Color(red: 0x33 / 255, green: 0x41 / 255, blue: 0x55 / 255)     // #334155
    static let run = Color(red: 0x22 / 255, green: 0xC5 / 255, blue: 0x5E / 255)      // #22C55E
    static let working = Color(red: 0x38 / 255, green: 0xBD / 255, blue: 0xF8 / 255)  // sky-400
    static let waiting = Color(red: 0xF5 / 255, green: 0x9E / 255, blue: 0x0B / 255)  // amber-500
    static let error = Color(red: 0xF8 / 255, green: 0x71 / 255, blue: 0x71 / 255)    // red-400
    static let text = Color(red: 0xF8 / 255, green: 0xFA / 255, blue: 0xFC / 255)     // #F8FAFC
    /// slate-400 #94A3B8: contrast 6.96:1 on canvas #0F172A, 5.71:1 on panel #1E293B (WCAG AA needs 4.5:1). Text #F8FAFC is 17.1:1.
    static let muted = Color(red: 0x94 / 255, green: 0xA3 / 255, blue: 0xB8 / 255)
    /// Muted at 75%: disabled / de-emphasised glyphs (a colour choice, not an animation).
    static let dim = Color(red: 0x94 / 255, green: 0xA3 / 255, blue: 0xB8 / 255).opacity(0.75)
    // Type scale (pt). Nothing in the app is smaller than fMicro.
    static let fSection: CGFloat = 11   // section headers: semibold
    static let fRow: CGFloat = 13       // row titles: medium
    static let fSecondary: CGFloat = 11 // secondary lines: regular
    static let fMicro: CGFloat = 10     // glyphs / badges only
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.regular)
        NSApp.appearance = NSAppearance(named: .darkAqua) // one dark theme app-wide (AC40.6)
        NSApp.activate(ignoringOtherApps: true)
#if UITEST
        UITestDriver.startIfAsked()
#endif
    }
    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }
}

@main
struct TadeApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) var delegate
    @StateObject private var engine = Engine()
    @AppStorage("menuBarIcon", store: AppDefaults.store) private var menuBarIcon = true
    @AppStorage("termFontSize", store: AppDefaults.store) private var termFontSize = 13.0

    var body: some Scene {
        WindowGroup(testInstanceTitle) {
            ContentView()
                .environmentObject(engine)
                .frame(minWidth: 720, minHeight: 560)
        }
        .defaultAppStorage(AppDefaults.store)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("New Agent…") { engine.showNew = true }.keyboardShortcut("n")
                Button("Headless Job…") { engine.showHeadless = true }.keyboardShortcut("j", modifiers: [.command, .shift])
                Button("Next Agent Needing You") { engine.jumpToNextAttention() }.keyboardShortcut("j")
                Button("Answer Yes, Then Next") { engine.replySelected(yes: true) }
                    .keyboardShortcut("y").disabled(!engine.canReplySelected)
                Button("Answer No, Then Next") { engine.replySelected(yes: false) }
                    .keyboardShortcut("y", modifiers: [.command, .shift]).disabled(!engine.canReplySelected)
                Button("Link Host…") { engine.showLink = true }.keyboardShortcut("l", modifiers: [.command, .shift])
                Divider()
                Button("Find in Sidebar") { engine.findToken += 1 }.keyboardShortcut("f")
                Button("Jump to…") { engine.showPalette = true }.keyboardShortcut("k")
                Button("Message Agent…") { engine.showMessage = true }.keyboardShortcut("m", modifiers: [.command, .shift])
                Button("Leave Terminal") { NSApp.keyWindow?.makeFirstResponder(nil) }.keyboardShortcut(".")
                Button("Past Conversations…") { engine.showHistory = true }.keyboardShortcut("h", modifiers: [.command, .shift])
                Button("Wall") { engine.showWall = true }.keyboardShortcut("w", modifiers: [.command, .shift])
                Divider()
                Button("Save Session") { engine.run(["save"], ok: "Session saved") }
                Button("Restore Session") { engine.run(["restore"], ok: "Session restored") }
                Divider()
                Toggle("Notifications", isOn: $engine.notifyEnabled)
                Toggle("Menu Bar Icon", isOn: $menuBarIcon)
            }
            CommandMenu("Conversation") {
                // No ⌘⌫ here: a menu would take the key from a terminal or a field. The sidebar reads it itself.
                Button(engine.selectedIsConnection ? "Disconnect…" : "Close") { engine.closeSelected() }
                    .disabled(!engine.canCloseSelected)
                Button("Delete conversation…") { engine.deleteSelected() }
                    .disabled(!engine.canDeleteSelected)
            }
            CommandMenu("Filter") {
                ForEach(StatusFilter.allCases) { f in
                    Button(f.title) { engine.statusFilter = f }
                        .keyboardShortcut(KeyEquivalent(f.key), modifiers: .command)
                }
                Divider()
                Toggle("Hide Idle Agents", isOn: $engine.hideIdle)
                Picker("Density", selection: $engine.density) {
                    Text("Comfortable").tag("comfortable")
                    Text("Compact").tag("compact")
                }
            }
            CommandMenu("Terminal") {
                Button("Bigger Text") { termFontSize = min(termFontSize + 1, 28) }.keyboardShortcut("=")
                Button("Smaller Text") { termFontSize = max(termFontSize - 1, 9) }.keyboardShortcut("-")
                Button("Actual Size") { termFontSize = 13 }.keyboardShortcut("0")
            }
        }

        MenuBarExtra(isInserted: $menuBarIcon) {
            MenuBarView().environmentObject(engine)
        } label: {
            let waiting: Int = engine.waiting.count + engine.waitingElsewhere.count
            Image(systemName: waiting == 0 ? "circle.grid.2x2" : "exclamationmark.circle.fill")
            if waiting > 0 { Text("\(waiting)") }
        }

        Settings { SettingsView() } // ⌘, (AC-PHONESET)
            .defaultAppStorage(AppDefaults.store)
    }
}

struct MenuBarView: View {
    @EnvironmentObject var engine: Engine
    var body: some View {
        Text("\(engine.workingCount) working · \(needYou(engine.waiting.count + engine.waitingElsewhere.count))")
        Divider()
        ForEach(engine.waiting) { a in
            Button {
                engine.select(a.name, focus: true)
                NSApp.activate(ignoringOtherApps: true)
            } label: {
                Label("\(a.stateWord): \(a.displayName)", systemImage: a.state == "error" ? "xmark.octagon.fill" : "exclamationmark.circle.fill")
            }
        }
        ForEach(engine.waitingElsewhere) { s in
            Button {
                engine.openElsewhere(s, focus: true)
                NSApp.activate(ignoringOtherApps: true)
            } label: {
                Label("Waiting: \(s.shownName)", systemImage: "exclamationmark.circle.fill")
            }
        }
        if !engine.waiting.isEmpty || !engine.waitingElsewhere.isEmpty { Divider() }
        Button("Open tade") { NSApp.activate(ignoringOtherApps: true) }
        Button("Quit") { NSApp.terminate(nil) }.keyboardShortcut("q")
    }
}
