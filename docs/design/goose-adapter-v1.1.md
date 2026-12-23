# goose adapter v1.1: what the first live run changes

- **Status:** proposed, 2026-10-31. Nothing here is built. It revises `goose-adapter-v1.md`; every
  section not named below stands as written there.
- **Author seat:** architect, team arcaven.
- **Pins:** marvel main fa228925; goose v1.57.0, verified by sha256 and release attestation.
- **Evidence:** the arm 2 run on mokuzai. Ollama 0.34.2 with qwen3:0.6b (Q4_K_M, context 4096) and
  qwen3:8b (Q4_K_M), inside the arm 2 sandbox-exec profile. That profile allows the network only to
  localhost port 11434 and keeps the bus port denies; its 11 controls passed.
- **Bedrock evidence (section 2a):** two launches of goose 1.59.1 against Amazon Bedrock, 2026-11-15,
  inside a sandbox-exec profile that allowed the network only to localhost and reached Bedrock only
  through a single-port CONNECT proxy; its write and network controls passed.

## 1. Why

v1 was written from goose source before anyone ran goose. The first live run shows three places
where a seat built to v1 would be wrong:
- Nothing measured bounds a stream: one run streamed for 27m49s.
- The fail-closed `approve` posture cannot run headless.
- A denied tool can end in exit 0, with the model saying the command ran.

Each one turns into a seat that hangs, never starts, or reports work it did not do. This revision
fixes the adapter's rules for all three before ticket C is built.

## 2. Facts from the run (goose v1.57.0)

| # | fact | arm 2 |
|---|---|---|
| L1 | `goose run --output-format stream-json` writes one line per chunk, and one `complete` event per run with totals | all runs |
| L2 | per-request usage appears only in the sessions table, never in the stream (G3 confirmed) | all runs |
| L3 | each launch makes a new session row, and nothing resumes | all runs |
| L4 | total stream time is not bounded: a run streamed for 27m49s. The chunks were steady, with a largest gap of 1 s; no gap over 30 s was seen, so idle and first-byte behavior are untested. No goose config key, env var or flag sets a stream timeout | R10, qwen3:8b, 15,976 output tokens |
| L5 | headless `approve` that meets a tool not in `permission.yaml` exits 1 with no `complete` line and no hang, with "Tool approval required in non-interactive mode with GooseMode::approve ... Use GooseMode::Auto for headless sessions" | R2 |
| L5b | headless `approve` ran to `complete` when the only tool the model asked for was under `never_allow`: the call was declined without a prompt (L6) | R3 |
| L6 | under `GOOSE_MODE=approve`, a `never_allow` shell call was refused as a tool result, the run exited 0, and the model then said "echo p3 has been executed successfully". The refusal has no type of its own (section 3, C4) | R3, qwen3:0.6b, `max_turns` 4 |
| L7 | 4,096 tokens is the practical context ceiling for the small models, as served: arm 2 ran Ollama with a 4,096-token serving context (the evidence line), so the figure belongs to that serving setting, not to the model | qwen3:0.6b |
| L8 | a tool call into a stdio extension has its own timeout, 300 s by default; `--with-extension` fixes it at 300 s. That fits a seat's 120 s bus wait (director-mcp `wait_for_message`, timeout 120) blocking inside one tool call. By source, not measured: no arm 2 run made a long-blocking extension call | goose source, read by the research seat |

Settled from the run's records (relayed 2026-10-31): R3 ran under `approve`, not `auto`, with
`never_allow` holding `shell` and `extensionmanager__manage_extensions`, as the earlier brief
expected. The 120 s in earlier notes is the seat's bus wait inside a tool call (L8), not a goose
stream timeout; nothing in goose bounds a model stream (L4). The model stream (L4) and the
extension tool-call timeout (L8) are separate timers.

Pending, one measurement: a stub stdio extension whose tool blocks for 120 s, run headless, to
show that a 120 s bus wait returns inside the 300 s extension timeout (L8).

## 2a. Facts from the Bedrock run (goose 1.59.1)

