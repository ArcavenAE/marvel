# Security operations demo reels

A viewer should be able to watch marvel run a security operations cluster
where teams in different disciplines hand work to each other. Three short
reels on one fictional cluster show that with no model login. Every command
on screen is checked by a test, so the reels stay true as marvel changes.

Design for review. No code lands until this doc and its plan
([secops-demo-reels-plan.md](secops-demo-reels-plan.md)) are reviewed.

- Author: the product team's architect.
- Checked against marvel `origin/main` 1e3b15c2.

## How the design was reached

A five-member review panel worked the question over three rounds, with a
forced vote in the last one. The panel covered monitoring, incident response,
vuln management and security engineering, a terminal-demo director, and a
challenger who argued for disciplines outside that list. The maintainer
ruled on the items the vote left open.

| Item | Result |
|---|---|
| Teams per reel | at most four (vote 3 to 2), measured before recording; three if four does not read |
| Main reel chain | monitoring, incident response, vuln management, security engineering (4 to 1) |
| Main reel last frame | incident closed with its owner named, after the PASS, the closed ticket and the quiet source (split vote, ruled) |
| Reels | three (4 to 1) |
| Commits on screen | none; files and PASS lines only (5 to 0) |
| Repository | this one (5 to 0) |

## Premises, verified

| Premise | Check | Result |
|---|---|---|
| The tape conventions exist | `git ls-tree origin/main docs/media/` | c1, c3, e1, e2, hero, m3 and tour tapes; e1.tape carries the MARVEL_ guard, a scratch HOME and TMUX_TMPDIR, `Wait+Screen` before each Show, and a transcript held equal by `cmd/marvel/e1_tape_test.go` |
| A simulator seat can receive work | read `cmd/simulator`, `internal/simulator` | false: it never reads stdin; its Lua hooks only create, kill, list and scale |
| `marvel inject` reaches a shell loop in another team | a scratch daemon (every MARVEL_ variable unset, scratch HOME and TMUX_TMPDIR), two teams of `image = "generic"` seats running a read loop, `marvel inject <seat> '<text>' --key Enter`, then `marvel capture` | true: both seats printed the line within 1.5 s; `marvel events` recorded `session.injected` for each |
| An injected line prints once | the same run | false: the pty echoes it, so the loop needs `stty -echo` |
| HEALTH reads for a loop seat | the same run | "unknown": a loop has no heartbeat, so the watch pane leaves HEALTH out |
| `marvel stop --teardown` ends every seat | the same run, teardown from an EXIT trap | false at the first measurement: both loop panes outlived it in the scratch tmux server. At f1993d0d it is true: with a live daemon, `marvel stop --teardown` leaves nothing alive within 1 s, because the seat script traps HUP. The case that still leaks is a daemon already killed by KILL, where `tape_teardown` has nobody to ask and does nothing, so the reel's teardown also ends the scratch tmux server and the recorded seat pids |
| Seats can inject each other | not run | unverified; a driver script outside the seats types every handoff |
| The reel 3 kill point and the replacement's resume line | the ratified hop table, `docs/design/secops-demo-reels-hops.md` (director, sha256 4ca731d0) | corrected: the kill comes after hop 3, not "halfway", and the commander's hop 2 line is `INC-0042 opened, owner commander`, so the replacement prints `resuming: INC-0042 opened, owner commander`; the driver, not the tape, runs the kill and waits on the replacement's pane for that line |
| The name a one-replica seat comes back under after `marvel kill` | a scratch daemon, measured at marvel 5a5d3ef (0.1.0-alpha.20261211, an ancestor of main, not at the base 1e3b15c2), one team with one `replicas = 1` role, `marvel kill <ws>/<team>-<role>-g1-0`, then `marvel get sessions` after 5 s | `-g1-0` again, which agrees with docs/media/c3.txt on main; the `-g1-1` in e2.txt comes from a two-replica role |

## The fictional org

