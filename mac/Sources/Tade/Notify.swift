import Foundation
import AppKit
import UserNotifications

/// Native notifications (F1). UNUserNotificationCenter only works inside a real .app bundle and when the
/// user allowed it; an ad-hoc signed build may be refused, so everything silently falls back to osascript.
final class Notifier: NSObject, UNUserNotificationCenterDelegate {
    static let shared = Notifier()
    var onSelect: ((String) -> Void)?
    /// Click on the alert of a session started from Claude (its bridge id).
    var onSelectRemote: ((String) -> Void)?

    private let q = DispatchQueue(label: "tade.notifier")
    private var native = false

    private var bundled: Bool {
        Bundle.main.bundleIdentifier != nil && Bundle.main.bundleURL.pathExtension == "app"
    }

    func start() {
        guard bundled else { return }
        let c = UNUserNotificationCenter.current()
        c.delegate = self
        c.requestAuthorization(options: [.alert, .sound]) { [weak self] granted, _ in
            self?.q.async { self?.native = granted }
        }
    }

    func post(title: String, body: String, agent: String) {
        send(title: title, body: body, identifier: "tade.agent.\(agent)", key: "agent", value: agent)
    }

    func postRemote(title: String, body: String, bridgeID: String) {
        send(title: title, body: body, identifier: "tade.remote.\(bridgeID)", key: "remote", value: bridgeID)
    }

    private func send(title: String, body: String, identifier: String, key: String, value: String) {
        q.async { [weak self] in
            guard let self else { return }
            if self.native {
                let content = UNMutableNotificationContent()
                content.title = title
                content.body = body
                content.sound = .default
                content.userInfo = [key: value]
                let req = UNNotificationRequest(identifier: identifier, content: content, trigger: nil)
                UNUserNotificationCenter.current().add(req) { [weak self] err in
                    if err != nil { self?.osascript(title: title, body: body) }
                }
            } else {
                self.osascript(title: title, body: body)
            }
        }
    }

    private func osascript(title: String, body: String) {
        func esc(_ s: String) -> String {
            s.replacingOccurrences(of: "\\", with: "\\\\").replacingOccurrences(of: "\"", with: "\\\"")
        }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
        p.arguments = ["-e", "display notification \"\(esc(body))\" with title \"\(esc(title))\""]
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        p.terminationHandler = { _ in } // Foundation reaps the child; no zombie
        DispatchQueue.global(qos: .utility).async {
            do { try p.run(); p.waitUntilExit() } catch {}
        }
    }

    // Show banners even while the app is frontmost.
    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .sound])
    }

    // Click → select that agent or session.
    func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                withCompletionHandler completionHandler: @escaping () -> Void) {
        if let name = response.notification.request.content.userInfo["agent"] as? String {
            DispatchQueue.main.async { self.onSelect?(name) }
        }
        if let id = response.notification.request.content.userInfo["remote"] as? String {
            DispatchQueue.main.async { self.onSelectRemote?(id) }
        }
        completionHandler()
    }
}
