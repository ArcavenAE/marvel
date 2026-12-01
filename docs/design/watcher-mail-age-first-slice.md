# The watcher's first slice: mail age per seat, report only

Spec, 2026-12-01. Code read at marvel `0d6ad6b2`.

- **Author:** the architect seat, team arcaven.
- **Parent designs:** `docs/design/marvel-watcher.md` (#800, the operator rulings of 2026-10-10 and the revision of 2026-10-24) and `docs/design/seat-register.md` (R17).
- **Status:** for review. Section 3 shows the slice is a subset of the parent design, line by line, with one departure from the parent's plan table: D1's mail pass is built before B1. Director ruled that departure in (01M8SJ6FBB, 2026-12-01). Section 8 states it and gives the reason.

## 0. Why

A seat can hold unread work mail for hours, and nothing marvel prints says so: HEALTH is liveness, and the register has no mail cell. The mail reader the watcher design calls for is merged (A1 to A3: #1304, #1306, #1318), but nothing in the daemon calls it. No package outside `internal/mail` imports it. This slice connects that reader to the register's planned `mail.oldest_age` cell (R17), with the liveness rules the watcher design requires before any surface, so a supervisor can see how long each seat's oldest unread message has waited.

## 1. What exists, checked at `0d6ad6b2`

| claim | where | checked |
|---|---|---|
| The mail reader is merged: `MailState` with `OldestAge` on the broker's clock, and `SeatMail` with `Read` and `ReadRows` | `internal/mail/mail.go:122`, `internal/mail/seatmail.go:54`, `:82`, `:93` | read |
| The JetStream adapter is merged | `internal/mail/jetstream/queue.go:37` (`NewQueue`), `presence.go` (`LocalPresence`, `GlobalPresence`) | read |
| Nothing outside `internal/mail` imports it | `git grep 'marvel/internal/mail'` over non-test Go, outside `internal/mail/` | read: no hit |
| `internal/watcher` and `internal/turn` do not exist | `git ls-tree origin/main internal/` | read |
| `SeatMail` reads a seat with no global address on the local tier alone, and marks the global tier `no global address`; a global tier it cannot read makes the whole seat unknown | `internal/mail/seatmail.go:58-60`, `:115-128` | read |
| The daemon holds the managed broker's admin identity and already dials with it for reads | `internal/daemon/bus_audit.go:28-29` (`d.bus.Admin()`, `bus.ReadAuditRecord`), `daemon.go:3368-3369` (`bus.Provision`) | read |
| Sibling loops start beside the reconcile loop | `internal/daemon/daemon.go:937-941` (`RunLimits`), `:961-966` (`RunRegisterPull`) | read |
| The register row is built in one place for `get register`, `describe session` and the pull file | `internal/daemon/register_rows.go` (`registerRowFor`), `register_pull.go:44` | read |
| The register row has no mail cell; every cell is `asof.Cell`, and a `-` carries a code from a closed vocabulary | `internal/register/row.go:27-43`, `internal/register/reason.go`, `internal/asof/asof.go` | read |
| The hub grants a cluster's leaf `CONSUMER.INFO` and `STREAM.INFO` on its own `GLOBAL_TO_<cluster>`, and `STREAM.MSG.GET` and `DIRECT.GET` only on `KV_GLOBAL_PRESENCE` | director `probe/nats-global-tier/hub/nats-server.conf:101-118`, at director `0e0e364` | read |
| A role says whether it holds a global address: `global_role`, with the values `supervisor` and `none` | `internal/api/types.go:847-852` (the values), `:953-955` (`Role.GlobalRole`, to be read only through `config.ResolvedGlobalRole`, `internal/config/global_role.go:21`) | read |
| Only `internal/bus` and `internal/mail/jetstream` import `github.com/nats-io/`; `internal/daemon` does not, and `jetstream.NewQueue` takes a NATS `JetStream` handle | `internal/mail/jetstream/queue.go:37`; `git grep nats-io` over non-test Go | read |
| A1's boundary test already names `internal/watcher` and `internal/turn` as later links, which may be absent today and are checked once they exist | `internal/mail/boundary_test.go:17`, `:80` | read |

## 2. The slice

Three tickets of the watcher plan, each cut to what mail age needs, and one register ticket.

### 2.1 D1, cut to its report-only minimum

`internal/watcher` gets `RunWatcher`, a daemon goroutine started beside `RunLimits` and never inside the reconcile pass. Each pass:

1. lists the interactive seats from the session store, meaning the live sessions whose `Runtime.Mode` is `api.RuntimeModeInteractive` (`internal/api/types.go:183-186`);
2. calls `MailReader.Read` once per seat, with A3's 500 ms bound per tier;
3. keeps the latest `MailState` per seat in memory, under a mutex, with the pass time.

Not in this cut: `TurnReader`, eligibility, `turn-no-ack`, `turn-ack-unknown`, re-arm on mail movement, pane capture, the composer read, records and the ring. `RunWatcher` takes a `MailReader` and a session lister, and nothing else. It imports no NATS and never `internal/mail/jetstream` (section 3 of the parent).

Pass interval: 60 s (ruling 3). The 10 min threshold (ruling 4) is not consumed in this slice, because nothing here is triggered. The register shows the age, and the reader compares it with 10 min.

### 2.2 D2, watcher liveness

This section uses the register's terms (seat-register section 4): `?` is a reading past its `valid_until`, and `-` is no reading, with a code from the closed vocabulary.

- **Pass stamp.** Each completed pass stores `last_pass_at`.
- **not-run.** When no pass has completed within three intervals (180 s), every mail cell reads `-` with `watcher-not-run`, and its `observed_at` is `last_pass_at`. That is how the parent's "`not-run` since T" (section 2) appears in a cell: T is the cell's `observed_at`.
- **Stale read.** A seat's stored reading whose `ObservedAt` is older than three intervals is past its `valid_until` and reads `?`, never its last value. This is the parent's "a stale mail read reads `unknown`" (section 2), in the register's mark for an expired reading.
- **Panic recovery, inside a seat's read.** The panic is recovered, that seat reads `-` with `mail-unknown`, and the pass goes on to the next seat.
- **Panic recovery, outside a seat's read.** The panic is recovered at the pass boundary. That pass ends without advancing `last_pass_at`, and the loop keeps running, so the next tick starts a new pass. If panics keep happening, `watcher-not-run` follows from the missing stamp.

### 2.3 W1, in mode report

- **The connection.** A new helper in `internal/bus` opens the JetStream handle, so `internal/bus` stays the only package outside `internal/mail/jetstream` that imports NATS. It dials the managed broker's URL as `d.bus.Admin()`, the identity the daemon already uses for its own reads (`bus_audit.go:28-29`), and returns the handle and a close function. `internal/daemon` passes that handle on to `jetstream.NewQueue` without naming any NATS type, so its import set does not change.
- **Lifetime.** The connection is long-lived: opened when the watcher starts, using nats.go's own reconnect, and closed when the daemon's context ends. If the dial fails, or the connection is closed when a pass starts, that pass redials once. If the redial fails, every seat reads `-` with `mail-unknown`, no value is kept from an earlier pass, and the next pass tries again.
- **Construction.** The daemon's start-up wiring alone builds `jetstream.NewQueue(js, jetstream.LocalPresence)` and hands `mail.SeatMail{Queue: q, Global: nil}` to `RunWatcher` as a `MailReader` (2.5 explains the nil).
- **Mode.** Daemon config key `watcher.mode`, in `internal/config` (`Config`, `config.go:245`), with values `off` or `report`. With `off`, no goroutine starts and the cells read `-` with `watcher-off`. The default is `report`. That default is this spec's own choice: the parent names the modes but no default. It means every daemon with a managed bus makes one bounded local read per interactive seat every 60 s.
- `get sessions` prints the mode (parent section 2, W1). This slice adds no per-seat column there (seat-register section 8, decision 1, weighs that against #801).
- No managed bus: when `d.bus` is nil, the watcher does not start, and the cells read `-` with `no-managed-bus`.

### 2.4 R17, the register cells

`register.Row` gains three cells: `mail.oldest_age`, `mail.last_ack_at` and `mail.source` (seat-register section 5, "Later"; parent section 9). `register.Input` gains the seat's watcher reading, and `registerRowFor` fills it from `RunWatcher`'s store, so `get register`, `describe session` and the pull file carry the same cells.

| cell | value | observed_at | valid_until | `-` or `?` |
|---|---|---|---|---|
| `mail.oldest_age` | `OldestAge` in whole seconds, on the broker's clock; `0` only when the read found nothing unread | the read's `ObservedAt` | `ObservedAt` + 180 s | `-` with a code when unknown or not run; `?` past `valid_until` |
| `mail.last_ack_at` | `LastAckAt`, or `never` | the same | the same | the same |
| `mail.source` | `seatmail`, followed by any of exactly four notes, each with its tier except `per durable`, which has none: `no live durable`, `no durable`, `per durable`, `age on the reader's clock`. Any other note text is dropped, not shown. | the same | the same | the same |

The four notes, and how they are matched:

- `no durable` means the seat has no durable at all, so the age counts everything the inbox holds on the seat's subjects from floor 0 (`seatmail.go:25`, `:220-234`). It is the note that tells a reader a whole-inbox age is not an ordinary reading, so it is never dropped.
- `no live durable` means the reading was taken from a departed durable's floor; `per durable` and `age on the reader's clock` are as in the parent.
- `SeatMail` joins its notes with `; ` (`join`, `seatmail.go:268-273`; `:139`) and prefixes a tier's first note with `local: ` or `global: ` (`seatmail.go:111`, `:119`, `:128`), so a local reading can arrive as `local: age on the reader's clock; no live durable`. The note is split on `; `. A part that starts with `local: ` or `global: ` sets the tier and has the prefix removed; a part without one belongs to the tier of the part before it. Each part is then matched exactly against the four notes, and a kept note is shown with its tier, as in `seatmail; local: no durable`.
- `per durable` is the one seat-level note: `ReadRows` appends it after both tiers, with no prefix, when the seat has more than one durable row (`seatmail.go:136-138`). It is matched before the carry rule above, never takes the tier of the part before it, and is shown with no tier, as in `seatmail; per durable`.

A read that returns an error, or a `MailState` in which any of the three fields the cells show (depth, oldest age, last ack) is `unknown` or `unsupported`, gives all three cells `-` with `mail-unknown`. No note is shown in that case: `SeatMail` carries the error text in `Note` (parent 11.3, "with the error in `Note`"), and that text never reaches a cell.

Codes added to the reason vocabulary in the change that first emits them (`internal/register/reason.go`): `watcher-off`, `watcher-not-run`, `no-managed-bus`, `mail-unknown`, `global-tier-ungranted`. The vocabulary test fails until each is listed.

Never shown: `mail.depth` as health (parent section 9; seat-register section 5, "Never"), mail bodies or subjects, raw error text.

### 2.5 The global tier

`SeatMail.Global` is nil in this slice, so `SeatMail` never reads a global tier and the daemon never dials the hub or the `global` domain. Because of that, `SeatMail` would mark every seat's global tier `no global address`, which is false for a seat that holds one. The daemon wiring therefore decides this itself, from two sources:

- **Cluster supervisors:** `config.ResolvedGlobalRole(role, admitted)` returns `supervisor` for the session's role (`internal/config/global_role.go:21`, which applies the default by role name and the cluster's admitted list; the field itself is never read directly, `internal/api/types.go:953-954`). That seat's global address is `mail.SupervisorGlobal(<cluster>)`.
- **Director:** marvel's `global_role` has no director value (`types.go:847-852`). marvel exports `DIRECTOR_GLOBAL_ROLE` only from a role's `global_role`, and refuses a recipe that sets it (`internal/company/recipe.go:323-338`; `docs/design/global-role-declaration.md`). So nothing marvel records today marks a session as director's global address. This slice adds no such marker, because adding one would widen its scope. This is a known gap. If director runs as a marvel session, its cells show the local-tier reading. Because `no global address` is not one of the four notes 2.4 passes through, the cells make no claim about the global tier either way. The global slice that follows names the marker together with the grant (section 6).

For a seat that holds a global address, all three mail cells read `-` with `global-tier-ungranted`. A local reading alone is never shown for such a seat. This follows the parent's aggregate rule, that any `unknown` makes the whole `unknown` (section 3), and 11.3: "Until it is granted, the global tier reads `unknown`, never a guess." Seats with no global address show their local-tier reading as normal.

## 3. A subset of the ruled design, line by line

| this slice | parent text | subset? |
|---|---|---|
| `RunWatcher` beside `RunLimits`, never inside reconcile | section 2: "A daemon goroutine, `RunWatcher`, runs beside `RunLimits` and never inside the reconcile pass" | yes |
| A pass reads mail through `MailReader` | section 2, step 1 | yes, step 1 only |
| No turn read, eligibility, capture or record | section 2, steps 2 to 5; step 4 is "for an eligible seat only" | omitted, not changed: a pass with no eligible seat runs steps 1 and 3 and captures nothing |
| No ring | section 2, step 6 "in a later phase only"; section 5 "held in the first build"; ruling, decision 1 | yes |
| `not-run` after three intervals, stale read `unknown` | section 2, last paragraph; D2 | yes |
| `get sessions` prints the mode | section 2; W1 | yes |
| Import boundary: `internal/watcher` imports no NATS; the adapter is built only in daemon wiring | section 3; A1's boundary test | yes; `internal/watcher` is already a later link of A1's test (`boundary_test.go:17`, `:80`) and becomes required once it exists, and `internal/register` is added (seat-register section 3) |
| 60 s pass | ruling 3, "Every 60 seconds." | yes |
| 10 min threshold not consumed | ruling 4 sets the eligibility threshold; this slice has no eligibility | yes, nothing contradicts it |
| Statusline as claude's turn source | ruling 2 | not used, no turn read |
| Report-only | decision 1, read from "kick off 2" | yes |
| Fields the register reads: `mail.oldest_age`, `mail.last_ack_at`, `mail.source`, the mode and `last_pass_at`, each with `observed_at`; never `mail.depth` as health | section 9 | yes, a subset of the allowed list |
| Unread, age and floor per 11.2 | section 11.2 | yes, computed by the merged `SeatMail`, unchanged |
| Global tier `unknown` until granted | section 11.3, A3 | yes (2.5) |
| Broker tests on a scratch loopback `nats-server` only | section 11.3 | yes (section 5) |
| D1 then D2 then W1; no surface before D2 | section 7: D2 blocked by D1, W1 by D1, A2, A3; E1 "no surface merges before D2" | yes: R17 merges after D2 and W1 (seat-register R17 is blocked by A3 and W1) |
| D1's mail pass built before B1 | section 7: D1 blocked by A1 and B1 | the one departure, ruled by director (01M8SJ6FBB); section 8 |

## 4. Who reads it

- **The seat's supervisor:**
  - `marvel describe session <seat>`, whose register block carries the three cells (R5, built);
  - the pull file `register.json` (R15, built), for a supervisor with no marvel CLI (#581). The file reads `not-run since T` when stale.
  - The `get register` RPC (R3) serves the same rows. The `marvel get register` one-line-per-role render is R4, not built and not in this slice.
- **Director's own mail:** until the global slice, a director session's mail cells cover the local tier only, so `director-mcp unread` stays the source for director's mail.
- **Director's sweep:** reads the same pull file or the RPC. The unread column of director's lane-ledger (parent 11.4) keeps reading `director-mcp unread` until the watcher's own pull file (E1) ships. This slice does not change director.
- **What a reader does with it:** compares `mail.oldest_age` with 10 min (ruling 4). A `-` or `?` is never read as zero or as clean.

## 5. Tests

Red tests first. Unit tests use `mailtest`; broker tests use a scratch loopback `nats-server`, as A3's do (`internal/mail/jetstream/broker_test.go`), never a fleet broker. Each test binary keeps the home guard (#1362).

1. **D1:** with a `mailtest` reader and two seats, one pass calls `Read` once per seat and stores both states. A capture or inject fake records zero calls.
2. **D1:** a reader that blocks past the bound gives that seat `-` with `mail-unknown` and does not stop the pass for the other seat.
3. **D2:** with a fake clock and no pass for 181 s, every cell reads `-` with `watcher-not-run`. At 179 s, the last values show.
4. **D2:** a stored state older than 180 s reads `?`, never its value.
5. **D2:** a panic in one seat's read gives that seat `-` with `mail-unknown`, and the pass stamp advances.
5a. **D2:** a panic outside any seat's read (in the session lister double) ends that pass without advancing the stamp. The loop still runs: the next tick starts a pass that completes and advances the stamp.
6. **W1:** mode `off` starts no goroutine, and the cells read `watcher-off`. `get sessions` prints the mode in both modes.
7. **W1:** no managed bus gives `no-managed-bus`, and no dial is attempted.
7a. **W1:** a failed dial gives every seat `-` with `mail-unknown`. When a later pass's redial succeeds, readings return, and no value from before the failure is shown in between.
8. **Boundary:** once `internal/watcher` exists, A1's test checks it as a required link, not a skippable later link (`boundary_test.go:17`, `:80`). `internal/register` is added to the package list, and the planted control is still flagged.
9. **R17:** a golden render of the three cells for a value, `-` with each new code, and `?`. The vocabulary test lists the five codes. A table test of the `mail.source` match feeds the note strings `SeatMail` builds, including `local: age on the reader's clock; no live durable` and `local: no durable`, and checks each of the four notes is kept with its tier and every other part is dropped. One row feeds a string ending `global: no global address; per durable` and checks `per durable` is kept with no tier while `no global address` is dropped.
10. **2.5:** a seat whose role `config.ResolvedGlobalRole` resolves to `supervisor` shows all three cells `-` with `global-tier-ungranted`. A seat with no global role shows its local reading. `no global address` never appears in any cell.
10a. **No hub dial:** the wiring passes `Global: nil`. On a scratch loopback hub and leaf pair, the hub's connection count and its `$JS.global.API` request count stay at zero across three passes, with a supervisor seat present.
10b. **Source text:** a `mailtest` read that fails with a planted error string shows `-` with `mail-unknown`, and the planted string appears in no cell, no RPC row and no pull file.
11. **Broker, loopback:** provision `AGENT_INBOX` and `AGENT_STATE` as declared, create `mcp_<id>_<instance>` with a presence key, and publish two messages.
    - One pass shows a positive age.
    - A later pass shows a larger age.
    - Acking the first message moves the oldest to the second.
    - Deleting the presence key reads the inherited floor with the note `no live durable`.
    - Deleting the durable `mcp_<id>_<instance>` as well leaves the seat with no durable: the pass reads from floor 0, the age is that of the oldest retained message on the seat's subjects, and `mail.source` shows `seatmail; local: no durable`.
    - The admin identity is the only credential used.

## 6. The global-tier gap

The daemon's existing credential is the managed local broker's admin identity. This slice reads the local tier with it and nothing else. Reading a seat's global tier, as A3 reads it, needs these two subjects added to that cluster's leaf user's `publish` allow on the hub:

- `$JS.global.API.CONSUMER.LIST.GLOBAL_TO_<cluster>`, to list the seat's global durables;
- `$JS.global.API.STREAM.MSG.GET.GLOBAL_TO_<cluster>`, to read the oldest unread message's stored time. `$JS.global.API.DIRECT.GET.GLOBAL_TO_<cluster>.>` is the alternative if the stream allows direct get.

For director's global address, the same two subjects are needed with `GLOBAL_TO_DIRECTOR`, on the leaf of the cluster where director runs. `STREAM.INFO` and `CONSUMER.INFO` on `GLOBAL_TO_<cluster>` are already granted (director `probe/nats-global-tier/hub/nats-server.conf:101-108`, at director `0e0e364`). The same slice also names the session marker for director's global address (2.5).

One premise is unchecked: whether the daemon's admin identity on the local broker can reach the hub's `global` JetStream domain across the leaf at all. The builder of the later global slice checks that first, on a scratch hub and leaf pair. The grant is the operator's to make. This slice does not depend on it.

## 7. Out of scope

- The ring: G1 to G4. The ring claim (G1a) already exists and is not touched.
- Pane capture and the composer read.
- `TurnReader` and every B and C ticket.
- Records, pushes and E1's surfaces: the event, the `describe session` watcher field and the watcher's pull file.
- The global tier (section 6).
- `marvel get register`'s CLI render (R4).
- Any change to director.
- Any launchd agent, login item or cron entry. The watcher is a daemon goroutine only.

## 8. The one departure, ruled

In the parent plan (section 7), D1 is blocked by A1 and B1, because D1's eligibility reads a turn. This slice builds only D1's mail pass, which reads no turn, so it starts before B1 lands. Director accepted this sentence as the ruling for that departure (01M8SJ6FBB, 2026-12-01):

> "D1's mail pass (section 2, steps 1 and 3) is blocked by A1 only; D1's eligibility, turn and capture parts stay blocked by B1."

Nothing else in the plan's order changes: D2 follows D1, W1 follows D1, A2 and A3, and the R17 surface follows D2 and W1.
