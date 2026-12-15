# macOS grants that survive a marvel upgrade: could marvel avoid a re-approval when the permission has not changed?

**Status: idea. Pre-hypothesis. No design, and nothing here is measured yet.**

Captured: 2026-12-15
Source: operator ask I-1175, relayed by director (01M9X56FXQ).

## The operator's words

> "could marvel install/manage a macos system permission that does not trigger
> a reinstall/re-approval for every upgrade if that permission hasn't changed?"

## The problem it answers

A marvel upgrade on a macOS host can bring back an approval prompt for a
permission the operator already gave. Each prompt costs the operator a trip to
the host. One recent instance: after the daemon reexec to a new build, a
remote machine could not reach the daemon until the operator allowed incoming
connections for the new binary in the macOS application firewall (aae-orc
ask 01M9KEGZPE1KKMPTMW1RSS5VTY, closed when director found that cause).

The idea is to find out whether marvel can keep a grant alive across upgrades,
or at least tell that the permission set has not changed and so skip any step
of its own that asks again.

## What the operator did not say

The question says "install/manage". Two readings, and the probe should keep
both open:

1. Marvel arranges its own identity so macOS carries a grant across versions
   (a property of how marvel is built and signed).
2. Marvel runs a step at upgrade time that grants or re-grants a permission
   (a property of marvel's code).

Reading 2 runs into two fixed limits. Seats do not install launchd agents,
login items or cron entries (aae-orc `.claude/rules/no-launchd-or-cron.md`),
and nobody edits the TCC database. The second limit is also a property of
macOS: a grant that a program can write for itself would not be a consent.
So reading 1 is the likelier home of any answer, and reading 2 mostly
reduces to "detect and report".

## What is already known, and what is only believed

Read in this repository:

- The release workflow signs each darwin `marvel` binary with a Developer ID
  identity, the identifier `com.arcavenae.marvel`, the hardened runtime and a
  timestamp, then notarizes (`.github/workflows/release.yml`, job
  `sign-release`). The job runs only when the repository variable
  `SIGNING_ENABLED` is `true`.
- Marvel's own sandbox work already treats macOS privacy prompts as a cost
  charged to the daemon: aae-orc I-703 (a walk from the home directory made
  macOS ask the user for Music, Photos and other protected folders, and
  charged the prompt to the marvel daemon) and marvel#1574 section 13 (the
  generated tcc deny block that keeps a sandboxed seat away from those
  folders).

Believed, from general macOS behavior, and not yet checked against marvel:

- TCC keys a grant to a client identity. For a signed binary that is
  commonly the code-signing designated requirement (identifier plus the
  signing certificate chain), so a new build signed the same way would keep
  the grant. For an unsigned or ad-hoc signed binary it is commonly the
  code hash, so every new build looks new.
- The application firewall and the local network permission may key on
  different things from TCC, and on different things from each other.
- Launch-time approval (a login item or a background service) is a third
  mechanism with its own record.

A second observed case is marvel's own `finding-marvel-3gz5`. After a macOS
upgrade, remote cluster calls failed with "no route to host" while `nc` and
`ping` to the same hosts worked, and the log pointed at the Local Network
permission. macOS attributed the connection to the responsible app, the
terminal, and not to the `marvel` binary. That finding does not establish that
the upgrade reset the grant (the earlier state was not read), but it shows the
grant holder may not be marvel's signed identity at all, which changes what a
stable marvel signature can promise. It also left open whether the daemon,
which has no responsible terminal, is subject to that permission for its own
outbound connections.

The cause of the corporate firewall prompt is not recorded as a signing
question. Whether that binary was signed, and with what, is part of the
probe.

## Candidate shapes, as questions and not designs

- A stable signed identity across every channel marvel ships through (the
  release archive, the Homebrew formula and the alpha channel). The question
  is whether all of them are signed the same way today.
- A stable helper: a small signed binary that holds the grant, with the
  daemon launched through it, so the part that macOS sees does not change
  from one marvel version to the next. This adds a second thing to ship and
  to keep honest, and the probe should say what it would cost before anyone
  proposes it.
- A pre-upgrade check: before `marvel upgrade --daemon` swaps the binary,
  compare the old and new designated requirement and report whether the
  grants should carry over. This is reading 2 at its weakest: it changes no
  permission, it only tells the operator what to expect.

## Open

- Which permissions marvel meets today, and which of them re-prompt.
- What each one keys on.
- Whether the answer differs between the signed release, a Homebrew install
  and a build from source.
- Whether a stable helper is worth its weight against a stable signing
  identity alone.

The probe brief is `_kos/probes/brief-macos-grants-across-upgrade.md` and the
frontier node is `_kos/nodes/frontier/question-macos-grants-across-upgrade.yaml`.
