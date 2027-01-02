// Package events provides a bounded in-memory ring of structured
// state-transition events — marvel's equivalent of `kubectl get events`.
// Complements internal/logbuf (raw daemon stderr stream) with
// queryable, filterable history keyed to sessions, teams, and
// workspaces.
//
// The ring is the primary data structure. An Emitter interface lets
// producers (session.Manager, team.Controller) emit without coupling
// to the ring type; tests can inject a DiscardEmitter.
package events

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Kind identifies a class of event. These are stable string tags —
// clients can filter on them, dashboards can group on them.
type Kind string

// Canonical event kinds. New producers should add entries here rather
// than inventing string literals at call sites.
const (
	// KindPlacementLegacyStamped announces a team the v1 to v2 store
	// migration stamped with the daemon's directory so it keeps its place
	// (docs/design/seat-bootstrap.md section 3).
	KindPlacementLegacyStamped Kind = "placement.legacy-stamped"
	// KindSessionInjected records keystrokes sent into a session's pane, with
	// who sent them: the transport the daemon saw and what the caller declared.
	// It never carries the text typed.
	KindSessionInjected Kind = "session.injected"
	// KindSessionPlacementRefused records a spawn marvel refused because the
	// directory the session resolves to is missing or is not a directory, or
	// because no base for the seat's private harness home passed the spawn-time
	// check. tmux would start the pane in $HOME without an error, so marvel
	// refuses first. Emitted once per change, not once per reconcile tick.
	KindSessionPlacementRefused Kind = "session.placement-refused"
	// KindSessionContainerRefused records a spawn marvel refused because the
	// seat's placement resolved to container and it cannot run in one: the
	// role names no container_image, or no container runtime (docker or
	// podman) is on PATH. Nothing starts on the host instead.
	// Emitted once per change, not once per reconcile tick.
	KindSessionContainerRefused Kind = "session.container-refused"
	// KindSessionSandboxRefused records a spawn marvel refused because the role
	// names a sandbox-exec profile and the launch cannot run under it: the host
	// is not darwin or has no /usr/bin/sandbox-exec, the profile is not a
	// readable regular file, the placement is also container, the harness or
	// marvel binary cannot be resolved, the command text is not one simple
	// command, or the adapter failed to prepare it. Nothing starts without the
	// profile instead. Emitted once per change, not once per reconcile tick.
	KindSessionSandboxRefused Kind = "session.sandbox-refused"
	// KindSessionInjectRefused records an inject the daemon would not type:
	// the composer reader found the pane in a state where a keystroke is
	// dangerous, or a clear was asked for where none is safe. Nothing was sent.
	KindSessionInjectRefused Kind = "session.inject-refused"
	// KindSessionInjectUnconfirmed records a verified inject whose effect was
	// not seen: the keys were sent, the composer did not read as expected.
	KindSessionInjectUnconfirmed Kind = "session.inject-unconfirmed"
	KindSessionCreated           Kind = "session.created"
	KindSessionDeleted           Kind = "session.deleted"
	// KindSessionExpired is a finished row deleted by age, its role being out
	// of service, or deleted because its removed role was declared again.
	KindSessionExpired Kind = "session.expired"
	KindSessionCrashed Kind = "session.crashed"
	// KindSessionLimited and KindSessionUnlimited record the transitions of the
	// restart-neutral "limited" condition: a session's account reached a rate
	// limit, and it ended. Once per transition. Limited is a warning so the
	// ring-to-NATS tap, which carries warning and above, reaches agent teams.
	KindSessionLimited   Kind = "session.limited"
	KindSessionUnlimited Kind = "session.unlimited"
	// KindFilePut and KindFileGet record one marvel cp call, allowed or refused
	// (docs/design/marvel-cp.md, U1). They carry the sha256 and length of the
	// path and never the path, since events reach every watcher and can leave
	// the host.
	KindFilePut Kind = "file.put"
	KindFileGet Kind = "file.get"
	// KindLimitMenuResumedBeforeReset records that a seat the limit menu held
	// left it before the reset time the menu named, so a resume that may have
	// cost money or moved the seat to another account is visible. It changes
	// nothing. KindLimitMenuResetUnknown records a clear where the menu's reset
	// time could not be read, so "before the reset" cannot be judged.
	KindLimitMenuResumedBeforeReset Kind = "limit-menu.resumed-before-reset"
	KindLimitMenuResetUnknown       Kind = "limit-menu.reset-unknown"
	// The limit action's events (design 9.4, UL-7). Unsampled: a menu matched
	// but no post-selection sample exists for its version, so no key was sent.
	// Unselectable: the samples show the digit does not select option 2.
	// Refused: a menu block was found but the matcher declined it. Answered,
	// Unconfirmed and Unexpected follow the one key the action sent.
	KindLimitMenuUnsampled    Kind = "limit-menu.unsampled"
	KindLimitMenuUnselectable Kind = "limit-menu.unselectable"
	KindLimitMenuRefused      Kind = "limit-menu.refused"
	KindLimitMenuAnswered     Kind = "limit-menu.answered"
	KindLimitMenuUnconfirmed  Kind = "limit-menu.unconfirmed"
	KindLimitMenuUnexpected   Kind = "limit-menu.unexpected"
	// KindSeatResumeProposed is option A: at the clear of a limit, a human or
	// an awake seat is told this seat can be resumed. Nothing is injected.
	KindSeatResumeProposed Kind = "seat.resume-proposed"
	KindSessionRestarted   Kind = "session.restarted"
	KindSessionFailed      Kind = "session.failed"
	KindSessionSucceeded   Kind = "session.succeeded" // headless pane exited 0; the job finished (ADR-010)
	// KindSessionKillFailed records a delete whose pane kill did not take.
	// The row is kept, marked failed with the kill error, so its name is not
	// handed to a replacement while the old process may still run; a later
	// reap that finds the pane gone finishes the delete (marvel#364).
	KindSessionKillFailed Kind = "session.kill-failed"
	// KindSessionHarnessState records the harness-state watchdog classifying a
	// quiet pane as logged-out (docs/design/harness-state-watchdog-p1.md). It
	// carries the state, confidence, pattern id and version and the pattern's
	// fixed rows with each variable span masked, never captured text. It informs
	// an operator; no consumer may act on it before Phase 3.
	KindSessionHarnessState Kind = "session.harness-state"
	// KindSessionHarnessStateCleared records that state ending.
	KindSessionHarnessStateCleared Kind = "session.harness-state-cleared"
	// KindSessionBlocked records a seat becoming blocked, and
	// KindSessionUnblocked its last cause ending (docs/design/blocked-state.md).
	KindSessionBlocked   Kind = "session.blocked"
	KindSessionUnblocked Kind = "session.unblocked"
	// KindAccountLoggedOut rolls up three or more seats of one account reading
	// logged-out within one watchdog window, so a fleet-wide expiry reads as
	// one fact.
	KindAccountLoggedOut Kind = "account.logged-out"
	// KindViewRefreshed records a seat's read-only view moving to a new commit
	// (marvel#609).
	KindViewRefreshed Kind = "view.refreshed"
	// KindViewRefreshFailed records a refresh that failed: the current tree
	// stays, and the next tick tries again.
	KindViewRefreshFailed Kind = "view.refresh-failed"
	// KindHostVitalsCrossed records a host reading passing its line, once, when
	// it is first passed. It is a report and blocks nothing
	// (docs/design/host-vitals.md sections 3 to 5).
	KindHostVitalsCrossed Kind = "host.vitals.crossed"
	// KindHostVitalsCleared records the same reading no longer passing its line.
	KindHostVitalsCleared Kind = "host.vitals.cleared"
	// KindAccountLoginExpiring records a login's expiry coming within 72 hours,
	// once per login, ahead of the lapse. KindAccountLoginLapsed records the
	// harness reporting it logged out or its expiry past. KindAccountLoginRenewed
	// records the expiry moving later, or a lapsed login reading ok again. They
	// carry the account key and times, never an email or organization
	// (docs/design/native-checks.md section 2.4). Reports; they block nothing.
	KindAccountLoginExpiring Kind = "account.login-expiring"
	KindAccountLoginLapsed   Kind = "account.login-lapsed"
	KindAccountLoginRenewed  Kind = "account.login-renewed"
	// KindAccountWindowNearLimit records an account's rate-limit window reaching
	// the cluster's warning level, once per window. It is a report and blocks
	// nothing (diagnostic-not-gate).
	KindAccountWindowNearLimit Kind = "account.window-near-limit"
	// The account window events of the I-690 plan (AL3), one per crossing per
	// window: approaching a threshold, full, reset (Reason is its source,
	// reset-time or reading), and a reading older than six hours.
	KindAccountWindowApproaching Kind = "account.window-approaching"
	KindAccountWindowFull        Kind = "account.window-full"
	KindAccountWindowReset       Kind = "account.window-reset"
	KindAccountReadingStale      Kind = "account.reading-stale"
	// KindViewUnavailable records a view that could not be built when its seat
	// was spawned, so the seat started without MARVEL_VIEW_<NAME>. Once per
	// change of cause.
	KindViewUnavailable Kind = "view.unavailable"
	// KindViewRetentionHeld records a seat's view refresh paused because too
	// many superseded trees are still readable, the seat not having been told
	// yet. Once per change (marvel#609).
	KindViewRetentionHeld Kind = "view.retention-held"
	// KindCodexTrust records the folder trust a codex seat was seeded with, once
	// per spawn: outcome trusted or untrusted, and for untrusted the reason.
	// Granting trust is what an operator audits (marvel#684), and an untrusted
	// seed is why a seat stops at codex's folder prompt.
	KindCodexTrust Kind = "codex.trust"
	// KindWatchdogControl records one watchdog pattern's positive control at
	// start: the pattern run against its own sample. Info on a pass, warning
	// on a fail; never sample text (marvel#626).
	KindWatchdogControl Kind = "watchdog.control"
	// KindWatchdogUncovered records a harness version the watchdog has no
	// passing pattern for, on a transition only (marvel#626).
	KindWatchdogUncovered Kind = "watchdog.uncovered"
	// KindDaemonEnvScrubbed records the parent Claude Code session variables
	// the daemon removed from its own environment at start, names only, so
	// nothing it execs inherits them (marvel#381).
	KindDaemonEnvScrubbed Kind = "daemon.env-scrubbed"
	// KindDaemonReexec records a reexec into a binary the client named
	// (exec_path): the old and new path and version and who asked. The ring
	// does not survive the exec, so the same line is logged (marvel#592).
	KindDaemonReexec Kind = "daemon.reexec"
	// KindDaemonOverrun records one timed site (a reconcile pass, an RPC
	// method, a tmux subcommand) running past its provisional budget. Reason
	// names the site; the message carries the duration, the budget and how many
	// overruns of the site the throttle held back since the last event. Warning
	// severity, at most one per site per 10 minutes (I-451, aae-orc-qizfo).
	KindDaemonOverrun     Kind = "daemon.overrun"
	KindHealthCheckFailed Kind = "health.failed"
	KindCrashLoopBackoff  Kind = "health.crashloop-backoff"
	KindShiftStarted      Kind = "team.shift-started"
	KindShiftCompleted    Kind = "team.shift-completed"
	KindShiftTimedOut     Kind = "team.shift-timed-out"
	// KindShiftAutoTriggered records that a role's automatic shift policy
	// fired and marvel acted on it, which the operator did not request: a live
	// session crossed its context-pressure remainder, or a seat past its max
	// age wrote the handoff it was asked for. It starts the replacement of that
	// one seat; its Message opens with cause=<trigger> and carries the deciding
	// session, so the "why" of an unattended replacement is legible without
	// reconstructing it. See api.ShiftPolicy.
	KindShiftAutoTriggered Kind = "team.shift-autotriggered"
	// KindShiftHandoffRequested records that a seat was asked for a handoff
	// (design D5 step 1), past its max age or near the end of its context
	// window. Message carries the cause, why (the age and stage, or the
	// occupancy and headroom) and whether the notice reached the pane.
	KindShiftHandoffRequested Kind = "team.shift-handoff-requested"
	// KindShiftHandoffMissing is the escalation: a handoff request's window
	// expired with no marker, or the role declares no handoff path, so marvel
	// leaves the seat running and the team's supervisor decides whether to
	// call the shift. marvel never shifts unwatched (design D5 step 3).
	KindShiftHandoffMissing Kind = "team.shift-handoff-missing"
	// KindTeamHibernated records that a hibernate has ended every seat it
	// covers, or that none was running (docs/design/fleet-hibernate.md
	// section 4). Message names the roles and any seat that was ended without
	// a handoff.
	KindTeamHibernated Kind = "team.hibernated"
	// KindTeamWaking records that a wake began: the posture is converge and the
	// team's supervisor roles may spawn (section 6, step 1). Message carries
	// the checks that were skipped, if any.
	KindTeamWaking Kind = "team.waking"
	// KindFailoverHeld and KindFailoverReleased record a person's hold or
	// release of a failover policy or of an account as a failover target
	// (docs/design/account-failover-policy.md section 2.1).
	KindFailoverHeld     Kind = "failover.held"
	KindFailoverReleased Kind = "failover.released"
	// KindFailoverProposed and KindFailbackProposed say a policy's decision
	// became a proposal, and again once per cooldown while it stays one.
	// KindFailoverProposalEnded says it left that state. Nothing moves on any
	// of them (design section 2.2).
	KindFailoverProposed      Kind = "failover.proposed"
	KindFailbackProposed      Kind = "failback.proposed"
	KindFailoverProposalEnded Kind = "failover.proposal-ended"
	// KindFailoverNoTargetStuck says, once per stretch, that a policy has held
	// as no-target for half an hour with a metered target it cannot read.
	KindFailoverNoTargetStuck Kind = "failover.no-target-stuck"

	KindFailoverStarted   Kind = "failover.started"
	KindFailoverRoleMoved Kind = "failover.role-moved"
	KindFailoverCompleted Kind = "failover.completed"
	KindFailoverStopped   Kind = "failover.stopped"
	KindFailoverFault     Kind = "failover.fault"
	// KindTeamWoken records that a woken team's last seat started and the
	// hibernate mark cleared (section 6, step 4). Message names the seats
	// started fresh, and the supervisors not up by their health timeout.
	KindTeamWoken Kind = "team.woken"
	// KindTeamResumedOnBoot records that daemon start set a cold team to
	// converge because it was running before the host or the daemon went away
	// (docs/design/resume-on-boot.md section 2.3). Message names the roles
	// withheld, if any.
	KindTeamResumedOnBoot Kind = "team.resumed-on-boot"
	// KindShiftHandoffUndelivered records, once per transition from delivered
	// to undelivered, that the escalation could not be published to the team's
	// supervisor. Message carries the error (handoff-missing-delivery.md, H5).
	KindShiftHandoffUndelivered Kind = "team.shift-handoff-undelivered"
	// KindShiftHoldReleased records that a handoff request stopped holding its
	// role's slot without a shift: the seat asked is gone or was replaced, or
	// the role's policy no longer declares the condition. Reason names which
	// (docs/design/per-seat-replace.md D9).
	KindShiftHoldReleased Kind = "team.shift-hold-released"
	// KindShiftSeatDrained records that one seat's replacement finished: the
	// successor was ready and the predecessor is gone, or the predecessor was
	// gone first (Reason seat-gone). Session is the predecessor, Peer the
	// successor, and Generation the predecessor's own (per-seat-replace.md D9).
	KindShiftSeatDrained Kind = "team.shift-seat-drained"
	// KindShiftReplaceAborted records that a replacement stood past the shift
	// timeout: the successor was deleted, the predecessor kept and the entry
	// cleared (per-seat-replace.md D6).
	KindShiftReplaceAborted Kind = "team.shift-replace-aborted"
	// KindShiftReplaceStuck records that a replacement whose successor is ready
	// stood past the shift timeout with its predecessor still not deleted. It
	// escalates to the team's supervisor and deletes nothing: the delete is
	// retried each tick (per-seat-replace.md D2, D6).
	KindShiftReplaceStuck Kind = "team.shift-replace-stuck"
	// KindShiftReplaceSecondSlot records that a context-pressure replacement
	// started beside another of the same role, the second slot of D7's cap of
	// two.
	KindShiftReplaceSecondSlot Kind = "team.shift-replace-second-slot"
	// KindShiftRequestStuck records, once per request, that a max-age handoff
	// request passed its max_defer with no escalation delivered to the team's
	// supervisor, so the seat may never have been asked and nobody was told
	// (docs/design/host-health-guard.md section 4.4). It reports only: marvel
	// neither retries nor shifts on it. Message carries the request's age and
	// delivery count.
	KindShiftRequestStuck Kind = "team.shift-request-stuck"
	// KindHandoffPut records that the daemon wrote a seat's handoff on its
	// handoff.put call (docs/design/read-only-seat-handoff.md). The receipt is
	// the daemon's own, so a seat's account of having written never counts.
	KindHandoffPut Kind = "handoff.put"
	// KindHandoffPutRefused records a handoff.put the daemon refused, with the
	// reason in Message. No file was written.
	KindHandoffPutRefused Kind = "handoff.put-refused"
	// KindShiftRoleReady records the instant the control plane decided a
	// role's successor generation may take over: allReady returned true and
	// the shift advanced from launching to draining. It is the boundary
	// between the two stages of a shift, and the only stage boundary that
	// will move when real harnesses replace simulators, so it is the stamp
	// an automatic shift trigger has to reason about.
	//
	// The subject is the ROLE's successor generation, not one session,
	// because allReady is a group gate over every replica. Session is
	// therefore left empty even for a single-replica role: a field that is
	// populated only at replicas=1 would let a consumer join by session key
	// and silently lose the multi-replica rows. The successor keys and the
	// gate that admitted them ride in Message; Generation carries the
	// successor generation as data.
	//
	// Fires at most once per role per shift: the phase flip that emits it is
	// also the flip that stops allReady being consulted for that role. See
	// orc finding-018, which had to poll the session table at 50 Hz to
	// timestamp this instant because the ring did not carry it.
	KindShiftRoleReady Kind = "team.shift-role-ready"
	// KindShiftDrainedEmpty records that a shift advanced past a role whose
	// old generation was already empty when draining began — it drained
	// nothing. An empty old generation is ambiguous: it is both the state
	// after every predecessor has drained and the state when there was
	// never anything to drain (a mis-tagged or early-deleted generation, or
	// an intentional 0→N scale-up). The shift advances either way — this is
	// surface, not judge — but the event lets an operator or a test tell the
	// two apart, which len(oldGen)==0 alone could not. See aae-orc-094e.
	KindShiftDrainedEmpty Kind = "team.shift-drained-empty"
	// KindRoleHeld records that a role is held for stored keys this release
	// does not know, once per hold.
	KindRoleHeld Kind = "role.held"
	// KindTeamPruned records a team marvel work --prune deleted, with the
	// manifest source whose prune it was (docs/design/work-prune.md
	// section 5).
	KindTeamPruned Kind = "team.pruned"
	// KindSessionRetired records how a seat removed with a handoff ask left:
	// handoff-written, handoff-missing or not-asked, with the reason
	// (docs/design/work-prune.md section 6.3).
	KindSessionRetired Kind = "session.retired"
	KindRoleSaturated  Kind = "role.saturated"
	// KindRoleReplicasInvalid records a stored role whose replica count is
	// below the scale minimum, reported once at daemon start. Only a daemon
	// from before marvel#365 could have stored one; the row is left as it is
	// and planned as steady.
	KindRoleReplicasInvalid Kind = "role.replicas-invalid"
	KindRoleRemoved         Kind = "role.removed"
	// KindPolicyProjected records that marvel wrote (or rewrote) a
	// session's projected Claude Code settings file — the observable
	// signal of a policy landing at spawn and of live re-projection after
	// a manifest change. See finding-024.
	KindPolicyProjected Kind = "policy.projected"
	// KindSessionFirstPrompt records which first message a spawn was launched
	// with: its source and byte length, never the text. It records what marvel
	// passed on the command line or in the wrapper's environment, not what the
	// harness took (docs/design/interactive-first-prompt.md D7).
	KindSessionFirstPrompt Kind = "session.first-prompt"
	// KindPolicyProjectionFailed records that a policy's settings file could
	// not be read as a JSON object when marvel projected it for a session. The
	// session's projected file is left as it was, never replaced by an empty
	// policy. Error severity; emitted once per change of failure.
	KindPolicyProjectionFailed Kind = "policy.projection-failed"
	// KindSessionHomeLinkFailed records that marvel could not link a login entry
	// into a seat's private home. The seat is held and tried again. Reported as
	// a standing refusal, so at its low cadence and not once per try; the
	// message names the entry and the error. Warning severity.
	KindSessionHomeLinkFailed Kind = "session.home-link-failed"
	// KindStoreRowSkipped records a stored workspace, team or endpoint row that
	// daemon start left out because its name is outside the name class. One
	// event per row; the message names the bucket and the key. Warning severity.
	KindStoreRowSkipped Kind = "store.row-skipped"
	// KindContextLimitUnresolved records that marvel measured a session's
	// context tokens but could not resolve the model's context window, so
	// CTX% stays blank rather than showing a percentage against a guessed
	// denominator. Fires once per session. This is the operator's answer
	// to "why is that column empty", and the fix is usually one
	// runtime.context_window line in the manifest.
	KindContextLimitUnresolved Kind = "context.limit-unresolved"
	// KindScheduleDSTAcknowledged records that apply accepted a schedule in
	// a zone that observes daylight saving because it carries dst_ack, so
	// its firings will move against UTC twice a year (scheduled-runs 2a).
	KindScheduleDSTAcknowledged Kind = "schedule.dst-acknowledged"
	// KindScheduleStale is the freshness alarm (scheduled-runs section 7): a
	// scheduled role has no succeeded run newer than its stale_after. It
	// fires once, at warning, when the role goes stale; KindScheduleFresh
	// marks the recovery. Diagnostic only: it blocks nothing.
	KindScheduleStale Kind = "schedule.stale"
	// KindScheduleFresh is the freshness alarm's recovery: a stale
	// scheduled role is fresh again (#431 ruling on default 2).
	KindScheduleFresh Kind = "schedule.fresh"
	// The schedule clock (scheduled-runs sections 2a and 3). fired: a
	// firing advanced and its run may spawn; skipped: a due firing was not
	// run (overlap, posture, frozen); missed: due firings older than
	// starting_deadline were dropped; replaced: concurrency = replace
	// killed the previous run; suspended: suspend was set or cleared;
	// frozen: on_failure = freeze stopped the schedule; dst-shift: the next
	// firing's UTC offset differs from the last; dst-unacknowledged: the
	// zone observes daylight saving and the role has no dst_ack.
	KindScheduleFired   Kind = "schedule.fired"
	KindScheduleSkipped Kind = "schedule.skipped"
	KindScheduleMissed  Kind = "schedule.missed"
	// KindCadenceSlotOpened records that the slot clock opened a slot for a
	// declared cadence; KindCadenceSlotSkipped, that it skipped a due time
	// (past starting_deadline, or a posture-withheld team).
	KindCadenceSlotOpened         Kind = "cadence.slot-opened"
	KindCadenceSlotSkipped        Kind = "cadence.slot-skipped"
	KindScheduleReplaced          Kind = "schedule.replaced"
	KindScheduleSuspended         Kind = "schedule.suspended"
	KindScheduleFrozen            Kind = "schedule.frozen"
	KindScheduleDSTShift          Kind = "schedule.dst-shift"
	KindScheduleDSTUnacknowledged Kind = "schedule.dst-unacknowledged"
	// KindRunSucceeded and KindRunFailed record that a run of a scheduled
	// role ended and was added to the role's run history. They carry
	// status only, never the run's result text (scheduled-runs section 5).
	KindRunSucceeded Kind = "run.succeeded"
	KindRunFailed    Kind = "run.failed"
	// KindRunCancelled records a live run of a scheduled role ended by a
	// kill or delete rather than by its own exit (#431 ruling on default 6).
	KindRunCancelled Kind = "run.cancelled"
	// KindRunDeadline records a live run of a scheduled role that marvel
	// killed because it passed its schedule's active_deadline. The run is a
	// failed run, so it spends an attempt; the event replaces run.failed for
	// it, never run.cancelled (scheduled-runs section 2).
	KindRunDeadline Kind = "run.deadline"
	// KindContextFeedUnsupported records that an applied manifest declares
	// runtime.context_feed on a role whose harness cannot honour it, so the
	// declaration is advisory and CTX% will not be fed by it. Fires once
	// per role at apply, the way a policy on a runtime with no settings
	// surface is reported rather than dropped (orc finding-179 §3).
	KindContextFeedUnsupported Kind = "context.feed-unsupported"
	// KindAdmissionRefused records that marvel refused to spawn against a
	// team-declared budget, with the arithmetic in the Message. Fires at
	// every refusal point: the operator's verb (apply, scale, run, shift)
	// and the reconciler backstop. Edge-triggered on the verdict in the
	// reconciler, one per operator action at a verb. See aae-orc-qiay.
	KindAdmissionRefused Kind = "admission.refused"
	// KindClusterSuspendInterrupted records that a daemon started with a
	// suspend record left suspending or resuming by a daemon that stopped
	// partway, and resumed every recorded process that is still the one
	// recorded (docs/design/fleet-suspend-resume.md section 3).
	KindClusterSuspendInterrupted Kind = "cluster.suspend-interrupted"
	// KindClusterSuspendCleared records that a daemon started with a
	// suspended record whose tmux server is gone (a reboot, or a server
	// killed by hand), cleared the record and adopted as usual.
	KindClusterSuspendCleared Kind = "cluster.suspend-cleared"
	// KindAdmissionCleared records that a standing admission refusal stopped
	// applying, so a role held back by a budget may grow again.
	KindAdmissionCleared Kind = "admission.cleared"
	// KindAdmissionUnmeasured records that a declared clause was admitted
	// against a total the meter could not supply. The operator declared a
	// ceiling on a dimension, not "refuse when unmeasurable", so the default
	// admits — audibly, here — and budget.on_unmeasured = "refuse" is how
	// they ratify the fail-closed posture instead.
	KindAdmissionUnmeasured Kind = "admission.unmeasured"
	// KindReconcileAdopted records that a daemon claimed a live tmux pane
	// it found matching its own recorded intent at startup.
	KindReconcileAdopted Kind = "reconcile.adopted"
	// KindReconcileKilled records that a daemon destroyed a marvel-* tmux
	// entity it did not find in its own records. This is the most
	// destructive act marvel performs and until aae-orc-kvcs it was the
	// only state transition in session.Manager with no event: the log
	// carried it, the ring did not, so `marvel events` was blank for a
	// fleet kill. Warning severity, and Actor is always set, because the
	// killed entity may belong to a second daemon that records nothing
	// itself.
	KindReconcileKilled Kind = "reconcile.killed"
	// KindHeartbeatRefused records that a heartbeat claimed a session it
	// was not issued for: it presented no token for a
	// session marvel minted a token for. Warning severity, and it names
	// the claimed session, because the interesting case is not a broken
	// agent reporting itself but one process reporting on another's
	// behalf. LastHeartbeat feeds the healthcheck, the restart policy,
	// and shift readiness, so a forged one keeps a dead peer looking
	// healthy for as long as it keeps sending.
	KindHeartbeatRefused Kind = "heartbeat.refused"

	// Revocation outcomes, and a token used after its session ended.
	KindHeartbeatRevokeIssued Kind = "heartbeat.revoked.issued"
	KindHeartbeatRevoked      Kind = "heartbeat.revoked"
	KindHeartbeatStale        Kind = "heartbeat.stale"
	KindHeartbeatAfterEnd     Kind = "heartbeat.after-end"
	// KindHeartbeatUnbound records that a heartbeat was admitted against
	// a session record carrying no token hash: a session spawned before
	// marvel minted tokens, still beating across the upgrade. Warning
	// severity: the exemption drains as those sessions end, and an
	// accepted gap nobody can see is not an accepted gap.
	KindHeartbeatUnbound Kind = "heartbeat.unbound"
	// KindHeartbeatRefusalOnset records that a by-file seat's refusals began,
	// with the cause the recorded path showed. KindHeartbeatRefusalClear
	// records the first accepted beat after them. Neither is throttled: each is
	// a transition, and the throttled heartbeat.refused notice is not.
	KindHeartbeatRefusalOnset Kind = "heartbeat.refusal-onset"
	KindHeartbeatRefusalClear Kind = "heartbeat.refusal-clear"
	// KindSecretFileMissing is the onset of a secret file that needs repair,
	// KindSecretFileRestored the restore of it, and KindSecretFileClear the
	// point where the written hash and fingerprint are committed again. None
	// carries a secret.
	KindSecretFileMissing  Kind = "secret.file.missing"
	KindSecretFileRestored Kind = "secret.file.restored"
	KindSecretFileClear    Kind = "secret.file.clear"
	// KindSecretFileSwept is one file the start-up sweep removed from the secrets
	// directory: a pattern name no record names, or the recorded legacy file of a
	// seat that has ended. It names the file, never its contents.
	KindSecretFileSwept Kind = "secret.file.swept"
	// KindBusRefusalReported is a refused-credential report from a seat's shim
	// that marvel does not turn into a shift: a refusal that outlasted the shim's
	// bound, or a second repair of the same role inside the episode hour. It names
	// the cause code, never a credential (marvel#1730).
	KindBusRefusalReported Kind = "bus.refusal-reported"
	// KindReconcileLeft records that a daemon found marvel-* tmux state
	// it does not own and left it running, which is the default posture
	// ratified 2026-08-07.
	//
	// Warning severity on purpose. The ruling accepted accumulating
	// orphans as the better of two failures, and an accepted failure that
	// nobody can see is just the other one wearing a different hat. This
	// is the event that keeps "leave it alone" from being as silent as
	// the kill it replaced.
	KindReconcileLeft Kind = "reconcile.left"
	// KindSecretDirInTemp records at start that the secret-file directory
	// override points under the temp directory, which the OS purges.
	KindSecretDirInTemp Kind = "secrets.dir-in-temp"
	// KindCredentialPut records that a bus credential was pushed to this
	// daemon, and KindCredentialDeleted that one was removed. The Message
	// carries the credential name and the caller key fingerprint; the value
	// is never in the event, the log, or anywhere but the in-memory store
	// (brief 9 S2, aae-orc-gdum6). KindCredentialRevealed records that a value
	// was read back over the local socket (brief 9 S3, aae-orc-sl9q2); it too
	// names the credential and never the value.
	KindCredentialPut      Kind = "credential.put"
	KindCredentialDeleted  Kind = "credential.deleted"
	KindCredentialRevealed Kind = "credential.revealed"
	// KindCredentialTransientDropped records that the daemon went away
	// (restart or `daemon reexec`) holding transient credentials, which do
	// not survive: the operator pushes them again once the daemon is back
	// (brief 9 S4, aae-orc-8br8d). Warning severity; it names the count, never
	// a value.
	KindCredentialTransientDropped Kind = "credential.transient-dropped"
	// KindBusRendered records that the daemon rendered its managed broker's
	// nats-server.conf and authorization.conf (brief 10, aae-orc-e9g8i). Info
	// when the files changed; warning when rendering failed, with the reason.
	// Never carries a password.
	KindBusRendered Kind = "bus.rendered"
	// Bus supervision kinds (brief 10 section 6, aae-orc-xy1dh). The broker
	// is a daemon-owned child, not a session, so these are control-plane
	// kinds with no session key. bus.started and bus.stopped bracket a
	// managed broker's life; bus.crashed is a pid exit marvel did not ask
	// for, restarted under backoff; bus.unavailable is the per-role hold
	// (R-93: no session spawns against a bus that is down); bus.reloaded is
	// a SIGHUP after the authorization file changed. The leaf kinds report
	// the hub link from /leafz and are never a health state: a down hub
	// restarts nothing. bus.leaf.unenrolled is a hub.url with no seed.
	KindBusStarted Kind = "bus.started"
	// KindBusProvisioned reports the streams and bucket the daemon ensured on
	// the managed broker after it came up (aae-orc-apeoc).
	KindBusProvisioned Kind = "bus.provisioned"
	// KindBusStoreWriteFailed is the write probe's miss: a canary write to a
	// declared stream or bucket was refused or timed out while every read
	// still answers (a full disk, a store at its limit). Emitted once per
	// change in the failing set. It reports and escalates; it never
	// restarts the broker and never holds spawns.
	KindBusStoreWriteFailed Kind = "bus.store.write-failed"

	// KindBusStoreLow is the headroom warning: the JetStream file or memory
	// store is near its cap, or the store's filesystem is nearly full, so
	// JetStream is about to refuse writes. Emitted once per change in the
	// set of low stores. A warning only: it never restarts the broker and
	// never holds spawns.
	KindBusStoreLow Kind = "bus.store.low"
	// KindBusUnprovisioned is the structural-health miss (aae-orc-vy6k7):
	// a declared service-scope object is absent from the running broker,
	// or its authorization is not loaded. Emitted once per change in the
	// missing set, not per tick. The daemon re-provisions and holds new
	// spawns; it never restarts the broker for it.
	KindBusUnprovisioned Kind = "bus.unprovisioned"
	KindBusStopped       Kind = "bus.stopped"
	KindBusCrashed       Kind = "bus.crashed"
	KindBusUnavailable   Kind = "bus.unavailable"
	KindExposureRefused  Kind = "exposure.refused" // a role that writes a function was held: its slot has read it (marvel#945)
	KindExposureRecorded Kind = "exposure.recorded"
	KindExposureEnded    Kind = "exposure.ended"
	KindExposureVoided   Kind = "exposure.voided" // a record was voided over the local socket; the gate stops counting it
	KindBusReloaded      Kind = "bus.reloaded"
	// KindBusReloadRefused is a reload the broker declined (aae-orc-mqvn5).
	KindBusReloadRefused Kind = "bus.reload-refused"
	// KindBusReloadUnanswered is a reload signal whose answer was not read,
	// so neither outcome is claimed.
	KindBusReloadUnanswered Kind = "bus.reload-unanswered"
	KindBusLeafUp           Kind = "bus.leaf.up"
	KindBusLeafDown         Kind = "bus.leaf.down"
	// KindBusHubAddressUsed reports a new hub address given to the broker
	// because the computer there showed the approved host key.
	KindBusHubAddressUsed Kind = "bus.hub-address.used"
	// KindBusHubAddressWrongKey reports a remembered hub address where a
	// different host key answered; it is dropped.
	KindBusHubAddressWrongKey Kind = "bus.hub-address.wrong-key"
	// KindBusHubAddressNotTaken reports that the broker has not taken a hub
	// list with a new address in it; the daemon tries again.
	KindBusHubAddressNotTaken Kind = "bus.hub-address.not-taken"
	// KindBusHubAddressUnproven reports a given hub address the link runs
	// through that has not shown the approved key, or got too old.
	KindBusHubAddressUnproven Kind = "bus.hub-address.unproven"
	KindBusLeafUnenrolled     Kind = "bus.leaf.unenrolled"
	// KindBusLeafDropped reports a hub leaf credential that did not survive a
	// daemon change: the running broker was started with a leaf seed and this
	// daemon's store holds none, or holds a different one. The link is gone or
	// will not be the one the broker has until the operator pushes the seed
	// again. Severity error; the message names the cause and the command. It
	// never carries the seed or a prefix of it (aae-orc-4h9xp).
	KindBusLeafDropped Kind = "bus.leaf.dropped"
	// KindBusGlobalRoleUnadmitted reports a stored role whose manifest declares
	// a global role but whose name the cluster's config no longer admits
	// (global_roles on the bus entry). The role holds no global tier until it
	// is admitted again or the declaration is removed. Once per change.
	KindBusGlobalRoleUnadmitted Kind = "bus.global-role-unadmitted"
	// KindBusSupervisesUnresolved reports a supervises name that names no
	// applied team in the supervisor's workspace. The declaration grants
	// nothing until that team is applied. Once per name, until it resolves.
	KindBusSupervisesUnresolved Kind = "bus.supervises-unresolved"
	// KindBusPidfileStale reports a bus pidfile whose process could not be
	// proven to be the broker marvel started: the pid is gone, or its start
	// time, executable or arguments differ from what was recorded. The files
	// are removed and nothing is signalled (docs/design/bus-pidfile-identity.md
	// section 6). Once per start.
	KindBusPidfileStale Kind = "bus.pidfile-stale"
	// KindBusPidfileUnproven reports a port held by a broker whose pidfile
	// does not prove it ours: a mismatch with the listener answering, or a
	// pidfile with no identity record under the legacy rule. The bus stays
	// down and the event names the pid, the port and the remedy.
	KindBusPidfileUnproven Kind = "bus.pidfile-unproven"
	// KindBusIdentityUnrecorded reports a broker that started but whose identity
	// record could not be written. It runs, and the next start reads its
	// pidfile as a legacy one, which is unproven and is not adopted.
	KindBusIdentityUnrecorded Kind = "bus.identity-unrecorded"
)

