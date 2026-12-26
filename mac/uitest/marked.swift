// Checks the field of mac/Sources/Tade/DraftField.swift while an input method composes: Return and Esc belong
// to the input method then. Compiled with that file alone; the rest of the app is stood in for below.
import SwiftUI
import AppKit

final class Engine: ObservableObject {
    var fieldFocusToken = 0
    var fieldFocusPending = false
}
enum Theme { static let text = Color.white }
enum TermHost { static func isTyping(_ event: NSEvent) -> Bool { true } }

final class Counts {
    var returns = 0
    var cancels = 0
}

@main
struct MarkedCheck {
    @MainActor static func main() {
        let counts = Counts()
        let field = DraftField(fieldRef: FieldRef(), text: "", editable: true, label: "check",
                               onText: { _ in }, onReturn: { counts.returns += 1 }, onCancel: { counts.cancels += 1 },
                               height: .constant(22))
        let coordinator = DraftField.Coordinator(field)
        let view = DraftTextView(frame: NSRect(x: 0, y: 0, width: 300, height: 40))
        view.delegate = coordinator
        var composing = 0
        view.onComposing = { composing += 1 }
        var failed: [String] = []
        func check(_ ok: Bool, _ what: String) { if !ok { failed.append(what) } }

        let newline = #selector(NSResponder.insertNewline(_:))
        let cancel = #selector(NSResponder.cancelOperation(_:))
        view.setMarkedText("ㄋㄧ", selectedRange: NSRange(location: 2, length: 0), replacementRange: NSRange(location: NSNotFound, length: 0))
        check(view.hasMarkedText(), "no marked text")
        check(composing == 1, "composing is not reported")
        check(!coordinator.textView(view, doCommandBy: newline) && counts.returns == 0, "Return is taken from the input method")
        check(!coordinator.textView(view, doCommandBy: cancel) && counts.cancels == 0, "Esc is taken from the input method")
        view.insertText("你", replacementRange: NSRange(location: NSNotFound, length: 0))
        check(!view.hasMarkedText() && view.string == "你", "committed text: \(view.string)")
        check(coordinator.textView(view, doCommandBy: newline) && counts.returns == 1, "Return after composing")
        check(coordinator.textView(view, doCommandBy: cancel) && counts.cancels == 1, "Esc after composing")

        print(failed.isEmpty ? "marked text: PASS" : "marked text: FAIL: " + failed.joined(separator: "; "))
    }
}
