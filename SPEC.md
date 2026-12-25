# tade — spec, acceptance criteria, test plan

**Goal.** A light multi-agent ADE for macOS and Linux: a sidebar like the Claude app, every agent
(claude · codex · grok · agy/Antigravity · muse/Muse Code) in a tmux pane that survives the UI,
agents that can talk to each other, uniform headless `-p`, role routing
(Opus = planning/spec, Sonnet = main coding, Haiku = files/shell/git) and a vault that gives each
credential only to the AIs it is meant for.

## Architecture
- One static Go binary, **zero third-party dependencies** (no Bubbletea; raw ANSI + `stty`).
- A dedicated tmux server (`tmux -L tade`). Window `_ui:0` = sidebar pane + *stage* pane.
  Every agent is a pane in a hidden `_pool` session; selecting an agent `swap-pane`s it into the
  stage, so you get a live, fully interactive agent next to the sidebar (no screen scraping/re-render).
- Agent metadata lives in tmux pane options (`@tade_name`, `@tade_kind`…): no state file to corrupt;
  agents and metadata survive the UI, detaching, or the sidebar crashing.
- Status: pane dead + exit code → done/error; regexps on the last lines → waiting; content hash
  changes → working; else idle.
- Bus: append-only JSONL inbox per agent in `~/.tade/bus/`, plus live injection into interactive panes
  (bracketed paste). `tade ask` = send + block until the peer answers with `tade send`.
- Claude agents get the peer protocol via `--append-system-prompt`; others via `tade prime`.
- Vault: macOS Keychain (`/usr/bin/security`, values passed on stdin, hex-encoded) or AES-256-GCM
  file (PBKDF2-SHA256, 600k rounds). Policy (env name + allowed agents) is stored *inside* the
  encrypted value. A wrapper (`tade _exec`) injects granted secrets right before `exec`, and strips
  every other vault-managed key (strict mode also strips all known AI keys from your shell).

## Acceptance criteria (all automated — `go test ./...`)
| # | Criterion | Test |
|---|-----------|------|
| AC1 | Single binary, no third-party deps, macOS arm64 build < 6 MB | go.mod has no requires; dist size |
| AC2 | Sidebar RSS < 12 MB and ADE overhead (sidebar + tmux server) < 20 MB with 12+ agents | `AC2_memory_budget` |
| AC3 | Agents survive UI detach and UI crash; stage swapping never loses a pane | `AC3_*` (3 tests) |
| AC4 | `tade -p` builds correct argv for all 5 CLIs (model/json/yolo), stdin prompts, exit codes propagate | `TestHeadlessArgvAllAgents`, `AC4_*` |
| AC5 | `send` lands in inbox and live in the pane (UTF-8/中文 safe); `ask` round-trips agent→agent | `TestBus`, `AC5_*` |
| AC6 | Roles: planner=opus, dev=sonnet, ops=haiku(+auto-approve); `flow` runs them in order and hands the spec on | `TestRoles`, `AC6_*` |
| AC7 | Status: working / waiting / idle / done / error | `TestClassify`, `AC7_*` |
| AC8 | Vault: no plaintext at rest (value *or* policy), 0600, wrong pass/tamper rejected, granted only to allowed agents, never in tmux env, pane command or `ps` | `TestFileVault`, `TestAgentEnvScoping`, `AC8_*` |
| AC9 | `--worktree` gives an agent its own git worktree + branch, removed on kill | `AC9_*` |
| AC10 | Sidebar shows Claude-app sections (New, Search, Projects, Inbox, Pinned, per-project groups) | `AC10_*` |
| AC11 | Keyboard: `n` creates an agent from the sidebar; j/k moves the live preview | `AC11_*` |
| AC12 | Link tmux sessions tade did not start — every tmux socket on this Mac and on SSH hosts: discovered (AI CLIs only unless `--all`), listed in `agents`, grouped per machine in the sidebar, reachable by `send` and `ask` (screen diff, no cooperation needed), opened in the stage, and never killed by tade | `AC12_*` |

