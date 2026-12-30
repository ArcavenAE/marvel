# Secops driver hop tables, revision 2 (director's rulings applied)

Why: the driver, its order test and the reel transcripts must repeat the same lines, and the design gives the reels only as prose. This file turns "The reels" into one row per hop, so a ratified table can go into the driver as data and into the test as the expected output.

Rules used. The seat tag is `<team>/<role>`, and `scripts/secops-seat.sh` appends `[<tag>] <line>` to `$SECOPS_LOG`, so each expected line is the typed line behind its seat's tag. Each row carries a pointer to the design sentence it comes from, as `Lnn` line numbers of `docs/design/secops-demo-reels.md` at 887d3b59. Names come from the design: dock-gw-02, INC-0042, INC-0043, VULN-114, out/dock-gw-02.conf, out/beacon.rule, PASS and `resuming: INC-0042 opened`. A note beginning `ratified:` marks a place where the prose left a decision and director has ruled on it. Nothing is added beyond the typed text itself.

Design corrections. The T4 pull request carries one design-correction row, as T3's did, for two places where the design text and the ratified table differ: the quoted resume line at L147 (`resuming: INC-0042 opened`, which becomes `resuming: INC-0042 opened, owner commander`) and the "halfway" at L142, which becomes "after hop 3".

Disclosure. The session keys are the demo names `secops/<team>-<role>-g1-0` that `examples/secops.toml` declares, with no fleet seat id in them. The only host named is `dock-gw-02`, the design's fictional host in the reserved `.example` domain. No row names a private repository, a person or a real company.

## Reel 1, Night shift (10 hops)

The last frame shows, in order, `PASS`, `VULN-114 closed`, `source dock-gw-02 marked quiet` and `INC-0042 closed`, which are hops 7 to 10 (design L128-129).

| hop | session key | line typed (--key Enter) | line expected in $SECOPS_LOG | design pointer | note |
|---|---|---|---|---|---|
| 1 | secops/monitoring-triager-g1-0 | `escalate alert dock-gw-02 to incident-response/commander` | `[monitoring/triager] escalate alert dock-gw-02 to incident-response/commander` | docs/design/secops-demo-reels.md L117-118, L61 |  |
| 2 | secops/incident-response-commander-g1-0 | `INC-0042 opened, owner commander` | `[incident-response/commander] INC-0042 opened, owner commander` | docs/design/secops-demo-reels.md L119, L62 | ratified: the line names the owner at the open, as the design's team table says, and it is the journal line the reel 3 replacement resumes from. |
| 3 | secops/incident-response-scribe-g1-0 | `stamp INC-0042 opened` | `[incident-response/scribe] stamp INC-0042 opened` | docs/design/secops-demo-reels.md L119 |  |
| 4 | secops/incident-response-commander-g1-0 | `root cause outdated package handed to vuln-management` | `[incident-response/commander] root cause outdated package handed to vuln-management` | docs/design/secops-demo-reels.md L120-121 |  |
| 5 | secops/vuln-management-analyst-g1-0 | `VULN-114 filed owner security-engineering due 2026-12-31` | `[vuln-management/analyst] VULN-114 filed owner security-engineering due 2026-12-31` | docs/design/secops-demo-reels.md L122, L63 | ratified: the due date is fictional, and is the only date in the reels. |
| 6 | secops/security-engineering-fixer-g1-0 | `write dock-gw-02.conf` | `[security-engineering/fixer] write dock-gw-02.conf` | docs/design/secops-demo-reels.md L123 | The seat writes out/dock-gw-02.conf. |
| 7 | secops/security-engineering-reviewer-g1-0 | `PASS dock-gw-02.conf` | `[security-engineering/reviewer] PASS dock-gw-02.conf` | docs/design/secops-demo-reels.md L123 |  |
| 8 | secops/vuln-management-clerk-g1-0 | `VULN-114 closed` | `[vuln-management/clerk] VULN-114 closed` | docs/design/secops-demo-reels.md L124 |  |
| 9 | secops/monitoring-tuner-g1-0 | `source dock-gw-02 marked quiet` | `[monitoring/tuner] source dock-gw-02 marked quiet` | docs/design/secops-demo-reels.md L125 |  |
| 10 | secops/incident-response-commander-g1-0 | `INC-0042 closed, timeline stamped` | `[incident-response/commander] INC-0042 closed, timeline stamped` | docs/design/secops-demo-reels.md L126 | The owner is not restated: it was named at hop 2. |

