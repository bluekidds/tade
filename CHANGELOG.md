# Changelog

## 0.1.0

First public release.

- Sidebar for agents in tmux on this machine and over SSH, including sessions tade did not start; agents that need you come first.
- Start, message, ask and review agents from the command line; one-shot jobs with the same flags for every CLI.
- Same task in parallel worktrees (`fanout`), compare and merge one (`pick`); `flow` from plan to commit.
- Context use, cost and budgets per session. One-shot jobs do not count towards budgets yet.
- Vault that gives each API key only to the agents you name.
- Browser page (`tade web`), Telegram control and Slack alerts (`tade bridge`).
- Native Mac app, built from source. New Claude agents are also on your phone and claude.ai (Settings turns that off). Sessions started from Claude are read-only terminals with a "Move to Tade" button.