## UI design pass ("Developer Tool / IDE" palette)
Design system query "developer tool terminal multi-agent dashboard dark" → Developer Tool / IDE palette
(slate #0F172A / #1E293B, run-green #22C55E). Applied to the TUI:
- Panel background + muted text ≥ 4.5:1 (248 on 234 ≈ 7.6:1, hints 245 ≈ 5:1).
- Visible focus: accent bar ▌ + selection background + bold name.
- Colour is never the only signal: each state has its own shape and word (○ idle, ⠹ working, ◆ waiting, ✓ done, ✗ error).
- "Needs you" section on top for waiting/errored agents.
- Loading feedback: spinner only while something works; `TADE_REDUCED_MOTION=1` turns it off.
- No emoji icons; one consistent glyph set; contextual footer hints; errors in red next to the input.

## v2

### New features (v2)

- **F1 Attention alerts** — `tade alerts [--ntfy URL] [--cmd CMD]` watches all agents (incl. linked) and on a transition to waiting/done/error fires a macOS notification (osascript), an optional ntfy.sh POST (phone push), or a custom command; de-duplicated, at most one alert per agent per state change. GUI posts native notifications itself.
- **F2 Wall** — `tade wall [--host H]` opens a tiled tmux window showing every agent (local + linked) at once, read-only viewers for linked ones; GUI "Wall" grid of live screens.
- **F3 Session save/restore** — `tade save` writes `~/.tade/session.json` (name, agent, model, role, dir, worktree, pin); `tade restore` respawns them (claude with `--continue`); auto-save on every new/kill.
- **F4 Fan-out** — `tade fanout "task" --agents claude,codex,grok [--n K]` runs the same task in K parallel worktrees (headless), then `tade compare <id>` prints per-run diffstat + exit + duration, `tade pick <id> <run>` merges the chosen branch.
- **F5 Review notes** — `tade review <agent>` prints the agent's worktree diff with line numbers; `tade note <agent> <file>:<line> "comment"` sends a structured review note to the agent (bus + live pane). GUI diff sheet lets you click a line and add a note.
- **F6 Commit drafting** — `tade commit <agent> [--push=false]` asks the ops role (haiku, headless) for a commit message from the diff, commits in the agent's worktree, prints the message. Never pushes.
- **F7 Usage** — `tade usage [--json]` sums today's Claude Code token usage from `~/.claude/projects/**/*.jsonl` (input/output/cache) per project; shown in GUI footer.
- **F8 Jump anywhere** — GUI ⌘K palette (fuzzy over agents, hosts, actions); TUI `/` already exists.
- F9–F12 already shipped: worktree isolation, multi-agent (5 CLIs), remote tmux linking, credential vault.

### Acceptance criteria (automated)

| # | Criterion | Test |
|---|---|---|
| AC14 | `alerts` fires exactly once per transition into waiting/done/error, to `--cmd` with name+state in env, and never for linked sessions' unchanged state | `AC14_alerts` |
| AC15 | `wall` creates one window whose pane count = agent count, linked panes read-only | `AC15_wall` |
| AC16 | `save` → `kill-server` → `restore` brings back same names/agents/dirs | `AC16_restore` |
| AC17 | `fanout` with 3 runs makes 3 worktrees/branches, `compare` lists all 3 with diffstat, `pick` merges one | `AC17_fanout` |
| AC18 | `note` delivers `REVIEW <file>:<line>` text to inbox and pane; `review` shows numbered diff | `AC18_review` |
| AC19 | `commit` commits in the worktree with the ops-agent message, no push | `AC19_commit` |
| AC20 | `usage` parses fixture jsonl correctly (totals per project) | `TestUsage` |
| AC21 | Memory budget still holds (AC2) with all v2 code; binary < 6 MB | `AC2`, dist size |
| AC22 | Pane titles are output (`agents`/`link`/`hosts inspect`/`watch` JSON + TITLE column, spinner glyphs stripped); tables size columns from content (CJK-aware, capped); `stats` has a linked section with local RSS; `ssh mini` and `mini` share one ControlPath; `tade reload` restarts only the sidebar and agents survive; install.sh warns when the server runs an older build | `AC22_title_and_reload`, `TestTitleAndTables`, `TestScanTitleAndPID`, `TestSSHControlPathNormalised`, `TestLinkedStats` |
| AC23 | Context monitor: every agent (local + linked) has a `ctx` object (`pct`/`tokens`/`window`/`total`/`cost`/`model`/`source`/`weekly`/`session`, -1 = n/a) in `agents --json` and `watch`; sources statusline (claude-pulse, parsed field-by-field from the last 15 lines, ANSI/box/bar tolerant, case-insensitive, may wrap: `Session NN% | Weekly NN% | Context NN% | cache NN% | $cost`) > transcript (claude jsonl located via pane_pid → descendant interactive claude → `~/.claude/sessions/<pid>.json` sessionId, else `--resume/-r/--session-id` args, else newest-in-cwd flagged source `transcript?`; `bg-spare` and `--print`/`-p` processes are never attributed; codex rollout `token_count`, grok `summary.json`; ONE batched script per host, ≤ every 15 s; claude panes with a statusline are read too to calibrate the window); window = `context_windows` table in config (default `claude-opus-5-5`=300000, unknown claude 200000, `[1m]` 1000000) overridden by self-calibration tokens/pct per model > generic screen regex; `tade ctx [--json] [--watch] [--debug <name>]` table + total cost (`--debug` prints the raw last 15 screen lines, parsed statusline fields, matched pid/sessionId/transcript, tokens, window + its origin); sidebar shows `NN%` (amber ≥ 60, red + `!` > 80); agy login screen classifies as waiting; Mac app shows bar/%/cost, sorts by highest context, notifies once per crossing of 80% | `AC23_context_monitor`, `TestCtxStatusline`, `TestCtxGenericScreen`, `TestCtxClaudeTranscript`, `TestCtxCodexRollout`, `TestCtxGrokSummary`, `TestCtxScriptEndToEnd`, `TestCtxMergeAndCell`, `TestCtxStatuslineVariants`, `TestCtxProcessMapping`, `TestCtxWindowTable`, `TestCtxWindowCalibration`, `TestCtxDebugOutput`, `TestClassifyLogin` |
| AC24 | Claude's own data first (supersedes AC23 source order for claude): (1) session-matched transcript (`sessions/<pid>.json` or `--resume`; remote panes keep `pane_pid` — used only inside scripts run on that host, never for local RSS) → tokens = input+cache_read+cache_creation of the last assistant usage, pct = tokens/window (e.g. `189.9k/300k 63%`); (2) statusline; (3) cwd-guessed `transcript?` only if nothing else. A `/compact` (`compact_boundary` / `isCompactSummary`) after the last assistant usage → tokens unknown until the next reply (statusline pct if present, tokens `~pct×window`, else source `compacted`, pct n/a). Cost = whole-session sum of deduplicated (message.id+requestId) usage × config `prices` ($/Mtok in/out/cache_write/cache_read; defaults opus-5-5 5/25/6.25/0.5, sonnet-5-5 3/15/3.75/0.3, haiku-5-5 1/5/1.25/0.1); unpriced model → n/a; statusline cost only as fallback and only as a complete `$NN.NN` (truncated `$3` rejected). `claude remote-control` panes → source `remote-control`, n/a, never the cwd. `tade ctx` CONTEXT = bar + `189.9k/300k 63%`; `--debug` adds the source decision chain and per-model cost breakdown | `TestScanTitleAndPID`, `TestStatsIgnoresRemotePID`, `TestCtxCostDedupe`, `TestCtxCompactFixture`, `TestCtxStatuslineTruncatedCost`, `TestCtxSourcePriority`, `TestCtxRemoteControl`, `TestCtxScriptCostAndCompact` |
| AC25 | Cost policy + incremental cost: (1) a complete statusline `$NN.NN` is Claude Code's official total → `cost_src` `claude`; (2) otherwise cost = main jsonl + `<sessionId>/subagents/*.jsonl` priced from usage (deduped by message.id+requestId), since file start, `cost_src` `transcript+sub`, shown with `≈`; (3) still being read → `cost_pending` (`…`), never a partial number. The script receives per-file byte offsets (+ head signature for the main file) and reads only new bytes (`tail -c +off+1`, at most 48 MB / 60 files per run; a trailing partial line is left for the next run); tade keeps cumulative per-file sums + a recent-id set (a message streamed across two runs is not double counted), persisted in `~/.tade/ctxcache.json` (entries unseen for 7 days pruned); a shrunk / rewritten file resets. Cost is re-read at most every 60 s per host (context every 15 s; immediately while catching up); context uses only `tail -c 1000000`. `tade ctx` prints what is ready (`…` for pending) unless `--wait`. Calibrated windows round to 1k and snap to a table value within 1%; windows print as `300k` everywhere. Sidebar (TUI + Mac) context line is fixed: bar, `NN%` or `—` (never truncated), cost (`$279` / `≈$279` / `…`); subtitle truncates first | `TestCostIncrementalMatchesFull`, `TestCostTruncationResets`, `TestCostIncludesSubagents`, `TestCostBudgetCatchesUpInSteps`, `TestCtxCachePersists`, `TestCostPolicyPrecedence`, `TestCtxWindowRounding`, `TestCtxMergeAndCell` (Swift side: manual) |
| AC26 | macOS field fixes (2026-12-19): (1) agy db opens `mode=ro` first, then `mode=ro&immutable=1` (WAL db with no -shm); sqlite3's error text goes to `ctx --debug`, never a silent "0 of 0"; (2) agy rowids are 0-based: nothing-read-yet = -1, row 0 and single-row dbs are read, old caches dropped; `gemini` default window 1M; (3) default prices for fable-5-2, opus-5 / 4-8 / 4-7 / 4-6, sonnet-4-6, haiku-4-5; a session with some unpriced model shows the known part with `+` (`≈$123+`, `cost_partial`), unpriced models listed in `--debug`, none priced → n/a; (4) transcript cost = usage since THIS claude process started (`ps etime`, 5 s slack): main file from the first line with `timestamp` ≥ start, subagent files only if mtime ≥ start; cache keyed per (session, start) and reset when the process changes; (5) the start offset is found by binary search over small `tail -c`/`head -c` windows (`findoff`), so only post-start bytes are scanned; per-run budget 96 MB; one-shot `tade ctx` keeps catching up for ≤ 3 s before printing; `tade agents` never scans transcripts for cost (cache only); (6) `--debug` "no match" text is CLI-specific; (7) all state lives under `$TADE_HOME` (default `~/.tade`; `TADE_SOCKET` only isolates tmux) and `config.json` is only ever created when missing (O_EXCL), never rewritten on load | `TestFindoffBinarySearch`, `TestCostSinceProcessStart`, `TestPartialCost`, `TestAgyRowidZero`, `TestAgyImmutableRetry`, `TestAgySqliteErrorSurfaced`, `TestGeminiWindowDefault`, `TestNoMatchWhyIsPerCLI`, `TestTadeHomeAndConfigNotRewritten`, `TestNoCostSkipsScan` |
| AC27 | macOS profiling + cost policy (2026-12-19): (1) the host script detects the stat flavour (GNU/BSD) once and lists directories with ONE `statlist` call (`mtime size path`) — agy conversations (newest 20 kept, `-wal` mtime counts, empty dbs ignored), codex rollouts, claude subagent files; 302 agy dbs list in ~30 ms instead of ~1.8 s; (2) agy/codex code is only in the script when such a pane exists on the host; an agy pane matched < 10 s ago is passed to the script as a hint (no process walk, no listing again) so the catch-up loop does not redo it; (3) `TADE_TRACE=1` prints per-phase timings to stderr (`ctx`, `agents`); (4) claude cost policy: statusline `$` (complete) → "claude"; else claude-pulse `~/.cache/claude-status/stdin_ctx.json` of THIS session, ≤ 10 min old → "claude"; else `~/.claude.json` lastSessionId == session → lastCost + since-start transcript → "claude+" (`≈`); else since-start transcript, `$0.00` when nothing spent yet, always partial (`≈$X+`, `cost_partial`, `cost_note` "since resume only"); only the needed numbers leave the host, `--debug` names the rule that fired; (5) agy `--debug` source line says `agy-db?`/"agy conversation db", not "transcript?"; (6) `loadConfig` never writes anything (missing config = in-memory defaults) | `TestBatchStatBSDAndGNU`, `TestAgyListingBatched`, `TestNoAgyPaneSkipsAgy`, `TestTraceOutput`, `TestClaudeCostPolicyPrecedence`, `TestClaudeCostZeroSinceStart`, `TestClaudeCostPolicyUnit`, `TestClaudeCostUnderBSDStat`, `TestTadeHomeAndConfigNotRewritten` |
| AC28 | Stable claude cost (2026-12-19): (1) every complete official cost (footer or stdin_ctx.json) is remembered per session in ctxcache (`official`: value, since-start transcript cost at that moment, process start); when the footer is later cut, cost = remembered + transcript growth since → "claude+" (not partial); dropped when the process start differs; (2) `--json` costs are rounded to cents (output only); (3) codex rollout reads in the host script ignore oversized lines containing the words token_count/turn_context, so a context-only run cannot print megabytes | `TestRememberCostBridgesTruncatedFooter`, `TestCtxJSONCostRoundedToCents`, `TestCtxScriptBoundsCodexLines` |
| AC28 | Retest fixes (2026-12-19): (1) when an official cost wins (statusline `$`, rule 2) `cost_partial`/`cost_note` from the transcript path are cleared (`$42.48`, not `$42.48+`), `ctx` footnote states "since resume only" and "model without a price" separately (rule 4 notes both); (2) the claude part of the host script is process-lean: ONE `ps` (+ one `ps etime` only for cost scans) and ONE awk resolve every claude pane's descendants / sessionId / start time / ISO start (no per-pane `ps`, `date`, `sed`, `tr`), `~/.claude.json` is pre-filtered with grep before awk, `stdin_ctx.json` read with one awk, costscan merges its two awks and drops `tr`/`basename`/`od`/`cut`, context reads `tail -c 262144` first (1 MB only when no usage line is in it); warm script on the 8-pane fixture: 176 → 45 process spawns; (3) `tade agents` persists each pane's last transcript read in `ctxcache.json` (`panes`, 24 h) and never runs the host script while every pane of the host has an entry younger than 30 s; when it must read, it runs the context-only variant (`CTXONLY=1`: no cost scan, no `~/.claude.json`, no stdin_ctx) and keeps the cost of the earlier full read | `TestOfficialCostClearsTranscriptCaveats`, `TestCtxFootnoteSeparatesReasons`, `TestAgentsUsesFreshPaneCache`, `TestCtxOnlyScriptSkipsCost`, `TestFixtureBench` (env-gated profiler), all `TestCtx*`/`TestCost*` end-to-end script tests |
| AC24 | Native terminal in the Mac app: `tade type <a> --raw -- "text"` types literal text with no Enter (multi-line is bracketed-pasted; works for linked panes); the app's screen is a focusable view (click to focus, focus ring + "Typing into …" strip, amber for linked sessions, Esc twice / ⌘. leaves), keys map to `tade key`, IME commits go to `type --raw`, printable text coalesces within 25 ms on one ordered queue, screen refreshes at once and every 150 ms for 2 s after input; the Type/Message bar is gone, Message is ⌘⇧M | `AC10`-style accept step `type --raw` in `accept_test.go` (Swift side: manual) |
| AC39 | Real terminal (2026-12-20): `tade term [--print] <agent>` resolves the agent (tade-owned, linked local, linked remote) and `exec`s a real tmux client on the calling PTY through a throwaway GROUPED session (`new-session -s _tadeterm_<pid> -t <session-id> ; set-option destroy-unattached on ; set-option status off ; select-window -t <window-id> ; select-pane -t <pane-id>`), so selecting the agent's window never changes what other clients look at and the viewer session disappears on detach; the target session is never killed or renamed. Socket: `-L $TADE_SOCKET` (default `tade`) for tade agents, `-S <sock>` for linked local panes; linked remote panes run `ssh -tt` with the same `ControlMaster/ControlPath/ControlPersist` options as `runOn`, remote command = PATH fix + `LANG/LC_ALL=en_US.UTF-8` + `exec tmux -u -S <sock> …` with every argument shell-quoted. `--print` prints the argv instead of exec. An agent on the `_ui` stage window is attached the same way (its sidebar pane is visible too — edge case). Mac app: the detail pane is a SwiftTerm `LocalProcessTerminalView` running `tade term <agent>` (SF Mono 13, theme colours, keys/IME/paste/mouse/resize straight to the PTY, Esc goes to the agent, ⌘-shortcuts reach the app menu, ⌘. leaves, click focuses); one live terminal at a time (selection change terminates the old process); no `capture` polling for the selected agent (Wall tiles/previews unchanged); process exit shows a Disconnected overlay with Reconnect; linked sessions keep the amber ring. The InputPipe/NSTextView terminal is removed. | `TestTermArgvTadeOwned`, `TestTermArgvTadeSocketEnv`, `TestTermArgvLinkedLocal`, `TestTermArgvLinkedRemote`, `TestTermNoSuchAgent` (Swift side: manual) |

### v2 implementation notes (Sonnet)
- `alerts --once`: baseline poll, then exit 0 after the first poll that fires an alert (exit 1 after `--timeout` seconds, default 60). A state must be seen on 2 consecutive polls before it fires (debounce).
- `fanout`: blocking unless `--bg`; runs = `--n` (default: number of agents, agents round-robin); each run commits its result to branch `tade/fan-<id>-<n>`; `pick` merges with `--no-ff`, then removes the worktrees (branches are kept).
- `usage --day YYYY-MM-DD --root DIR` override the day and the projects dir (used by tests).

## AC34–AC37 (agent-deck round B)

New files: `budget.go`, `bridge.go`, `web.go`, `web/index.html` (embedded), `deck_b_test.go`. Extra config keys are decoded by `budget.go` itself from `config.json` (`budgets`, `bridge`, `web`); `config.go` is untouched.

| # | Criterion | Test |
|---|---|---|
| AC34 | Cost budgets. `config.json` `"budgets": {"daily": 50, "per_agent": {"<name-or-kind>": 10}, "action": "warn"\|"block"}`. Today's (local day) spend per agent = growth of its session cost (a restarted session counts from 0; a linked session with no history is baselined, not billed), kept in `TADE_HOME/budget.json` (0600), days older than 30 pruned. 80% and 100% each alert once per day per limit through the alerts system (`tade alerts`, bridges). `action=block` makes `tade new` / `tade -p` / `tade fanout` fail with a clear message for an exhausted daily limit or that agent's/kind's limit; `--force` overrides; linked sessions are only alerted on, never blocked. `tade budget [--json]`, `tade budget set daily N`, `set agent <name\|kind> N`, `set action warn\|block` (0 removes). `tade watch` JSON carries `budget: {spent, limit, pct, …}`. Headless `-p` run costs are not recorded (no cost counter); `ledger.addSpend` is the hook. | `TestBudgetMath`, `TestLedgerPrune`, `TestBudgetUpdatePersistsAndWatchField`, `TestBudgetBlockAndForce` |
| AC35 | `tade bridge telegram [--once]`: long-poll `getUpdates` (timeout 50) + `sendMessage` over net/http. Token only from the vault (`printf '%s' TOKEN \| tade vault set telegram_token --env TELEGRAM_TOKEN --agents none`); scrubbed from every log line and error (url.Error unwrapped). Only chat ids in `bridge.telegram.allow` are served; others are logged by id without content. Commands `/list` (waiting first, state, ctx%, cost), `/waiting`, `/status`, `/tail <a> [n≤60]` (ANSI stripped), `/send` (linked panes refused unless `bridge.allow_linked_send`), `/ask`, `/budget`. Push alerts (waiting/done/error/budget) to allowed chats. `bridge.telegram.api_base`, `.backoff`, `.poll_timeout` configurable. | `TestTelegramAllowedIgnoredAndNoTokenLeak`, `TestTelegramErrorsNeverContainToken` |
| AC36 | `tade bridge slack [--once\|--test]` posts the same alerts as `{"text": …}` to the incoming webhook stored in the vault as `slack_webhook` (never in errors/logs). Slack is alerts-only; interactive control is Telegram or `tade web`. | `TestSlackPayloadAndPost` |
| AC37 | `tade web [--addr 127.0.0.1:7766] [--public]`: one embedded page (< 40 KB, no CDN) + JSON API `/api/agents` (one call per 2 s for all agents, with `can_send` and `budget`), `/api/capture?agent=&n=` (ANSI), `POST /api/send`, `POST /api/key` (allow-listed keys), `/api/budget`. Token in `TADE_HOME/web_token` (0600), `Authorization: Bearer` or `?token=`, printed once as a URL; 401 otherwise; binds 127.0.0.1 unless `--public`. Linked panes are read-only (403) unless `web.allow_linked_send` / `bridge.allow_linked_send`. Separate process; nothing added to default startup. UI: attention-first "Needs you", host → project groups (collapsible, filter), live view (1 s), send box, Enter/Esc/^C/↑/↓, Approve (Enter). | `TestWebAuthAPIAndLinkedReadOnly`, `TestWebIndexSizeAndNoCDN` |

## AC29–AC33 (agent-deck round A)

Round A makes tade lean at 0 agents, **manageable at 20–50 agents across machines**, wider in agent support, and installable on Linux/Homebrew.

| # | Criterion | Test |
|---|---|---|
| AC29 | Lean startup. (1) No pool/spare holder before the first agent: `ensureServer` creates only `_ui`; the `_pool` session is born with the first `spawn` (and again after the last agent is killed). (2) The sidebar process runs `SetGCPercent(50)` + a soft 24 MB `SetMemoryLimit`; the persistent ctx/cost cache is loaded lazily (first refresh with panes), not in `newTracker`. (3) The first frame is painted before any tmux scan, ssh discovery or ctx work (external polling starts after the first refresh). Targets (Linux): sidebar VmRSS ≤ 8 MB with 0 agents (measured 6.7–7.1 MB, so a 7 MB limit failed at random), no pool process, first UI text ≤ 50 ms (measured 20 ms incl. tmux server start). | `TestAC29_NoPoolBeforeFirstAgentAndSidebarRSS`, `TestAC29_FirstFrameFast`, `TestAC29_LazyCostCache` |
| AC30 | Scale (50 agents, several hosts). (a) Attention-first: a pinned **Needs you (N)** group on top (waiting, then errored, across all hosts), then Pinned, then groups; inside a project working agents come before idle/done. (b) Grouping host → project (cwd basename); host headers appear when more than one machine group exists; headers are collapsible (`↵`/click toggles, `←` collapses the group of the selected agent, `z` collapses/expands all) and show counts + aggregate state (`MINI · TMUX · 12 · ◆3 WAITING ●4 WORKING`: symbol + count + short word); groups holding something that needs you sort first. (c) Compact one-line rows: state glyph, name, `▓▓▓░ 62% $12` (degrades with width, never wraps, `!` above 80 %). (d) `/` is a **live** filter (name, project, kind, host, role, model, title; every word must match; Esc restores). (e) `a`/`Tab` jump to the next agent that needs you, `A` to the previous (the spec's `n`/`N` collide with "new agent", which keeps `n`). (f) Header: `tade 50 agents · 4 waiting · 12 working · $87` (narrow: `tade 50  ◆4 ●12 $87`; $ = sum of the listed sessions' cost). (g) A refresh costs O(1) tmux invocations in the number of agents: one `list-panes`, one chained `capture-pane` call for every local pane, one script per linked host (`Tracker.Poll`, `captureBatch`); measured 4 tmux calls for 5 and for 50 panes (15 ms vs 137 ms for 50 single captures). (h) `agents --json` / `watch` rows carry `group` (`host/project`), `attention` (`needs_you`\|`working`\|`idle`) and `attention_rank` (0\|1\|2). | `TestAC30_OrderingAndGrouping50`, `TestAC30_CompactRowsFitAnyWidth`, `TestAC30_SidebarModelUnder5msAt50`, `TestAC30_JumpToAttentionAndCollapseKeys`, `TestAC30_LiveFilterPrompt`, `TestAC30_WatchJSONHasGroupAndAttention`, `TestAC30_RefreshTmuxCallsConstant`, `TestSplitCapture` |
| AC31 | Sidebar legibility at 50 agents (TUI). (a) The 8-row action menu is closed by default (`?` toggles it; full help moved to `K`), so a 40-row sidebar lists ≥30 of 50 agents (bench: 35 vs 23 before). (b) The footer hint adapts to the selection (agent / linked agent / group header / filter active) and always carries `a next`, `␣ reply`, `/ filter`, `n new` (group headers drop `␣ reply`), dropping optional hints to fit the width. (c) Needs-you rows show the prompt line from the existing batched capture (`Tracker.Tail`, no extra tmux call): on the row itself at ≥60 columns, as a `↳` second line (max 5) below. (d) `␣` on a waiting agent whose prompt is `[y/n]`/`(y/N)` or a numbered menu (Claude Code `❯ 1. Yes / 2. Yes, and don't ask again / 3. No`) shows the options in the footer; `y`/`n` (+Enter) or a digit (digit alone) sends it and jumps to the next agent that needs you; `␣`/`↵` falls back to free text, `Esc` cancels. (e) `D` toggles dense mode (no blank rows, no prompt lines), `H` hides idle agents (headers keep full counts), `Esc` clears an active filter. (f) The right-pane help wraps to the pane width (no clipping at 80 columns). | `TestUX_FooterHintsKeepWinningKeys`, `TestUX_GroupHeaderSymbolsAndWords`, `TestUX_ParsePromptOptions`, `TestUX_PromptLine`, `TestUX_Layout50At80x40`, `TestUX_HideIdleAndReplyKeys`, `TestUX_WelcomeFits80` |
| AC31 | Agent kinds: defaults for `gemini` (`-p`, `-m`, `--output-format json`, `--yolo`), `opencode` (`run`, `-m`), `copilot` (`-p`, `--allow-all-tools`), `cursor` (binary `cursor-agent`, `-p`), `kimi`, `crush` (interactive only; headless on them says why it cannot run instead of guessing flags). Detection of linked panes: `cmdKind` (process name) plus, for CLIs that run under node/bun/python (gemini, copilot, opencode…), the pane title; a shell titled `gemini notes.md` is not an agent. Gemini context: the CLI's own footer `NN% context left` (1M window); reading `~/.gemini/tmp/*/chats/*.json` inside the batched ctx script is **not** implemented. | `TestAC31_DefaultsAndHeadlessArgv`, `TestAC31_Detection`, `TestAC31_GeminiContextFromFooter` |
| AC32 | Linux + Homebrew. `install.sh` detects the OS/arch (`dist/tade-{darwin,linux}-{arm64,amd64}`), prints the apt/dnf/pacman tmux hint, runs `xattr` only on macOS. `sh build.sh dist` builds the 4 targets (`-trimpath -ldflags "-s -w"`). `packaging/homebrew/tade.rb` (depends_on tmux; on_macos/on_linux × on_arm/on_intel, urls `releases/download/v#{version}/…`); `packaging/release.sh <ver>` writes tarballs, `SHA256SUMS` and the filled formula into `dist/release/` (creates no tag, release or repo). On Linux the vault is the AES-256-GCM file backend. | `TestAC32_HomebrewFormulaTemplate`, `TestAC32_ReleaseScriptFillsFormula`, `TestAC32_InstallAndBuildScripts`, `TestAC32_LinuxVaultUsesEncryptedFile` |
| AC33 | `tade doctor` lists every agent kind (built-in + config) with its binary and whether it is on PATH. | `TestAC33_DoctorListsAllAgentCLIs` |

### AC29 addendum (scale benchmark fixes)
- Cold start to first UI text ≤ 60 ms median over 10 runs; the session is created at the real terminal size so no resize happens after attach (test: `TestStartupFirstUITextFast`, `TestStartupPathHasNoLongSleep`).
- `tade agents --json` with 50 local shell agents ≤ 150 ms median; local discovery skips stale tmux sockets with one connect() each and never imports `net` (tests: `TestAgentsJSONFastWith20Shells`, `TestLiveSocketsSkipsStale`, `TestDiscoverLocalMatchesScript`).

## AC-NEW-REMOTE — agents in any folder on any host
- `tade new <agent> --host H --dir D [--name N]` starts the agent on H in tmux socket `tade-remote` (validates D exists; clear error otherwise); prints `<host>/<session> <pane_id>`. Name defaults to `<agent>-<basename(D)>`, made unique. Such sessions are tade-owned (`owned:true` in agent JSON): send/keys/kill allowed. `tade kill <host>/<session>` works.
- `tade dirs [path] [--host H] [--all] [--json]` → `{"path","parent","dirs":[names],"truncated"?}` (≤500, dotdirs hidden unless `--all`); `tade dirs --recent [--host H] --json` → `{"host","dirs":[paths]}`.
- Remote polling captures cursor_y/x + pane_height, so an idle Claude Code screen (empty `❯` box + statusline) is not "waiting" while its permission menu is. `_tadeterm_*`, `_ui`, `_pool` sessions are never listed.
- Tests: newremote_test.go.

## AC-PROTECT — Claude sessions outside tmux: see them, protect them, resume them
Problem: a Claude Code session started in a plain terminal tab, in plain `ssh host`, or in Claude desktop's SSH mode does not run in tmux. Tade did not list it, and it dies when its window closes or its link drops.

Detection needs no hook and installs nothing in any project. Claude Code itself writes `~/.claude/sessions/<pid>.json` for every interactive process: `pid`, `sessionId`, `cwd`, `name`, `status` (busy|idle), `kind`, `entrypoint` (cli|claude-desktop|sdk-cli|…), `updatedAt` (ms). The file also has a `tmux` field (`"sess:@win.%pane"`) when the process runs inside tmux.

### Listing
- `tade loose [--host H] [--json]` lists **loose** sessions: files with `kind == "interactive"`, no `tmux` field and `entrypoint != "sdk-cli"`. `sdk-cli` files are children of `claude remote-control` and are managed by their parent.
- Hosts: this Mac, plus every host in `~/.tade/hosts`.
- Local: Go reads the directory in-process. Liveness is `kill(pid, 0)`. No subprocess.
- Remote: one `runOn` script per host (shared ssh ControlMaster). It prints each JSON file on one line, prefixed by `alive|` or `dead|` from `kill -0`.
- JSON row: `{"ref","host","pid","session_id","cwd","name","status","entrypoint","alive","updated_at","risk"}`.
  - `ref` is `<hostLabel>/<first 8 chars of sessionId>`.
  - `name` is the file's `name`, else the cwd basename.
  - `risk`:
    - `"ssh"`: remote host, alive. Dies if the ssh link drops.
    - `"window"`: local, alive. Dies if its terminal window closes.
    - `"desktop"`: entrypoint claude-desktop, alive. Owned by the Claude desktop app.
    - `"ended"`: pid dead.
- `ended` rows (stale file, pid dead) are listed only when `updatedAt` is within 24 h.
- A pid running the tade process itself (an ancestor of the current process) is still listed, but `self:true`.
- `tade watch` adds `"loose":[…]` to every snapshot. Values are refreshed at most every 15 s (own timer, not every poll) and never block the poll: remote hosts are fetched concurrently with the existing 10 s runOn limit. A failed host keeps its last good rows for 60 s, then drops them.
- Resource cost:
  - Local: one directory read every 15 s.
  - Remote: one ssh exec per host every 15 s, over the existing mux.
  - The sidebar memory budget (AC2/AC29) still holds.
- Memory relief (Tade.app): `malloc_zone_pressure_relief` also runs ~3 s after the sidebar data (agents or loose sessions) changes, at most once per 10 s, plus launch sweeps at 5/12/20/30/45/60/120/180 s. `tade watch` runs with GOGC=50 and returns freed heap to the OS (`debug.FreeOSMemory`) after each loose refresh. Target: Tade.app footprint ≤ 45 MB at 45 s with N=0.

### Protect (take over into tmux)
`tade protect <ref|pid> [--host H] [--yes]`:
1. Re-read that session file. The pid must still map to the same `sessionId`, with no `tmux` field, `kind == interactive` and entrypoint not `sdk-cli`. Otherwise refuse with a clear message. A `sessionId` must match `^[0-9a-fA-F-]{36}$`; other values are not listed (`tade loose`) and are refused.
2. Refuse when the pid is an ancestor of the current process ("cannot protect the session that runs this command").
3. Without `--yes`, print what will happen and exit 2: the original process will stop, and the conversation continues in tmux.
4. Verify identity and read the original argv (local: `ps`; remote: one `runOn` script). Nothing is stopped before this passes.
   - Transport error (cannot reach the host): abort "could not reach <host>: …; nothing changed". Never treated as "gone".
   - If the session file has `procStart` (e.g. `Sun Dec 20 09:47:39 2026`, UTC), it must equal `LC_ALL=C TZ=UTC ps -o lstart= -p <pid>` (whitespace-normalised), local and remote. Mismatch: refuse "pid <n> is a different process now; nothing changed" (pid reuse).
   - argv0 must be Claude Code: basename `claude` or `claude.exe`, or a native install (`…/claude/versions/<version>`), or its parent directory is `ccd-cli` (Claude desktop remote), or basename `node`/`bun` with `argv[1]` containing `claude`. Otherwise refuse "not a claude process".
   - Flag carry-over: only `--model V`, `--effort V`, `--remote-control [NAME]` (also `--flag=value`). Scanning stops at the first positional token or `--` (the prompt starts there). `V` must match `^[A-Za-z0-9._:\[\]-]{1,64}$` and not start with `-`; NAME is kept only when the next token matches `^[A-Za-z0-9._-]{1,64}$` and does not start with `-`, else bare `--remote-control` is carried. Permission flags (`--dangerously-skip-permissions`, `--permission-mode`, `--add-dir`) are never carried over: the resumed session starts in the default permission mode of that machine. The confirmation text says "permission flags are not carried over".
   - Everything else is dropped, `--continue`/`--resume`/`-c`/`-r` included.
5. Alive: send SIGTERM and wait up to 10 s for exit, polling every 250 ms.
   - Only an explicit "gone" (local `kill(pid,0)` = ESRCH; remote script prints `gone`) counts as exited. A transport error while waiting is not "gone": keep polling until the deadline. EPERM counts as alive (local and remote).
   - Not confirmed gone at the deadline: refuse to continue. Print "still running or unreachable; nothing started". Never SIGKILL.
   - Ended: skip this step.
6. Start the new session with `claude --resume <sessionId> <kept flags>` in the session's cwd. Every argument is shell-quoted.
   - Transcript check (before step 3 text and before anything is stopped): Claude writes `~/.claude/projects/<encoded-cwd>/<sessionId>.jsonl` only after the first message. Local: glob `$HOME/.claude/projects/*/<sessionId>.jsonl` (test override `TADE_CLAUDE_PROJECTS`); remote: the same glob in one script call via the runner. A transport error aborts with "nothing changed". Listing never globs.
   - No transcript, alive: start a fresh `claude <kept flags>` instead of `--resume` (nothing to lose). The confirmation text says "This session has no messages yet: a new empty session starts in its place".
   - No transcript, ended: refuse, "nothing to resume: session <id> has no messages".
   - Local: a normal tade-owned interactive agent (same path as `tade new claude --dir <cwd> --name <name>`, with the command replaced). Name is the sanitised session name, made unique.
   - Remote: same path as `tade new claude --host H --dir <cwd>`, in socket `tade-remote`, `owned:true`.
7. Print the new agent name (`<name>` or `<host>/<session>`). The result is a normal tade agent: listed, typed into, killed like any other.

`tade protect` on an `ended` row skips step 5. This is "resume after the link already dropped".

For `risk == desktop`, the confirmation text adds: "Claude desktop may restart this session; close it there to avoid two copies."

### UI
- **TUI sidebar.** A section **NOT IN TMUX (N)** right below Needs you. It is hidden when N = 0.
  - Rows: `⚠ name  host · reason`. Reason words: `ssh drop kills it`, `window close kills it`, `desktop app`, `ended · resume`.
  - `enter` or `T` on a row asks `protect <name>? original stops  [y/N]` in the footer. `y` runs protect and selects the new agent.
  - Footer hint on such a row: `↵ protect`.
- **Mac app.** The same section, under Needs you, with rows and a badge.
  - Badge: "SSH drop kills it", "Window close kills it", "Claude desktop", or "Ended". The ended row's button reads "Resume".
  - The button "Protect" (or "Resume") opens a confirmation alert with the step 3 text. OK runs `tade protect --yes <ref>`, flashes the result and selects the new agent when it appears.
  - The section is collapsible like other group headers.

### Tests
- `protect_test.go`:
  - Filtering: no tmux field, interactive, not sdk-cli, 24 h ended window.
  - Risk mapping.
  - `ref` format.
  - Flag carry-over (keeps `--model`/`--effort`/`--remote-control` with validation, stops at the first positional or `--`, drops permission flags, `--continue`/`--resume X`/`-p`).
  - Identity: `procStart` compare, argv0 classification, ps output parsing, mismatch refusal for a live pid, transport errors abort / never count as gone (injectable runner).
  - `sessionId` validation.
  - Remote script output parsing (`alive|{json}` / `dead|{json}`).
  - Refuses a tmux session, a pid/sessionId mismatch and an ancestor pid.
  - `--yes` required.
  - The watch snapshot has `loose`.
  - Local end-to-end with a fake `claude` script on PATH and a fake sessions dir (`TADE_CLAUDE_SESSIONS` env overrides `~/.claude/sessions` for tests): the fake process gets SIGTERM, and a tmux agent runs `claude --resume <id> --model X`. The fake process is a copy of the test binary named `claude`, so its argv0 basename is `claude`.

## AC-HISTORY — past Claude conversations: find one, resume it inside Tade
Problem: to continue yesterday's conversation you had to remember its folder and id and type `cd … && claude --resume <id>` on the right machine. Tade lists past conversations and resumes one in a single step. Nothing is installed in any project.

Source: `~/.claude/projects/<encoded-folder>/<sessionId>.jsonl` on this Mac and on every host in `~/.tade/hosts`. `TADE_CLAUDE_PROJECTS` overrides the directory (tests).

- `tade history [query] [--host H] [--json] [--limit N]`: newest first; default limit 50; `query` matches title, folder and host, case-insensitively.
- One conversation = one `<sessionId>.jsonl`. Files whose name is not `^[0-9a-fA-F-]{36}$.jsonl` and `agent-*.jsonl` sidechains are skipped.
- JSON: `{"items":[{"host","session_id","cwd","title","updated_at","size","alive","live_ref"}]}` (plus `in_tade:true` when the open copy already runs in Tade). `updated_at` is the file mtime in ms. Plain: `WHEN HOST FOLDER TITLE`, `●` marks an open conversation.
- Real transcripts start with 4–60 KB of non-message lines (`last-prompt`, `mode`, `permission-mode`, `attachment`, …), so the first prompt is searched in the first **256 KB**. A prompt line that is cut short is read tolerantly (first `"content":"…"` or `"text":"…"`, JSON-unescaped).
- `cwd` is the `cwd` field of the first transcript line that has one (the folder name encoding is not trusted).
- `title` priority: the user's rename (`{"type":"custom-title","customTitle":"…"}`, last one in the file; it can sit anywhere) > the last `type == "summary"` line > the first real user prompt (`type == "user"`, not `isMeta`, not a `tool_result`, not starting with `<command-`, `<local-command`, `Caveat:`, `<wake `, `<relay`, `<coordinator-relay`, `<system-reminder`, `<task-notification`, `<agent-message` — automated prompts are skipped so the next real prompt is the title, none → empty title; the remote grep filter has the literal `<` and `\u003c` forms), whitespace collapsed, every control character (`unicode.IsControl`) removed from title and `cwd` before truncation (no terminal-escape injection), at most 80 runes (then `…`). **This is the only conversation text Tade ever shows.** Nothing else from a transcript is printed or logged.
- Cost: local = the first 256 KB of each file plus one streaming pass over the whole file that holds only `custom-title` / `summary` lines in memory (bounded). Remote = ONE ssh exec per host per call, one POSIX sh script (sh, grep, head, tail, cut, stat only) for the newest 200 files (`--limit` above 200 raises it). The host does the extraction and prints per file only `H|mtime|size|path`, `C|"cwd":"…"`, `P|<first real user line, cut to 3000 bytes>`, `T|"customTitle":"…"` (last), `S|"summary":"…"` (last), `E` (about 1–5 KB, never the raw head), preceded by the live session files. Output capped at `limit × 6 KB + 64 KB`. Fetch count per host = `--limit` when no query is given (so `--limit 8` reads 8 files), `max(200, --limit)` when a query is given (search needs depth). Only for a query, when a host's fetch count was reached (or its output cap hit) and fewer than `--limit` matches were found, stderr gets `tade: <host>: (searched newest N; use --limit for more)`; a plain listing never prints it. An unreachable host is reported on stderr and does not hide the other hosts.
- `alive`: a live `~/.claude/sessions/<pid>.json` (pid alive) has this `sessionId`. `in_tade`/`live_ref` come from process ancestry, not from the session file's `tmux` field (that may be the user's own tmux or another server; pane ids collide across servers): the claude pid or one of its ≤3 ancestors equals the `pane_pid` of a Tade agent → `in_tade:true`, `live_ref` = the Tade agent name; otherwise `live_ref` is the loose ref (`<host>/<8 chars>`). Local: `ps -axo pid=,ppid=` once plus the agent panes of `$TADE_SOCKET`, only when some listed conversation is alive. Remote: the same two lists are printed inside the one ssh script (`PS|pid|ppid`, `PN|pane_pid|session` from the `tade-remote` tmux socket), so remote Tade sessions are recognised too. `resume` messages (`already in Tade: <name>`, exit 3) use the same result.

