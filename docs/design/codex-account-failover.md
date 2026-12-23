# Codex account failover: a new login gets a new private home

Design only. Arcaven architect seat, 2026-12-22. Status: draft for the operator. Nothing here is built. Ticket: aae-orc-fzkmh. It extends [account-failover-policy.md](account-failover-policy.md), which stays the design for policies, decisions and moves.

## Why

When an account runs out, marvel's failover design can move a claude role to another login, and refuses every codex role. A codex team then stops until a person moves it. This design lets a policy cover codex roles too, without giving up the private home that keeps each codex seat's state apart, and without marvel holding a login.

## The answer

**The account chooses which login a seat's private home links to. A home never changes login: a seat whose login changes gets a new private home.**

marvel already gives each codex seat a private home and signs it in with one symlink, `auth.json`, that points at the operator's own login file. A move to another account takes effect at the next spawn, which uses a home that has only ever linked to that account's login. The seat's `CODEX_HOME` is always a private home, never the account's own directory.

marvel keeps a path and a link, as it does today, and never opens the login file.

## 1. What marvel does today

Read at `12d8e616`. The rows marked "ran" come from throwaway tests in `internal/session` with made-up login files. No real login file was read.

| fact | how checked |
|---|---|
| A codex seat's private home links `auth.json` from the daemon's `CODEX_HOME`, or `~/.codex` | `Codex.SessionHome`, `internal/runtime/codex.go`; `prepareSessionHome`, `internal/session/manager.go` |
| An account override for codex would move the seat into the account's own directory, off its private home. The link still points at the old login, and marvel records the old account | ran |
| A relaunch into the same private home keeps an existing link, even when the login it should use has changed. The session record then names the new login while the seat uses the old one | ran. A home is named from the seat's name, so a respawn under the same name reuses it. This can happen today, with no failover, if the daemon's `CODEX_HOME` changes in between |
| codex can leave an app-server process running in a seat's home. A restart, shift or respawn does not stop it; only a seat that stops for good has its home considered for reaping, and a home with codex history is kept | `DeleteAndReap` and `daemonsIn`, `internal/session/home_sweep.go` |
| A home is named from the seat's name, which holds its generation. So a shift already gives the successor a new, empty home. marvel never resumes a codex conversation, and it rewrites `config.toml`, with the trust settings it holds, at every launch | `harnessHomeFor` and `prepareSessionHome`, `internal/session/manager.go`; `codexSeeder`, `internal/runtime/codex.go`; no `codex resume` in marvel's code |
| The director MCP entry is read from the same directory as the login. A login directory with no `config.toml` gives a seat with no director server | ran |
| A regular file where the link should be is accepted, with no message | ran. [seat-bootstrap.md](seat-bootstrap.md) already says to refuse it (`link-replaced`); that check is not built |
| A source with no `auth.json` still launches, and the seat stops at sign-in | ran; `TestMissingCredentialDoesNotBlockTheLaunch` pins it |
| With no harness home directory set, a codex seat starts with no private home and no `CODEX_HOME` | ran |
| `CODEX_ACCESS_TOKEN` in a role env or an account env is not refused. The refused list covers `OPENAI_API_KEY` and not this name | ran against the merge function, not a launched seat; codex 0.154.0 contains the name |
| A policy that names a codex role or account is refused at `apply` | `validateFailovers`, `internal/api/failover.go` |
| Nothing outside tests stores an override, so none of the override rows can happen yet | search for `PutFailoverOverride` |
| During a shift, a successor whose spawn is refused leaves the old seat running, and the shift tries again on the next pass | the launching phase, `internal/team/controller.go` |
| `codex login` writes through the link: the link stays a link, and the login file is the same file afterwards | ran on codex 0.154.0 with a dummy key. Token refresh was not measured |

### Why marvel cannot tell that an old server is gone

This is from codex's public source, at `rust-v0.154.0` and `rust-v0.160.1`. Nothing was run.

- **The server outlives its pane.** codex starts it detached, in its own session (`setsid`), so ending the pane does not end it.
- **Its pid record comes after it starts.** codex creates an empty pid file, starts the process, and only then writes the pid. If the process that started it dies in between, the server runs on and the file stays empty. codex itself then treats that file as stale and removes it at the next look.
- **Its socket opens later still, and after it has read the login.** So a server that appears late can hold the old login.
- **Something else can start it later.** In 0.160.1 a detached updater can restart the server, and the setting `daemon_auto_start` is on by default. Any process that survives the pane with the same `CODEX_HOME` can also run `codex app-server daemon start`.
- **A new codex attaches to it.** Unless started with `--no-daemon`, it uses a server that answers on the socket in its home.

