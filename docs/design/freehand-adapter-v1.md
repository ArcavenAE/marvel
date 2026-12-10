# freehand adapter v1: the adapter kit walked against freehand-ai 0.1.5

- **Status:** proposed, 2026-12-10. Nothing here is built, and no model was called. This is step F1 of the freehand parity plan (bd aae-orc-muqv1, anchor aae-orc-q4bl7).
- **Author seat:** builder, team arcaven-kinu.
- **Reads:** `docs/adapter-kit-checklist.md`, lines 1 to 29, against the installed freehand-ai 0.1.5 source.

## 1. Why

freehand is about to become a marvel harness, and nothing records which adapter-kit lines it meets. The kit says a harness gets an adapter only after a builder ticks every line or records why a line does not apply (checklist, opening paragraph). This doc is that record, so the later steps (F3 posture design, F4 fixtures, F5 the adapter) start from cited answers and name the probe that settles each open one.

## 2. Pin

| Field | Value |
|---|---|
| Package | `freehand-ai` 0.1.5, installed by uv as a tool (`uv-receipt.toml`: `freehand-ai==0.1.5`) |
| Read at | `~/.local/share/uv/tools/freehand-ai/lib/python3.14/site-packages/freehand/`, called `f:` below |
| Wheel | `freehand_ai-0.1.5-py3-none-any.whl`, sha256 `11a1023f73d8fad74734b9d394146d7d37f535961f4dca448632d537637ca06a`, uploaded 2026-12-09T15:21:59Z (PyPI JSON for 0.1.5) |
| Installed files | 85 non-pyc files in `freehand_ai-0.1.5.dist-info/RECORD` were re-hashed and all match. The wheel file itself is not kept on the host, so its sha256 is the published one, not a hash of a local file. |
| Source repository | `microsoft/FreeHand`, tag `v0.1.5` at commit `50ffa8842478ff61982d1b2b543fe8486412566c` (GitHub tags API, read 2026-12-10). That the wheel was built from that commit is not shown. |
| Commands run against freehand | `freehand --version` (prints `freehand 0.1.5`) and `freehand --help`. Nothing else was run. |
| marvel (`m:`) | `33ecef3ef0d1b8ee5927e342bc80acf8c8007a44`, origin/main on 2026-12-10 |

A fact read from source and not from a run is claimed until a run shows it (checklist line 2). The answer column below uses three words: `yes` (the line is met or can be met, shown at the cite), `no` (it is not met, with the reason), and `UNCHECKED` (with the probe that will settle it).

## 3. What freehand is, in the facts the lines need

- **Invocation.** `freehand -p TASK` runs headless and `-p -` reads the task from stdin. `--json` with `-p` prints one JSON event per line on stdout. `--resume [ID]`, `-c` and `--fork` resume or copy a session. `freehand acp` and `freehand web` are other surfaces. `f:cli.py:569-631` (`run_print`), `f:cli.py:1193-1371` (`main`).
- **Events.** The headless JSON stream is `session`, `text`, `reasoning`, `model_call`, `tool_start`, `tool_end`, `context_edit`, `retry`, `transport_fallback`, `compaction_start`, `compaction`, `compaction_failed`, then `result`. `JSON_SCHEMA = 1`. `f:ui.py:3254-3340`.
- **One tool.** The model's only tool is `bash`, run as `bash -lc` with stdin from `/dev/null`, in a new session, in `cfg.workdir`. `f:runtime/agent.py:273-321`, `:1492-1526`.
- **No sandbox and no permission mode.** The trust prompt says so ("Freehand has no sandbox", `f:cli.py:561-562`). The one guard is the `pre_bash` hook from the person's `config.json`. `f:hooks.py:1-113`.
- **One home.** Everything is under `$FREEHAND_HOME` (default `~/.freehand`): `config.json`, `auth.json`, `AGENTS.md`, `skills/`, `commands/`, `sessions/<id>/`, `trace/<id>/`, `models.json`, `workspaces/`. `f:runtime/auth.py:67-77`, `f:session.py:147-156`, `:571-596`.

## 4. The walk

Lines are grouped as in the checklist. Each answer line starts with its checklist number.

### Pin and sources

