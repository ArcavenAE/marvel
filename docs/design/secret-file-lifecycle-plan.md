# Plan for the secret file lifecycle

Design: `secret-file-lifecycle.md`. Flat tickets with blocks edges; no umbrella.

One PR on ArcavenAE/marvel per ticket unless it says otherwise. A red test
fails on main for the reason given and passes once its own ticket and the
tickets it depends on have merged. A guard passes on main and must keep
passing. "Blocks" means the later ticket cannot be built or tested first.

Order of work: #1628 lands first as the stopgap, per ruling R3,
with its password-user fix. Then S1; then S2; then S4; then S3 and S5; then
S6 and S8; then S7. S10 is deferred by ruling R4 and not filed; S9 is in
director and stands alone.

## S1. Record each launch's secret paths under the layout home

The secrets dir is `<layout home>/run/<name>/`, 0700, with a name distinct
from `run/seat-secrets`, both from one `paths.Layout` function. `Create`
picks `TokenPath` and `PassPath` as random 128-bit hex names from
crypto/rand and stores them in the same write as the hash. Launch writes
there. `removeTokenFile` and `busPassFile` use the recorded path. No per-pid
fallback for secrets. The path guard (inside the secrets dir, or inside
`MARVEL_TOKEN_DIR` when set; pattern name; not a link; the dir itself not a
link) covers every write and delete. `marvel describe session` shows the
recorded paths, never contents. The `types.go:546-552` comment is corrected.
PR body: the release note (sandbox profile order; no downgrade past S1
without relaunching seats).

Red tests (internal/session, internal/paths, cmd/marvel):
- `TestSecretPathsAreRecordedInTheCreateWrite`
- `TestTwoIncarnationsOfOneKeyNeverShareATokenPath`
- `TestSecretsDirIsUnderTheLayoutHomeNotTMPDIR` (clears `MARVEL_TOKEN_DIR`)
- `TestNoPerPidFallbackForSecrets`
- `TestRemoveUsesTheRecordedPath`
- `TestBusPassFileAcceptsTheRecordedPathInTheSecretsDir`
- `TestARecordedPathOutsideTheSecretsDirIsNeverWritten`
- `TestASymlinkedSecretsDirIsRefused`
- `TestTheGuardUsesTheTokenDirOverrideWhenSet`
- `TestATokenDirOverrideUnderTMPDIRIsAnEvent`
- `TestDescribeSessionShowsTheRecordedSecretPaths`

Blocked by: #1628, which S1 builds on (its secrets dir and restore). Blocks:
S2, S4, S5, S6, S7.

## S2. Written hash, stat fingerprint, launched bus user, writer lock

Fields `TokenFileHash`, `TokenFileStat`, `PassFileHash`, `PassFileStat`
(dev, inode, size, mode, uid, mtime, ctime, taken by `lstat` after the
rename), and `BusUser`. Launch commits them. One per-session writer lock
covers launch and every later write. A pure `needsRepair(record, lstat)`
returns missing, written-hash mismatch, or fingerprint change. A running
record with no written hash (made by an S1-only build) is backfilled from
`lstat` on its first pass, not skipped. S2 adds that step to the
reconcile pass: backfill and skip only, no restore (the restore is S3). The
repair test compares record against record (`TokenFileHash` against
`HeartbeatTokenHash`); nothing opens or hashes the file. No mint.

Red tests (internal/session, internal/api):
- `TestLaunchCommitsTheWrittenHashAndFingerprint`
- `TestLaunchRecordsTheBusUser`
- `TestTheFingerprintIsTakenAfterTheRename`
- `TestNeedsRepairOnAMissingFile`; `TestNeedsRepairOnAReplacedFile` (new
  inode); `TestNeedsRepairOnATruncatedFile` (size);
  `TestNeedsRepairOnACopyOntoTheFile` (ctime only)
- `TestLaunchAndRepairOfOneSessionNeverInterleave`
- `TestARunningRecordWithNoWrittenHashIsBackfilledNotSkipped`
- `TestAPassSkipsALaunchInFlight`

Blocked by: S1. Blocks: S3, S4, S10.

## S3. Restore without a mint, on adopt and on every pass

When `needsRepair` says so: rewrite the password file with the password of
the recorded `BusUser`; rewrite the token file only while this daemon holds
the token in memory (the seats it launched). Never mint. The pass emits
`secret.file.missing` (onset), the restore event, and a clear once the
written hash and fingerprint are committed. A failed restore stays in
HEALTH. `marvel describe session` shows `secret repairs: N, last <time>
<cause>`; daemon.status carries repair counts per cause. This supersedes
#1628's restore logic.

Red tests (internal/session, internal/team, cmd/marvel):
- `TestTheReconcilePassRestoresAMissingTokenFileWhileTheTokenIsHeld`
- `TestTheReconcilePassRestoresAMissingPassFileForTheLaunchedUser` (the role
  user is confirmed after launch; the file still holds the launched user's
  password)
