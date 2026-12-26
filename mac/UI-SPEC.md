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
| 38.3 | Search (⌘F, the sidebar's own `NSSearchField`) filters name, project (`group` field or cwd basename), kind, model, role, host and title. ↑/↓ select (native List), **⌘J** jumps to the next agent needing you (wraps; toast when none). Headless job moved to ⇧⌘J. Palette has the same action. |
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

## New agent and settings (AC-PHONESET)

- New agent sheet: "Also on my phone and claude.ai" is on by default for Claude agents. Settings (⌘,) changes the default; the sheet changes it for one agent (AC-PHONESET).

## Conversations from elsewhere (AC-ELSEWHERE)

The app shows the engine's one list (`elsewhere` in `tade watch`; missing = empty) and merges nothing itself. Only Claude conversations are listed for now; other AIs come later (ROADMAP.md).

- **Sidebar order:** Needs you, Pinned, Agents, then "Elsewhere (N)" (open), "Claude projects · view only (N)" (closed; also while it is unknown whether a project runs one), "Connections (N)" (closed), "Hidden (N)" (closed). Empty groups are left out. A closed group with a waiting conversation says "1 waiting". The only button in a row is "✕" (see Close and Delete).
- **Elsewhere row:** state icon, name, kind icon and word; second line: where it runs, host, state when it works or waits, and in amber "stops if SSH drops" / "stops if the window closes".
- **Counting:** an *agent* is an agent tade lists that is not a connection and not hidden. The toolbar's "agents" counts agents only. "waiting" and "working" (toolbar, menu bar), and the chips All / Needs you / Working / Idle, count agents **and** conversations from elsewhere and projects, hidden ones excluded; connections are never counted. The menu bar lists the waiting conversations too. ⌘J goes through agents only; the start page says how many wait under Elsewhere and Claude projects.
- **Filters:** search and the status filter work on all groups; connections show only under "All". The project filter is about agents and leaves the other groups out. "Hide idle agents" leaves them alone.
- **Detail:** header (state, name, "View only" or where it runs, host, "…"). The conversation is `tade follow`: no caret, no ring, never first responder; it scrolls, and its selected text copies with ⌘C. When tade can not show it (`can_view` false), one line says so instead.
- **Field:** a native NSTextView, "Type to continue here…". A click on the row puts the keyboard there; arrow keys keep it in the sidebar, Return moves to the field. A character typed with the pointer over the detail area goes to the field, the first one included. Shift-Return makes a new line. While an input method composes, Return and Esc are its own.
- **Question:** in place, as soon as the field holds text (or after "Continue in Tade" or Return). "Continue here" (Return) / "Cancel" (Esc; the text stays; Return opens the question again). While the conversation works, Return does nothing and the button has to be clicked. No modal window.
- **Continuing:** `tade continue <ref> [--draft TEXT] --yes --json`; "Continuing…", the text stays. The new agent is selected and has the keyboard if the person still looks at the row. Text that was not drafted stands under the agent's header with "Copy" and "Insert" (pasted into the input line without Enter). A failure shows its reason above the field. "Last step: archive the old entry…" only when there was an old entry.
- **View only:** "A Claude project runs this one, so you can only read it here." / "To answer, open it in the project." and "Open in project". A typed character makes the bar flash once (Reduce Motion: a border) and VoiceOver reads it.
- **Actions** (row menu and "…"): Continue in Tade, Show its window (when `can_focus`), Open in browser, Close, Delete conversation…. Claude projects: Open in project, Remove from list.
- Drafts are kept by conversation while the app runs. The selection stays when a row changes group.
- A second instance with its own `TADE_HOME` or `TADE_SOCKET` keeps its preferences in a suite of its own and is titled "tade — TEST".

## Connections and hidden rows (AC-LINKSTOP)

- A `claude remote-control` pane (`server` in the watch JSON) is a connection: antenna icon, "Connection · N conversations" (or "no conversations", or just "Connection" when unknown), no context bar or cost. Under its header one line says what it is for.
- A connection has "Disconnect…" (row menu, toolbar, menu bar); the engine's question names the conversations that end with it.
- Hidden agents are not in lists, counts, ⌘J, the wall or notifications. "Hidden (N)" at the end of the sidebar is closed by default and has "Show" on each name. Connections are under "Connections (N)".

## Close and Delete (AC-CLOSE)

- **Words:** "Close" and "Delete conversation…" (claude only) on agents and on conversations from elsewhere, "Remove from list" on view-only rows, "Disconnect…" on connections. In the row menu, the header's "…" menu and toolbar, and the menu bar's "Conversation" menu. "Stop" is kept only for a running turn ("Interrupt").
- **✕:** on the row under the pointer and on the selected one, at least 24 × 24 pt, help "Close", VoiceOver "Close <name>". It lies over the state word and kind, so the row keeps its height; "Yes"/"No" stay usable; a click does not select the row. Not on view-only rows and connections. The second click of a double click does nothing.
- **⌘⌫:** closes the selected row only while the sidebar list is first responder (never in a terminal or a field, never a connection). The row menu shows the key; the menu bar item has none, so that no menu takes it from a text view.
- **Question:** `tade close <ref> --json` says whether to ask and words it; Cancel is the default, the other button is "Close", "Disconnect" or "Move to Trash". `--pid` goes with `--yes` only after an answered question (Delete always asks).
- A row being closed or deleted is dimmed until it is gone. When the selected one goes, the start page shows; nothing else is opened and no terminal takes the keyboard.
- **Toast:** the engine's words for 10 s, with "Undo" when the engine offers it (`tade history resume <id> --name <name>`, then the agent is selected). A later toast replaces it; "Undo" of a toast that is gone does nothing. A move reminder of a closed agent is dropped, and comes back with Undo.
- **Past conversations:** "Delete conversation…" in each row's "…" and context menu; the result is written in the sheet.

| Key | Action |
|---|---|
| ⌘⌫ | Close the selected row (sidebar has the keyboard) |