## Reel 2, New threat (7 hops)

The last frame is the lesson landing at threat-intel, hop 7 (design L139).

| hop | session key | line typed (--key Enter) | line expected in $SECOPS_LOG | design pointer | note |
|---|---|---|---|---|---|
| 1 | secops/threat-intel-analyst-g1-0 | `advisory beacon indicator seen against dock-gw-02` | `[threat-intel/analyst] advisory beacon indicator seen against dock-gw-02` | docs/design/secops-demo-reels.md L132, L65 | ratified: the indicator is named only as `beacon`, fictional. |
| 2 | secops/detection-engineering-writer-g1-0 | `write beacon.rule` | `[detection-engineering/writer] write beacon.rule` | docs/design/secops-demo-reels.md L133 | The seat writes out/beacon.rule. |
| 3 | secops/detection-engineering-tester-g1-0 | `PASS beacon.rule canned event` | `[detection-engineering/tester] PASS beacon.rule canned event` | docs/design/secops-demo-reels.md L133 |  |
| 4 | secops/monitoring-triager-g1-0 | `alert beacon.rule matched canned event on dock-gw-02` | `[monitoring/triager] alert beacon.rule matched canned event on dock-gw-02` | docs/design/secops-demo-reels.md L134-135 | ratified: the driver's canned event is this one typed line, and the triager prints the alert it raised. A seat only prints what it is typed, so feeding and printing are one hop. |
| 5 | secops/incident-response-commander-g1-0 | `INC-0043 opened advisory attached` | `[incident-response/commander] INC-0043 opened advisory attached` | docs/design/secops-demo-reels.md L136 |  |
| 6 | secops/incident-response-scribe-g1-0 | `lesson for threat-intel: add the beacon indicator to the watchlist` | `[incident-response/scribe] lesson for threat-intel: add the beacon indicator to the watchlist` | docs/design/secops-demo-reels.md L137 | ratified: the lesson text is fictional. |
| 7 | secops/threat-intel-analyst-g1-0 | `lesson landed: add the beacon indicator to the watchlist` | `[threat-intel/analyst] lesson landed: add the beacon indicator to the watchlist` | docs/design/secops-demo-reels.md L137, L139 | ratified: the scribe's hand-back reaches threat-intel as this typed line, and the last frame is this line. |

## Reel 3, Seat down

Reel 3 is reel 1's hops 1 to 3, then a kill and a wait, then reel 1's hops 4 to 10. It adds no log line of its own (design L142-148).

ratified: the kill comes after hop 3, where the design says "halfway" (L142). The design row in the T4 pull request will say "after hop 3". The driver runs the kill as a data step, `marvel kill secops/incident-response-commander-g1-0` (design L142-143), because the design gives the wait across the kill to the driver (L96-97) and the tape would otherwise have to call it between two driver runs. The commander's journal then ends in `INC-0042 opened, owner commander` (hop 2), which is what the replacement resumes from.

The wait after the kill is the design's open point, now answered by ruling: the driver waits on the replacement's pane, not on `$SECOPS_LOG`, because the resume line is printed to the pane and never appended to the log. The wait is read-only: it polls `marvel capture secops/incident-response-commander-g1-0` for the exact line `[incident-response/commander] resuming: INC-0042 opened, owner commander`, with the same 10 s deadline (design L96-97, L147-148). The name comes back as `-g1-0` (design L42). A miss names the seat and that line, runs `secops_teardown`, and exits 1.

| step | action | wait for |
|---|---|---|
| 1 to 3 | reel 1 hops 1 to 3 | each hop's expected line in `$SECOPS_LOG` |
| 4 | `marvel kill secops/incident-response-commander-g1-0` | `[incident-response/commander] resuming: INC-0042 opened, owner commander` in `marvel capture` of the same key, read-only, 10 s |
| 5 to 11 | reel 1 hops 4 to 10 | each hop's expected line in `$SECOPS_LOG` |

The expected `$SECOPS_LOG` for reel 3 is byte-identical to reel 1's.