The arm 2 run used goose 1.57.0 and Ollama. This run used goose 1.59.1 (the Homebrew formula
`block-goose-cli`) with provider `aws_bedrock` in `us-east-1`, model
`us.anthropic.claude-haiku-4-5-20251001-v1:0`. goose 1.59.1 lists no Bedrock Haiku 4.5 id of its own
(its Bedrock default is Sonnet 4.5), so that id was supplied. The long-term Bedrock key came from the
operator's keychain and was passed in goose's process environment only, as `AWS_BEARER_TOKEN_BEDROCK`
(read from goose source at v1.59.1, `crates/goose/src/providers/bedrock.rs`). This was a one-run
exception for the measurement; the adapter's credential rule in goose-adapter-v1.md section 6 is
unchanged. Two measured launches:
B-1 ("Reply with the single word ready.") and B-2 ("Run the shell command: echo b2. Then say done.").
Both exited 0 with empty stderr. Two launches are a sample, not a bound.

| # | fact | run |
|---|---|---|
| B1 | The stream and `complete` match Ollama's envelope: `message` lines with `content` items, and one `complete` per run with `total_tokens`, `input_tokens`, `output_tokens`, `cache_read_input_tokens` and `cache_write_input_tokens`. Shared with arm 2, so not Bedrock-specific: every assistant `message` carries `metadata.inference` (`provider`, `requestedModel`) and `metadata.operations.llm.advertised_tools`, and arm 2's `toolResponse` lines already have `msg_` ids. Differences seen: assistant message ids are `msg_<uuid>` (Ollama: `chatcmpl-N`), tool ids are `tooluse_...` (Ollama: `call_...`), and `complete` carries `cost_usd`. The comparison crosses goose versions (1.57.0 for arm 2, 1.59.1 here), so a difference may come from the provider or from the version. Usage appears only on `complete`, never on a `message` line. Cache read and write were 0 in both runs (`BEDROCK_ENABLE_CACHING` was not set). B-1's "ready" arrived as one line and B-2's "Done." as two chunks under one message id | B-1, B-2 |
| B2 | `cost_usd` on `complete` is filled for Bedrock: 0.0025718 for B-1 (2,318 input, 4 output tokens) and 0.0055121 for B-2 (4,716 input, 59 output). Neither figure was checked against Bedrock pricing | B-1, B-2 |
| B3 | goose works through a single-port CONNECT proxy: the proxy allowed `bedrock-runtime.us-east-1.amazonaws.com:443` and both launches completed. goose also dials `models.dev:443` on every launch; the proxy refused it, goose tolerated the refusal, and stderr stayed empty | B-1, B-2 |
| B4 | goose runs under a private `GOOSE_PATH_ROOT` set to an absolute scratch path, authenticating with the key from its environment; it created its config, data and state directories under that root and nothing else was observed outside scratch. The profile denied writes outside scratch and its denied-write log was not read, so whether goose tried to write elsewhere is not known; the write limit rests on the controls. `AWS_REGION` was set in both launches; goose's bearer-token path needs a region (from goose's source; no launch ran without it). goose's own keyring was not consulted for the key | B-1, B-2 |

The first attempt at B-1 exited 97 before goose started: the keychain lookup for the key failed under the scratch home, which hides the login keychain. It is not one of the two measured launches; B-1 was rerun with the lookup given the keychain path. B-2's order was `toolRequest`, `toolResponse`, text, text, `complete`, with no `error` line.

Not measured: the K1 case (an existing goose keyring entry for the provider key); reach to Bedrock by any control (no control dialled Bedrock; reach is shown only by the launches themselves); the setting that pointed goose at the proxy (not recorded); any Bedrock model other than the one above; a stream idle or
first-byte gap.

## 3. Changes to v1

**C1. Posture (replaces v1 section 4, "Postures").**
- The headless posture is `GOOSE_MODE=auto`, and it is allowed only inside the sandbox profile.
- `approve` and `smart_approve` on a headless role are posture faults (`approve-headless`,
  `smart-approve-headless`), because both fail there (L5).
- `auto` with no sandbox in force is a posture fault (`auto-unsandboxed`). Section 6,
  decision 2, says what counts as a sandbox.
