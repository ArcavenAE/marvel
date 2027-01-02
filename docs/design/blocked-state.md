# A blocked state for a seat, from every harness

- **Status:** design for review, 2027-01-01, revised the same day after review rounds 1 and 2. No code lands until this is reviewed. Checked against `origin/main` a9fbb8bc.
- **Rulings:** three points were ruled by director on 2027-01-01 and are written in as decided (section 6). Three readings, one each in sections 3, 4 and 5, were ruled by director the same day and stand as plain sentences there.

## 1. The problem, verified

A seat that is refused, or that sits at a question, looks the same to marvel as one that is working or done. A supervisor has to read the seat's screen to find out. This design gives marvel one record, "blocked", with one rule for what sets it and what clears it.

Terms. A seat is one agent session, and a harness is the agent program in it. A refusal is one action the harness or its checker would not run. A one-off run is a headless launch, which gives marvel a stream to read. A standing seat is an interactive launch, which draws a terminal UI and gives no stream.

What `origin/main` has today:

| What | Where | Limit |
|---|---|---|
| Session states: pending, running, succeeded, failed, crashloop-backoff, crashed | `internal/api/types.go` | None means blocked. A refused seat is "running", and a refused one-off run that exits 0 is "succeeded" |
| Two harness states, with an event when set and when cleared: "logged-out" and "parked" (reason: trust, permission, update, other). Status only: not persisted, and re-derived after a daemon restart | `HarnessState`, `SetHarnessState` in `internal/api/store.go`, `internal/daemon/watchdog.go` | Shipped patterns cover Claude Code only: one logged-out screen and one parked screen, the dev-channels prompt, which marvel answers itself (`internal/devchan`) |
| A list of refused calls, each with a tool name and a call id, on a stream's end event | `PermissionDenial` in `internal/runtime/events`, filled for Claude Code, Freehand and goose | No reason is kept. Codex's parser reads no refusals. Only a headless launch has a stream (`SupportsStream`). A scheduled run keeps only the count: "A denied call does not fail a run, so this is the only place a denial shows in the record". An interactive seat's refusals show nowhere |
| The end event's failure mark | `SessionEndedData.ExitCode`, kept as `endFailed` in `internal/session/run_record.go` | It already turns a scheduled run's outcome to failed, whatever the pane's exit status |

## 2. The record

One record on the session, beside `HarnessState`, and not a new session state: session states drive restarts and replica counts, and a blocked seat is alive. Like `HarnessState` it is status only and is not persisted.

| Field | Holds |
|---|---|
| `causes` | at most one per source. Each: `kind` (dialog or refusal), `source` (screen, stream or session-record), `reason`, `tool`, `call_id`, `since` |
| `refusals` | the newest 20 refused calls, whether or not they blocked. Each: time, source, tool, call id, reason. A scheduled run's record gets the same list |

- A seat is blocked while `causes` is not empty. `session.blocked` is emitted when it goes from empty to not empty, and `session.unblocked` when it is empty again. A cause added or cleared while another stands emits nothing. Replacing a cause while the seat stays blocked emits nothing.
- The same observation twice changes nothing and emits nothing. `since` is the first one.
- When two causes stand, the column in `marvel get sessions` shows the dialog, since that is what holds the seat now, with `+1`.
- All sources are read before anything is emitted. If several causes appear in one pass, one `session.blocked` and one notice go out, with the cause the column would show: the dialog first, then the stream, then the session record.
- `reason` is always one of a fixed set of values (section 3). The record never holds a command, its input or its output. Tool names and call ids are kept only when short and made of a fixed set of characters, and the category of section 3 is kept as letters and spaces.
- The kind `waiting-on` and the source "the seat itself" are reserved. No feeder for them is in this build (section 8).

## 3. What sets it and what clears it

| Source | Sets a cause | Reason | Clears it |
|---|---|---|---|
| Screen | the watchdog gives a parked verdict. For the pattern marvel answers itself (`dev-channels-consent`), only when the prompt is still on the screen once the answerer is done, whether or not it sent a key. If the screen cannot be read then, the next pass decides. A parked verdict with another reason or pattern replaces the screen's cause, with a new `since` | the pattern's reason: trust, permission, update or other | when the parked mark clears, as today, or the session ends. A parked verdict that sets no cause clears the screen's cause |
| Stream | at the end event, by the table below. A stream's refusals go into the list in their event order, all with the end event's time. If the table says blocked, the last of them gives the cause its tool and call id, and `since` is the end event's time | `denied` for Claude Code, `guard` for Freehand | never. The run is over. Section 5 says where the cause is kept |
| Session record | Record order decides; times set only `since`, the 5 minutes and, by section 4, which entries are read. The source has a cause when the record holds a refusal (section 4), no tool call's entry comes after it, every call made so far has its result, and 5 minutes have passed since the newest result. `since` is the refusal's own time | the refusal's category, or `none` | Only a tool call entered after the refusal, or the session's end, clears it. A call of the refused call's own message is not later, whatever the order of the entries. A later result of another call does not clear it. A later refusal takes the place of the one before |

