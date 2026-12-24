# tade: guide for coding agents

Tiny tmux-native multi-agent ADE: one Go binary (engine and terminal UI, no third-party
dependencies) and a native SwiftUI Mac app in `mac/` that drives it. Read [README.md](README.md)
for what it does and [SPEC.md](SPEC.md) for the acceptance criteria.

## Layout

- `*.go`: engine and TUI (the `tade` binary).
- `web/`: the page served by `tade web`, embedded in the binary.
- `mac/`: SwiftUI app. Its UI spec is `mac/UI-SPEC.md`.
- `packaging/`: release script and Homebrew formula.

## Build

```sh
GOTOOLCHAIN=go1.24.7 go build -o tade .
GOTOOLCHAIN=go1.24.7 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/tade-darwin-arm64 .
sh mac/build.sh   # on a Mac; needs `tade` installed (sh install.sh)
```

## Test

```sh
GOTOOLCHAIN=go1.24.7 go test -count=1 ./...
```

Use Go 1.24.7: newer toolchains break the memory budget test. Many tests need `tmux`.

## Quality bar

- Every change comes with an acceptance criterion in SPEC.md and an automated test. The whole
  suite passes before delivery.
- No third-party Go dependencies.
- The sidebar stays within its memory budget (AC2).
- No personal data in tracked files (OSS-13): use made-up users, hosts, folders and session ids.
  `oss_repo_test.go` checks e-mail addresses, home paths, session ids and keys; check names yourself.

## Other people's sessions

- Never type into, stop or change a tmux session that tade did not start without the owner asking.
- Linked sessions are read-only by default.

## How the maintainer works (optional)

The maintainer splits work by model, and `tade flow "goal"` runs this pipeline: Opus writes the
spec and acceptance criteria and reviews the result, Sonnet writes code and tests, Haiku does shell
and git work. Contributions do not have to follow it.
