# Mac app UI spec

## Mac app UI round (AC38)

Goal: the Mac app stays a thin SwiftUI client of the `tade` CLI (no WebKit, no helper processes, no extra timers; the app was ~47 MB and must stay close to that) while becoming pleasant to live in with 20–50 agents across several hosts, and clearly lighter than an Electron IDE.

### Design system ("developer tool, dark, native macOS, dense dashboard")

- Palette (unchanged, "Developer Tool / IDE: code dark + run green"): canvas `#0F172A`, panel `#1E293B`, line `#334155`, run/CTA `#22C55E`, working `#38BDF8`, waiting `#F59E0B`, error `#F87171`, text `#F8FAFC`, muted `#94A3B8` (≈7:1 on canvas). Dark only (AC40.6): the whole app is forced dark; sidebar/toolbars use system materials.
- Type: Fira Code / Fira Sans were suggested; a native app must not bundle fonts (memory, launch time), so the equivalents are SF Pro (UI) and SF Mono (`monospacedSystemFont`) for the terminal, wall tiles and all numbers (`monospacedDigit`).
- Style: flat, dense, bordered panels (no glass/blur on the hot path); spacing scale `Space` 4/8/12/16/24; icons are SF Symbols only; states differ by symbol *and* word, never colour alone; motion only for `waiting` (1 s opacity pulse, disabled by Reduce Motion).
- A landing-page pattern / "vibrant block" style was rejected: it targets marketing pages, not a dense tool.

### Acceptance criteria

| # | Criterion |
|---|---|
| 38.1 | Sidebar: pinned **Needs you (N)** section on top (agents whose `attention` field is set, else state waiting/needs-input/error; errors first), then **Pinned**, then **host → project** `DisclosureGroup`s whose labels read `name · count · N waiting`. With a single host the host level is skipped. Collapsed state persists (`collapsedGroups`). Groups open while searching. |
| 38.2 | Compact row: state symbol (pulse only for waiting), name, kind symbol + label, task/project line, thin ctx bar (<60 neutral, 60–80 amber, >80 red + `!`), `%`, cost. No `ProgressView` per row. |
| 38.3 | Search (⌘F, `.searchable`) filters name, project (`group` field or cwd basename), kind, model, role, host and title. ↑/↓ select (native List), **⌘J** jumps to the next agent needing you (wraps; toast when none). Headless job moved to ⇧⌘J. Palette has the same action. |
| 38.4 | `group` and `attention` (bool or string) and `budget` (object `{pct,spent,limit}` or number) in `tade watch` JSON are optional and decoded leniently (`Flex`, `BudgetInfo`): a missing or odd value never breaks the snapshot. |
| 38.5 | Toolbar totals: agents · waiting · working · summed cost, plus budget % when `budget` is present (amber ≥70, red >90). |
| 38.6 | Terminal pane: SF Mono 12.5 pt, 16×12 inset, dark canvas, 2 px focus ring (accent for own agents, amber for linked sessions); slim top bar with name, state, host, kind, model, ctx meter, cost and quick actions Approve (Enter), Esc, Interrupt (C-c), Review, Message (⌘⇧M). Actions that send keys are disabled for linked (ext) sessions. Typing, IME, paste, Review and notifications (incl. 80 % ctx) unchanged. |
| 38.7 | Wall: attention-first adaptive `LazyVGrid` (min tile 300 pt), All / Needs-you filter; only tiles on screen are captured, ≤6 captures per 1.5 s tick, urgent tiles ≥1.4 s apart, others ≥3.5 s, 18 lines per capture, no capture while the app is inactive. |
| 38.8 | Empty/loading/error states: connecting (spinner), engine offline (sidebar, detail banner, footer), no agents (call to action), no search match (clear button), terminal "Reading …" overlay (AC40.8: a 0.7 s one-shot, not tied to the first byte, because SwiftTerm cannot be subclassed to observe output), wall empty states. |
| 38.9 | Accessibility: every icon-only control has a label/help; rows and group labels have combined VoiceOver labels; Reduce Motion respected; all hit targets ≥ 26 pt tall in dense bars. |

