# A seat's write scope: codex runs without its own sandbox, and marvel's profile limits writes

- **Status:** design, 2026-12-23. The key and its profile block (W1) are built in marvel#1848; the codex launch change (W2) is not. It answers marvel#1787 and piece 3 of marvel#1725 for writes only.
- **Scope:** darwin seats. The key is generic; codex is the only harness whose launch changes.
- **Read at:** marvel 76b1de36; codex 0.154.0 and 0.160.1 source (`openai/codex`, tags `rust-v0.154.0` and `rust-v0.160.1`). Nothing was run under `sandbox-exec` for this note. Section 9 lists what must be measured.

## 1. Why

macOS refuses a sandbox inside a sandbox. A codex role therefore has one protection or the other today: codex's own write scope with `tcc_deny = false`, or marvel's privacy-folder deny with every local command failing.

The operator chose option 1 of dir1204-1, in director's words: "codex seats run with codex's own sandbox off, and marvel's profile carries the write scope as well as the privacy deny". The acceptance line is that no codex seat is ever without both protections. Where a role's codex sandbox also keeps its commands off the network, that counts as a protection as well.

## 2. The rule that keeps both

**One value decides both.** When marvel plans a launch, a role that declares `write_paths` gets a write rule in its staged profile, and only then does the codex adapter turn codex's sandbox off. The adapter reads one field, `LaunchContext.WriteScoped`. marvel sets it only when the staged file, read back from disk, holds both the write block and the privacy block.

- If either block is missing or cannot be staged, the launch is held with a reason. It never falls back to the raw command or to the privacy deny alone, as a seat with only that deny does today. The manager's switch for the privacy deny being off, no `sandbox-exec` and a role that opts out are three such reasons, checked at every start and not only at apply.
- If the team, role or workspace is gone when the launch is planned, it is held too: `unwrappedProfiledLaunch` covers a role with `write_paths` as it covers one with `sandbox_profile`.
- A role that does not declare `write_paths` starts exactly as it does now.
- No flag in a role or a wrapper script can widen the result, because the kernel applies it. A wrapper that adds `-s workspace-write` back makes that seat's commands fail; it does not free them.

**A leftover codex server must not be reachable.** codex can leave a server running in a seat's home after its pane ends, and a new codex may attach to it (`docs/design/codex-account-failover.md`, section 1). A server started before the change runs under no marvel profile. A new seat attached to it, with codex's sandbox off, would have neither protection. So a codex home belongs to one login **and one write scope**: marvel#1834 records homes by seat and login, and this adds a digest of the rendered write rule to that record. The rule names the home and, in the handoff folder, the session, so the digest is taken with a fixed word in the place of each. The same seat started again with the same scope keeps its home. A successor is a new session and gets a new one, as marvel#1834 has it. A changed scope gets a new home, and with it a new socket name. The terminal form also starts with `--no-daemon` on a codex that has the flag, as a second guard. This work is built on marvel#1834.

## 3. What a role declares

```toml
[[team.role]]
name = "reviewer"
workdir = "/path/to/run/reviewer"
write_paths = ["."]          # the working directory
```

| Value | Meaning |
|---|---|
| absent | No write rule. Today's behavior |
| `[]` | Nothing beyond what every seat needs (section 4). A read-only reviewer |
| `["."]` | The working directory as well |
| more entries | A clean absolute path, or one relative to the working directory; a folder with everything in it, or one file |

Refused when the manifest is applied:

