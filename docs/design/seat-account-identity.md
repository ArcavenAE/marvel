# Seat account identity: checking which account a seat runs on

Design note, document first. Nothing here is built.

- **Status:** draft for review.
- **Read against:** marvel `origin/main` at `1c4b4d2d` (2026-12-16), Claude Code 2.1.351 on one host.
- **Builds on:** `seat-bootstrap.md` (the login check, and marvel's managed read of `.claude.json`), `native-checks.md` (bounded `claude auth status` reads, `account.*` events), `service-column.md` (the declared `account_label`; section 3.3 deferred a probe), `account-failover-policy.md` (the `accounts` section), finding-025, finding-063, `finding-marvel-s8ej-usage-read-methods`, ADR-009.

## 0. Why

A seat can run on an account other than the one its operator intended, and marvel cannot tell. marvel keys an account by the path that names the login (`AccountKeyOf`), never by the account behind it, and its session fields (`backend_credential_source`, `ambient_bearer`) read the same whichever account a directory is signed in to. A directory meant for a Max subscription that has been signed in to an Enterprise account, or a seat that falls back to the default login, still reads healthy.

The difference matters: accounts differ in limits, in the context window given for the same model name (section 5.5), in data handling and in model access. The operator asked for a control that makes sure an account named and intended to be a given account is that account, with no silent fall to the default login and no switch and switch back left unrecorded.

## 1. What this note proposes, and what it does not claim

1. A role names the account it is meant to run on, by stable provider ids, not by a directory name (section 4).
2. marvel compares that against what it can learn about the seat's login: before it casts the seat, on every health pass, and when the login changes under a running seat (section 5).
3. A mismatch refuses the cast and raises an alarm for a running seat. Anything marvel cannot read counts against the seat: the check fails closed (section 6).
4. marvel reads no token (section 8).

What it does not claim: no read open to marvel asks the provider "whose account is this credential" at the moment of a check. The account-level evidence is the harness's own cached record of the provider's answer. A live, credential-bound signal exists for the account type only. Section 7 lists the cases that are not caught.

## 2. Premises checked

| Premise | Check | Result |
|---|---|---|
| marvel keys an account by path, not by account | read `internal/api/account.go` (`AccountKeyOf`) and `account_declared.go` | yes. `AccountKey{Harness, Backend, CredentialSource, ConfigHome}`; the comment says it is "derived, not read from the credential". `validateAccounts` says "whether an env value is a real login is not something marvel can see without reading a credential" |
| The session fields cannot tell accounts apart | read `internal/api/types.go` (`BackendCredentialSource`, `AmbientBearer`) | both describe how the pane authenticates (a source kind, bearer variable names), not whose account it is |
| `claude auth status` asks the provider | `service-column.md` section 1.1 (measured, 2.1.318) | **no.** No network under a localhost-only profile, same answer. Its `loggedIn` depends on a keychain read: with `/usr/bin/security` denied it reports `loggedIn: false`. It prints `email`, `orgId`, `orgName`, `subscriptionType` and no account id. Which store the organization, email and subscription type come from (the keychain item or the `.claude.json` record) is not measured (probe P5) |
| Claude Code keeps a record of a provider profile answer | **text search of the 2.1.351 binary only** | the strings "Failed to fetch oauth profile from OAuth token: /api/oauth/profile" and "profile re-read confirms the stored login plan", and the record name `oauthAccount` beside `profileFetchedAt`. The text shows the names, not when a fetch happens or with which token (probes P1, P3) |
| What that record holds | key names only, read from one directory on one host (no values printed) | `accountUuid`, `organizationUuid`, `organizationType`, `organizationRole`, `planDisplayName`, `profileFetchedAt`, plus personal fields (`emailAddress`, `displayName`, `fullName`, `organizationName`) and others |
| A seat start refetches the profile | one seat's spawn time against its directory's `profileFetchedAt`, one host | **no**, in that case: the seat started about 16 hours after the directory's stamp, and the stamp had not moved. The record is the provider's answer as of its stamp, which can be older than the seat |
| Claude Code can enforce an organization itself | **text search of the binary only** | the setting names `forceLoginOrgUUID` and `forceLoginMethod`, and the strings "Your authentication token belongs to organization ... permitted organization" and "oauth_organization_mismatch". The help text describes them as managed-settings keys; whether a per-seat value is honored, and when the check runs, is not shown (probe P2) |
| A usage read is answered for the credential in use | `finding-marvel-s8ej-usage-read-methods`, method (b) | a zero-token `get_usage` control request through the harness. On the hosts measured, an Enterprise login returned a monthly credit figure and no 5h or 7d window; a Max login returned 5h and 7d windows. The reply names `subscription_type` and no account id |
| A directory name identifies an account | three hosts' directory inventories (section 10 uses invented hosts modeled on them) | **no.** One directory name was a Max login on one host and a signed-out directory on another; one Enterprise organization held two different users on two hosts |

Every binary check reads code text, not a credential. Nothing here ran a login, a logout, or a network call with a credential.

## 3. What can report the account behind the credential

marvel must not hold or read the credential (SOUL section 3, ADR-009). The candidates:

| Source | Who asks the provider, and with what | What it names | Freshness | Verdict |
|---|---|---|---|---|
| `oauthAccount` in the seat's `.claude.json` | the harness, per the binary text, with the directory's token at `/api/oauth/profile` | account and organization UUIDs, organization type | as of `profileFetchedAt`; not refetched at a seat start (section 2) | **the account-level signal**, cached. marvel already opens this file to manage trust (`seat-bootstrap.md` section 5a) |
| a `get_usage` read under the seat's directory (finding-marvel-s8ej, method b) | the harness, with the credential in use, at the time of the read | the account **type**, by the shape of the reply; no account id | live | **the credential-bound signal**, type only |
| `claude auth status --json` | nobody; a local read | organization id and subscription type, source unmeasured (P5); `loggedIn` from the keychain | the keychain item's state now | confirms the keychain still holds a login; a second path for organization and type only if P5 shows they come from the credential |
| `forceLoginOrgUUID` / `forceLoginMethod` | the harness, per the binary text, comparing the token's organization with a list | organization only | at login, possibly at start (P2) | a host-wide guard, not per seat (3.2) |
| OpenTelemetry attributes (`user.account_uuid`, `organization.id`) | believed to come from the same cached record | account and organization | same cache | adds nothing; not used |
| the model banner, for example "(1M context)" | the harness, from the account's entitlements | nothing directly; it differs by account type | live | a cross-check of the type, never proof |

### 3.1 The answer, and its limit

No read open to marvel names the account behind the credential at the moment of the check. The control this note can offer is two signals, each with a stated reach:

- **Account level, cached:** the record names the account the provider reported for this directory's credential at `profileFetchedAt`. It catches every account change that goes through a sign-in in that directory, if a sign-in refetches the profile there (probe P3 is to confirm). It cannot see a credential that changed without a fetch (7.2).
- **Type level, live:** a `get_usage` read is answered for the credential in use now, so a Max credential where an Enterprise one is declared, or the reverse, shows whatever the record says. It cannot tell two accounts of one type apart.

So the note describes cached identity checking at the account level plus a live check of the account type, not a full positive control. Section 7.2 names what falls between them, and probe P6 asks whether the gap can be closed.

### 3.2 What `forceLoginOrgUUID` can and cannot do

If Claude Code honors it only from a machine's managed settings, which is how its help text describes it, it is one value or list per host. On a host that runs Max seats and Enterprise seats on purpose, a list of both organizations stops a fall to a third organization. It cannot stop a swap between the two listed accounts, and it cannot tell two users of one organization apart. It is a floor for a host whose seats share one organization. Probe P2 measures whether it is honored from a per-seat `--settings` file, which marvel already projects; if it is, the harness itself would check the token's organization against the provider for each seat, and this note should be revised around it.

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

A role names its account with `account: <name>` on its runtime and gets that account's `env`. A team may set a default. A role that names no account keeps today's behavior and is shown as `undeclared` (6.1), never as matched.

- **Compared:** the full UUIDs, exactly. A directory name, a label or a plan's display name is never compared.
- **Ambient on purpose is an account too.** A role that runs on the default login on purpose names an account with no `env` and an `expect` block. "Ambient" then means "the account the manifest says the default login is", and a default login that changes is a mismatch like any other.

### 4.2 Where the values may be written

The values are identity, not bearer material: no one can authenticate with an account UUID. They are still private, because they tie a host to a person and an organization, and a short prefix is stable enough to join records. So:

- the manifests that carry them live in a private repository;
- marvel's public docs, tests and fixtures use placeholders and invented UUIDs only, never a real value or a prefix of one;
- marvel's own operator surfaces (`get`, events, `doctor`) may show an 8-character prefix and the type word, never an email, a name or an organization name.

## 5. The checks

Each record read takes four fields: `accountUuid`, `organizationUuid`, `organizationType` and `profileFetchedAt` from `oauthAccount` in the file the seat's harness uses (`$CLAUDE_CONFIG_DIR/.claude.json`, else the daemon user's `.claude.json`, the rule in `seat-bootstrap.md` section 5). It decodes into a struct of exactly those four; nothing else from the file is kept (section 8).