### Pre-delivery checklist

- [x] No emoji as icons (SF Symbols only)  - [x] Focus states visible (terminal ring, wall tile ring)  - [x] Contrast ≥ 4.5:1 for text (muted 7:1)
- [x] Hover feedback on custom buttons (QuickAction)  - [x] Reduced motion respected  - [x] No layout jumping (fixed tile height, fixed-width ctx line)
- [x] Loading/empty/error states  - [x] Lazy containers only (List, LazyVGrid)  - [ ] Verified on a Mac (Swift not available in the authoring container: compile + visual pass pending)

## UI/UX review round (AC40) — from `uiux-review.md` §3

**Theme decision (documented, AC40.6):** the app is dark-only. `NSApp.appearance = .darkAqua` (AppDelegate), `.preferredColorScheme(.dark)` on `ContentView` and on every sheet. Light mode is not supported, so `Theme.*` colours never sit on a light system background. Primary buttons use `RunButtonStyle` (canvas `#0F172A` text on run-green `#22C55E` = 7.8:1; white was 2.3:1). Sheet secondary text uses `.secondary`, not `Theme.muted`.

| # | Criterion |
|---|---|
| 40.1 | **Prompt-aware reply and advance.** When an agent needs you, the app reads its last 6 screen lines once (`tade capture <agent> --lines 6`, serial queue, on the transition into needs-you, on selection, and 1.5 s after a reply; never polled) and parses them (`PromptParser`): `[y/n]` / `(y/N)` → **Yes (y)** (`y`,`Enter`) / **No (n)**; numbered menu (`1. Yes 2. Yes, and don't ask again 3. No`) → one button per option (sends the digit only); anything else → **Approve (Enter)** / **Deny (Esc)**. A button sends `tade key <agent> <keys…>` and then selects + focuses the next agent that needs you (`Engine.reply(_:_:advance:)`). Buttons live in the approval bar (with the prompt line), as inline Yes/No on Needs-you rows (hover or selected), in the row context menu, and on wall tiles. Disabled for linked (ext) sessions. |
| 40.2 | **⌘J selects and focuses.** `Engine.select(_:focus:)` sets `focusPending` + `focusToken`; the terminal view that mounts calls `makeFirstResponder` on the SwiftTerm view (`TermHost.focusOnMount`); an already-mounted terminal is focused from `updateNSView`. ⌘J, `y`, `Enter`, ⌘J is keyboard-only. |
| 40.3 | **Rows say what is wrong.** Every row shows the state word (Waiting / Needs input / Error / Working / Idle / Done). Needs-you rows show the actual prompt line (truncated) as the second line, with a 22 pt line height so inline buttons do not move the row. |
| 40.4 | **Status chips** above the list: All · Needs you · Working · Idle · Error with counts, symbol + word, ⌘1…⌘5 (menu "Filter"). They are filters, not a partition (Error ⊂ Needs you). Group headers show `N waiting`, `N working` with symbols plus the total. |
| 40.5 | **Density** Comfortable / Compact (rows that do not need you collapse to one ~22 pt line) and **Hide idle**, in the toolbar "View" menu and the Filter menu; both persisted. |
| 40.6 | Contrast and one dark theme (see above). |
| 40.7 | **Wall:** tile text 10 pt (was 8.5), min tile 340 pt, ←/→/↑/↓ move a highlighted tile, ⏎ opens it (and focuses its terminal), `y`/`n` answer a waiting tile without leaving the wall, inline Yes/No in the tile footer, hover border. |
| 40.8 | Hover states (action rows, agent rows, wall tiles, palette rows, chips, reply buttons); toast fades (0.2 s, off with Reduce Motion) and uses SF Symbols; VoiceOver announcement (`NSAccessibility.post(.announcementRequested)`) when an agent starts waiting / errors and for every toast; window min width 720, sidebar min 200; terminal zoom ⌘= / ⌘- / ⌘0 (`termFontSize`, 9–28 pt); menu-bar items use SF Symbols and state words; terminal "Reading …" overlay. |

