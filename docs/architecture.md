# Architecture Overview

Marvel is a control plane for AI agent workloads. It manages the lifecycle
of agent sessions running in tmux panes: starting, stopping, health-checking,
shifting, and scaling them according to declarative manifests.

## Design principles

1. **Agents are processes.** Each agent is a tmux pane running a harness
   (claude, codex, or opencode are the live targets; forestage is retired to
   reference; the generic fallback takes any command that accepts input on
   stdin). The manifest field `runtime` names the harness, never the agent.
2. **Declarative desired state.** You write a manifest declaring what you want
   running. Marvel reconciles actual state to match.
3. **Harness-agnostic.** Marvel orchestrates any agent CLI. The runtime
   adapter framework handles the differences.
4. **Infrastructure, not workflow.** Marvel manages processes and the substrate
   around them. It does not understand what agents are working on, decompose
   tasks, or know what "done" means. Supervisors (which are themselves agents)
   make those decisions.

## Layers

```
┌──────────────────────────────────────┐
│ agents (claude, codex, opencode,     │
│   any CLI via the generic adapter)   │
│   personas, work, decisions, prompts │
└─────────────────┬────────────────────┘
                  │
┌─────────────────▼────────────────────┐
│ marvel control plane                 │
│   identity (workspaces, teams,       │
│     roles, sessions)                 │
│   scheduler / reconciler             │
│   runtime adapters                   │
│   healthcheck / shift lifecycle      │
│   mrvl:// remote access              │
│   capture / inject primitives        │
└─────────────────┬────────────────────┘
                  │
┌─────────────────▼────────────────────┐
│ substrate                            │
│   tmux (panes), processes,           │
│   filesystem, network                │
└──────────────────────────────────────┘
```

## Resource model

Marvel's resource model maps kubernetes concepts to agent orchestration.

| K8s concept | Marvel resource | What it is |
|-------------|-----------------|------------|
| Namespace | **Workspace** | Isolation boundary. A project or environment. |
| Pod | **Session** | Atomic unit. A tmux pane running one agent process. |
| Container image | **Runtime** | The harness binary + args. Names the harness, never the agent. |
| Deployment | **Team** | A group of agents with heterogeneous roles. |
| (none) | **Role** | One kind of agent within a team (supervisor, worker). |
| Service | **Endpoint** | Stable name for a session capability. |
| ConfigMap | **Policy** | Named Claude Code settings fragment marvel projects into a per-session file the harness reads. Scoped to a workspace, referenced by `Role.Policy`. |
| Node | **Host** | A machine running marvel (local by default). |

Resources are declared in YAML or TOML manifests and applied with `marvel work`.

## Runtime adapters

When marvel launches a session, it resolves a runtime adapter based on the
`image` field in the manifest. Each adapter knows how to construct the
execution environment for its runtime type.

Eight adapters are registered. `claude`, `codex`, and `opencode` are the live
harness targets; `goose` has its adapter core and stream parser; `generic` is
the fallback; `simulator` serves load tests; `forestage` is frozen as the
deep-integration reference. `freehand` has its launch rules and private home; its stream parser is not
built yet (`docs/design/freehand-posture-f3.md`).

| Adapter | Triggered by | What it does | Stream | Projection |
|---------|-------------|--------------|--------|------------|
| **claude** | `image: claude` | Injects --settings for the projected policy, --permission-mode from the role, and --append-system-prompt with the session identity unless the manifest already supplies one or the role command is a wrapper around the harness (claude keeps only the last prompt flag). Headless adds --print --output-format stream-json --verbose and the prompt as the positional argument. | headless only | yes |
| **codex** | `image: codex` | Env-var identity only. Headless becomes `codex exec --json --skip-git-repo-check <prompt>` with stdin from /dev/null, since codex appends piped stdin to its prompt and would otherwise hang on the pane tty. | headless only | no |
| **opencode** | `image: opencode` | Env-var identity only. Headless becomes `opencode run --format json <message>`, stdin likewise closed. | headless only | no |
| **goose** | `image: goose` | Gives each seat a private `GOOSE_PATH_ROOT` with a seeded config and permission file, and sets `GOOSE_MODE` from `runtime.goose.posture`. A seat with no posture, among other cases, is refused with an exit-78 stub and goose never runs. A headless seat needs posture `auto` and a sandbox profile: `approve`, `smart_approve`, unsandboxed `auto` and container placement are refused. Headless becomes `goose run --output-format stream-json -q -t <prompt>` under the `marvel goose-watch` wall-clock and idle limits. | headless only | no |
| **freehand** | `image: freehand` | Refuses a role it cannot hold, gives the seat a private `FREEHAND_HOME` with a seeded `config.json`, and picks the Bedrock route from the model. Headless adds `--json --print=<prompt>` with stdin from /dev/null. | not yet | no |
| **forestage** | `image: forestage` | The deepest surface: --persona, --identity, --role, --name, --workspace, --team, --socket, --permission-mode, --dangerously-skip-permissions, --script, then --settings and --append-system-prompt after the `--` claude passthrough. Retired to reference; the adapter stays as the deep-integration contract's reference implementation. | no | yes |
| **simulator** | `image: simulator` | Injects the identity flags the simulator's heartbeat path needs (--name, --workspace, --team, --role, --socket, --script). Without them a simulator launched through the generic fallback never heartbeats and restart-loops under `restart_policy = always`. | no | no |
| **generic** | Any other image | Passes command + args through unchanged. Env vars only (MARVEL_SESSION, MARVEL_ROLE, and the rest). Pane content is read on demand with `marvel capture`; `GenericScraper` (a capture-pane history scrape with a per-session high-water mark) is written and unit-tested but has no production call site yet. | no | no |