The failure and refusal-count rows below apply only when the adapter reports `refusals_read: true`. If it cannot establish a complete reading of refused calls, the run is not measurable, even if it observed some refusals. Claude Code requires an explicit denial array. Freehand requires that every potentially relevant line and tool result was read. An unknown line type makes that reading incomplete.

For a one-off run, "did not finish" is the end event's failure mark and nothing else:

| Harness | The end event reports failure when | Refusals in it | Blocked? |
|---|---|---|---|
| either | `refusals_read` is absent or false | any | not measurable |
| Claude Code | the result line's `is_error` is true, or its `subtype` starts with `error_` (`internal/runtime/claudecode/parser.go`) | one or more | yes |
| Freehand | the result's `status` is not `done` (`internal/runtime/freehand/parser.go`) | one or more | yes. The count is likely the guard's and not proven: the parser matches a prefix that a command can print itself |
| either | it reports failure | none | no: an ordinary failed run |
| either | it does not report failure | any | no. The refusals are kept in the list |
| either | there is no end event, or it is cut off | | not measurable |
| Codex | it emits no end event (`internal/runtime/codex/mapping.md`), and its parser reads no refusals | | not measurable |
| goose | its list holds tools that failed as well as tools that were declined (`internal/runtime/goose/mapping.md`) | | not measurable: its stream does not tell a refusal from a failure |

The pane's exit code does not enter this table.

"Succeeded" in ruling 1 is the session's state. A scheduled run's record already reads failed when the end event reports failure, and that stays.

## 4. Feeders in this build

Three feeders. An adapter with none of them reads "not measurable" for every source, never "not blocked".

| Harness | Screen | Stream | Session record |
|---|---|---|---|
| Claude Code | add patterns for the permission question and for folder trust | exists; add the list and the rule of section 3 | new, below |
| Freehand | new patterns; none exist | exists; add the list and the rule of section 3 | not measurable: marvel has no reader for its session record |
| Codex | new patterns; none exist | not measurable | not measurable |
| goose, opencode, crush and any other adapter | not measurable until it has a pattern | not measurable | not measurable |

A seat whose harness state is uncovered or control-failed reads not measurable for the screen.

**The session-record follower (Claude Code).** The follower reads standing seats only; a one-off run is read from its stream. It reads the seat's session record, oldest entry first, as the watchdog's transcript reader does. Entries from before the marvel session was created are not read. The time is the session's `CreatedAt`, which a daemon restart does not change. Entries whose time is missing or cannot be read are not read. A refusal is a tool result that is marked failed and whose text starts with one fixed sentence, "Permission for this action was denied by the Claude Code auto mode classifier". The category is the bracketed word after "Reason:" in that text, kept only when it is letters and spaces and at most 64 bytes, else `none`. A failed result without the fixed sentence is not a refusal; this covers a stop in which the checker gives no verdict.

The follower also decodes these typed fields and no prose: the entry's time, each call's id and tool name, and each result's call id and failed mark.

## 5. Restarts, and the notice

| Case | Behavior |
|---|---|
| A seat is replaced (restart, shift) | the new session starts with no record. The old session's record ends with it. Scale-down and delete do the same, and so does the ordinary end of a standing seat. The end of a blocked standing seat emits `session.unblocked`; removing a finished one-off run emits nothing |
| An adopted session (a live pane the daemon takes back after its own restart) | the session is the same one. Its record is derived again, as in the next row |
| The daemon restarts | the record is gone. The screen's and the session record's causes are derived again; an in-flight stream's cause is not derived again; a finished run follows the row below. Screen: at the watchdog's next pass, with a new `since`. Session record: from the record itself, by the same rule. Record order and the entries' own times decide, so the result is the same as before the restart. Stream: a run that was in flight is not measurable. Events: `session.blocked` is emitted again for a screen or session-record block that still stands, and no `session.unblocked` is emitted for one that ended while the daemon was down. A reader of events treats a daemon start as the end of every earlier block |
| A run that had finished before the restart | A scheduled run keeps its blocked cause and its list in the run record, and they are read from there; a run record without these fields reads not measurable. The two fields are written also when they are empty. A cause read from a run record emits no event and no notice. A one-off run outside a schedule has no run record: its cause and list stay on its finished session until the daemon restarts or the session is removed, and after that it reads not measurable |
| A daemon reexec | A reexec is treated as a daemon restart |
| Who is told | the team's supervisor role inbox, by the publisher and the recipient rules of `docs/design/handoff-missing-delivery.md`. That covers a blocked seat that is itself the supervisor, and a team with no supervisor role |
| What the notice holds | the session key, and for the cause: kind, source, reason, tool, since. Nothing else |
| How often | one notice when a seat becomes blocked, and at most one per session per hour, counted from the last notice sent. The hour belongs to the session, so a replacing seat starts a new one. A block that outlasts the hour is not told again. A new block inside the hour is not told; it shows in `marvel get sessions` |
| The hour across a daemon restart | the time of the last notice is not persisted, so a restart can repeat one notice |

