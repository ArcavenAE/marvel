# User Guide

This guide covers daily use of marvel: writing manifests, managing sessions,
and interacting with running agents.

## Quick start

```bash
# Start the daemon (local only)
marvel daemon &

# Apply a manifest. `marvel example` lists the ones the binary carries.
marvel example demo > demo.toml
marvel work demo.toml

# See what's running
marvel get sessions

# Stop the daemon, leaving agents running (restart adopts them)
marvel stop

# Or end the agents too
marvel stop --teardown
```

### Check: one codex seat shows CTX%

After `codex login`, launch a single codex seat and confirm the context
feed reaches the table. No hook setup is needed; marvel seeds it
("Codex context pressure" below).

```bash
cat > /tmp/codex-check.toml <<'TOML'
[workspace]
name = "codex-check"

[[team]]
name = "solo"

  [[team.role]]
  name = "worker"
  replicas = 1

    [team.role.runtime]
    image = "codex"
    command = "codex"
TOML
marvel work /tmp/codex-check.toml
marvel inject codex-check/solo-worker-g1-0 'Reply with the single word: ok' --enter
marvel get sessions        # CTX% for solo-worker-g1-0 shows a figure after the reply
marvel delete team codex-check/solo
```

`CTX%` stays `-` until codex has written its first model reply, because
that reply is where the reading comes from. If it stays `-` after one,
`marvel daemon logs` names the reason (for example, no `codex` binary to
record hook trust with).

## Writing manifests

A manifest declares the desired state: which agents to run, how many,
and how to configure them. Marvel reconciles actual state to match.

### Minimal manifest

```yaml
workspace:
  name: dev

teams:
  - name: squad
    roles:
      - name: worker
        replicas: 2
        runtime:
          image: claude
          command: claude
```

This launches 2 instances of the bare Claude Code CLI in a workspace
called "dev", managed as a team called "squad".

**When to use:** Getting started, single-agent experiments, running
a few Claude instances side by side.

### With permissions and personas

```yaml
workspace:
  name: review

teams:
  - name: reviewers
    roles:
      - name: supervisor
        replicas: 1
        permissions: auto
        runtime:
          image: forestage
          command: forestage
          args: ["--persona", "dune/supervisor"]

      - name: worker
        replicas: 3
        permissions: plan
        runtime:
          image: forestage
          command: forestage
```

The `permissions` field controls what the Claude Code agent can do.
Marvel injects this as `--permission-mode` at launch time. Workers get
`plan` (must approve tool calls), the supervisor gets `auto` (autonomous).

**Valid permission modes.** `permissions` must be one of Claude Code's
`--permission-mode` values, or empty. Marvel rejects anything else at
`marvel work` time (a typo like `pln` no longer produces a pane that
exits immediately). The canonical set:

| Mode | Meaning |
|------|---------|
| `acceptEdits` | Auto-accept file edits, prompt for other tools |
| `auto` | Run autonomously |
| `bypassPermissions` | Auto-allow within the permission model |
| `default` | Standard interactive prompting |
| `dontAsk` | Suppress prompts |
| `plan` | Plan first, approve before acting |
| `workspaceNetwork` | Codex only: workspace-write sandbox with network access, approvals never |

An empty `permissions` means "unset"; the adapter's own default applies.

**On a codex role,** three modes map. `plan` launches codex read-only with
approvals set to never, and `auto` launches it workspace-write with approvals
set to never. `workspaceNetwork` launches it workspace-write with approvals
set to never, network access on, and neither the `TMPDIR` directory nor `/tmp`
writable; use it for a reviewer that runs `gh`. Only codex maps
`workspaceNetwork`: apply refuses it on any other harness. An unset
`permissions` adds nothing. The other four modes and
`dangerous_permissions` are refused when you apply the manifest, until a probe
of the pinned codex version settles them. A role that declares one fails its
next apply until you move the sandbox and approval flags into `runtime.args`.
Codex lets a trusted project write whatever its sandbox flag says, so `plan`
is read-only only in a directory that is not listed in `workspace.trusted_folders`.

A codex role that sets `permissions` may not also carry a `runtime.args` flag
that changes the sandbox or approval posture, because codex reads the later
flag and the role would run wider than its mode says. Apply refuses `-s`,
`--sandbox`, `-a`, `--ask-for-approval`, `-p`, `--profile`, `--add-dir`,
`--dangerously-bypass-approvals-and-sandbox`, `--yolo`, `--full-auto`, `--approve-for-me`,
and a `-c` or `--config` override of any key that starts with `sandbox` or
`approval`, or of `profile`, `profiles.*`, `permissions_profile`, `projects`,
`projects.*`, `default_permissions`, `permissions` or `permissions.*` in any
case, or any key whose first segment is not a bare key (letters, digits,
`_` and `-`), such as a quoted one, and names the flag. With `permissions` unset,
`runtime.args` stays open.

**`dangerous_permissions` is separate.** The boolean `dangerous_permissions:
true` appends `--dangerously-skip-permissions`, which removes the permission
model entirely rather than choosing a mode within it. It is orthogonal to
`permissions` and combines with any mode. Pick `permissions: bypassPermissions`
to keep the harness's permission machinery engaged (still auditable, still
hookable) while auto-allowing within it; pick `dangerous_permissions: true`
for autonomous fleet agents where no approver exists and enforcement is
delegated to a sandbox (the sandbox tool).

**When to use:** Multi-agent teams where different roles need different
trust levels. The supervisor can execute freely; workers ask before acting.

### Supervising other teams

A role names the teams of its workspace that it supervises with `supervises`
(`examples/supervises.toml`). On the local bus that role may publish to the role
inbox of every role of those teams, and each of those roles may publish to the
supervisor's role inbox. Address the role, not a seat:
`agent.<workspace>.<team>.role.<role>.inbox`. A team the role does not name gets
nothing. See the admin guide, "Letting a supervisor publish to the teams it
supervises".

```yaml
roles:
  - name: supervisor
    supervises: [alpha, beta]
```

### With health checks

```yaml
workspace:
  name: prod

teams:
  - name: agents
    roles:
      - name: worker
        replicas: 5
        restart_policy: always
        runtime:
          image: claude
          command: claude
        healthcheck:
          type: heartbeat
          timeout: "30s"
          failure_threshold: 3
```

Agents that don't send a heartbeat within 30 seconds are marked unhealthy.
After 3 consecutive failures, `restart_policy: always` triggers a restart.

**When to use:** Long-running agents that need automatic recovery. The
health check ensures stuck agents get replaced without manual intervention.

### Mixed runtimes

```yaml
workspace:
  name: mixed

teams:
  - name: hybrid
    roles:
      - name: supervisor
        replicas: 1
        permissions: auto
        runtime:
          image: claude
          command: claude

      - name: worker
        replicas: 2
        permissions: plan
        runtime:
          image: forestage
          command: forestage

      - name: monitor
        replicas: 1
        runtime:
          image: shell
          command: sh
```

Different roles can use different runtimes. Each resolves to its own
adapter (claude, forestage, generic). They coexist in the same team.

**When to use:** Heterogeneous teams where the supervisor runs bare
Claude Code, workers run forestage with personas, and a monitor runs
a shell script for health scraping.

### A first message for an interactive seat

An interactive seat starts at an empty prompt and waits for someone to type.
`runtime.prompt` fixes that: for an interactive claude role, marvel passes it
as the harness's first message at launch, so the seat has a first turn without
a person. Headless roles already carry `runtime.prompt` as their one request.

```toml
[team.role.runtime]
image = "claude"
command = "claude"
prompt = "Read the queue and start on the first item."
```

A claude seat that replaces another, from a shift or a rotation, also gets a
fixed first message that marvel writes from values it holds: it is a successor
to the named seat, it should read that seat's handoff first (at the role's
`shift.handoff` path when one is declared), and, when marvel attached it to a
bus, it should then drain its inbox. The role's own `runtime.prompt` follows.
To turn the successor message off, for a role whose `runtime.prompt` already
covers succession:

```toml
[team.role.runtime]
successor_prompt = false
```

marvel adds a first message only when `command` is the bare `claude`. A wrapper
owns its own command line, so marvel exports the composed text as
`MARVEL_FIRST_PROMPT` and the wrapper can pass it on. Only the claude adapter
does either today; a codex or opencode successor gets no first message.

`apply` refuses an interactive role that declares `runtime.prompt` on a harness
that cannot take it as a first message (only claude does today), and the
refusal names the team, the role and the runtime. Remove the `runtime.prompt`
line or use a harness that takes one. The refusal lifts for codex and opencode
when their first-message support lands. A headless role keeps `runtime.prompt`
as its one request and is never refused.

