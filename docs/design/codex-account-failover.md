# Codex account failover: change the login, keep the private home

Design only. Arcaven architect seat, 2026-12-22. Status: draft for the operator. Nothing here is built. Ticket: aae-orc-fzkmh. It extends [account-failover-policy.md](account-failover-policy.md), which stays the design for policies, decisions and moves.

## Why

When an account runs out, marvel's failover design can move a claude role to another login, and refuses every codex role. A codex team then stops until a person moves it. This design lets a policy cover codex roles too, without giving up the private home that keeps each codex seat's state apart, and without marvel holding a login.

## The answer

**The account chooses where the login is linked from. It never sets the seat's `CODEX_HOME`.**

marvel already gives each codex seat a private home and signs it in with one symlink, `auth.json`, that points at the operator's own login file. A move to another account changes what that link points at, at the next spawn. The seat's `CODEX_HOME` stays its private home whichever account is chosen.

No custody change is needed. marvel keeps a path and a link, as it does today, and never opens the login file.

## 1. What marvel does today

Read at `12d8e616`. The rows marked "ran" come from throwaway tests in `internal/session` with made-up login files. No real login file was read.

| fact | how checked |
|---|---|
| A codex seat's private home links `auth.json` from the daemon's `CODEX_HOME`, or `~/.codex` | `Codex.SessionHome`, `internal/runtime/codex.go`; `prepareSessionHome`, `internal/session/manager.go` |
| An account override for codex would move the seat into the account's own directory, off its private home. The link still points at the old login, and marvel records the old account | ran |
| A relaunch into the same private home keeps an existing link, even when the login it should use has changed. The session record then names the new login while the seat uses the old one | ran. A home is named from the seat's name, so a respawn under the same name reuses it. This can happen today, with no failover, if the daemon's `CODEX_HOME` changes in between |
| codex can leave an app-server process running in a seat's home. A restart, shift or respawn does not stop it; only a seat that stops for good has its home considered for reaping, and a home with codex history is kept | `DeleteAndReap` and `daemonsIn`, `internal/session/home_sweep.go` |
| The director MCP entry is read from the same directory as the login. A login directory with no `config.toml` gives a seat with no director server | ran |
| A regular file where the link should be is accepted, with no message | ran. [seat-bootstrap.md](seat-bootstrap.md) already says to refuse it (`link-replaced`); that check is not built |
| A source with no `auth.json` still launches, and the seat stops at sign-in | ran; `TestMissingCredentialDoesNotBlockTheLaunch` pins it |
| With no harness home directory set, a codex seat starts with no private home and no `CODEX_HOME` | ran |
| `CODEX_ACCESS_TOKEN` in a role env or an account env is not refused. The refused list covers `OPENAI_API_KEY` and not this name | ran against the merge function, not a launched seat; codex 0.154.0 contains the name |
| A policy that names a codex role or account is refused at `apply` | `validateFailovers`, `internal/api/failover.go` |
| Nothing outside tests stores an override, so none of the override rows can happen yet | search for `PutFailoverOverride` |
| During a shift, a successor whose spawn is refused leaves the old seat running, and the shift tries again on the next pass | the launching phase, `internal/team/controller.go` |
| `codex login` writes through the link: the link stays a link, and the login file is the same file afterwards | ran on codex 0.154.0 with a dummy key. Token refresh was not measured |

## 2. The design

### 2.1 What the account says

The manifest does not change. A codex account names its login directory with the key it already uses:

```yaml
accounts:
- name: codex-b
  harness: codex
  env:
    CODEX_HOME: /path/to/codex-b-login   # the directory that holds this login
```

For a codex account this value is the **login directory**. It is never copied into a seat's env. `Account.AccountKey` already reads it this way, so readings, views and policies agree on which account a seat is on.

### 2.2 What a launch does