The hour of ruling 2 is counted per session.

## 6. Ruled

1. **"Succeeded" stays** for a one-off run that exits 0 and ends blocked, as ADR-010 defines it. The run record gains the blocked record beside it, and the schedule shows the run as blocked.
2. **marvel tells the team's supervisor of the first block per seat per hour,** not of every one.
3. **One exception to the reader's rule.** marvel's session-record reader decodes no message text: "the harness's prose is never decoded, kept or logged" (`internal/panestate/transcript.go`). The follower of section 4 may compare a failed tool result with one fixed sentence, "Permission for this action was denied by the Claude Code auto mode classifier", and keep the category that follows it. Nothing else of the text is decoded, kept or logged.

## 7. How to tell it works

For each feeder, with a fake harness or a saved stream:

- one set; the same observation again, with no second event; and its clearing, or for the stream that nothing clears it;
- a daemon restart between set and clear; a harness version without a pattern, for which the screen reads "not measurable";
- two causes on one seat, cleared in each order, with one `session.unblocked` at the end;
- a seat restart, a shift, an adoption and a session end;
- two blocks inside one hour, with one notice;
- the dev-channels prompt answered by marvel, with no cause set;
- a stream with no end event, which reads "not measurable";
- calls made in parallel with one refused and another done after it, which is blocked after the 5 minutes; a second refusal that takes the first one's place; an entry that arrives late, with a time earlier than the entry before it, which counts where it stands in the record;
- a replacement that resumes the harness's own session, with an old refusal as its newest result, and no cause set;
- a trust dialog at one pass and a permission question at the next, with no event between;
- an end event with three refusals, with the last one in the cause;
- a daemon reexec; a scheduled run and a one-off run outside a schedule, each finished before a restart and read after it, with no event and no notice;
- a dialog and a refusal found in one pass, with one event and one notice;
- 20 refusals, and 21, with the oldest gone and the cause kept;
- a run record without the two fields, which reads not measurable.

## 8. What it does not solve

- **It unblocks nothing.** It records and tells.
- **Logged-out is not blocked.** It keeps its own state and event, and sets no cause.
- **A seat's own word.** A seat that says it is blocked or waiting on someone is not read in this build. A seat's word-for-word report of a refusal to its supervisor stays as it is.
- **A seat that was refused, reported it and ended its turn is blocked** after the 5 minutes, until its next tool call. So is a seat that was refused and then finished without another tool call, which is wrong, and the 5 minutes will also miss a seat that carries on badly.
- **A call with no result.** A call whose result never appears holds this source open and can hide a refusal indefinitely.
- **A run that failed for another cause.** A one-off run that reports failure and holds an earlier refusal counts as blocked, also when it stopped for something else, such as a turn limit. That can be wrong.
- **A stall with no refusal,** such as a hung model call or a loop. That is idle detection.
- **A refusal the harness does not name.** A sandbox or file-permission error is an ordinary failed command.
- **The column.** It shows the cause when one is set. With none it shows `-` only when the screen is a fed source, and `n/m` otherwise: a clean session record says nothing of a dialog. The session record is not a fed source while a refusal stands that does not block yet. `marvel describe` lists each source as fed or not measurable.
- **A new record file.** `/clear` in Claude Code starts one, and marvel keeps the session id it launched with, so the follower reads the old file: a refusal standing there stays, and a clean old file reads as clean whatever the seat does after.
- **A change of the fixed sentence** in a Claude Code release. The follower then finds no refusals and says nothing.
- **It stays a reading.** A count of refusals is not a pass or fail condition for a check or a merge.

## 9. Not checked

- The fixed sentence, its "Reason:" form and the entry fields of Claude Code's session record against a maker's document. They were read from session records written in December 2026; the versions were not noted.
- Whether a refused Codex command is marked in its stream.
- Whether 5 minutes is the right quiet time.
- How an adopted headless run's stream is read after a daemon restart.
- What an adopted session's `CreatedAt` is when the store has no backing file.