The one thing `apply` still only advises on is an interactive role that
declares neither `runtime.prompt` nor `shift.handoff`: the daemon writes a line
to its log, not to the output of `marvel work`, saying that a fresh seat of it
starts idle at an empty prompt.

Each spawn records `session.first-prompt` with the source of its first message
and its byte length, never the text. The event records what marvel passed, not
what the harness took.

### Answers to a harness's first-run screens

A seat can stop at a screen nobody is watching: a usage-limit menu, a setup
prompt, an update notice. marvel keeps one table of such screens, each with the
pattern that finds it and what marvel does there, one fixed key or nothing
(the seat is parked for a person). The table holds one row today, the claude
usage-limit menu, which marvel answers with option 2, "Wait here, then continue
automatically". That row acts only where a captured sample of the menu and a
measurement of the key exist for the harness version, and none ships yet, so
nothing is sent until one does. Every other screen joins the table in its own
change, once its capture exists.

The answers are on by default. A role turns them off with
`runtime.first_run_answers = false`:

```toml
[team.role.runtime]
first_run_answers = false
```

With it off, marvel still finds the limit menu and sets the seat's limit, and
it sends no key; the event log says once per limit that the role opted out. A
TOML value that is not a bool is refused when the manifest is read. YAML reads
its own boolean words, such as `"no"`, as false, the same as for
`successor_prompt`.

### A periodic prompt for an interactive seat

A role can declare a cadence: a prompt that is due on a schedule, kept by marvel
and not by the seat. Declare one or more `[[team.role.cadence]]` entries on an
interactive role:

```toml
[[team.role.cadence]]
name = "sweep"
schedule = "0 */2 * * *"
timezone = "-06:00"
prompt = "Sweep the board."
starting_deadline = "10m"
grace = "30m"
```

Every field is required. `name` is letters, digits, `-` and `_`, and unique on
the role. `schedule` is a five-field cron expression, and `timezone` is an IANA
zone or a fixed offset (`Local` is refused). `apply` refuses a cadence on a
headless role, and one where `starting_deadline` is under 1 minute or above
`grace`, or `grace` is not less than the shortest gap between two slots over the
next 366 days, or the schedule has fewer than two slots in that year. At this
build the slot clock records each due time: it writes an `open` slot, or a
`skipped` one when a time was missed past `starting_deadline` or the team was
withheld, and emits `cadence.slot-opened` or `cadence.slot-skipped`. It does not
yet type the prompt into the seat, so a cadence today shows in `marvel events`
and not in the pane.

### The environment a seat starts with

marvel sets `DIRECTOR_CLUSTER` at spawn to the name of the cluster entry the
daemon serves, so a seat marvel launches through its adapter can name its
cluster on the bus without a launch script. It is left unset when the daemon has
no entry name, and an ad-hoc session started on the direct path, with no adapter,
gets none of the `DIRECTOR_` values. marvel does
not set `DIRECTOR_ROLE`: in director's shim that variable makes a session a
holder of the role's inbox, so a role that wants role mail declares it in its
own `runtime.env`.

#### The exact form of a session name

`MARVEL_SESSION` is the session name, and nothing else: no workspace prefix.
The name is `<team>-<role>-g<generation>-<index>`, built from the team name, the
role name, the team's generation (a shift raises it by one) and an index that is
counted per team, role and generation. The index starts at 0 and is one more
than the highest index already stored for that team, role and generation.

```
MARVEL_SESSION=demo-team-builder-g4-1
```

That is team `demo-team`, role `builder`, generation 4, index 1.
`MARVEL_WORKSPACE` carries the workspace on its own (`dev`). The two are joined
with a slash only in the session's key, `<workspace>/<name>`, which is how the
store names a session (`dev/demo-team-builder-g4-1`).

`MARVEL_PREDECESSOR` is the key, not the name, of the session the seat replaces,
so it does carry the workspace prefix. It is set only on a successor (a shift,
a wake, a restart after a crash) and left unset on a first spawn.

```
MARVEL_PREDECESSOR=dev/demo-team-builder-g3-1
```

`{session}` in a role's `handoff` path is the session name as `MARVEL_SESSION`
shows it, without the workspace. A name that is not exactly one path element is
refused, so the value cannot steer the path out of its directory.

```
handoff = "~/.marvel-handoffs/{session}.md"
# for the seat above: ~/.marvel-handoffs/demo-team-builder-g4-1.md
```

A tool that needs to tell one seat from another by these values compares whole
strings. It does not split a name on `-`, because a team or role name may
contain one.

### A policy that reads a settings file

A `[[policy]]` is a named Claude Code settings fragment that marvel projects into
a per-session file and passes to the harness with `--settings`. A role names it
with `policy = "<name>"`. A policy carries its settings inline, as `settings`, or
in a JSON file, as `settings_file`, never both:

```toml
[[policy]]
name = "readonly"
settings_file = "~/policies/readonly.json"

[[team]]
name = "squad"

  [[team.role]]
  name = "reviewer"
  policy = "readonly"
```

`settings_file` must be an absolute path or start with `~/`, because a relative
path would resolve against the daemon's working directory. marvel reads the file
as one JSON object and copies it into the projection as written, with numbers
kept and nothing interpreted. An empty file, a missing file, or anything that is
not a single JSON object holds the spawn: the file carries the role's deny
rules, so a seat is never launched without it, and the spawn is retried on each
reconcile until the file reads. The failure is recorded as
`policy.projection-failed`, once for each distinct message, so a file that goes
from missing to malformed is recorded twice. A running seat whose file goes bad
gets its own event and keeps the file it has.

### With a team budget

```yaml
workspace:
  name: fanout

teams:
  - name: crew
    budget:
      max_sessions: 6
      max_tokens: 2000000
      on_unmeasured: admit   # optional; this is the default
    roles:
      - name: crew
        replicas: 3
        runtime:
          image: claude
          command: claude
          mode: headless
          prompt: "review the diff"
```

A budget is a ceiling marvel will refuse to cross. It is the only thing
that turns a measured number into a refusal, so **a team with no budget
block declares no gate** and behaves exactly as it did before budgets
existed.

Two dimensions are enforced today.

`max_sessions` caps live sessions across the whole team: every role, plus
ad-hoc `marvel run` sessions attributed to the team. It is counted from
marvel's own records, so it is exact before a spawn and survives a daemon
restart. The sum of your declared replicas has to fit under it, and a
manifest that declares more is refused at parse time; so is a
`marvel scale` that would push the sum over it.

**A rolling shift is the one exemption.** `marvel shift` starts the new
generation beside the old and drains the old afterwards, so live sessions
can reach twice a role's replicas for the length of the rotation, and the
ceiling does not refuse it: replacing a session is not growth, and refusing
the overlap would mean a team sitting at its ceiling could never rotate.
`marvel get budgets` says so in the NOTE column while a shift is running.
If you are sizing `max_sessions` against a hard external concurrency quota,
size for that overlap, or avoid shifting a team that sits at its ceiling.

`max_tokens` caps prompt plus output plus reasoning tokens, and it counts
only the sessions marvel can observe: token usage arrives on a harness
stream, and marvel meters it for a headless claude, codex, opencode or
freehand role (goose publishes a stream that marvel does not meter yet). A
team where no role can report is refused
at apply time rather than accepted with a ceiling nothing can ever report
against; a `generic` role declaring `mode: headless` does not count, because
that adapter has no stream to read. **It is a since-accounting-started
budget**: the meter lives in the daemon's memory, so the window restarts
with the daemon and with `marvel daemon reexec`. Every figure marvel prints
for it carries that window.

`on_unmeasured` decides what a declared clause does when the meter cannot
answer at all, which happens before a headless role's first request lands.
The default admits and says so with an `admission.unmeasured` event, on the
grounds that you declared a ceiling on a dimension rather than "refuse when
unmeasurable". Set it to `refuse` if you want the fail-closed posture.

A refusal is never silent. The command fails with the arithmetic, the event
ring records it, and `marvel get budgets` shows where the team stands:

```bash
marvel scale fanout/crew --role crew --replicas 40
# Error: fanout/crew: refused 37 of 37 spawn(s) for role crew: 3 live + 37
# requested sessions exceeds max_sessions=6 (trigger=scale). Nothing changed;
# raise the budget in the manifest or free headroom first

marvel get budgets
marvel events --kind admission.refused
```

Scaling down is never refused, and replacing a crashed replica is never
refused: a budget is a ceiling on what you ask for, not a brake on
recovery.

**When to use:** Any team an agent or a script can scale, where a runaway
fan-out would collide on one API quota. See
`examples/demo-act4-budget.yaml` for a walkthrough that needs no model
auth.