1. **Read the override once,** before the launch is planned. The link, the env and the session record all come from that one read, so they cannot disagree.
2. **Pass the login directory to the adapter.** With an override it is the account's `CODEX_HOME`. Without one it is the daemon's `CODEX_HOME` or `~/.codex`, as today.
3. **Keep the config source apart from the login source.** The director entry is still read from the daemon's codex home. Only `auth.json` follows the account.
4. **Make the link match,** in the private home:

   | what is at `auth.json` | what marvel does |
   |---|---|
   | nothing | clears any leftover codex process (below), whether or not a link can be made. Then makes the link, if the wanted login has an `auth.json` |
   | a link to the wanted login | leaves it alone |
   | a link to another login | clears any leftover codex process (below). Then makes a new link beside the old one and renames it into place. Only marvel's own link is replaced; no login file is touched |
   | anything else | refuses the spawn, names the path, and deletes nothing. This is CX7 and waits for ruling 2. Until it lands, marvel leaves the file alone and launches, as today |

   This holds when the wanted login has no `auth.json` too. A link to another login is still pointed at the wanted one, so the seat stops at sign-in and never keeps the other account. Today's code skips the link before it looks at it in that case. A home with no link gets none, as today.

   **Clearing a leftover codex process.** An app-server left in a reused home may still hold the old login in memory, and the new seat could attach to it. So the old process must be gone before the link changes, not only signalled:

   - marvel finds it the way the home sweep does, from codex's own pid files, and signals only a process it can prove.
   - The sweep counts a process as settled once SIGTERM is sent. That is not enough here. The spawn is held, and each later pass looks again.
   - The process is gone when no recorded pid is still that process and nobody is listening on the control socket, `app-server-control/app-server-control.sock`. Only a missing socket file or a refused connection shows that. marvel then removes the dead socket file, changes the link and launches.
   - A recorded pid that no process has, or that now belongs to a different process, counts as gone, on every platform. A stale pid file never holds a seat.
   - The spawn stays held when a process exists and marvel cannot show whether it is the app-server, when the process does not exit, when marvel cannot read a pid file, or when a connection to the socket succeeds, times out or fails in any other way. marvel sends no SIGKILL.
   - The reason names the process, the pid file or the socket, and says to end that process. It does not use today's advice for an unusable home, "remove or fix the directory", which would be wrong here.
   - The link changes only after the process is gone, so a link that already matches is safe to leave alone, even when the last launch failed after changing it.

5. **Record the login directory** as the session's account home, as today.
6. **Never merge the harness's home variable from an account env.** For codex, the override step drops `CODEX_HOME`. The private home the adapter set stands. This holds even if a later change lets a codex override through some other path.

Claude is unchanged: its account env still goes into the seat's env, because claude has no private home.

A running seat is never relinked. codex holds its tokens in memory, so changing the link under it would leave the record and the seat on different accounts. The move takes effect when the seat is replaced by a shift or relaunched.

Failback and `marvel failover clear` need nothing extra. The next launch asks for a different login, and step 4 makes the link match.

### 2.3 What is refused, and where

**At `apply`, for a policy that covers a codex role.** These replace today's refusal of every codex policy.

| refused | why |
|---|---|
| a listed codex account with no `CODEX_HOME`, or one that is not an absolute path | An account with no path means "whatever the daemon uses", which the account key cannot name. A relative path makes a broken link |
| a listed codex account whose env has any other key | A list of allowed keys is the safe side. codex reads other names that matter here, such as `CODEX_ACCESS_TOKEN` (a literal credential) and `CODEX_SQLITE_HOME` (moves state out of the private home) |
| two listed accounts with the same login directory | The move would change nothing |
| `action: swap-team` | A mirror team's codex seats sign in from the same daemon home, so the swap would not change the account |
| `mode: enabled`, until CX6 lands | Section 5 and ruling 3. `dry-run` is accepted |

**When an override is stored, until CX6 lands,** marvel refuses one that names a codex account. A move to another account stores an override first, by policy or by hand, so `marvel failover move` cannot move a codex seat whichever ticket lands first. The refusal names the probe.

