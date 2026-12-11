# What reap and reclaim may destroy, and when a finished seat stops being listed

- **Date:** 2026-12-10
- **Status:** design for review. Nothing is built. Every requirement is provisional (`[P]`). The rulings named in section 5 belong to the operator, through director.
- **Author:** team arcaven, role architect, on operator ask I-720 and bd aae-orc-2cms (with aae-orc-9ttk).
- **Method:** read-only, at marvel `4001e3f4`. No daemon, reap or tmux command was run.

Two questions decide whether an operator can trust what marvel shows and what it destroys. First, `marvel reap --confirm` and `marvel daemon --reclaim` can take out sessions that are not the acting daemon's. Second, a finished script seat stays in `marvel get sessions` with no end date, so the list grows with seats nobody runs any more. This note answers both with small changes and names the rulings.

## 1. Premises, at marvel 4001e3f4

- `--reclaim` makes the daemon start with `AdoptOrKill` instead of `AdoptOrLeave` (`internal/daemon/daemon.go:903-905`). `AdoptOrKill` runs `reconcilePrefix("marvel-", KillUnrecorded)` (`internal/session/manager.go:1163`). It kills a whole `marvel-*` tmux session whose workspace is not in this daemon's store (`:1263`), and a pane with the `@marvel_pane` marker that is not in the store (`:1336`). With no bolt store it kills every marked pane (`:1146-1150`).
- `marvel reap` lists the same set without `--confirm` (`UnrecordedTmuxState`, `manager.go:1365-1408`). With `--confirm` it calls `AdoptOrKill` again (`daemon.go:3125-3127`), so the kill set is recomputed at confirm time, not taken from the list the operator saw. The listing already says "These may belong to another running daemon. Check before confirming." (`cmd/marvel/main.go:1026-1029`).
- Neither path checks for a live foreign owner. The only tmux mark is `@marvel_pane=1` (`internal/tmux/driver.go:147`, `:715`), which says "marvel made this", not which daemon did. Session names are `marvel-<workspace>` (`manager.go:1131-1133`). The `MARVEL_*` variables stamped into a pane (`internal/runtime/adapter.go:476`, `:568-571`, `:655`) are never read by reconcile or reap.
- Daemons are kept apart by their tmux server: each marvel home (`$MARVEL_HOME`, or `~/.marvel` when it is unset; `internal/paths/paths.go:62-72`) gets its own server, named `marvel-` plus eight hex of sha256 of that home (`:213-231`). The one way two daemons share a server is the `MARVEL_TMUX_SOCKET` override (`internal/tmux/driver.go:166`).
- A finished headless run is `succeeded` or `failed`, or `crashed` (`internal/api/types.go:17-37`). A succeeded headless run, or one that exited 78, keeps its replica slot (`internal/api/budget.go:252-268`), as ADR-010 rules.
- What removes a finished row today:
  - The next firing of a scheduled role deletes earlier firings' finished rows (`internal/team/controller.go:1544-1555`).
  - A crash replacement clears crashed rows (`:1543`).
  - A scale-down sheds the oldest rows first (`:1463-1479`).
  - `marvel delete` removes them (`daemon.go:2047-2085`).
- Nothing removes a finished row by age. The searches for retention, ttl, prune, gc and expire found only account-series retention, `work --prune`, and the schedule's run-history cap of three succeeded and three failed runs (`internal/api/schedule.go:285-286`, `:324`). That cap trims run records, not session rows.

## 2. Can a destroyer tell a live owner? (aae-orc-9ttk)

Not today: no session carries its creating daemon's identity. Under aae-orc-2cms's own branch rule, that means keep the behavior and make the listing say plainly that it cannot tell. The listing already does. Three gaps remain, and each is small.