`tade history resume <session_id> [--host H] [--cwd DIR] [--force]` (full id or a unique prefix of 8+ characters). A prefix is resolved by listing file names first (`*/<prefix>*.jsonl`); heads are read only for the matches, never for 1000 files.
1. Open somewhere (`alive`): nothing is started. Exit **3**. Message: `this conversation is open in <live_ref>; use `tade protect <live_ref>` to move it into Tade`, or `already in Tade: <name>`.
2. Two-writer guard: the transcript was written to less than 60 s ago and `--force` is absent → nothing is started, exit **3**, `conversation <id8> was written <N>s ago — it may still be open somewhere; use --force to resume anyway`. (Not implemented: refusing when an existing Tade agent was started with this id but has no session file yet. A Tade agent keeps no record of its resume target; once `claude` has written its session file the `alive` check in 1 covers it.)
3. `--cwd DIR` replaces the folder recorded in the transcript (absolute or `~…`).
4. Otherwise the folder must exist on that host (and `claude` be installed) or it exits 1 "nothing started".
5. Starts `claude --resume <id>` exactly like protect does for an ended session (`startResumed`): this Mac → a normal Tade agent named after the folder; remote host → an owned Tade session on that host. No `--yes` is needed because nothing is stopped. The last stdout line is the new agent name.