**At spawn, only for a codex seat under an override.** The seat is held and retried, through the refusal marvel already uses for an unusable home. During a shift the old seat keeps running.

| refused | why |
|---|---|
| the login directory has no `auth.json` | Today's launch would go ahead and stop at sign-in. Under a move that ends a working seat for a dead one |
| the link cannot be made or replaced | Today this is a warning. Under a move the seat would run on the wrong account or none |
| there is no private home for the seat, or the launch falls back to the raw command | The seat would run in the shared home, on the daemon's login |
| the account env has any key but `CODEX_HOME` | As at `apply`. An account may have changed since the policy was applied |
| the override names an account that is gone, or is for another harness, or whose `CODEX_HOME` is missing or not absolute | The launch would otherwise use the daemon's login, or a directory that holds no codex login |
| the seat is placed in a container | Only the private home and the working directory are mounted, so the link points at nothing inside |

**At spawn, for every codex seat,** with or without an override:

| refused | why |
|---|---|
| something other than a link at `auth.json` | The `link-replaced` rule from seat-bootstrap.md. A regular file there is a login at rest inside marvel's home |
| `auth.json` is not already a link to the wanted login, and a codex process left in the home is not confirmed gone | The new seat might attach to it and work on the old account |

**`CODEX_ACCESS_TOKEN`, for every role, with or without failover.** A seat with this token in its env could sign in with it, whatever the link says. A check made only under an override would lapse on `clear` or failback. So this design relies on aae-orc-aggye, which adds the name to marvel's refused credentials. It works in two places:

- **At `apply` and `marvel run --env`, it is refused.** Nothing is stored, and the error names the key.
- **At every launch, it is dropped.** A seat stored with the token earlier still starts, without the token, and the daemon logs a warning. The spawn is not held. The seat then signs in with the login its link points to, or stops at sign-in if there is none. The one exception is a role with a backend overlay, which is refused, as it is for the other literal credentials.

So `clear`, failback, a restart and a respawn cannot bring the token back. CX3 depends on that ticket.

**Whenever a seat ends,** marvel makes the same check for something other than a link, and reports it with the event `bootstrap.link-replaced`, naming the path. A seat ends when `ReapDead` finds it exited, or when `Delete` removes it, which shifts, restarts and retirement all use. The check deletes nothing. Today the reap and the home sweep remove a home with no codex history, so both must also keep a home that has something other than a link at `auth.json`. A shift gives the successor a new home, and an old home with codex history is kept, so a check only at spawn would miss a file left in the old one.

An app-server can outlive its seat and could replace the link after that check. So the home sweep's listing, which a person reads with `marvel reap`, also names every home that has something other than a link at `auth.json`. The listing reads the disk, so it still shows the file after the event is gone from memory. seat-bootstrap.md already designs this check; it is not built.

marvel checks that `auth.json` exists and never reads it. It cannot tell a live login from an expired one, or that two directories hold the same account.

## 3. Custody

ADR-009 and SOUL section 3 keep third-party logins out of marvel core at rest. This design stays inside that line:

- marvel stores a path and makes a symlink. The login stays in the operator's file, under their permissions.
- marvel reads the link and checks that its target exists. It never opens the target.
- A login could still come to rest in marvel's home if codex replaced the link with a file, or if a person or another program put one there. marvel reports it when the seat ends, names it in the home sweep's listing, keeps that home, and refuses the next spawn in that home. The file stays until a person removes it.

If codex is ever found to replace the link when it refreshes a token, this design stops working safely and the question goes back to the operator. CX5 measures it.

## 4. Other ways, and why not

| option | why not |
|---|---|
| Put the account env before the adapter's keys | The private home survives, and the account is silently ignored. The policy would report a move that did not happen |
| Point the seat's `CODEX_HOME` at the account's directory | Every seat on that account shares one state directory, which the private home exists to prevent |
| Copy `auth.json` into the private home | marvel would hold a login at rest |
| Run one daemon per codex account | The link then follows the daemon with no code change, but a policy cannot move a team between daemons |

