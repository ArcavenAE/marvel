# Seat account identity: a positive control on which account a seat runs on

Design note, document first. Nothing here is built.

- **Status:** draft for review.
- **Ask:** the operator's I-1240, through director and the arcaven supervisor.
- **Author:** the arcaven architect seat.
- **Read against:** marvel `origin/main` at `1c4b4d2d` (2026-12-16), Claude Code 2.1.351 on one fleet host.
- **Builds on:** `seat-bootstrap.md` (the login check, and marvel's managed read of `.claude.json`), `native-checks.md` (bounded `claude auth status` reads, `account.*` events), `service-column.md` (the declared `account_label`; section 3.3 deferred a probe), `account-failover-policy.md` (the `accounts` section), finding-025, finding-063 and `finding-marvel-s8ej-usage-read-methods`, ADR-009.

## 0. Why

Seats meant for one account have run on another, and nothing in marvel said so. On one host every Claude seat uses a single named config directory, and that directory is now signed in to the Enterprise account, the same account as the host's ambient login. Seats intended for a Max subscription ran on Enterprise. marvel shows the same values (`backend_credential_source` `ambient`, `ambient_bearer` `none`) for every seat either way, because it keys an account by the path that names the login (`AccountKeyOf`) and never by the account behind it.

The operator, verbatim (I-1240): "this is a problem we have seen before and is something we need to get fixed. somehow the seat got a slash-login and reverted or something like that. and we looked at ways to detect this condition. we need better positive control to make sure an account named and intended to be a thing is that thing and these trapdoors to ambiant accounts or flip flops are not in play".

The cost is real and silent: a different account has different limits, a different context window for the same model name (section 2.3), different data handling, and different model access. A seat that runs on the wrong account still reads healthy.

## 1. What this note proposes

1. A role names the account it is meant to run on, by stable provider ids, not by a directory name (section 4).
2. marvel compares the account the harness reports for the seat's login against that name: before it casts the seat, on every health pass, and when the login changes under a running seat (section 5).
3. A mismatch refuses the cast and raises an alarm for a running seat. Anything marvel cannot read counts as a mismatch: the check fails closed (section 6).
4. marvel reads no token. It reads the harness's own record of the provider's answer, which it already opens for trust management, and keeps four fields of it (section 3, section 8).

## 2. Premises checked

| Premise | Check | Result |
|---|---|---|
| marvel keys an account by path, not by account | read `internal/api/account.go` (`AccountKeyOf`) and `account_declared.go` | yes. `AccountKey{Harness, Backend, CredentialSource, ConfigHome}`; the comment says it is "derived, not read from the credential". `validateAccounts` says "whether an env value is a real login is not something marvel can see without reading a credential" |
| The session fields cannot tell accounts apart | read `internal/api/types.go` (`BackendCredentialSource`, `AmbientBearer`) | both describe how the pane authenticates (a source kind, bearer variable names), not whose account it is |
| `claude auth status` asks the provider | `service-column.md` section 1.1 (measured, 2.1.318) | **no.** No network under a localhost-only profile, same answer. Its `loggedIn` depends on a keychain read: with `/usr/bin/security` denied it reports `loggedIn: false`. It prints `email`, `orgId`, `orgName`, `subscriptionType` and no account id. Which store the organization and email come from (the keychain item or the `.claude.json` record) is not measured and the minified binary text does not show it (probe P5) |
| Claude Code records the provider's profile answer | text search of the 2.1.351 binary for `oauth/profile` | yes. "Failed to fetch oauth profile from OAuth token: /api/oauth/profile", and the stored record `oauthAccount` carries `profileFetchedAt` beside it, with messages "profile re-read confirms the stored login plan" |
| What that record holds | key names only, from one seat's own config directory (no values printed) | `accountUuid`, `organizationUuid`, `organizationType`, `organizationRole`, `planDisplayName`, `profileFetchedAt`, plus personal fields (`emailAddress`, `displayName`, `fullName`, `organizationName`) and others |
| A seat start refetches the profile | that seat's spawn line against the directory's `profileFetchedAt` | **no.** The seat was cast at 2026-12-16T15:30Z; the directory's stamp read 2026-12-15T23:07Z. The record is the provider's answer as of its stamp, which can be older than the seat |
| Claude Code can enforce an organization itself | text search of the binary for `forceLoginOrgUUID` | yes, with limits. It holds an organization UUID or a list, and messages read "Your authentication token belongs to organization ... permitted organization" and "oauth_organization_mismatch". The binary's help text describes these keys as set in the machine's managed settings (MDM or the managed-settings file); whether a user or a `--settings` value is honored is not settled by the text (probe P2) |
| A directory name is an account | the three host inventories (section 10) | **no.** One name means a Max account on one host and is unused and signed out on another; one Enterprise organization holds two different users across hosts |

Every binary check above reads code text, not a credential. Nothing here ran a login, a logout, or a network call with a credential.

## 3. The first question: what can report the account behind the credential

The ask: a positive control asks the provider who owns the credential the seat actually uses, and marvel must not hold or read that credential (SOUL section 3, ADR-009). The candidates:

| Source | Who asked the provider | Names the account | Freshness | marvel reads a token | Verdict |
|---|---|---|---|---|---|
| `oauthAccount` in the seat's `.claude.json` | the harness, with the seat's own token, at `/api/oauth/profile` | yes: account and organization UUIDs, organization type | as of `profileFetchedAt`; not refetched at every start (section 2) | no; marvel already opens this file to manage trust (`seat-bootstrap.md` section 5a) | **the primary signal**, with a freshness rule (5.4) |
| `claude auth status --json` | nobody; a local read. `loggedIn` needs the keychain item; the source of `orgId` is unmeasured (P5) | organization id, no account id | the keychain item's state now; `orgId` possibly the same record as above | no, but it makes the harness read the keychain per call | secondary: confirms the keychain still holds a login. It is an independent check of the organization only if P5 shows `orgId` does not come from the record |
| `forceLoginOrgUUID` / `forceLoginMethod` | the harness, which compares the token's organization with the list | organization only | at login, and possibly at start (probe P2) | no | a host-wide guard, not per seat (section 3.2) |
| OpenTelemetry attributes (`user.account_uuid`, `organization.id`) | believed to be the same cached record | yes | same cache | no | adds nothing the record does not have; not used |
| The model banner, for example "(1M context)" | the provider's entitlements, shown by the harness | no, but it differs by account type (director friction note, ud4ti) | live | no | a cheap cross-check of the account type, never proof |
| `get_usage` control reply (finding-marvel-s8ej, method b) | the provider, with the seat's token | no | live | no | no identity in it; not used |

### 3.1 The answer, with its limit

No read open to marvel asks the provider at the moment of the check. The best positive evidence is the harness's own record of the provider's answer: Claude Code fetched it with the token in that directory, and stamped when. So the control is:

> the account the provider reported for this directory's credential, at a time no older than the seat's login and no older than a stated bound, is the account the manifest names.

Two gaps follow, and each has its own guard:

- **The record can lag the credential.** A credential that changed without the harness refetching would leave a stale record. Section 5.4 refuses a record older than the last observed login and shows its age, and section 5.3 watches for the change itself. Probe P1 measures when Claude Code refetches (at login, at token refresh, or on a timer).
- **The harness writes the record, so marvel trusts the harness.** That is the same trust marvel already places in `claude auth status`. `auth status` adds one thing for certain: its `loggedIn` reads the keychain item now, so a directory whose record survives a lost or removed login is caught. Its organization is a second path only if it comes from somewhere other than the record, which is not measured (probe P5). Until P5 reports, the note claims the `auth status` check catches a lost login and a disagreement when there is one, and does not claim it is independent of the record.

### 3.2 What `forceLoginOrgUUID` can and cannot do

If Claude Code honors it only from a machine's managed settings, which is how its help text describes it, it is one value or list per host. On a host that runs Max seats and Enterprise seats on purpose, a list of both organizations stops a fall to a third organization. It cannot stop the swap that happened: Max to Enterprise inside one directory, both on the list. It also cannot tell two users of one organization apart. It is worth having as a floor on a host whose seats share one organization. It does not replace the per-seat check. Probe P2 measures whether it is honored from a per-seat `--settings` file, which marvel already projects; if it is, it becomes a per-seat guard enforced by the harness against the provider, which is stronger than anything in section 5, and this note should be revised around it.

## 4. What the manifest names

### 4.1 The fields

On a declared account (`account-failover-policy.md` section 2), an optional `expect` block:

```yaml
accounts:
  - name: max-primary
    harness: claude
    env:
      CLAUDE_CONFIG_DIR: /path/to/a/login
    expect:
      account_uuid: <account-uuid>          # who; required when expect is present
      organization_uuid: <organization-uuid> # which organization
      organization_type: claude_max          # the provider's type word, compared as written
  - name: enterprise
    harness: claude
    expect:
      account_uuid: <account-uuid>
      organization_uuid: <organization-uuid>
      organization_type: claude_enterprise
```

A role names its account with `account: <name>` on its runtime, and gets that account's `env`. A team may set a default. A role that names no account keeps today's behavior and is shown as `undeclared` (6.1), never as matched.

- **Compared:** the full UUIDs, exactly. A directory name, a label or a plan's display name is never compared.
- **Shown:** the first 8 characters of each UUID and the type word, as the inventories already do. The full values stay in the manifest and the daemon's store.
- **Ambient on purpose is an account too.** A role that runs on the default login on purpose (the arcaven-ent and mythos teams, by I-555 and I-793) names an account with no `env` and an `expect` block. "Ambient" then means "the account the manifest says the default login is", and a default login that changes is a mismatch like any other.

### 4.2 Where the values may be written

The values are identity, not bearer material: no one can authenticate with an account UUID. They are still private (they tie a host to a person and an organization), so:

- the manifests that carry them live in a private repository, as the fleet's team files already do;
- marvel's public docs, tests and fixtures use placeholders and invented UUIDs only;
- events, logs and `get` output carry the 8-character prefixes and the type word, never an email, a name or an organization name.

## 5. The checks

Each check reads the same four fields: `accountUuid`, `organizationUuid`, `organizationType` and `profileFetchedAt` from `oauthAccount` in the file the seat's harness uses (`$CLAUDE_CONFIG_DIR/.claude.json`, else the daemon user's `.claude.json`, the rule in `seat-bootstrap.md` section 5). It decodes into a struct of exactly those four; nothing else from the file is kept (section 8).