## Managing sessions

### List sessions

```bash
marvel get sessions
```

Output:
```
WORKSPACE  TEAM   ROLE    GEN  AGENT NAME         STATE    HEALTH   CTX%  ACTIVE%  LAST-ACTIVE  AGE  LLM
dev        squad  worker  1    squad-worker-g1-0  running  unknown  3%    64%      8s           2h   claude-opus-5
dev        squad  worker  1    squad-worker-g1-1  running  unknown  -     2%       41m          2h   gpt-5.6-sol
```

The default reads who the session is, whether it is doing work, then which
model it talks to. `mCPU`, `RSS`, `DESK`, `RUNTIME`, `WORKDIR`, `TOUT` and
`RATE` are not in it; name them with `--columns`, or use `--columns wide`.

Two columns you can add are easy to read as one thing, and they are not:

- `RUNTIME` is the **harness** the session runs: `claude`, `codex`,
  `opencode`, `generic`. It is the manifest's `runtime` block, and it
  names a program.
- `LLM` is the **model** that harness is talking to, as the metering
  producer named it. A `-` means marvel has no model name for the
  session, which is the normal reading before the first turn.

The agent is neither column. An agent is its persona, identity, role,
model and tools together; `AGENT NAME` is the session key marvel gave
that composition. Two roles can run the same runtime against different
models, and one runtime can be pointed at a different model per role, so
reading `RUNTIME` as "which agent is this" gives the wrong answer as soon
as a team is heterogeneous.

Three more columns are opt-in and easy to miss, and one token, `rest`, helps
you name the others. Name them with `--columns`, for example
`--columns name,state,pane,rest`:

- `PANE` is one word for what the seat's pane is doing, so a seat sitting at
  a login or startup prompt does not read as alive. The words are `working`
  (a turn is open), `idle`, `fresh` (the seat has not taken a turn yet and
  marvel passed it no first message), `prompt` (the seat is at a menu or
  prompt; a seat at a menu does not read injected text until someone answers
  it, so attach to it), `restart` (claude shows its "Restart to update"
  banner), `logged-out` (the harness is logged out), and `unknown` (marvel
  could not tell, and never guesses). `-` means no pane was read.
- `COMPOSER` is the state of the harness's input box: `empty`, `holds_text`
  (a staged draft), `mid_turn`, `menu_unsafe` (a menu where one Enter would
  do something other than edit a draft), `shell` (no harness in front of the
  pane), or `unknown`. `-` means no pane was read.
- `LAST-TURN` is the age since the seat's statusline cost or API-time total
  last moved. It is `-` for a seat whose statusline feed carries no totals,
  and `?` when the record cannot be read. It is display only and gates
  nothing.
- `rest` is not a column. It expands, once, to every registered column the
  list does not name elsewhere. It leaves out `PANE` and `COMPOSER`, so name
  those yourself.

`PANE` and `COMPOSER` read each running seat's pane, once per seat for both,
so they are in no default or named set. Only a listing that asks for one of
them makes the daemon read panes.

`mCPU` and `RSS` (add them with `--columns cpu,rss`) come from a sampler that runs every 5 seconds and rolls
up each agent's whole process subtree, not just the process tmux started
(that one is a shell). mCPU is millicpu, as Kubernetes reads it: 1000 is one
core, so a session using two cores reads about 2000.

A `-` means the value has never been measured, which is not the same as
zero:

- `CTX%` is `-` until marvel has a context reading for the session.
  Two things produce one: the harness's own usage reporting, parsed out
  of a headless `claude` or `opencode` stream, and the cooperative
  `heartbeat` RPC that the bundled simulator, the claude statusline feed
  and the codex hook feed all call. An interactive pane publishes
  neither on its own until you turn a feed on: see "Interactive claude
  context pressure" and "Codex context pressure" below. After a daemon
  restart, a stream-derived reading goes back to `-`, because nothing
  can refresh one for a stream marvel is no longer reading; a heartbeat
  reading survives the restart and is refreshed by the next heartbeat.
- Codex is not on the stream list, and no runtime setting puts it there.
  Its `exec --json` usage object is a running total rather than a level,
  so there is no occupancy in it to read at any window. See "Codex
  context pressure" below for the channel that works.
- `mCPU` and `RSS` are `-` before the first sampler pass, and on
  platforms where marvel has no process-table reader (anything other
  than macOS and Linux).

`CTX%` has a third state. A `?` means the token count is real but the
window to divide it by is not known, so there is no honest percentage to
print; `marvel describe session` shows the tokens either way. OpenCode
declares no window in its stream, so a model marvel has no figure for
reads `?` until you give it one:

```toml
[team.role.runtime]
image = "opencode"
context_window = 200000   # the window of the model this role runs
```

The percentage is raw occupancy: the prompt sent to the model, cache
reads and cache writes included, over the model's full window. Harnesses
show a different number in their own status lines, measured against a
compaction threshold below the window and net of a reserve for the
response, so marvel reads lower than the harness for the same session.
Marvel's figure answers "how full is the window", not "how long until
this session compacts".

Per-process IO counters are read on Linux only; `marvel describe session`
reports `IOAvailable: false` elsewhere.

`STATE` carries the exit code on rows the reap path wrote. A headless role
is a job (one prompt, one turn, exit), and a run that exits 0 reads
`succeeded (exit 0)`: it holds its replica and marvel does not run it
again, so `replicas: 3` on a headless role means three completed runs,
not three processes at once (ADR-010). A non-zero exit reads
`crashed (exit N)` and is retried under the usual crash-loop backoff; a
run killed by a signal reads plain `crashed`, because tmux reports no
code for it. Interactive roles are unchanged: their window closes on
exit and the row reads plain `crashed`. The exit code comes from tmux and
is reliable from tmux 3.5; an older server loses it for a share of exits,
and a lost code is treated as unknown (the run is retried once more), never
as completion.

### Interactive claude context pressure

An interactive claude session emits no stream to parse, so the usage
accountant cannot meter it and `CTX%` stays `-`. One manifest line turns
on a cooperative feed instead:

```toml
[team.role.runtime]
image = "claude"
command = "claude"
context_feed = "statusline"
```

`"statusline"` is the only value. Anything else fails manifest
validation rather than being ignored.

That is the whole setup. You add nothing to your own Claude Code
settings, and marvel writes nothing under `~/.claude`. At spawn, marvel
projects a per-session settings file (the same file a `policy` is written
into) carrying `statusLine` and `subagentStatusLine` hooks that invoke
`marvel ctx-forward`, and passes that file to the harness with
`--settings`. Claude Code calls the hook with its own status JSON;
`ctx-forward` reads the context figure out of the payload, forwards it to
the daemon's heartbeat RPC, and prints the status line the human in the
pane sees. Both feeds are wired: the main session's and its subagents'.

This is the opposite arrangement from codex below, and the difference is
whose file it is. Claude Code takes a settings path on the command line,
so marvel can hand it one it owns. Codex reads hooks only from
`$CODEX_HOME/config.toml`, next to your credentials, which marvel does
not write. So claude is one manifest line and codex is a stanza you
install by hand.

What to know before relying on it:

- **Two windows are accepted.** `ctx-forward` checks Claude Code's
  percentage against the model window and, when the seat has a smaller
  `CLAUDE_CODE_AUTO_COMPACT_WINDOW`, against that one too. `CTX%` is always
  against the window marvel resolves, so it can read about half of what the
  pane shows.
- **A percentage that matches neither is in doubt.** `CTX%` reads with a `?`
  after it (`24%?`, or `?` alone). The token count, cost and version are
  still recorded, the beat still counts as a heartbeat, and the tokens can
  still arm a context-pressure shift.
- **The main hook carries `refreshInterval = 15`.** Statusline updates
  are event-driven and go quiet between prompts, so without the interval
  an idle session would stop beating and starve a heartbeat healthcheck
  watching it. The subagent hook has no interval; a subagent turn is
  bounded.
- **A policy wins.** If the role's `policy` defines `statusLine` or
  `subagentStatusLine` itself, marvel leaves it alone and adds nothing.
  Marvel only fills keys the settings document does not already carry.
- **The feed is fixed at spawn.** Adding `context_feed` to a manifest and
  re-applying does not retrofit the feed onto sessions that are already
  running: re-projection reads the flag from the session's spawn-time
  runtime copy. New sessions get it, so `marvel shift` the team (or
  scale, or let a restart happen) to migrate a running one.

Verify it end to end with `examples/context-feed.toml`, which is this
manifest with nothing else in it:

```bash
marvel work examples/context-feed.toml
# CTX% is "-" until the session takes a turn, so give it one
marvel inject feed/watch-watcher-g1-0 "say only the word ready" -e
marvel get sessions                            # CTX% populates
marvel describe session feed/watch-watcher-g1-0
```