**The strongest case against the recommendation.** `CODEX_HOME` now means two things: a login directory in an account, and a private home in a seat. A new key such as `login_dir` would say what it is. I keep `CODEX_HOME` because declared accounts already use it with this meaning, and the account key is built from it. A new key would need both spellings to be accepted for a time. The docs must say which meaning applies where.

This was designed by one seat with no panel, so no other dissent is recorded.

## 5. Tickets

Flat, in build order. Each is one pull request, with its tests written first. The ids are labels in this note. Two tickets are filed: aae-orc-aggye, and aae-orc-esect for CX1. If ruling 2 is the narrower choice, CX7 refuses only under an override, still reports, and also depends on CX2.

| id | ticket | depends on | red tests |
|---|---|---|---|
| CX1 (aae-orc-esect) | The `auth.json` link follows the login the launch records | none | Relaunch one session record after the daemon's `CODEX_HOME` changes: the link points at the new login (today: the old one). The same relaunch onto a directory with no `auth.json`: the link points at that directory's `auth.json`, which does not exist. The launch fails after the link changed: the retry launches on the new login. With a proven app-server left in the home: it is signalled, and the spawn is held with the link unchanged until it has exited. SIGTERM succeeds but the process stays: still held. The process exits but something still answers on the socket: still held. A connection to the socket times out, or is not permitted: still held, and the socket file is not removed. The reason says to end the process and does not say to remove the directory. Both gone: the dead socket file is removed, the link changes and the seat launches. A process that exists and cannot be proven holds the spawn and is not signalled. No link, and no `auth.json` in the wanted login: a leftover process still holds the spawn. Control: a pid file that names a dead pid does not hold it. Control: with the same login, the link is not remade and no process is signalled |
| CX7 | Something other than a link at `auth.json` is refused at spawn, and reported when a seat ends | CX1, ruling 2 | A regular file there at spawn: refused, and the file's bytes are unchanged. A link replaced by a file while the seat runs, then a shift: the event names the old home's path, the file is unchanged and the successor starts. A seat with such a file and no codex history is retired: the home and the file are still there. A file that replaces the link after the seat has ended: the home sweep's listing names that home. Control: an intact link gives no event and no such line |
| CX2 | An account override picks the login directory; the account's `CODEX_HOME` never reaches the seat's env; the director entry stays with the daemon's home | CX1 | Under an override to `codex-b`: `CODEX_HOME` is the private home, the link points at `codex-b`, the record names `codex-b`, and the director entry is present though `codex-b` has no `config.toml`. After `clear`, the next launch links the daemon's login. Control: a claude override still sets `CLAUDE_CONFIG_DIR` |
| CX3 | The refusals of section 2.3 at `apply`, at spawn and when an override is stored, and codex policies accepted at `apply` in `dry-run` only | CX2, CX7, aae-orc-aggye (refuse `CODEX_ACCESS_TOKEN` everywhere) | One case per row of the first two tables in section 2.3, the account of another harness included. Each `apply` case asserts its own refusal text, since today's blanket refusal would pass a bare check. A refused successor in a shift leaves the old seat running. A good `dry-run` policy parses. Storing an override that names a codex account is refused, with a reason that names the probe, and nothing is stored; a claude override is still stored. The spawn cases need a stored codex override, so their tests lift that refusal. Control, green today: a missing `auth.json` with no override still launches. Control, green once aae-orc-aggye lands: a seat stored with `CODEX_ACCESS_TOKEN` in its role or run env never gets it, under an override, after `clear`, after failback, on a restart or on an ordinary respawn |
| CX4 | Before a move onto a codex account, check that its login file exists | CX3, aae-orc-4kpzt (the `relogin` executor) | The executor's own check, tested below the refusals: an account with no `auth.json` stops the move before any seat is asked for its handoff, and the record says why. With `auth.json` present it passes |
| CX5 | Probe, on a scratch daemon: change the daemon's `CODEX_HOME` to a second login, shift a real codex seat onto it and back, and watch the link through a token refresh | CX1 | Not a unit test, and it needs no failover executor. Pass: no sign-in prompt, the first turn answers on the new account, the reading lands on that account, and `auth.json` is still a link afterwards. It spends quota on two logins, so it needs the operator's go |
| CX6 | Accept `mode: enabled` and stored overrides for codex, so that `marvel failover move` works | CX4, CX5, and the ticket that builds `marvel failover move` (FO7 in the policy design) | A codex policy with `mode: enabled` parses, and a move by hand is carried out. A move by hand onto an account with no `auth.json` is stopped by CX4's check. The refusal's text is gone from the code and the docs |

