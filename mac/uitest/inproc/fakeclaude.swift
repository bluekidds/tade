// The Swift twin of ../fakeclaude/main.go, for a Mac without Go. Built as a file named "claude".
import Foundation

let args = Array(CommandLine.arguments.dropFirst())
let env = ProcessInfo.processInfo.environment
setvbuf(stdout, nil, _IONBF, 0)

var sources: [DispatchSourceSignal] = []
func onStop(_ body: @escaping () -> Void) {
    for s in [SIGTERM, SIGHUP] {
        signal(s, SIG_IGN)
        let src = DispatchSource.makeSignalSource(signal: s, queue: .global())
        src.setEventHandler(handler: body)
        src.resume()
        sources.append(src)
    }
}
func forever() -> Never { while true { sleep(3600) } }

/// A `claude remote-control` server: idle children, their pids in TADE_FAKE_PIDS.
func server() -> Never {
    let count = Int(env["TADE_FAKE_CHILDREN"] ?? "") ?? 0
    let me = Bundle.main.executablePath ?? CommandLine.arguments[0]
    var kids: [pid_t] = []
    var childEnv = env
    childEnv["TADE_FAKE_IDLE"] = "1"
    let envp: [UnsafeMutablePointer<CChar>?] = childEnv.map { strdup("\($0.key)=\($0.value)") } + [nil]
    let words: [String] = ["claude", "--print", "--sdk-url", "x"]
    let argv: [UnsafeMutablePointer<CChar>?] = words.map { strdup($0) } + [nil]
    for _ in 0..<count {
        var pid: pid_t = 0
        if posix_spawn(&pid, me, nil, nil, argv, envp) == 0 { kids.append(pid) }
    }
    if let f = env["TADE_FAKE_PIDS"], !f.isEmpty {
        try? kids.map { String($0) }.joined(separator: " ").write(toFile: f, atomically: true, encoding: .utf8)
    }
    onStop {
        for k in kids { kill(k, SIGTERM) }
        exit(0)
    }
    signal(SIGCHLD, SIG_IGN)
    print("Fake remote control is on.")
    forever()
}

if args.first == "remote-control" { server() }
onStop { exit(0) }
if !(env["TADE_FAKE_IDLE"] ?? "").isEmpty { forever() }

var sid = ""
if let i = args.firstIndex(of: "--resume"), i + 1 < args.count { sid = args[i + 1] }
let cwd = FileManager.default.currentDirectoryPath
/// The session file that tells tade the conversation of this process.
func writeSession(_ sid: String, _ d: String) {
    let j: [String: Any] = ["pid": Int(getpid()), "sessionId": sid, "cwd": cwd, "kind": "interactive",
                            "entrypoint": "cli", "tmux": "a:@1.%1", "status": "idle"]
    let data = try! JSONSerialization.data(withJSONObject: j)
    FileManager.default.createFile(atPath: d + "/\(getpid()).json", contents: data, attributes: [.posixPermissions: 0o600])
}

if let d = env["TADE_CLAUDE_SESSIONS"], !d.isEmpty, !sid.isEmpty {
    writeSession(sid, d)
    print("Fake Claude, resumed conversation " + sid.prefix(8))
} else {
    print("Fake Claude, ready")
}
let folder = (cwd as NSString).lastPathComponent
print("\u{1b}]0;✳ \(folder)\u{7}", terminator: "") // Claude Code names its terminal
if folder == "billing" {
    print("\n Bash command\n   make invoices\n\n Do you want to run this command?\n ❯ 1. Yes\n   2. No, tell Claude what to do instead")
} else if folder == "reports" { // at work: the box and the footer that offers to stop it
    let rule = String(repeating: "─", count: 40)
    print("\n· Working… (esc to interrupt)\n\(rule)\n❯ \n\(rule)\n  esc to interrupt")
} else {
    print("Type a message and press Return.")
    if sid.isEmpty { // an idle input box, so that tade can tell that nothing runs
        let rule = String(repeating: "─", count: 40)
        print("\(rule)\n❯ \n\(rule)\n  ? for shortcuts")
    }
}
while let line = readLine() {
    let l = line.trimmingCharacters(in: .whitespaces)
    // "/clear": the same process goes on with a new conversation
    if l == "/clear", let d = env["TADE_CLAUDE_SESSIONS"], !d.isEmpty { writeSession("0000000c-1111-4222-8333-444455556666", d) }
    if !l.isEmpty { print("got: " + l) }
}
forever()