Stream capability is `SupportsStream`, which returns true only when
`Runtime.Mode` is headless: an interactive harness renders a TUI to the pane
and has no structured output to redirect. A stream-capable session's output
is redirected into a named pipe that the daemon parses (finding-005).
Projection is `ProjectionFor(ctx, dir).Supported`.

### Three permission mechanisms, not one

1. **`Role.Permissions`** selects how a harness prompts within its
   cooperative permission model. The claude and forestage adapters inject it
   as `--permission-mode`. codex maps `plan` to a read-only sandbox, `auto`
   to workspace-write, and `workspaceNetwork` to workspace-write plus
   network, each with approval `never`; unset adds nothing, and apply refuses
   any other mode. opencode, goose, simulator, and generic ignore it, and
   apply refuses `workspaceNetwork` on every harness but codex. goose takes
   its mode from `runtime.goose.posture` instead.
2. **`Role.DangerousPermissions`** appends
   `--dangerously-skip-permissions`, removing that model. Orthogonal to
   the first: an operator picks one, the other, or both. Only the
   forestage adapter honors it today, so on a claude session the field is
   currently inert.
3. **Policy projection** is the file-based mechanism.
   `Adapter.ProjectionFor` reports where the file goes,
   `internal/session/projection.go` writes the settings JSON, and
   `LaunchContext.PolicyProjectionPath` is what the adapter points the
   harness at via `--settings`. Re-projection happens live on re-apply,
   emitting a `policy.projected` event. The file is rewritten live, but its
   permissions take effect on the next spawn; a running session keeps the
   permissions it started with (marvel#313). Harnesses that support no projection (codex,
   opencode, goose, simulator, generic) have the referenced policy logged as
   advisory rather than silently dropped.

Enforcement is spawn-time environment construction. Real containment
belongs to the sandbox tool.

## Reconciliation loop

The team controller runs a reconciliation loop every 2 seconds:

