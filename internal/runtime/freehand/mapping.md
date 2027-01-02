# freehand: event mapping and measured behaviour

Captured 2026-12-23 from freehand-ai **0.1.5** (`freehand --version`), installed
as a tool on macOS (Python 3.13), with `testdata/capture/capture.py`. The model
was a fake server on localhost, so no real key, login or paid call was used, and
every token count in the fixtures is one the fake server invented. The time of
day in session ids and timestamps, the UTC offset and the macOS release are
zeroed, and timestamps written as seconds count from midnight UTC of that day.
The request
bodies hold freehand's own system prompt and tool description (MIT licence,
microsoft/FreeHand).

`parser.go` follows the mapping below.

## Stream lines

`freehand -p TASK --json` writes one JSON object per stdout line. Every line of
every `--json` fixture parsed.

| Line `type` | Fields seen | Proposed event |
|---|---|---|
| `session` | `schema`, `id`, `path`, `version`, `resumed` | `session.started`; `id` is the harness session id |
| `model_call` | `turn` | `turn.started` |
| `text` | `delta` | `message.delta` |
| `tool_start` | `name`, `args` | `tool.call` |
| `tool_end` | `name`, `result` | `tool.result` |
| `retry` | `reason`, `status`, `wait_s`, `attempt`, `max_retries`, `layer`, `detail`, `retry_at`, `waiting_for_network` | none; a diagnostic |
| `compaction_start` | `tokens_before`, `reason` | none; a diagnostic |
| `compaction` | `tokens_before`, `estimated_tokens_after`, `old_items`, `new_items`, `archive`, `reason`, `fallback` | none; a diagnostic |
| `compaction_failed` | `error` (from source; no fixture has this line) | none; a diagnostic |
| `result` | `status`, `summary`, `session`, `model`, `usage` | `message.completed` with `summary` when `status` is `done`, then `session.ended` |

For the parser:

- **The level and running totals are read from `meta.json`** under the session
  folder, only when that folder is directly under the seat's own
  `FREEHAND_HOME/sessions`. A new reading emits `turn.completed`, at the next
  `model_call`, at `result` or at the end of the stream. A model with no price
  has `cost_known` false, and its cost stays unknown. It is read only under a
  private home directory.
- **A recorded total never goes down.** Where `result.usage` is higher than the
  last reading, it is taken. It has no cache split, so the cached counts stay
  those of the last reading.
- **`text` is a piece of a reply.** A `done` run's `summary` is the whole
  reply. For another status `summary` is why the run stopped.
- **A `bash` result ends with freehand's own line**, `[exit N, S.Ss]` or
  `[killed after Ns timeout]`, added after the output is cut. A `bash` result
  is OK only when it ends with `[exit 0, ...]`. The denial count goes by the
  denial's start alone.
- **`status` has two types:** a number on `retry`, a string on `result`.
- **No call id.** `tool_start` and `tool_end` carry only the tool's name, so a
  result is paired with its call by order.
- **No turn end.** Nothing marks the end of a turn. `turn.completed` is emitted
  only to carry a `meta.json` reading.
- **No per-turn context level.** `compaction_start` and `compaction` carry
  `tokens_before`, but no line carries the level on every turn.
- **A stale total is marked.** The team total shows as partial when a second
  model call begins with no good reading since the one before, or the run ends
  before the last call's reading came, or the stream ends, at its end or on a
  read error, with no `result` line (`error{kind:"no_result"}`; a read error
  under a cancelled context emits none, while a stop that reaches end of stream
  can still emit one). A `result` line clears the mark only when neither its input nor its output total is below the
  kept one. The number is unchanged. A reader that lags behind the run can mark
  a healthy run until the next reading. A seat forgotten without such a result
  leaves its team partial until the daemon restarts.
- **A run can end with no `result` line:** an unexpected exception, SIGINT,
  SIGTERM or SIGKILL. The parser must not wait for one.
