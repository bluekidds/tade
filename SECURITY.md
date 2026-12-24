# Security

## Report a problem

Use **Report a vulnerability** on the repository's Security tab. Please do not open a public issue. Only the newest release gets fixes.

## What tade is

tade starts agent programs, types into terminals and runs commands over SSH, all as your own user. It is not a sandbox. An agent can do whatever you can do, within the permission settings of that agent's CLI.

`tade flow`, `tade fanout` and roles with `yolo` (by default `ops`) run agents without permission questions. See [Permissions](README.md#permissions).

## The vault

It keeps each API key from reaching an agent it is not meant for. Keys are stored in the macOS Keychain, or in a file encrypted with AES-256-GCM (key from PBKDF2-SHA256, 600,000 rounds). They are put into the environment of an allowed agent when it starts, and do not appear in `ps`, in tmux's environment or in pane commands.

It does **not** protect against a hostile program running as your user:

- On macOS such a program can ask the Keychain for the item through `/usr/bin/security`, as tade does.
- On Linux, when `TADE_VAULT_PASS` is set in your shell, the tmux server and other processes of your user can read it.
- An agent that was given a key can print it or send it somewhere.
- Without `TADE_VAULT_STRICT=1`, keys already in your shell that the vault does not manage are passed on to every agent.

## Messages between agents

A message is text typed into another agent's prompt. An agent that read something hostile can pass it on. Any process of your user can write to `~/.tade/bus` and claim any sender name.

## `tade web`

- It listens on `127.0.0.1` only, unless you pass `--public`.
- Every request needs the random token from `~/.tade/web_token`. Whoever has the token controls your agents.
- It speaks plain HTTP. For access from another device use an SSH tunnel or a VPN such as Tailscale.

## `tade bridge`

- The Telegram bot only obeys ids in `bridge.telegram.allow`. In a group, both the group and the sender must be listed.
- `/tail` and alerts send agent names, folders and screen text through Telegram or Slack.
- `tade alerts --ntfy` sends agent names and states to the server you name. An ntfy topic is readable by anyone who knows its name.

## Other machines

tade uses your own `ssh` with key login only. It installs nothing on them, but agents started there with `tade new --host` run there as your user.

## Network use

The core makes no connections of its own apart from the SSH connections you set up and `--ntfy`. There is no telemetry. The Mac app shows no web pages; "Open in browser" and "Show it" hand a claude.ai link to your browser. A new Claude agent in the Mac app is also reachable from your claude.ai account (Claude's Remote Control) unless you switch that off.
