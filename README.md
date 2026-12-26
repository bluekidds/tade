# tade

**See which of your AI coding agents needs you, across every tmux server and every machine, in one sidebar.**

tade is a small terminal app for people who run many coding agents at once. It finds the Claude Code, Codex, Gemini and other agent sessions you already have in tmux, here and over SSH, and shows which are working, which are done and which are waiting for an answer. You do not have to start them with tade.

![The tade sidebar: jump to the agent that waits for you and answer it](docs/demo.gif)

<sub>Recorded from the real interface with stand-in agents (`docs/demo/record.sh`).</sub>

- **Finds what is already running.** Every tmux server on this machine, whatever its socket, and other machines over plain SSH. Nothing is installed on the other side; it needs SSH and tmux.
- **Shows who needs you first.** Agents waiting for permission or input are pinned on top. `a` jumps to the next one, space answers it.
- **Start here, continue on your phone.** A Claude agent you start in tade can also be used from the Claude app on your phone. It is one conversation with one entry there ([how](#start-in-tade-continue-on-your-phone)).
- **Agents outlive the window.** Each one runs in tmux. Close tade and they keep working.
- **Agents can ask each other.** `tade ask reviewer "any bugs in the last commit?"` waits for the answer.
- **Small.** One Go binary of about 4 MB without third-party Go packages. With 50 idle stand-in agents the sidebar and its tmux server used 14 MB ([how it was measured](docs/bench/README.md)).
- **Terminal or Mac app.** Both use the same engine.

tade is young (first public version: 0.1.0). macOS and Linux; Windows only through WSL, which is untested.

## Install

You need [tmux](https://github.com/tmux/tmux) and at least one agent CLI.

```sh
curl -fsSL https://raw.githubusercontent.com/bluekidds/tade/main/install.sh | sh
```

This downloads the newest release for your system, checks its SHA-256 and installs `tade` and `tade-net` into `/usr/local/bin`, or `~/.local/bin` when that is not writable. `TADE_PREFIX=<dir>` installs into `<dir>/bin`.

From source (Go 1.24 or newer):

```sh
git clone https://github.com/bluekidds/tade && cd tade
sh install.sh
```

Then:

```sh
tade doctor   # which agent CLIs were found
tade          # open the sidebar
```

`tade` is the core. `tade web` and `tade bridge` live in the second binary, `tade-net`, so that the sidebar does not carry a network stack in memory.

### Mac app

The Mac app is built on your own Mac; there is no signed download yet. It needs Xcode or the Command Line Tools, and `tade` installed first.

```sh
sh mac/build.sh             # builds and opens mac/build/Tade.app
sh mac/build.sh --install   # also copies it to /Applications
```

It is native SwiftUI, with a real terminal ([SwiftTerm](https://github.com/migueldeicaza/SwiftTerm)), Approve and Deny buttons, diffs, notifications and a menu bar count of agents that need you. Settings (⌘,) has the switch for "on my phone".

## Start in tade, continue on your phone

Start your Claude conversations in tade. On the computer you type in a normal terminal; on the go you open the same conversation in the Claude app or on claude.ai. What you write in one place shows up in the other, and it stays one row in tade and one entry in the Claude app, also after you quit and resume it.

- **Mac app:** `⌘N`, choose `claude`, Create. "Also on my phone and claude.ai" is on by default. To turn that off for all new agents, use Settings (⌘,); the New agent sheet changes it for one agent.
- **Command line:** `tade new claude --phone`. Without `--phone` the agent stays on this computer.

This uses Claude Code's own [Remote Control](https://code.claude.com/docs/en/remote-control), so it needs a paid Claude plan and Claude Code signed in with that account; an API key does not work. Without it the agent still starts, only not on your phone. Your messages and the agent's output then go through Anthropic's servers to your phone. tade itself sends nothing.

**Conversations you started somewhere else.** The Mac app lists them under "Elsewhere": Claude conversations from the Claude app, claude.ai or another terminal window. Open one and type: tade asks once, stops the other copy and continues it here with its history. On the command line: `tade elsewhere` and `tade continue <ref>`. For a conversation from the Claude app, that app then shows a second entry; archive the old one there and do not use it again. See [Known limits](#known-limits) for the reason. A conversation that a Claude project runs can only be read here; you answer it in the project.

## Permissions

Read this before you use `flow`, `fanout` or the `ops` role.

- `tade new <agent>` starts an agent with its normal permission questions. `--yolo` turns them off for that agent.
- `tade flow` (its coding and commit steps), `tade fanout` and `tade -p --role ops` run **without permission questions**, because nobody is there to answer. They use each CLI's own switch, such as `--dangerously-skip-permissions`. tade prints a line on stderr when it does this.
- `fanout` works in separate git worktrees. That keeps changes apart; it is not a sandbox. `flow` works directly in your folder.
- To make `ops` ask again, set `"yolo": false` for that role in `~/.tade/config.json`.
- Sessions tade did not start are read-only unless you send to them yourself. tade closes one only when you ask for it and confirm; see [below](#link-the-tmux-sessions-you-already-have).

[SECURITY.md](SECURITY.md) says what the vault, the web page and the chat bridge protect against, and what they do not.

## How it compares

Other tools do this job too. Pick by what you need.

| | tade | [agent-deck](https://github.com/asheshgoplani/agent-deck) |
|---|---|---|
| Sessions you started yourself | show up in the list without importing, from every tmux socket, local and over SSH | `agent-deck discover` lists them, then you import |
| Other machines | SSH and tmux are enough | agent-deck runs there too |
| Mac app | yes, built from source | yes |
| Terminal typing delay, local | 24.9 ms | 25.3 ms |
| Memory of the manager, 50 agents | 27 MB (Mac app not included) | 387 MB |
| Memory with the agents, 5 agents | 666 MB | 656 MB |
| Idle CPU, 50 agents | 2.7 % | **2.3 %** |
| Maturity | new, few users | **established, larger community** |

Measured on 2026-12-20 on one MacBook Pro (macOS 15.6), a tade build from before 0.1.0 against agent-deck 1.16.46. At 50 agents, 5 were idle Claude Code sessions and the rest were shells. Real agents use far more memory than any manager: about 130 MB each. The Mac app adds about 113 MB RSS of its own. With it, tade uses more manager memory than agent-deck at 5 agents and about a third of it at 50. We did not measure busy agents, battery use or typing inside the Mac app.

## Agents
`claude` `codex` `grok` `agy` `muse` `gemini` `opencode` `copilot` `cursor` (`cursor-agent`) `kimi` `crush`.
Same flags everywhere (`--model --json --yolo`); `kimi`/`crush` are interactive only until you add a
`headless` command in `~/.tade/config.json`. `tade doctor` shows which of them are on your PATH.
Which of them can do what is in [ROADMAP.md](ROADMAP.md). Linked tmux sessions running any of these are recognised (gemini/copilot run under node: tade reads the pane title).
Context for gemini comes from its footer (`NN% context left`).

## 20–50 agents at a glance
The sidebar is built for many agents on several machines (keys: `a` next agent that needs you · `␣` reply — `y`/`n`/digit answer a `[y/n]` or numbered prompt inline and jump on · `/` filter · `n` new · `?` action menu · `D` dense · `H` hide idle · `K` full help):
- **Needs you (N)** is pinned on top: everything waiting for input/permission or errored, from every host.
- Groups by machine, then project, collapsible, with counts and state: `MINI · TMUX · 12 · 3 WAITING` (`↵` toggles, `←` collapses, `z` all).
- One compact line per agent: glyph, name, `▓▓▓░ 62% $12`.
- `/` filters live (name, project, kind, host); `a` / `Tab` jump to the next agent that needs you, `A` to the previous.
- Header totals: `tade 50 agents · 4 waiting · 12 working · $87`.
- A refresh is a constant number of tmux calls whatever the agent count (one batched capture per host).
- Lean start: nothing but the sidebar runs until your first agent; the pool is created with it.

## Daily use (terminal UI)
| Key | Action |
|---|---|
| `j/k` `↑/↓` or mouse | select an agent (it appears live on the right) |
| `↵` | focus the agent and type into it · **`Alt-s`** or `C-b s` comes back |
| `n` | new agent: `claude` `codex` `grok` `agy` `muse` `gemini` `opencode` `copilot` `cursor` `kimi` `crush` or a role `planner` `dev` `ops` (optional own git worktree) |
| `h` | headless one-shot job (`-p`), shows up as done ✓ / error ✗ |
| `f` | flow: Opus writes the spec → Sonnet implements → Haiku commits ([no permission questions](#permissions)) |
| `space` | quick reply (answer a y/n / permission prompt without entering) |
| `m` | send a bus message · `i` inbox · `d` git diff · `S` memory stats |
| `/` live filter · `a`/`Tab`/`A` next/prev agent that needs you · `↵`/`←`/`z` expand/collapse groups · `p` filter project · `P` pin · `R` rename · `x` kill · `q` detach (agents keep running) |

## CLI (also what agents use to talk to each other)
```sh
tade new dev --worktree                      # Sonnet in its own branch
tade -p "explain this repo" --agent grok     # same flags for every CLI: --model --json --yolo --bg
tade -p "rename files to kebab-case" --role ops
tade flow "add OAuth login" --dir ~/code/app
tade rc                                      # conversations started from Claude (projects, phone, web) running here
tade history login                           # past Claude conversations (this Mac + saved hosts), newest first
tade history resume 3f2a9c1e                 # continue one inside Tade (refuses if it is already open elsewhere)
tade focus local/ca4c810f                    # bring that session's own terminal window to the front (macOS)
tade agents                                  # peers + status (agents run this too)
tade send builder "spec is in SPEC.md"
tade ask reviewer "any bugs in the last commit?"   # waits for the reply
tade broadcast "freeze: release in 10 min"
```
### More commands
```sh
tade alerts [--ntfy URL] [--cmd CMD] [--interval 2s] [--once]   # notify on waiting/done/error (macOS notification by default;
                                                  # --cmd runs via sh -c with $TADE_AGENT $TADE_STATE $TADE_HOST; --once exits after the first alert, --timeout secs)
tade wall [--host H]                              # tiled window of all agents; linked sessions are read-only viewers
tade save / tade restore                          # ~/.tade/session.json (auto-saved on new/kill); claude resumes the same conversation
tade fanout "task" --agents claude,codex,grok [--n K] [--bg]    # same task in K worktrees (headless)
tade compare <id> [--json]  ·  tade pick <id> <run>            # diffstat/exit/time per run · merge the winner
tade review <agent> [--json]                      # numbered diff of the agent's worktree
tade note <agent> src/a.go:42 "extract this"      # review note → agent's inbox + live pane (REVIEW file:line text)
tade commit <agent>                               # ops role (haiku) drafts the message, commits locally, never pushes
tade usage [--json]                               # today's Claude Code tokens per project (~/.claude/projects)
tade ctx [--json] [--watch] [--all]               # context % / tokens / cost per session, local + linked, all CLIs
```
`usage --json` → `{"projects":[{"project","input","output","cache_read","cache_write"}],"total":{…}}` ·
`review --json` → `{"files":[{"file","lines":[{"n","kind":"+|-| ","text"}]}]}` · `compare --json` → `{"id","task","base","runs":[{"run","agent","model","branch","worktree","state","exit","seconds","files","insertions","deletions","diffstat"}]}`.

Roles and agent command lines live in `~/.tade/config.json` (optional; only `tade budget set` writes to it, and without it the built-in defaults apply) — e.g. make
`planner` use `codex:gpt-6` or point `muse` at a different binary.

## Link the tmux sessions you already have
tade finds Claude/Codex/Grok/Antigravity/Muse panes in **every** tmux server on this machine (any socket),
and on other machines over SSH. They show up grouped per machine (`LOCAL · TMUX`, `MAC-MINI · TMUX`).
```sh
tade link                      # what it can see here (+ --all for plain shells)
tade hosts add mac-mini        # any ssh destination; `tade hosts scan` lists Tailscale peers
tade send mac-mini/api "spec is ready"     # typed into that session
tade ask local/blog "status?"              # waits until its screen settles, returns the new output
tade show mac-mini/api                     # open it in the stage (↵ in the sidebar)
```
tade never closes those sessions by itself, and `tade kill` refuses them. You can:
```sh
tade close mac-mini/api                    # asks first; do it with --yes --pid N as it says
tade hide mac-mini/api                     # remove it from the list; it keeps running (tade unhide brings it back)
```
Closing ends only the agent, not your terminal window. The Mac app has Close in the row's menu; in the sidebar, `x` asks.

### Close and delete
`tade close <agent|ref>` puts a conversation away: the agent ends and the conversation stays in Past conversations (`tade history resume <id> --name <name>` opens it again). It asks when the agent works, waits for you, has a worktree with changes, or was not started by tade.

`tade delete <agent|ref|session id>` closes it and moves its files into one folder in `~/.Trash` of the machine that holds them (`~/.tade/trash` when the Trash can not be written), with a text file that names the original places. Nothing is removed. It always asks, refuses what a Claude project runs, and leaves an entry in the Claude app, which you delete there.

A row that says "Connection" is a `claude remote-control` server: it lets your phone and Claude projects start conversations on that machine. Disconnecting it (`tade close`) also ends the conversations that run through it.

## Vault: credentials per AI
```sh
tade vault set anthropic --env ANTHROPIC_API_KEY --agents claude     # prompts without echo
tade vault set xai       --env XAI_API_KEY       --agents grok
tade vault set meta      --env META_API_KEY      --agents muse
tade vault ls                    # names + policy, never values
tade vault check grok            # GRANT xai / DENY anthropic …
TADE_HOME=/tmp/tade-sandbox TADE_SOCKET=sandbox tade   # isolate ALL state (config, ctxcache, session, bus) and the tmux server
TADE_VAULT_STRICT=1 tade         # also strip un-granted AI keys inherited from your shell
```
On macOS secrets live in the login Keychain (service `tade-vault`), on Linux in an encrypted file. The policy is
stored with the secret, not in a plain file. Secrets are injected only at the moment the agent process starts and
never appear in tmux's environment, pane commands or `ps`. The vault stops keys from reaching the wrong agent by
accident. It does not stop a hostile program that runs as you: see [SECURITY.md](SECURITY.md).

## Context monitor (`tade ctx`)

Every session gets a `ctx` object (also in `agents --json` and `watch`). Sources, best first:
the Claude statusline (claude-pulse: `Context 29% $42.12 … Weekly 68%`), then the CLI's own log
(Claude jsonl, Codex rollout `token_count`, Grok `summary.json`; read by one batched script per host,
at most every 15 s), then generic patterns on the pane text (`57% context`, `12k tokens`). agy and muse
keep no token logs, so they show `n/a` unless their screen prints a number. Sidebar rows show `NN%`
(amber from 60, red with `!` above 80). `-1` in the JSON means unknown.

### Start an agent anywhere
`tade new claude --host mini --dir ~/Projects/x` (remote, tmux socket `tade-remote`, tade-owned) · `tade dirs --host mini ~/Projects --json` · `tade dirs --recent --json`.
`tade new claude --phone` (Mac app: "Also on my phone and claude.ai") adds `--remote-control <name>`: the agent stays a normal terminal in Tade and can be used from your phone at the same time, as one conversation with one entry there. In the app this is on by default for Claude agents; Settings (⌘,) turns that off. `tade restore`, protect and continuing such a past conversation add the flag again; agents started without it never get it.

`tade budget` counts what interactive sessions report. One-shot jobs (`tade -p`, `flow`, `fanout`) are not counted, so treat a budget as a warning, not a hard limit.

## Messages between agents
Messages are stored per recipient in `~/.tade/bus` and typed into the recipient's pane. `tade ask` waits for an answer to its own question (`tade send <you> --re <id> "…"`). There is no read receipt: a message to an agent that is not running waits in its inbox, and `tade send` says so.

## Known limits
- **Moving a conversation to tade adds an entry in the Claude app.** Claude Code gives a conversation that was started from the Claude app or claude.ai a new id there when it continues in a terminal (seen with 2.1.356 to 2.1.358). The history comes along, the entry does not. We found no command that archives the old entry, so you do that by hand. A message to the old entry starts a second copy that does not know what you do in tade; tade marks that row "Second copy". Conversations started in tade do not have this problem.
- **tade can not join a conversation that is already running elsewhere.** Claude Code's docs describe `claude -p "…" --cloud <id>`, which [sends one message](https://code.claude.com/docs/en/claude-code-on-the-web#send-follow-ups-from-the-cli), but no way to open the running conversation in a terminal. On the account we tested, `claude --cloud <id>` answered that this is not enabled for that account. If your account can do it, please open an issue.
- **Continuing a conversation from elsewhere works for Claude only.** `codex`, `grok`, `agy`, `muse` and the others can be started, watched and typed into in tade and in linked sessions. When they run in a plain terminal window or in their vendor's app, tade does not list them, and `tade restore` starts them with a new conversation. [ROADMAP.md](ROADMAP.md) says what is planned.
- **The Mac app is built from source.** There is no signed download yet.

## Remove
`tade kill-server` stops the agents tade started. Then delete `tade`, `tade-net`, `~/.tade` and, on a Mac, `Tade.app` and the Keychain items named `tade-vault`. `~/.tade/wt` holds the git worktrees of your agents, so look there for unfinished work first.

## Contributing
See [CONTRIBUTING.md](CONTRIBUTING.md). [SPEC.md](SPEC.md) lists every acceptance criterion and [CHANGELOG.md](CHANGELOG.md) what changed.

## License
[Apache-2.0](LICENSE). tade is not affiliated with Anthropic, OpenAI, Google, xAI, Meta or any other maker of the CLIs it runs.