"Example Freight", a freight company whose hosts live under the reserved
`.example` domain (RFC 2606): `dock-gw-02.example-freight.example` and
`wh-scan-07.example-freight.example`. Ticket and incident ids are invented
(INC-0042, VULN-114). No real company appears.

## The cluster: one manifest, six teams

`examples/secops.toml`, workspace `secops`. Every role runs the same seat
script, `scripts/secops-seat.sh <team>/<role>`, with `image = "generic"`.
The command is a relative path, `../scripts/secops-seat.sh`, the form
`TestExampleManifestRelativePathsReachTheirTargets` holds examples to. There
is no healthcheck.

| Team | Roles (one replica each) | Visible act |
|---|---|---|
| monitoring | triager, tuner | an alert on a dock host survives triage; later the tuner marks the source quiet |
| incident-response | commander, scribe | INC-0042 opens with an owner; the scribe stamps timeline lines; the commander closes it |
| vuln-management | analyst, clerk | the root cause becomes VULN-114 with an owner and a due date; the clerk closes it |
| security-engineering | fixer, reviewer | the fixer writes a config file into the scratch dir; the reviewer prints PASS |
| threat-intel | analyst | an advisory names an indicator; later a lesson lands back |
| detection-engineering | writer, tester | a rule file appears; the tester prints PASS on a canned event |

That is eleven seats. No reel's chain crosses more than four teams. The
other seats sit idle in the watch table.

## The seat script

`scripts/secops-seat.sh <tag>`:
- runs `stty -echo`, so an injected line prints once;
- prints `[<tag>] ready`, then prints each line it reads as `[<tag>] <line>`
  and appends it to `$SECOPS_LOG`;
- appends every line to its journal, `$SECOPS_DIR/journal/<tag>`. On start,
  when the journal exists, it prints the last journal line as
  `[<tag>] resuming: <line>`. This is the repair reel's payoff: a
  replacement seat picks up from a durable record, not from memory;
- writes a file only when a line says `write <name>`, under
  `$SECOPS_DIR/out/`, so the artifacts on screen are real files.

The handoffs are staged, and every reel says so in a caption: "handoffs are
scripted; marvel's part is real: it starts, watches, replaces and records
every seat."

## The driver

`scripts/secops-reel.sh <reel>` types each handoff with
`marvel inject secops/<seat> '<line>' --key Enter`, in a fixed order. Before
the next hop it waits for each line to appear in `$SECOPS_LOG`, so timing
never rests on sleeps alone. Each wait has a deadline of 10 seconds. When a
wait runs out, the driver prints the seat and the line it waited for, runs
the teardown, and exits 1, so a dead seat fails the reel instead of hanging
it. The reel 3 wait across the kill gets the same deadline, which leaves
room for the reconcile tick that starts the replacement.

## Layout

The frame is tour.tape's (1300x900, 14pt), in three panes:
- top: `marvel get sessions -w 1 --columns team,role,name,state,age`;
- middle: `tail -f $SECOPS_LOG`, the single handoff log, with one
  team-prefixed line per hop in reel order. The eye follows one log, not a
  pane per team;
- bottom: the typing pane, where the driver call and the `marvel` commands
  show.

The reel 1 build measures this layout at four teams before any recording is
committed. If it does not read, the reels drop to three teams and the doc
says so.

## The reels

Reel 1, "Night shift" (`docs/media/secops1.tape`), the main
reel:
1. The monitoring triager escalates an alert on dock-gw-02 to the incident
   commander.
2. The commander opens INC-0042 and the scribe stamps it.
3. The commander hands the root cause, an outdated package, to
   vuln-management.
4. The analyst files VULN-114, owned by security-engineering.
5. The fixer writes `out/dock-gw-02.conf` and the reviewer prints PASS.
6. The clerk closes VULN-114.
7. The tuner marks the alert source quiet.
8. The commander closes INC-0042, names the owner, and stamps the timeline.

The last frame shows, in order: PASS, VULN-114 closed, source quiet,
INC-0042 closed.