### 5.1 At cast

After the existing login check (`seat-bootstrap.md`, "The login check") and before launch:

1. Read the four fields. A missing file, a missing `oauthAccount`, or an empty UUID is `unreadable`.
2. Compare with the role's declared `expect`. Any difference is `mismatch`.
3. Apply the freshness rule (5.4). A record older than the last login marvel observed for the directory is `stale`. A record that is only old is `aged`: the cast proceeds and the age is shown.
4. Run `claude auth status --json` as `native-checks.md` section 2.1 runs it, and keep only `loggedIn` and `orgId`. `loggedIn: false` is `unreadable`. An `orgId` that differs from the record's `organizationUuid` is `mismatch`. An equal `orgId` adds no proof until probe P5 shows its source (3.1).
5. Anything but `match` refuses the cast with the reason word, like a refused trust step, and emits `account.identity-refused`.

### 5.2 On every health pass

For every live seat with a declared account, re-read the four fields (a file read, no harness call). Record the result on the session. On a change from `match`, emit `account.identity-mismatch` once (section 6). The `auth status` cross-check runs on the login-expiry schedule (`native-checks.md` 2.3), not every pass, because each call makes the harness read the keychain.

### 5.3 After a login inside a running seat

A `/login` inside a seat writes a new `oauthAccount` and moves `profileFetchedAt` (probe P3 confirms). The health pass sees both: a moved stamp is a login event, recorded as `account.login-observed` with the before and after prefixes whether or not the account changed, so a flip and a flip back both leave a record. Every seat on the same directory shares the change, so the event names the directory's account key and every live seat on it.