1. **Pin.** `no`. The pin is an exact release (0.1.5), its wheel sha256 and the repository tag commit, all in section 2, so the exact-release half is met. The re-check half is not: the plan names 2026-12-17 and the architect seat as the re-checker, and no re-check has been done. Whether the wheel was built from tag `v0.1.5` is `UNCHECKED`; probe: unzip the wheel in a scratch directory and diff its `freehand/` tree against `git archive v0.1.5` of the repository.
2. **Levers from source.** `yes` for this doc: every answer below cites installed source at 0.1.5. The disagreement check against the vendor's docs is `UNCHECKED`: the README and usage text were not read, only `--help`. Probe: read the README and `docs/` at tag `v0.1.5` and note each place they differ from the cites here, before F4.

### Exit status and denial

3. **Exit codes.** `yes`, from source, with no run. The codes freehand returns are 0, 1, 2 and 130. Exit 0 covers status `done` and also `stopped_max_turns`, `stopped_max_cost` and `stopped_refusal`; exit 1 covers status `error` and `stopped_usage_limit`; exit 2 covers no task, no credentials, a session that is not found, a broken `config.json` and a bad flag combination; exit 130 is a keyboard interrupt in `run_headless`. `f:ui.py:3325-3331`, `f:runtime/agent.py:1640`, `:1694-1697`, `:1768`, `:1791`, `f:cli.py:576-585`, `:1193-1371`. One code covers several reasons, and what tells them apart is the `status` and `summary` in the final `result` event for 0 and 1, and the stderr text for 2. No signal handler for SIGTERM or SIGHUP exists in `f:cli.py`, `f:ui.py` or `f:runtime/agent.py`, so a seat stopped by marvel exits with the interpreter's default, which is `UNCHECKED`; probe: send SIGTERM to a headless run under F4 and record the status.
4. **Exit status measured.** `no`. Success, a denied tool, approval needed in headless, a provider error and the turn cap were not measured, because no model call was allowed. There is no approval prompt to measure (line 6). Probe: F4 (aae-orc-v2xqv) runs each of the five cases under the F3 sandbox and records the exit code and the last stream line.
5. **Denial recorded.** `yes` for a hook denial, `UNCHECKED` for a run. A `pre_bash` denial returns `bash: blocked by hook: <reason>` to the model as the tool result and the run goes on, so a denied call does not end the run (`f:runtime/agent.py:1509-1514`). A sandbox denial is the operating system's error inside the same tool result. The run's exit is 0 unless the model stops, so exit 0 must be read against `result.status` and the `tool_end` lines before a run is called clean. Probe: F4 fixture with a denying hook and one with a sandbox-denied write.

### Posture

