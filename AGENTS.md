# tade: guide for coding agents

Tiny tmux-native multi-agent ADE: one Go binary (engine and terminal UI, no third-party
dependencies) and a native SwiftUI Mac app in `mac/` that drives it. Read [README.md](README.md)
for what it does and [SPEC.md](SPEC.md) for the acceptance criteria.

## Layout

- `*.go`: engine and TUI (the `tade` binary).
- `web/`: the page served by `tade web`, embedded in the binary.
- `mac/`: SwiftUI app. Its UI spec is `mac/UI-SPEC.md`.
- `packaging/`: release script and Homebrew formula.

## Build and check

```sh
GOTOOLCHAIN=go1.24.7 go build -o tade .
sh mac/build.sh   # on a Mac; needs `tade` installed (sh install.sh); quits a running Tade
sh ci.sh all      # every check CI runs
```

## Judgment calls

- A criterion in SPEC.md says what the user can now rely on, and its test fails without the change.
- `No-Behavior-Change:` and `skip-ok:` are for cases where that is true, not for getting to green.
- Made-up names in tests and docs (OSS-13): `oss_repo_test.go` checks e-mail addresses, home paths,
  session ids and keys; check names yourself.

## Other people's sessions

- Never type into, stop or change a tmux session that tade did not start without the owner asking.
- Linked sessions are read-only by default.

## How the maintainer works (optional)

The maintainer splits work by model, and `tade flow "goal"` runs this pipeline: Opus writes the
spec and acceptance criteria and reviews the result, Sonnet writes code and tests, Haiku does shell
and git work. Contributions do not have to follow it.

## Rules and what enforces them

| Rule | Enforced by |
|---|---|
| A product change comes with a criterion in SPEC.md and a test | R1, `ci/` |
| Tests named in SPEC.md exist; a new criterion names one | R2, `ci/` |
| No new skipped or ignored test without a reason | R3, `ci/` |
| No third-party Go modules; one toolchain | R4, `ci/` |
| gofmt, vet, macOS cross build | `sh ci.sh fast` |
| The whole suite (in parallel), the memory budget (AC2), no personal data (OSS-13) | `sh ci.sh test`, `test-full` |
| Nothing untested is merged | CI job `gate`, once it is a required check on `main` |