The pane's own bottom line shows the human-facing half of the same feed
(`Haiku 4.5 · CTX 13% · $0.04`). Marvel's `CTX%` reads lower, for the
raw-occupancy reason above.

Roles whose harness has no settings surface log the feed as advisory and
get nothing projected; the daemon log says so rather than failing
quietly.

### Codex context pressure

Codex reports its context in one place only: the rollout JSONL it writes
per session. Its `exec --json` stream carries a running total instead of
a level, so nothing marvel parses out of the stream is occupancy, and
setting `runtime.context_window` for a codex role does not light CTX%.

The rollout is reached through a codex hook, which hands over the file's
absolute path, and marvel installs the hook for you. Each codex session
runs in a private `CODEX_HOME` (`~/.marvel/h/<12 hex>`, shown as
`harness_home` in `marvel describe session`), and
marvel writes that home's `config.toml` at every launch. First-time setup
is `codex login` and nothing else.

The seeded file is an allowlist, not a copy of yours. It carries:

- `marvel codex-ctx` on `SessionStart`, `Stop` and `PostToolUse`, using
  the absolute path of the daemon's own binary. `SessionStart` gives a
  reading before the first turn, `Stop` refreshes it at every turn
  boundary, and `PostToolUse` keeps a long tool-heavy turn measured.
- A trust record for each of those hooks. Codex skips an untrusted hook
  silently, and the startup review that would trust it never appears in
  `codex exec` or in a pane nobody watches. Marvel asks the installed
  codex (`codex app-server`, `hooks/list`) for each hook's key and hash
  and records them, so no `--dangerously-bypass-hook-trust` is needed.
- Your `[mcp_servers.director]` entry's `command` and `args`, if you
  have one, with `env_vars` naming the values marvel constructs for the
  session and `default_tools_approval_mode = "approve"`. Codex does not
  pass its environment to an MCP server, so without `env_vars` the server
  starts with no identity and no broker; without approve mode an
  unattended seat waits on a prompt nobody answers.
- The directory the pane starts in, declared `trust_level = "untrusted"`
  rather than untrusted by default.

It leaves out everything else in `~/.codex/config.toml`, on purpose: your
`projects` trust table (a trusted target is writable under
`-s read-only`, marvel finding-049), `approvals_reviewer`, and the `env`
of your own director entry, which is your identity, not the session's.
Only `auth.json` is linked in, as a symlink, so the login stays yours.
The seeded file is rewritten at every launch; change the manifest or your
own config instead of editing it.

The homes live under the marvel home, so a temp cleanup never removes a running
seat's login.

A codex home belongs to one seat and one login directory. marvel records each
home it makes, and a seat that starts again under the same name uses it only if
that record names it for the same login and it is as marvel left it: the
directory is there and private, and `auth.json` is still the link marvel made.
Otherwise the seat starts in a new home and the old one is left alone, with the
seat's codex conversation history, memories, queued work and any skills it saved.
This happens when the login directory changes, or the link was removed
or changed, and once for every seat whose home dates from before marvel kept
this record. A regular file in place of the link is left alone for now, and the
home is still used. Old homes stay until a person removes them, and removing one
ends the way back to that login's history.

marvel always makes the link, also when the login directory has no `auth.json`
yet. An API key sign-in inside such a seat creates the file in the login
directory, so every seat on that login is then signed in with that key.

If the home cannot be made private, its record cannot be stored or the link
cannot be made, the seat is not started and marvel tries again. It removes the
link and the empty directory it had just made. If that fails too, it tries again
in the same directory, and `marvel describe` says why.

The home path is kept short on purpose. An interactive codex (0.157 and
later) opens a control socket inside its home, and a unix socket path has a
104-byte limit on macOS; past it, codex exits at start with "path must be
shorter than SUN_LEN". Marvel logs a warning at spawn if the socket would not
fit (for example, a `~/.marvel/h` that another account already owns, or a
marvel home path long enough to leave no room, sends homes to the short temp
base `/tmp/marvel-h-<tag>`, and past that to the long temp directory). The workaround for such a host
is `args = ["--no-daemon", ...]` on the codex role.

If marvel cannot find a `codex` binary to ask, it still writes the file,
without trust records, and says so in `marvel daemon logs`; the hooks are
then skipped and CTX% reads `-`.

Attribution needs nothing extra. `marvel codex-ctx` reads
`MARVEL_SOCKET`, `MARVEL_WORKSPACE`, `MARVEL_SESSION` and the heartbeat
token from the environment the adapter already constructs at spawn, so a
codex started outside marvel finds none of them and the command does
nothing. The token reaches the seat as a file (`MARVEL_HEARTBEAT_TOKEN_FILE`,
mode 0600 under a private directory, removed with the session), never on the
tmux command line, where any account on the host could read it. The token is what lets the daemon tell this
session reporting itself from any other process on the host reporting on
its behalf; without it a beat is refused and the CTX% cell shows `-`. It
also
prints nothing at all: a codex hook's stdout is fed to the model as a
developer message, so a status line here would be context the reporter
itself added.

Two readings never arrive. Marvel holds the previous figure instead of
publishing a zero when the rollout's newest record is the all-zero
sample codex writes at compaction, and when a large tool output has
pushed the newest real record beyond the tail marvel reads. Occupancy
only rises within a compaction generation, so a stale reading is safe
where a zero one is not.

### How a claude seat gets the director MCP server

marvel does not write a director entry for a claude seat. For codex it seeds
`[mcp_servers.director]` from your own codex config (see above); for claude it
passes no MCP configuration at all: its claude adapter projects policy settings
and `--setting-sources`, and nothing about MCP servers. A claude seat reaches
the bus only if the role's own command or your Claude configuration gives it the
director server. Two ways work today; the first, a launcher that passes the
server inline, is the one to use.

**Recommended: the role command is a launcher that passes the server inline.** The launcher
ends in `exec claude ... --strict-mcp-config --mcp-config '<json>'`, where the
JSON names one server, `director`, whose command is the director shim and whose
`env` map carries the seat's identity. The shape, with placeholders:

```json
{"mcpServers":{"director":{
  "command":"<path to the director-mcp shim>",
  "env":{
    "DIRECTOR_AGENT_ID":"<the seat's MARVEL_SESSION>",
    "DIRECTOR_ROLE":"<the seat's MARVEL_ROLE>",
    "DIRECTOR_TEAM":"<the seat's MARVEL_TEAM>",
    "DIRECTOR_WORKSPACE":"<the seat's MARVEL_WORKSPACE>",
    "NATS_URL":"<the bus url>"
  }}}}
```

The launcher can add `DIRECTOR_CUE`, `DIRECTOR_PREDECESSOR` and, for a seat with
a global address, `DIRECTOR_GLOBAL_DOMAIN`, `DIRECTOR_CLUSTER` and
`DIRECTOR_GLOBAL_ROLE`. It takes the values from the environment marvel
constructs for the seat (above). The `mcp_json` assignment in
director's `cast-launch.sh` writes this map.
`--strict-mcp-config` makes claude load only this
file, so no project-scoped entry adds a second director server. To point the
launcher at a shim kept elsewhere, set the variable the launcher reads for its
path (in director's launcher, `DIRECTOR_SHIM_BIN`, defaulting to `director-mcp`
under `~/.director/bin`). `DIRECTOR_ROLE` is set here by the launcher, not by
marvel, as the section on the seat's environment says.

**The operator's own Claude configuration.** Claude Code also
loads MCP servers recorded under `projects.<directory>.mcpServers` in its own
user config file, for the directory a seat starts in (the layout is described in
`docs/design/seat-bootstrap.md`, which checked it against one Claude Code
release). A director entry there reaches any claude seat started in that
directory. marvel neither writes nor reads it. It is your own Claude
configuration, something you may choose to keep, and never a step that a seat,
a role or a lab kit asks a user to take.

`marvel doctor` checks one thing here. A role names the shim if it sets a
`DIRECTOR_` key in its `runtime.env`, or has `director-mcp` or
`development-channels` in its command or args; if any role in the manifest does,
doctor fails when `director-mcp` is not on `PATH`. It does not read your Claude configuration.

`docs/design/seat-bootstrap.md` describes marvel projecting the server itself,
from a `claude.director_mcp` entry in the cluster config, and skipping it when
the role or your configuration already supplies one. That design is not built at
this release (it is step SB-4M in that document), so do not rely on it.

### Seat identity in harness telemetry

