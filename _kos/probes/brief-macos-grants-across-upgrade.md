# Probe brief: does a macOS permission marvel needs survive a marvel upgrade, and what does macOS key it to?

**Status:** DRAFT 2026-12-15, not filed, not run.
**Origin:** operator ask I-1175, relayed by director. Idea: `_kos/ideas/macos-grants-that-survive-an-upgrade.md`. Node: `_kos/nodes/frontier/question-macos-grants-across-upgrade.yaml`.
**Question asked:** could marvel install or manage a macOS system permission so that an upgrade does not trigger a re-approval when the permission has not changed?
**Medium:** reading this repository and Apple's documentation; read-only `codesign`, `spctl` and `shasum` calls on a host, by the operator, from one script; one observed upgrade. No seat runs anything at a host. No TCC database read or write.
**bd:** none filed.

## Evidence grades

- **READ:** read in this repository at the cited path.
- **DOCUMENTED:** stated in Apple's documentation or a public issue and not run here. The grade is a reminder to check, not a claim.
- **HYPOTHESIS:** neither. Stated to be tested.

## 1. Question

Which macOS permissions does marvel meet today, which of them ask the operator again after an upgrade, what does each key its grant to, and can marvel tell, before it swaps its binary, that the grant will carry over?

## 2. Hypotheses

H1. A grant keyed to the code-signing designated requirement (identifier plus certificate chain) survives an upgrade between two builds signed by the same Developer ID identity. A grant keyed to the code hash or the path does not. [HYPOTHESIS, DOCUMENTED in general terms]

H2. The release archive is signed with a stable identity and so should carry grants over, while a Homebrew channel build, an alpha build or a source build may not be signed the same way, and would re-prompt on every version. [HYPOTHESIS; the signing job runs only when `SIGNING_ENABLED` is `true`, READ at `.github/workflows/release.yml` line 47]

H3. The macOS application firewall, TCC and launch-time approval are three records with three keys, so "the permission has not changed" is a per-mechanism question and not one question. [HYPOTHESIS]

H3a. For a client run from a terminal, the Local Network grant belongs to the responsible app (the terminal), so a marvel signature changes nothing for it. For the daemon, which has no terminal, the holder is unknown. [HYPOTHESIS, from `finding-marvel-3gz5`]

H4. If H1 holds, marvel can compare the designated requirement of the running binary with that of the incoming one before the swap and report "grants should carry over" or "expect a prompt". This is detection and a message; marvel writes no grant. [HYPOTHESIS]

## 3. Already built, designed or ruled

| Item | State | Evidence |
|---|---|---|
| Darwin release binaries signed with a Developer ID identity, identifier `com.arcavenae.marvel`, hardened runtime, timestamp; app bundle signed the same way; notarized | built, gated on `SIGNING_ENABLED` | READ `.github/workflows/release.yml`, job `sign-release`, the `codesign --force --options runtime --sign ... --identifier "com.arcavenae.marvel" --timestamp` lines |
| Protected-folder prompt charged to the marvel daemon | observed, and handled by a deny block | aae-orc I-703; marvel#1574 section 13 (the tcc deny block, `tools/sandbox/tcc-deny-block.sh` in aae-orc) |
| Local Network permission blocking remote cluster calls after an OS upgrade; macOS attributed the connection to the terminal (the responsible app), not to `marvel`; `nc` and `ping` succeeded | observed once; whether the upgrade reset the grant is inferred, and the daemon's own outbound case is untested | READ `_kos/findings/finding-marvel-3gz5-macos-local-network-permission-blocks-remote-cluster.md`, sections "Reading" and "Limits" |
| Incoming connections held for a new marvel binary until the operator allowed it in the application firewall | observed once, cause found by director | aae-orc ask 01M9KEGZPE1KKMPTMW1RSS5VTY (cancelled when the cause was found) |
| Seats install no launchd agent, login item or cron entry | ruled | aae-orc `.claude/rules/no-launchd-or-cron.md` |
| Upgrade path: `marvel upgrade`, `marvel daemon reexec` (re-exec at its own path) | built | READ `CLAUDE.md` CLI section; study `_kos/probes/brief-marvel-upgrade-intelligence.md` |
| Which install channels ship a signed binary | not read | to measure (step A2) |