An empty pid file could be read as "wait", but a later start leaves no sign to wait for. I found no call in codex that stops later starts in a home. So no check of pid files, processes and socket proves that a home is safe to link to another login.

Each home has its own server. The pid files sit under `CODEX_HOME`, and the socket is reached through a path under it (0.160.1 keeps the socket itself in a per-user directory, under a name made from that path). A server from the old home can only publish to the old home's socket, so a seat in another home does not meet it.

Relevant paths in codex: `app-server-daemon/src/backend/pid.rs` and `pid_start.rs`, `app-server-transport/src/transport/unix_socket.rs`, `app-server/src/lib.rs`, `tui/src/lib.rs`.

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

1. **Read the override once,** before the launch is planned. The home, the link, the env and the session record all come from that one read, so they cannot disagree.
2. **Pass the login directory to the adapter.** With an override it is the account's `CODEX_HOME`. Without one it is the daemon's `CODEX_HOME` or `~/.codex`, as today.
3. **Keep the config source apart from the login source.** The director entry is still read from the daemon's codex home. Only `auth.json` follows the account.
4. **Use a home that belongs to the wanted login.**

   | what marvel finds | what it does |
   |---|---|
   | the home on the seat's record has an `auth.json` that links to the wanted login. With no home on record, the same of the home named for the seat alone, as today's homes are | uses it |
   | the home on record has no `auth.json`, and the record names the wanted login | uses it, and makes the link if the login has an `auth.json` |
   | any other case | uses the home named for this seat **and this login**, and makes it if it does not exist |

   A restart drops the seat's old record, so in practice marvel looks at the disk.

   The new home's name is made from the seat's name and the login directory, in the same twelve-digit form as today. So the same seat name on the same login gets the same home. marvel never changes where an existing link points. If the home named for this login has a link to some other one, the spawn is refused.

   A regular file at `auth.json` is CX7's case and waits for ruling 2. Until it lands, marvel leaves the file alone. A home named for the seat and the login is still used, as today. A home named for the seat alone is left, and the seat gets the home for its login.

   **What a seat loses.** A move by failover is a shift, so the successor has a new name and an empty home. That is true today, and it was true of the earlier draft, so a moved seat loses nothing more here. A shift already gives up the seat's codex history. The difference is a seat that restarts under the same name with a changed login. It starts without its codex conversation history, memories, queued work and any skills it saved in that home. They stay in the old home. marvel never resumes a codex conversation by itself, so what goes is a person's chance to run `codex resume` in the seat. marvel writes `config.toml` into the new home as at any launch, so trust settings and the director entry are there. Nothing is carried over: marvel uses nothing else from the old home, and copying codex's state could copy a login.

   **Going back to the first login.** A seat that restarts under the same name, once its login is changed back, returns to the home it had on that login, with its history. A failback by shift has a new name, so it starts empty like any shift. Returning is safe because every server started in a home made under this design holds that home's login.

   **What happens to the old home.** marvel does nothing to it at launch, since no record names it after a restart. The home sweep lists it, and a person removes it with `marvel reap --confirm`. A late server cannot make that unsafe for another seat, because the home is only ever used for its own login. So the sweep's checks are about not losing work:

   - A home that a session record names, that holds codex history, or that has something other than a link at `auth.json` is kept.
   - A recorded server that marvel can prove is signalled. If a pid file is empty or unreadable, or a live process cannot be proven, the home is kept.
   - A server that has left no pid file is not seen, and its home may be removed under it. A new codex command refuses a `CODEX_HOME` that does not exist, but a process already running there, such as the detached updater, can recreate it. It can only hold that home's own login. The recreated directory may not be mode 0700, and marvel then holds a seat that returns to it until a person removes it.

   Kept homes build up as they do after shifts, one for each login a seat has used.

5. **Record the login directory** as the session's account home, as today.
6. **Never merge the harness's home variable from an account env.** For codex, the override step drops `CODEX_HOME`. The private home the adapter set stands. This holds even if a later change lets a codex override through some other path.

