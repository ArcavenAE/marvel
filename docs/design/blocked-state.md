# A blocked state for a seat, from every harness

- **Status:** design for review, 2027-01-01. No code lands until this is reviewed. Checked against `origin/main` a9fbb8bc.
- **Rulings:** three points were ruled by director on 2027-01-01 and are written in as decided (section 5).

## 1. The problem, verified

A seat that is refused, or that sits at a question, looks the same to marvel as one that is working or done. A supervisor has to read the seat's screen to find out. This design gives marvel one record, "blocked", fed in the same shape by every harness.

Terms: a seat is one agent session, and a harness is the agent program in it. A refusal is one action the harness or its checker would not run. A seat is blocked when it cannot go on without someone else. A one-off run is a headless launch, which gives marvel a stream to read. A standing seat is an interactive launch, which draws a terminal UI and gives no stream.

What `origin/main` has today:

| What | Where | Limit |
|---|---|---|
| Session states: pending, running, succeeded, failed, crashloop-backoff, crashed | `internal/api/types.go` | None means blocked. A refused seat is "running", and a refused one-off run is "succeeded" |
| Two harness states with an event when set and when cleared: "logged-out", set from a matched screen or from the session record's newest entry, and "parked", set from a matched screen, with a reason (trust, permission, update, other) | `HarnessState` in `internal/api/types.go`, `internal/daemon/watchdog.go`, `internal/panestate` | The shipped patterns cover Claude Code only: one logged-out screen and one parked screen, the dev-channels prompt. There is no pattern for a permission question or for folder trust, and none for Codex, Freehand or pi |
| A list of refused calls, each with a tool name and a call id | `PermissionDenial` in `internal/runtime/events`, parsed for Claude Code, Freehand and goose | No reason. Codex's parser has none. They are read from a stream, and only a headless launch has one (`SupportsStream` in `internal/runtime/claude.go`, `codex.go` and `freehand.go`). A scheduled run keeps only the count, and the source says: "A denied call does not fail a run, so this is the only place a denial shows in the record". The count also shows as `denials=N` on the line for the stream's end. An interactive seat has no stream, so its refusals show nowhere |
| A seat's own "blocked on" signal | the director bus | It is the seat's word only, and director holds it, not marvel |
| A count of checker refusals after the fact | a script outside marvel | Read by hand from session records, for Claude Code only |

## 2. The record

**One record on the session, beside the parked mark, and not a new session state.** Session states drive restarts and replica counts. A blocked seat is alive, and it must not be restarted or counted as finished.

- `kind`: dialog, refusal or waiting-on
- `reason`: one short value, defined per source in section 3. It is never the command, its input or any text the model wrote
- `source`: screen, stream, session record or the seat itself
- `tool` and `call id`, where the harness gives them
- `on`: an address or a reference, for waiting-on
- `since` and `cleared`

Two events, `session.blocked` and `session.unblocked`, and a column in `marvel get sessions`.

**Refusals are facts; blocked is a state.** Every refusal is kept. It sets the blocked state only when the work stopped on it:

- a one-off run whose final record says it did not finish and which holds a refusal;
- a standing seat at a matched question on its screen, which is the existing parked mark read as kind dialog;
- a standing seat that was refused and made no further tool call for a set time (proposed: 5 minutes), or that says it is blocked.

A stop in which the checker gives no verdict, and which passes when the seat repeats the call once, is not a refusal and sets nothing.

## 3. What the reason holds, by source

| Source | The reason is | Words of the control itself? |
|---|---|---|
| Screen (a matched dialog) | the pattern's reason: trust, permission, update or other | No. No captured row is stored, as today |
| Stream (a one-off run) | the reason the harness's final record gives in a typed field; for Freehand, the command guard's own line after its fixed prefix | Yes, where the harness gives one |
| Session record (a standing Claude Code seat) | the refusal's category only, the bracketed word after "Reason:" | No. See ruling 3 |
| The seat itself | what the seat states | The seat's words |

So marvel's record of a refused standing Claude Code seat says that a refusal happened, when, for which tool, and in which category. It does not hold the refusal's full text. A seat's own word-for-word report of a refusal to its supervisor stays as it is, and this record does not replace it.

## 4. Feeders, one per source

Each adapter declares which feeders it has. A missing one reads "not measurable", never "not blocked".

| Harness | Question on screen | One-off run | Standing seat, refused |
|---|---|---|---|
| Claude Code | add patterns for the permission question and for folder trust beside the one parked pattern that exists | keep the reason its result line gives for each refused call, which is dropped today | new: follow the session record and compare each failed tool result with the checker's fixed refusal sentence |
| Codex | new patterns; none exist | new: read a declined command from its stream. Not checked against Codex's documents or a live stream | through its app server, when that work lands |
| Freehand | new patterns; none exist. Its adapter has an interactive launch that draws a terminal UI | exists for its command guard; add the result's status | not measurable today: an interactive launch has no stream, and marvel has no reader for Freehand's own session record. Whether that record names a guard refusal is not checked |
| pi | none | it has no checker, so only a failed or cut-off run can be read, and a failed model call can still exit 0 | not measurable until it has an adapter |

Claude Code's refusal reason in its result line is taken from the maker's documentation of headless output. It is not checked against a live stream.

## 5. Ruled

1. **"Succeeded" stays** for a one-off run that exits 0 and ends blocked, as ADR-010 defines it. The run record gains the blocked record beside it, and the schedule shows the run as blocked.
2. **marvel tells the team's supervisor of the first block per seat per hour,** not of every one.
3. **One exception to the reader's rule.** marvel's session-record reader decodes no message text: "the harness's prose is never decoded, kept or logged" (`internal/panestate/transcript.go`). The follower of section 4 may compare a failed tool result with one fixed sentence, "Permission for this action was denied by the Claude Code auto mode classifier", and keep the category that follows it. Nothing else of the text is decoded, kept or logged.

## 6. How to tell it works

One test per harness: give a seat a task that must call a tool the harness denies. It passes if the run ends, or the seat is marked blocked, inside a time limit, with the reason of section 3 in the record, and the run never hangs. A harness with no feeder for a source reports "not measurable" for it.

## 7. What it does not solve

- **It unblocks nothing.** It records and tells. Answering a question or granting a rule stays with a person or a supervisor.
- **A seat that is refused and carries on.** The refusal is kept, but whether the work was harmed is not known. The 5-minute rule is a guess at "stopped" and will be wrong in both directions.
- **A stall with no refusal,** such as a hung model call or a loop. That is idle detection, a different record.
- **Waiting on a person or another seat** shows only if the seat says so. Director holds that signal today, and whether marvel copies it is not decided here.
- **A refusal the harness does not name.** A sandbox or file-permission error is an ordinary failed command to every harness, and pi has nothing that refuses.
- **New harness versions.** Screen patterns are per version. A seat on a version without one reads "uncovered", so its questions are not seen until a pattern is added.
- **It stays a reading.** A count of refusals is not a pass or fail condition for a check or a merge.

## 8. Not checked

- Codex's declined-command marker and Claude Code's refusal reason, against a live stream.
- Whether Freehand's own session record names a refusal by its command guard.
- Whether 5 minutes is the right quiet time for a refused standing seat.