- `write_paths` with `tcc_deny = false`. The only reason to opt out is a tool that starts its own sandbox, and that fails under this profile too;
- on a codex role: `permissions`, or any argument `OverridingArg` names (`-s`, `-a`, a `sandbox*` or `approval*` key and the rest). marvel sets both;
- `write_paths` with a container placement;
- an entry, or the role's working directory, that is not written as its real path. The real path is the one the system reports for the opened file (`F_GETPATH`), letter case included. The message names it, so the author can write that. On macOS `/tmp` is a link, for one; Measured on macOS 26.5.2: a path through `/System/Volumes/Data` comes back in its short form, letter case and Unicode form come back as stored, and links are followed, so real paths compare as text.
- a one-file entry whose file has more than one hard link;
- an entry that is not clean, or that holds a quote, a backslash or a control character, DEL included;
- an entry that is, or lies inside, a protected path of another entry (section 5: `.git`, `.agents`, `.codex`, `.aws`, in any letter case), because the rule would refuse writes there all the same. The one exception is the `.git` folder of the role's own clone (section 4), listed whole; an entry inside that folder is refused too;
- an entry that is, or contains, the user's home, marvel's home or `/`, and any entry inside marvel's home. That folder holds other seats' homes, tokens and staged profiles. Every path in these comparisons, the home, marvel's home and other roles' paths included, is taken as its real path.

**One exception, for the handoff folder and never for an entry.** The handoff folder may be `<marvel home>/seats/<session>`, where `<session>` is this seat's own session name. At apply, a handoff path inside marvel's home is refused unless it is exactly `<marvel home>/seats/{session}/<file name>`. At start, the launch is held unless the filled path names this session and no other live session, in any workspace, has the same folder. `seats/` itself, another session's folder, a folder further down and every other place in marvel's home stay refused.

**A scoped role never starts without its rule.** A `write_paths` key written with no value is refused, not read as absent. A session built from a role that calls for a sandbox is held if that role is gone at the launch. `marvel run-sandboxed` refuses a seat of a scoped role that holds no write rule.

**More refusals.** Each per-session handoff folder has one live owner, inside marvel's home or not. A handoff folder in a protected name is refused. Every apply, and `marvel run`, checks new roles against the stored git folders. No write path is, holds or lies in a harness home base. `~/` in a handoff path is the home marvel reads the handoff from.

**Checks compare with what each live seat was started with.** A launch records the seat's write scope and its per-session handoff folder, and a seat's record is stored before it starts; a start whose record cannot be written stops. Apply, `marvel run` and a start check against that record as well as the stored roles. A seat of another role that would reach a live seat's clone, when that seat holds its git folder, is refused. A seat launched before marvel kept the record claims no clone. It holds a new per-session handoff folder outside marvel's home only when the folder could be its own: the folder carries its name, its role's template gives that folder, or its role is gone or its template cannot be read. The refusal names the seat. A live seat of a renamed role is such a seat: apply without the old role (or scale it to 0), wait for the seat to end, then apply again. An apply replaces a team's whole role list, so no stored role of that team is checked against it.

**A role's own profile file can't be in a write path.** This covers the `sandbox_profile` file of any role: the path the role names, where it leads, and every link on the way to it. An entry that covers any of these is refused at apply and held at the start. A handoff folder that does holds the start, since the folder is the seat's own only then. A role's guard file can't be in a write path either, under the same check. A profile path that cannot be followed to its end is refused.

**A role's own profile.** It cannot use `import` or an allow that names one file-write operation together with `write_paths`: a later deny of the whole class may not take such an allow back, and what an import brings in cannot be read. The text is read form by form, and a profile that cannot be read that way is refused too: a regex or a backslash string can't be judged.

**Recorded at apply.** marvel records each entry's real path and its kind (folder or file) with the role, and renders the profile from that record. An entry that does not exist is refused. Every apply runs every refusal again, for entries that did not change too. Nothing is followed, so the scope moves only when somebody writes another path in the manifest.

Held when the seat starts: an entry, or the role's working directory, that is no longer its real path or no longer the recorded kind, the working directory also when every entry is absolute and outside it, and any path in the rule, from any source, that fails `sbplPathSafe` (`internal/session/tcc_deny.go`). The privacy block drops such a path; this block never drops one. The session's record shows the paths it started with.

## 4. What every scoped seat gets without asking