Claude is unchanged: its account env still goes into the seat's env, because claude has no private home.

A running seat is never moved. The move takes effect when the seat is replaced by a shift or relaunched.

Failback and `marvel failover clear` need nothing extra. The next launch asks for a different login, and step 4 picks the home for it.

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
| the link cannot be made | Today this is a warning. Under a move the seat would run on the wrong account or none |
| there is no private home for the seat, or the launch falls back to the raw command | The seat would run in the shared home, on the daemon's login |
| the account env has any key but `CODEX_HOME` | As at `apply`. An account may have changed since the policy was applied |
| the override names an account that is gone, or is for another harness, or whose `CODEX_HOME` is missing or not absolute | The launch would otherwise use the daemon's login, or a directory that holds no codex login |
| the seat is placed in a container | Only the private home and the working directory are mounted, so the link points at nothing inside |

**At spawn, for every codex seat,** with or without an override:

| refused | why |
|---|---|
| something other than a link at `auth.json`, in the home the launch would use | The `link-replaced` rule from seat-bootstrap.md. A regular file there is a login at rest inside marvel's home. This row is ruling 2's recommended choice. Under the narrower choice it applies only under an override, and marvel warns otherwise |
| the home named for the wanted login links to some other login | marvel never made that link, so it does not guess |

**`CODEX_ACCESS_TOKEN`, for every role, with or without failover.** A seat with this token in its env could sign in with it, whatever the link says. A check made only under an override would lapse on `clear` or failback. So this design relies on aae-orc-aggye, which adds the name to marvel's refused credentials. It works in two places:

- **At `apply` and `marvel run --env`, it is refused.** Nothing is stored, and the error names the key.
- **At every launch, it is dropped.** A seat stored with the token earlier still starts, without the token, and the daemon logs a warning. The spawn is not held. The seat then signs in with the login its link points to, or stops at sign-in if there is none. The one exception is a role with a backend overlay, which is refused, as it is for the other literal credentials.

So `clear`, failback, a restart and a respawn cannot bring the token back. CX3 depends on that ticket.

**Whenever a seat with a record ends,** marvel makes the same check for something other than a link, and reports it with the event `bootstrap.link-replaced`, naming the path. The check sits in the two places every such end passes through: `ReapDead`, and `deleteSession`, which shifts, restarts, retirement and the kill at a schedule's deadline all use. It deletes nothing. Today the reap and the home sweep remove a home with no codex history, so both must also keep a home that has something other than a link at `auth.json`. seat-bootstrap.md already designs this check; it is not built.

Two cases escape that check. `marvel reap --confirm` and `marvel daemon --reclaim` can end a pane that has no session record, so marvel does not know its home. And a leftover server can replace the link after its seat has ended. For both, the home sweep's listing, which a person reads with `marvel reap`, names every home that has something other than a link at `auth.json`. It reads the disk, so it still shows the file after the event is gone from memory.

marvel checks that `auth.json` exists and never reads it. It cannot tell a live login from an expired one, or that two directories hold the same account.

## 3. Custody

ADR-009 and SOUL section 3 keep third-party logins out of marvel core at rest. This design stays inside that line:

- marvel stores a path and makes a symlink. The login stays in the operator's file, under their permissions.
- marvel reads the link and checks that its target exists. It never opens the target.
- A login could still come to rest in marvel's home if codex replaced the link with a file, or if a person or another program put one there. marvel reports it when the seat ends, names it in the home sweep's listing and keeps that home. Under ruling 2's recommended choice it also refuses the next spawn in that home. Under the narrower choice it refuses only under an override, so elsewhere a seat can keep running with a third-party login at rest in marvel's home. The file stays until a person removes it.

If codex is ever found to replace the link when it refreshes a token, this design stops working safely and the question goes back to the operator. CX5 measures it.

## 4. Other ways, and why not

| option | why not |
|---|---|
| Put the account env before the adapter's keys | The private home survives, and the account is silently ignored. The policy would report a move that did not happen |
| Point the seat's `CODEX_HOME` at the account's directory | Every seat on that account shares one state directory, which the private home exists to prevent |
| Keep one home per seat and change its link | An earlier draft of this note. It held the spawn until the old server looked gone. Nothing marvel can see proves that (section 1), and a server that ignored the signal held a healthy seat until a person acted |
| Do not support a login change at all | Safe, but the stale link of section 1 stays, and a codex team still stops when its account runs out |
| Copy `auth.json` into the private home | marvel would hold a login at rest |
| Run one daemon per codex account | The link then follows the daemon with no code change, but a policy cannot move a team between daemons |