The director friction note of 2026-10-31 adds a requirement: a restored login is not a working seat. After a login event, the seat's next turn must make progress within a bound (proposed 10 minutes: a context or transcript change, which the watchdog already reads). If it does not, emit `account.login-no-progress`.

### 5.4 Freshness

A seat start does not refetch the profile (section 2), and nothing marvel does can make the harness refetch it. So an age bound that refuses a cast would refuse every cast on a directory no seat has used for a day, until a person signs in again: a deadlock of the check's own making. The rule therefore refuses on order, not on age:

- **`stale`, refused at cast:** `profileFetchedAt` is older than the last login event marvel observed for the directory (5.3). The record then describes a login that has since been replaced. In practice a `/login` refetches the profile (probe P3 confirms), so this case means the record and the login disagree, which is a mismatch in all but name.
- **`aged`, never refused:** the stamp is older than a display bound (proposed 24 hours) but newer than any observed login. The cast proceeds and the age is shown in the state, the column and `doctor`. For a running seat it is a warning.

Why order is enough for the trapdoors this note targets: each one (a `/login` to another account, a re-login inside the directory, a flip back) is a sign-in through Claude Code, and a sign-in fetches the profile and moves the stamp. A change that does not move the stamp would need the credential replaced outside Claude Code's own login, which no incident so far shows; the `auth status` `loggedIn` read (5.1) still catches a removed credential. What order does not cover is the first read on a host: marvel has observed no login yet, so the first record is taken as the baseline and shown with its age. Probe P1 says when the harness refetches on its own; if it refetches on a schedule, the display bound follows that schedule.