| Path | Why |
|---|---|
| The seat's private harness home | codex keeps its sessions, databases, logs and control socket there |
| `<home>/tmp`, set as `TMPDIR` and `TMPPREFIX` | `/tmp` and the user's shared temp folder stay closed, as `exclude_slash_tmp` and `exclude_tmpdir_env_var` have them today. A role that sets its own `TMPDIR` must put it inside its scope, or the launch is held |
| `<home>/director-state`, set as `DIRECTOR_STATE` | The director shim writes its drain stamp and log there. This is what a profile that names the shim gets today |
| The folder of the role's `shift.handoff` path | Without it the seat cannot hand off. `{session}` must be in the folder part of the path, so that each seat has its own; the refusals in section 3 apply to that folder, with the one exception named there. marvel keeps nothing of its own in `seats/`. It reads a handoff there without following a link, and refuses to write one through a link. marvel makes it before the start, with mode 0700 and without following a link, and makes `seats/` the same way when it is missing, and holds the launch if any part of its path is one. Any other handoff path must be covered by `write_paths`, or the manifest is refused. `examples/auto-shift.toml` has the name in the file part and would need that change before it could use this key |
| The login's `auth.json`, when the home links to it: its contents only | marvel takes the path from the login's directory and not from the link, and holds the launch if any part of that path is a link. The seat may rewrite the file in place. It may not remove, replace or create it, or change its mode, owner, flags, times, access list or extended attributes. codex refreshes its login by rewriting that file in place (`login/src/auth/storage.rs`, both versions). A refused write there could lose the login for every seat that shares it. See ruling 2 |
| `/dev` | Terminals and `/dev/null`, as in `examples/sandbox/goose-ollama.sb` |

**Git's folder is not on this list.** codex's own sandbox keeps `.git` read-only today, including the folder a worktree points to (`protocol/src/permissions.rs`, `default_read_only_subpaths_for_writable_root`).

**A role that commits works in its own clone,** so that nobody else runs git there. It lists the `.git` folder of that clone, and gets these names in it and nothing else:

| Kind | Names |
|---|---|
| Folders | `objects/`, `refs/`, `logs/` |
| Files | `index`, `HEAD`, `ORIG_HEAD`, `COMMIT_EDITMSG`, `FETCH_HEAD`, `AUTO_MERGE`, `packed-refs`, each with its `.lock`; `packed-refs.new` |
| One pattern | `next-index-<pid>.lock`, rendered as `(regex #"^<git folder>/next-index-[0-9]+\.lock$")` with the folder's name escaped, because the number is not known when the profile is staged |

The profile refuses to make a symlink at any of these names or under the folders, and marvel refuses a clone that holds one there. Everything else in the folder stays closed, settings, hooks and submodules included. In a scratch repository with git 2.50.1, `git add`, `git commit`, `git commit -- <file>`, `git fetch`, `git switch`, `git push` and a fast-forward pull wrote only these names at the top of the folder.

**Pulls are fast-forward only.** A pull that merges or rebases writes other names, and those stay closed.

A listed git folder is refused at apply, and holds the launch when it is found later, unless all of these are true:

- it is the `.git` folder at the top of the role's own working directory. A worktree's `.git` is a file, so a worktree is refused;
- the role has one replica, and no other role has a working directory or an entry that is in the clone, is the clone or contains it. That covers every team on the daemon and runs at each apply, whichever role is applied last;
- the clone has no worktrees, no `objects/info/alternates` and no object file with more than one hard link. `git clone` from a local path shares files by default; a clone from the remote, or one made with `--no-hardlinks`, does not;
- it has no symlink at a granted name or under a granted folder;
- it is not shallow and does not use `reftable`, because those write other names.

`gc.pid` and `gc.log` stay closed, so git's own cleanup does not run in the seat. git warns about it and goes on; that warning is accepted.