### 5.1 At cast

After the existing login check (`seat-bootstrap.md`, "The login check") and before launch:

1. Read the four fields. A missing file, a missing `oauthAccount`, or an empty UUID is `unreadable`.
2. Compare with the role's declared `expect`. Any difference is `mismatch`.
3. Compare the stamp with the directory's epoch (5.4). A stamp that went backward is `stale`.
4. Run `claude auth status --json` as `native-checks.md` section 2.1 runs it, and keep only `loggedIn`, `orgId` and `subscriptionType`. `loggedIn: false` is `unreadable`. An `orgId` or type that differs from the record is `mismatch`. An equal value adds no proof until probe P5 shows its source: if `auth status` reads the organization from the record, it agrees with the record whatever the credential is, so this step cannot catch a credential of another organization (7.2).
5. Where the directory's last type read (5.2) is older than its bound, the cast does not wait for one; the result is shown as `type-unread` and the next read follows.
6. `match`, `aged`, `baseline` and `type-unread` let the cast proceed, each shown as itself. Anything else refuses the cast with the reason word, like a refused trust step, and emits `account.identity-refused`.

### 5.2 On a schedule

- **Every health pass:** re-read the four fields for every directory a live, declared seat uses (a file read, no harness call). A changed account, organization or type is `mismatch`; a moved stamp is recorded (5.3).
- **On the login-expiry schedule** (`native-checks.md` 2.3): the `auth status` read of 5.1 step 4, because each call makes the harness read the keychain.
- **Hourly, per directory:** one `get_usage` read under that directory, as the zero-token reader of finding-marvel-s8ej runs it, keeping only the reply's shape (which window kinds are present) and `subscription_type`. A shape that belongs to another account type than the declared one is `mismatch` (type). The shapes per type are taken from measurements (finding-marvel-s8ej) and are versioned like the pane patterns; an unknown shape is `type-unread`, never `match`.

