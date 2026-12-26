# Roadmap

What works for each AI today, and what comes next. There are no dates.

## Today

| | claude | codex | grok | agy | muse |
|---|---|---|---|---|---|
| Start in tade, or link a running tmux session: watch and type | yes | yes | yes | yes | yes |
| See that it waits for you | yes | from the text on its screen | from the text on its screen | from the text on its screen | from the text on its screen |
| Same conversation after `tade restore` | yes | no, starts a new one | no, starts a new one | no, starts a new one | no, starts a new one |
| Listed when it runs in a plain terminal window | yes | no | no | no | no |
| Continue it in tade with its history | yes | no | no | no | no |
| Past conversations | yes | no | no | no | no |
| Use it from your phone at the same time | yes, with Remote Control | no | no | no | no |
| Conversations in the vendor's desktop app or cloud | only those that run on your machines | no | no | no | no |

`gemini`, `opencode`, `copilot`, `cursor`, `kimi` and `crush` are like codex in this table; less has been tried with them.

## Next: Elsewhere, restore and past conversations for codex, grok, agy and muse

Each of them has its own command to continue a conversation. We read these in the vendors' documentation and in `--help` (December 2026). **None of them has been tried with tade yet.**

| | version | by id | latest in the folder | where conversations are kept |
|---|---|---|---|---|
| codex | 0.166.0 | `codex resume <id>` | `codex resume --last` | `~/.codex/sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl` |
| grok | 2.0.21 | `grok --resume <id>` | `grok -c` | `~/.grok/sessions/<folder>/<id>/` |
| agy | 1.6.x | `agy --conversation <id>` | `agy -c` | `~/.gemini/antigravity-cli/conversations/<id>.db` |
| muse | 1.5.0 | `muse resume <id or name>` | `muse resume --last` | `~/.local/share/muse/sessions/YYYY/MM/DD/<id>/session.jsonl` |

Open questions:
- Which conversation does a running process hold? We found no reliable way for codex, grok and agy. `muse sessions --json` lists the running ones, without the process id.
- Two of the same kind in one folder: "latest" is then a guess, so the AI's own list should open instead.
- The Antigravity app keeps its conversations in another folder. According to its documentation, `/resume` in `agy` can import them.
- The ChatGPT app seems to share its folder with codex. Not confirmed.

Sources: [codex](https://learn.chatgpt.com/docs/developer-commands?surface=cli), [grok](https://docs.x.ai/build/features/sessions), [agy](https://antigravity.google/docs/cli/commands/resume), [muse](https://dev.meta.ai/docs/muse-code/changelog).

In the code, each AI is one provider (`provider.go`): find its conversations, ask, continue, resume. Claude is the example to follow. Help with trying the commands above is welcome.

## Later

- Finding out more reliably when an AI other than Claude waits for you.
- A signed Mac app to download.