**During a shift** the old and the new seat of the role are in the clone together, because marvel drains the old one only when the new one is ready (`internal/team/controller.go`). That is accepted, and "one replica" counts the manifest and not this overlap. Each seat keeps the scope it started with, and neither gains anything from the other: both belong to one role and one clone. git's own lock files keep two writes apart, so a command can fail with `index.lock` and be run again. The new seat is asked to commit nothing until it has read the old one's handoff; marvel does not enforce that. git may give a new object a second link for a moment, so the start check looks again before it holds a launch for that.

## 5. The rendered rule

It only denies, so the rule in `seat-tcc-deny.md` holds as written: "The block never contains an allow rule".

```
(deny file-write*
  (require-not (require-any
    (subpath "<harness home>") (subpath "<handoff folder>") (subpath "/dev")
    (literal "<login file>")
    (subpath "<each write path>") <each granted git name>)))
(deny file-write* (require-all
  (require-any (literal "<each protected path>") (subpath "<each protected path>"))
  (require-not (require-any <each granted git name>))))
(deny file-write-unlink (require-any
  (literal "<each write path>") (literal "<handoff folder>") (literal "<login file>")
  (literal "<each granted git folder>") (literal "<each folder on the way>")))
(deny file-write-create file-write-unlink file-write-mode file-write-owner
  file-write-flags file-write-times file-write-acl file-write-xattr file-write-setugid
  (literal "<login file>"))
(deny file-link (literal "<login file>"))
(deny file-write-create (require-all (vnode-type SYMLINK)
  (require-any <each granted git name>)))
(deny system-fcntl (fcntl-command 80 110))
```

Protected names follow the volume's own case folding: each letter is matched in every form the volume folds to it, written as an alternation of strings and not as a byte class. The third rule also names the seat's harness home, and the home is checked again when the profile is rendered. It is compared by the folder and its resolved path, once at the render and once as the last act before the launch; with nothing to compare, the start is held. One window remains. The rule names a path, and `sandbox-exec` reads it after that last comparison, so a process of the same user that can write the folder holding the home could replace the home in between, and the rule would then allow writes to whatever is at that path. A scoped seat cannot write that folder. A seat with no `write_paths`, or any other process of the user, can. A protected path that is a link is held when it does not resolve, or when its target or a link on the way is where the seat may write. Links are resolved one part at a time, and after the first link every part passed is compared with the write paths. If M2 shows that the kernel does not match the folded forms, the fallback is to hold a start while a write path has no such protected name yet, so that the name cannot be made.

A start does not look for hard links that are already inside a write path. Only a listed file and a listed git folder's objects are checked for them.

A folder that holds a link, renamed under `objects`, `refs` or `logs`, is accepted. The seat gains nothing, the next start holds, and the role stays down until a person removes the link. A rule against the rename would refuse moves git makes itself.

A rule or an exception with nothing to name is left out; the block never holds an empty `require-any`. With no git folder listed, the second rule has no `require-not` and the fifth rule is absent. With `[]` the second rule is absent, with no login link the fourth is, and the third is when it would name nothing.

- **Second rule, the protected paths:** `.git`, `.agents`, `.codex` and `.aws` at the top of each write path, as codex protects them today, and each listed git folder. The names granted in section 4 are the only opening, and only in a listed one.
  - Each is denied as a path and with everything beneath it, whether or not it exists when the seat starts. codex renders the same pair.
  - One that is a symlink is denied at its own path and at the path it resolves to, as codex does.
  - The names hold in any letter case, because the default macOS file system ignores case. The renderer adds a `regex` form for the name; M1 shows that it loads.
- **Third rule, what must stay in place:** each write path (folder or file), the handoff folder, the login file, the granted git folders, and each folder between a write path and a protected or granted path inside it, cannot be removed or renamed. The granted git files are left out, because git replaces them by renaming its lock file. marvel builds their paths from the recorded git folder and these fixed names, and follows no link there. codex carries this rule for folders. So a one-file entry is written in place; a tool that saves by replacing the file needs the folder as its entry.
- **Fourth rule:** the login file is written in place and nothing more (section 4), and no hard link to it is made (`file-link`). The operation's name compiles; whether the rule holds is what M2 shows.
- **Fifth rule:** no symlink at a granted git name (section 4).
- **Sixth rule:** codex's source says these two calls change a file through a read-only descriptor and pass by `file-write*`.