A harness's own telemetry says which harness session it came from and
nothing about which seat. For claude and codex seats, marvel sets
`OTEL_RESOURCE_ATTRIBUTES` at launch, so whatever telemetry the harness
exports carries the seat's identity as resource attributes:

| key | value | left out when |
|---|---|---|
| `marvel.workspace`, `marvel.team`, `marvel.role`, `marvel.session` | the session's names | never |
| `marvel.seat` | the seat URI, the same string as `MARVEL_SEAT_URI` | no seat URI was minted |
| `marvel.cluster` | the daemon's cluster entry name | the daemon has none |
| `marvel.system_prompt.sha256` | hash of the `--append-system-prompt` text, claude only | marvel did not pass it or cannot read it (a wrapper command, or the `-file` form) |
| `marvel.first_prompt.sha256` | hash of the first message marvel passed | none was passed |
| `marvel.prompt_artifact.sha256` | the role's `runtime.prompt_artifact_sha256`, 64 hex characters, carried as written | the manifest declares none |

A key with no value is not sent. Values are percent-encoded, and the hashes
are of the exact bytes passed, so no prompt text reaches the environment. The
same two hashes are on the session, as `FirstPromptSha256` and
`SystemPromptSha256` in `marvel get session -o json`.

`runtime.prompt_artifact_sha256` is set by whatever projects the role from a prompt artifact; marvel validates it and passes it through. A change to it shows as drift in the `SPEC` column until the seats of that role are recast.

marvel appends its pairs to the value the role declared in `runtime.env`, or
to the daemon's own `OTEL_RESOURCE_ATTRIBUTES` when the role declares none. A
`marvel.` key in either is dropped, with a line in `marvel daemon logs` naming
the key and not the value, because marvel owns that namespace.

marvel does not turn telemetry on, name an exporter or set an endpoint. With
telemetry off the attribute does nothing; turning it on stays the host's
choice. opencode, crush and the generic adapter are not stamped.

### Task key

A session can carry a task key: the id of the bd ticket or the ask it works
on, such as `aae-orc-p0xrm` or `I-100`. It is the fleet's form of the A2A
attribute `a2a.task.id`. The key is optional, one to 128 characters with no
spaces, and it is set when the session is created and does not change.

Set it on a role in the manifest, and every session of that role carries it:

```toml
[[team.role]]
name = "builder"
task = "aae-orc-p0xrm"
```

or on a one-off session:

```bash
marvel run --task I-100 claude
```

`marvel get sessions -o json` shows it as `task` on each session that has one,
and omits the field on the rest. Every event that names a session carries the
same `task`, including the session's `session.created` and `session.deleted`;
`marvel events` prints it as `[task <id>]` at the end of the message. The table
has no column for it, and marvel does not check that the ticket or ask exists.

### Watch mode

```bash
marvel get sessions -w
```

Live-updating dashboard. Sort by pressing keys: `c` (context %), `p`
(CPU), `m` (memory), `n` (name), `r` (runtime), `R` (role), `g`
(generation), `t` (team). `j` and `k`, or the down and up arrow keys, move the cursor.
Enter opens the selected session; on a remote cluster's row it prints the
attach command and runs nothing. The status line under the table shows the
`marvel attach` command for the session, with `--cluster` for a row from
another cluster or when the watch was given one `--cluster`, and `i` shows the tmux command behind it. Press `?` for the
full key list, `q` to quit.