- **[P] R1. Confirm acts on what was shown.** `reap --confirm` destroys only the items the preceding listing printed. The listing prints a short digest of its item set. `--confirm <digest>` refuses if the recomputed set differs, and prints the difference. A set that grew between listing and confirm is exactly the case where a live daemon started meanwhile.
- **[P] R2. A shared tmux server refuses by default, detected by what is on the server.** Two homes can share a server in two ways: `MARVEL_TMUX_SOCKET` forces one, or the derived name collides, since it keeps only four bytes of the home's hash and the code says a collision puts two homes on one server (`internal/paths/paths.go:208-212`, `:228-230`, at marvel main `9f83bb8b`). A check on how the socket was named misses the second way, so R2 checks the server itself:
  - The daemon stamps the server with a user option, `@marvel_home`, set to its full marvel home path, only when its own session create started that server: before the create it asks the server for its sessions, and only a "no server running" answer, followed by its own create, counts as starting it. It never stamps at start, at adopt, or when it joins a server that was already running, stamped or not. That matters because both destroying paths run through adopt: `--reclaim` is the daemon's start with `AdoptOrKill` in place of `AdoptOrLeave` (`internal/daemon/daemon.go:902-905` at `9f83bb8b`), and `reap --confirm` calls `AdoptOrKill` too (`:3125-3127`), so a stamp taken at start or adopt would let a destroyer claim an unset server just before reading it. tmux keeps user options at server scope (`tmux set-option -s @marvel_home <path>`, read back with `show-options -sv`; checked on tmux 3.7b against a scratch server). The stamp lives only as long as the server process, and with `exit-empty` on (tmux's default, which marvel does not change) the server exits when its last session ends, so stamping on the create that starts a server is what makes a server carry a stamp from its first session, whichever home started it.
  - Only the daemon that started the server stamps. A daemon finding a foreign stamp, or no stamp, when it joins a running server records a shared-server event and still creates its session; this design changes no spawn.
  - **Migration cost, stated plainly.** A server already running when stamping ships carries no stamp, and nothing stamps it later, so `reap --confirm` and `--reclaim` refuse on it by default until its tmux process exits (normally when its last session ends) and a later create starts a fresh, stamped one, or until the operator accepts the risk with `--include-shared`. That is the price of never letting the first upgraded daemon claim a server two homes may share.
  - Before `reap --confirm` or `--reclaim` destroys anything, it reads the option fresh. A value other than its own home means another home owns or shares the server, and both refuse with that reason. An unset value also refuses, on both paths: a server with live sessions and no stamp was started before stamping existed, or by a daemon that does not stamp, and a destroyer cannot tell whose it is. A destroyer never stamps; it only reads.
  - `--include-shared` lifts the refusal for a foreign or an unset stamp, as before. `MARVEL_TMUX_SOCKET` stays a reason to refuse on its own, because a forced server is shared by intent.
  - Limit: tmux has no compare-and-set, so two daemons whose first creates race on a colliding socket can each see "no server running" and each stamp, and the later stamp wins. The check runs again before every destructive act, and the collision itself is rare (about n squared over 2 to the 33rd for n homes on one host, since the tag is 32 bits; for 10 homes the exact pair count, 45 over 2 to the 32nd, is about 1 in 95 million), so this window is accepted and named, not closed.
- **[P] R3. Unattended reclaim gets the stricter answer.** `--reclaim` runs at startup with no one watching, possibly from a service unit. It keeps today's kill set only under R2's condition. In addition, it never destroys a `marvel-*` session that has a client attached (`tmux list-clients -t`); it logs and leaves that one. Reap is interactive and has shown its list, so R1 is its guard.
- **Later, not proposed now: an owner mark.** Stamping `@marvel_daemon=<root lock id>` on each pane at creation would let both paths refuse a live foreign owner and offer `--include-live`. That is the 9ttk probe's build. It costs a per-pane option, and a recovery story for panes made before the stamp. Hold it until a host actually runs two daemons on one server; R2's server stamp already tells a shared server apart, and the pane mark would add which panes are whose.

## 3. When a finished script seat stops being listed (I-720)

The operator, I-720 (2026-11-23), verbatim: "the fleet has several "old" seats that are scripts run and no longer in service, how should these get reclaimed over time so they are not presented forever?"