**Open files.** A scoped seat, and a command under `run-sandboxed`, starts with descriptors 0, 1 and 2 only, and each is its terminal, a pipe or `/dev/null`. The launch closes any other before `sandbox-exec` starts.

**Order in the profile:** the role's own `sandbox_profile` text if it names one, then this block, then the privacy-folder block, last as it is today. Seatbelt lets the later rule win and neither block allows anything, so a role's profile can only be narrowed. `LaunchContext.SandboxProfile` stays empty for a role with no profile of its own: the goose and opencode adapters read it as containment, and this limits writes only.

**`marvel run-sandboxed`** composes the role's profile, the request and the privacy block outside the seat. It must add this block too, for a seat with both a `sandbox_profile` and `write_paths`. It takes the scope recorded on the session when it started, not the role as it stands now, so a run always has the seat's own limits. A run uses the profile the seat started with; a seat with none on record has the role's file checked as a start checks it.

**Staging moves.** The profile is staged today before the harness home is made. This block names that home and the login link, so a scoped profile is staged after `prepareSessionHome` and before `adapter.Prepare`.

## 6. What codex is started with

`-s danger-full-access`, with approvals `never`: `-a never` for the terminal form, `-c approval_policy="never"` for `exec`. From source, that sandbox mode has network on and an unrestricted file policy, and codex then selects no sandbox (`should_require_platform_sandbox`, `sandboxing/src/policy_transforms.rs`, read at 0.160.1). `--dangerously-bypass-approvals-and-sandbox` is not used, because it also changes approvals.

Three differences from today:

- **The whole seat is covered.** codex's sandbox wraps the commands the model runs. marvel's profile also wraps codex itself, the director shim and the hooks. That is stricter, and it is why section 4 exists.
- **Network is not limited.** Where a role's codex sandbox blocks the network today (`-s read-only`, or `workspace-write` without `network_access=true`), its commands would gain it. That is a protection too, so **such a role is not changed under this design**. marvel cannot supply the limit here: one profile covers codex and its commands, codex needs the network to reach its model, and a seatbelt network rule can name `localhost` or any host, not one server. A later design could allow only a local proxy that forwards to the model and the bus. See ruling 3.
- **Other limits.** codex's profile also limits things other than file writes. Which of them marvel's block carries is ruling 4, which is open.

A helper that starts `codex sandbox` from inside the seat fails under this profile, as any nested sandbox does. A role that uses one changes to the plain command in the same manifest change.

## 7. How it shows

- **A refused write** fails in the seat with `Operation not permitted`. macOS also logs a sandbox denial that names the program and the path; the exact line is measurement M7.
- **`marvel describe session`** shows the write scope in force: the paths and the profile's sha256.
- **`marvel doctor`** warns about each codex role on darwin that lacks either protection, so what is left of the change-over can be counted. It reports an error for a running codex seat with codex's sandbox off and no write rule, which should never occur.
- **A held launch** uses the standing `#sandbox` record and `session.sandbox-refused`, and ends by itself when its cause is fixed.

**Linux:** a role with `write_paths` is refused, with a message that says the key works on macOS only. codex's own sandbox does not clash with marvel there, so those roles keep it. The privacy deny does nothing on Linux without saying so; a declared write limit must not.

## 8. What it does not stop

