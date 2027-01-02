# Codex account failover: a new login gets a new private home

Design only. Arcaven architect seat, 2026-12-22. Status: the operator ruled on section 6 on 2026-12-23 (I-1325). Nothing here is built. Ticket: aae-orc-fzkmh. It extends [account-failover-policy.md](account-failover-policy.md), which stays the design for policies, decisions and moves.

## Why

When an account runs out, marvel's failover design can move a claude role to another login, and refuses every codex role. A codex team then stops until a person moves it. This design lets a policy cover codex roles too, without giving up the private home that keeps each codex seat's state apart, and without marvel holding a login.

## The answer

**The account chooses which login a seat's private home links to. A home never changes login: marvel uses a home again only for the seat and login it was made for, and only while it is as marvel left it.**

marvel already gives each codex seat a private home and signs it in with one symlink, `auth.json`, that points at the operator's own login file. A move to another account takes effect at the next spawn, which uses a home made for that account's login. The seat's `CODEX_HOME` is always a private home, never the account's own directory.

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
| During a shift, a successor whose spawn is refused leaves the old seat running, and the shift tries again on the next pass. A check's refusal is not retried: the role is left out of the shift | the launching phase, `internal/team/controller.go` |
| `codex login` with an API key writes through the link: the link stays a link, and the login file is the same file afterwards | ran on codex 0.154.0 with a dummy key |
| A token refresh should do the same. It saves with the same code as `codex login`, which opens `auth.json` and rewrites it in place, and no rename replaces the link. codex creates the file at the link's target if it is missing and the login directory exists. `codex logout` removes the link itself, so a sign-in after that leaves a regular file. A browser or device `codex login` runs that logout itself first | read at 0.154.0 and 0.160.1, for codex's default file storage: `login/src/auth/storage.rs` and `manager.rs`, and `cli/src/login.rs`. A refresh was not run |

### Why marvel cannot tell that an old server is gone

This is from codex's public source, at `rust-v0.154.0` and `rust-v0.160.1`, and at other tags where one is named. Nothing was run.

