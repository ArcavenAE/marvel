# Plan: security operations demo reels

The design, [secops-demo-reels.md](secops-demo-reels.md), needs eight
builds. T1 lands first as the red: its tests fail until T2 brings the
manifest. Ordering the rest by their red tests lets each later build land
green without waiting on the recordings. The tickets are flat, with dependency edges and
no umbrella.

| Ticket | Builds | Red tests it turns green | Depends on |
|---|---|---|---|
| T1 | The first red: `cmd/marvel/secops_manifest_test.go`. It parses `examples/secops.toml` with `api.ParseManifestBytes`. For each `docs/media/secops<n>.tape` that exists, it takes the marvel commands the tape types (with the extraction `e1TapeCommands` uses), checks that each is a marvel subcommand, and checks that each session key it names is a seat the manifest declares. | `TestSecopsManifestParses`, `TestSecopsTapeCommandsResolve`, `TestSecopsTapeCommandsResolveRejectsFixtures`. Two fixture tapes under `cmd/marvel/testdata/secops/` must each make the resolver fail for the stated reason, so the check is exercised before any real tape exists: `bad-command.tape` with "unknown subcommand", and `bad-seat.tape` with "seat not declared". The test asserts the reason, so the bad-seat case stays red until T2 brings the manifest; a missing manifest is not that reason. Run with the T1 command below the table. | none |
| T2 | `examples/secops.toml`: six teams, eleven seats, the generic image and a relative command path. Also `scripts/secops-seat.sh`. | `TestSecopsManifestParses` green. `TestSecopsTapeCommandsResolveRejectsFixtures` green (bad-seat.tape is now refused as "seat not declared"). `TestSecopsTapeCommandsResolve` passes from T1 on, by its early return while no `docs/media/secops<n>.tape` exists, and starts to check once the first tape lands. `TestExampleManifestRelativePathsReachTheirTargets` stays green with the new file. `TestSecopsSeatPrintsOnce`: an injected line appears once, with its prefix. `TestSecopsSeatResumes`: a seat started over a journal prints `resuming: <last line>`. `TestSecopsSeatStartsFreshWithoutJournal`: a seat with no journal prints no resume line. `TestSecopsSeatJournalsWhatItReads`: a second seat resumes from the line the first read. `TestSecopsSeatTurnsEchoOffBeforeReading` and `TestSecopsSeatEchoCheckCatchesBrokenScripts`: `stty -echo` runs before the read loop, and echo is restored by an EXIT trap and by HUP, INT and TERM traps. `TestSecopsSeatRestoresEchoWhenTerminated`: a seat ended by TERM turns echo back on. `TestSecopsSeatFailsLoudlyWhenItCannotJournal`: a seat that cannot keep its journal exits nonzero and prints nothing. | T1 |
| T3 | A teardown helper in `scripts/secops-reel.sh`. It stops marvel and kills the scratch tmux server. | `TestSecopsTeardownLeavesNoSeat`: with the daemon killed, after `secops_teardown` none of the recorded seat panes or the scratch tmux server runs. `TestSecopsTeardownRefusesATmuxDirOutsideItsScratch`: a TMUX_TMPDIR outside the scratch dir, or a symlink in it that points out, is refused with status 2 and the server it names survives. `TestSecopsTeardownEndsOnlyPidsItRecorded`: a process that only looks like a seat survives. `TestSecopsEndRecordedChecksTheStartTime`: the sweep ends a recorded pid only while its start time (and, for a server, its socket) still matches, and reads the start time again before it sends KILL. `TestSecopsSweepFailsClosedWithoutProc`: where /proc gives no start time, the sweep ends nothing and the teardown names the pids it left running. | T2 |
| T4 | The driver, `scripts/secops-reel.sh <reel>`. Each reel's hops are data, and the driver waits on `$SECOPS_LOG` per hop. | `TestSecopsDriverOrder`: on a scratch daemon, for reels 1 to 3, the log lines come out in the design's order, byte for byte. `TestSecopsDriverDeadline`: on a scratch daemon whose commander is silent, the driver exits 1 within the 10 s wait deadline plus the teardown, and its message names the seat and the line it waited for. `TestSecopsDriverDeadlineOnASilentSeat`: the same deadline against a stand-in marvel, with the teardown checked on recorded pids. `TestSecopsDriverRefusesAHomeOutsideScratch` and `TestSecopsDriverRefusesASocketOutsideScratch`: the driver refuses, with no marvel call, unless MARVEL_HOME and MARVEL_SOCKET resolve inside TAPE_SCRATCH. The driver also refuses, with no marvel call, a `config.yaml` it cannot show harmless and a default socket that leaves the scratch dir: `TestSecopsDriverRefusesAConfigThatNamesAnotherCluster`, `TestSecopsDriverRefusesAConfigItCannotShowIsHarmless`, `TestSecopsDriverRefusesWhatTheTextCheckCannotDecode`, `TestSecopsDriverRefusesADefaultSocketThatLeavesScratch` and `TestSecopsDriverRefusesADefaultSocketThatIsALinkOutOfScratch`, `TestSecopsDriverRefusesABareSocketNameWhateverTheKeySpelling` and `TestSecopsDriverRefusesACommentOrAliasBetweenASocketKeyAndItsValue`. Round 4 adds `TestSecopsDriverRefusesAYAMLTagInTheConfig`, `TestSecopsDriverRefusesARelativeMarvelHome`, `TestSecopsDriverRefusesASocketPathOverTheUnixLimit`, `TestSecopsDriverRefusesAHomeWhoseCleanedPathLeavesScratch` and `TestSecopsDriverMeasuresTheSocketPathAsWritten`: a tag, a relative or dotted home, and a socket path over 104 bytes as written are refused. Round 5 adds `TestSecopsDriverRefusesATagAnchorOrAliasInAFlowCollection`: a config whose text holds an exclamation mark, an ampersand or an asterisk anywhere, in a flow collection or a quoted value, is refused. `TestSecopsDriverRefusesALinkChainItCannotFollow`: a path that is still a link after 20 links is refused. `TestSecopsDriverFallbackTeardownEndsTheDaemonOnlyWhileItIsTheRecordedProcess`: the fallback teardown ends the daemon only while its start time is the one recorded at the start. `TestSecopsDriverBoundsEachMarvelCall` and `TestSecopsDriverBoundsTheFallbackTeardownStop`: a marvel call that never returns, the teardown's stop included, is ended by the driver's own bound. The hops are the ratified table `docs/design/secops-demo-reels-hops.md`. | T2, T3 |
| T5 | Reel 1: tape, transcript script and transcript. Also the layout measurement at four teams; if four does not read, drop to three and record it in the design. | `TestSecopsTapeCommandsResolve` for reel 1. `TestSecops1TranscriptMatchesTape`. The hidden and settle tests cover the new tape. A recorded frame with every log line unclipped. | T4 |
| T6 | Reel 2: tape, transcript script and transcript. | `TestSecopsTapeCommandsResolve` for reel 2. `TestSecops2TranscriptMatchesTape`. The hidden and settle tests. | T4, T5 (layout) |
| T7 | Reel 3: tape, transcript script and transcript. | `TestSecopsTapeCommandsResolve` for reel 3. `TestSecops3TranscriptMatchesTape`. `TestSecopsSeatDownResumes`: it first asserts the replacement's name as the premise check found it (`-g1-0` for the one-replica role) and fails with the name it saw if that changed, then checks that the replacement prints the journal line. The hidden and settle tests. | T4, T5 (layout) |
| T8 | `docs/secops-reels.md`, the caption text, and a link from docs/tour.md. Also the rendered media, through the Tapes workflow (`.github/workflows/tapes.yml`). | `TestSecopsAllReelsPresent`: three tapes and three transcripts. The repo's docs link check. | T5, T6, T7 |