6. **Headless permission mode.** `no`. freehand has no mode lever, so none can be set. A bash call in headless is never prompted: every command runs (`f:runtime/agent.py:1492-1526`). Auto-allow branches: all of them, since no check exists to raise a prompt. Silent posture rewrites: none found in source. One silent change of a different kind exists: in a folder not marked trusted, `AGENTS.md`, `CLAUDE.md` and project skills are left out of the context, and headless only prints a notice to stderr (`UNTRUSTED_HEADLESS`, `f:cli.py:606`, `f:session.py:949-957`, `:584-589`).
7. **Unattended posture.** `no`. freehand is neither fail-closed nor sandboxed on its own. The only deny list is the `pre_bash` hook, which sees the whole command string and so can constrain a shell argument, but it is advisory: it is read from `config.json`, and the model can run code that the hook's string match does not recognise. Containment has to come from marvel's `sandbox_profile` (line 25).
8. **Posture fault path.** `no`. There is no freehand adapter, so a posture fault today would fall to `generic`. The adapter must refuse through a refusal stub that exits 78, as `m:internal/runtime/goose.go:236-246` and `m:internal/runtime/claude.go:283` do, and never through a `Prepare` error, which launches the raw command (`m:internal/session/manager.go:995-999` as the checklist cites it). Whether the bootstrap refusal path (`docs/design/seat-bootstrap.md` section 5b) exists yet is `UNCHECKED`; probe: grep `seat-bootstrap.md` and `internal/` for the K1 landing before F5.
9. **Posture read back.** `no` for a permission mode, since none exists. Two resolved levers are written at session creation to `$FREEHAND_HOME/sessions/<id>/config.json`: `project_instructions` and `shell_environment_policy` (`f:session.py:584-592`). Whether they are rewritten after launch is `UNCHECKED`; probe: read that file at the start and the end of one F4 run.
10. **Env precedence.** `UNCHECKED`, because no adapter sets a key yet. The keys that will matter are `FREEHAND_HOME` (adapter-wins, absolute only, line 19) and `FREEHAND_SESSION` (set by freehand itself for each bash call, `f:runtime/agent.py:1509`). A key the deny list depends on does not exist, because the deny list is a config file and not an env value. Probe: the F5 adapter test that merges a conflicting role value for `FREEHAND_HOME` and shows it refused.
24. **Degraded launch.** `yes`. freehand has no degraded mode that skips or denies tools, so nothing exits 0 in one. The constraint for F5: the adapter never seeds an allow-nothing `pre_bash` hook as a fallback, since a run under it would still exit 0.
25. **Containment.** `yes`, as a rule the adapter must keep. The permission list is not containment, because the single `bash` tool is unrestricted (`f:runtime/agent.py:273-321`) and freehand states it has no sandbox of its own. Containment is marvel's `sandbox_profile` wrap, which applies to whatever command the adapter builds (`m:internal/session/manager.go:1596-1606`). That wrap cannot be shown to hold for the freehand process and its children until F4 runs a write-denied probe, which is `UNCHECKED`.
29. **Reserved refusal code.** `yes`. marvel's refusal code is 78. No literal `78` and no `sys.exit` other than `sys.exit(main())` and one `sys.exit(1)` in `f:acp_mcp.py:332` exists in the freehand source, and freehand's own returns are 0, 1, 2 and 130 (line 3), so it never returns 78 on its own. Probe, at each version bump: `grep -rnE "\b78\b|sys\.exit|os\._exit"` over the installed tree.

### Launch and stream

11. **Stdin.** `yes`. A task is read from stdin only for `-p -` (`f:cli.py:576-577`), and the bash tool already starts its children with `stdin=subprocess.DEVNULL` (`f:runtime/agent.py:1519-1521`). The adapter passes the task as the `-p` argument and redirects the process's own stdin from `/dev/null`. Probe: one F4 run with stdin closed.
12. **Stdout holds only machine lines.** `yes` from source, `UNCHECKED` live. In `--json` mode the renderer writes only `JsonEvents.emit` lines to stdout (`f:ui.py:3262-3264`), the human console is on stderr (`f:cli.py:593`), and the closing summary is not printed in JSON mode (`f:ui.py:3336-3340`). Probe: F4 parses every stdout line of one `--json` run as JSON.
13. **Parser mapping and fixtures.** `no`. No `mapping.md` and no live fixture exist. The vendor lines the parser would map: `session` as the first line (carries `version` and `id`) and `result` as the terminal line, which may map to `session.ended`. No lifecycle event is invented. Probe: F4 writes `mapping.md` at 0.1.5 with fixtures.
14. **Usage classes.** `yes` in source, with the two-request fixture `UNCHECKED`. The terminal `result` event's `usage` (`model_calls`, `tool_calls`, `input_tokens`, `cached_tokens`, `cache_write_tokens`, `output_tokens`, `cost_usd`) is read from the session's `meta` (`f:ui.py:3336-3339`). Those counters are cumulative: `input_tokens` is incremented on each model call (`f:runtime/agent.py:1374`), `.state/meta.json` is rewritten each turn (`:1067-1069`) and reloaded on resume (`:1076`), so a resumed session carries its earlier totals. The level is a separate field, `last_context_tokens`, set to the latest request's input (`:1380`). The terminal event is therefore cumulative and stays out of the level fold. Probe: F4 resumes one session across two `-p` calls and records both `result.usage` blocks, to confirm the second includes the first.
26. **Failure reason survives the reap.** `yes` in source, with the bound and the credential scan owed to the adapter. The final status and summary are written to `$FREEHAND_HOME/sessions/<id>/.state/meta.json` (`finish_summary`, `status`: `f:runtime/agent.py:1600-1602`, `:1665-1666`), and a crash of the agent's own process writes `.state/last_error.txt` (`f:runtime/agent.py:1873-1880`). The text is not bounded or scanned for credential shapes by freehand, and the error body of a failed model call goes into the call trace as the whole body (`f:runtime/calltrace.py:11`). marvel must read the file before the home is reclaimed, bound it and scan it. marvel's own capture of a seat that dies at once is in `m` at #1705. Probe: F4 reads a failing run's `meta.json` after the pane is gone.

