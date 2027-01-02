# vsdd probe T2: transcript ledger reader and cost meter

Probe-local scripts for the vsdd-factory marvel-team probe
(`../probe-vsdd-factory-as-marvel-team.md`, sections 10 and 11). Ticket
aae-orc-ou94x. Nothing here is part of marvel's build, and nothing here is
critic code (the operator ruled probe-local scripts only). Standard library Python only; no network; the
scripts write nothing.

| file | job |
|---|---|
| `ledger.py` | reads a run's main and subagent transcripts, drops streaming repeats by `message.id`, and prints the section 10 outputs 1 to 8 |
| `meter.py` | prices the ledger from `prices.json`, adds OTEL-only sources (the permission classifier, since the probe runs in auto mode, R4) as their own rows, and reconciles with OTEL `api_request` events |
| `prices.json` | the frozen price table from section 11 |
| `otlp_events.py` | turns the collector's OTLP/HTTP JSON posts, one file each, into the OTEL lines `meter.py` reads |
| `test_ledger.py`, `test_meter.py`, `test_otlp_events.py` | the tests, with the fixture test: hand-counted totals read back exactly (brief M3b) |
| `fixtures/` | a small run (`run/`), its OTEL events (`otel.jsonl`) and the hand count (`fixtures/README.md`) |

## Run

```sh
python3 -I -B -m unittest discover -s _kos/probes/vsdd-probe-t2 -p 'test_*.py'
python3 -I -B _kos/probes/vsdd-probe-t2/ledger.py RUN_DIR
python3 -I -B _kos/probes/vsdd-probe-t2/otlp_events.py POSTS_DIR > OTEL.jsonl
python3 -I -B _kos/probes/vsdd-probe-t2/meter.py cost RUN_DIR --otel OTEL.jsonl
python3 -I -B _kos/probes/vsdd-probe-t2/meter.py reconcile RUN_DIR --otel OTEL.jsonl
```

## Fail closed

`meter.py cost` prices a run only when its checks on the files it is given
pass. Otherwise it
prints no cost, writes each cause to stderr as `refused: <cause>: <detail>`
and exits 4 (`reconcile` exits 1 on a failed comparison). The causes:

| cause | when |
|---|---|
| `no_requests` | no transcript request was read |
| `unmeasured_seat` | any seat has `transcript: null` |
| `seat_no_requests` | a measured seat has no requests |
| `bad_lines` | any transcript line was not JSON (any at all, so a cut file never prices) |
| `bad_otel` | an OTEL line was not JSON |
| `otel_bad_model` | an OTEL event's model is not a string |
| `transcript_bad_model` | a transcript record's model is not a string |
| `transcript_bad_usage` | a record's usage is not an object, a token count is not a number (NaN and infinity included), or one is negative (a `<synthetic>` record: any number anywhere in it) |
| `otel_bad_tokens` | an OTEL token count is not a number (NaN and infinity included), or is negative |
| `conflicting_duplicates` | two copies of one message have different usage or a different model |
| `no_otel_events` | the OTEL file has no `api_request` event |
| `unpriced_model` | a transcript or OTEL model has no price in `prices.json` |
| `undeclared_otel_source` | an OTEL source is in neither `source_map` group nor `otel_only` |
| `reconcile_failed` | transcript and OTEL totals differ by more than `--pct` (default 1) in any class, or both sides are empty |
| `unreadable_input` | a named file is missing or `run.json` is not JSON |

`<synthetic>` marks a record Claude Code wrote itself, such as for a failed
request. Each is judged by itself. It is left out of the price check only when
its usage has the four token fields and no number anywhere in it is above zero;
otherwise it is `unpriced_model`. `cost.synthetic_left_out` counts the records
left out, and `cost.seats_all_left_out` names each measured seat whose requests
were all left out; such a seat is priced at zero. A run with only such records
is refused (`reconcile_failed`). The OTEL comparison remains the cross-check: a
charge that neither the transcripts nor OTEL saw would be missed.

A misnamed main-thread source lands under `undeclared_otel_source` and
`reconcile_failed`, not in the total. `cost` also prints what it assumed:
unsplit writes at the 5-minute rate (an underprice in the defaults cell),
OTEL-only creation tokens at the 5-minute rate with a per-row
`usd_if_creation_was_1h` beside it, and that the 1-hour pin is checked on
transcript writes only.

## OTEL input

`otlp_events.py` reads every file in the directory and prints one line per
`api_request` log record. The converter parses complete files and emits only
the listed fields. It retains recognized API-request records, including
repeats; supported non-billing records are skipped. Session and timestamp are
retained for inspection but are not used by the meter to bind events to a run.
Completeness and run membership require separate verified collection evidence.