- **The server outlives its pane.** codex starts it detached, in its own session (`setsid`), so ending the pane does not end it.
- **Its pid record comes after it starts.** codex creates an empty pid file, starts the process, and only then writes the pid. If the process that started it dies in between, the server runs on and the file stays empty. codex itself then treats that file as stale and removes it at the next look.
- **Its socket opens later still, and after it has read the login.** So a server that appears late can hold the old login.
- **Something else can start it later.** In 0.160.1 a detached updater can restart the server, and the setting `daemon_auto_start` is on by default. Any process that survives the pane with the same `CODEX_HOME` can also run `codex app-server daemon start`.
- **A new codex attaches to it.** It uses a server that answers on the socket in its home. The flag `--no-daemon` stops that; it exists in 0.156.0, and not in 0.155.1 or 0.154.0.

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
4. **Use a home that marvel made for this seat and this login.**

   **The record.** marvel keeps one record for each seat and login directory in its state store, beside its other records. The seat is named by its full session key, workspace included, as today's home names are. So two workspaces with a seat of the same name never share a home. The record is stored, so it survives a restart of the seat or the daemon. It holds the home's path. It is not kept in the home, where the seat could change it.

   **The rule.** marvel uses a home again only if a record names it for this seat and login, and it is as marvel left it: the directory is there and private, and `auth.json` is still the link marvel made. For a login file in place of the link, the rule holds once CX7 lands (see "A login file in a home" below).

   In any other case marvel makes a new home and points the record at it. It leaves the old one alone, and never creates the old name again. So these are never used again: a home from before this design, a home whose link is missing or changed, once CX7 lands a home whose link was replaced by a file, and a home that is gone or has another mode. The seat is not held for any of them. No check has to guess which logins such a home has served.

   **marvel always makes the link,** even when the login has no `auth.json` yet. Today it makes none, so a sign-in inside the seat leaves a login file in marvel's home. With the link, codex starts signed out just the same, and a token refresh or an API key sign-in goes to the operator's login directory. A browser or device sign-in removes the link first and leaves a file in the home (section 7).

   This changes one thing for other seats. When the login has no `auth.json`, an API key sign-in inside one seat creates it in the login directory, which may be `~/.codex`. Every seat on that login, and the operator's own codex, is then signed in with that key. Today the key stays in the one home.

   If the link cannot be made, the seat is not started, and marvel tries again.

   This is for codex homes only. Homes for goose and opencode keep today's names and rules.

   **The name.** A new home gets a random name in today's twelve-digit form, and marvel must be the one that creates the directory. If the name is taken, it picks another. So two seats never share a home by a clash of short names, and a home is never made where an old one stands. Twelve hex digits are 48 bits, so drawing the name of a home that was removed is very unlikely.

   **The fallback folder.** `homeUnderVerifiedBase` can move a home to a second base folder. It then makes a new home there by the same steps, never the old name under the new base.

   **When a launch fails halfway.** marvel creates the directory, then stores the record, then makes the link, then launches:

   | it stops after | the next try |
   |---|---|
   | the directory | makes a new home. The empty one has no record, and the home sweep can remove it |
   | the record | the link is missing, so it makes a new home. Nothing ran in the old one |
   | the link | uses the same home |

   So a crash never leaves a home that looks proven and is not.

   **When a step keeps failing.** If the directory does not come out private, the record cannot be stored or the link cannot be made, the seat is not started, and marvel tries again. First it removes its own link, if it made one. Then it removes the directory, only if that is empty and never as a tree. Once the directory is gone, it removes the record. Nothing ran there. So a fault that lasts does not leave a new directory at every pass.

   If it cannot remove the directory, the same daemon process tries again in it, and repeats every check before launch: this process made the directory, it is private and holds nothing but marvel's own link, the record is stored, and the link is the right one. A daemon restart keeps no such retry state, so it applies the rule above.

   **When the state store is lost or restored from an older copy.** With no record, the seat gets a new home. An older copy may name a home that marvel has since rejected. The rule still catches it: marvel rejects a home only for what it sees on disk, and it never repairs one. So a rejected home fails the same check again. The exception is a home that a person repaired by hand (section 7).

   **A login file in a home** is CX7's case (ruling 2). Until it lands, CX1 keeps today's behavior on purpose: marvel leaves the file alone and uses the home on record. If the file is later removed, the link is missing, so the seat gets a new home.

   **What a seat loses.** Each of these seats starts once with an empty home. Its codex conversation history, memories, queued work and any skills it saved stay in the old one.

   - *After the upgrade:* every codex seat that restarts under its old name, once, even if its login has not changed.
   - *After a login change:* a seat that restarts under the same name.
   - *After someone removes or replaces the link:* the same.

   A seat that someone signed in from inside also loses that sign-in at its first restart after the upgrade, whether or not CX7 has landed. The login file stays in its old home, which has no record. The seat then starts on the login directory, or signed out if that has no login.

   A move by failover is a shift. The successor has a new name and an empty home today, so a moved seat loses nothing more. marvel never resumes a codex conversation by itself, so what goes is a person's chance to run `codex resume` in the seat. marvel writes `config.toml` into the new home as at any launch, so trust settings and the director entry are there. Nothing is carried over: marvel uses nothing else from the old home, and copying codex's state could copy a login.

   **Why homes from before the upgrade are not used again.** marvel's current code can link such a home a second time if its link was removed, and it can record a login the home does not use. So nothing shows which logins the home has served. The other way was for the operator to accept them when their link looks right. That would have kept the history and risked a seat on the wrong account. The operator ruled for the strict rule (ruling 1): the loss happens once, and the history stays on disk.

   **Going back to the first login.** A seat that restarts under the same name returns to the home it had on that login, with its history, if that home is as marvel left it. A failback by shift has a new name, so it starts empty like any shift.

   **What happens to old homes.** marvel does nothing to them at launch. The home sweep lists them, and `marvel reap --confirm` removes only some:

   - It keeps a home that a session record names, that holds codex history, or that has something other than a link at `auth.json`.
   - It signals a recorded server that it can prove. If a pid file is empty or unreadable, or a live process cannot be proven, it keeps the home.
   - A server that has left no pid file is not seen, and its home may be removed under it. A process already running there can recreate the directory. marvel does not use it again, because it has no link.

   When marvel removes a home, it removes the home's record too.

   **Homes with history are never removed by marvel.** Any seat that has had a conversation leaves one, as every shift does today. A person deletes the directory by hand, after `marvel reap` shows that no session record names it and lists no server in it. This design adds no command for that.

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
| there is no private home for the seat, or the launch falls back to the raw command | The seat would run in the shared home, on the daemon's login |
| the account env has any key but `CODEX_HOME` | As at `apply`. An account may have changed since the policy was applied |
| the override names an account that is gone, or is for another harness, or whose `CODEX_HOME` is missing or not absolute | The launch would otherwise use the daemon's login, or a directory that holds no codex login |
| the seat is placed in a container | Only the private home and the working directory are mounted, so the link points at nothing inside |