CX3 lands the refusals and the acceptance together so that no commit accepts a codex policy without them. CX1 is worth building alone, because the stale link can happen without failover. CX2 and CX3 update the user guide, the `marvel get` help on AUTHHOME, and `marvel doctor`'s codex-home warning, which say the login always comes from the daemon's home.

## 6. Rulings needed

1. **The account picks the login source, and the private home never moves.** Recommended: yes.
2. **Refuse any codex seat that has something other than a link at `auth.json`, with or without failover.** Recommended: yes. It can hold a seat that starts today. The operator then removes the file and the seat starts on the next pass. Either choice keeps the report when a seat ends: marvel keeps that home and names the file, and a person has to remove it. The narrower choice is to refuse only under an override and warn otherwise. Its cost: a seat that is only warned keeps working on the login in that file while marvel records another.
3. **No codex seat moves to another account until the probe (CX5) passes.** Recommended: yes. Policies are accepted in `dry-run` only, and `marvel failover move` by hand is refused too. Its cost: until the probe passes, a codex team whose account runs out still waits for a person. The looser choice is to let a person move a seat by hand before the probe. It risks a login file landing in marvel's home when codex refreshes its token, which is what the probe is for.

   The probe has a limit that this ruling should weigh. It changes the daemon's login, so it never tests an override or a changed link with a real codex. Made-up files cover those in tests. The first real move should therefore be one seat, watched by a person.

**One effect that needs no ruling, but that you should know.** CX1 can also hold a seat that starts today, with or without failover. A seat that must change its link, or has none, waits until a codex process left in its home is gone. marvel does not force it to end, so a process that ignores the request holds the seat until a person ends it. A role that signs in another way and has no `auth.json` meets this check each time it restarts in the same home. The alternative is a seat that may work on the wrong account.

These recommendations are valid until 2027-01-15. The arcaven architect re-checks them then, or when marvel moves to a codex version that changes how it stores a login, whichever comes first.

## 7. Not measured, and limits

- Whether codex keeps the link when it refreshes a token. CX5 measures it. `codex login` does keep it.
- CX5 changes the daemon's home, not an override, and a shift starts in a new private home. The override and the relink are covered by tests with made-up files only.
- Whether a new codex seat really attaches to an app-server process left in its home. The design assumes it might.
- Whether a seat starts on a second login with no prompt. CX5 measures it.
- A codex role that signs in another way, such as a provider named in its args, does not use `auth.json`. marvel cannot see that from the manifest, and moving such a role would change nothing.
- Which login codex prefers when it has both a token in its env and an `auth.json`. No seat gets a declared token once aae-orc-aggye lands, so the design does not rely on the answer.
- marvel does not see a variable the pane inherits from the daemon, or a role command that sets `CODEX_HOME` itself. Either can put a seat on another login.
- A role with its own sandbox profile must be allowed to read and write the new login directory. marvel does not check this, so a policy's author has to.
- Two directories signed in to one account look like two accounts to marvel. Its readings would show both near the limit.