It exits 4 and prints no event when a file is not complete JSON or not an OTLP
post, a record list is missing, a JSON key appears twice, an attribute it
reads appears twice or has more than one value, a record has no readable event
name or has token counts and no `api_request` mark, its two marks disagree, an
`api_request` record lacks the model, the `query_source` or a token count, a
logs post holds no log record, a session id and `request_id` repeat with
another model or count, or there is nothing to price. Counts of files,
records, events, sessions and each `query_source` go to stderr.

A repeated request is counted again. It is reported when the same session id
and `request_id` come twice, or, without a `request_id`, when the record is an
exact copy; other repeats are not seen.

OTLP allows an empty list to be left out. A logs post that holds no record is
refused, and so is a resource without a `scopeLogs` key or a scope without a
`logRecords` key.

One run's files in the folder, collector stopped first; check the converter's
exit status before you use its output; the meter cannot tell a missing or
foreign post of an `otel_only` source.

The attribute names come from the Claude Code monitoring documentation. They
have not been checked against a file the probe's collector wrote.

## run.json

```json
{
  "pinned_version": "2.1.283",
  "sharing_ceiling": 1000,
  "await_tools": ["await"],
  "await_pattern": "optional regex for a Bash call that is the await shim",
  "seats": [
    {"name": "orch", "kind": "orchestrator", "role": "vsdd-orchestrator", "transcript": "orch.jsonl"},
    {"name": "sup", "kind": "supervisor", "role": "supervisor", "transcript": null}
  ],
  "phases": [{"phase": "p3", "from": "<RFC3339>", "to": "<RFC3339>"}],
  "waves": [{"wave": "c1-w1", "first_dispatch": "<RFC3339>", "last_terminal": "<RFC3339>"}],
  "source_map": {"main": ["<OTEL query_source>"], "subagent": ["<OTEL query_source>"]},
  "otel_only": ["<OTEL query_source with no transcript, such as the permission classifier>"]
}
```

A seat's subagents are read from `<transcript minus .jsonl>/subagents/`, each
with its `.meta.json` for the `agentType`. A seat with `transcript: null` is
reported `unmeasured`, never as zero. A seat's totals include its subagents.

## Choices made where the brief leaves room

These are readings, not rulings. Each is a line in `ledger.py` or `meter.py`.

- **Cache death.** The prior request's TTL is 1 hour when it wrote 1-hour
  tokens, else 5 minutes when it wrote any, carried from the last write. A
  death needs a gap over that TTL and a write of at least half the previous
  request's prompt (input plus read plus write). Undetermined rows are
  skipped. A death is usually also a cold start; both are counted.
- **Concurrent cold write.** A spawn whose first request is cold and whose
  first transcript record is later than a same-role sibling's first record
  and earlier than that sibling's first response. "Starts" is the first
  record in the spawn's transcript, because the transcript carries no request
  start time.
- **Hub wait.** The orchestrator seat's own requests (not its subagents)
  with a timestamp from a wave's first dispatch to its last terminal state,
  inclusive; turns whose tool calls are all `await` (by tool name, or a Bash
  command matching `await_pattern`); and their union by `message.id`.
- **Dedupe.** The first copy of a `message.id` is kept. Copies whose usage or model
  differs are counted (`conflicting_duplicates`; `meter.py cost` refuses any),
  and tool calls from every
  copy are merged, since one API message can span several transcript records.
- **A write with no 5-minute/1-hour split** is kept as 5-minute and listed
  under `unsplit_writes`.
- **A split that does not add up to the write total.** One that adds up to more is kept as
  recorded. One that adds up to less has the 5-minute count filled from the total and is listed
  under `unsplit_writes`.
- **Token counts** must be whole numbers from 0 to 1,000,000,000. A fraction, a float or a larger
  number refuses the run by name, in a transcript or in OTEL.
- **OTEL-only pricing.** The flat format keeps no write split, so creation tokens are
  priced at the 5-minute rate.
- **Reconcile.** Per class (input, creation, read, output), main thread and
  subagent groups, `|a - b| <= max(a, b) * pct / 100`. Transcripts carry no
  `query_source`, so `source_map` says which OTEL sources are main-thread and
  subagent requests. Any other source is reported as its own row.

## Not done here

- **Reconciling one smoke run with OTEL.** It runs on the probe host and
  waits on a smoke run. Convert the collector's files with `otlp_events.py`,
  then run `meter.py reconcile`. The real `query_source` names for the
  classifier and the `source_map` are unknown until a smoke run shows them;
  the fixture uses placeholders.
- **The result-line cross-check** (section 11, 1% per class against the
  headless result line) waits on smoke check S13, which decides whether
  subagent tokens appear there at all.
- **Phase, wave and seat-to-key joins** come from `run.json`, which the
  probe operator writes per run. Nothing here derives them from marvel.