**A login file in a home, for every codex seat.** If something other than a link is at `auth.json`, no launch uses that home again. The seat starts in a new home on the login marvel records, and marvel reports the old path. This is ruling 2. The seat-bootstrap.md design holds the seat instead (`link-replaced`). With a new home there is nothing to wait for, so CX7 changes that text.

**`CODEX_ACCESS_TOKEN`, for every role, with or without failover.** A seat with this token in its env could sign in with it, whatever the link says. A check made only under an override would lapse on `clear` or failback. So this design relies on aae-orc-aggye, which adds the name to marvel's refused credentials. It works in two places:

- **At `apply` and `marvel run --env`, it is refused.** Nothing is stored, and the error names the key.
- **At every launch, it is dropped.** A seat stored with the token earlier still starts, without the token, and the daemon logs a warning. The spawn is not held. The seat then signs in with the login its link points to, or stops at sign-in if there is none. The one exception is a role with a backend overlay, which is refused, as it is for the other literal credentials.

So `clear`, failback, a restart and a respawn cannot bring the token back. CX3 depends on that ticket.

**Whenever a seat with a record ends,** marvel checks for something other than a link at `auth.json`, and reports it with the event `bootstrap.link-replaced`, naming the path. It also drops the home's record, so a file that is removed later cannot bring the home back. The check sits in the two places every such end passes through: `ReapDead`, and `deleteSession`, which shifts, restarts, retirement and the kill at a schedule's deadline all use. It deletes nothing. Today the reap and the home sweep remove a home with no codex history, so both must also keep a home that has something other than a link at `auth.json`. seat-bootstrap.md already designs this check; it is not built.

Two cases escape that check. `marvel reap --confirm` and `marvel daemon --reclaim` can end a pane that has no session record, so marvel does not know its home. And a leftover server can replace the link after its seat has ended. For both, the home sweep's listing, which a person reads with `marvel reap`, names every home that has something other than a link at `auth.json`. It reads the disk, so it still shows the file after the event is gone from memory.

**Who removes the files.** The person who runs the daemon. Every such file is a third-party login at rest in marvel's home, and marvel does not delete it. Events are easy to miss, so `marvel doctor` also warns while any such file exists. It gives the number of homes and each path, and says to remove the file after signing that login out or moving it to a login directory.

marvel checks that `auth.json` exists and never reads it. It cannot tell a live login from an expired one, or that two directories hold the same account.

## 3. Custody

ADR-009 and SOUL section 3 keep third-party logins out of marvel core at rest. This design stays inside that line:

- marvel stores a path and makes a symlink. The login stays in the operator's file, under their permissions.
- marvel reads the link and checks that its target exists. It never opens the target.
- A login could still come to rest in marvel's home, for example after a browser or device sign-in inside the seat, or if a person or another program put a file there. marvel reports it when the seat ends, names it in the home sweep's listing and keeps that home. Under ruling 2 no seat starts on it again. The file stays until a person removes it.

codex's source shows a token refresh writing through the link (section 1). If running it shows otherwise, this design stops working safely and the question goes back to the operator. CX5 measures it.

## 4. Other ways, and why not

| option | why not |
|---|---|
| Put the account env before the adapter's keys | The private home survives, and the account is silently ignored. The policy would report a move that did not happen |
| Point the seat's `CODEX_HOME` at the account's directory | Every seat on that account shares one state directory, which the private home exists to prevent |
| Keep one home per seat and change its link | An earlier draft of this note. It held the spawn until the old server looked gone. Nothing marvel can see proves that (section 1), and a server that ignored the signal held a healthy seat until a person acted |
| Start codex with `--no-daemon` | A useful extra guard, and not enough alone. It stops a seat from attaching to a leftover server by itself. It does not stop other processes from starting or using one, and codex 0.154.0 does not have it. It also changes how every codex seat runs, so it would need its own test. Worth a ticket once every host has a codex with the flag |
| Hold a seat until a person removes a login file from its home | An earlier draft, and what seat-bootstrap.md designs. A new home is as safe, and the seat does not wait for a person. Removing the file did not make that home safe to use again either |
| Name a home from the seat and login, with no record | An earlier draft. The name does not show whether the home was altered, and a removed home could come back under the same name |
| Do not support a login change at all | Safe, but the stale link of section 1 stays, and a codex team still stops when its account runs out |
| Copy `auth.json` into the private home | marvel would hold a login at rest |
| Run one daemon per codex account | The link then follows the daemon with no code change, but a policy cannot move a team between daemons |

**The strongest case against the recommendation.** `CODEX_HOME` now means two things: a login directory in an account, and a private home in a seat. A new key such as `login_dir` would say what it is. I keep `CODEX_HOME` because declared accounts already use it with this meaning, and the account key is built from it. A new key would need both spellings to be accepted for a time. The docs must say which meaning applies where.

This was designed by one seat with no panel, so no other dissent is recorded.

## 5. Tickets

Flat, in build order. Each is one pull request, with its tests written first. The ids are labels in this note. Three tickets are filed: aae-orc-aggye, aae-orc-esect for CX1 and aae-orc-cnafs for CX7.

