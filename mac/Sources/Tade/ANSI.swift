import SwiftUI

/// Converts tmux `capture-pane -e` output (SGR colour escapes) into an AttributedString.
enum ANSI {
    static let defaultFG = Color(red: 0.89, green: 0.91, blue: 0.94) // slate-200

    static func color256(_ n: Int) -> Color {
        let base: [(Double, Double, Double)] = [
            (0, 0, 0), (0.80, 0.19, 0.19), (0.05, 0.74, 0.47), (0.90, 0.90, 0.06),
            (0.14, 0.45, 0.78), (0.74, 0.25, 0.74), (0.07, 0.66, 0.80), (0.90, 0.90, 0.90),
            (0.40, 0.40, 0.40), (0.95, 0.30, 0.30), (0.14, 0.82, 0.55), (0.96, 0.96, 0.26),
            (0.23, 0.56, 0.92), (0.84, 0.44, 0.84), (0.16, 0.72, 0.86), (1, 1, 1),
        ]
        if n < 16 {
            let c = base[max(0, n)]
            return Color(red: c.0, green: c.1, blue: c.2)
        }
        if n < 232 {
            let v: [Double] = [0, 95, 135, 175, 215, 255]
            let i = n - 16
            return Color(red: v[i / 36] / 255, green: v[(i / 6) % 6] / 255, blue: v[i % 6] / 255)
        }
        let g = Double(8 + (n - 232) * 10) / 255
        return Color(red: g, green: g, blue: g)
    }

    static func parse(_ s: String) -> AttributedString {
        var out = AttributedString()
        var fg: Color? = nil
        var boldOn = false
        var dim = false
        var run = ""

        func flush() {
            guard !run.isEmpty else { return }
            var a = AttributedString(run)
            a.foregroundColor = (fg ?? defaultFG).opacity(dim ? 0.6 : 1)
            if boldOn { a.inlinePresentationIntent = .stronglyEmphasized }
            out.append(a)
            run = ""
        }

        let scalars = Array(s.unicodeScalars)
        var i = 0
        while i < scalars.count {
            let c = scalars[i]
            if c == "\u{1B}" {
                // CSI: ESC [ params final
                if i + 1 < scalars.count && scalars[i + 1] == "[" {
                    var j = i + 2
                    var params = ""
                    while j < scalars.count, !(scalars[j].value >= 0x40 && scalars[j].value <= 0x7E) {
                        params.unicodeScalars.append(scalars[j])
                        j += 1
                    }
                    if j < scalars.count && scalars[j] == "m" {
                        flush()
                        let ps = params.isEmpty ? [0] : params.split(separator: ";", omittingEmptySubsequences: false).map { Int($0) ?? 0 }
                        var k = 0
                        while k < ps.count {
                            let p = ps[k]
                            switch p {
                            case 0: fg = nil; boldOn = false; dim = false
                            case 1: boldOn = true
                            case 2: dim = true
                            case 22: boldOn = false; dim = false
                            case 39: fg = nil
                            case 30...37: fg = color256(p - 30)
                            case 90...97: fg = color256(p - 90 + 8)
                            case 38:
                                if k + 2 < ps.count, ps[k + 1] == 5 { fg = color256(ps[k + 2]); k += 2 }
                                else if k + 4 < ps.count, ps[k + 1] == 2 {
                                    fg = Color(red: Double(ps[k + 2]) / 255, green: Double(ps[k + 3]) / 255, blue: Double(ps[k + 4]) / 255)
                                    k += 4
                                }
                            case 48:
                                if k + 2 < ps.count, ps[k + 1] == 5 { k += 2 } else if k + 4 < ps.count, ps[k + 1] == 2 { k += 4 }
                            default: break
                            }
                            k += 1
                        }
                    }
                    i = j + 1
                    continue
                }
                i += 1
                continue
            }
            run.unicodeScalars.append(c)
            i += 1
        }
        flush()
        return out
    }
}