## AC-FOCUS — jump to the window a session lives in
`tade focus <ref|agent> [--host H]`:
- A Tade agent: selects it, same as `tade show --focus`.
- A loose session on this Mac (macOS): reads its terminal (`ps -o tty= -p <pid>`, must match `^ttys?[0-9]+$`), then one `osascript` that, only if Terminal is already running, selects the tab whose `tty` is `/dev/<tty>`, raises its window and activates; else the same for iTerm2 (`com.googlecode.iterm2`) if running. Tade never launches an app.
- A loose session on a host: finds the local `ssh` client processes (`ps -axo pid=,tty=,etime=,command=`) that have a terminal and the host's ssh destination in their arguments; one candidate → that one. Several → never guessed by age: the host reports the claude process's `$SSH_CLIENT` source port (`ps eww -p <pid>`), and the candidate whose `lsof -nP -a -p <pid> -iTCP` shows that local port is chosen. No match, several matches or a failed lookup → error `several ssh windows to <host>; can't tell which one`. Then as above.
- macOS Automation permission refused (`osascript` stderr contains `-1743` or `not allowed`): `Tade needs permission to control <Terminal|iTerm>: System Settings › Privacy & Security › Automation` (not "not found").
- Errors, exit 1: `can't find the terminal window for <ref>`; `this one lives in the Claude desktop app`; `that conversation has ended; …`; `not supported on this OS` (not macOS).

