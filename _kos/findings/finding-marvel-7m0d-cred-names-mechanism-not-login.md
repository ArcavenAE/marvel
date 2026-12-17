# finding-marvel-7m0d: CRED names how a credential is declared, not which login a seat runs under

**Date:** 2026-12-17
**Confidence:** frontier. Read from code at marvel main 3edda6bb; the vendor behavior is
documented, not observed.
**Placement:** marvel. The subject is marvel's session columns and account key; Claude Code
and codex are objects.
**Source:** an assessment (ask I-1244) with a design party of five panelists over four
rounds; docs/design/service-column.md; ArcavenAE/marvel#1752 (draft) and #1476;
code.claude.com/docs/en/authentication, read 2026-12-17.
**Companion:** finding-marvel-ebff, on codex bearer tokens in role args.

## Why this matters

The SERVICE columns exist to show which login a seat runs under, and CRED reads `ambient` even for
a seat whose role names a non-default login home. An operator reading the column cannot tell a seat
on a login it was given from one that inherited whatever was around.

## How to check

Apply a team with two Claude Code roles that declare no credential helper, one setting
`CLAUDE_CONFIG_DIR` in its env and one not, then run:

```bash
marvel get sessions --columns name,runtime,cred,home,account
```

From the code below, both rows read `ambient` under CRED, while HOME and ACCOUNT tell them apart.

## Why

- CRED prints `BackendCredentialSource`, set once at spawn from the role's declared backend overlay
  only: an AWS credential export helper, an AWS auth refresh pointer, an `AWS_PROFILE` in the
  overlay, or an API key helper. Anything else is `ambient`
  (`internal/api/backend_credential.go:63-76`, `internal/session/manager.go:1581`).
- `CLAUDE_CONFIG_DIR` is not an input. A role that selects its login by naming a home, and declares
  no helper, is `ambient` by the type's own definition (`backend_credential.go:46-50`).
- The cell renders the record faithfully (`cmd/marvel/service.go:99-115`). The gap is in the
  vocabulary, not the display.
- HOME (`service.go:119-132`) prints the home from the recorded account home or the role's
  `CLAUDE_CONFIG_DIR`. A home set in the tmux environment or by a launch wrapper is not recorded,
  and HOME then prints `default-home` (`cmd/marvel/service.go:121-122`, through the home that
  `AccountKeyOf` derives, `internal/api/account.go:70-74`).
- Claude Code's documented precedence ranks `ANTHROPIC_PROFILE`, when set, above the stored login.
  marvel does not read that variable. Settings files can also set these variables, which a probe of
  the tmux environment cannot see.

## A related defect found on the way

Fixed by ArcavenAE/marvel#1756 (39a0b042), which closed ArcavenAE/marvel#1753. The rest of this
section describes 3edda6bb, before that fix.

A declared account's key left the credential source empty
(`internal/api/account_declared.go:51-62` at 3edda6bb), while every spawned seat whose role
declares no source was stamped `ambient` (`internal/session/manager.go:1574-1581`). Account rows join on the whole key as a map key, so all four fields must be equal
(`internal/daemon/account_rows.go:62-99`, maps keyed by `api.AccountKey` at `:68-73`), so a declared account and the seats on its login make two
rows, and readings and failover for the declared account look under a key no seat uses. The test
meant to show the keys agree builds its seat without the stamp
(`internal/api/account_declared_test.go:204-226`). This was read in code and not reproduced on a
cluster.

## What a design party recommended (5 panelists, 4 rounds, no open split)

The operator adopted this plan (option A) on 2026-12-17.

- Keep CRED as the declared mechanism. Add `login-dir` for a role that names a login home and no
  helper, and `ambient:<kind>!login-dir` when an inherited bearer or a named profile outranks that
  home. Make the word in the display only, so the account key and its hashes do not move.
- Rename HOME to AUTHHOME and keep `home` as an accepted alias. Print `?` where marvel cannot see
  where the home came from, rather than a guessed `default-home`.
- Record the home's provenance at spawn by name and path only. Add `ANTHROPIC_PROFILE` to the
  name-only probe.
- Codex prints `?` in CRED until a classifier for its `-c` arguments exists. That classifier waits on
  a custody review, because those arguments are stored and can carry a bearer. The review is
  finding-marvel-ebff; its remedy is ArcavenAE/marvel#1755, with the fix in ArcavenAE/marvel#1757
  (open).
- Keep observed identity out of CRED. The account check proposed in #1752 gets its own column,
  `IDCHECK`, not `ACCOUNT`, which already exists.
- Fix the declared-key join first, on its own. Done in ArcavenAE/marvel#1756.

## Limits

- The per-directory keychain keying that makes a directory select a login is documented, not
  observed on a build here.
- `login-dir` is a declaration. It does not say the login is present or which account it is.
- Every SERVICE cell stays diagnostic. Nothing gates on it.