| id | ticket | depends on | red tests |
|---|---|---|---|
| CX1 (aae-orc-esect) | marvel records the home it makes for a seat and login, and uses it again only as section 2.2 step 4 allows | ruling 1 | In each case below, a stand-in server then appears late in the rejected home, and it is never at the new seat's socket path. The daemon's `CODEX_HOME` changes and a seat is deleted and created again under the same name: a new home linked to the new login, and the old link unchanged (today: the same home, on the old login). A home from before this change with no record, whose link points at the wanted login: not used. A recorded home whose link was removed: not used. One whose link points elsewhere: not used, and that link is unchanged. A file at `auth.json` that is then removed: not used. A recorded home that is gone, or not mode 0700: not used, a new name, and the seat is not held. The base folder fails and the fallback is used: a new home there, also when a directory with the old name exists in it. Other cases: the login is changed back, and the first home is used again with its history. A launch that stops after the directory, after the record and after the link: each row of the table. A name that is taken: another is picked. The record cannot be stored, the link cannot be made, or the new directory is not private: the seat is not started, and after many tries there is at most one directory left from them. Seats with the same name in two workspaces: two homes. The daemon restarts: the record is still used. The record is lost: a new home. An older copy of the store names a rejected home: a new home. Control: with the same login and nothing changed, the home, its files and its link are unchanged. A login with no `auth.json`: the link is made, the seat starts, and a file written through the link lands in the login directory. Until CX7: a recorded home with a file at `auth.json` is used, and the file is unchanged. Control: a role whose login has no `auth.json` keeps its home. `TestMissingCredentialDoesNotBlockTheLaunch` changes: the launch still goes ahead, and the home now has the link. Control: a goose or opencode home is named and used as today. Control: the sweep keeps a home whose pid file is empty |
| CX7 (aae-orc-cnafs) | A login file in a home is reported when a seat ends, its home is kept, and no seat starts on it again | CX1, ruling 2 | A regular file there at the next start: the seat starts in a new home, the file's bytes are unchanged, and a stand-in server that appears late in the old home is never at the new seat's socket path. The file is removed before the next start: still a new home. A link replaced by a file while the seat runs, then a shift: the event names the old home's path, the file is unchanged and the successor starts. The same after a kill at a schedule's deadline. A pane with no session record is ended by `marvel reap --confirm`: no event, the home and file stay, and the listing names them. A seat with such a file and no codex history is retired: the home and the file are still there. A file that replaces the link after the seat has ended: the listing names that home. `marvel doctor` warns with the number and paths of two such homes, and stops once both files are gone. Control: an intact link gives no event, no such line and no warning |
| CX2 | An account override picks the login directory; the account's `CODEX_HOME` never reaches the seat's env; the director entry stays with the daemon's home | CX1 | Under an override to `codex-b`: `CODEX_HOME` is a private home whose link points at `codex-b`, the record names `codex-b`, and the director entry is present though `codex-b` has no `config.toml`. After `clear`, a relaunch under the same name is back in the home it had on the daemon's login. Control: a claude override still sets `CLAUDE_CONFIG_DIR` |
| CX3 | The refusals of section 2.3 at `apply`, at spawn and when an override is stored, and codex policies accepted at `apply` in `dry-run` only | CX2, CX7, aae-orc-aggye (refuse `CODEX_ACCESS_TOKEN` everywhere) | One case per row of the first two tables in section 2.3, the account of another harness included. Each `apply` case asserts its own refusal text, since today's blanket refusal would pass a bare check. A refused successor in a shift leaves the old seat running. A good `dry-run` policy parses. Storing an override that names a codex account is refused, with a reason that names the probe, and nothing is stored; a claude override is still stored. The spawn cases need a stored codex override, so their tests lift that refusal. Control, green today: a missing `auth.json` with no override still launches. Control, green once aae-orc-aggye lands: a seat stored with `CODEX_ACCESS_TOKEN` in its role or run env never gets it, under an override, after `clear`, after failback, on a restart or on an ordinary respawn |
| CX4 | Before a move onto a codex account, check that its login file exists | CX3, aae-orc-4kpzt (the `relogin` executor) | The executor's own check, tested below the refusals: an account with no `auth.json` stops the move before any seat is asked for its handoff, and the record says why. With `auth.json` present it passes |
| CX5 | Probe, on a scratch daemon: change the daemon's `CODEX_HOME` to a second login, shift a real codex seat onto it and back, and watch the link through a token refresh | CX1 | Not a unit test, and it needs no failover executor. Pass: no sign-in prompt, the first turn answers on the new account, the reading lands on that account, and `auth.json` is still a link afterwards. It spends quota on two logins, so it needs the operator's go |
| CX6 | Accept `mode: enabled` and stored overrides for codex, so that `marvel failover move` works | CX4, CX5, and the ticket that builds `marvel failover move` (FO7 in the policy design) | A codex policy with `mode: enabled` parses, and a move by hand is carried out. A move by hand onto an account with no `auth.json` is stopped by CX4's check. The refusal's text is gone from the code and the docs |