- `TestAReplacedOrTruncatedPassFileIsRewritten`
- `TestARotatedPasswordIsWrittenToThePassFile`
- `TestAdoptAfterARestartRestoresThePasswordButNotTheToken` (nothing held;
  the token condition stays in HEALTH)
- `TestRestoreNeverTouchesAnotherIncarnationsPath`
- `TestThePassEmitsMissingRestoreAndClearEvents`
- `TestDescribeSessionShowsSecretRepairs`
- `TestDaemonStatusCountsRepairsByCause`
- `TestAFailedRestoreStaysInHealth`
- Guard: `TestAWrongTokenRefusalNeverTriggersARestore`

Blocked by: S2, and S4 for the HEALTH condition it extends. Blocks: S6, S10.

## S4. Name the refusal and show it

On a no-token refusal for a by-file seat, on both the heartbeat and the
account.limits paths, `lstat` the recorded path and name the cause:
`token-file-missing`, `token-dir-missing`, `token-file-replaced` (needs S2's
fingerprint) or `token-file-present`. `token-file-present` is recorded as an
orphan sighting in `marvel orphans`. Session fields `RefusedSince`,
`RefusedCause`, `RefusedCount` count every refusal, including those whose
notice is throttled. One generic HEALTH condition rendering on every
healthcheck type, which S3, S6 and S10 reuse. Onset and clear events are not
throttled. daemon.status counts refusals per cause. The default sessions
view prints one line when any seat is refused.

Red tests (internal/daemon, cmd/marvel):
- `TestANoTokenRefusalForAMissingFileNamesTheFile`
- `TestANoTokenRefusalWithNoDirIsTokenDirMissing`
- `TestANoTokenRefusalWithAReplacedFileIsTokenFileReplaced`
- `TestTokenFilePresentIsRecordedAsAnOrphanSighting`
- `TestAnAccountLimitsRefusalIsClassifiedToo`
- `TestRefusedCountIncludesThrottledRefusals`
- `TestTheHealthCellShowsARefusalForAProcessAliveRole`
- `TestRefusalOnsetAndClearEventsAreNotThrottled`
- `TestDaemonStatusCountsRefusalsByCause`
- `TestTheDefaultSessionsViewNotesRefusedSeats`

Blocked by: S1, S2. Blocks: S3.

## S5. Exclude the secrets dir from backup (macOS)

`tmutil addexclusion` (sticky, no root) through an injectable runner, at
every creation of the dir, including a repair that recreates it. A failure
is an event, and it shows as the HEALTH condition `backup-exclusion failed`
on every seat with a file in the dir, and in daemon.status, until an
exclusion succeeds.

Red tests (internal/session, internal/daemon):
- `TestTheSecretsDirIsExcludedFromBackupOnDarwin`
- `TestARecreatedSecretsDirIsExcludedAgain`
- `TestAnExclusionFailureIsAnEventNotARefusal`
- `TestAFailedExclusionShowsInHealthUntilOneSucceeds`

Blocked by: S1, S4 (the generic HEALTH condition). Blocks: S8.

## S6. Seats launched before S1 (ruling R2, option c)