// Agent-stream kinds. These are the runtime adapter vocabulary
// (internal/runtime/events, twelve kinds) lifted into the ring, one ring
// kind per adapter kind, prefixed so `marvel events --kind
// agent.tool.call` reads next to the control-plane kinds above. The
// prefix also keeps the two namespaces from colliding as either grows.
//
// The kinds above report what marvel did to a session; these report what
// the agent inside it did.
const (
	KindAgentSessionStarted      Kind = "agent.session.started"
	KindAgentSessionEnded        Kind = "agent.session.ended"
	KindAgentTurnStarted         Kind = "agent.turn.started"
	KindAgentTurnCompleted       Kind = "agent.turn.completed"
	KindAgentMessageDelta        Kind = "agent.message.delta"
	KindAgentMessageCompleted    Kind = "agent.message.completed"
	KindAgentToolCall            Kind = "agent.tool.call"
	KindAgentToolResult          Kind = "agent.tool.result"
	KindAgentPermissionRequested Kind = "agent.permission.requested"
	KindAgentAuthRequired        Kind = "agent.auth.required"
	KindAgentHealthHeartbeat     Kind = "agent.health.heartbeat"
	KindAgentError               Kind = "agent.error"
)

// allKinds is every kind the ring can carry, in declaration order:
// control-plane first, agent stream second. It backs `marvel events
// --list-kinds`, which exists because `--kind` on a name that does not
// exist returns an empty result rather than an error, so a typo and "this
// never happened" are the same output.
//
// A hand-maintained list drifts. TestAllKindsCoversEveryDeclaredConstant
// parses this file and fails when a declared Kind constant is missing
// here, so the catalog cannot fall behind the constants it describes.
var allKinds = []Kind{
	KindPlacementLegacyStamped,
	KindSessionInjected,
	KindSessionPlacementRefused,
	KindSessionContainerRefused,
	KindSessionSandboxRefused,
	KindSessionInjectRefused,
	KindSessionInjectUnconfirmed,
	KindSessionCreated,
	KindSessionDeleted,
	KindSessionExpired,
	KindSessionCrashed,
	KindSessionLimited,
	KindSessionUnlimited,
	KindFilePut,
	KindFileGet,
	KindLimitMenuResumedBeforeReset,
	KindLimitMenuResetUnknown,
	KindLimitMenuUnsampled,
	KindLimitMenuUnselectable,
	KindLimitMenuRefused,
	KindLimitMenuAnswered,
	KindLimitMenuUnconfirmed,
	KindLimitMenuUnexpected,
	KindSeatResumeProposed,
	KindSessionRestarted,
	KindSessionFailed,
	KindSessionSucceeded,
	KindSessionKillFailed,
	KindSessionHarnessState,
	KindSessionHarnessStateCleared,
	KindSessionBlocked,
	KindSessionUnblocked,
	KindAccountLoggedOut,
	KindViewRefreshed,
	KindViewRefreshFailed,
	KindHostVitalsCrossed,
	KindHostVitalsCleared,
	KindAccountLoginExpiring,
	KindAccountLoginLapsed,
	KindAccountLoginRenewed,
	KindAccountWindowNearLimit,
	KindAccountWindowApproaching,
	KindAccountWindowFull,
	KindAccountWindowReset,
	KindAccountReadingStale,
	KindViewUnavailable,
	KindViewRetentionHeld,
	KindCodexTrust,
	KindWatchdogControl,
	KindWatchdogUncovered,
	KindDaemonEnvScrubbed,
	KindDaemonReexec,
	KindDaemonOverrun,
	KindHealthCheckFailed,
	KindCrashLoopBackoff,
	KindShiftStarted,
	KindShiftCompleted,
	KindShiftTimedOut,
	KindShiftAutoTriggered,
	KindShiftHandoffRequested,
	KindShiftHandoffMissing,
	KindTeamHibernated,
	KindTeamWaking,
	KindFailoverHeld,
	KindFailoverReleased,
	KindFailoverProposed,
	KindFailbackProposed,
	KindFailoverProposalEnded,
	KindFailoverNoTargetStuck,
	KindFailoverStarted,
	KindFailoverRoleMoved,
	KindFailoverCompleted,
	KindFailoverStopped,
	KindFailoverFault,
	KindTeamWoken,
	KindTeamResumedOnBoot,
	KindShiftHandoffUndelivered,
	KindShiftHoldReleased,
	KindShiftSeatDrained,
	KindShiftReplaceAborted,
	KindShiftReplaceStuck,
	KindShiftReplaceSecondSlot,
	KindShiftRequestStuck,
	KindHandoffPut,
	KindHandoffPutRefused,
	KindShiftRoleReady,
	KindShiftDrainedEmpty,
	KindRoleHeld,
	KindTeamPruned,
	KindSessionRetired,
	KindRoleSaturated,
	KindRoleReplicasInvalid,
	KindRoleRemoved,
	KindPolicyProjected,
	KindSessionFirstPrompt,
	KindPolicyProjectionFailed,
	KindSessionHomeLinkFailed,
	KindStoreRowSkipped,
	KindContextLimitUnresolved,
	KindScheduleDSTAcknowledged,
	KindScheduleStale,
	KindScheduleFresh,
	KindScheduleFired,
	KindScheduleSkipped,
	KindScheduleMissed,
	KindCadenceSlotOpened,
	KindCadenceSlotSkipped,
	KindScheduleReplaced,
	KindScheduleSuspended,
	KindScheduleFrozen,
	KindScheduleDSTShift,
	KindScheduleDSTUnacknowledged,
	KindRunSucceeded,
	KindRunFailed,
	KindRunCancelled,
	KindRunDeadline,
	KindContextFeedUnsupported,
	KindAdmissionRefused,
	KindClusterSuspendInterrupted,
	KindClusterSuspendCleared,
	KindAdmissionCleared,
	KindAdmissionUnmeasured,
	KindReconcileAdopted,
	KindReconcileKilled,
	KindHeartbeatRefused,
	KindHeartbeatRevokeIssued,
	KindHeartbeatRevoked,
	KindHeartbeatStale,
	KindHeartbeatAfterEnd,
	KindHeartbeatUnbound,
	KindHeartbeatRefusalOnset,
	KindHeartbeatRefusalClear,
	KindSecretFileMissing,
	KindSecretFileRestored,
	KindSecretFileClear,
	KindSecretFileSwept,
	KindBusRefusalReported,
	KindReconcileLeft,
	KindSecretDirInTemp,
	KindCredentialPut,
	KindCredentialDeleted,
	KindCredentialRevealed,
	KindCredentialTransientDropped,
	KindBusRendered,
	KindBusStarted, KindBusProvisioned,
	KindBusStopped,
	KindBusCrashed,
	KindBusUnavailable,
	KindExposureRefused,
	KindExposureRecorded,
	KindExposureEnded,
	KindExposureVoided,
	KindBusUnprovisioned,
	KindBusStoreWriteFailed,
	KindBusStoreLow,
	KindBusReloaded,
	KindBusReloadRefused,
	KindBusReloadUnanswered,
	KindBusLeafUp,
	KindBusLeafDown,
	KindBusHubAddressUsed,
	KindBusHubAddressWrongKey,
	KindBusHubAddressNotTaken,
	KindBusHubAddressUnproven,
	KindBusLeafUnenrolled,
	KindBusLeafDropped,
	KindBusGlobalRoleUnadmitted,
	KindBusSupervisesUnresolved,
	KindBusPidfileStale,
	KindBusPidfileUnproven,
	KindBusIdentityUnrecorded,
	KindAgentSessionStarted,
	KindAgentSessionEnded,
	KindAgentTurnStarted,
	KindAgentTurnCompleted,
	KindAgentMessageDelta,
	KindAgentMessageCompleted,
	KindAgentToolCall,
	KindAgentToolResult,
	KindAgentPermissionRequested,
	KindAgentAuthRequired,
	KindAgentHealthHeartbeat,
	KindAgentError,
}