CX3 lands the refusals and the acceptance together so that no commit accepts a codex policy without them. CX1 is worth building without the rest, because the stale link can happen without failover. Until CX7 lands, CX1 keeps today's behavior for a login file in a recorded home. I chose that over landing the two together: CX1 then needs only ruling 1, it is no worse than today, and CX3 waits for CX7, so no codex seat can be moved while such files are still used. CX2 and CX3 update the user guide, the `marvel get` help on AUTHHOME, and `marvel doctor`'s codex-home warning, which say the login always comes from the daemon's home.

## 6. Rulings

The operator ruled on all three on 2026-12-23 at 03:48Z (I-1325), verbatim: "1-3: yes, as recommended". They ruled on director's plain-text summary of the three. The text below is the design's own, with each ruling recorded under it. The other choices stay here as the ones not taken.

Words used here. marvel gives each codex seat a private folder, its codex home. In it marvel puts a link named `auth.json`, which points to the login file in the account's login directory. codex can leave a background server running in a home after its seat has ended.

1. **The account picks the login, and a codex home never changes login.** Recommended: yes. marvel starts a seat in a home it used before only if marvel made that home for this seat and this login, and nothing has altered the link. Otherwise the seat starts in a new private home.
   - *What it costs:* a seat that restarts under the same name after a login change starts without its codex history. Today a restart keeps it. After the upgrade, every codex seat that restarts under its old name starts empty once, even with no login change. A sign-in that someone did inside a seat before the upgrade is lost at that restart too. The history stays on disk in the old home, and marvel never removes a home with history, so old homes build up until a person deletes them.
   - *What it relies on:* each account has a login directory of its own. Signing another account in to the same directory is not safe. marvel sees the same path, so a seat could meet a server that still holds the first account.
   - *The other choice:* one home for each seat, and change its link. That keeps the history through a restart and leaves no old homes behind. marvel cannot prove it safe: a server left over from the old login could still serve the seat, on the wrong account.
   - *A middle way:* also accept homes from before the upgrade when their link looks right. That avoids the one empty start, with the same risk for those homes.
   - *Ruled (I-1325):* yes, as recommended. Homes from before the upgrade are not used again.
2. **marvel never starts a codex seat on a login file it finds in the seat's home.** Recommended: yes. marvel puts a link there. A file in its place is a login at rest in marvel's home. The seat's next start is in a new home, on the login marvel records. marvel reports the file and keeps it. The person who runs the daemon removes it, and `marvel doctor` warns until they do.
   - *What it costs:* the seat starts without its codex history once. If someone signs in inside the seat with a browser or device, codex first tries to revoke the login the link points to, and the seat's next start uses that same login. So the seat would probably stop at sign-in until someone signs in at the login directory. Under the other choice it would keep working on its own sign-in. Under either choice, where the login directory holds no login yet, an API key sign-in inside one seat signs in every seat on that login, and the operator's own codex if it uses that directory. If codex turns out to replace the link when it refreshes a token, every restart would start empty and leave another login file behind, with no limit. codex's source shows that it does not, and CX5 checks it by running it. If the recorded login does not work, the seat stops at sign-in.
   - *The other choice:* report the file and let the seat keep using it. The seat is not disturbed, and the same warning is given. But a third-party login stays in use at rest in marvel's home, which ADR-009 and SOUL section 3 do not allow. marvel may also record a different account from the one the seat uses. This choice does not save a sign-in made before the upgrade: ruling 1 gives that seat a new home at its first restart.
   - *Also in director's message, which the operator ruled from:* "Under either choice, a sign-in like that first tries to revoke the shared login. That may sign out every seat on it, and your own codex too if it uses that directory. Nobody has established yet whether it does." A sign-in like that is one made inside a seat with a browser or device.
   - *Ruled (I-1325):* yes, as recommended.