### 5.3 After a stamp move or a login

A moved `profileFetchedAt` is recorded as `account.stamp-moved`, with the declared account and whether the new record matches, whether or not the account changed, so a switch and a switch back both leave a record. Every seat on the same directory shares the change, so the event names the directory's account key and every live seat on it.

marvel also looks for a sign-in it can see without the record: a `/login` command in a seat's transcript, which the watchdog's transcript lookup already locates (`findTranscript`, `internal/daemon/watchdog.go`). A transcript `/login` with no moved stamp on that seat's directory raises `account.login-unrecorded`, the case where the sign-in changed a credential the record did not follow (7.2).

A restored login is not a working seat. After a stamp move, each seat on that directory must make progress within a bound (proposed 10 minutes by marvel's clock, timed from when marvel read the moved stamp: a context or transcript change, which the watchdog already reads). If it does not, emit `account.no-progress`. A stamp move is not proof of a sign-in: if the harness also refetches the profile without one (on a token refresh, for one), that refetch arms the same bound, and an idle seat would raise the warning with no login behind it. Probe P1 measures whether such refetches happen; until it reports, `account.no-progress` stays a warning.

### 5.4 The epoch and the clock

- **Which clock each time check uses.** `profileFetchedAt` is milliseconds since the epoch written by the harness into the record. The only time comparison that can refuse is `stale` (refused at cast, `mismatch` for a running seat). It compares one harness stamp with another (the epoch), never a stamp with marvel's own clock, so clock skew cannot make marvel refuse a cast or move a seat to `mismatch`. The `mismatch` and `unreadable` rules compare no time. marvel's own clock is used in these places, and none of them refuses:
  - the age shown for `aged` (below): the stamp against marvel's clock, for display only;
  - the age of a directory's last type read at cast (5.1 step 5): past its bound the cast proceeds and the result is shown as `type-unread`;
  - the progress bound after a stamp move (5.3): a warning, `account.no-progress`;
  - the schedules of the health pass, the login-expiry `auth status` read and the hourly type read (5.2);
  - the first-seen time kept with the epoch (next item): shown, never compared;
  - the time on each event and on the per-pass history (6.1, section 12): recorded, never compared;
  - the per-host measurement of section 9, which compares stamps with seat start times by hand and refuses nothing.
- **The epoch** is, per directory, the newest `profileFetchedAt` marvel has read, persisted in the daemon's store with the marvel time it was first seen. `marvel doctor` shows that time, so an operator can see when marvel first saw the stamp; it is never compared. The epoch survives a daemon restart. On the first read of a directory there is no epoch; the record read becomes it and is shown as `baseline`.
- **`stale`:** the stamp read is older than the epoch: the record went backward (a restored or copied `.claude.json`). Refused at cast, `mismatch` for a running seat. This is all `stale` catches. A credential replaced while the record stands still leaves the stamp equal to the epoch and is not `stale`; section 7.2 says what catches it and what does not.
- **`aged`:** the stamp is older than a display bound (proposed 24 hours by marvel's clock at the time of the read) and equal to the epoch. The cast proceeds and the age is shown. A seat start does not refetch the profile (section 2) and marvel cannot make the harness refetch it, so refusing on age would refuse every cast on a quiet directory until a person signed in again.

### 5.5 The model string

An account move can change a seat's model in ways the model name hides: an unpinned model can get a larger context window on one account type than on another. Any account check or account move compares the full model string, context window included, before and after. As a cross-check, a seat whose banner shows a context window its declared account type does not get is flagged `type-hint-disagrees`, a warning that never refuses by itself.

## 6. On a mismatch

### 6.1 States

Per seat: `match`, `aged`, `baseline`, `mismatch`, `stale`, `unreadable`, `type-unread`, `undeclared`. Per directory (account key): the same, from the shared record and the directory's type read.

| event | severity | when |
|---|---|---|
| `account.identity-refused` | error | a cast refused at 5.1, with the reason word |
| `account.identity-mismatch` | error | a live seat leaves `match`, once per seat per change |
| `account.identity-restored` | info | a seat returns to `match` |
| `account.stamp-moved` | info | `profileFetchedAt` moved |
| `account.login-unrecorded` | warning | a transcript `/login` with no moved stamp (5.3) |
| `account.no-progress` | warning | no progress within the bound after a stamp move |

They show in `marvel get sessions` (an opt-in `ACCOUNT` column: `match`, `mismatch max>ent`, `undeclared`), in `marvel doctor`, and in `get vitals` as a threshold row (count of seats not in `match`).

### 6.2 A running seat

Recommended: alarm, keep it running, and refuse any new cast on that directory until it matches again. Stopping a running seat strands its work and its context, and the mismatch is usually a directory problem that a stop does not fix. A role may opt in to `on_mismatch: stop`, which suspends the seat at its next idle point, never mid-turn. Who decides the default is a ruling (R3). marvel never logs in, logs out or edits a login to repair a mismatch (`native-checks.md` section 1, HH-1).

### 6.3 Fail closed

Each of these refuses a cast and is never `match`:

- the directory has no `oauthAccount` (signed out);
- the file is missing, unreadable or not JSON, or the four fields are absent or empty;
- `CLAUDE_CONFIG_DIR` is set but names a directory that does not exist, so the harness would fall to another login;
- `auth status` reports `loggedIn: false`, or names an organization or type the record does not (a difference refuses; an agreement proves nothing about the credential until P5, see 7.2);
- the role names an account the manifest does not declare (a structural error, refused at `apply`).

## 7. The trapdoors, and what is not caught

### 7.1 Caught

| Case | How it shows |
|---|---|
| A sign-in inside a seat that moves its directory to another account | the stamp moves (5.3, if P3 confirms the refetch); the account in the record changes; every seat on the directory goes to `mismatch` |
| The switch back | a second `account.stamp-moved`; history keeps both |
| A fall to the default login (no `CLAUDE_CONFIG_DIR`, or a wrong one) | the harness reads the default `.claude.json`, whose account is not the declared one; refused at cast |
| A directory signed in to another account before the seat started | refused at cast |
| A directory that is not signed in | `unreadable`, refused |
| A record restored or copied over a newer one | the stamp goes backward: `stale` |
| A credential of another account type behind an unchanged record | the hourly `get_usage` shape (5.2), within the hour |

A credential of another organization of the same type, behind an unchanged record, is not in this table: the `auth status` comparison of 5.1 step 4 catches it only if probe P5 shows that `orgId` comes from the credential (7.2).

### 7.2 Not caught, until a probe says otherwise

- **A credential replaced by another account of the same type, with no profile fetch in that directory.** This holds whether the new account is in the same organization or in another one. The record still names the old account, the stamp does not move, `auth status` still reads logged in, and the `get_usage` shape matches the type. While P5 is unmeasured, `auth status` may take `orgId` from the record, so its organization matches the record even when the new account is in another organization; only if P5 shows the read is bound to the credential does a swap into another organization become `mismatch` at 5.1 step 4. Nothing marvel reads names the new account. A transcript `/login` raises `account.login-unrecorded` (5.3) if the sign-in ran in a seat, but a sign-in outside any seat leaves no trace marvel reads. Probe P6 asks whether any read open to marvel names the account behind the credential; if none does, this stays a documented limit.
- **Two directories that share one keychain item.** If two config directories can resolve to one credential item, a sign-in in directory B changes what directory A authenticates with, while A's record and stamp stand still and A reads `match`. How the 2.1.351 keychain item is keyed has not been checked. Probe P7 measures it. Until it reports, this case is listed here; where B's sign-in ran in a seat, its transcript `/login` raises `account.login-unrecorded` for A only if marvel ties the two directories together, which P7 also decides.
- **An inherited bearer variable** (`ambient_bearer` not `none`). The record describes the OAuth login only; such a seat is `unreadable` for identity unless the role declares that source.

## 8. Custody

- marvel reads no token. On macOS the token is in the keychain, which marvel never opens; on a host where the harness keeps a credentials file, marvel does not open that file either.
- `.claude.json` holds no bearer material on these hosts. marvel already reads and writes keys in it for trust (`seat-bootstrap.md` section 5a). This note reads four more keys.
- The `get_usage` read is the harness using its own credential, as finding-marvel-s8ej's reader does; marvel keeps the reply's shape and type word only.
- Each decode keeps only the named fields; the raw bytes and the personal fields are dropped before anything is stored, the discipline `native-checks.md` section 2.1 uses for `auth status`.
- The ids are identity, not authority: holding them lets no one act at the provider. They are not third-party bearer material under ADR-009's audience test, so the custody rule is not engaged. Their privacy is handled by section 4.2.

## 9. Measuring per host

Read-only, for each directory a seat uses and for the default login:

1. Per directory: whether `oauthAccount` is present, `organizationType`, the two UUIDs compared with the intended account (print equal or not, not the values), and `profileFetchedAt` as UTC. Never the email, names or ids in a shared record.
2. From `marvel get sessions -o json`, each live seat's `CLAUDE_CONFIG_DIR` as written (empty means the default login).
3. Join the two, and compare with what each team file says the seat should run on.
4. For any directory whose stamp is older than its seats, say so: the record predates them.

No login, logout or config write is part of it.

## 10. Test cases: three example hosts

The hosts below are invented examples for test design. Each is modeled on a pattern seen while measuring, and no detail of a real host is kept.

| Host | Directories in use | Default login | The case it tests |
|---|---|---|---|
| A | one named directory, Max, used by every seat | Enterprise | every seat `match` once declared. A second named directory exists that was never signed in: a role pointed there is refused as `unreadable`, never run on whatever the harness falls to |
| B | one named directory, Max; the default login, Enterprise, used on purpose by some teams | Enterprise, a different user from host A's in the same organization | two declared accounts side by side, both `match`. Same organization, different users: the organization UUID alone cannot tell them apart, the account UUID can. A team file that says the default login while its seats use the named directory is surfaced at `apply` |
| C | one named directory used by every seat, now signed in to the same Enterprise account as the default login, though it was meant for Max | Enterprise | the regression. Roles declared for Max are `mismatch` and every new cast is refused until a person signs the directory back in. Roles meant for Enterprise declare the Enterprise account and stay `match`. The fix is that each role names its account, not that one account is forced |

## 11. Positive and negative cases for the build

Positive (must read `match`): a declared Max role on a Max directory; a declared Enterprise role on the default login; two roles on two accounts on one host; a moved stamp with the same account (`stamp-moved`, still `match`).

Negative (must not read `match`, each with its reason word):

- declared Max, directory Enterprise (`mismatch`);
- declared Enterprise, default login Enterprise of another user in the same organization (`mismatch` on account, though the organization matches);
- directory with no `oauthAccount` (`unreadable`);
- `CLAUDE_CONFIG_DIR` naming a missing directory (`unreadable`);
- a stamp older than the directory's persisted epoch (`stale`), including after a daemon restart;
- the record present but `auth status` reporting `loggedIn: false` (`unreadable`);
- the record and `auth status` naming different organizations (`mismatch`);
- a `get_usage` shape of another type than declared, record unchanged (`mismatch`, type);
- an unknown `get_usage` shape (`type-unread`);
- moved to another account and back (two `stamp-moved`, one `mismatch`, one `restored`);
- a transcript `/login` with no moved stamp (`login-unrecorded`);
- a role with no declared account (`undeclared`);
- a fixture holding the personal fields: the stored session record and every event contain none of them.

Separate cases: a stamp older than the display bound and equal to the epoch reads `aged` and the cast proceeds; the first read of a directory reads `baseline`. Fixtures use invented UUIDs only.

## 12. How a shared directory changes account, and what would date it

A named config directory shared by many seats changes account for all of them at once when anyone signs in through it, for example by running `/login` inside one seat after the seats lost their login. A browser that is already signed in to another account can complete that sign-in with the other account, and nothing in the seat says so.

File times do not date such a change, because every running session rewrites `.claude.json`. What dates it: the `account.stamp-moved` event whose record names the new account (the stamp is the harness's time of the profile fetch, which dates a sign-in only if P3 confirms a sign-in refetches it) and the per-pass history this note proposes; a `/login` in a seat transcript; or the provider's own sign-in history for the account, which only its owner can read.

## 13. Not in this note

- **Seats on an inherited bearer variable or a non-OAuth backend** (Bedrock, an API key helper). The record describes the OAuth login only; those need their own identity read.
- **Codex and other harnesses.** The same shape applies where a harness records a provider-fetched profile; none is designed here.
- **Repairing a login.** marvel reports and refuses; a person signs in.

## 14. Rulings for the operator

Each carries the author's recommended default, and each recommendation is valid until 2026-12-31, when the author re-checks it.

- **R1. The signals.** Use the harness's recorded profile as the account-level signal, the hourly `get_usage` shape as the live type-level signal, and the `auth status` read as a check that the keychain still holds a login (and a second organization and type path only if P5 shows it is one). Recommended: yes, described as cached identity plus a live type check, with section 7.2's limits stated. Alternative: wait for P2 and rely on the harness's own organization enforcement where it can be per seat.
- **R2. What a role names.** Account UUID, organization UUID and organization type, compared exactly, written only in private manifests. Recommended: yes. Alternative: organization only, which cannot tell two users of one organization apart.
- **R3. A running seat on a mismatch.** Recommended: alarm, keep running, refuse new casts on that directory; `stop` as a per-role opt-in. Alternative: stop by default.
- **R4. Freshness.** Recommended: refuse only a record whose stamp went backward against the persisted epoch (`stale`); show an old record as `aged`, never refused (5.4). Alternative: refuse on age alone, which refuses every cast on a quiet directory until a person signs in. Revisit after P1.
- **R5. Undeclared roles.** Recommended: shown as `undeclared`, never refused, for one release; then `apply` warns on any claude role with no declared account. Alternative: refuse undeclared roles at once.
- **R6. A host-wide `forceLoginOrgUUID` list as a floor.** It is a managed-settings write on each host, the operator's act. Recommended: not now; decide after P2.

## 15. Probes before the build

None has run. Each is read-only or operator-run in scratch directories.

- **P1. When the profile is refetched.** Record `profileFetchedAt` per directory hourly for two days alongside the login-expiry reads, and note token refreshes. Decides R4's display bound, and whether a stamp moves without a sign-in, which would arm `account.no-progress` with no login behind it (5.3).
- **P2. `forceLoginOrgUUID` per seat.** Operator-run in a scratch directory: does a value in a `--settings` file change anything, and does the harness refuse at start (not only at login) a token of another organization? Decides R6 and possibly R1.
- **P3. A sign-in inside a seat.** Operator-run in a scratch directory: do `oauthAccount` and `profileFetchedAt` change at once, and does another seat on the same directory see the change at its next turn? 5.3 and 7.1 rest on it.
- **P4. Cost.** The health-pass read is one small file read per directory, and the type read one `get_usage` per directory per hour; measure both on the busiest host.
- **P5. Where `auth status` takes the organization and type from.** Operator-run in a scratch config directory the operator signs in to for the probe (a copy of a signed-in directory is not signed in, finding-063): change `organizationUuid` and `organizationType` in that directory's record only, run `claude auth status --json` there, and see whether `orgId` and `subscriptionType` follow the edit (they read the record) or not (they read the credential). Decides whether 5.1 step 4 is an independent check. It writes only the probe's own directory.
- **P6. A read that names the account behind the credential.** Search the harness's documented commands and the binary text for any local command or control request that fetches the profile, or reports the account id, from the credential in use, without marvel touching the token. If one exists, measure it in a scratch directory; if none does, 7.2's first case stays a documented limit.
- **P7. Two directories, one keychain item.** Operator-run in two scratch directories: does a sign-in in one change the credential the other uses, and does the other's record move? Decides whether 7.2's second case exists and how 5.3 ties directories together.