**The strongest case against the recommendation.** `CODEX_HOME` now means two things: a login directory in an account, and a private home in a seat. A new key such as `login_dir` would say what it is. I keep `CODEX_HOME` because declared accounts already use it with this meaning, and the account key is built from it. A new key would need both spellings to be accepted for a time. The docs must say which meaning applies where.

This was designed by one seat with no panel, so no other dissent is recorded.

## 5. Tickets

Flat, in build order. Each is one pull request, with its tests written first. The ids are labels in this note. Two tickets are filed: aae-orc-aggye, and aae-orc-esect for CX1. If ruling 2 is the narrower choice, CX7 refuses only under an override, still reports, and also depends on CX2.

| id | ticket | depends on | red tests |
|---|---|---|---|
| CX1 (aae-orc-esect) | A codex home belongs to one login, and a launch uses the home of the login it records | ruling 1 | Delete a seat and create it again under the same name after the daemon's `CODEX_HOME` changes: it gets another home whose link points at the new login, and the old home's link is unchanged (today: the same home, on the old login). The same relaunch onto a directory with no `auth.json`: another home, with no link. The fence: a stand-in server that writes its pid file and opens its socket in the old home after the relaunch is never at the new seat's socket path. Changed back: the first home is used again, with its history. The launch fails and is retried: the same new home. A seat with no record whose old home links elsewhere: a home for the wanted login. The old home is listed by the home sweep and left in place at launch. Control: with the same login, the home, its files and its link are unchanged. Control: a home from before this change, named for the seat alone, is used with no record while its link points at the wanted login. Control: the sweep keeps a home whose pid file is empty |
| CX7 | Something other than a link at `auth.json` is refused at spawn, and reported when a seat ends | CX1, ruling 2 | A regular file there at spawn: refused, and the file's bytes are unchanged. A link replaced by a file while the seat runs, then a shift: the event names the old home's path, the file is unchanged and the successor starts. The same after a kill at a schedule's deadline: the event comes, and the home and file stay. A pane with no session record is ended by `marvel reap --confirm`: no event, the home and file stay, and the listing names them. A seat with such a file and no codex history is retired: the home and the file are still there. A file that replaces the link after the seat has ended: the home sweep's listing names that home. Control: an intact link gives no event and no such line |
| CX2 | An account override picks the login directory; the account's `CODEX_HOME` never reaches the seat's env; the director entry stays with the daemon's home | CX1 | Under an override to `codex-b`: `CODEX_HOME` is a private home whose link points at `codex-b`, the record names `codex-b`, and the director entry is present though `codex-b` has no `config.toml`. After `clear`, a relaunch under the same name is back in the home it had on the daemon's login. Control: a claude override still sets `CLAUDE_CONFIG_DIR` |
| CX3 | The refusals of section 2.3 at `apply`, at spawn and when an override is stored, and codex policies accepted at `apply` in `dry-run` only | CX2, CX7, aae-orc-aggye (refuse `CODEX_ACCESS_TOKEN` everywhere) | One case per row of the first two tables in section 2.3, the account of another harness included. Each `apply` case asserts its own refusal text, since today's blanket refusal would pass a bare check. A refused successor in a shift leaves the old seat running. A good `dry-run` policy parses. Storing an override that names a codex account is refused, with a reason that names the probe, and nothing is stored; a claude override is still stored. The spawn cases need a stored codex override, so their tests lift that refusal. Control, green today: a missing `auth.json` with no override still launches. Control, green once aae-orc-aggye lands: a seat stored with `CODEX_ACCESS_TOKEN` in its role or run env never gets it, under an override, after `clear`, after failback, on a restart or on an ordinary respawn |
| CX4 | Before a move onto a codex account, check that its login file exists | CX3, aae-orc-4kpzt (the `relogin` executor) | The executor's own check, tested below the refusals: an account with no `auth.json` stops the move before any seat is asked for its handoff, and the record says why. With `auth.json` present it passes |
| CX5 | Probe, on a scratch daemon: change the daemon's `CODEX_HOME` to a second login, shift a real codex seat onto it and back, and watch the link through a token refresh | CX1 | Not a unit test, and it needs no failover executor. Pass: no sign-in prompt, the first turn answers on the new account, the reading lands on that account, and `auth.json` is still a link afterwards. It spends quota on two logins, so it needs the operator's go |
| CX6 | Accept `mode: enabled` and stored overrides for codex, so that `marvel failover move` works | CX4, CX5, and the ticket that builds `marvel failover move` (FO7 in the policy design) | A codex policy with `mode: enabled` parses, and a move by hand is carried out. A move by hand onto an account with no `auth.json` is stopped by CX4's check. The refusal's text is gone from the code and the docs |

