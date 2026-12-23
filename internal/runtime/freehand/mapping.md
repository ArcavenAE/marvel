# freehand: event mapping and measured behaviour

Captured 2026-12-23 from freehand-ai **0.1.5** (`freehand --version`), installed
as a tool on macOS (Python 3.13), with `testdata/capture/capture.py`. The model
was a fake server on localhost, so no real key, login or paid call was used, and
every token count in the fixtures is one the fake server invented. The request
bodies hold freehand's own system prompt and tool description (MIT licence,
microsoft/FreeHand).

No parser exists yet. The mapping below is a proposal for it.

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
| `retry` | `reason`, `status`, `wait_s`, `attempt`, `max_retries`, `layer`, `detail`, `retry_at` | none; a diagnostic |
| `compaction_start` | `tokens_before`, `reason` | none; a diagnostic |
| `compaction` | `tokens_before`, `estimated_tokens_after`, `old_items`, `new_items`, `archive` | none; a diagnostic |
| `compaction_failed` | `error` | none; a diagnostic |
| `result` | `status`, `summary`, `session`, `model`, `usage` | `session.ended` |

For the parser:

- **`status` has two types:** a number on `retry`, a string on `result`.
- **No call id.** `tool_start` and `tool_end` carry only the tool's name, so a
  result is paired with its call by order.
- **No turn end.** Nothing marks the end of a turn, so `turn.completed` is not
  emitted.
- **No context level.** No line carries it.
- **A run can end with no `result` line:** an unexpected exception, SIGINT,
  SIGTERM or SIGKILL. The parser must not wait for one.
- `reasoning`, `context_edit` and `transport_fallback` are in freehand's source
  and were not produced by any case here.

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
| SIGTERM (`exit-sigterm`) | killed by signal 15 | no line | no file |

Exit 0 is not success by itself; read `result.status`. The exception was forced
by a stream frame whose data is `[]`; freehand prints a Python traceback on
stderr.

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

The level is `last_context_tokens` in `sessions/<id>/.state/meta.json` (the
latest request's input tokens). `testdata/session/` is one session folder after
two runs: `session.json`, `transcript.json`, `state/meta.json` (on disk
`.state/meta.json`) and the call trace's `trace-requests.jsonl`. The full file
list is in `testdata/results.json` under `session-folder`.

## Hooks

- A `pre_bash` denial is a `tool_end` whose `result` is
  `bash: blocked by hook: <reason>`; the run goes on and can exit 0 (`denial`).
- The hook's **process cwd** is the run's working directory, while the `cwd`
  field on its stdin reads `/app` (`denial.hook-input.jsonl`). A hook must not
  trust that field.
- **An unreadable `config.json` is read as empty, so no hook runs**
  (`broken-config`). The file is read again at each hook lookup. When it stops
  being readable during a run, a command the hook denied earlier runs, the run
  ends `done` with exit 0, and no stream line says the hook stopped.

## Children and the MCP daemon

- A running bash child is killed with freehand on SIGINT and **survives SIGTERM
  and SIGKILL** (`child-*` in `results.json`). bash runs in its own session, so
  stopping the pane's process is not enough to stop its work.
- A persistent MCP server's daemon starts in a new session and outlives the
  command that started it. It was stopped with `{"op":"stop"}` on its socket.
  The socket moves under `TMPDIR` when the path under `FREEHAND_HOME` is long.
- **The privacy-folder deny is not shown either way.** No seat here can start
  `sandbox-exec` (`sandbox-exec: sandbox_apply: Operation not permitted`), so no
  deny could be put on a scratch folder standing in for a protected one, and no
  protected folder was touched. The stand-in used was a restriction the capture
  seat already runs under: it may not execute `/bin/ps`. The MCP server started
  by the daemon got the same refusal (`mcp-daemon` in `results.json`), so a
  restriction on the seat did reach the new session. The deny rules themselves
  were not exercised, so this stays open.

## Credentials

No case left an `auth.json` in the private `FREEHAND_HOME`. The key was passed
by `api_key_env`. A login or a ChatGPT token refresh does write that file, and
neither ran.

## Run conditions

Each case ran under its own scratch `HOME`, `FREEHAND_HOME`, `TMPDIR` and
working directory, from `env -i`, with both proxy variables on a dead localhost
port and `NO_PROXY` for localhost. The fake server answered only with `echo`,
`printf`, `sleep` and writes inside scratch. No run was under `sandbox-exec`,
so nothing but the environment kept a run inside scratch.

## Where this differs from `docs/design/freehand-adapter-v1.md`

That doc was read from source and says so.

- Line 3: SIGTERM ends the process by signal with no status recorded.
- Line 26: after an exception `meta.json` is `running` only if an earlier turn
  wrote it; on the first call there is no file.