// AllKinds returns every kind the ring can carry, in declaration order.
// The returned slice is a copy: the catalog is read by a CLI command, and
// a caller sorting it in place would reorder it for everyone.
func AllKinds() []Kind {
	out := make([]Kind, len(allKinds))
	copy(out, allKinds)
	return out
}

// IsKnownKind reports whether name is a kind this build declares.
//
// Callers use it to tell an empty filter result apart from a misspelled
// filter. It is deliberately not wired into `--kind` as a hard rejection:
// a client can be older than the daemon it talks to, and refusing a kind
// the daemon knows about would turn version skew into a broken command.
func IsKnownKind(name string) bool {
	for _, k := range allKinds {
		if string(k) == name {
			return true
		}
	}
	return false
}

// Severity mirrors the kubernetes Warning/Normal distinction, with one level
// above it for an event that names a loss the operator must act on. Lets
// operators filter `marvel events --severity warning` for the things that need
// attention; an error is at least a warning, so that filter shows it too.
type Severity string

const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

// Event is one structured state-transition record.
type Event struct {
	// Seq is a ring-assigned monotonic sequence number, starting at 1.
	// It exists so poll-based consumers (`marvel events --follow`) can
	// resume from the last event they saw instead of deduplicating on
	// timestamps, which are not unique. Producers never set it; the
	// ring assigns it under its own lock at Emit time.
	Seq       uint64    `json:"seq,omitempty"`
	Timestamp time.Time `json:"ts"`
	Kind      Kind      `json:"kind"`
	Severity  Severity  `json:"severity"`
	Workspace string    `json:"workspace,omitempty"`
	Team      string    `json:"team,omitempty"`
	Role      string    `json:"role,omitempty"`
	Session   string    `json:"session,omitempty"`
	// Task is the task key of the event's session (Session.Task), stamped by
	// the ring in Emit when the event names a session and sets none itself.
	Task string `json:"task,omitempty"`
	// Actor names the daemon process that took the action, as
	// "pid=N socket=PATH". Empty on events whose actor is unambiguous.
	//
	// It exists because two daemons on one host append to the same
	// ~/.marvel/log/daemon.log by default, so their lines interleave with
	// nothing to tell them apart, and because the daemon whose work is
	// destroyed records nothing at all. Set it on any event describing an
	// action one daemon takes against state another daemon may own. See
	// aae-orc-kvcs.
	Actor string `json:"actor,omitempty"`
	// Generation names the team generation the event is about, when the
	// event is about one. Sessions already carry the generation in their
	// name (`<team>-<role>-g<gen>-<index>`), but an event whose subject is a
	// whole generation has nowhere to put it, which is how the shift
	// stage boundary in KindShiftRoleReady would otherwise have had to
	// encode its most load-bearing coordinate in prose. Zero means the
	// event is not generation-scoped.
	Generation int64 `json:"generation,omitempty"`
	// Cause names the condition that moved a shift: max-age, context-pressure
	// or operator. Empty on an event with no such cause.
	Cause string `json:"cause,omitempty"`
	// Reason names why the event happened inside its cause: marker,
	// window-expired, seat-gone or policy-removed. Empty where the event has
	// no reason word.
	Reason string `json:"reason,omitempty"`
	// Peer names the other seat of a replacement: the successor on the
	// predecessor's events, the predecessor on the successor's own. Empty on an
	// event with no peer.
	Peer string `json:"peer,omitempty"`
	// Since is when the state the event reports was entered (RFC3339, UTC),
	// set on bus.leaf.up and bus.leaf.down (aae-orc-x2wz4).
	Since string `json:"since,omitempty"`
	// Message is a short human-readable description. Keep it one
	// line — operators scan dozens of these at a time.
	Message string `json:"message"`
}