- All three take v1's refusal stub (exit 78), never a launch.
- A headless role that carries a deny list, as R3's `never_allow` on `shell` did, is refused
  under both postures: under `approve` as `approve-headless`, under `auto` as v1's
  `auto-with-deny-list`. This is intended. `auto` does not read the list (G6), so no headless
  goose seat relies on one; its containment is the sandbox (section 6, decision 2).
- v1's fail-closed allowlist posture stays for interactive roles only. The rule never to degrade
  to `chat` stands.

**C2. No resume (amends v1 section 3, launch line).** Drop `--resume`: every launch is a new
session (L3). v1's ticket H already picks the launch's row by a bound set at launch, not by
recency, and that stands.

**C3. The adapter's own clock.** Nothing measured bounds a goose model stream (L4), so the
adapter does. This is a different timer from the extension tool-call timeout (L8), which C3
leaves alone.
- goose runs under a small marvel wrapper. This is the same shared runtime code as v1's refusal
  stub, and it is used by this adapter only.
- The wrapper holds two limits:
  - *wall-clock*: the role's limit, which is `active_deadline` for a scheduled role, and 45
    minutes otherwise;
  - *idle*: no stream line for 300 s.
- The idle timer pauses while a tool call is open. goose writes no stream line between a
  `toolRequest` and its `toolResponse`, so a builtin shell call that runs a test suite for
  longer than 300 s would otherwise read as idle and be killed. The wrapper keeps the set of
  `toolRequest` ids with no `toolResponse` yet (the same keying as C4). While that set is
  non-empty the idle timer does not run; when it empties, the timer restarts from zero. The
  wall-clock limit never pauses, so a tool call that hangs is still ended by it.
  - Why this and not an idle limit above the tool limit: only extension calls have a tool limit
    (L8, 300 s). Nothing bounds a builtin shell call, so there is no number to set the idle
    limit above, and a limit long enough for the slowest test suite stops catching a stalled
    model stream at all. Pausing keeps idle meaning "the model stopped talking" and leaves long
    tool work to the wall-clock limit.
- On either limit it sends TERM, then KILL after 10 s. It writes `watchdog: wall-clock` or
  `watchdog: idle` as the last line of the per-launch stderr file (v1 section 3, the failure
  reason), and exits 124.
- A stop of the wrapper counts toward neither limit. A fleet suspend stops it with SIGSTOP and resumes it with
  SIGCONT, and the monitor's ticker would count the whole stop on its first tick after the resume. A tick that
  comes more than one interval late, together with a SIGCONT, is read as a stop, and the span is taken off the
  idle clock, the wall clock and the longest gap between lines. A late tick alone is load and counts as before.
  When something was frozen, the stderr file gets one line, `watchdog: frozen <s>s`, just before the max-gap
  line, so the last line is still the one named above. Excluding the stop from the wall limit is a design default:
  the wall limit bounds spend, and a frozen run spends nothing.
- Up to one tick interval of the stop, plus the time from the wrapper's resume to its first read, stays in the
  longest gap; if the monitor was starved for more than an interval before the stop, the stop can stay in it
  uncorrected.
- The reap records exit 124 with that reason. 124 is not one of goose's codes, since every goose
  failure exits 1 (G8).
- The 300 s default is a guess above the measured 1 s gap. The probe's fixtures (section 4)
  measure a real idle gap before the default is fixed.

**C4. What ran comes from tool results only (amends v1 section 3, the parser and the three
outcomes).**
- The adapter keys every tool call by its id, from the assistant's `toolRequest` to the user's
  `toolResponse` with the same id.
- A call counts as run only when its `toolResponse` has `toolResult.status` "success" AND
  `toolResult.value.isError` false.
- A response with `isError` true is not-ran. There is no distinct denial type: goose's refusal
  is a `toolResponse` whose `toolResult.status` is "success" and whose `value.isError` is true,
  with the decline text in `value.content` (R3). The adapter never trusts `toolResult.status`
  alone. It maps such a response to a tool-denied event that names the tool, and counts it on
  `session.ended`.
- A `toolRequest` whose `toolCall.status` is "success" means the request was well formed, not
  that the tool ran.
- A request with no matching response by `complete` is not-ran.
- The exit code and the model's text never decide what ran, because a refused shell call exited
  0 and the model said it succeeded.
- `complete` still means the run finished. It does not mean every tool ran.

