# The secret file lifecycle: token and password files that outlive their seat's temp dir

- **Status:** design, not built. The four rulings were made on 2026-11-28
  (section 13). The
  build goes to a marvel builder, red tests first, per the plan in
  `secret-file-lifecycle-plan.md`.
- **Author:** the arcaven team's architect seat, from a four-seat design
  party (security and credential custody, runtime substrate, SRE,
  distributed systems) that closed at round 3 of 6.
- **Checked at:** marvel `origin/main` 6bcedac2. Every line cite below is at
  that commit.
- **Issue:** #1626. **Near-term fix:** #1628.

A marvel seat older than about three days can lose its heartbeat and its bus
reconnect without anyone noticing. marvel writes each seat's token file and
bus password file once, at launch, under the per-user temp dir, which macOS
cleans of old files. Nothing rewrites them, and a missing file is reported as
"its producer is not sending MARVEL_HEARTBEAT_TOKEN". On mokuzai about 1,100
`heartbeat.refused` an hour went unnoticed (I-871), from 03:35 to about 13:50
local on 2026-11-28, which is the 11,150 refusal lines of that day. It was the third episode
there: the first refusal on 2026-11-19, 11-22 and 11-28 came at 03:35:29 to
03:35:36 local, within seconds of the temp-dir cleaner's daily run, and no
other day in the retained logs has one.

This design moves the files out of the temp dir, gives each launch its own
file, repairs a missing or damaged file from the daemon without a relaunch,
and names the condition where an operator looks.

## 1. Today (marvel origin/main 6bcedac2)

- Dir: `$TMPDIR/marvel-tokens-<layout tag>`, 0700, owner and mode checked;
  `MARVEL_TOKEN_DIR` overrides; a per-pid dir when the home does not resolve
  (`internal/session/manager.go:320-324`, `:643-659`).
- Name: `<sha256(workspace/name)[:16] as hex>.token` and `.pass`
  (`manager.go:204-219`). Every incarnation of a key shares the path.
- Writers: launch only (`manager.go:1821`, `:2411`, `:1878-1885`). Remover:
  session drop, at a recomputed path (`manager.go:306-317`, `:2541`).
- The daemon keeps the token hash in bolt and the plaintext only in memory
  (`internal/api/types.go:540-565`); after a restart it cannot rewrite the
  same token.
- Producers re-read the file on every beat: the read is
  `api.HeartbeatTokenFrom` (`internal/api/heartbeat.go:42-52`), called per
  beat through `api.NewHeartbeatRequest` (`cmd/marvel/ctxforward.go:486`), and the director shim re-reads the password
  file on every connect. A missing token file reads as no token.
- No adapter opts out of file delivery, so every real seat is by file.
- macOS dirhelper cleans files older than 3 days in the per-user temp dir.
  On kinu a resident dirhelper has not run its daily pass since boot, so the
  purge there is deferred, not prevented: 11 of 26 live token files are past
  3 days.

## 2. The reading of "no plaintext token at rest"

Director's ruling stands with one reading, which this design asks to have
confirmed (decision R1): the plaintext token never rests in anything the
daemon can read back after a restart (bolt, the layout's durable state,
logs, RPC). It rests in exactly one delivery file per seat, mode 0600,
owned by the seat's user, which the daemon writes and never opens for
reading. The `types.go` comment that says "nowhere else" predates file
delivery and is corrected.

Both artifacts are issuance under ADR-009: the token's only audience is the
marvel daemon, and the bus password's only audience is marvel's own broker,
whose passwords marvel already keeps in `state/nats`.

## 3. Where the files live

A dir under `<layout home>/run/`, created 0700 with today's owner and mode
refusal. Its name must differ from `run/seat-secrets`, which already exists
for the FIFO hand-over and has a different lifecycle; both come from one
`paths.Layout` function. A `MARVEL_TOKEN_DIR` override that points back under
the temp dir raises an event at start. One path on macOS and
Linux. No temp dir, and no per-pid fallback for secrets: no file is better
than a file the next daemon cannot find. `MARVEL_TOKEN_DIR` keeps working as
an override.