To leave an opened session without stopping its agent, press Ctrl-B, then d.
Typing exit or Ctrl-D in the session stops the agent. The keys differ a little
when the watch runs inside tmux; see [Open a session and leave it](#open-a-session-and-leave-it).

**When to use:** Monitoring a running team, watching shifts progress,
observing health state changes in real time.

### Open a session and leave it

Enter in the watch, and `marvel attach <desk|key|name>`, open a session's tmux
pane, which puts you inside tmux, and tmux may be new to you. Know this before
you open one: **typing exit or Ctrl-D in the session ends the agent's process and
stops the agent.** To leave and keep the agent running, detach from tmux with
Ctrl-B, then d (press Ctrl-B, release it, then press d).

marvel sets no tmux prefix. Ctrl-B is tmux's default, and a prefix set in your
own tmux configuration replaces it in every row below. Where the keys take you
depends on where the watch or `marvel attach` ran:

| Where it ran | What it does | To leave and keep the agent running |
|---|---|---|
| Outside tmux | The watch runs `tmux attach` as a child and waits for it. `marvel attach` replaces itself with `tmux attach` | Ctrl-B d detaches. The watch comes back; after `marvel attach` you are back at your shell |
| Inside marvel's own tmux server | Runs `tmux switch-client`; your tmux client moves to the session | Ctrl-B L switches back to the session you came from. Ctrl-B d detaches from tmux altogether and does not return to the watch |
| Inside another tmux server | Opens a new window of that server running `tmux attach` | Ctrl-B p moves to the previous window and leaves the session attached. Ctrl-B Ctrl-B d detaches the session and closes its window. Ctrl-B d detaches your own tmux instead |

What was measured. Each row was run on scratch tmux servers (tmux 3.7b, macOS,
default configuration, no marvel daemon) with a pseudo-terminal standing in for
the person typing, and a shell standing in for the agent:

- Outside tmux: Ctrl-B d detached the client and the attach child exited, so the
  watch's terminal came back. With the tmux client as the process itself, as
  `marvel attach` runs it, Ctrl-B d ended that process. `exit` and Ctrl-D each
  ended the pane's process; the pane was left dead, with marvel's
  `remain-on-exit on` set.
- Inside marvel's tmux: after `switch-client` the client was on the session.
  Ctrl-B L put it back on the watch's session. Ctrl-B d removed the client and
  its terminal process ended; the agent's pane was still alive.
- Inside another tmux: the new window held one client of marvel's server. Ctrl-B d
  detached the outer client, and the inner client stayed attached. Ctrl-B p
  returned to the watch's window with the inner client still attached. Ctrl-B
  Ctrl-B d detached the inner client and the window closed. Ctrl-B & then y
  (close the window, with a pause before y) closed it and the agent's pane was
  still alive.

These were not measured: a remote cluster over ssh, a real agent harness (a shell stood in),
a prefix other than Ctrl-B, and any tmux version other than 3.7b. The keys for
those rows follow from tmux's own defaults and have not been run.

On a remote cluster the attach command is printed and not run. It is an ssh
command. marvel does not require ssh on the host, and on macOS it is off by
default, so treat the printed line as a convenience for a host where ssh already
works, not a supported path.

### Capture pane content

```bash
marvel capture dev/squad-worker-g1-0
```

Returns the current visible content of the agent's tmux pane. This is
how you see what an agent is doing without attaching to its pane.

With scrollback:
```bash
marvel capture dev/squad-worker-g1-0 -S -100 -E 0
```

**When to use:** Checking on a specific agent's progress, debugging a
stuck agent, reviewing output without interrupting the agent.

### Inject keystrokes

```bash
marvel inject dev/squad-worker-g1-0 "review the auth module" -e
```

Sends text to the agent's pane as if typed at the keyboard. The `-e` flag
appends Enter. The `-l` flag (default: true) sends keys literally.

```bash
# Send without Enter (type but don't submit)
marvel inject dev/squad-worker-g1-0 "partial text"

# Press a key, rather than type its name
marvel inject dev/squad-worker-g1-0 --key C-c
marvel inject dev/squad-worker-g1-0 --key Enter

# Type, then press Enter
marvel inject dev/squad-worker-g1-0 "review the auth module" --key Enter
```

**Use `--key` for control keys.** Because text is literal by default, a key
name given as text types its characters instead of pressing it. Injecting the
word `Enter` appends five characters to a Claude draft, and on a codex
approval menu it matches nothing, cancels the pending command, and returns the
seat to a clean idle prompt that still reports healthy: the seat records a
refusal the agent never made and nothing in the control plane shows it.

`marvel inject <key> Enter` is therefore refused, with the three working forms
in the error. The refusal is on the default only. If you genuinely mean to
send the word, `--literal` says so explicitly and is believed.

**When to use:** Giving an agent a task, interrupting a stuck agent,
sending Ctrl-C to stop a runaway process. This is the "executive
privilege" operation: you're typing into another agent's terminal.

## Revoking a session's token

Each session reports with a token marvel mints for it at spawn. To stop one
seat's token from working while leaving the seat running:

```sh
marvel session revoke dev/squad-worker-g1-0
```

From then on every daemon call the seat makes with that token is refused:
heartbeats, bus beats, account calls, `broker.token`, `run-sandboxed` and
`handoff put`. A heartbeat, bus beat or account reading is refused with the code
`revoked`. No new token reaches the seat, so replace it with `marvel shift
dev/squad --session dev/squad-worker-g1-0 --no-handoff`: the seat can no longer
send a handoff. A role with a heartbeat healthcheck stops seeing beats from the
revoked seat, and its restart policy acts on it.

Broker tokens the seat already holds last until their own end, so replace the
seat promptly. The command prints the `shift` line, aimed at the daemon it
reached, only when a shift would replace the seat; otherwise it says why not.
A printed replacement line does not retain a one-command `SSH_AUTH_SOCK` or
`HOME` override. Repeat those overrides, or supply the intended `--identity`,
when running it. If a shift would replace the seat but the resolved
marvel home is refused by `--marvel-home`, the command explains why and prints
no `shift` line. If the home cannot be resolved, it is omitted from the printed
command.

Up to eight revoked tokens are kept per session, and those are the ones named
`revoked`. A repeat revoke adds none, because nothing was given the token the
first one put in place. If a revoke reports that the record was not saved, run
it again: until it succeeds, a daemon restart would accept the old token.

Who may revoke: an admin key over the remote path, or a local caller the
daemon classes as outside its seats and children. A plain terminal on the
daemon's computer is the usual local way. The daemon refuses a local caller it
classes as inside a seat, detached from one, started by the daemon, or
unknown, and logs the refusal. The class is read from the caller's processes.
It guards against a revoke made by mistake; it is not an access control
between programs of the same user. Where the daemon is pid 1, as in a
container, a local shell is refused too; use the remote admin path.

`marvel describe session`
shows when the token was issued and how many revoked tokens are kept (up to
eight); it shows no token and no hash, and `get sessions` does not either.

Each refusal has its own event kind and wire code:

| Token presented | Event | Code |
|---|---|---|
| none, and the session has one | `heartbeat.refused` | `unauthorized` |
| a revoked one | `heartbeat.revoked` | `revoked` |
| one the record does not know | `heartbeat.stale` | `stale` |

A filter on `heartbeat.refused` no longer sees stale tokens; add
`heartbeat.stale`. The revoke itself is recorded as `heartbeat.revoked.issued`.

A token used after its session ended, or while it was ending, is still accepted.
It is recorded as `heartbeat.after-end` on the three report calls only:
heartbeats, bus beats and account readings.

## Events

```bash
marvel events                             # the last 100
marvel events --follow                    # live tail
marvel events --warnings                  # warning severity only
marvel events --workspace dev             # scope to a workspace
marvel events --kind session.crashed      # one kind
```

Two families share the ring. Control-plane kinds report what marvel did
to a session; `agent.*` kinds report what the agent inside it did, and
appear only for sessions whose runtime marvel can observe.

`--kind` on a name that does not exist prints no events rather than an
error, so a typo and "this never happened" produce the same table. Ask
for the catalog rather than guessing:

```bash
marvel events --list-kinds
```

It needs no daemon, and it is generated from the same constants the ring
emits, so it cannot describe kinds this binary does not have. When a
`--kind` filter matches nothing and the name is not one marvel declares,
the command says so on stderr.

Each `session.created` event carries the host's free memory when the host can
give a reading: its message reads `pane %<id>, host free memory N%`. On macOS
that is the kernel's free-memory level, and on Linux it is `MemAvailable` over
`MemTotal`, as a whole percentage. A host with no reading, or another OS, prints
the message without the clause. It is a diagnostic only: marvel holds no cap,
floor or gate on it.

## Scaling

```bash
marvel scale dev/squad --role worker --replicas 5
```

The reconciler creates or removes sessions to match the new count.
Scale down removes the oldest sessions first, by creation time, so the
newest survive.

**When to use:** Increasing capacity for a burst of work, scaling
down after a sprint, adjusting team composition.

### Scale is refused during a shift

While a team is shifting, `marvel scale` on that team is refused for every
role, and nothing changes:

```
team dev/squad: shift in progress, cannot scale
```

The daemon checks this before it reads the role, so a typo in `--role` shows
the same refusal. To see whether a shift is running, read `Shift.Phase` in the
JSON of `marvel describe team dev/squad` (`checking`, `launching` or `draining`; empty
means none), or watch the GEN column in `marvel get sessions -w`.

What to do: wait for the shift to finish, then run the same `marvel scale`
again. A shift that does not reach readiness within its timeout is aborted and
rolled back, which also clears the refusal. The timeout is 10 minutes unless the
daemon's `--shift-timeout` or `MARVEL_SHIFT_TIMEOUT` sets another. Scaling is
not queued behind the shift, so a script that scales a team it also shifts has
to retry after the shift.

## Shifts

A shift is a rolling replacement of all sessions with fresh ones.

```bash
# Shift the whole team (workers first, supervisor last)
marvel shift dev/squad

# Shift only one role
marvel shift dev/squad --role worker
```

Watch the shift in progress:
```bash
marvel get sessions -w
```

The GEN column increments. New-gen sessions launch, become ready,
then every older seat of the shifted role drains, one per reconciler tick,
oldest first. A role's seats can sit at an older generation than the
team's previous one after an earlier `--role` shift of another role; they
drain all the same.

**When to use:** Context windows are filling up. Agents have been
running long enough that their context is stale. A configuration
change needs to propagate. You want fresh agents without losing
the team structure.

### Automatic shifts

A role can also shift itself. Declare a `[team.role.shift]` table and marvel
decides when a seat of that role is due, so nobody has to run `marvel shift`
by hand. Two conditions exist, and the table takes one directly or a list under
`any`, where the first condition that holds acts:

- `on = "context-pressure"` with `headroom_tokens`: the seat's remaining
  context has fallen to that many tokens. Declare `runtime.context_window`:
  with it, `apply` refuses a `headroom_tokens` at or above the window. Without
  it, a headroom at or above the window that marvel resolves at runtime makes
  the condition hold on the first fresh reading.
- `on = "max-age"` with `max_age`: the seat is older than that (at least 15
  minutes). It is the backstop for a seat whose context marvel cannot meter, or
  one stuck at a prompt that never fills its context. `quiet_for` (default 5m)
  waits for the seat to go quiet first, and `max_defer` (default 30m) is how
  long past `max_age` marvel waits for that before it asks anyway, however busy
  the seat is.

marvel never replaces a seat that has not written its handoff. When a condition
holds it types a request into the pane, naming the handoff path, the marker and
the window when the role declares them, and records
`team.shift-handoff-requested`. It then watches the handoff file. When the last
non-empty line is `handoff_marker`, the shift starts and the successor gets
`MARVEL_PREDECESSOR`. Only a regular file counts: a handoff path that is a
symlink never completes. The file must also have been written after the request
(its modification time, compared to the second): a marker left by an earlier
handoff does not start the shift, and the seat has to write the handoff again. If the window (`handoff_window`, default 5m) ends with no
marker, or the role declares no handoff path, marvel records
`team.shift-handoff-missing` and leaves the seat running; the team's supervisor
decides whether to call `marvel shift`.

A seat that marvel restarts after a crash or a failed health check also starts with `MARVEL_PREDECESSOR` naming the seat it replaces, so its bus shim resumes where that seat stopped and the mail waiting for it is delivered; without the name, the mail waited until it expired.

While the request stays escalated, marvel tells the supervisor again, backing
off so a request nobody decides does not send one notice a window for days. The
escalation and the first three repeats go one window apart, then the gap
doubles with each send up to 24 hours, and the notices never stop on their own.
`handoff_repeat_flat` (a whole number, at least 1, default 3) and
`handoff_repeat_ceiling` (a duration, default `24h`) on the shift block change
that. A ceiling shorter than the window is read as the window.

These events carry the condition that asked (`cause`: `max-age` or
`context-pressure`) and the generation the seat itself runs at, which can be
behind the team's. `team.shift-handoff-missing` carries `reason` `window-expired`
and `team.shift-autotriggered` carries `reason` `marker`. A request that stops
holding its role's slot without a shift, because the seat it asked is gone or
was replaced or because the role's policy no longer declares the condition,
records `team.shift-hold-released` with `reason` `seat-gone` or
`policy-removed`. `marvel describe team` shows each pending request with when
it was made and, once escalated, `escalated_at`.

An apply that removes the role's whole shift block also drops a request you made
with `marvel shift`, and one made to repair a bus credential. The event says so
and names the `marvel shift` command to run.

A seat that cannot write a file on the daemon host, such as one in a read-only
sandbox, can hand off through the daemon instead. `marvel handoff put` reads the
handoff text from stdin, and `marvel mcp handoff` serves the same call as an MCP
tool named `submit_handoff(text)` for a harness that has no shell tool. Both
send the text to the daemon with the seat's own heartbeat token, so a seat can
write only its own handoff, and the daemon writes the role's declared handoff
file, ending with the marker. The text is capped at 64 KiB, and the daemon takes
it only while the seat holds a pending handoff request that has not escalated,
from max age or from context pressure, or a retire notice, and only on its local
socket. The daemon records `handoff.put` (or `handoff.put-refused` with the
reason), and the shift then starts on the marker, as it does for a file the seat
writes itself. The daemon does not check that receipt before it shifts. `marvel mcp handoff` is
started by the seat's harness, dials only the `MARVEL_SOCKET` of its own
environment, and refuses `--socket`, `--cluster` and `--identity`.

A role asks marvel to give its seat that tool with `handoff_via = "tool"` on the
shift table, beside `handoff` and `handoff_marker`, which it needs because marvel
writes the declared file. The request notice then names the tool and the window,
and no path: `shift: max age reached; call submit_handoff with your handoff; you
have 5m0s`. For a codex role marvel seeds the `marvel-handoff` server into the
seat's config. `apply` refuses the key for a harness that cannot be given the
tool, naming the role and the runtime: crush and opencode today (opencode's half
is not built before its section 5 check has run), as well as claude, goose and
the generic adapter. A value other than `"tool"` is refused. A retirement still
asks for a file, not the tool.

```toml
[team.role.shift]
handoff = "~/.marvel-handoffs/{session}.md"
handoff_marker = "END HANDOFF"
handoff_window = "5m"
any = [
  { on = "context-pressure", headroom_tokens = 120000 },
  { on = "max-age", max_age = "8h", quiet_for = "5m", max_defer = "30m" },
]
```

`examples/auto-shift-max-age.toml` is this role as a runnable manifest, and
`marvel events` shows each step.

Two notices come from the reading side:

- `apply` writes two advisories to the daemon's log, not to its own output. An
  interactive role with one replica and no max-age trigger gets one saying that
  a seat of it runs until something else ends it. A context-pressure arm
  without `runtime.context_window` gets the other. Neither refuses the
  manifest.
- If a max-age request passes `max_defer` and the escalation never reached the
  team's supervisor, marvel records `team.shift-request-stuck` once. The seat
  may never have been asked and nobody was told. It only reports: marvel does
  not retry or shift on it.

`apply` refuses:

- a max-age condition on a headless role, or on a role with more than one
  replica;
- a context-pressure condition on a role that declares no `handoff` and
  `handoff_marker`;
- `handoff` without `handoff_marker`, or the reverse;
- keys this marvel does not know.

## Account failover: what a policy would do

A manifest's `failovers` section says when a team should move from one login to
another (the schema is in
[account-failover-policy.md](design/account-failover-policy.md), section 2).
The daemon evaluates each enabled policy and records its decision. It moves
nothing: no seat is shifted, restarted or given another login, in either
`dry-run` or `enabled` mode. The part that moves a team is not built.

A policy is evaluated once a minute and whenever a new reading of one of its
accounts arrives. A disabled policy is not evaluated.

```sh
marvel get failovers                  # ON, DECISION, READING and PROPOSED per policy
marvel describe failover demo/nights  # the policy and its last 20 changes
marvel events                         # failover.proposed, failback.proposed, failover.proposal-ended, failover.no-target-stuck
```

A decision is `hold: <reason>` or `propose: failover` / `propose: failback`;
section 4 of the design lists the reasons. A proposal is put on the event ring
when it starts, again once per `cooldown` while it lasts, and
`failover.proposal-ended` follows when it stops.

`failover.no-target-stuck` is a warning for a policy that has held as
`no-target` for 30 minutes while a metered target has no reading, or only a
stale one. It is sent once, and again only after the stretch has ended and
started over. The stretch ends when no metered target is refused for want of a reading,
even if the hold stays `no-target`, and when the decision becomes anything else
except `stale` or `no-reading`. Those two are about the current account's
reading: they neither end the stretch nor send the warning, and the time they
take counts toward the 30 minutes. A change to the policy's account list, or
disabling it, ends the stretch. A daemon restart starts the 30 minutes again.
A primary that was never read sends none, and when all readings stop there is
no warning either, because the policy no longer wants to move.

Two files per policy under `~/.marvel/failover/<workspace>/<policy>/` survive a
restart. `decisions.jsonl` gets a line when the decision, its reason, its
accounts or the policy's mode changes (a new percentage alone adds none), and
repeats the current decision when the last line is more than an hour old. So a
line holds until the next one, and a gap of more than an hour and a few minutes
means the policy was not evaluated: the daemon was down or the cluster
suspended. A `disabled` line stands until the next line and is not repeated.
`proposals.jsonl` gets a line when a proposal is entered and when it is left. A
proposal can be entered again after a stale reading, so the number of entries is
not a number of moves. With `when: reset` a failback proposal rests on the reset
recorded at failover and has no percentage (section 6 of the design). Read
`decisions.jsonl` to judge a week of dry run. `get failovers` shows dashes after
a restart until the first evaluation.

A line that cannot be written is kept and retried, and `get failovers` shows
`(2 lines owed)` beside the decision until it is written. A dry-run decision
line owed when the daemon stops may be lost. Each file owes at most 1000 lines;
past that the oldest are dropped and the daemon log says how many. A file that
cannot be opened to read back is tried again at each evaluation, and nothing is
written for that policy until both files have been opened; decisions and proposal
events carry on meanwhile. A clock set back by more than a minute writes the
current decision once more, so times in `decisions.jsonl` can step backwards.

Readings come from the seats running on an account. An account no seat runs on
has none, so it shows `no-reading` or `stale` and is never proposed as a metered
target. Declare a login that sends no usable reading (an Enterprise login today)
with `metered` left true, the default, so no move onto it is proposed.

## Connecting to remote daemons

### Named clusters (recommended)

```bash
# Add a remote cluster
marvel config add-cluster <host> mrvl://<host>
marvel config add-cluster staging mrvl://deploy@staging:7000

# List clusters
marvel config list

# Switch to a remote cluster
marvel config use-cluster <host>

# All commands now go to the remote daemon
marvel get sessions
marvel capture prod/squad-worker-g1-0
```

### Explicit cluster per command

```bash
marvel get sessions --cluster <host>
marvel capture prod/squad-worker-g1-0 --cluster staging
```

### Reading several clusters

`get sessions` can read more than one cluster in one command. Reads only:
every write still names one cluster.

```bash
# Two named clusters
marvel get sessions --cluster staging,prod

# Every cluster in the client config
marvel get sessions --all-clusters

# Watch across clusters
marvel get sessions --all-clusters -w

# One document for the set
marvel get sessions --all-clusters -o json
```

Each cluster is read in parallel under its own 10 second timer, so one slow
cluster does not hold up the rest. The table gains a KEY column of
`<cluster>:<workspace>/<name>`, and each cluster prints one status line on
stderr with its outcome (`answered`, `unreachable`, `no_answer_in_time`,
`auth_refused` and so on). A cluster that fails shows its line and leaves the
other rows alone.

Two config entries can reach one daemon. When they have the same address,
marvel dials once, and the second entry reads `same_daemon` and adds no rows.
When they reach the same socket or the same verified host key, both are read.
If the daemon reports the same pid and start time to each, the second entry
reads `same_daemon`, names the first, and shows only the rows the first did
not. If the two readings do not agree, or the timer ran out, both entries stay
separate and both sets of rows show.

With `-o json` or `-o yaml` the output is one object,
`{"clusters": [...], "sessions": [...]}`: one record per cluster with its
outcome, and the rows of the clusters that answered, each with a `cluster`
field; the status lines are not printed. `-o` and `-w` cannot be combined.

The exit code is 0 when every cluster answered, 10 when some did and some did
not, and the failure's own code when none answered for one reason (5 an
unusable answer, 6 unreachable, 7 no answer in time, 8 auth refused, 9 host
key). It is 11 when none answered and the reasons differ. A cluster that is
still starting also gives 10, even when every cluster returned rows. `--cluster` with a list and
`--all-clusters` apply to `get sessions` only, cannot be combined with each
other or with `--socket` or `--identity`, and are refused inside a marvel seat.