3. **No codex seat moves to another account until the probe (CX5) passes.** Recommended: yes. Policies are accepted in `dry-run` only, and `marvel failover move` by hand is refused too. Its cost: until the probe passes, a codex team whose account runs out still waits for a person. Running the probe needs the operator's go, since it spends quota on two logins. The looser choice is to let a person move a seat by hand before the probe. codex's source says the link survives a token refresh, but nobody has run that, or started a seat on a second login. If the source was misread, a login file lands in marvel's home.

   The probe has a limit that this ruling should weigh. It changes the daemon's login, so it never tests, with a real codex, the way a failover picks the login (an account override). Made-up files cover those in tests. The first real move should therefore be one seat, watched by a person.

   *Ruled (I-1325):* yes, as recommended. This is not a go for the probe. CX5 still needs the operator's own go, since it spends quota on two logins.

The rulings rest on how codex stores a login at the two versions read. The arcaven architect re-checks that on 2027-01-15, or when marvel moves to a codex version that changes it, whichever comes first, and tells the operator if a ruling no longer fits.

## 7. Not measured, and limits

- Whether codex keeps the link when it refreshes a token. Its source says so for the default file storage; CX5 checks it by running. `codex login` with an API key does keep it.
- By codex's source, three things remove `auth.json`, and so remove the link. They do so with today's link too:
  - A browser or device `codex login` inside a seat. It first tries to revoke the login it finds through the link, which is the operator's, then deletes the link and leaves its own file in the home.
  - `/logout` inside a session, and the app-server's logout request. They try the same revoke, then delete.
  - A configured login method or workspace that does not match the login. codex deletes `auth.json` without a revoke. A mismatch that stays would give the seat a new, empty home at every restart.
- Whether a revoke signs out the other seats on that login is not established. The first-run sign-in screen uses other code, which was not traced to the end.
- The design assumes codex's file storage, which is its default. Under its keyring stores codex removes the link when it saves, and the seat would get a new home at every restart.
- A seat whose login directory does not exist starts, and cannot sign in.
- CX5 changes the daemon's home, not an override. The override is covered by tests with made-up files only.
- How often codex leaves a server behind, or starts one late. The source shows that it can; nothing was run.
- Only the two codex versions named in section 1 were read. The design relies on one thing from codex: that each `CODEX_HOME` has its own socket and pid files.
- A person who signs in to another account inside the same login directory changes the account without changing the path. marvel sees no change, so the seat keeps its home and a leftover server may still hold the old login. Pointing a linked login directory at another one does the same. Ruling 1 says so.
- marvel cannot see a link that someone removed and then put back exactly as it was. It would use that home again.
- If codex does replace the link with a file when it refreshes a token, every restart would start with an empty home and leave another login file behind. CX5 measures it. Until then there is no limit on how often that can happen: a limit would stop a seat that works. The `marvel doctor` warning, with its number of homes, is how a person sees it. If that number grows with each restart, the design has failed the test of section 3, and the question goes back to the operator.
- A server left in a home keeps the env it started with. One started before aae-orc-aggye lands could still hold a `CODEX_ACCESS_TOKEN`, and a seat that restarts in that home on the same login could attach to it.
- marvel's reap cannot prove a server that codex 0.154.0 started. marvel reads a `processIdentity` field from the pid file, and that version does not write one. Such a server is left running and listed. It does not affect the new seat.
- Whether a seat starts on a second login with no prompt. CX5 measures it.
- A codex role that signs in another way, such as a provider named in its args, does not use `auth.json`. marvel cannot see that from the manifest, and moving such a role would change nothing.
- Which login codex prefers when it has both a token in its env and an `auth.json`. No seat gets a declared token once aae-orc-aggye lands, so the design does not rely on the answer.
- marvel does not see a variable the pane inherits from the daemon, or a role command that sets `CODEX_HOME` itself. Either can put a seat on another login.
- A role with its own sandbox profile must be allowed to read and write the new login directory. marvel does not check this, so a policy's author has to.
- Two directories signed in to one account look like two accounts to marvel. Its readings would show both near the limit.