On macOS the dir is excluded from Time Machine at creation with the sticky
`tmutil addexclusion` (no root). A failure is an event, not a launch
refusal, and it also shows as a HEALTH condition (`backup-exclusion failed`)
on every seat with a file in the dir, and in daemon.status, until an
exclusion succeeds. Section 2 allows exactly one at-rest copy, and a backup
that holds the dir is a second one.

## 4. Names and records

Each launch gets its own file. The session record carries:

- `TokenPath` and `PassPath`: random 128-bit hex names from crypto/rand,
  decided at `Create` and written in the same store write as the hash,
  before the pane starts; never re-derived (vote V1, 4 of 4);
- `BusUser`: the bus user the seat was launched with;
- `TokenFileHash` and `TokenFileStat`, `PassFileHash` and `PassFileStat`:
  the hash written and an `lstat` fingerprint of dev, inode, size, mode,
  uid, mtime and ctime, taken after the rename (vote V2, 3 of 4; ctime is
  the only field that catches `cp -p` onto the live file);
- `PrevHash`, `PrevUntil`: the grace slot (section 6), only with S10.

Every writer and remover uses the recorded path and nothing else. Before any
write or delete the daemon checks that the path is inside its own secrets
dir, matches the name pattern, and is not a link.

An orphan from an earlier daemon keeps reading its own old file, which the
sweep removes, so it presents no token while the current seat's file is
present: the `token-file-present` cause, which is the orphan signal after
this change.

## 5. Writers

- **Launch.** Writes to the recorded path, then `lstat`s it and commits the
  written hash and fingerprint. One per-session writer lock covers launch and
  every later write.
- **Adopt and every reconcile pass (2 s).** `lstat` the recorded token and
  password paths. A pass skips only a launch in flight (its session lock is
  held, or its state is pending). A running record with no written hash,
  which an S1-only build leaves, is backfilled from `lstat` on its first
  pass and is not skipped. Repair when the file is missing, the fingerprint
  changed, or the record's written hash (`TokenFileHash`) differs from its
  current hash (`HeartbeatTokenHash`). That last test compares record
  against record: the daemon never opens or hashes the file. Never repair on
  a refusal.
- **Restore without a mint (S3).** The password file is rewritten with the
  password of the recorded `BusUser`. The token file is rewritten only while
  this daemon still holds the token in memory, which covers the seats it
  launched. After a daemon restart the token cannot be restored this way,
  and the condition stays in HEALTH; the operator's recovery is a re-cast
  (I-852). Ruling R4 keeps it so until S4's counts show losses.
- **Token repair by re-mint (S10, deferred by ruling R4; not filed as work)**,
  in this order:
  1. mint a new token;
  2. commit `HeartbeatTokenHash`, `PrevHash` and `PrevUntil` to bolt, and on
     a failed commit restore the in-memory record and write nothing;
  3. write a temp file in the same dir, fsync, rename over the path, fsync
     the dir;
  4. `lstat` and commit the written hash and fingerprint.
  A crash at any point converges at the next pass, at the cost of at most
  one extra re-mint.
- **Rate cap** per session (for example one a minute, a few an hour); at the
  cap the repair stops and the condition shows as `remint-capped`.
- **Every repair is an event** with the session, the cause, and the old and
  new hash prefixes; never the token.
