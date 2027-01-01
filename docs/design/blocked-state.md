# A blocked state for a seat, from every harness

- **Status:** design for review, 2027-01-01, revised the same day after review round 1. No code lands until this is reviewed. Checked against `origin/main` a9fbb8bc.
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

- A seat is blocked while `causes` is not empty. `session.blocked` is emitted when it goes from empty to not empty, and `session.unblocked` when it is empty again. A cause added or cleared while another stands emits nothing.
- The same observation twice changes nothing and emits nothing. `since` is the first one.
- When two causes stand, the column in `marvel get sessions` shows the dialog, since that is what holds the seat now, with `+1`.
- `reason` is always one of a fixed set of values (section 3). The record never holds a command, its input, or any text a model or a control wrote, except the category of section 3.
- The kind `waiting-on` and the source "the seat itself" are reserved. No feeder for them is in this build (section 8).

## 3. What sets it and what clears it

| Source | Sets a cause | Reason | Clears it |
|---|---|---|---|
| Screen | the watchdog gives a parked verdict. For the pattern marvel answers itself (`dev-channels-consent`), only when the answerer left the screen alone or its answer was not confirmed | the pattern's reason: trust, permission, update or other | when the parked mark clears, as today, or the session ends |
| Stream | at the end event, by the table below | `denied` for Claude Code, `guard` for Freehand | never. The run is over, and the cause stays in the run record as history |
| Session record | the newest tool result is a refusal (section 4), and no tool call follows it within 5 minutes of the refusal's own time | the refusal's category, or `none` | the next tool call after it, or the session ends. If that call is refused too, it is a new refusal with its own 5 minutes |

For a one-off run, "did not finish" is the end event's failure mark and nothing else:

| Harness | The end event reports failure when | Refusals in it | Blocked? |
|---|---|---|---|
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

**The session-record follower (Claude Code).** It reads the seat's session record, oldest entry first, as the watchdog's transcript reader does. A refusal is a tool result that is marked failed and whose text starts with one fixed sentence, "Permission for this action was denied by the Claude Code auto mode classifier". The category is the bracketed word after "Reason:" in that text, kept only when it is letters and spaces and at most 64 bytes, else `none`. A failed result without the fixed sentence is not a refusal; this covers a stop in which the checker gives no verdict.

The follower also decodes these typed fields and no prose: the entry's time, each call's id and tool name, and each result's call id and failed mark.

## 5. Restarts, and the notice

| Case | Behavior |
|---|---|
| A seat is replaced (restart, shift) | the new session starts with no record. The old session's record ends with it |
| An adopted session (a live pane the daemon takes back after its own restart) | the session is the same one. Its record is derived again, as in the next row |
| The daemon restarts | the record is gone and is derived again. Screen: at the watchdog's next pass, with a new `since`. Session record: from the record itself, with the refusal's own time, so the 5 minutes are not restarted. Stream: a run that was in flight is not measurable. Events: `session.blocked` is emitted again for a block that still stands, and no `session.unblocked` is emitted for one that ended while the daemon was down. A reader of events treats a daemon start as the end of every earlier block |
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

- one set; the same observation again, with no second event; its clearing;
- a daemon restart between set and clear; a harness version without a pattern, which reads "uncovered";
- two causes on one seat, cleared in each order, with one `session.unblocked` at the end;
- a seat restart, a shift, an adoption and a session end;
- two blocks inside one hour, with one notice;
- the dev-channels prompt answered by marvel, with no cause set;
- a stream with no end event, which reads "not measurable".

## 8. What it does not solve

- **It unblocks nothing.** It records and tells.
- **Logged-out is not blocked.** It keeps its own state and event, and sets no cause.
- **A seat's own word.** A seat that says it is blocked or waiting on someone is not read in this build. A seat's word-for-word report of a refusal to its supervisor stays as it is.
- **A seat that was refused, reported it and ended its turn is blocked** after the 5 minutes, until its next tool call. So is a seat that was refused and then finished without another tool call, which is wrong, and the 5 minutes will also miss a seat that carries on badly.
- **A run that failed for another cause.** A one-off run that reports failure and holds an earlier refusal counts as blocked, also when it stopped for something else, such as a turn limit. That can be wrong.
- **A stall with no refusal,** such as a hung model call or a loop. That is idle detection.
- **A refusal the harness does not name.** A sandbox or file-permission error is an ordinary failed command.
- **The column.** It shows the cause, or `-` when a measurable seat has none, or `n/m` when no source is measurable for the seat. When only some are, it shows the cause or `-`, and `marvel describe` lists each source as fed or not measurable.
- **A change of the fixed sentence** in a Claude Code release. The follower then finds no refusals and says nothing.
- **It stays a reading.** A count of refusals is not a pass or fail condition for a check or a merge.

## 9. Not checked

- The fixed sentence, its "Reason:" form and the entry fields of Claude Code's session record against a maker's document. They were read from session records written in December 2026; the versions were not noted.
- Whether a refused Codex command is marked in its stream.
- Whether 5 minutes is the right quiet time.
- How an adopted headless run's stream is read after a daemon restart.
