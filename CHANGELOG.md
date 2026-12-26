# Changelog

## 0.2.0

- Claude conversations outside tade (Claude app, desktop or a terminal window) are listed under "Elsewhere" and continued by typing in the field below them (`tade elsewhere`, `tade continue`). Those a Claude project runs are view only, with a button to open them in the project. This replaces "From Claude" and its "Move to Tade" button.
- A moved conversation gets a name of its own in the Claude app, and Tade says when the old entry was opened again. Rows with a machine-made name show the conversation's title; the sidebar search (⌘F) finds titles, names, folders and hosts.
- A `claude remote-control` server is listed as a connection, with the number of conversations running through it. Conversations tade did not start can be closed (asks first) or removed from the list (`tade hide`).
- Continuing and restoring conversations works for Claude only so far: `tade restore` starts codex, grok, agy and muse with a new conversation and says so. ROADMAP.md lists what works per AI.
- Fixed: after switching agents, the terminal could show a blank shell in place of the agent.
- "Stop" and "Hide from list" are now **Close** and **Delete conversation**. `tade close` puts a conversation away (it stays in Past conversations, with Undo); `tade delete` moves its files to the Trash of the machine that holds them. Both ask first where something would be lost. In the terminal sidebar `x` closes.
- The sidebar learns from tmux which agent printed instead of reading every screen each 1.2 s: a new question shows sooner and idle agents cost less. It keeps one extra tmux client for this, attached to a hidden session of its own (`_tadeterm_watch`); terminal focus events reach agents as before. While agents work the sidebar reads a busy screen every 2 s (before: 1.2 s) and turns the spinner a little slower.

## 0.1.0

First public release.

- Sidebar for agents in tmux on this machine and over SSH, including sessions tade did not start; agents that need you come first.
- Start, message, ask and review agents from the command line; one-shot jobs with the same flags for every CLI.
- Same task in parallel worktrees (`fanout`), compare and merge one (`pick`); `flow` from plan to commit.
- Context use, cost and budgets per session. One-shot jobs do not count towards budgets yet.
- Vault that gives each API key only to the agents you name.
- Browser page (`tade web`), Telegram control and Slack alerts (`tade bridge`).
- Native Mac app, built from source. New Claude agents are also on your phone and claude.ai (Settings turns that off). Sessions started from Claude are read-only terminals with a "Move to Tade" button.
