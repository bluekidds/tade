# Contributing

Bug reports and small fixes are welcome. For a larger change, please open an issue first.

## Set up

You need Go 1.24 or newer, tmux and git. The Mac app also needs Xcode or the Command Line Tools.

```sh
sh build.sh                                        # ./tade and ./tade-net
GOTOOLCHAIN=go1.24.7 go test -count=1 ./...
GOTOOLCHAIN=go1.24.7 go test -count=1 -tags tadenet ./...
sh mac/build.sh --no-open                          # on a Mac; quits a running Tade.app
```

To try a build next to a tade you are using, give it its own state and tmux server:

```sh
TADE_HOME=/tmp/tade-try TADE_SOCKET=try ./tade
```

## What a change needs

1. An acceptance criterion in [SPEC.md](SPEC.md) that says what the user can now rely on.
2. A test that fails without the change.
3. `gofmt`, `go vet` with and without `-tags tadenet`, and the whole test suite passing.
4. No third-party Go packages.
5. Made-up names in tests and docs: no real hosts, folders, users or conversations.

Rules that are not up for trade: tade never kills, renames or types into a session it did not start unless the user asks, and it never deletes work that is not committed.

If you use a coding agent, point it at [AGENTS.md](AGENTS.md). You are responsible for what it writes.

By contributing you agree that your work is licensed under [Apache-2.0](LICENSE).