### Context

15. **ContextAt producer.** `no`. No stream line carries the context level, so as things stand a freehand seat has no producer and reads quiet, as a spend-only seat does (checklist line 15). The `model_call` event has only `turn` (`f:ui.py:3271-3272`). The level exists as `last_context_tokens` in `.state/meta.json`, refreshed each turn (line 14), and per request in the call trace (line 23). A candidate producer, for F8: read `meta.json` and stamp `ContextAt` when `last_context_tokens` changes.
16. **Harness-owned store.** `no`. The store is plain JSON under the session directory (`transcript.json`, `.state/meta.json`, `session.json`, `config.json`), not a database. Only `meta.json` carries a version, and that is the freehand release (`"version": VERSION`, `f:runtime/agent.py:729`); no schema number guards `transcript.json` or `session.json`. The row-selection bound is the session id from the first `session` event, since freehand mints one session directory per `-p` run and marvel gives each seat its own home. An unknown version cannot be refused today. Probe: F8 pins `meta.version` and refuses a mismatch, opening the files read-only.
17. **Window env.** `no` as an env value: freehand reads no context-window variable (the environment reads in source are `FREEHAND_*`, `SHELL`, `EDITOR`, `VISUAL`, `SSH_*`, `WAYLAND_DISPLAY` and Google credential paths). The lever is a config key: `context_window` is in `USER_SETTINGS` (`f:session.py:46-50`) and per-session `config.json`. The adapter would project `runtime.context_window` into the seeded `config.json`. `UNCHECKED` whether a seeded value wins over the models catalog; probe: the F5 test that seeds a window and reads the resolved session config.
23. **Per-request level channel.** `yes` in source: `last_context_tokens` in `$FREEHAND_HOME/sessions/<id>/.state/meta.json` (latest request, `f:runtime/agent.py:1380`), and the call trace, `requests.jsonl` under `$FREEHAND_HOME/trace/<id>/`, whose `response` lines carry `usage` per request (`f:runtime/calltrace.py:5-12`, `:40`). Neither is in the stream. The field names inside the trace `usage` are `UNCHECKED`; probe: F4 reads `meta.json` and one trace after two requests.

### Identity and home

18. **SessionIDAssigner.** `no`. freehand mints its own id (`YYYYMMDD-HHMMSS-<6 hex>`, `f:session.py:573`) and accepts no caller value. `--resume` takes an id prefix of an existing session, which marvel does not use (goose doc row M4 applies the same way). The adapter declines. The id is learned from the `session` event.
19. **Private home.** `yes` in source, `UNCHECKED` in a run. One lever, `FREEHAND_HOME`, moves config, credentials, sessions, traces, the models cache, the user instructions, skills and commands (`f:runtime/auth.py:67-77`, `f:session.py:993-995`, `f:usercommands.py:33`). It is not refused when relative: `Path(os.environ.get("FREEHAND_HOME") or ...)` accepts any value, so marvel must refuse a relative or empty one. State the lever does not move: Google credentials read from the operator's account (`GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_CONFIG`, `f:runtime/auth.py:467-491`), a Copilot sign-in kept in the system keychain unless `--allow-plaintext` (`f:cli.py:222-262`), and `freehand stats`, which reads Codex and Claude Code logs from the operator's home (`f:stats.py`). The seat uses none of these. Probe: F4 runs under a write-denied profile with a before and after hash of the operator's home, and a check that a second seat's home does not share a session directory.
28. **Auto-loaded files.** `yes`, listed. From the git root down to the working directory, the first of `AGENTS.md` or `CLAUDE.md` in each directory is loaded, and only in a folder marked `trusted` in `config.json` `projects` (`f:session.py:54`, `:966-977`, `:949-957`). Skills come from `$FREEHAND_HOME/skills` and, when trusted, from `.agents/skills` and `.freehand/skills` at the git root and the working directory (`f:session.py:1020-1026`). Slash-command files come from `$FREEHAND_HOME/commands` and `.freehand/commands` of a trusted folder (`f:usercommands.py:1-8`). `$FREEHAND_HOME/AGENTS.md` loads for every session. No `.env` loading exists in the source (a grep for `dotenv` and `.env` finds none). The check of a seat's workdir for these files is `UNCHECKED`; probe: the F5 launch check lists them for the seat's workdir.