// Emitter is what producers call to record an event. Nil is a safe
// value — callers use [Emit] which no-ops on a nil emitter.
type Emitter interface {
	Emit(Event)
}

// Emit is the producer-side sugar that handles nil emitters. Every
// caller in session.Manager / team.Controller goes through this so
// adding a new emission site is always safe regardless of whether
// the daemon wired the ring.
func Emit(e Emitter, ev Event) {
	if e == nil {
		return
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.Severity == "" {
		ev.Severity = SeverityInfo
	}
	e.Emit(ev)
}

// Discard is an Emitter that drops events. Useful in tests that don't
// care to assert on the event stream.
type Discard struct{}

// Emit satisfies Emitter.
func (Discard) Emit(Event) {}

// Ring is a bounded in-memory event buffer. Safe for concurrent
// Emit / Snapshot calls.
type Ring struct {
	mu       sync.Mutex
	capacity int
	buf      []Event
	head     int // index of the oldest event when len(buf) == capacity
	full     bool
	nextSeq  uint64 // next Seq to assign; monotonic for the ring's lifetime
	// watches is the live subscriber set. Guarded by mu, so an Emit
	// offers to every watch under the same lock that assigned the Seq,
	// and a Close removes the watch before its channel closes.
	watches []*Watch
	// taskOf stamps Event.Task; see SetTaskResolver.
	taskOf atomic.Pointer[func(string) string]
}

// DefaultCapacity is the ring size used when NewRing is called with
// a zero or negative capacity. Sized to cover a couple of hours of
// typical cluster activity without getting close to daemon RSS
// concerns — events are tiny compared to the log ring.
const DefaultCapacity = 2000

// NewRing returns a fresh ring with the given capacity. Zero or
// negative falls back to DefaultCapacity.
func NewRing(capacity int) *Ring {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Ring{
		capacity: capacity,
		buf:      make([]Event, 0, capacity),
		nextSeq:  1,
	}
}

// Emit satisfies Emitter. Appends to the tail, overwriting the head
// when full.
func (r *Ring) Emit(ev Event) {
	// The stamp is read before the ring's lock, so the lookup never runs under
	// it. An event that names a task already keeps it: the deleting event of a
	// session sets its own, since the session is gone from the index by then.
	if ev.Task == "" && ev.Session != "" {
		if fn := r.taskOf.Load(); fn != nil {
			// The index is keyed "workspace/name". A site that names the
			// session by its bare name carries the workspace in its own field.
			key := ev.Session
			if !strings.Contains(key, "/") && ev.Workspace != "" {
				key = ev.Workspace + "/" + key
			}
			ev.Task = (*fn)(key)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.Severity == "" {
		ev.Severity = SeverityInfo
	}
	ev.Seq = r.nextSeq
	r.nextSeq++
	if !r.full {
		r.buf = append(r.buf, ev)
		if len(r.buf) == r.capacity {
			r.full = true
		}
	} else {
		r.buf[r.head] = ev
		r.head = (r.head + 1) % r.capacity
	}
	// Offer to every watch under the ring lock. Each offer is a
	// non-blocking send, so this loop is bounded by the subscriber
	// count, never by a subscriber's speed. Emit runs inside the adapter
	// drain goroutine, the path that back-pressures the harness, and a
	// subscriber must not be able to slow it. See docs/design/internal-bus.md
	// section 3.
	for _, w := range r.watches {
		if matches(ev, w.filter) {
			w.offer(ev)
		}
	}
}

// Filter selects events to include in Snapshot results. Empty fields
// match anything; set fields must match exactly. For MinSeverity,
// SeverityWarning matches warnings and errors, SeverityError matches only
// errors; the zero value matches all.
type Filter struct {
	Workspace   string
	Team        string
	Role        string
	Session     string
	Kind        Kind
	MinSeverity Severity
	// SinceSeq, when nonzero, matches only events with Seq strictly
	// greater than this value — the resume cursor for follow-mode
	// polling.
	SinceSeq uint64
}

// Snapshot returns up to `n` most recent events matching f, oldest-first
// (so the tail of the slice is the newest event). n<=0 returns all
// matching events.
func (r *Ring) Snapshot(f Filter, n int) []Event {
	r.mu.Lock()
	defer r.mu.Unlock()

	ordered := r.orderedLocked()
	var out []Event
	for _, ev := range ordered {
		if !matches(ev, f) {
			continue
		}
		out = append(out, ev)
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// Watchers returns the number of live watches. Diagnostic: it lets a
// caller (and the tests) confirm that a closed subscriber left the set.
func (r *Ring) Watchers() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.watches)
}

// Len returns the number of events currently stored.
func (r *Ring) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.buf)
}

// orderedLocked returns events oldest-first. Caller holds r.mu.
func (r *Ring) orderedLocked() []Event {
	if !r.full {
		out := make([]Event, len(r.buf))
		copy(out, r.buf)
		return out
	}
	out := make([]Event, r.capacity)
	copy(out, r.buf[r.head:])
	copy(out[r.capacity-r.head:], r.buf[:r.head])
	return out
}

func matches(ev Event, f Filter) bool {
	if f.Workspace != "" && f.Workspace != ev.Workspace {
		return false
	}
	if f.Team != "" && f.Team != ev.Team {
		return false
	}
	if f.Role != "" && f.Role != ev.Role {
		return false
	}
	if f.Session != "" && f.Session != ev.Session {
		return false
	}
	if f.Kind != "" && f.Kind != ev.Kind {
		return false
	}
	if f.MinSeverity == SeverityWarning && ev.Severity != SeverityWarning && ev.Severity != SeverityError {
		return false
	}
	if f.MinSeverity == SeverityError && ev.Severity != SeverityError {
		return false
	}
	if f.SinceSeq > 0 && ev.Seq <= f.SinceSeq {
		return false
	}
	return true
}

// Watch is a subscription to a Ring: every event matching its Filter that
// is emitted after the Watch call, delivered through a bounded queue.
//
// The contract, in the order it matters (docs/design/internal-bus.md
// section 3, from the 24oy filtered-watch study):
//
//  1. Emit never blocks on a watch. Delivery is a non-blocking send.
//  2. The Filter is the same one Snapshot takes; it is applied before
//     the queue, so a narrow watch pays nothing for events it does not
//     want.
//  3. The queue is bounded. On overflow the oldest queued event is
//     dropped, the drop is counted, and the new event is taken. Gap
//     reports the count and a Seq to backfill from with Snapshot.
//  4. A slow subscriber lags or drops by that policy, never by blocking
//     the producer and never by growing memory.
//  5. Close is the subscriber's act. Emit never closes Events.
//
// There is no callback form: a subscriber's code never runs on the
// emitting goroutine.
type Watch struct {
	ring   *Ring
	filter Filter
	ch     chan Event

	mu           sync.Mutex
	dropped      uint64
	firstDropped uint64 // Seq of the oldest event dropped since the last Gap
	closed       bool
}

// Watch registers a subscription for events matching f that are emitted
// after this call. queue is the subscriber's buffer depth; zero or
// negative uses the ring's own capacity, which is the largest useful
// value: a watch that holds as much as the ring falls behind exactly as
// far as a poller could before the ring itself forgets, and no further.
//
// Events already in the ring are not replayed. A subscriber that wants
// the backlog too takes the Watch first, then Snapshot, and skips any
// Seq the snapshot already covered; registering first is what makes the
// two contiguous.
func (r *Ring) Watch(f Filter, queue int) *Watch {
	if queue <= 0 {
		queue = r.capacity
	}
	w := &Watch{ring: r, filter: f, ch: make(chan Event, queue)}
	r.mu.Lock()
	r.watches = append(r.watches, w)
	r.mu.Unlock()
	return w
}

// offer is the ring side of delivery. Called under the ring lock, so
// offers are serialized and a full queue means the subscriber is behind,
// not that another Emit got in first. Never blocks.
func (w *Watch) offer(ev Event) {
	select {
	case w.ch <- ev:
		return
	default:
	}
	// Full: drop the oldest, record which one, take the new event. The
	// reader may also be draining concurrently; that only makes room.
	select {
	case old := <-w.ch:
		w.recordDrop(old.Seq)
	default:
	}
	select {
	case w.ch <- ev:
	default:
		// Unreachable with a positive queue depth and serialized offers;
		// kept so a zero-depth watch can never block or panic.
		w.recordDrop(ev.Seq)
	}
}

func (w *Watch) recordDrop(seq uint64) {
	w.mu.Lock()
	w.dropped++
	if w.firstDropped == 0 {
		w.firstDropped = seq
	}
	w.mu.Unlock()
}

// Events is the subscriber's read side. It is never closed by Emit;
// Close closes it, which ends a range loop over it.
func (w *Watch) Events() <-chan Event {
	return w.ch
}

// Gap returns the number of events this watch dropped since the last
// call, and the Seq to resume a Snapshot from: Snapshot(Filter{SinceSeq:
// resumeFrom}) returns the dropped events and everything after them,
// subject to the ring's own capacity. Both are zero when nothing was
// dropped. The counters reset on each call.
//
// A backfill overlaps whatever is still queued in the watch, so a
// subscriber that backfills should skip any Seq it has already seen.
func (w *Watch) Gap() (dropped uint64, resumeFrom uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	dropped = w.dropped
	if w.firstDropped > 0 {
		resumeFrom = w.firstDropped - 1
	}
	w.dropped, w.firstDropped = 0, 0
	return dropped, resumeFrom
}

// Close removes the watch from the ring and closes Events. Idempotent.
// Removal happens under the ring lock, the same lock Emit offers under,
// so no send can follow the close.
func (w *Watch) Close() {
	r := w.ring
	r.mu.Lock()
	if w.closed {
		r.mu.Unlock()
		return
	}
	w.closed = true
	if i := slices.Index(r.watches, w); i >= 0 {
		r.watches = slices.Delete(r.watches, i, i+1)
	}
	r.mu.Unlock()
	close(w.ch)
}

// SetTaskResolver gives the ring the lookup Emit uses to stamp Event.Task from
// an event's session key. The resolver runs in Emit, before the ring's own lock
// is taken and often inside a caller's lock, so it must not block or take a
// lock a caller of Emit can hold: the store's TaskOf reads a lock-free index
// for that reason. A nil fn stops the stamping. Safe to call while events are
// being emitted.
func (r *Ring) SetTaskResolver(fn func(session string) string) {
	if fn == nil {
		r.taskOf.Store(nil)
		return
	}
	r.taskOf.Store(&fn)
}