CX3 lands the refusals and the acceptance together so that no commit accepts a codex policy without them. CX1 is worth building without the rest, because the stale link can happen without failover. CX2 and CX3 update the user guide, the `marvel get` help on AUTHHOME, and `marvel doctor`'s codex-home warning, which say the login always comes from the daemon's home.

## 6. Rulings needed

1. **The account picks the login, and a codex home never changes login.** Recommended: yes. Each seat keeps a private home of its own. When its login changes, marvel starts it in another private home that has only ever used the new login. It starts without its codex history there, as it does after every shift. The old home stays on disk if it holds history. The other choice is to keep one home and change its link. marvel cannot prove that safe: a server left over from the old login could still serve the seat.
2. **Refuse any codex seat that has something other than a link at `auth.json`, with or without failover.** Recommended: yes. It can hold a seat that starts today. The operator then removes the file and the seat starts on the next pass. Either choice keeps the report when a seat ends: marvel keeps that home and names the file, and a person has to remove it. The narrower choice is to refuse only under an override and warn otherwise. The narrower choice keeps such a seat working, and leaves a third-party login at rest in marvel's home, which ADR-009 and SOUL section 3 do not allow; marvel may also record a different account from the one the seat uses.
3. **No codex seat moves to another account until the probe (CX5) passes.** Recommended: yes. Policies are accepted in `dry-run` only, and `marvel failover move` by hand is refused too. Its cost: until the probe passes, a codex team whose account runs out still waits for a person. The looser choice is to let a person move a seat by hand before the probe. It risks a login file landing in marvel's home when codex refreshes its token, which is what the probe is for.

   The probe has a limit that this ruling should weigh. It changes the daemon's login, so it never tests an override with a real codex. Made-up files cover those in tests. The first real move should therefore be one seat, watched by a person.

These recommendations are valid until 2027-01-15. The arcaven architect re-checks them then, or when marvel moves to a codex version that changes how it stores a login, whichever comes first.

## 7. Not measured, and limits

- Whether codex keeps the link when it refreshes a token. CX5 measures it. `codex login` does keep it.
- CX5 changes the daemon's home, not an override. The override is covered by tests with made-up files only.
- How often codex leaves a server behind, or starts one late. The source shows that it can; nothing was run.
- Only the two codex versions named in section 1 were read. The design relies on one thing from codex: that each `CODEX_HOME` has its own socket and pid files.
- A person who signs in to another account inside the same login directory changes the account without changing the path. marvel sees no change, so the seat keeps its home and a leftover server may still hold the old login. Accounts should each have a directory of their own.
- Today's code can link a seat's home a second time if its link was removed. So a home made before this change may have served another login.
- A server left in a home keeps the env it started with. One started before aae-orc-aggye lands could still hold a `CODEX_ACCESS_TOKEN`, and a seat that restarts in that home on the same login could attach to it.
- marvel's reap cannot prove a server that codex 0.154.0 started. marvel reads a `processIdentity` field from the pid file, and that version does not write one. Such a server is left running and listed. It does not affect the new seat.
- Whether a seat starts on a second login with no prompt. CX5 measures it.
- A codex role that signs in another way, such as a provider named in its args, does not use `auth.json`. marvel cannot see that from the manifest, and moving such a role would change nothing.
- Which login codex prefers when it has both a token in its env and an `auth.json`. No seat gets a declared token once aae-orc-aggye lands, so the design does not rely on the answer.
- marvel does not see a variable the pane inherits from the daemon, or a role command that sets `CODEX_HOME` itself. Either can put a seat on another login.
- A role with its own sandbox profile must be allowed to read and write the new login directory. marvel does not check this, so a policy's author has to.
- Two directories signed in to one account look like two accounts to marvel. Its readings would show both near the limit.