Tests: `history_test.go` (incl. `TestHistoryTadeAncestry`, `TestHistoryNoiseTitles`, `TestHistoryFetchCount`, `TestRemoteHistoryCapFlag`), `focus_test.go` (fixtures for summary/prompt titles, skipped ids and sidechains, alive mapping, resume exit 3 and a real resume with a fake `claude`, remote script parsing and a real run of that script, a canary proving no other transcript text is printed; AppleScript text with validated tty and no injection, ssh candidates + `$SSH_CLIENT`/lsof disambiguation and the ambiguity error, Automation-denied classification, control-character stripping, remote cap size + note, two-writer guard and `--force`/`--cwd`, error paths, all through injectable runners — osascript never runs in tests).

## AC-STATE — "working" means the agent is working, not that its screen moved
Problem (measured 2026-12-22 over 100 s, Claude Code 2.1.347): idle Claude sessions flipped to "working" because any change in the captured text counted as work for 3 s. The changes were the statusline redrawing (one session: every 15 s; Weekly 6% ↔ 7%), and a finished subagent's age (`36h 6m` → `36h 7m`). Typing, a resize when a viewer attaches, and a failed ssh capture (text → empty → text) trip the same rule. `esc to interrupt` no longer appears in this version (the footer says `esc to stop`).

**Claude screen.** A capture is a Claude screen when it has an input box: a bottom rule (the last line starting with 10+ `─`), a top rule above it (at most 30 lines higher, also starting with 10+ `─`, may end in a session name), and the first line after the top rule starts with `❯`. Everything above the top rule is the *transcript*, everything below the bottom rule is the *footer*. The box and the footer never count as activity. Detection is by layout, not by agent kind.

**On a Claude screen the state is Working when** (Waiting is still decided first, unchanged):
1. a live spinner line is directly above the box: walking up from the top rule over at most 15 non-blank lines, a line that starts in column 0 with one of `· ✢ ✳ ✶ ✻ ✽ *`, a space, and contains `…`. The walk stops, not working, at a line starting in column 0 with `⏺` or `❯`, or with a spinner glyph but no `…` (`✻ Worked for 26s · done 10:21 pm`); or
2. the footer contains `esc to interrupt` or `esc to stop`; or
3. (tracker only, safety net if Claude renames its spinner) the transcript text changed in two polls no more than 5 s apart, the latest less than 3 s ago. One isolated change (a toast such as `✔ Update installed`) is not work. Notices are not transcript: the last non-blank line above the top rule is left out of the comparison when it is right-aligned (30+ leading spaces), because a notice can appear and vanish within 5 s (otherwise an idle session reads as working for 3 s).