1. **Reap dead sessions.** Find sessions whose tmux pane's process is gone
   and read its exit status. A headless role's window is kept after exit
   (`remain-on-exit`, the default on marvel's own tmux server) so tmux can
   report the code: exit 0 marks the session `succeeded`, and per ADR-010
   that run holds its replica slot and is never re-run. Anything else
   (non-zero, killed, unknown, or an interactive window that closed) is
   marked `crashed` first, so a dead process is distinguishable from a
   drained one, and is charged to the role's crash-loop bookkeeping. The
   status is reliable from tmux 3.5; older servers lose it for a share of
   exits, and a lost status reads as unknown, never as completion.
2. **Evaluate health.** Check heartbeat staleness, apply restart policies.
   Repeated restarts move a session to `crashloop-backoff` with its pane
   left alive, so the state stays visible while the reconciler holds off.
   At `Role.MaxRestarts` the reconciler stops and leaves the session
   `failed`.
3. **Reconcile each team.** For each role, compare desired replicas vs
   actual, create or delete sessions to match.
4. **Process shifts.** If a shift is in progress, manage the rolling
   replacement. A shift that cannot finish inside `ShiftTimeout` (default
   10 minutes) is aborted and rolled back rather than left half-drained.
5. **Write crash-loop state through.** Every crash the reap path or the
   health path records goes to the bolt `role_health` bucket, the one bucket
   with no in-memory mirror, so the restart counter and the backoff deadline
   are durable as they change.

Recovery is separate: it runs once at daemon start, not on the loop.
`RehydrateRoleHealth` loads the persisted crash-loop state before the
reconciler starts, so a role frozen at `MaxRestarts` stays held back across a
restart instead of getting a free respawn. `AdoptOrLeave` then reconciles the
live tmux panes against the rehydrated store, which is what lets agents
survive the daemon.

Panes matching the rehydrated intent are adopted. Anything else under the
`marvel-*` prefix is **left running and reported** as a `reconcile.left`
warning naming the acting daemon. Killing it is a deliberate act:
`marvel daemon --reclaim` at startup, or `marvel reap --confirm` against a
running daemon. `marvel reap` on its own lists the candidates and destroys
nothing. `--reclaim` runs unattended, so it leaves any session a tmux client is
attached to; `reap --confirm` does not.

Kill used to be the default, so an ordinary `marvel daemon` destroyed the
entire running fleet of any other daemon sharing the tmux server. Reversed
2026-08-07: err on silent accumulation, not silent destruction. Orphaned
panes cost memory and can be reclaimed whenever an operator notices;
destroyed work cannot be recovered. See
`docs/design/daemon-isolation.md` decision 5. Since 2026-08-07 daemons
under different homes no longer share a tmux server at all, so the
population `AdoptOrLeave` meets is normally the daemon's own leftovers;
see [The tmux server](#the-tmux-server).

## Shift mechanics

A shift is a rolling replacement of agent sessions. State machine:

```
idle → ShiftLaunching (create new-gen sessions)
     → ShiftDraining (remove old-gen sessions one per tick)
     → idle (complete)
```

Roles shift sequentially, supervisor last. Each role's new-gen sessions must
be ready (running + heartbeat received if healthcheck configured) before
old-gen sessions are drained.

## Connection model

Marvel supports three connection modes for CLI-to-daemon communication:

```
~/.marvel/run/marvel.sock    Unix socket (local, default)
mrvl://host                  Embedded SSH server (remote, port 6785)
ssh://host/path/to/socket    Tunnel through system sshd (fallback)
```

The `mrvl://` protocol is the primary remote access mode. The daemon runs
its own SSH server, generates its own host key, and manages its own
authorized keys. No dependency on sshd.

The local default resolves through the paths layout, so it follows HOME
like every other runtime artifact marvel owns. Resolution order, daemon
and client alike:

1. `--socket`
2. `$MARVEL_SOCKET`
3. the selected cluster's `socket:` or `server:` in `config.yaml`
4. `~/.marvel/run/marvel.sock`

`run/` is mode 0700 and the socket is protected by that directory rather
than by its own mode, since nothing chmods a socket and the common umask
of 022 creates it 0755. This is the pattern tmux uses for
`/tmp/tmux-<uid>`.

Two daemons that resolve to the same socket path no longer collide
silently. The starting daemon takes an advisory lock (`<socket>.lock`)
before it unlinks anything, so a second daemon on a live path refuses to
start with an error naming the holder, instead of taking the path and
leaving the first running but unreachable. The lock is per path, so
separate `--socket` values are independent, and the kernel releases it if
the holder dies.

Until 2026-08, the default was the literal `/tmp/marvel.sock`, declared
twice in the tree and machine-global: neither HOME nor any environment
variable moved it. Daemons isolated by HOME collided anyway, because that
one constant bypassed the layout every other path honored. A config entry
still pinning it gets a warning naming the new default. Full reasoning:
`docs/design/daemon-isolation.md`.

The path alone cannot say which daemon answered, so every response
carries the layout home the daemon is rooted at (`daemon_home`), and the
client warns on stderr when that differs from the home it resolved
against. The warning names both homes and points at `--socket` and
`$MARVEL_SOCKET`. It stays quiet for remote clusters, which are expected
to run under a different home, and for daemons that predate the field,
which simply omit it.

This is diagnostic, not preventive. The field arrives on the response, so
a read gets a warning before the operator trusts the answer, but a
mutating call has already been carried out by the time the mismatch is
visible. Preventing it would put the expectation on the request and have
the daemon reject a mismatch, which is an authorization question tracked
separately (`aae-orc-sqh0`).

This is not an authorization boundary. A 0700 socket is private to the
user and remains reachable by every agent marvel spawns, because those
run at the same uid.

### The tmux server

The control socket is one of two namespaces a daemon has to have to
itself. The other is the tmux server its panes live on, and it is the
destructive one: session names are `marvel-<workspace>`, so two daemons
sharing a tmux server can each reach the other's entire running fleet.

The daemon always runs on a dedicated tmux server (`tmux -L <name>`).
Resolution order:

1. `$MARVEL_TMUX_SOCKET`
2. `marvel-<first 8 hex of sha256(~/.marvel)>`

The derived name is 15 bytes whatever the home is, which matters because
tmux refuses an over-long socket name with `File name too long` and
marvel surfaces nothing: sessions simply stay pending. It is a pure
function of the home, so a restarted daemon finds the same server and
adopts its own panes.

Until 2026-08 the default was the user's shared tmux server, so every
marvel on the machine shared one namespace no matter how its HOME was
set. Two consequences of the change:

- Sessions an older build left on the shared server are invisible to the
  new default rather than adopted. They keep running, and `marvel reap`
  will not see them either, because reap looks at the daemon's own
  server. Clean them up with `tmux -L default kill-session -t
  marvel-<workspace>` before upgrading, or leave them and kill them
  later; nothing destroys them.
- `MARVEL_TMUX_SOCKET=default` reproduces the old shared behavior
  exactly. `default` is tmux's own default server name, so `tmux -L
  default` and a bare `tmux` are the same server.

This shrinks the blast radius of a shared namespace; it does not remove
it. Two daemons under one HOME still share one tmux server, which is why
the leave-alone posture above ships alongside it. Full reasoning:
`docs/design/daemon-isolation.md` decision 4.

### Cluster configuration

Named clusters are stored in `~/.marvel/config.yaml`:

```yaml
clusters:
  - name: local
    socket: ~/.marvel/run/marvel.sock
  - name: <host>
    server: mrvl://<user>@<host>
  - name: staging
    server: mrvl://deploy@staging.example.com:7000

current_cluster: local
```

The CLI resolves connections in priority order:
`--socket` (explicit) > `--cluster` (named) > `current_cluster` > local default.

## Daemon architecture

```
cmd/marvel/                 CLI entry point (cobra)
internal/
  api/                      Resource types + manifest parsing (YAML/TOML) +
                            Store (L1 in-memory snapshot boundary) +
                            bolt.go (L2 bbolt durable record, optional via OpenBolt)
  config/                   Client cluster configuration (~/.marvel/config.yaml)
  daemon/                   Daemon, RPC handlers, embedded SSH server
  runtime/                  Runtime adapter framework (seven adapters + parsers)
  goosewatch/               Watchdog behind `marvel goose-watch`
  session/                  Session lifecycle (create, delete, reap, policy projection)
  team/                     Team controller (reconciler, shifts, health, crash-loop)
  tmux/                     tmux driver (subprocess, capture, send-keys)
  procstat/                 Per-session CPU/memory rollup over a pid subtree
  usage/                    Context-window/token accountant (stream-fed CTX% producer)
  events/                   Bounded event ring (control-plane + 12 agent.* kinds)
  logbuf/                   Daemon log ring behind `marvel daemon logs`
  rlog/                     Structured request/run logging
  keys/                     SSH client keypair management (~/.marvel/keys)
  knownhosts/               Host-key trust (~/.marvel/known_hosts)
  paths/                    ~/.marvel/ path resolution
  otel/                     34-line OTEL producer stub, imported only by cmd/simulator
  simulator/                Context pressure simulator + Lua scripting
  upgrade/                  Self-update (Homebrew detection, GitHub releases)
```

Persistence is two levels. The in-memory `Store` is L1 and remains the read
path; `bolt.go` is the L2 durable record behind it, a bbolt write-ahead over
the buckets `workspaces`, `teams`, `sessions`, `endpoints`, `policies`,
`role_health`, and `meta`. `boltSchemaVersion` is 1 and a higher on-disk
version is refused rather than migrated blind. `OpenBolt` rehydrates the
in-memory store; a nil bolt handle means in-memory only, which is still a
supported mode.

`internal/events` is the bounded event ring: severity-tagged records
filterable by workspace, team, role, session, and kind, served to
`marvel events`. It carries both control-plane kinds (including
`policy.projected` and `context.limit-unresolved`) and the 12 `agent.*`
kinds. Those twelve are declared twice under two names: the stream parsers
emit the unprefixed vocabulary in `internal/runtime/events`
(`session.started`, `tool.call`, and the rest), and
`internal/session/bridge.go` lifts each one into its `agent.*` ring kind,
which is what lets the daemon and the CLI see one vocabulary regardless of
harness. The ring is bounded, so it is history for the life of the daemon
process, not durable storage. It is also subscribable: `Ring.Watch` hands a
caller a filtered, bounded queue of events emitted after the call, with
drop-oldest on overflow and the gap reported, and `Emit` never blocks on a
subscriber. The daemon's `events.watch` RPC is the first subscriber; it is
what `marvel events --follow` streams from. Design:
`docs/design/internal-bus.md`.

## Manifest formats

Marvel accepts both YAML (default) and TOML manifests. YAML uses natural
plural keys (`teams`, `roles`, `endpoints`). TOML uses singular keys
(`team`, `role`, `endpoint`) per its array-of-tables syntax.

File extension determines the parser: `.yaml`/`.yml` → YAML, `.toml` → TOML.