### Shortcuts (new in AC40)

| Key | Action |
|---|---|
| ⌘J | Next agent needing you, terminal focused |
| ⌘Y | Answer yes (first affirmative option), then next |
| ⇧⌘Y | Answer no (first negative option, else Esc), then next |
| ⌘1 … ⌘5 | Filter: All, Needs you, Working, Idle, Error |
| ⌘= / ⌘- / ⌘0 | Terminal text bigger / smaller / 13 pt |
| Wall: ← → ↑ ↓, ⏎, y, n | Move, open, answer yes, answer no |

Unchanged: ⌘N New agent, ⌘K Jump to, ⌘F search, ⌘⇧J headless, ⌘⇧L link, ⌘⇧M message, ⌘⇧W wall, ⌘. leave terminal.

Not built yet / needs a Mac: compile + visual pass; prompt formats of Codex/Grok/Antigravity beyond the three patterns; `[y/n]` sends `y` + `Enter` (a raw single-key prompt would receive a stray Enter).

## Groups and New agent (AC41)

| # | Criterion |
|---|---|
| 41.1 | **Group rows are real buttons.** Every host/project header (and "Needs you") is one plain `Button` over the whole row: rotating chevron (▸/▾), hover highlight, tooltip "Click to expand/collapse". It no longer depends on List selection. Expand state is stored as explicit `o:<id>` / `c:<id>` entries (`groupState`); with no entry, project groups are collapsed when there are more than 8 groups, expanded otherwise. Searching opens everything. |
| 41.2 | **A group lists ALL its members**, including agents also shown in Needs you / Pinned (row ids are section-scoped `a:<section>:<name>`, so duplicates are fine). Needs-you is collapsible too. |
| 41.3 | **Project "⋯" menu**: "Show only this project" sets `Engine.projectFilter` (shown as a removable chip under the status chips); "New agent here" opens New agent prefilled with that project's host + folder. |
| 41.4 | **New agent sheet**: Host (This Mac + `tade hosts`), Agent (claude default), Folder field + recent folders + Browse… (NSOpenPanel on This Mac; in-sheet list with Up / click-to-enter / "Use this folder" on remote hosts), name, model, worktree, yolo. Errors show inline and keep the sheet open. ⌘N opens, Return creates. After `tade new` succeeds the new agent is selected and focused when it appears (`Engine.selectWhenAppears`, one 20 s expiry, no polling). |
| 41.5 | **Owned remote sessions**: `owned: true` in the agent JSON lifts the read-only rule of linked sessions (`Agent.readOnly = ext && owned != true`): reply, pin, stop, review, quick actions work. Agents named `_tadeterm_*` are dropped in `Engine.apply`. |

CLI contracts assumed: `tade hosts` (existing), `tade dirs --recent [--host H] --json` → `{"dirs":[..]}`, `tade dirs --host H --json [<path>]` → `{"path":"/abs","dirs":["a","b"]}` (empty path = remote home), `tade new <agent> [--host H] [--dir D] [--name N] [--model M] [--worktree] [--yolo]` printing `<name> <id>` on its last stdout line; watch JSON `owned` (optional Bool).
Not compiled here (no toolchain).

## "From Claude" sessions (AC-ONEROW)

- A row shows the live conversation read-only (`tade follow`) in the whole pane. No web view. A typed key changes nothing and shows one line for a few seconds; no key and no paste reaches the viewer.
- Header: state, name, host, folder, state word, "Move to Tade", "…" with "Open in browser". The button is disabled when a Claude project runs the session or that is not known; it is absent when the session has ended or is a second copy.
- "Move to Tade" always asks; Cancel is the default. The new agent is then selected, and a line under its header asks to archive the old entry ("Show it", "Done"); it stays until "Done".
- New agent sheet: "Also on my phone and claude.ai" is on by default for Claude agents. Settings (⌘,) changes the default; the sheet changes it for one agent (AC-PHONESET).