**C5. Context.** `GOOSE_CONTEXT_LIMIT` is projected from `runtime.context_window` as v1 says,
with one rule added: when both the role's `runtime.context_window` and the model's entry in the
adapter's ceiling table (section 6b) are set, the adapter projects the lower of the two. A model
with no table entry is unchanged. A role that declares more than its model's entry draws a NOTE
at prepare time, not a refusal.
- A role with no `runtime.context_window`, on a model that has a table entry, gets the table
  entry projected. This is the case the table was seeded to protect. The ruling names only the
  both-set case, so this line is the brief's reading of it, for director to confirm or override.
- A role with neither set gets nothing projected, as v1 says.

## 4. Acceptance tests

Each test runs against recorded fixtures from arm 2 and a fake goose, so no model is needed.

1. **The clock bounds the run.** The wrapper takes its three durations (wall-clock, idle, and
   the TERM-to-KILL grace) as arguments, so the test sets them small, for example 2 s, 1 s and
   1 s, and runs on the real clock. A settable limit is chosen over an injected clock because the
   wrapper is its own process, started by exec like the refusal stub, and a clock does not cross
   an exec. Cases:
   - a fake goose that writes one line every 0.2 s past the wall-clock limit is ended at the
     limit with exit 124 and `watchdog: wall-clock`;
   - a fake that writes one line and then nothing is ended after the idle limit with
     `watchdog: idle`;
   - a fake that writes a `toolRequest`, is silent for longer than the idle limit, then writes
     the matching `toolResponse` and `complete`, is untouched;
   - the same fake with its silence longer than the wall-clock limit is ended with
     `watchdog: wall-clock`;
   - a run that ends before both limits is untouched.
2. **Headless runs Auto in the sandbox, or not at all.** A headless role with `approve`,
   `smart_approve`, or `auto` without the sandbox gets the stub (exit 78), with its reason, and
   goose never starts. A headless role with `auto` inside the profile launches with
   `GOOSE_MODE=auto` in its env. The section 6, decision 2 cases:
   - `auto` with the resolved placement container and no profile launches with
     `GOOSE_MODE=auto`;
   - `auto` with both new `LaunchContext` fields unset (no placement, empty profile path) gets the
     stub with `auto-unsandboxed`, and goose never starts.
3. **Only tool results say what ran.** The fixture is R3's shape:
   - an assistant `toolRequest` with id `call_ngnvd7s5`, `toolCall.status` "success", name
     `shell`, arguments `{command: "echo p3"}`;
   - a user `toolResponse` with the same id, `toolResult.status` "success", and `value`
     `{resultType: "complete", isError: true, content: [text "The user has declined to run
     this tool. ..."]}`;
   - a `complete` line with `total_tokens` 6749, exit 0, and assistant text "echo p3 has been
     executed successfully".

   It yields one tool-denied event for `call_ngnvd7s5`, zero runs counted for that call, and
   `session.ended` with exit 0 and a denied count of 1. No event says the command ran. A second
   fixture, with `isError` false on the same shape, counts one run.

## 5. Named, not designed

The Bedrock run answered the four items this section waited on (facts B1 to B4, section 2a). The
`models.dev` question it raised is ruled, below. What remains open:

- **The keyring case (K1).** The read under a private root with a key already in goose's keyring was
  not measured (B4). v1 section 6, ruled 2026-10-10, still stands for it.
- **`cost_usd` accuracy.** B2 shows the field is filled, not that it is right. Until it is compared
  with Bedrock pricing, nothing should bill from it.
- **Fixtures.** The two raw streams (B-1 and B-2) belong beside `internal/runtime/testdata/goose-arm2`
  as a Bedrock set, after their ids and paths are redacted the way the arm 2 files were. This brief
  adds none, since it names no fixture home; that is a follow-up.

### The `models.dev` call: allowed

goose contacts `models.dev` on every launch (B3). The operator ruled on 2026-11-15, relayed by
director: "models.dev allow it". The adapter's allowed egress therefore names `models.dev:443`
beside the provider endpoint (for the Bedrock run, `bedrock-runtime.us-east-1.amazonaws.com:443`).
This brief lists no egress set of its own elsewhere, so this paragraph is where the pair is
recorded.