- `reasoning`, `context_edit` and `transport_fallback` are in freehand's source
  and were not produced by any case here. From that source, `reasoning` may come
  often, and `context_edit` carries counts of an edited context.
  `reasoning` is dropped. `context_edit` is dropped. `transport_fallback` is
  reported, and does not make the run's blocked state not measurable. Any type
  the parser does not know is reported as unmapped, one error per line.
- An unknown line also makes the run's blocked state not measurable. This
  includes a new informational line until the adapter explicitly recognizes it
  as unrelated to refusals. Previously observed refusal counts may remain, but
  they do not make the reading complete. A call left unfinished, a `tool_start`
  with no `tool_end`, does the same.

## Exit status

| Case (fixture) | Exit | `result.status` | `meta.json` status |
|---|---|---|---|
| success (`exit-ok`) | 0 | `done` | `done` |
| hook denial (`denial`) | 0 | `done` | `done` |
| context overflow, HTTP 413 (`context-full`) | **0** | `context_full` | `context_full` |
| provider error, HTTP 400 (`exit-provider-error`) | 1 | `error` | `error` |
| usage limit code (`usage-limit`) | 1 | `stopped_usage_limit` | `stopped_usage_limit` |
| exception, first model call (`exception`) | 1 | no line | **no file** |
| exception, second model call (`exception-late`) | 1 | no line | `running` |
| unknown flag (`exit-bad-flag`) | 2 | no line | no file |
| SIGINT (`exit-sigint`) | 130 | no line | `interrupted` |
| SIGTERM (`exit-sigterm`) | killed by signal 15 | no line | no file (first turn; a later turn was not captured) |
| SIGKILL (`child-sigkill`) | killed by signal 9 | no line | no file (first turn; a later turn was not captured) |
| resumed run, success (`usage-resumed`) | 0 | `replied` | `idle` |
| 429 once, then success (`http-429-then-ok`) | 0 | `done` | `done` |
| 429 every time (`http-429-always`) | 1 | `error` | `error` |
| 429, quota code (`http-429-no-retry`) | 1 | `error` | `error` |

Exit 0 is not success by itself; read `result.status`. The exception was forced
by a stream frame whose data is `[]`; freehand prints a Python traceback on
stderr.

## Result statuses

A run succeeded only if it reports `done` on a first run, or `replied` on a
resumed one (`--resume`; its `session` line has `resumed` true). `replied` is
shown by the `usage-resumed` fixture. A caller that never resumes takes only
`done`.

| `result.status` | Success | Exit | Seen in |
|---|---|---|---|
| `done` | yes | 0 | `exit-ok`, `denial`, `usage-first`, `compaction`, `http-429-then-ok`, `broken-config`, `untrusted-folder`, `trusted-folder` |
| `replied` | yes | 0 | `usage-resumed` |
| `context_full` | no | 0 | `context-full` |
| `stopped_max_turns` | no | 0 | from source |
| `stopped_max_cost` | no | 0 | from source |
| `stopped_refusal` | no | 0 | from source |
| `error` | no | 1 | `exit-provider-error`, `http-429-always`, `http-429-no-retry` |
| `stopped_usage_limit` | no | 1 | `usage-limit` |

A status that is not in this table is not success. From source, a resumed run
that finds no credentials also prints an `error` result, and exits 2.

## HTTP 429

- With code `rate_limit_exceeded` and `Retry-After: 0`, one retry then a normal
  run (`http-429-then-ok`); if it keeps coming, 5 retries then `error`, exit 1,
  6 requests in all (`http-429-always`).
- With code `insufficient_quota`, no retry: `error` at once
  (`http-429-no-retry`).

## Usage

`result.usage` is **cumulative for the session**, across resumes
(`usage-first`, `usage-resumed`): the resumed run's totals are the first run's
plus its own one request. It also counts compaction requests. Keep it out of
the level fold. A resumed run that succeeds reports `replied`, not `done`.

| Key | Holds |
|---|---|
| `model_calls` | model requests that were answered, compaction requests included |
| `tool_calls` | tool calls made, ones the hook refused included |
| `input_tokens` | input tokens, cached ones included |
| `cached_tokens` | the part of the input read from cache |
| `cache_write_tokens` | tokens reported as written to cache |
| `output_tokens` | output tokens |
| `cost_usd` | cost; 0.0 in every fixture, since the fake model has no price |