The other two choices were weighed. Casting as `unverified` and re-checking after the first turn (option a) does not help, because a turn is not known to refetch the profile either, so the seat could stay unverified for good. Waiting for a refetch marvel can trigger (option c) has no known trigger that is not a login, which marvel never does.

### 5.5 The model string

The director friction note ud4ti: an account move whose acceptance said "models unchanged" held for the model name only, and eight Opus roles lost the 1M context window, because an unpinned Opus role gets 1M on Enterprise and not on Max. Any account check or account move compares the full model string, context window included, before and after. As a cross-check, a seat whose banner shows a context window its declared account type does not get is flagged `type-hint-disagrees`, a warning that never refuses by itself.

## 6. On a mismatch

### 6.1 States

Per seat: `match`, `aged` (a match whose record is older than the display bound), `mismatch`, `stale`, `unreadable`, `undeclared`. Per directory (account key): the same, from the shared record.

| event | severity | when |
|---|---|---|
| `account.identity-refused` | error | a cast refused at 5.1, with the reason word |
| `account.identity-mismatch` | error | a live seat leaves `match`, once per seat per change |
| `account.identity-restored` | info | a seat returns to `match` |
| `account.login-observed` | info | `profileFetchedAt` moved, with before and after prefixes |
| `account.login-no-progress` | warning | no progress within the bound after a login event |

They show in `marvel get sessions` (an opt-in `ACCOUNT` column: `match`, `mismatch max>ent`, `undeclared`), in `marvel doctor`, and in `get vitals` as a threshold row (count of seats not in `match`).

### 6.2 A running seat

Recommended: alarm, keep it running, and refuse any new cast on that directory until it matches again. Stopping a running seat strands its work and its context, and the mismatch is usually a directory problem that a stop does not fix. A role may opt in to `on_mismatch: stop`, which suspends the seat at its next idle point, never mid-turn. Who decides the default is a ruling (section 14, R3). marvel never logs in, logs out or edits a login to repair a mismatch (`native-checks.md` section 1, HH-1).

### 6.3 Fail closed

Each of these is `unreadable` or `mismatch`, never `match`:

- the directory has no `oauthAccount` (signed out; the kinu trapdoor in section 10);
- the file is missing, unreadable, not JSON, or the four fields are absent or empty;
- `CLAUDE_CONFIG_DIR` is set but names a directory that does not exist, so the harness would fall to another login;
- `auth status` and the record name different organizations;
- the role names an account the manifest does not declare (a structural error, refused at `apply`).

## 7. The trapdoors, one by one

| Trapdoor | How it shows |
|---|---|
| A `/login` inside a seat that signs the directory in to another account | `profileFetchedAt` moves (5.3); the account prefix changes; every seat on the directory goes to `mismatch` |
| The flip back | a second `account.login-observed`; history keeps both |
| A fall to the ambient login (no `CLAUDE_CONFIG_DIR`, or a wrong one) | the harness reads the default `.claude.json`, whose account is not the declared one; refused at cast |
| A directory signed in to another account before the seat started | refused at cast |
| A directory that is not signed in | `unreadable`, refused |
| An inherited bearer variable (`ambient_bearer` not `none`) | out of scope for the record, which describes the OAuth login only; such a seat is `unreadable` for identity unless the role declares that source (section 13) |