### Explicit address (advanced)

```bash
marvel get sessions --socket mrvl://<host>
marvel get sessions --socket ~/.marvel/run/dev.sock
```

`--socket` takes either an `mrvl://` address or a Unix socket path. With
neither `--socket` nor `--cluster`, marvel uses `MARVEL_SOCKET` if set and
otherwise `~/.marvel/run/marvel.sock`. An explicit `--cluster` outranks
`MARVEL_SOCKET`, and a name that matches no cluster is refused rather than
sent to the daemon the variable names.

That default follows `HOME`, which is how you run more than one daemon on one
machine: give each its own `HOME` and each gets its own control socket and its
own tmux server, with neither able to see the other's sessions. `marvel config
list` shows the resolved default, and `marvel config tmux-server` prints the
tmux server name for scripts that need `tmux -L`.

## Deleting resources

```bash
# Kill a specific session
marvel kill dev/squad-worker-g1-0

# Delete a team and all its sessions
marvel delete team dev/squad

# Delete a workspace and everything in it
marvel delete workspace dev
```

### Removing the teams a manifest no longer names

`marvel work` only reaches the teams a manifest names. Drop a team from the
file and it keeps running until someone deletes it. `--prune` removes it:

```bash
# Preview what would be removed. Writes nothing.
marvel plan -f demo.toml --prune