- **Reading.** The seat can read what the user can, apart from the privacy folders, as today.
- **Other processes.** It limits the seat's own processes and what they start, not what a separate process does.
- **Changing the seat's own home.** The seat's commands can now write codex's home, its `config.toml` and rules file included. The write rule is held by the kernel and not by those files, so this does not widen the scope.
- **Harm inside its own clone.** A role that commits can move any branch in that clone and remove its objects. A clone made from this one with `--shared` or `--reference` borrows those objects and would lose them too; nothing records such a clone.
- **Another user of its clone.** Nothing here protects a person or process that runs git in that clone from outside the seat.
- **Writing to another terminal** of the same user through `/dev`.

## 9. To measure, outside any seat

A seat under the default deny cannot start `sandbox-exec`, so these need a shell that marvel did not start. Each uses a scratch home and no real login unless it says so. The full case list for M1 and M2 is in the notes of aae-orc-bzt6v.

| # | Question | Holds up |
|---|---|---|
| M1 | Does the section 5 text load, the `regex` form included, in its shortest form (`[]`, no handoff, no login link), with a write path and no git folder, and in full, allow each listed path and refuse a sibling, `/tmp` and the home? The seat's own `seats/<session>` is writable; `seats/` itself, another folder in it, and marvel's `run`, `state` and `p` folders are refused. | W1 merge |
| M2 | Are these refused: a write through a symlink that points out; making a hard link whose source is a file outside the scope and whose new name is in a write path or a granted git folder (a write through a link that was there before the start is reported, not judged); a rename of a write path, of a listed git folder and of a folder on the way? Each protected path, both absent and present at the start, made as a file and as a folder, and in another letter case? On an outside file: truncate, `chmod`, `chown`, an extended attribute, and calls 80 and 110? Removing, renaming, replacing and swapping (`renamex_np` with `RENAME_SWAP`) each path the third rule names? A change of mode, owner, flags, times, access list or extended attribute on the login file? A symlink made at, or renamed to, each granted git name? The same operations inside the scope must work. Is a hard link to the login file refused, and are the protected names refused in each spelling the volume folds to them, and the harness home renamed or swapped? A role's own narrower allow is reported only. | W1 merge |
| M2b | Which descriptors does the first process of a scoped seat hold, in the terminal form, the headless form and under `run-sandboxed`? | W1 merge |
| M3 | Does codex with `-s danger-full-access` run a command under the profile with no nested sandbox, on each version the fleet runs? | W2 merge |
| M4 | Does a login refresh through the `auth.json` link succeed with the file's contents alone writable? Made-up file and a local token server, never a real login | W2 merge |
| M5 | Do the director shim, the codex hook and `marvel` reach the bus and the daemon's socket? | W2 merge |
| M6 | What else does codex try to write in one full turn, by the denial log? Its shared socket folder under `/tmp` (0.160.1) is one candidate | the first role |
| M7 | The text of the denial line, and how to read it for one seat | W3 merge |
| M8 | Does a login helper that reads the Keychain through `/usr/bin/security` still work? | the first role that uses one |
| M9 | Do `git status`, `git fetch`, `git commit`, `git commit -- <file>`, `git pull --ff-only`, `git switch` and `git push` work in the role's own clone with its git folder listed, with no more than a warning about `gc.pid` or `gc.log`? What does a pull that must merge or rebase print, and does it leave the clone usable? | the first role that lists one |

Call 80 fails with `ESTALE` with no profile on macOS 26.5.2, whatever its argument. A refusal by the profile is `EPERM`, so M2 can still tell the two apart.

## 10. Red tests