Three classes of finished row stay forever today:
- **(a) Rows left after a role is scaled to 0.** The scale-down branch deletes rows when the slot count exceeds the desired count (`internal/team/controller.go:1463-1479`). For a role at `replicas = 0`, a succeeded or exit-78 row counts as a slot (`CountReplicaSlots`, `:1301`; for a scheduled role, only the current firing's rows, `:1302-1307`), so the role's slot count exceeds its desired count of 0. Read as written, each tick deletes that many rows, picked oldest first from all of the role's rows, not by kind (`:1472-1477`). `planRole` runs on every tick and scale-down fires while the slot count exceeds the desired count (`:1463`), so it keeps deleting the oldest rows, tick after tick, until no slot-holding row is left. The rows that stay are the failed or crashed rows newer than the newest slot-holding row: they hold no slot, and once the last slot holder is gone nothing counts as excess. This is a reading of the code, not a run, and it was not traced for a scheduled role whose schedule was removed.
- **(b) An unscheduled headless run that succeeded or exited 78.** It holds its slot by ADR-010, so the controller does not relaunch it. That is the design, not a leak, as long as the role is still declared.
- **(c) The rows of a role removed from the manifest.** Whether a manifest apply deletes these was not verified here. The probe in section 4 settles it.

Proposed:
- **[P] R4. Retire a finished row whose role is out of service, after N days.** The controller deletes a finished row older than N days since it ended in exactly two cases:
  - its role is no longer declared in the team (class c);
  - its role is declared at `replicas = 0` and the row holds no slot (a failed or crashed row that scale-down leaves, class a).

  It never deletes by age a row of a role declared at `replicas` above 0, scheduled or not. There a succeeded or exit-78 row holds its slot by ADR-010, and deleting it would make the role run again (`internal/api/budget.go:252-257`, `controller.go:1301`). The next firing or a crash replacement handles the other rows. The run history keeps the record of every deleted row.
- **[P] R5. Hide old finished rows by default.** `marvel get sessions` leaves out a finished row older than N days, with a count line ("4 finished sessions older than 7 days hidden; --all shows them"). This is display only, and slots are unchanged. It covers class (b) for the reader without touching the slot rule.
- **N: recommended 7 days.** That is long enough to read a week's scheduled runs after the fact, and shorter than the bus's 8-day durable threshold, so a retired seat's mail record outlives its row. An operator who wants longer sets it per workspace.

## 4. Acceptance (ADR-011)

- R1: a session-manager test lists a set, adds one unrecorded session, and asserts `--confirm <old digest>` refuses with the difference printed and kills nothing.
- R2: a test with `MARVEL_TMUX_SOCKET` set asserts `reap --confirm` and `--reclaim` refuse without `--include-shared` and proceed with it.
- R2, the collision case: a test on a scratch tmux server stamps `@marvel_home` with another home's path, with no `MARVEL_TMUX_SOCKET`, and asserts both paths refuse without `--include-shared`; a second test with the option unset and live sessions asserts both paths refuse without `--include-shared` and that neither stamps.
- R2, session creation: a test asserts that a create which starts the server (no server running before it) stamps it with the creating home; that a create joining a running unstamped server leaves it unstamped, records the shared-server event and still creates the session; and that a create joining a foreign-stamped server leaves the stamp, records the event and still creates the session.
- R2, live migration with two homes: on a scratch tmux server started with no stamp, homes A and B each have live sessions. A's daemon restarts and adopts, and creates one more session; the server stays unstamped. A's `reap --confirm` and `--reclaim` both refuse and destroy none of B's sessions, and with `--include-shared` they proceed. The `--reclaim` row runs through the daemon's start, so the order of adopt and the check is pinned and the server is still unstamped afterwards.
- R2, the restarted server: on a scratch tmux server, home A creates a session (stamping), every session ends so the server exits, home B creates a session on the same socket (stamping B), and A's `reap --confirm` and `--reclaim` both refuse with the foreign stamp and destroy nothing.
- R2, read fresh: a fake-driver test whose stamp changes under the run. (a) The stamp holds this home when the kill set is found and turns foreign before the first kill: no target is destroyed, and both paths refuse without `--include-shared`. (b) A kill set of three targets, with the stamp turning foreign after the first kill: the first is destroyed, the second and third are not, and the refusal names the stamp. Each row runs for `reap --confirm` and for `--reclaim`.
- R3: a test with a fake attached client asserts `--reclaim` leaves that session and logs it.
- R4: a controller test with a fake clock asserts a failed row of a role at `replicas = 0` and a row of a removed role are deleted after N days and not before. A succeeded row of an unscheduled headless role at `replicas = 1` is kept at any age.
- R5: a CLI test asserts the hidden count line and `--all`.
- Probe for class (c): apply a manifest without a role that has finished rows, then list sessions on a scratch daemon. This is Not yet measurable here, because no daemon was run for this note.

## 5. Rulings needed

- **R3: whether an unattended `--reclaim` should also refuse on any attached client.** The recommendation is yes. A human attached to a pane is a live owner marvel can see, today, without the owner mark.
- **N: the default.** The recommendation is 7 days.
- **R4: whether the controller deletes rows of a retired role by age, or only hides them (R5 alone).** The recommendation is to delete, because those roles are out of service by the manifest's own word.

This recommendation is valid until 2026-12-17; the architect seat re-checks it then.