# Apply the manifest and remove the teams it no longer names
marvel work demo.toml --prune
```

`plan` takes the manifest with `-f`; `work` takes it as its argument. `plan -f`
needs `--prune`, and takes no workspace/team argument.

**What is removed.** Only a team that this file put there and that no other
file names. marvel records each applied team's manifest source (the host and
the resolved path of the file), and a team is removed only when this file is
its sole source and the file no longer names it. The preview and the apply
read the same rules, and the apply recomputes the set when it runs, so run the
preview first if you want to see the set, but it is optional.

**What the preview prints.** `marvel plan` prints to stdout a line
`prune plan for workspace/<name> from <source>`, a line saying the pre-flight
checks are not evaluated, and then these groups, each left out when empty:

- `would delete`: the teams, with seat counts by state and a handoff note:
  `handoff: declared, window <W>` when every role declares a handoff,
  `handoff: none` when none does, `handoff: some roles` otherwise;
- `kept, claimed by another file too`: teams another manifest source also
  names, with the source and when it was applied;
- `kept, unclaimed`: teams applied before claims existed, or by an older
  client. Delete these by hand with `marvel delete team`;
- `kept, holds marvel run sessions`: a team with run sessions is not the
  manifest's to remove;
- `deferred`: a team that cannot go yet, with the reason, for example a live
  headless seat or a shift in progress;
- `named by this file and held`: teams the file still names that re-apply
  converges.

With `--detailed-exitcode`, `plan` exits 2 when something would be deleted. A
daemon without the preview answers an error and `plan` exits 1.

**What `work --prune` prints.** After `workspace/<name> ready` on stdout, one
line per team: `pruned <team>` for a team deleted now, `draining <team>` for a
team whose seats are still leaving (it is deleted once they have gone), and
`not pruned <team>` with the reason for a team the final check kept or
deferred. `pruned: nothing` prints when no team was removed. Apply advisories
still print as `warning:` lines on stderr. `work --prune` exits 1 and applies
nothing when marvel cannot work out the manifest's source. Against a daemon
that predates `--prune`, the apply stands, nothing is pruned, and the command
exits 1 with a message saying so.

**The handoff goes first.** A seat that is running and interactive is asked
for its handoff before its pane is killed, whether it is removed by a prune,
by a scale-down or because its role was dropped from the manifest. marvel types
into the pane a notice that begins `retire: this seat is being removed; write
your handoff now`, with the role's `shift.handoff` path, marker and window
appended when the role declares them. The pane is killed one reconcile tick
after the marker appears, or when the window ends: the role's `handoff_window`,
5 minutes by default. A role with no handoff path gets the notice without a
path and the same 5 minute window, and a seat of a role the manifest dropped
gets that plain window too. A prune runs all its seats' windows at once.

Before the kill, marvel saves the pane's last 500 lines to
`<marvel home>/retired/<workspace>/<name>-<stamp>.txt`, so what the seat had on
screen survives a seat that did not answer. marvel never deletes a handoff
file. Each retirement records `session.retired` with the outcome
`handoff-written`, `handoff-missing` or `not-asked`, and a pruned team records
`team.pruned`.

A running headless seat is not asked, because a headless run reads no
keystrokes; a team with one is deferred by a prune, and a seat that is not
running is deleted at once.

## Finished rows of roles out of service

A succeeded, failed or crashed row with no pane is a record of a run. When its
role is out of service, marvel deletes it seven days after the controller first
sees it finished and records `session.expired`. A failed row that still has a live pane is a seat, not a
record: it is never expired, and removing its role ends it at once.
At `replicas = 0` a failed row with a live pane that the scale-down leaves keeps running until something else ends it, such as deleting the session, a shift that covers the role, or removing the role.

A role is out of service when it has been removed from the
manifest, or is declared at `replicas = 0` and the row holds no replica slot. A
role declared at `replicas` above 0 never loses a row to age. The seven days are
fixed; there is no setting for them.

- The seven days start when the controller first sees the finished row, not
  when the run ended. A row that had already finished at an upgrade counts from
  the first sight after it.
- A removed role's finished rows stay listed until seven days after they were
  first seen, so a row first seen longer ago than that goes on the next pass.
  The same holds when a role is set to 0.
- Seven days is the longest marvel keeps such a row, not a promise to keep it
  that long. A bad apply that removes a role for even one reconciliation pass,
  followed by its rollback, declares the role again, and so deletes that role's
  kept rows. Other actions delete it sooner, among them: declaring a removed role
  again, a newer crash in the same role or raising a role from 0 (crashed rows
  only), the next firing of a scheduled role, a shift that covers the role, a
  finished team prune, and deleting the session, team or workspace.
- Scaling a role to 0 is unchanged. It deletes rows oldest first until no row
  holds a slot, so every finished row older than the last live seat is deleted
  over the following reconciliation passes. For a role without a schedule, a
  pending, running or crash-loop seat holds a replica slot, and so does a
  headless run that succeeded or exited 78. While any row still holds a slot,
  each reconciliation pass deletes the oldest remaining rows, up to one for each
  counted slot, so a finished run of either kind and every finished row older
  than it go over the following passes, even with no live seat. A finished row
  that holds no slot also expires seven days after the controller first sees it
  finished, if the scale-down has not deleted it sooner.
- A scheduled role at `replicas = 0` counts a row's slot by firing, so a past
  run expires. For a scheduled role, while a current-firing row holds a slot,
  the same oldest-first scale-down can delete older finished firings before
  seven-day expiry. When marvel attempts to start the next firing, it first
  drops the role's earlier finished rows at any age; the run history in
  `describe team` keeps their runs, up to its limit.
- A scheduled role keeps its run history in `describe team` while it is
  declared with a schedule. Removing the role or its schedule drops the
  history. An unscheduled row leaves only the event.
- Rows made by `marvel run` never expire. One that names a declared role is
  still counted with that role, so a scale-down, a shift, a health restart or
  the next firing can delete it, and a new seat or a newer crash in that role
  drops it if it has crashed. A scale-down, a shift or a health restart can end
  one that is still running.
- The time `session.expired` gives after "ended" is when the controller first
  saw the row finished.
- Age is read from the wall clock, so a forward jump of that clock can expire a
  row first seen shortly before it.

## Reclaiming leftover tmux state

A restarted daemon adopts the panes it has records for and **leaves the rest
running**. It does not destroy tmux state it does not recognise, because that
state may be another daemon's live fleet. What it left is reported as a
`reconcile.left` warning, visible in `marvel events`.

Two deliberate paths reclaim it. Neither is automatic:

```bash
marvel reap             # list what this daemon does not own, destroy nothing
marvel reap --confirm   # destroy it
marvel daemon --reclaim # kill unrecognised state at startup instead of leaving it
```

`--reclaim` runs with nobody watching, so it leaves any session a tmux client
is attached to, with all its panes, and records a `reconcile.left` warning. It
also leaves the session when tmux cannot say who is attached. `reap --confirm`
follows a list you have seen and does not make this exception. A client attached
to a grouped session does not count for the marvel session it shares windows
with, so `--reclaim` can still destroy that one.

`marvel reap` on its own is a query. The listing warns that candidates may
belong to another running daemon, which is worth taking literally: check before
confirming.

Marvel never destroys a pane it did not create. Every pane it makes carries a
tmux marker, and the destructive paths consider only marked panes, so tmux's
own base shell pane and any pane you opened by hand inside a marvel session
are both safe. A healthy fleet reports nothing to reap.

Panes created by marvel builds older than this marker carry none, so they are
left alone rather than destroyed. That means a genuine orphan from an older
build is not reapable; clean those up with `tmux -L "$(marvel config
tmux-server)" kill-pane -t <pane>`.

## Version and upgrade

```bash
marvel version                  # show version and channel
marvel upgrade                  # upgrade to latest
marvel upgrade --version v0.2.0 # pin to a specific version
```

If installed via Homebrew, `marvel upgrade` runs `brew upgrade` automatically.