Reel 2, "New threat" (`docs/media/secops2.tape`):
1. Threat-intel posts an advisory.
2. The detection writer writes `out/beacon.rule` and the tester prints PASS.
3. The driver feeds a canned event, and the monitoring triager prints the
   alert the new rule raised.
4. The commander opens INC-0043 with the advisory attached.
5. The scribe hands a one-line lesson back to threat-intel.

The last frame is the lesson landing at threat-intel.

Reel 3, "Seat down" (`docs/media/secops3.tape`):
1. After hop 3 of the reel 1 chain, the driver runs
   `marvel kill secops/incident-response-commander-g1-0`.
2. The watch table loses the row, and marvel starts the replacement. The
   role has one replica, so it comes back as `-g1-0` (see the premises
   table); the reel shows the row go and return, with a new age.
3. The replacement prints `resuming: INC-0042 opened, owner commander` from
   its journal; `marvel capture secops/incident-response-commander-g1-0 -S 0 -E 1`
   shows that line in the typing pane.
4. The driver delivers the next hop, and the chain finishes.
5. `marvel events --kind session.deleted` closes the reel on the kill record;
   the spawn is shown by the watch row, which goes and returns with a new age.

Each reel runs under 60 seconds.

## Tape conventions

- A guard refuses to start if any MARVEL_ variable is set. HOME,
  TMUX_TMPDIR and SECOPS_DIR are scratch directories from mktemp.
- Every Show follows a clear, a hidden `Sleep 500ms`, and a `Wait+Screen`
  for a lone prompt (`tape_hidden_test.go`, `tape_settle_test.go`).
- Each reel has a transcript script, `scripts/secops<n>-transcript.sh`. It
  runs the same commands in the same order and writes
  `docs/media/secops<n>.txt`. The transcript holds the commands typed in the
  bottom pane and the handoff log the driver leaves; it excludes the commands
  that fill the watch and log panes. A Go test per reel holds the tape and the
  transcript equal, as `e1_tape_test.go` does. The names carry no dash, because
  the Tapes workflow's transcript input takes lowercase letters and digits.
- Teardown runs `marvel stop --teardown` and then kills the scratch tmux
  server.

## Files

`examples/secops.toml`, `scripts/secops-*`, `scripts/secops<n>-transcript.sh`,
`docs/media/secops<n>.tape`, `docs/media/secops<n>.txt` (reel 1 is
`docs/media/secops1.tape`, `docs/media/secops1.txt` and
`scripts/secops1-transcript.sh`), `cmd/marvel/secops_*_test.go`, and a page,
`docs/secops-reels.md`, linked from docs/tour.md.

## Dissent

The panel recorded these as written. Each is the panelist's closing line from
the forced vote.

- The challenger, who argued for threat intel and detection engineering in
  the main reel and lost 4 to 1: "Closing the main reel on an incident closed
  shows the cluster reacting, while only a lesson returning to threat intel
  shows it learning, and a demo of a security operations cluster should end
  on the second." Reel 2 carries that chain.
- The terminal-demo director, who argued for at most three teams per reel and
  lost 3 to 2: "I still think V1 at three is a legibility limit the architect
  has not measured against four, so the design should lay out the panes
  before anyone widens it." The single log pane and the reel 1 measurement
  answer this.
- The security engineer, who argued for two reels and a merged-fix last
  frame: "with no commit on screen, FIX-MERGED rests on a printed line rather
  than a real merge, so the caption must say the handoffs and the merge are
  scripted." The caption names the handoffs as scripted. It names only the
  handoffs because no merge appears on screen.
- The monitoring lead, who argued for ending on the quiet alert source: "I
  still think a fix is only done when monitoring tunes the rule, and a chain
  without that step is incomplete." Reel 1 carries this as its tuning beat.
- The incident commander, who argued for ending on the closed incident: "the
  main reel ends on a stamped timeline line, not a landed change, so the fix
  itself is only shown as a PASS line."