The T1 command, outside the table so the pipe stays a bare `|` (a `\|` in
single quotes is a literal pipe to Go's regexp and selects no test):

```sh
go test ./cmd/marvel -run 'TestSecops(ManifestParses|TapeCommandsResolve)'
```

The selector also matches `TestSecopsTapeCommandsResolveRejectsFixtures`.

## Plan check

Every ticket names its red tests. Each test is reachable from its ticket
and the tickets it depends on:
- T1's tests stay red until T2 brings the manifest. `TestSecopsTapeCommandsResolve`
  reads only the tapes that exist, so between T2 and T5 it checks no real
  tape. `TestSecopsTapeCommandsResolveRejectsFixtures` covers that gap. From
  T1 on, the resolver must reject bad-command.tape as an unknown subcommand.
  From T2 on, it must also reject bad-seat.tape as a seat not declared, so
  the check is shown to work before the first reel lands. Each reel's tape is
  then checked as it arrives (T5 to T7), and T8 checks that all three exist.
- T2's seat tests need only the seat script and a scratch daemon, and T2
  brings both.
- T3's teardown test needs a running seat, which T2 brings.
- T4's order test needs seats (T2) and a clean teardown (T3).
- T5 to T7 need the driver (T4). T6 and T7 depend on T5 for the measured
  layout, so a layout change lands once.
- T8 needs all three tapes for the rendered media and the page.

One defect was found and fixed in this check. As first written, T1 failed
whenever a tape was missing. That would have kept it red through T5 and T6,
and blocked T6 on T7.