## 4. Fixed limits

- No TCC database edit. A grant a program could write for itself would not be a consent.
- No launchd agent, login item or cron entry from a seat. Where the answer needs one, that is a request to the operator, not a step.
- No code, manifest or workflow change in this probe. The output is a finding and, if H4 holds, a design question.
- A seat runs nothing at a host. Every host step below is one script for the operator.

## 5. Method

### Part A: read, then measure signing identity (no prompt needed)

A1. List the permissions marvel meets. Read the repository for each mechanism: TCC classes reached by the daemon or by a seat (protected folders, Automation, Full Disk Access, Local Network), the application firewall (incoming connections to the daemon's listener), and launch-time approval (how the daemon is started on a host). Record each as READ with the path, or "not found".

A2. For each install channel marvel ships through (release archive, Homebrew formula, alpha channel, source build), read where the binary comes from and whether the signing job covers it. Record signed or unsigned per channel, from the workflow and the formula, then confirm at the host in step B.

A3. Read Apple's documentation for what each mechanism keys a grant to. Record the quotation and the page, graded DOCUMENTED.

### Part B: the at-host measurement (one script, written here as a proposal, never run by a seat)

One script, read only. It does not change a permission, does not run `marvel upgrade`, and reads no TCC database. The operator would keep it under `~/operator-steps` with its path and sha256, per the operator's at-host script convention, and run it once on one host that has two marvel builds installed side by side or kept from a past upgrade.

```sh
#!/bin/bash
set -euo pipefail
# Proposal only. Read-only: prints signing facts for each marvel binary named on the command line.
for bin in "$@"; do
  [[ -f "$bin" ]] || { echo "missing: $bin"; exit 1; }
  echo "== $bin"
  echo "sha256: $(shasum -a 256 "$bin" | cut -d' ' -f1)"
  codesign -dvv "$bin" 2>&1 | grep -E '^(Identifier|Authority|TeamIdentifier|Signature|CodeDirectory)' || echo "codesign: no signature"
  echo "designated requirement:"
  codesign -d -r- "$bin" 2>&1 | grep 'designated =>' | sed 's/^/  /' || echo "  no designated requirement"
  spctl --assess --type execute -vv "$bin" 2>&1 | sed 's/^/  spctl: /' || true
done
```

Run it on, at least: the currently installed binary, and the build installed before it (or a kept archive of the previous release), and one Homebrew-channel build if it differs. The output answers H2 and gives the inputs to H1: same identifier and same certificate chain on both builds, or not.

### Part C: one observed upgrade (the operator's eyes, no script)

On a host where marvel already holds the grants it needs, the operator upgrades once by the usual route and writes down, for each mechanism in A1, whether a prompt appeared. The observation is a yes or a no per mechanism, with the two version numbers and the channel. If no prompt appears for a mechanism whose binary signature is unchanged between the two builds (Part B), H1 holds for that mechanism. If a prompt appears with an unchanged designated requirement, the key is something else (hash or path) and the finding says so.

### Part D: only if H1 holds, a design question

Whether marvel should compare designated requirements before the swap and say so (H4), and whether a stable signed helper is worth adding. The probe stops at the question. The cost of a helper (a second signed artifact in the release, a launch path that goes through it) is stated in the finding and not weighed here.

## 6. What would change the plan

- Part B shows the Homebrew or alpha builds are unsigned or ad-hoc signed: the likely fix is in the release pipeline and not in marvel's runtime. The finding says so and the question narrows to "sign every channel the same way".
- Part C shows the firewall re-prompts for a build whose designated requirement did not change: the firewall keys to something macOS does not expose, and H4 would have nothing to compare. The finding records it.
- Both parts agree with H1: H4 becomes the design question.

## 7. Output

A finding in `_kos/findings/` (id minted with `kos id finding`), with the Part B output and the Part C table, and the node updated: promoted if the answer is clear, or revised if it split by mechanism.

## 8. Not decided here

The answer to the question; any change to signing, the release workflow, the formula or the daemon launch path; whether the operator runs Part B or Part C.