`input_tokens` already includes the cached ones: the last request reports input
1300, cached 1000, and `last_context_tokens` is 1300, not 2300. Only the
OpenAI-style chat route (`openai-chat`) was run; other providers may count
differently.

The level is `last_context_tokens` in `sessions/<id>/.state/meta.json` (the
latest request's input tokens). `testdata/session/` is one session folder after
two runs: `session.json`, `transcript.json`, `state/meta.json` (on disk
`.state/meta.json`) and the call trace's `trace-requests.jsonl`. The full file
list is in `testdata/results.json` under `session-folder`.

## Hooks

- A `pre_bash` denial is a `tool_end` whose `result` is
  `bash: blocked by hook: <reason>`; the run goes on and can exit 0 (`denial`).
  The parser marks such a `bash` result not OK and lists it in `session.ended`
  permission denials. A command can print the same text, so the list is a count
  and not evidence.
- The hook's **process cwd** is the run's working directory, while the `cwd`
  field on its stdin reads `/app` (`denial.hook-input.jsonl`). A hook must not
  trust that field.
- **A `config.json` that is not valid JSON is read as empty, so no hook runs**
  (`broken-config`, which overwrites the file with `{`; a file that cannot be
  opened was not tried). From source, the file is read again at each hook
  lookup. When it stops parsing during a run, a command the hook denied earlier runs, the run
  ends `done` with exit 0, and no stream line says the hook stopped.

## Children and the MCP daemon

- A running bash child is killed with freehand on SIGINT and **survives SIGTERM
  and SIGKILL** (`child-*` in `results.json`). From source, bash runs in its own
  session, so
  stopping the pane's process is not enough to stop its work.
- A persistent MCP server's daemon starts in a new session and outlives the
  command that started it. It was stopped with `{"op":"stop"}` on its socket.
  From source, the socket moves under `TMPDIR` when the path under
  `FREEHAND_HOME` is long.
- **The privacy-folder deny is not shown either way.** No seat here can start
  `sandbox-exec` (`sandbox-exec: sandbox_apply: Operation not permitted`), so no
  deny could be put on a scratch folder standing in for a protected one, and no
  protected folder was touched. The stand-in used was a restriction the capture
  seat already runs under: it may not execute `/bin/ps`. The MCP server started
  by the daemon got the same refusal (`mcp-daemon` in `results.json`), so a
  restriction on the seat did reach the new session. The deny rules themselves
  were not exercised, so this stays open.

## Untrusted folders

A headless run in a work folder with no entry under `projects` in
`config.json` left the folder's `AGENTS.md` and its `.agents/skills` skill out
of the request (`untrusted-folder`). With the folder marked `trusted`, both
were sent (`trusted-folder`). The two runs used the `config.json` and flags the
adapter uses, pointed at the fake server over `openai-chat`. The folder was
not a git repository. `CLAUDE.md`, `.freehand/skills`, slash commands and
interactive runs were not tried.

## Credentials

No case left an `auth.json` in the private `FREEHAND_HOME`. The key was passed
by `api_key_env`. From source, a login or a ChatGPT token refresh does write that
file; neither ran.

## Run conditions

Each case ran under its own scratch `HOME`, `FREEHAND_HOME`, `TMPDIR` and
working directory, from `env -i`, with both proxy variables on a dead localhost
port and `NO_PROXY` for localhost. The fake server answered only with `echo`,
`printf`, `sleep` and writes inside scratch. No run was under `sandbox-exec`,
so nothing but the environment kept a run inside scratch.

## Where this differs from `docs/design/freehand-adapter-v1.md`

That doc was read from source and says so.

- Line 3: SIGTERM in a first turn ends the process by signal with no status
  recorded.
- Line 26: after an exception `meta.json` is `running` only if an earlier turn
  wrote it; on the first call there is no file.