**Any other screen** keeps the old rule (one change = working for 3 s, plus the agent's `working` patterns on the last 4 lines).

**For every screen:**
4. A change of pane width or height is a redraw, not work: the new text becomes the baseline, and changes in the next 3 s are not counted. (Pane width joins the batched capture marker as a fifth field; no extra tmux call. Missing width or height = unknown, never a resize.)
5. A failed capture (empty text and no valid cursor) keeps the previous state (Idle if there is none) and leaves the baseline untouched.

Cost: no new process, ssh call or file read per poll. The reply-suppression rule (working right after a reply through Tade) is unchanged.

Tests (`state_test.go`): idle screen with statusline / Weekly % / subagent-age changes stays idle over many polls; typing in the box (one and several lines) stays idle; spinner = working even with a frozen screen, a todo list or tip below it, and subagent rows in the footer; finished summary = idle; a spinner line quoted higher up in the transcript = idle; one toast = idle, a right-aligned notice that appears and vanishes within 5 s = idle, two transcript changes in 5 s = working and back to idle 3 s after the last; resize + late redraw = idle, resize while the spinner shows = working; failed capture keeps idle and working, and recovery does not flip; a non-Claude screen still turns working on one change; permission menu still waiting; the marker parses with and without the width.

## AC-NOFLOW — Flow leaves the Mac app

The Mac app has no Flow row in the sidebar, no Flow menu item, no ⇧⌘F shortcut, no Flow palette entry and no Flow sheet. The `tade flow` command and the terminal sidebar's `f` key are unchanged, and agents started by them (mode `flow`) keep their small icon in the Mac sidebar.

Tests (`noflow_test.go`): no `showFlow` or `FlowSheet` in `mac/Sources/Tade/*.swift`; `main.go` still dispatches `flow`.

## AC-RC — sessions started from Claude (projects, phone, web) are visible

Problem: a `claude remote-control` server in tmux session `site-team-hq` ran 4 conversations started from Claude projects. Tade showed one agent, Idle, although one of the four was busy. Each child writes `~/.claude/sessions/<pid>.json`, but `buildLoose` skips it twice: `entrypoint` is `sdk-cli`, and the child inherits the parent's `tmux` field.

**Which sessions.** A *remote session* is a session file with `kind == "interactive"`, `entrypoint == "sdk-cli"`, a live pid, a `sessionId` that passes `sessIDRe`, and a `bridgeSessionId` matching `^session_[A-Za-z0-9]{8,64}$`. Dead ones are never listed (they end normally all the time). They never appear under "Not protected", `tade loose` output does not change, and `tade protect` still refuses them.

**Row** (JSON): `ref` (`<hostLabel>/<8 chars>`), `host`, `pid`, `session_id`, `bridge_id`, `url` (`https://claude.ai/code/<bridge_id>`), `cwd`, `name`, `status` (busy|idle|shell, as Claude writes it), `updated_at`, `parent` (tmux session name of the server, may be empty). Order: busy first, then newest `updated_at`, then `ref`.

**Name**, first that is known:
1. The title on the server's screen. `claude remote-control` prints each session as an OSC 8 hyperlink: `ESC ]8;;https://claude.ai/code/<bridge_id>?from=cli ESC \ <title> ESC ]8;; ESC \`. Captured with `tmux capture-pane -p -e -J` and joined on `bridge_id`, never on row order. The terminator may also be BEL. SGR and control characters are stripped.
2. This Mac only (the server may run in a plain terminal, where no screen can be read): the person's first message in the transcript, one line, truncated like a history title. A project thread's first message is wrapped: take the text of `<message … from="human" …>` or `<cited … author="user" …>`, unescape entities, skip empty ones. At most the first 1 MiB is read, once per session.
3. `name` from the session file, else the cwd basename.
A title once read from the screen is kept for as long as the session is listed, so one failed capture does not make names flicker.

**Which pane.** The `tmux` field is `<session>:@<win>.%<pane>` and does not say which server. Every live tmux socket of the user is tried; a pane counts only when both its pane id and its session name match. Each distinct pane is captured once per refresh.

**Cost.** Everything rides on the existing 15 s loose refresh: no new timer and no second ssh call per host. The same script prints the session files and then the captured link lines. With no remote sessions, no tmux process is started. Only lines containing `]8;;https://claude.ai/code/session_` leave the host, never other screen text.

**Parent state.** When a pane is Idle and one of its remote sessions is busy, the pane shows Working. Match: same host, session name and pane id. Waiting, Errored and Done are never overridden. Applies to `tade watch` and the terminal sidebar, not to one-shot `tade agents`, which would need an extra ssh call.

**Surfaces.**
- `tade rc [--host H] [--json]`: the list; plain text says `(no sessions started from Claude)` when empty.
- `tade watch`: a new top-level key `"remote":[…]`. `loose` is unchanged, so an older Mac app ignores the new rows instead of offering Protect.
- Terminal sidebar: a collapsible group `FROM CLAUDE (N)` after the not-protected group: state glyph, name, `host · folder`. Enter opens the conversation in the browser; `T` (protect) does nothing on it.
- Mac app: a collapsible section "From Claude (N)", open by default, after "Not protected" and "In Claude desktop". Row: the same state indicator agents use, name, `host · folder · Working|Idle|Background task`. A click opens `url`; the tooltip and accessibility label say "Open in Claude". No Protect button. Search matches name, host and folder.
- A URL is only ever built from a validated `bridge_id`; the opener is called without a shell.

Tests (`rc_test.go`): four sample session files give four rows with the right statuses and `loose` stays empty; dead pid, `cli` entrypoint, missing or malformed `bridgeSessionId` are not listed; titles join by id with shuffled lines, CJK, spaces, BEL terminator, SGR inside; wrong session name with the same pane id is ignored; title kept after a failed capture and dropped with its session; transcript fallback for a plain prompt, a wake with a human message, and a relay with a cited user message; parent Idle→Working, Waiting untouched, other host or pane untouched; the remote script run for real against a temp sessions dir and a throwaway tmux server prints the title and no other screen text; `watch` JSON has `remote`; sidebar shows the group, Enter calls the injected opener with the right URL, `T` does nothing; Swift sources decode `remote` and have no Protect in the new row.

## AC-RCCHAT — listing sessions hosted by the Claude desktop app

### Listing (extends AC-RC)
- `entrypoint` may be `sdk-cli` or `claude-desktop`. Project sessions may be hosted by the Claude desktop app: no tmux field, a valid `bridgeSessionId`. All other conditions stay. `tade loose` output is unchanged, and `tade protect` treats desktop sessions as before (it only refuses `sdk-cli`); both UIs leave a desktop row out of their loose sections when a remote row has the same `ref`.
- `nameSource == "derived"` marks a made-up name (`workspace-a0`). Name order: screen title, the file's `name` when present and not derived, transcript (this Mac), derived name, folder.
- `status` may be `waiting` (the file then has `waitingFor`, e.g. `permission prompt`). Row JSON gains `waiting_for`. Order: waiting, busy, then the rest. Both UIs show it as waiting for you, in words too; the Mac app posts one "<name> needs you" notification when a listed session turns waiting, never for sessions already waiting at launch. A waiting session does not change its parent pane's state.

Memory fix: AC-RC's package-level regular expressions were compiled at start and pushed the empty terminal sidebar from 6.8–6.9 MB to 7.0–7.1 MB, over the AC29 limit of 7 MB (since raised to 8 MB, see AC29). They are compiled on first use, so a sidebar without remote sessions never pays for them. The limit is not raised. The same applies to every package-level regular expression (and the screen-state pattern list): package init compiles none (`TestNoPackageLevelMustCompile`; init of `main` went from 297 KB to 12 KB).

## AC-RCTERM — "From Claude" sessions are a terminal, like every other agent

Requirement: it is just a terminal.

Measured on throwaway sessions (2026-12-23, Claude Code 2.1.355/2.1.356):
- Resuming a conversation that is still running elsewhere is not refused. It makes two copies that write to one file and do not see each other. The original must be gone first.
- After stopping the original, `claude --resume <sessionId> --remote-control` continues the same conversation: same session id, same file, typing counts as the person, permission prompts appear in the terminal.
- It gets a NEW cloud id. Messages sent to the old id still answer "ok" and never arrive. A Claude project that started the session therefore very likely loses it. So this must never happen on a plain click.

### Watching: `tade follow <ref|session-id> [--host H]`
- Prints the conversation as terminal text and keeps following it. Strictly read-only: it opens the transcript for reading, sends nothing, signals nothing, and ignores typed keys except `q`, Ctrl-C and Ctrl-D, which end it.
- Source: `<projects>/*/<sessionId>.jsonl`. Starts from the last 1 MiB, dropping a cut first line (Claude writes single bookkeeping lines of 190 KB and more, which hid even a short conversation with 256 KiB). Local: read in-process, polled every 500 ms, no subprocess. Remote: one ssh child whose script sends the new bytes once a second (not `tail -f`, which repeats a rewritten file); it must end on the host when the viewer ends, also when the viewer is killed (it watches its stdin for EOF). A session id together with `--host` works after the session has left the list, so Reconnect still shows an ended conversation. Session id must pass `sessIDRe` and is never put in a shell unquoted.
- One line may be large (pictures): a line over 4 MiB is skipped, memory stays bounded.
- What is shown: the person's messages (`❯ `), unwrapped from project messages as AC-RC does; messages from another Claude session (`↪ from Claude: `); assistant text (`⏺ `); a tool call as one line `⏺ Name(short argument)`; a tool error as one line `  ⎿ …`. Text a session sends to the person through a tool (`…post_message` `text`, `…request_decision` `question` and option labels, `…wrap_up` text) is shown in full as assistant text. Hidden: thinking, successful tool output, side chains (subagents), system reminders and other meta lines. A malformed or unknown line is skipped, never fatal.
- Text wraps to the terminal width by display cells (CJK is two), and follows a resize for new text. Control characters and escape sequences in the transcript are stripped: a transcript can never drive the terminal.
- Not found: a plain message and exit 1. The file being replaced or shortened: start again from its end.

### Taking over: `tade takeover <ref> [--host H] [--yes]`
- Only for rows of `tade rc`. Reuses the `tade protect` steps and all of their safety: fresh read of the session file, same session id, not an ancestor, start time and command checked, folder and `claude` checked before anything stops, SIGTERM only, wait for an explicit "gone", never SIGKILL. The transcript must exist, else refuse. `tade protect` itself still refuses `sdk-cli`.
- Without `--yes`: says what will happen and exits 2. For a `claude-desktop` session it adds that the Claude desktop app may start its own copy again when it gets a new message. The text contains: the background copy stops; messages from the Claude project will very likely no longer arrive, although they look sent; permission flags are not carried over, and the session starts in the permission mode that is the default on that machine, which may ask less or more than before (measured: a `default` session came back in auto mode). When `status` is `busy` or `shell` it adds that the work it is doing now, background jobs included, is interrupted.
- After the original is gone, wait 2 s, then read the host's session files again. If a live process holds the same session id (Claude started it again), start nothing, say so, exit 1: never two copies.
- Starts `claude --resume <sessionId> <kept flags> --remote-control` (the flag once only) as a normal Tade agent, named after the row's name, so the phone can still reach it under its new entry. Prints the agent name.

### State words
- `busy` in the session file can stay for hours after the turn has ended (seen: 80 minutes, 11 finished turns, an unanswered question). So for listed rows whose file says `busy`, `idle` or `shell`, the end of the transcript decides (last 1 MiB, main chain only, in line order, not by timestamp):
  - *Open question*: the last tool call named `…wrap_up` has a non-empty `ask`, and no message from the person follows it (`type:user` with `origin.kind == "human"`, or an `attachment` `queued_command` with that origin). A later `wrap_up` without `ask` closes it. Task notifications, messages from other sessions and compaction summaries are not answers.
  - *Turn ended*: the last assistant line has `stop_reason: end_turn` and no prompt or assistant line follows it.
  - Turn ended with an open question: `status` is `waiting`, `waiting_for` is `your answer`. Turn ended, no open question, file says `busy`: `shell` ("Background task"). Anything else, and `waiting` from the file: unchanged.
  - Same 15 s refresh and the same single ssh call per host. The host sends back only one-letter markers per line, never conversation text. No transcript or unreadable: the file's word stands.
- The totals at the top and the state filter chips count "From Claude" rows too, and a filter applies to them.

### Mac app
- A click on the row shows the same terminal view agents use, running `tade follow`. Header: state, name, host, folder, state word, a "Read-only" chip, "Take over", "Open in browser".
- "Take over" opens a confirmation with the consequences in plain words: "The copy running in the background stops, and this conversation continues here as a terminal you can type in. The Claude project that started it will very likely stop reaching it: messages sent there look delivered but do not arrive." It also says that the session starts in the default permission mode of that machine. When it is working, one more sentence says the current work is interrupted. Buttons "Take over" and "Cancel"; Cancel is the default (Return). While it runs the button is disabled. On success the new agent is selected; on failure the message is shown and nothing else changes.
- A session that leaves the list while shown keeps its text, with state word "Ended", and "Take over" is disabled.
- If the viewer ends by itself, the same "Reconnect" view agents have.
- Terminal sidebar: Enter still opens the browser. The word tmux appears nowhere in this UI.

### Tests (`rcterm_test.go`)
Rendering of each line kind from reduced fixtures, CJK wrap, escape stripping, oversized, cut and malformed lines, post_message / request_decision / wrap_up text; following an appended local file; shortened file; the remote script run for real by `sh` against a temp folder, ending when its stdin closes; bad ids refused. Takeover with the fake `claude` of `protect_test.go`: exit 2 and nothing stopped without `--yes`; required words in the text; busy sentence; SIGTERM then `--resume <id> … --remote-control` once; a respawned holder of the same id means nothing is started; `sdk-cli` accepted here and still refused by protect; a loose non-remote session refused. State: open question, answered by a person, answered only by a task notification, closed by a later recap, busy with the turn ended, mid-turn, queued human message, side chain ignored, cut first line; the remote script and the local reader give the same result for each. Swift source checks replace `TestRCChatSwiftSources`: no `WebKit` import anywhere, `follow` and `takeover` used, confirmation text present, no "tmux" in it. Manual on a Mac with throwaway sessions only: compile, watch, take over, type.

## AC-PHONE — start sessions so that they also work on the phone

- The New agent sheet has a switch "Also on my phone and claude.ai" for Claude agents, off at first, remembered. `tade new claude --phone` does the same: it adds `--remote-control <name>`. Such an agent is a normal terminal in Tade and can be used from the phone at the same time. Refused with a clear message for other kinds.

## AC-OSS — before the first public release

Source: a review of the whole code with a knowledge graph (graphify: 2,128 nodes, 6,953 edges), `deadcode`, `staticcheck` and a manual read of every place that starts a process, removes a file or handles a secret.

### No lost work
- **OSS-1.** `tade kill` and `x` never remove a worktree that holds uncommitted or untracked files. `git worktree remove` runs without `--force`. When git refuses, the folder stays and the user is told where: stderr for `kill`, the flash line in the sidebar. A clean worktree is still removed.
- **OSS-2.** `tade pick` refuses when a merge is already in progress in the project (`MERGE_HEAD` exists) and leaves that merge alone. It runs `merge --abort` only for a merge it started itself. Worktrees are removed without `--force`; one with uncommitted work stays and its path is printed. When the snapshot commit of a run fails (for example a commit hook), the run says so and its worktree is kept.

### Messages reach the right agent and the right question
- **OSS-3.** Every paste uses its own tmux buffer name, so two sends at the same moment can not swap their texts.
- **OSS-4.** A question carries its message id. The hint in the question becomes `(reply with: tade send <from> --re <id> "<answer>")`; `Msg` gets an optional `re`. `waitReply` takes a message whose `re` is that id. A reply without `re` is still accepted (agents forget it), a reply whose `re` names another question never is.
- **OSS-5.** `tade send <name>` to a name that is not a live agent still stores the message, and says on stderr that no agent of that name is running and that the message waits in its inbox. Exit code stays 0. `you` gives no warning.
- **OSS-6.** Text that starts with a dash is text: an argument is a flag only when it matches `^--?[A-Za-z][A-Za-z0-9-]*(=.*)?$` (with (?s) so a value may hold newlines). `tade send a "- first item"` and `tade -p "- fix this"` arrive unchanged.
- **OSS-7.** Text is cut on character boundaries, never inside a UTF-8 character (`firstLine`, `screenDelta`, `cleanCommitMsg`, the diff cut in `cmdCommit`).

### Honest about permissions
- **OSS-8.** `tade flow` (dev and ops steps), `tade fanout` and roles with `yolo` skip the CLI's permission questions. Before such a job starts, one line on stderr says so: `tade: <agents> run without permission questions (flow/fanout/role "ops"); see README › Permissions`. Stdout does not change. No line when nothing skips permissions.

### Secrets
- **OSS-9.** `tade vault set` accepts names matching `^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$` and variable names matching `^[A-Za-z_][A-Za-z0-9_]*$`, checked before anything is stored (the name becomes part of a `security -i` command line). After a Keychain write the value is read back and compared; a mismatch is an error.
- **OSS-10.** `TADE_VAULT_STRICT=1` also removes the known key variables of the newer agents (`CURSOR_API_KEY`, `MOONSHOT_API_KEY`, `KIMI_API_KEY`, `OPENROUTER_API_KEY`, `COPILOT_GITHUB_TOKEN`, `GOOGLE_GENERATIVE_AI_API_KEY`).
- **OSS-11.** The scripts of `tade ctx` (local and over ssh) keep their temporary files in one directory made with `mktemp -d` (mode 0700), removed when the script ends, also on a signal. No predictable name under `/tmp` is written. When `mktemp` fails the script stops without writing.
- **OSS-12.** In a Telegram group, being in an allowed chat is not enough: the sender's own id must be in `bridge.telegram.allow` too. Private chats work as before.

### Repository
- **OSS-13.** No personal data in tracked files: no real user, host, session or folder names, no home paths of a real person. A test checks every tracked file for the forms it can recognise: e-mail addresses, home paths, cloud session ids, private keys and API keys. Names are left to review.
- **OSS-14.** `install.sh` works from a checkout with `dist/` (as today), without `dist/` but with Go (builds), and without both (downloads the release for this OS and CPU and checks it against `SHA256SUMS`; a mismatch installs nothing). A tag `v*` builds and publishes the release files. CI runs vet and tests on Linux and compiles the Mac app on macOS (when, and from which script: AC-CI).
- **OSS-15.** License Apache-2.0, `SECURITY.md` with an honest threat model, `CONTRIBUTING.md`, `CHANGELOG.md`, issue and pull request templates.
- Code that nothing uses is removed: `reNonAlnum`, `parseTranscript`, `stateColor`, `Sidebar.visible`, test helpers `nlines` and `runSh`.
- **OSS-16.** Text that ends in `;` (also `\;`) arrives unchanged: typed, pasted, or as an argument of a new agent, local and over ssh. (tmux reads a trailing `;` of an argument as a command separator.)
- **OSS-17.** A local script that runs past its limit gets SIGTERM, sent to its process group, so that its cleanup runs; SIGKILL follows 500 ms later. The call returns within the limit plus that.
- **OSS-18.** The `tade ctx` script also works under zsh.
- **OSS-19.** Release tarballs hold `LICENSE` and `NOTICE`.
- **OSS-20.** Scripts sent over ssh also work when the remote login shell is zsh: folders where a glob matches nothing do not abort them (`pathFix` runs `emulate sh` under zsh).
- **OSS-21.** Every `tade web` response carries `X-Content-Type-Options: nosniff` and `X-Frame-Options: DENY`. The page also carries a Content-Security-Policy that allows only its own inline script and style element (by SHA-256), inline style attributes, and fetches to the same origin.

## AC-ONEROW — every conversation is a terminal, with one entry in Tade and one on the phone

Requirement (2026-12-24, after trying Claude's web page inside the app): these are sessions like the others, talked to in a terminal, not in a web page; and one conversation must not turn into two entries.

Measured on throwaway sessions (Claude Code 2.1.356 to 2.1.358):

| Started in | Move to a terminal | Cloud id |
|---|---|---|
| a terminal, `claude --remote-control <name>` | is one | stays after `/exit`, after closing the window, and when a second terminal takes Remote Control over |
| the Claude app or the web (child of `claude remote-control`) | stop, then `--resume` | always new: with the flag, with `/remote-control` after resuming, with the child still running, with the server stopped |

- `/exit` archives the entry of a terminal session, resuming opens it again. For the entry of a child there is no command that archives it; only the person can, in the Claude app.
- A message sent to the old entry makes the server start the old copy again. Two copies then write one conversation and do not see each other.
- Joining a running session from a terminal is not possible (`claude --cloud <id>` answered "not enabled for your account" on the tested account; Claude's docs describe a session id there only for sending one message, with `-p`).

So conversations start in Tade, and older ones can be moved once, by a button.

### New conversations
- New agent sheet: "Also on my phone and claude.ai" is on for Claude agents, under a new key, so that the old remembered "off" does not count. AC-PHONESET says how to change that.
- Such an agent stays one entry: when Tade starts it again (`tade restore`, protect, continuing a past conversation that Tade itself started with `--phone`), it adds `--remote-control <name>` again. An agent started without it never gets it by itself. `tade restore` resumes a recorded conversation by its session id, not with `--continue`, which could pick another one in the same folder.
- **One entry in Tade as well.** Continuing a past conversation whose finished agent is still listed takes that agent's place and keeps its name: the finished pane goes, no second row appears. Only a pane whose agent has ended is replaced, never a running one. `tade new claude` on the command line is unchanged (`--phone`).

### "From Claude" rows
- No web page: `Trim.swift`, `WebKey.swift`, the reply area, the split and `mac/test` are removed. No `import WebKit` anywhere.
- A click shows the live terminal (`tade follow`) in the whole pane. Reading and typing change nothing. A typed key shows the line "This one is read-only. Move it to Tade to type." for a few seconds.
- Header: state, name, host, folder, state word, the button "Move to Tade", and a "…" menu with "Open in browser".
- **Move to Tade** always asks. The text says: the conversation continues here with its whole history; on the phone it gets a new entry, and the old one has to be archived by hand in the Claude app; the old one must not be used any more, because that starts a second copy; when it is working, the current work is interrupted. Buttons "Move" and "Cancel"; Cancel is the default.
- After a move the new agent is selected and gets the keyboard. A line under its header says "Last step: archive the old entry "<name>" in the Claude app." with "Show it" (opens the old entry in the browser) and "Done". It stays until "Done", also after a restart of Tade.
- **Started by a Claude project**: no move. The button is disabled, and its help and the read-only line say "A Claude project runs this one. Moving it would cut the project off." The same while it is not known whether a project started it.
- `tade takeover` refuses a project's session too, unless `--project` is given.
- Ended: the text stays, no button.

### Engine
- `tade rc --json` rows get `project: true` or `false`; absent when it could not be read. True when a person's or meta line of the transcript starts with a project message (`<wake`, `<coordinator-relay`). Because a long conversation can hold those only at its start, the first 256 KiB are read as well as the end. The local reader (Go) and the remote one (awk) agree; a host still sends letters only.
- `tade takeover` returns when the new session can take input: its session file exists with the same session id, a live process and a `status` other than `busy`; at most 20 s, then it returns and says so.
- **Second copy.** A listed row whose session id is also held by a running Tade agent gets `copy_of: <agent>` and the state words "Second copy". Opening it shows "The old entry was used again, so Claude started a second copy. Continue in <agent>." with a button that selects the agent. No move from there, `tade takeover` refuses, nothing is stopped by itself.

### Tests
- `onerow_test.go`: `project` true, false, only at the start, unreadable, for both readers; refusals of `tade takeover` (project, second copy); the readiness wait with the fake `claude`; `copy_of`; `--remote-control` kept by restore and not added to others. Swift source checks: no WebKit, typing never calls takeover, Cancel is the default, the texts above, the new default. Checks of removed parts are removed.
- Manual on a Mac with throwaway sessions: compile, move, count of entries before and after, restart of a phone agent keeps its cloud id, a session hosted by the Claude desktop app.

## AC-PHONESET — turn off "on my phone" for new agents, and say in the README how it works

Requirement (2026-12-24): new Claude agents are on the phone and claude.ai by default. Somebody who does not want that must be able to turn it off once, in a place where one looks for it.

- The Mac app has a Settings window (⌘,) with one switch: "New Claude agents are also on my phone and claude.ai", on at first (the existing key `newAgentPhoneOn`, so an earlier choice stays). A line below says: "Agents that already run do not change. You can still choose per agent in the New agent sheet."
- The New agent sheet starts with that setting each time it opens. A change in the sheet counts for that one agent and does not change the setting.
- The command line does not change: `tade new claude` is off, `--phone` turns it on. No new key in `~/.tade/config.json`.
- The start page ("Select an agent") counted only agents, while the sidebar showed a waiting "From Claude" conversation. When such conversations wait, it adds " · N waiting under From Claude". ⌘J still goes through agents only.
- README: starting a conversation in Tade and continuing it on the phone comes before moving one; the first section on it is near the top. "Known limits" explains why a moved conversation gets a new entry, that nothing can archive the old one for the person, and that Claude's docs give no way to join a running session from a terminal. It does not claim that this is closed for every account.

Tests: `phone_test.go` checks the Swift source (the switch, its key and default, the sheet's own copy that never writes the setting, the count of waiting conversations) and the README parts. The Mac app is compiled by CI.

## AC-DISK — tade does not keep rewriting its usage record

Problem (2026-12-24): macOS reported about 2 GB written to disk in about 5 hours by a running tade. `~/.tade/ctxcache.json` holds the token sums of a week of conversations and was rewritten whole after every read of every host (each 15 s, each few seconds while catching up), and again each time a shown cost changed (`flushRem` ran after every pane and undid the 5 s limit of `rememberCost`).

- Two files. `ctxcache.json` keeps the big part (`files`, `sessions`, `agy`). `ctxpanes.json` keeps the small part that other tade commands need fresh (`panes`, `official`). An old `ctxcache.json` with all parts is read as before; when `ctxpanes.json` is missing its parts are taken from there.
- **Big part:** written only when a sum, an offset or the set of files changed since the last write, not when only a "last seen" time moved. A process writes it at most once in 5 minutes. A command that ends (`tade ctx`, `tade agents`) writes what is still unsaved once, at its end; `tade agents` reads no costs, so it never writes it. "Last seen" times are still stored at least once a day, so that `prune` does not drop a conversation in use.
- **Small part:** written at most once in 10 s per process, and only when something in it changed besides the time of reading, or when the stored time of reading is older than half of `agentsFresh`. A command that ends writes what is unsaved.
- A process that is killed loses at most 5 minutes of the big part. Offsets and sums are always written together, so the next read continues from the older offset and no token is counted twice or lost.
- Both files are written to a temporary file and renamed, mode 0600.
- No other file is written by a tade that only watches: `tade watch` with nothing changing writes nothing but the small file's time.

Tests: `disk_test.go` counts bytes and writes with made-up transcripts: many reads with no change; a cost that changes on every poll; growth in a transcript (sums right after a simulated kill and reload); the old one-file format; a one-shot `tade ctx` saves at its end; `tade agents` never writes the big file.

## AC-CI — the written rules are checks (2026-12-25)

Why: rules that only stand in AGENTS.md are followed by whoever reads them. A test once turned a requirement that was not met into a skip, and the suite was green.

`sh ci.sh` is the one entry point, the same locally and in CI (`rules`, `fast`, `test [tags]`, `test-full`, `mac`, `all`). The rules are in `ci/` and are not part of the tade binary. They compare the working tree with the merge base of `origin/main` (or a given ref). Each failure names a file and line and what to do instead.

| # | Criterion | Test |
|---|---|---|
| AC-CI1 | A change to product code (non-test `*.go`, `web/`, `mac/Sources`) fails without a new line in SPEC.md and in a test file. A commit with the trailer `No-Behavior-Change: <reason>` excuses the files only it touches, and is printed. | `TestCIProductNeedsSpecAndTest`, `TestCINoBehaviorChangeTrailer` |
| AC-CI2 | Every test, subtest and test file named in SPEC.md exists, and a new row of a criteria table names a test. | `TestCISpecNamesExist`, `TestCINewCriterionNamesATest` |
| AC-CI3 | A new test skip, `continue-on-error`, or `\|\| true` after a test command fails unless the line says `skip-ok: <reason>`. | `TestCIAddedSkipFails` |
| AC-CI4 | go.mod requires nothing, and go.mod, ci.sh, build.sh, install.sh and the workflows name one Go version. | `TestCIOneToolchainNoModules` |
| AC-CI5 | The job `gate` fails unless every job that had to run passed. On a draft pull request the tests do not run and `gate` fails, so a draft can not pass it. It waits for every job, always runs, and no script in a workflow has GitHub text substituted into it. | `TestCIGate`, `TestCIWorkflowShape` |
| AC-CI6 | CI builds the Mac app when something other than a document under `mac/`, or `.github/workflows/ci.yml`, or `ci.sh` differs from the base, and not otherwise. | `TestCIMacChanged`, `TestCIBaseRef` |
| AC-CI7 | The tests run in several processes at once, each with its own `TMPDIR` and `TMUX_TMPDIR`; afterwards only the tmux servers in those folders are ended. Every test the binary lists is run: one that reports neither pass, fail nor skip, or a process that ends with an error, fails the run. Nothing is retried. The output of a failing process is printed in full, and every skip with its reason. | `TestCIPackKeepsEveryTest`, `TestCIJudge`, `TestCIRunnerRedCases` |
| AC-CI8 | A test marked `//ci:serial <reason>` runs alone, after the others. | `TestCITestSelection` |
| AC-CI9 | `test tadenet`, what a pull request runs for that variant, is the tests that exist only with the tag; the files that differ by tag are the three it was decided on. `test-full` runs both variants completely, and CI does that on main and for releases. | `TestCITadenetSubsetIsEnough`, `TestCITestSelection` |
| AC-CI10 | When only documents differ from the base (`*.md`, `LICENSE`, `docs/` without scripts), only the tests that read documents run; when besides those only `mac/` differs, also the tests that read `mac/`. Anything else, or no difference at all, runs everything. `gate` fails when this is not known. | `TestCIScope`, `TestCITestSelection`, `TestCIGate` |

Making `gate` a required check on `main` is a repository setting, not a file in the repository.
