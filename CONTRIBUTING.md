# Contributing

Bug reports and small fixes are welcome. For a larger change, please open an issue first.

## Set up

You need Go 1.24 or newer, tmux and git. The Mac app also needs Xcode or the Command Line Tools.

```sh
sh build.sh                                        # ./tade and ./tade-net
sh ci.sh all                                       # every check CI runs (ci.sh says how to run one part)
sh mac/build.sh --no-open                          # on a Mac; quits a running Tade.app
```

To try a build next to a tade you are using, give it its own state and tmux server:

```sh
TADE_HOME=/tmp/tade-try TADE_SOCKET=try ./tade
```

Tests run in parallel processes, each with its own tmux servers; one that measures the machine or needs a shared place says so with `//ci:serial <reason>` (SPEC AC-CI).

## What a change needs

An acceptance criterion in [SPEC.md](SPEC.md) that says what the user can now rely on, a test that fails without the change, and `sh ci.sh all` passing. Use made-up names in tests and docs: no real hosts, folders, users or conversations. A draft pull request only gets the quick checks; the tests run once it is ready for review.

Rules that are not up for trade: tade never kills, renames or types into a session it did not start unless the user asks, and it never deletes work that is not committed.

If you use a coding agent, point it at [AGENTS.md](AGENTS.md). You are responsible for what it writes.

By contributing you agree that your work is licensed under [Apache-2.0](LICENSE).