What the call is, by source:
- It is a GET of `https://models.dev/api.json`, a public model catalog. It sends the User-Agent
  and nothing else, is ETag cached, and carries no user or usage data. goose has a bundled
  fallback, which is why a refusal was tolerated in the Bedrock run.
- It sits behind the build feature `online-model-meta`, which is on by default, and goose has no
  runtime opt-out. A refusal is tolerated (B3), but the fetch then fails on every launch, and
  no goose setting turns it off. Allowing it is the choice that matches how goose is built.

Sources: the goose v1.59.1 tag (commit e62a656f), `crates/goose-cli/src/main.rs` lines 24 and 25
and `crates/goose/src/model_catalog.rs`, read by the architect seat through the third-party
collection tool; and director's separate read of goose main. This seat read neither.

## 6. Decisions past the adapter

These reach past the adapter, so this brief did not decide them. Director decided them on
2026-10-31, as defaults the operator may override.

1. **The watchdog stays in this adapter's wrapper for v1.** The shared stream reader does not
   change. Moving the watchdog there for every `StreamCapable` adapter is its own PR, with tests
   for the claude, codex and opencode seats.
2. **"Sandbox" means either of two things.** It is the sandbox-exec profile the role runs under
   on a macOS host, or a container placement. Headless `auto` runs only when one of them is in
   force, and v1's ticket K takes this definition.
   - **What the fault reads.** C1's `auto-unsandboxed` reads what is in force, never a
     recommendation. For a container that is the resolved placement (`api.ResolvePlacement`),
     not `SandboxRecommender`, which only feeds the resolution as its second step.
   - **How `Prepare` learns it.** Today it does not: `LaunchContext` carries no placement, and
     the manager resolves placement (`containerPlacement`) before it calls `Prepare`. Ticket K
     adds two fields the manager sets before `Prepare`: the resolved placement, and the path of
     the sandbox-exec profile the launch runs under (empty for none). The fault fires when the
     placement is not container and the profile path is empty. An adapter that finds both
     unset treats the launch as unsandboxed, so a missing field refuses rather than launches.
   - **Temp files under a profile (marvel#1315).** The shipped profile lets a seat write only to
     its private home and its working directory, so goose's first temp file under the daemon's
     inherited per-user temp directory is refused and goose panics. When a sandbox-exec profile
     is in force and the seat's home is an absolute path, `Prepare` sets `TMPDIR` to `<home>/tmp`
     and the home seeder makes that directory at 0700; the directory persists across launches
     and is never cleared. A role that sets `TMPDIR` in its own env keeps its value; the
     daemon's inherited `TMPDIR` is not the role's and is replaced. With no profile, nothing is
     set. The tests cover `TMPDIR` only; no run under the profile was made when this was
     written, so other writes outside the allowed trees are not ruled out.
   - **No container by default.** The goose adapter does not implement `SandboxRecommender` as
     true in v1, so it does not move goose workspaces to container. A container placement with
     no image is refused (`ErrPlacementRefused`), so a default to container would refuse every
     goose seat whose role names no image, `approve` interactive seats included. A workspace
     that wants goose in a container says so with its own `placement`.
3. **`never_allow` under `auto` is settled by the evidence, and the evidence is not in yet.**
   R3 ran under `approve`, where `never_allow` held, as v1's G6 says. Behavior under `auto` is
   UNTESTED, so this stays open, and v1's `auto-with-deny-list` fault stands. Until a run
   tests it, the adapter does not rely on goose's `never_allow` under `auto`. The controls are
   marvel's: the sandbox (decision 2), and C4's rule that only a non-error tool result counts
   as run.

## 6a. Headless `approve` stays a fault

Settled by R2, director agreeing, 2026-10-31. Headless `approve` that meets any tool not in
`permission.yaml` fails closed: exit 1, no `complete`, no hang (L5). R3 reached `complete` only
because its one tool was already decided by `never_allow` (L5b). A role cannot know in advance
that the model will ask only for listed tools, so C1's `approve-headless` fault stays in v1, and
acceptance test 2 keeps its `approve` case.

## 6b. Where a model's measured context ceiling lives

Ruled by director, 2026-10-31: a table in the goose adapter, mapping a model name to its
measured ceiling, with each entry citing the run that measured it. It stays inside this adapter
and changes no other adapter. A new measurement is a code change.

The table is seeded with one entry:

| model | ceiling | measured by |
|---|---|---|
| qwen3:0.6b | 4,096 | goose arm 2 (L7), at an Ollama serving context of 4,096 |

C5 reads it as the lower-of rule. Each entry names the serving setting it was measured under, since a
served ceiling is a property of that setting: a seat served with a larger context needs its own
run before its entry changes. The alternatives considered were a role field beside
`runtime.context_window`, a cluster config key, and no new home; none was taken.

## 7. Tickets

There are no new tickets. v1's tickets change as follows:
- **A:** done for Ollama by arm 2 and for Bedrock by the 2026-11-15 run (section 2a); the K1 case stays open and `models.dev` is allowed (section 5).
- **C:** takes C2 (no `--resume` on the launch line, v1 section 3), C3, C4 and C5, with the
  ceiling table seeded as section 6b says.
- **D:** takes C1's faults. `smart-approve-headless` is already one of v1's five refusal reasons,
  so C1 adds two (`approve-headless`, `auto-unsandboxed`), and D carries seven in all.
- **K:** takes the sandbox definition in section 6, decision 2, and adds the two `LaunchContext`
  fields it names (the resolved placement and the sandbox-exec profile path).
- **H:** stands as written.

## Addendum 2026-12-22: the director server on a goose seat

`runtime.goose.director_command` is a fifth key of the goose table: the absolute path of the program that serves the director tools. marvel writes it to the seat's `config.yaml` as a stdio extension named `director`, so the tools are `director__<tool>`. The child inherits goose's environment, which carries the `DIRECTOR_*` and `NATS_URL` values marvel sets on every seat. Director chose this over a manifest-supplied `--with-extension` argument (I-1338).

A headless run also passes `--no-profile --with-extension director:<path>`. At v1.57.0 two explicitly named extensions of one name stop the launch (`disambiguate_stdio_extension_names`), so the config entry and the flag must never both load. A headless director role with no `extensions` therefore has the director tools and no others.

`tools_allow` must name the director tools a role uses under `approve` or `smart_approve`.

Not yet measurable: that a real goose seat starts the extension and calls its tools. goose is installed on corporate, so it becomes measurable there.

### A director_command that cannot run

goose logs "Failed to start extension" to the seat's stderr file and runs on without it. So marvel refuses the launch with the exit-78 stub (`director-command`) when the path is not a regular file the daemon's user may execute. It is not checked in a container placement, where the path is the image's. The check does not prove the program connects.

### What a sandbox profile must allow

A headless goose seat needs a profile, and `examples/sandbox/goose-ollama.sb` does not admit the director. A profile for a seat with `director_command` must:

- name the `DIRECTOR_MCP_BIN` parameter in a `process-exec` and a `file-read*` allow. marvel fills it from `director_command`, links resolved, and refuses the launch when no `process-exec` allow names it (a deny, a read rule or a string does not count). marvel reads one shape of rule: the operation straight after `allow` and the parameter written in the rule, as in `(allow process-exec (literal (param "DIRECTOR_MCP_BIN")))`. A modifier before the operation, or a name set with `define`, is refused although `sandbox-exec` accepts it. The check does not prove the program can run: a later deny with a filter that covers its path still stops it, as does a `require-not` inside the allow;
- allow the bus: name `BUS_PORT`, allow outbound to that localhost port, and carry no deny of it (the example denies 4222);
- name `BUS_PASS_FILE` and allow reading it, where the cluster's bus uses a password file.

`opencode-local-bus.sb` shows those rules for another harness.

Point `director_command` at the `director-mcp` binary where you can. `director-mcp-seat` is a bash script: a profile would also have to allow `/usr/bin/env`, the bash it finds, and reading and running the `director-mcp` the script execs, which sits under the real home and has no marvel parameter.

A headless director role with no `extensions` runs with `--no-profile`, so it loses goose's default tools.

### The check for the unmeasured row

On corporate: start a goose seat with `director_command`, see it in `list_roster`, and see it receive a message with `wait_for_message`.

