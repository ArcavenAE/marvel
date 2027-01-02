# Marvel — Agent Orchestration Control Plane

@.claude/rules/_index.md

## What This Is

A control plane for AI agent workloads. Written in Go. Manages the
lifecycle of agent sessions running in tmux panes: scheduling,
configuration, process management, health monitoring, persistence, and
remote access over `mrvl://`.

The governing frame is the **agentic resource matrix**. The resources of
agentic work are context, spend, cache locality, access, and authority;
compute is one row of seventeen, not the frame. Kubernetes schedules
containers by CPU and memory. Marvel governs agents by this matrix.
Ratified 2026-08-01: `_kos/nodes/bedrock/elem-agentic-resource-matrix.yaml`.

Enforcement has three loci, in maturity order:

1. **Environment construction at spawn** (BUILT). Adapters construct the
   process environment; permission-through-environment.
2. **Runtime admission and metering** (FIRST BRICK SHIPPED). Manifest-
   declared team budgets refuse over-budget work at the operator verbs
   (`internal/admission`, PR #101); full metering remains open.
3. **Mid-flight revocation** (MISSING). The M1 authority model is its
   prerequisite.

## Build / Run / Test

Requires: Go 1.25+, `just`, `tmux`.

```sh
just build          # go build ./cmd/...
just test           # go test ./...
just lint           # golangci-lint run ./...
just fmt            # gofumpt formatting
```

### Testing a daemon by hand

When testing a daemon by hand, unset every `MARVEL_*` variable and pass
`--socket` explicitly. Before sending anything, confirm the socket path is
one you started.

A seat carries `MARVEL_*` variables that point at the live fleet, and each
one redirects something:

- `MARVEL_SOCKET` sends your client to the live daemon. The client resolves
  its socket as `--socket`, then `MARVEL_SOCKET`, then the selected
  cluster's entry, then the default under `HOME`
  (`cmd/marvel/main.go:62-97`), so pointing `HOME` at a scratch directory
  does not isolate it. A hand-run daemon resolves its own listen path as
  `--socket`, then `MARVEL_SOCKET`, then the default under `HOME`, with no
  cluster step (`main.go:232-235`). It cannot take over the live socket:
  it takes the socket lock before unlinking and fails if the lock is held
  (`internal/daemon/daemon.go:447-457`).
- `MARVEL_TMUX_SOCKET` points a hand-run daemon at the live tmux server
  (`internal/tmux/driver.go:117-133`), where it would adopt or kill the
  fleet's panes. This is the worst of them.
- `MARVEL_BACKEND_OVERLAY_DIR` points it at another overlay directory
  (`internal/session/manager.go:183`).
- `MARVEL_HOME` moves the whole layout root (config, keys, log, state, the
  default socket, the bus store, the tmux server name), so a hand-run daemon
  or client that inherits a seat's value works inside the fleet's root. A seat
  of a daemon running under a non-default root carries it.

Unsetting the whole prefix covers these and any added later.

To run a throwaway daemon, name its root instead of overriding `HOME`:
`MARVEL_HOME=$HOME/.mh-x marvel daemon` (or `marvel --marvel-home
$HOME/.mh-x daemon`) gives it its own socket, state, log, pid file, tmux
server and bus store, with `HOME` and the toolchain caches left alone. The root must be an
absolute path short enough for its `run/marvel.sock` to fit in a unix socket
path. See `docs/design/marvel-home.md`.

Confirm before the first real request. The home-mismatch warning prints
only after a request has run, so make the first call read-only (`$D` is
a scratch directory you created, and the daemon you started listens on
`$D/m.sock`):

```sh
env | grep '^MARVEL_'                          # must print nothing
HOME="$D" marvel --socket "$D/m.sock" bus status   # read-only; no "is rooted at" warning
```

Why: on 2026-10-03 a test meant for a throwaway daemon reached the live
one, because the seat running it inherited `MARVEL_SOCKET`. It was the
client that crossed over, and no harm came of it (#504).

## Resource Model

**Model-only, not implemented:** Pack (ConfigMap), Vault (Secret), Volume
(PVC), Schedule (CronJob), Gateway (Ingress), Readycheck (readiness
Probe). No type, no code, no CLI. They survive in
`elem-k8s-resource-model` as design prose only. `HealthCheckType` has
three values, `heartbeat`, `process-alive` and `bus`, and none of them is
a readiness check, so there is no readiness check to configure.

The k8s mapping below is a **mechanics footnote**, not the frame:
declarative desired state, the reconciliation loop, and typed resources
are the whole inheritance (`elem-k8s-resource-model`, demoted to footnote
2026-08-01). Design attention starts at the resource matrix above.

### Primitives (implemented)

Declared in TOML or YAML manifests, applied with `marvel work`.

| K8s | Marvel | What it is |
|---|---|---|
| Namespace | **Workspace** | Isolation boundary: a project, team, or environment. Scopes every other resource. |
| Pod | **Session** | The atomic unit. One tmux pane running one harness process. Lifecycle pending → running → succeeded/failed, plus crashed and crashloop-backoff. Restartable. |
| Container | **Runtime** | The harness binary, args, and mode, plus `context_window` to override the model-to-window table for CTX%, and `context_feed = "statusline"` to give interactive claude sessions a cooperative CTX% feed via projected statusline hooks + `marvel ctx-forward` (finding-011, `examples/context-feed.toml`). `runtime` names the HARNESS (claude, codex, opencode), never the agent: `elem-runtime-names-harness`. |
| Deployment | **Team** | Heterogeneous roles, each with its own runtime and replica count. Per-role scaling, shifts. Binds a supervisor to its agents. |
| (none) | **Role** | One kind of agent within a team: name, replicas, runtime, restart policy, `max_restarts`, `permissions`, `dangerous_permissions`, `policy`, `supervises` (the teams of its workspace whose role inboxes it may publish to on the local bus, and which may publish to its own; `examples/supervises.toml`), persona, identity, an optional `shift` block for automatic shifts (see below), and on a headless role an optional `schedule` block (ADR-010 Amendment 1, `docs/design/scheduled-runs.md`). The schedule is parsed and validated, with the daylight-saving trap, and carried on the role. The clock (S-3) computes the next due time in the role's zone (spring-gap firings coalesce at the first minute after the gap; across the fall overlap a fixed-time job fires once and a wildcard job runs on real time), advances the role's firing in the store on the reconcile tick, and the reconciler spawns one run per firing: only sessions of the current firing occupy a slot (`OccupiesFiringSlot`), overlap follows `concurrency` (forbid by default), recovery runs at most once inside `starting_deadline`, a failed run spends `retries` and then settles the firing (`on_failure = freeze` freezes until `reset-health`), and the restart policy never charges a scheduled role. A shift launches nothing for a scheduled role. A scheduled role stored before apply refused it (a permission bypass, an unreadable command) loads held at daemon start: it never launches, `describe team` carries a `ScheduleRefused` condition with the reason, and a re-apply of a valid manifest clears it; the team's other roles are unchanged (aae-orc-iyun3). A finished run of a scheduled role is recorded in a bounded per-role history (`ScheduleStatus`, its own bolt bucket), `schedule.stale` fires once per transition when no run has succeeded within `stale_after` (`schedule.fresh` on recovery), a kill or delete of a live run is recorded as `cancelled`, the cluster's `schedule_history_max` (default 50) caps `schedule.history` at apply, and `describe team` shows a schedule block per scheduled role (S-2, #529). |
| Service | **Endpoint** | A named record of `{name, workspace, team}` and nothing else. Created from a manifest `[[endpoint]]` section, read with `marvel get endpoints` and `marvel describe endpoint`. No role field, and no code resolves an endpoint to a session, so it is a name in the store rather than a routing target. Role-based routing waits on director (roadmap M2). |
| ConfigMap | **Policy** | Named Claude Code settings fragment marvel projects into a per-session file the harness reads. Workspace-scoped, referenced by `Role.Policy`. Marvel writes it verbatim and does not interpret it. The fragment is inline `settings` or a `settings_file` path (absolute or `~/`, never both), which marvel reads verbatim at each projection and re-reads on each reconcile; an unreadable file is a `policy.projection-failed` event for the session, not an empty policy. See orc finding-024 and `examples/policy-projection.toml`. |
| Probe (liveness) | **Healthcheck** | `heartbeat` (staleness) or `process-alive`. Failures feed the restart policy. |
| Node | **Host** | A machine running marvel. Local only today; multi-host is roadmap M5. |

### Resource Manifests (TOML)

```toml
# example: a review team with supervisor + reviewers

[workspace]
name = "acme-project"

[[team]]
name = "review-squad"

  [[team.role]]
  name = "supervisor"
  replicas = 1
  permissions = "plan"

    [team.role.runtime]
    image = "claude"
    command = "claude"

  [[team.role]]
  name = "reviewer"
  replicas = 3
  permissions = "plan"

    [team.role.runtime]
    image = "claude"
    command = "claude"
```

Healthchecks, policies, endpoints, and headless launches: see `examples/`.

A role may declare `duties = ["gh.read", "gh.comment"]`, the readiness checks
its seat must pass (`docs/design/seat-readiness.md` section 3). Each names a
check from a fixed library (`api.DutyNames`: `first-turn`, `ack`, `gh.read`,
`gh.comment`, `gh.post`, `jira.read`, `jira.write`); parse refuses any other
name, a repeat, or an empty entry, and does not echo an unknown one. Read duties
only through `config.ResolvedDuties`, which always adds `first-turn` and `ack`
(it reads "every supervised seat" as every seat marvel spawns) and then the
declared duties once each. Nothing consumes duties yet; spawn's default-deny
write (aae-orc-0m1lo) is the first reader.

### Automatic shifts (context pressure, max age)

A role may declare a `shift` block with one condition (`on = ...` on the
table) or a list (`any = [ ... ]`), any-of: the first condition that holds,
in list order, acts. Unknown keys (`action`, `all`, a nested `any`) are
refused at apply. Two triggers exist, context pressure and max age
(`docs/design/shift-trigger-list.md`, marvel#437).

**Context pressure** shifts a role before its context occupancy forces the
harness to auto-compact. The trigger is a token REMAINDER, not a percentage:

```toml
    [team.role.shift]
    on = "context-pressure"
    headroom_tokens = 120000
```

marvel initiates a shift for the role when a live session's occupancy rises
within `headroom_tokens` of its resolved window
(`context_tokens > context_limit - headroom_tokens`). Firing on the level, not
on a post-compaction event, is what lets the shift finish before the harness
compacts; the event arrives one compaction too late (orc finding-016). Set
`headroom_tokens` above the cost of a clean shift (the successor's
launch-to-ready, plus a handoff turn where a handoff is in play).

Scope and limits:

- A resolved window supplies the denominator (`context_limit`); it does not by
  itself arm the trigger. The numerator (`context_tokens`) is filled only for a
  session marvel has an activity channel for: a headless stream, or the
  statusline feed. An interactive claude (the default mode) emits no parseable
  stream, so it needs `runtime.context_feed = "statusline"` before its occupancy
  is ever read. Without it the reading stays 0 and the trigger never arms while
  looking configured (finding-044). `examples/auto-shift.toml` shows the full
  interactive shape (window plus feed).
- Only sessions on a resolved window are metered. An interactive codex seat is
  metered through its seeded hooks (`marvel codex-ctx`), which send the level
  and the window from codex's own record. The headless `codex exec` stream
  reports a running total and gives no level; whether the seeded hooks fire
  under `exec` is unchecked
  (`docs/design/unresolved-window-context-pressure.md`). opencode declares
  no window, so a role on it stays
  operator-shifted unless the operator sets `runtime.context_window` to supply
  a denominator. See `internal/usage/doc.go` and `aae-orc-dc1j` (interactive
  sessions).
- Automatic initiations are capped fleet-wide per reconcile tick
  (`maxAutoShiftsPerTick`) so correlated pressure across roles does not burst
  the shared per-account rate limit at once (`aae-orc-hfc0`). Excess triggers
  wait for a later tick.
- An automatic trigger replaces the one seat that crossed, outside the team's
  shift: a successor starts at the seat's own generation with `Predecessor` set,
  and the seat is deleted once the successor is ready, so its siblings are never
  drained (`docs/design/per-seat-replace.md`). One replacement stands per role,
  two when the second is a context-pressure one. While one stands, `marvel shift`
  and `marvel scale` are refused, and `describe team` lists it under
  `StandingReplacements`. `marvel shift --role` still shifts the whole role.
  Context pressure still shifts without observing a handoff; the seat is
  expected to write one at its own threshold. Example: `examples/auto-shift.toml`.

**Max age** (`{ on = "max-age", max_age = "8h" }`, floor 15m) is the backstop
for a seat context pressure cannot meter or one wedged at a prompt. It never
shifts a seat by itself. Past `max_age` and quiet for `quiet_for` (default 5m, read from the cost and API-time change stamp where the seat has one, else the context feed; marvel#936),
or past `max_age + max_defer` (default 30m) however busy, marvel types a
handoff request into the pane (`team.shift-handoff-requested`). When the file
the role declares in `handoff` (with `{session}` for the session name) ends in
`handoff_marker` and was written after the request (its mtime, to the second), the shift starts. With no marker by the end of
`handoff_window` (default 5m), or no declared file, marvel emits
`team.shift-handoff-missing`, leaves the seat running, and the team's
supervisor decides. The event repeats once per window while the request
stands, and after a daemon restart, because the event ring is in memory; each
repeat reports what the handoff file holds now, including a marker written
after the window, and never clears the escalation. Age runs from spawn: it survives a daemon restart and
starts over on a health restart. A pending request persists with the team.
Requests are per seat, keyed by session: a role may hold several, and a seat
holding a request, or in a standing replacement, is never asked again. The handoff
file itself must be a regular file, not a symlink, FIFO or directory (a
symlinked parent directory is still followed), its path may not contain `..`,
and a session name that is not one path element is refused. marvel reads the
file off the controller lock, so a marker is applied one tick after it is
written; keep the file on a local filesystem. Refused at apply on a headless
role and on a role with replicas > 1 (its shift would drain seats never asked
for a handoff); `marvel scale` refuses raising such a role above 1 the same
way, and scaling it to 0 or 1 is allowed. Example: `examples/auto-shift-max-age.toml`.

Every shift's successor starts with `MARVEL_PREDECESSOR` (the old seat's key)
and, when its predecessor was asked for a handoff,
`MARVEL_HANDOFF_REQUESTED_AT` (RFC 3339, UTC). A first spawn has neither.

A spawn that names no predecessor (a seat new to its team, a replica added by a
scale-up, a new role, a seat re-created after a delete) starts with
`DIRECTOR_START=head`, so director begins its mail at the head. A shift, wake,
crash repair and health restart name a predecessor and leave it unset, a
scheduled run is not asked, and a `DIRECTOR_START` the role's env declares is
never replaced. A team move is not built (aae-orc-z4jmd).

## Architecture

This tree reflects the packages that exist today.

```
cmd/marvel/                 CLI entry point (cobra commands) + table rendering

internal/
  api/                      Resource types + store + persistence
    types.go                Core type definitions (Workspace, Session, Team, Role, Endpoint, Policy, Host)
    manifest.go             Manifest parsing and validation (TOML + YAML)
    store.go                Store struct (L1 in-memory synchronization
                            boundary; reads return value snapshots)
    bolt.go                 L2 durable record: bbolt write-ahead behind the
                            in-memory store. Buckets workspaces/teams/sessions/
                            endpoints/policies/role_health/meta, schema version 1
                            with refuse-on-higher, rehydrate on OpenBolt. A nil
                            bolt handle means in-memory only. Rehydrate zeroes
                            stream-derived SessionContext (an adopted pane has no
                            attached stream to refresh it), so CTX% renders "-"
                            for adopted sessions; heartbeat readings survive.

  daemon/                   Daemon process + RPC surface
    daemon.go               Reconciliation loop, lifecycle, adopt-on-restart
    sshserver.go            SSH transport for remote clients
    metrics.go              Daemon-level metrics

  team/                     Team (deployment) controller
    controller.go           Reconcile desired replicas vs actual; shifts, health

  session/                  Session lifecycle
    manager.go              Create, monitor, restart, teardown sessions
    bridge.go               Stream bridge between agent runtime and daemon
    projection.go           Policy projection writer (per-session settings file,
                            live re-projection, policy.projected event)

  runtime/                  Harness runtime adapters (the adapter framework)
    adapter.go              Adapter interface (Name, Prepare, ProjectionFor) + registry
    claude.go               Claude Code adapter
    codex.go                Codex adapter
    opencode.go             opencode adapter
    forestage.go            forestage adapter (frozen deep-integration reference)
    simulator.go            Simulator adapter (injects the identity flags its
                            heartbeat path needs, so it does not restart-loop
                            under the generic fallback)
    generic.go              Fallback adapter (any CLI) + GenericScraper, a
                            capture-pane history scrape with no production
                            call site yet
    instance.go             Running-instance abstraction
    instance_tmux.go        tmux-backed instance
    fifo.go                 Named pipe carrying a harness's structured stdout to the daemon
    stream.go               Stream observation + SupportsStream
    claudecode/             Claude Code stream-json parser + event mapping
    codex/                  Codex JSONL event-stream parser + event mapping
    opencode/               opencode JSONL event-stream parser + event mapping
    events/                 Runtime → director event envelopes

  tmux/                     tmux substrate
    driver.go               tmux session/pane CRUD, send-keys, capture-pane

  procstat/                 Per-session process stats (mCPU, RSS) via pid-subtree sampler
    procstat.go, proc.go, ps.go
    read_darwin.go, read_linux.go, read_other.go   platform samplers

  usage/                    Context-window and token accountant, the stream-fed
                            CTX% producer. Occupancy is a per-request level,
                            never a sum; unresolved windows report absence over
                            a guessed denominator (internal/usage/doc.go)

  asof/                     The one as-of cell for `get sessions`: value, observed_at,
                            valid_until, source. `-` never observed, `?` expired,
                            never `0` for no sample (internal/asof/asof.go)

  events/                   Structured event ring (control-plane + agent.* events)
  keys/                     SSH client keypair management (~/.marvel/keys)
  knownhosts/               Host-key trust (~/.marvel/known_hosts)
  config/                   Named-cluster config (~/.marvel/config.yaml)
  paths/                    ~/.marvel/ path resolution
  logbuf/                   In-memory log buffer (serves `marvel daemon logs`)
  rlog/                     Structured request/run logging
  otel/                     34-line producer stub (stdout meter + one gauge).
                            Imported only by cmd/simulator; see Observability below.
  upgrade/                  Self-upgrade (Homebrew / direct binary)
  simulator/                Context-pressure simulation for testing without real agents
```

## Process Management

Marvel manages agent processes through the tmux substrate:

**Start:** create tmux pane → set environment → exec harness binary.
A spawn whose resolved workdir is missing or is not a directory is refused, with a
`session.placement-refused` event naming the team, role and path (once per change,
not per tick), because tmux itself would start the pane in `$HOME` without an error.
A session is placed from its team's applied anchor, never from the workspace's live root.
A session whose placement resolves to `container` (the workspace's `placement`, then the
harness's recommendation, then localhost) runs its prepared command under the detected
container runtime (docker, then podman) with its role's `container_image`. A role with no
image is refused with a `session.container-refused` event, never given a default image;
with no runtime on PATH it is refused the same way (reason `container runtime`), and an
explicit `placement = "localhost"` still runs on the host. No path starts a container-placed
seat on the host (`internal/session/container_launch.go`).
**Stop:** send SIGTERM → wait grace period → SIGKILL → destroy pane.
**Restart:** mark failed, delete the session, let the reconciler respawn it
on a later tick. Names are `<team>-<role>-g<generation>-<index>` and the
index is max(existing)+1 with no gap filling, so a single-replica role gets
its key back while a crashed middle replica of a multi-replica role returns
under a new index.
**Health:** periodic healthcheck, `heartbeat` staleness or `process-alive`.
**Auto-restart:** if healthcheck fails and restart policy allows, restart.

Restart policies: `always`, `on-failure`, `never`.

**Health is LIVENESS, not productivity.** The HEALTH column answers one
question: is the process alive and does its pane exist? It does NOT mean the
agent can do anything. A harness sitting at a login prompt (unauthenticated,
expired credentials, a revoked token, a model the account cannot reach) is a
live process in a live pane, so health calls it alive or healthy while it does
no work (aae-orc-9box, finding-025). Read the column as liveness and nothing
more. Its values: `alive` (process and pane, and no check ran beyond that,
which is all `process-alive` can say), `healthy` (a heartbeat inside its
timeout), `unhealthy` (a failed check or a lost pane), `unknown` (no check, or
the first-heartbeat grace). Restart-count decay counts `alive` as healthy.

**Activity advisory (opt-in, restart-neutral).** A separate, orthogonal axis
answers "has marvel recently seen this harness do work?" — surfaced as a
`(stalled)` suffix on the HEALTH cell. It is deliberately NOT a health state:
it never triggers a restart or any destructive path.

- Signal: the work stamp, `api.WorkAt` (`SessionContext.ReadingChangedAt`,
  else `ContextAt`), which both of marvel's activity
  producers already stamp — the usage accountant on each token-bearing stream
  sample (headless) and the cooperative heartbeat RPC (interactive
  `statusline` context feed and the simulator). No harness output is scraped
  for meaning; marvel does not look for login prompts.
- Opt-in per role via `activity_timeout` (a duration; `0`/unset disables it).
  It is opt-in because a signal that over-fires is worse than none: a fixed
  default would eventually flag a session in a long model call or tool
  execution. Set the window generous relative to the role's longest legitimate
  quiet stretch.
- Only assessed where marvel has an activity channel. A working interactive
  session with no context feed and no heartbeat healthcheck produces nothing
  marvel observes, so it stays `unknown`, never `stalled`. Closing that
  residual would need an adapter `Ready`/`Blocked` verdict (a richer
  alternative, deferred).

Recovery behavior, all shipped:

- **Crash-loop backoff.** Repeated restarts move the session to
  `crashloop-backoff` with the pane left alive, so the state is visible
  while the reconciler holds off. Per-role tracking lives in
  `team.RoleHealth`, written through to the bolt `role_health` bucket and
  rehydrated at daemon start. The charge is one crash per role per
  reconcile tick, not one per lost replica: a role whose replicas go down
  together (a tmux server dying, a host reboot, a foreign daemon
  reclaiming the prefix) is one event, and marvel cannot see which of
  those it was. See finding-019.
- **`Role.MaxRestarts`** caps restarts per replica slot; on saturation the
  session is left `failed` rather than respawned. Zero means unlimited. The
  count is a within-window cap, not a lifetime tally: after a role runs
  continuously healthy for `restartCountDecayWindow` (10m), `RestartCount` and
  the backoff reset to zero (success-based decay, kubelet's model; fv3h), so
  `max_restarts` caps crashes *within* that window and a role that crashes less
  often than the window resets between crashes and never freezes. The one thing
  decay never auto-thaws is a saturation freeze (or the `restart_policy=never`
  freeze) — that terminal verdict is cleared only by
  `marvel reset-health <ws/team> --role <r>` or by deleting the team.
  A frozen or saturated role keeps its terminal row, and `get sessions`
  marks it `failed (frozen)` / `failed (saturated)` so "done trying"
  reads differently from an ordinary `failed` the reconciler is about
  to replace. The distinction is projection-only — the stored row
  carries no reason text (aae-orc-kj5bq, finding-032 §5).
- **`crashed`** is the transition state `ReapDead` sets when a pane is
  gone, distinguishing a dead process from a drained one. It carries
  `health=unhealthy`: the pane's absence is the process-alive verdict.
- **Adopt-on-restart.** A restarted daemon rehydrates the store and runs
  `AdoptOrLeave` against the live panes; agents survive the daemon. Panes
  it has no record of are left running and reported (`reconcile.left`),
  not destroyed. Reclaiming is deliberate: `marvel daemon --reclaim`, or
  `marvel reap --confirm`. Ratified 2026-08-07, err on accumulation
  rather than destruction; see `docs/design/daemon-isolation.md`.
- **SIGTERM is detach, not teardown.** `marvel stop` leaves agents
  running; `marvel stop --teardown` is the destructive form.
- **Shift timeout with rollback.** A shift that cannot finish inside the
  timeout (default 10m) is aborted and rolled back rather than left
  half-drained.

## Agent Communication

**UNBUILT.** There is no agent message protocol in this repo. Earlier
prose here described three transports (named pipes, tmux send-keys,
switchboard relay) carrying task/result/heartbeat/signal messages. None of
that shipped: `internal/runtime/fifo.go` is a one-way sink for a harness's
structured stdout, tmux send-keys exists only as operator keystrokes via
`marvel inject`, and switchboard appears nowhere in the code.

What exists today:

- **The events ring** (`internal/events`, 12 `agent.*` kinds plus
  control-plane kinds). The stream-capable harnesses (headless claude,
  codex, opencode) have parsers that emit the unprefixed vocabulary in
  `internal/runtime/events`; `internal/session/bridge.go` lifts each kind
  into its `agent.*` ring kind. Read it with `marvel events`.
- **The heartbeat RPC** (`handleHeartbeat` → `UpdateSessionHeartbeat`), a
  daemon method carrying `session_key`, `session_token`, and
  `context_percent`. Cooperative, and one of the CTX% column's two
  producers (the other is `internal/usage`, fed by adapter streams). The
  token is minted per session at spawn and injected as
  `MARVEL_HEARTBEAT_TOKEN`, so a heartbeat is bound to the session it
  claims; a missing token is refused as `heartbeat.refused`, an unknown one
  as `heartbeat.stale` and a revoked one as `heartbeat.revoked`. Records written before the token existed are
  admitted as `heartbeat.unbound` until those sessions end. See
  finding-022.
- **`marvel inject`**, operator keystrokes into a pane.

The adopted shape (roadmap M2): an **external NATS bus, supervised by
marvel as a declared workload**. Marvel stays thin and nats-server becomes
a runtime dependency; embedded NATS was declined. Marvel owns the events,
director owns the envelope. Ruling: roadmap milestone M2 and sections 2 and 4
of the 2026-08 remap record. Envelope draft v1 is kept with them, outside this
repository. Open question:
`_kos/nodes/frontier/question-agent-communication-broker.yaml`.

The broker is declared in the client config as a cluster **Services**
entry (`docs/design/services-list.md`): `class: message-bus`, `provider:
nats-server`, `mode: managed | adopted | external`, validated against the
registries in `internal/service`. A `bus:` block is the same record under
its older spelling, lifted at read time as the entry named `bus`; the two
spellings together are refused. The daemon attaches entries in a loop by
provider (`attachServices`); the nats-server arm is `attachBus`. The
managed broker's objects and principals come from one declared set
(`internal/bus/declared.go`) that the renderer, the provisioner, and the
structural health check all read. A `seat: {workspace, team}` block renders
the human director seat's broker user (`director`, the R-95 row) and writes
its password to `<StateDir>/nats/director.pass`; `hub.ca_file` trusts a TLS
hub from the leaf remote. `NewManager` recovers every password from the
`authorization.conf` it rendered last time, so a restart or reexec keeps
running sessions' credentials valid (`docs/design/bus-as-service.md` 8.2).
A team that has a hub gets one more user for each role that holds the global
tier, `<team>.<role>`, rendered beside `<team>` (`docs/design/global-role-declaration.md`,
marvel#518; the per-role shape is `docs/design/per-role-broker-users.md`, M9-3).
A role holds the tier when two keys agree: its manifest declares
`global_role = "supervisor"` (or `"none"` to opt out; a role named `supervisor`
holds it by default when it declares nothing), and the cluster admits its name,
`global_roles: [<role>, ...]` on the message-bus entry of the client config
(`supervisor` is admitted without being listed). One resolver,
`config.ResolvedGlobalRole`, answers for the renderer, `Credential` and the seat
env, with the admitted set the daemon loaded, so a stored declaration whose name
is no longer admitted loses its user at the next render and emits
`bus.global-role-unadmitted`; apply also refuses such a declaration early, and
with no bus a declaration is inert. New spawns of a global role connect as its
user, once the broker has accepted it (marvel logs in as the user to find out;
until then a spawn uses the team user, which works), and it subscribes only
`global.<cluster>.supervisor.inbox`. Its seat env carries
`DIRECTOR_GLOBAL_ROLE=supervisor`; that holds for a FRESH spawn only, because a
seat already running keeps the environment and the team user it started with,
whose grants stay until the subtractive stage. Revoking or de-admitting a role
closes its live connection at the broker reload (measured with a nats CLI
subscriber on nats-server v2.14.6, loopback scratch, which stayed disconnected
and retrying). Whether the director shim retries or exits on that auth refusal
is UNMEASURED. **Do not downgrade the daemon below this change once a dotted
user is rendered:** an older binary drops the dotted user at its next render and
breaks every role that rotated onto it. Revert the render first (rotate those
roles back to the team user), then downgrade.
Ready on a managed broker is structural (`internal/bus/health.go`, design
section 3): listener, pid, every declared service-scope object present,
and `/varz` `auth_required`; read at start, after a reload, and on the 30s
tick. A miss re-provisions, holds new spawns through `BusGate`, and emits
`bus.unprovisioned` once per change; it never restarts the broker. TLS is
reported and joins ready under aae-orc-5yqw3.

## Observability

What exists:

- **`internal/events`**: bounded ring, severity-tagged, filterable by
  workspace/team/role/session/kind. `marvel events`. `Ring.Watch` is the
  subscription seam (bounded queue, drop-oldest, gap reported, `Emit`
  never blocks); `events.watch` streams it to `marvel events --follow`.
- **`internal/usage`**: the context-window and token accountant, the
  stream-fed CTX% producer. Occupancy is a per-request level, never a
  sum; an unresolved window renders `?` and emits
  `context.limit-unresolved` rather than guessing a denominator. The
  discipline and its measured basis: `internal/usage/doc.go`.
- **`internal/logbuf`**: the daemon's in-memory log ring. `marvel daemon
  logs`, over `mrvl://` too.
- **`internal/rlog`**: structured request/run logging.
- **`internal/procstat`**: per-session CPU and RSS over a pid subtree.
- **`internal/otel`** (34 lines): a stdout meter provider plus one gauge,
  `marvel.agent.context_window_percent`, that nothing in the daemon
  populates. Its only importer is `cmd/simulator`. Treat it as a stub.

There is no collector, no trace export, and no ingest path. The OTEL
funnel is explicitly HELD (section 2 of the remap record, kept outside this repository).
Design question:
`_kos/nodes/frontier/question-marvel-otel-architecture.yaml`.

Telemetry stays available, never mandatory (SOUL.md §6).

## Content Packs

Marvel has no pack subsystem: no `marvel pack` command, no `internal/pack`,
no Pack type. Prior prose here documented six commands that were never
built.

Pack management is phased across sideshow and marvel per ADR-008 (accepted
2026-08-01, supersedes ADR-002). **Now:** sideshow installs packs; marvel
consumes what is on the host filesystem as-is. **Next:** marvel manifests
declare which packs a workspace needs, and marvel or a marvel agent
prepares the workspace. **Later:** self-contained workspaces over a
subPath-like virtual filesystem, with sideshow gaining a marvel-aware
install target; gated on a workspace-VFS study.

Open question: `_kos/nodes/frontier/question-pack-integration.yaml`.

Vocabulary: "pack" is sideshow's term only (operator, 2026-10-15). Marvel's bundle is a company, a library of team, workflow and agent definitions (operator, 2026-10-16), and a cast is the teams running on a cluster, each drawn from a company (operator, 2026-10-19). Neither is a pack.

## CLI

```sh
marvel work <manifest.toml>                          # load manifest, reconcile desired state
marvel get <sessions|teams|workspaces|endpoints|policies>   # list resources (-w watches sessions)
marvel describe session <id>                         # detailed session info
marvel delete <session|team|workspace> <name>        # delete a resource (endpoints and policies are not deletable)
marvel scale <workspace/team> --role <r> --replicas N  # scale a role within a team
marvel shift <workspace/team> [--role <r> | --session <key>] [--no-handoff]   # rolling shift (replace sessions with fresh ones); --session replaces that one seat and leaves its siblings running; a role that declares a handoff is asked for it first
marvel run <command> [args...] --role <r>             # run a one-off agent session
marvel kill <session-key>                            # kill a session
marvel reap                                          # list marvel tmux state the daemon does not own
marvel reap --confirm                                # destroy it
marvel stop                                          # stop daemon, agents keep running (restart adopts them)
marvel stop --teardown                               # stop daemon, delete sessions, kill panes
marvel daemon                                        # start the daemon (foreground)
marvel daemon logs [-n N]                            # daemon log ring (works over mrvl://)
marvel daemon reexec                                 # re-exec the binary at its own path (an in-place upgrade, not a new mise version), agents keep running
marvel events                                        # structured event ring (control-plane + agent.*)
marvel capture <session-key>                         # capture a session's pane content
marvel attach <desk|key|name>                      # open a session's pane by DESK number, workspace/name key or unique name; --print shows the command; leave with Ctrl-B then d (exit or Ctrl-D stops the agent)
marvel exposure add|end <workspace/team> <role> <fn>    # record that a slot read a function; a role with writes: [fn] is not started
marvel exposure void <workspace/team> <role> <fn> --reason W   # local socket only: stop counting a wrong record, delete nothing
marvel inject <session-key> [text] [--key <key>]     # send keystrokes to a pane (--key presses a key, text is literal)
marvel config <add-cluster|repoint|list|current|use-cluster|remove-cluster>   # named-cluster config (repoint moves a cluster to a new address when its host key matches the recorded one)
marvel config <companies|tools|vars> <verb>           # host settings a library start reads
marvel keys <generate|show|list|trust|authorize|authorized|revoke|doctor>  # SSH client keys
marvel version                                       # print version and channel
marvel upgrade                                        # self-upgrade

# future: attach, exec, drain, top, per-session logs (`daemon logs` is the
# daemon's own ring, not a session's output)
```

## Conventions

- **Language:** Go. Entire codebase.
- **Config format:** TOML or YAML for manifests. Go flags/env for runtime.
- **Auth:** Delegates to the harness → Claude Code. **Custody boundary,
  quoted from SOUL.md §3 (ADR-009 states it in full):** "Marvel core must not
  be the custodian or the vault of third-party bearer material. It may broker,
  and it may manage, operate or proxy for a vault". "The rule binds marvel core
  only; it does not bind a third-party app, another component, or a vault
  marvel runs." "The test is **audience, not format**." "Marvel core may hold an
  artifact it can itself revoke or re-mint without a human at a third party's
  console". "Marvel core may hold third-party bearer material in memory while
  running. At rest, it, or the key that decrypts it, lives only in an
  operator-owned store marvel cannot write". "The test looks at the **most
  durable** artifact held, not the derived one". "The long-lived grant that a
  human authorized in a browser never rests in marvel core."
  Auth boundary: one user running their own agents under their own credentials
  (Max, API key, Bedrock, Vertex) is permitted. Orchestrating agents that route
  other people's consumer credentials is not — multi-user distribution requires
  API key auth. See SOUL.md §3.
- **Releases:** no marvel release has been decided. A release ticket is preparation, not a decision to release (operator, 2026-11-09, I-315, the same point as I-260).
- **PR and issue bodies:** the first one or two sentences say why to read it and why merging is worth the risk.
- **No file deletion:** Never delete user files. Overwrite only with explicit intent.
- **Parallel-safe:** Each session gets a UUID. Volumes provide isolation.
- **Session substrate:** tmux. Panes = sessions. Sessions = agent processes.

## Independence and Coupling

Marvel enhances every other component but requires none of them.

**Marvel requires only:** Go, tmux, and a harness binary (any CLI that
accepts a prompt on stdin). Everything else is optional integration.

**Integration tiers:**

| Component | Without It | With It |
|-----------|-----------|---------|
| forestage (RETIRED, reference only) | Marvel drives claude, codex, or opencode. | Identity flags, permission mode, script, socket. The adapter is frozen as the reference implementation of the deep-integration contract; forestage is not a live target (operator directive 2026-07-31). |
| switchboard | Local-only scheduling. All sessions on one host. | Remote hosts. Distributed fleet. Cross-machine attach. |
| director | No inter-agent comms. Fan-out/collect only. | Supervisor patterns, agent-to-agent routing, role-based endpoints. |
| spec-template pack | No spec commands in packs. User loads manually. | IEEE-based spec templates available as a pack. |
| kos | No knowledge projection. Specs are manual. | Specs projected from knowledge graph into sessions. |

**Marvel is also optional to everything else:**
- forestage runs standalone without marvel (single-agent, own config chain)
- switchboard relays any tmux session, not just marvel-managed ones
- the spec-template pack installs with `just install <target>`, no marvel needed
- kos operates its own probe/finding cycle independently

**Graceful degradation, not hard dependencies.** In the table above only
the runtime-adapter row is shipped: the switchboard, director, spec-template pack,
and kos columns describe intended integrations, and none of them appears in
the code today. What marvel actually probes at startup is tmux, without
which the driver refuses to run, plus the manifest validator's `LookPath`
on each role's runtime command. Everything else is absent rather than
detected, so a session launches with harness defaults.

## Design Principles

1. **Declarative desired state.** You declare what you want running; marvel reconciles.
2. **Agents are processes.** Each agent is a tmux pane running a harness.
3. **Manifests are data.** TOML or YAML, not code. Diffable, reviewable, versionable.
4. **Configuration is resolved, not assumed.** Manifest and adapter resolve
   at launch. Policy projection resolves at launch and re-resolves on
   re-apply: `session.Manager.Reproject` rewrites the projected settings
   file for every live session. The file changes live; its permissions take
   effect on the next spawn, and a running session keeps the permissions it
   started with (marvel#313).
5. **Fail observable.** Every session's output is visible; marvel logs all state transitions.
6. **Gradual elaboration.** Start with one session in a manifest, grow to fleet management.
7. **Harness-agnostic.** Six adapters, and the generic fallback manages any CLI.
8. **No conscription.** Marvel orchestrates, it does not require. Every integration is optional.

## How to Work Here (kos Process)

### Re-introduction
Read charter.md before any substantive work. It contains:
- Current bedrock (what's committed)
- Current frontier (what's under exploration)
- Current graveyard (what's been ruled out)

### Session Protocol
1. Read charter.md (orient)
2. Identify the highest-value open question — or capture new ideas in _kos/ideas/
3. Write an Exploration Brief in _kos/probes/
4. Do the probe work
5. Write a finding in _kos/findings/. Mint the id with `kos id finding <slug>`; never hand-allocate a number.
6. Harvest: update affected NODES (`_kos/nodes/{bedrock,frontier,graveyard}/*.yaml`),
   move files if confidence changed. Charter is renderer output (per orc F22,
   `kos charter render`); do NOT hand-edit charter prose outside
   `<!-- backdrop -->` blocks. Subrepo charter renderer extension tracked
   in aae-orc-gezz.

Cross-repo questions belong in the orchestrator's _kos/, not here.

### Ideas (pre-hypothesis brainstorming)
Ideas live in _kos/ideas/ as markdown files. Generative, possibly contradictory,
no commitment. When an idea crystallizes, extract into a frontier question + brief.

### Node Files
Nodes live in _kos/nodes/[confidence]/[id].yaml
Schema follows kos schema v0.3.
One node per file. Filename = node id.

### Confidence Changes
Moving a file between confidence directories IS the promotion.
Always accompany with a commit message explaining the evidence.

### Harvest Verification
Before starting the next cycle, verify:
- [ ] Finding written and committed
- [ ] Bedrock/frontier/graveyard NODES updated if state changed —
      edit `_kos/nodes/{bedrock,frontier,graveyard}/*.yaml`, NOT charter
      prose. Charter is renderer output (per orc F22,
      `kos charter render`).
      Subrepo extension tracked in aae-orc-gezz; until it ships, treat
      charter sections outside `<!-- backdrop -->` blocks as read-only
      and edit the underlying nodes.
- [ ] Frontier questions updated (closed, opened, or revised)
- [ ] Exploration briefs marked complete or carried forward