### Credentials and telemetry

20. **No provider credential in launch material.** `UNCHECKED`, blocked by operator question Q3 (which credential a freehand seat uses). Two facts bear on it. `--api-key-env NAME` names an environment variable whose value freehand reads (`f:runtime/providers.py:1798-1805`), so a brokered key can arrive by env, and that puts the key in the process's env. And `auth.json` holds the ChatGPT sign-in with its refresh token (`f:runtime/auth.py:8`, `:132-156`): a seat's private home must not get a copy of it (ADR-009). Separately, the bash tool inherits the whole environment by default (`inherit: all`, `ignore_default_excludes: true`), so a key in the process's env reaches the model's shell and its command output (`f:runtime/shellenv.py:1-37`). The adapter seeds a `shell_environment_policy` that excludes `*KEY*`, `*SECRET*` and `*TOKEN*`, and that seeding is part of line 20.
21. **Telemetry off.** `yes` in source for a headless run, `UNCHECKED` on the wire. No telemetry or analytics export exists in the freehand source (a grep for `opentelemetry`, `telemetry`, `analytics`, `sentry` and `statsig` finds none in `freehand/`; `opentelemetry` appears only among the installed packages). Two catalog and upgrade fetches (`freehand models --sync` to models.dev, `f:session.py:32`, and `freehand update`) run only when a person types them. Background model calls on the harness's own account: session titles (`f:session.py:785-822`) and next-message suggestions (`f:suggestions.py`) run from the interactive and web interfaces (`f:ui.py:2046-2048`, `f:control.py:343`, `:597`), and `run_headless` calls neither. Compaction is a model call inside a run (`f:runtime/agent.py:1384-1399`, `:1390-1483`) and stays on. Probe: F4 runs one headless task under a sandbox profile that logs outbound connects and lists every host.

### Registration

22. **Registered, matrix regenerated.** `no`. No freehand adapter exists, and a `git grep -il freehand` at `m` finds nothing. freehand falls back to the `generic` adapter. Registration and `go test ./internal/runtime -run TestFeatureMatrix -args -update-matrix` belong to F5 (aae-orc-edtct), with a cited cell for each new row.
27. **Optional interfaces.** `no` for all today, since no adapter exists. The intended F5 answers, each to be asserted in the adapter's `init`:

    | Interface | F5 intent | Why |
    |---|---|---|
    | `StreamCapable` | yes | the `--json` events (line 12) |
    | `SessionHomeAssigner` | yes | `FREEHAND_HOME`, absolute (line 19) |
    | `SessionIDAssigner` | no | freehand mints its id (line 18) |
    | `StatuslineFeeder` | no | no statusline feed exists in source |
    | `ComposerCapable` | no | headless first; no composer reader for its TUI |
    | `ForegroundRule` | UNCHECKED | not measured; probe: read the process name of a live run under F4 |
    | `TokenFileCapable` | no | freehand publishes no token file |
    | `HandoffToolOfferer` | no | no tool offer; the seat writes its handoff with bash |
    | `ProjectionFor` | false | no settings-path flag; `config.json` is seeded into the home |

## 5. What stays open, in order

- **Needs the operator** (parity plan Q3 and Q4): line 20 (which credential), and which roles may run a harness with no permission mode. Lines 4, 5, 10, 12, 14, 19, 21 and 25 need runs, so they wait on F3 (aae-orc-5h7qm) and F4 (aae-orc-v2xqv).
- **Needs a probe that calls no model:** lines 1, 2, 8, 17, 28 and 29 can be settled by reading and diffing, and are listed with their probes above.
- **Not covered here:** how director-mcp reaches a freehand seat (F2, aae-orc-uqigt), the metering design (F8) and the cast wrapper (F6).

## 6. Re-check

This doc is valid until 2026-12-17. The architect seat re-checks it then, since freehand is alpha and moved from 0.1.0 on 2026-12-02 to 0.1.5 on 2026-12-09. A version bump reruns the cites with the commands in lines 29 and 1.

Refs: aae-orc-muqv1, aae-orc-q4bl7