## 8. Custody

- marvel reads no token. On macOS the token is in the keychain, which marvel never opens; on a host where the harness keeps a credentials file, marvel does not open that file either.
- `.claude.json` holds no bearer material on these hosts. marvel already reads and writes keys in it for trust (`seat-bootstrap.md` section 5a). This note reads four more keys.
- The decode keeps four fields; the raw bytes and the personal fields are dropped before anything is stored, the same discipline `native-checks.md` section 2.1 uses for `auth status`.
- The ids are identity, not authority: holding them lets no one act at the provider. They are not third-party bearer material under ADR-009's audience test, so the custody rule is not engaged. Their privacy is handled by section 4.2.

## 9. Measuring per host

Read-only, by a seat or the operator, for each directory a seat uses and for the default login:

1. Print, per directory: whether `oauthAccount` is present, `organizationType`, the 8-character prefixes of the two UUIDs, and `profileFetchedAt` as UTC. Never the email, names or full ids in a shared record.
2. From `marvel get sessions -o json`, list each live seat's `CLAUDE_CONFIG_DIR` as written (empty means the default login).
3. Join the two, and compare with what each team file says the seat should run on.
4. For any directory whose stamp is older than its seats, say so: the record predates them.

No login, logout or config write is part of it.

## 10. The three hosts as test cases

All values are prefixes kept in the private inventory; this note names only types.

| Host | Directories in use | Default login | The case it tests |
|---|---|---|---|
| kinu | one named directory, Max; all 12 seats on it by manifest | Enterprise | `match` for every seat once declared. A second named directory exists, never signed in: a role pointed there must be refused as `unreadable`, never run on whatever the harness falls to |
| mokuzai | one named directory, Max (10 seats); the default login, Enterprise (9 seats, two teams on purpose by I-555 and I-793) | Enterprise, a different user from kinu's in the same organization | two declared accounts side by side, both `match`. A tracked team file says the default login while its live seats use the named directory: an `apply` with declared accounts surfaces that disagreement instead of hiding it. Same organization, different users: the organization UUID alone cannot tell them apart, the account UUID can |
| corporate | one named directory for all 31 seats, now Enterprise, the same account as the default login | Enterprise | the regression case. Seats declared for Max are `mismatch` today and every new cast is refused until the directory is signed back in by a person. A study seat (I-1238) and the Mythos seats that are meant for Enterprise declare the Enterprise account and stay `match`. The fix is that each role names its account, not that one account is forced |

## 11. Positive and negative cases for the build

Positive (must read `match`): a declared Max role on a Max directory with a fresh stamp; a declared Enterprise role on the default login with a fresh stamp; two roles on two accounts on one host.

Negative (must not read `match`, each with its reason word):

- declared Max, directory Enterprise (`mismatch`);
- declared Enterprise, default login Enterprise of another user in the same organization (`mismatch` on account, though the organization matches);
- directory with no `oauthAccount` (`unreadable`);
- `CLAUDE_CONFIG_DIR` naming a missing directory (`unreadable`);
- `profileFetchedAt` older than the last observed login at cast (`stale`, refused);
- `profileFetchedAt` older than the display bound with no later login (`aged`, cast proceeds, age shown);
- the record present but `auth status` reporting `loggedIn: false` (`unreadable`);
- the record and `auth status` naming different organizations (`mismatch`);
- `profileFetchedAt` moved between two passes with the same account (`login-observed`, still `match`);
- moved to another account and back (two `login-observed`, one `mismatch`, one `restored`);
- a role with no declared account (`undeclared`, never counted as `match`);
- a fixture holding the personal fields: the stored session record and every event contain none of them.

Fixtures use invented UUIDs only.

## 12. How the corporate drift happened

What the evidence supports, from the supervisor's corporate inventory:

- The named directory was a Max login on 2026-11-20: an operator ruling that day, recorded in a team file comment, moved one seat off that directory and onto the Enterprise default login, which only makes sense if the directory was Max then.
- Today it holds the Enterprise account, the same as the default login. So a sign-in inside that directory happened after 2026-11-20.
- The likely mechanism is the one in the director friction note of 2026-10-31: seats lost their login, a person ran `/login` inside one, and the browser completed the sign-in with the Enterprise account the browser was already signed in to. A `/login` inside a seat writes the directory every seat on that host shares.

The date is unknown. File times do not date it, because every running session rewrites `.claude.json`, and the transcripts read so far hold no `/login`. What would have recorded it: the `login-observed` event and per-pass history this note proposes; a search of every seat transcript under the host's transcript roots for a `/login` command since 2026-11-20 (not yet run across all roots); or the provider's own sign-in history for the account, which only its owner can read.

## 13. Not in this note

- **Correcting the tracked team file on mokuzai that disagrees with its seats (section 10).** It says the seats use the default login; the live seats use the named directory, and director says the live state is intended. That file is in the private orchestrator repository, not marvel, so the correction cannot ride in a marvel PR; it needs its own change there, by the seat that owns team files.
- **Seats on an inherited bearer variable or a non-OAuth backend** (Bedrock, an API key helper). The record describes the OAuth login only; those need their own identity read.
- **Codex and other harnesses.** The same shape applies where a harness records a provider-fetched profile; none is designed here.
- **Repairing a login.** marvel reports and refuses; a person signs in.

## 14. Rulings for the operator

Each carries the author's recommended default. Each recommendation is valid until 2026-12-31; the arcaven architect seat re-checks it then.

- **R1. The primary signal.** Use the harness's recorded profile (`oauthAccount`, four fields) as the account control, with the `auth status` read as a check that the keychain still holds a login, and as a second organization path only if probe P5 shows it is one. Recommended: yes. Alternative: wait for probe P2 and rely on the harness's own organization enforcement where it can be per seat.
- **R2. What a role names.** Account UUID, organization UUID and organization type, compared exactly, written only in private manifests. Recommended: yes. Alternative: organization only (weaker: cannot tell two users of one organization apart, as on mokuzai and kinu).
- **R3. A running seat on a mismatch.** Recommended: alarm, keep running, refuse new casts on that directory; `stop` as a per-role opt-in. Alternative: stop by default.
- **R4. Freshness.** Recommended: refuse a cast only when the record is older than the last login marvel observed for the directory (`stale`); show a record older than 24 hours with no later login as `aged`, never refused (5.4). Alternative: refuse on age alone, which deadlocks a quiet directory until a person signs in. Revisit after probe P1.
- **R5. Undeclared roles.** Recommended: shown as `undeclared`, never refused, for one release; then `apply` warns on any claude role with no declared account. Alternative: refuse undeclared roles at once.
- **R6. A host-wide `forceLoginOrgUUID` list as a floor.** It is a managed-settings write on each host, the operator's act. Recommended: not now; decide after probe P2.

## 15. Probes before the build

Each is read-only or operator-run, and none is run by this note.

- **P1. When the profile is refetched.** Record `profileFetchedAt` per directory hourly for two days alongside the login-expiry reads, and note token refreshes. Decides R4.
- **P2. `forceLoginOrgUUID` per seat.** In a scratch directory, operator-run: does a value in a `--settings` file change anything, and does the harness refuse at start (not only at login) a token of another organization? Decides R6 and possibly R1.
- **P3. A `/login` inside a seat.** Operator-run in a scratch directory: does `oauthAccount` and `profileFetchedAt` change at once, and does another seat on the same directory see the change at its next turn?
- **P4. Cost.** The health-pass read is one small file read per directory; measure it on the busiest host (31 seats on one directory) to confirm it stays one read per directory per pass.
- **P5. Where `auth status` takes the organization from.** Operator-run in a scratch config directory the operator signs in to for the probe (a copy of a signed-in directory is not signed in, finding-063): change `organizationUuid` in that directory's `.claude.json` record only, run `claude auth status --json` there, and see whether `orgId` follows the edit (it reads the record) or not (it reads the credential). Decides whether 5.1 step 4 is an independent check. It writes only the probe's own directory, never a seat's.