**W1, key and rule**
- `TestWritePathsRefusals`: each refusal in section 3, by name, for an entry and for the handoff folder. Also: the home named through `/System/Volumes/Data`, marvel's home in another letter case, and an entry naming the real place of a marvel home that is itself a link.
- `TestScopeRecordedAtApply`: for a folder entry, a file entry, an entry inside another, the handoff folder, the login file, and the working directory of a role whose entries are all absolute and outside it: put a link in the path or change its kind, then start again, as the same session and as a successor. The launch is held.
- `TestApplyFollowsNoLink`: a link at each part of an entry's path is refused, with the real path named: for a new entry inside the role's present scope, for an entry inside another role's scope, and for an unchanged entry when the same manifest is applied twice with a link put there between.
- `TestListedGitFolder`: each condition in section 4, by name, at apply and at start. The other role's path is in, is and contains the clone, in the same team and in another, applied before this role and after it. A symlink is put at a granted name and inside a granted folder. A shift with the old seat still running starts the new one, and an object that has a second link only at the first look does not hold it.
- `TestScopedRoleGoneHoldsLaunch`: the team, the role or the workspace goes between the check and the launch.
- `TestWriteBlockPathSafety`: a quote, a backslash, a newline, DEL, another control character and a relative path, through each source of a path (an entry, the workdir, the harness home, the handoff folder, the `auth.json` target, a git folder). A manifest entry is refused at apply; any other holds the launch. No profile is staged.
- `TestWriteBlockProtectedPaths`: for each protected path, the pair, the resolved target, the any-case form and every folder on the way, with entries nested in each other.
- `TestScopedDescriptors`: a file opened by the parent before the launch is not open in the seat or under `run-sandboxed`.
- `TestWriteBlockOnlyDenies`: no `allow` form, for every combination of entries.
- `TestWriteBlockNoEmptyForm`: for every combination of entries, handoff, login link and git folder, no `require-any`, `require-all` or `require-not` is empty and no rule lacks its filter.
- `TestWriteBlockOrder`: after a role's own `(allow file-write*)`, with and without a filter, and before the privacy block. An allow that names one operation is refused (`TestOwnProfileWithNarrowerAllow`).
- `TestWriteBlockPaths`: section 4's tables; a listed git folder opens the names in section 4 and no other. For the pattern: `next-index-1.lock` and `next-index-99999.lock` are open; `next-index-.lock`, `next-index-1a.lock`, `next-index-1.lock.x`, `next-index-1.lock/x`, `xnext-index-1.lock` and the same name in a folder below are closed.
- `TestScopedLaunchHeldWhenUnstaged`: no `sandbox-exec`, a missing entry, an unwritable profile folder, a command that is not simple, a `TMPDIR` outside the scope and a failed `Prepare` each hold the launch, and no command runs.
- `TestRunSandboxedCarriesWriteBlock`: also after the role was changed under a running seat; the run carries the block the seat started with.
- `TestAbsentKeyChangesNothing`: the staged profile and command are byte for byte today's.
- `TestHandoffFolderInMarvelHome`
  - accepted: `~/.marvel/seats/{session}/handoff.md`, and the same under a `MARVEL_HOME` that is set to another real path. The block names `<marvel home>/seats/<session>` once in the first rule and once in the third, and no other path in marvel's home except the seat's own harness home.
  - refused at apply, each with its reason: `~/.marvel/{session}/h.md`, `~/.marvel/seats/h.md`, `~/.marvel/seats/x/{session}/h.md`, `~/.marvel/seats/{session}/x/h.md`, `~/.marvel/seats/a-{session}/h.md`, `~/.marvel/run/{session}/h.md`, `~/.marvel/state/seats/{session}/h.md`, and a fixed name in place of `{session}`.
  - refused at apply as an entry of `write_paths`: `~/.marvel/seats`, and `~/.marvel/seats/<this session>`.
  - held at start: the session's folder is a link, `seats/` is a link, the folder is a file, and a second live session with the same name in another workspace. The same name on a session that has ended does not hold it.
- `TestSeatsFolderIsNotMarvels`: no path that `paths.Layout` returns is `seats/` or lies inside it, so a later marvel folder cannot land where a seat may write.
- `TestScopedHandoffPut`: `handoff.put` still writes the file for a scoped seat, and refuses when the seat has put a link at the file's name.