On first adopt, for a running record with no recorded path: derive the
legacy path for each known legacy class (the temp dir before #1628, and
#1628's key-derived names in the new dir). A present file must check out
(`lstat` shows a regular 0600 file owned by this user); a missing file is
recorded when the layout's own 0700 legacy dir checks out. Either way mark
`legacy-path`. A present file that fails the check is not recorded; a record
no class matches is marked `legacy-path-unknown`. The path guard accepts exactly
the layout's own legacy dirs, only for a marked record. Per R2: show
`legacy-path` in HEALTH, restore the legacy password file in place, and
recommend a re-cast, corporate's seats first. The token is not restored in
place. The password comes from the launched bus user that #1628's fix
records; a legacy seat with no recorded user gets no password restore (R3).
Batten's confirmation step: the restore is confirmed by the seat's next
admitted beat, and if none comes within a few
passes the record is marked `legacy-path-unconfirmed` and writing stops.

Red tests (internal/session):
- `TestAdoptRecordsAPresentLegacyFileOnlyWhenItChecksOut`
- `TestALegacySeatIsMarkedInHealth`
- `TestALegacySeatWithNoMatchingPathIsMarkedUnknown`
- `TestTheGuardAcceptsTheLegacyDirOnlyForAMarkedRecord`
- `TestALegacyPassFileIsRestoredInPlaceForTheLaunchedUser`
- `TestALegacySeatWithNoRecordedBusUserGetsNoPasswordRestore`
- `TestALegacyPathIsRecordedWhenTheFileIsGoneButTheLegacyDirChecksOut`
- `TestAnUnconfirmedLegacyRestoreIsMarkedAndStops`
- `TestALegacySeatShowsAReCastRecommendation`
- Guard: `TestALegacyTokenFileIsNeverWrittenInPlace`

Blocked by: #1628, S1, S3. Blocks: S7.

## S7. The start sweep

S7 creates and owns the sweep lock: a flock on a lock file in the secrets
dir, taken at daemon start and held for the daemon's life. The sweep runs
only in a dir it holds that lock on, under the bolt lock: pattern
names that no record names, and recorded legacy paths whose session is
gone; one event per file. Never `$TMPDIR/marvel-tokens-*` wholesale.

Red tests (internal/session):
- `TestTheSweepRemovesOnlyUnrecordedPatternFiles`
- `TestTheSweepEmitsAnEventPerFile`
- `TestTheSweepNeverTouchesAnotherTokenDir`
- `TestTheSweepDoesNothingInADirItCannotLock`
- `TestTheSweepRemovesARecordedLegacyPathWhoseSessionIsGone`

Blocked by: S1, S6.

## S8. Exclude `state/nats` from backup (macOS)

Red test: `TestTheNatsStateDirIsExcludedFromBackupOnDarwin`.

Blocked by: S5.

## S9. director: bus.beat does not stay off after an unreadable token at start (ArcavenAE/director)

`newBusBeat` keeps the feed on when the token is unreadable, since `send`
re-reads it on every beat. No new RPC: a beat sent with no token is a
no-token refusal, which marvel's S4 classifies.

Red test (director cmd/director-mcp):
`TestBusBeatStartsWithAnUnreadableTokenFileAndBeatsOnceItIsWritten`.

Stands alone. The design's recovery claim names it.

## S10. Token repair by re-mint, with the grace slot (deferred by ruling R4; not filed)

Ruling R4: bring S10 back to the operator once S4's `token-file-missing`
counts show losses on the new layout. It is kept here so the work is ready
if the operator adopts it; nobody files or builds it before then.

Re-mint in the order of design section 5, the store rollback on a failed
commit, the rate cap with a sticky `remint-capped` condition, the grace slot
of section 6, revoke callers (session delete, reap) clearing it.

Red tests (internal/session, internal/api, internal/daemon):
- `TestRemintCommitsTheHashBeforeWritingTheFile`
- `TestAFailedCommitRestoresTheInMemoryHash`
- `TestCrashBetweenCommitAndRenameConvergesOnTheNextPass`
- `TestCrashBetweenRenameAndFileHashConvergesOnTheNextPass`
- `TestAdoptAfterARestartRemintsAMissingTokenWithoutARelaunch`
- `TestPrevHashAdmitsHeartbeatAndBusBeatWithinTheGrace`
- `TestABeatAdmittedOnPrevHashIsCountedAsPrevToken`
- `TestARevokeClearsAnOpenGrace`; `TestAnExpiredGraceIsClearedAtStart`;
  `TestASecondRepairReplacesTheGraceSlot`
- `TestRemintIsRateCappedAndStaysInHealth`
- `TestTheRemintEventCarriesHashPrefixesNeverTheToken`
- `TestNoPlaintextTokenInTheStoreEventsOrLogAfterARemint`
- Guard: `TestPrevHashIsNotAcceptedByHandoffPutOrAuthenticateLiveSession`

Blocked by: S2, S3, S4, and a new operator ruling (R4 deferred it).

## Edges

| Ticket | Blocked by | Blocks |
|---|---|---|
| #1628 | none | S1, S6 |
| S1 | #1628 | S2, S4, S5, S6, S7 |
| S2 | S1 | S3, S4, S10 |
| S3 | S2, S4 | S6, S10 |
| S4 | S1, S2 | S3, S5 |
| S5 | S1, S4 | S8 |
| S6 | #1628, S1, S3 | S7 |
| S7 | S1, S6 | none |
| S8 | S5 | none |
| S9 | none | none |
| S10 (not filed) | S2, S3, S4, a new ruling | none |

No cycle: S4 renders a generic condition, so S3 depends on S4 and not the
other way.

## Plan check (chair, before the PR)

Every ticket names its red tests. Each test reaches only code in its own
ticket or in a ticket listed under "Blocked by":
- S3's HEALTH tests use S4's generic condition, and S4 is listed.
- S4's `token-file-replaced` uses S2's fingerprint, and S2 is listed.
- S6's restore-in-place test uses S3's restore and #1628's recorded bus
  user, and both are listed; its legacy classes include #1628's names.
- S5's HEALTH test uses S4's generic condition, and S4 is listed.
- S2's backfill and skip tests use the pass step S2 itself adds.
- S7's legacy sweep uses S6's legacy record, and S6 is listed.
- S10's crash tests use S2's `needsRepair` and S3's pass, both listed.
- `TestNoPlaintextTokenInTheStoreEventsOrLogAfterARemint` (the R1 test)
  sits in S10, the only ticket that mints after launch. S1's
  `TestSecretPathsAreRecordedInTheCreateWrite` covers the launch write.

## Rulings

Made on 2026-11-28: R1 confirmed; R2 option (c); R3 option (b); R4 option
(c). See section 13 of the design.