- **Remove** at the recorded paths on session delete. **Sweep at daemon
  start**, under the bolt lock and under a flock on a lock file in the
  secrets dir, which the sweep (S7) takes at start and holds for the
  daemon's life; a dir it cannot lock is not swept. The lock file is
  `.sweep.lock`, taken with `flock(LOCK_EX|LOCK_NB)`; a held lock means no
  sweep and a log line. The sweep runs once, before the daemon adopts or
  spawns, follows no link, removes only regular files and emits one
  `secret.file.swept` event per file. A file named by any record other than an
  ended legacy seat's stays, whatever that seat's state. Only pattern names in
  the layout's own secrets dir that no record names, plus recorded legacy
  paths whose session is gone; one event per file. Never
  `$TMPDIR/marvel-tokens-*` wholesale.
  The whole sweep waits while any alive seat that takes its token by file has
  no recorded `TokenPath` (a seat cast before S1, or a record that lost its
  path after a downgrade and an upgrade), or carries a legacy mark whatever its
  `TokenPath`: adopt records the key-derived paths when it marks a seat, so on
  the next start the record names a path while the pane still holds its own file
  that no record names. One log line names what held the sweep: the seats with
  no mark and no path ("other") and each legacy mark (legacy-path,
  legacy-path-unknown, legacy-path-unconfirmed) with its count. A mark this
  build does not know counts with legacy-path-unknown. The mark is set in the
  restore pass, after the sweep, so on the first start after S6 a seat cast
  before S1 counts as "other". A marked seat stops holding the sweep when it
  ends or is re-cast, whichever comes first; an ended seat's legacy files are
  then removed. Until then the sweep is inert on a host that still runs such
  seats (marvel#1663).
  Under a `MARVEL_TOKEN_DIR` override that names a directory other than the
  layout's secrets dir (compared as resolved paths), nothing is swept, and stale
  files there are the operator's to remove; nor is anything swept when the
  layout's own secrets dir is a link, or from a store that holds no session
  record (which covers one with no state file, empty at start): an empty
  store names nothing, so files left by a previous store stay until the operator
  removes them.

## 6. The grace slot (S10 only)

After a repair re-mint, the previous hash admits `heartbeat` and `bus.beat`
for a short fixed time (about 30 s, daemon clock), so a beat read before the
rename is not refused as an orphan. It is never accepted by `handoff.put` or
`AuthenticateLiveSession`. One slot: a second repair replaces it. A beat
admitted on it is counted as `prev-token`. An expired `PrevUntil` is cleared
at start. A revoke (a reap, an operator rotation, a suspected leak) sets no
grace and clears an open one.

## 7. Missing, stale and damaged files: what shows

- The pass emits `secret.file.missing` (onset), the repair event, and a
  clear. Onset and clear are never throttled; repeats keep today's throttle.
- On a no-token refusal for a by-file seat the daemon `lstat`s the recorded
  path and names the cause: `token-file-missing`, `token-dir-missing`,
  `token-file-replaced`, or `token-file-present`. A wrong-token refusal is not
  one of these: it emits `heartbeat.stale`, or `heartbeat.revoked` for a
  revoked token. The message names the file, never the token.
  Amendment (director, 2026-11-29, I-872 S4): a `token-file-present` refusal
  means the file is as written and the sender presented none, which is most
  often an orphan beside a live seat that beats fine. It records the orphan
  sighting and counts in the cumulative total, and it does not set the seat's
  `RefusedSince`, `RefusedCause` or `RefusedCount`, so it fires no onset and
  the seat's own record does not flap on alternate beats.
  A seat whose producers disagree, one refused and one admitted, sets and
  clears on alternate beats; that is the signal that one producer is not
  reading the seat's file, and RefusalsTotal beside the onset count shows its
  rate.
- The session record carries `RefusedSince`, `RefusedCause` and
  `RefusedCount`, set on the first refusal and cleared on the first admitted
  beat. The HEALTH cell shows them on every healthcheck type, for example
  `alive (refused: token-file-missing)`, `(repair capped)`,
  `(repair failed: <class>)`, `(legacy-path)`.
- `marvel describe session` shows `secret repairs: N, last <time> <cause>`;
  daemon.status carries refusal and repair counts per cause.
- Who is told, by what channel, and at what threshold is the alerting
  track's. These are its inputs. None gates a merge or a launch.

## 8. Recovering a running seat

Producers re-read on every beat, so a restore reaches a running seat within
one pass (2 s) and needs no relaunch, for the seats this daemon launched.
After a daemon restart the token half would need S10, which ruling R4
defers; the operator re-casts. The password half also depends on the shim still
retrying: it stops about 2 minutes into a bus outage (I-870 finding), which
is the reconnect track's. One exception sits in director: a
director shim that started while its token file was unreadable turns
bus.beat off for its life (`director cmd/director-mcp/busbeat.go:90-110` at director main 5354503).
That is a separate director ticket; until it lands, "no relaunch" is false
for such a shim.

## 9. Seats running today

They hold key-derived paths, under the temp dir or, after #1628, under the
new dir, and no recorded path. On its first adopt the upgraded daemon
derives the legacy path for each known legacy class. A present file must
check out (`lstat` shows a regular 0600 file owned by this user); a missing
file is recorded when the layout's own 0700 legacy dir checks out. Either
way the record is marked `legacy-path`; a present file that fails the check
is not recorded, and a record no legacy class matches is marked
`legacy-path-unknown`. The path guard accepts the layout's own legacy
dirs only for a marked record. Per ruling R2 it shows `legacy-path` in
HEALTH, restores the legacy password file in place with a confirmation step,
and recommends a re-cast, seats cast before S1 first. The confirmation step:
the restore is confirmed by an admitted beat that arrives after it. For a role
on `HealthCheckBus` that beat is the bus beat (`LastBusBeat`), because only it
shows the restored bus password works; for any other role it is the next
admitted heartbeat, and the record's `LegacyConfirmedBy` says which of the two
confirmed it, so a heartbeat is not read as proof of the bus password (director
ruling 01M8QHWCXS). If no such beat arrives within a window, one minute by default
(`Manager.LegacyConfirmWindow`) and never shorter than the role's own health
check timeout, the record is
marked `legacy-path-unconfirmed` and the daemon stops writing there. A count of
passes is not used: a pass runs about every 2 s and a seat beats about every
30 s. A marked seat with no recorded password path, which is one whose
present file failed the check, is written nothing: the guard admits only
recorded paths. A relaunch moves the seat to the new layout.

## 10. Exposure

- kinu: token files only (no bus section in kinu's marvel config, so no
  password files). The purge is deferred by a resident dirhelper. Same-user
  exposure is unchanged: any process as the operator can read every seat's
  file (aae-orc-ww33y).
- mokuzai: the purge is the cause. dirhelper relaunches
  nightly; 100% of refusals are no-token, starting in hour 03 CST.
- corporate: deferred like kinu (56 token files past 72 h) and, unlike
  kinu, 28 password files, so one dirhelper relaunch takes both halves.

## 11. Release note

No downgrade past S1 without relaunching seats: an older daemon ignores the
recorded paths and removes at a recomputed one. A user sandbox profile that denies the real home and allows the pass file in
the other order worked while the file sat under the temp dir and breaks once
it moves into the home. marvel's own example profile allows it last and
keeps working.

## 12. Out of scope

`marvel stop` arguments, shim reconnect, the dev-channels prompt, FOR-filter
pending, and alerting in general.

## 13. Rulings

The operator ruled on all four on 2026-11-28 (relayed by director), on the
party's recommendations.

- **R1, the reading of "no plaintext token at rest"** (section 2): confirmed.
  The plaintext token rests only in one 0600 delivery file per seat, which
  the daemon writes and only `lstat`s. The party voted 4 of 4.
- **R2, seats launched before the move** (section 9): option (c). Mark
  `legacy-path` seats, show it in HEALTH, restore the password file in place
  with Batten's confirmation step, and recommend a re-cast, corporate first.
  The party split 2 to 2; dissent (option a, restore in place including the
  token): Batten, Ezra.
- **R3, #1628**: option (b). Land it as the stopgap. Its password restore
  must use the launched bus user, or restore no password until `BusUser` is
  recorded. The party voted 3 of 4; dissent (option a, stop it): Batten.
- **R4, recovery without a relaunch**: option (c). Ship S1 to S4 first, and
  bring S10 back to the operator once S4's `token-file-missing` counts show
  losses. S10 is not filed as work yet; re-casting stays the recovery. The
  party split 2 to 2; dissent (option a, ask now): Batten, Ezra.