**W2, codex**
- `TestCodexSandboxOffOnlyWhenScoped`: across every mix of key, `tcc_deny`, host and staging result, the launch line has `danger-full-access` exactly when the staged file has both blocks. A write block with no privacy block, for each reason in section 2, holds the launch.
- `TestCodexHomeChangesWithScope`: the same seat and login with a changed scope gets a new home, the same seat started again with its scope unchanged keeps its home, a successor gets a new one, and a stand-in server left in the old one is never at the new seat's socket.
- `TestCodexScopedHeadlessAndTerminal`: the approval flag for each form.

**W3, report**
- `TestDescribeShowsWriteScope`, `TestDoctorCodexProtections`: a role with one protection warns, a role with both does not, and sandbox off with no rule is an error.

The real `sandbox-exec` tests for M1, M2 and M2b keep one row for each case in section 9 and go beside `run_real_exec_darwin_test.go`, and skip inside a seat as those do.

## 11. Pieces and order

Flat tickets, filed when this is accepted.

| Piece | Depends on | Lanes |
|---|---|---|
| W1: `write_paths`, the rule, staging and `run-sandboxed` | none | two |
| W2: the codex launch and one home per scope | W1, marvel#1834 | two |
| W3: `describe` and `doctor` | W1 | one |
| W4: one manifest change for each codex role | W2 installed, and the measurements its row names | the team's own supervisor |

**The change-over**

1. Install the marvel that has W1 to W3. No role has the key, so nothing changes, and each codex role keeps codex's sandbox and its `tcc_deny = false`.
2. Change one role that has no live work. In one edit, add `write_paths`, remove `tcc_deny = false`, and remove every sandbox and approval argument. Apply it, and let the seat start fresh.
3. Check inside that seat: a write in its scope works; a write beside it is refused; `ls ~/Pictures` is refused; one model turn, one bus message and one handoff work.
4. Then change the others, one at a time, with the same check. Leave out every role whose commands have no network today (section 6).
5. To go back, restore the old role block. The next start has codex's sandbox and `tcc_deny = false` again.
6. Before installing a marvel older than this one, do step 5 for every changed role and replace its seats.

**At no step does a seat have neither.** Before its change, a role has codex's write scope and no privacy deny, as now. After it, a role has both, or its seat does not start.

**A running seat keeps what it started with.** When marvel restarts, it adopts a recorded seat that is still running and does not start it again (`internal/session/manager.go`, `reconcilePrefix`). Installing the new marvel therefore changes nothing for that seat: it keeps codex's sandbox and has no privacy deny until it is replaced. A role counts as changed only when every one of its seats has been replaced and has passed the check in step 3.

**If the steps are done out of order,** an older marvel ignores `write_paths`. The role then starts under the privacy deny with codex's own sandbox on, and its commands fail. It is broken and not exposed.

**A role needs more than the common edit when:**

- `command` is `sh` with a script: marvel puts its flags before the role's arguments, so they would go to `sh`. Name codex as the command; `workdir` already sets the folder;
- a wrapper script writes a log outside the seat's folder: list that file;
- a helper calls `codex sandbox`: use the plain command.

## 12. Rulings

Director answered 1 and 3 on 2026-12-23. Rulings 2 and 4 are open with the operator. Ruling 4 decides part of W1's rule. The recommendations are valid until 2027-01-06; the architect role re-checks them then.

1. **The key's name, `write_paths`:** yes. It is a new public manifest key.
2. **May a scoped seat write the login file its `auth.json` links to?** Recommended: yes. codex needs it to keep the login alive. The cost is that the seat's commands can write that file too, which codex's sandbox prevents today, because the kernel does not tell codex from a command it started. Needed before W2 merges. A role that signs in another way has no link and is not affected.
3. **Codex roles whose commands have no network today:** they keep codex's own sandbox, and `tcc_deny = false`, until a local proxy is designed. They cannot have the write scope, the privacy deny and no network at once before that.
4. **Which of codex's limits other than file writes does marvel's block carry?** Open. No role changes before it is answered.
