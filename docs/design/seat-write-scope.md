# A seat's write scope: codex runs without its own sandbox, and marvel's profile limits writes

- **Status:** design, 2026-12-23. Nothing here is built. It answers marvel#1787 and piece 3 of marvel#1725 for writes only.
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

**A leftover codex server must not be reachable.** codex can leave a server running in a seat's home after its pane ends, and a new codex may attach to it (`docs/design/codex-account-failover.md`, section 1). A server started before the change runs under no marvel profile. A new seat attached to it, with codex's sandbox off, would have neither protection. So a codex home belongs to one login **and one write scope**: marvel#1834 records homes by seat and login, and this adds a digest of the rendered write rule to that record. The rule names the home and, in the handoff folder, the session, so the digest is taken with a fixed word in the place of each. A successor with the same scope keeps the home. A changed scope gets a new home, and with it a new socket name. The terminal form also starts with `--no-daemon` on a codex that has the flag, as a second guard. This work is built on marvel#1834.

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
- an entry that is not clean, or that holds a quote, a backslash or a control character, DEL included;
- an entry that is, or contains, the user's home, marvel's home or `/`, and any entry inside marvel's home. That folder holds other seats' homes, tokens and staged profiles.

**Resolved once, at apply.** marvel resolves each entry through its symlinks when the manifest is applied, runs the refusals above on the result, and records the resolved path and its kind (folder or file) with the role. The profile is rendered from that record. An entry that does not exist is refused.

Held when the seat starts: an entry that no longer resolves to the recorded path or is no longer the recorded kind, and any path in the rule, from any source, that fails `sbplPathSafe` (`internal/session/tcc_deny.go`) once resolved. The privacy block drops such a path; this block never drops one. To move an entry on purpose, apply the manifest again. The session's record shows the resolved paths it started with.

## 4. What every scoped seat gets without asking

| Path | Why |
|---|---|
| The seat's private harness home | codex keeps its sessions, databases, logs and control socket there |
| `<home>/tmp`, set as `TMPDIR` and `TMPPREFIX` | `/tmp` and the user's shared temp folder stay closed, as `exclude_slash_tmp` and `exclude_tmpdir_env_var` have them today. A role that sets its own `TMPDIR` must put it inside its scope, or the launch is held |
| `<home>/director-state`, set as `DIRECTOR_STATE` | The director shim writes its drain stamp and log there. This is what a profile that names the shim gets today |
| The folder of the role's `shift.handoff` path | Without it the seat cannot hand off. `{session}` must be in the folder part of the path, so that each seat has its own; the refusals in section 3 apply to that folder. marvel makes it before the start and holds the launch if it is a symlink. Any other handoff path must be covered by `write_paths`, or the manifest is refused. `examples/auto-shift.toml` has the name in the file part and would need that change before it could use this key |
| The login's `auth.json`, when the home links to it: its contents only | marvel takes the path from the login's directory and not from the link, and holds the launch if the file is itself a link. The seat may rewrite the file in place and may not remove, replace or create it. codex refreshes its login by rewriting that file in place (`login/src/auth/storage.rs`, both versions). A refused write there could lose the login for every seat that shares it. See ruling 2 |
| `/dev` | Terminals and `/dev/null`, as in `examples/sandbox/goose-ollama.sb` |

**Git's shared directory is not on this list.** A worktree keeps its index and objects in the main clone's `.git`, and codex's own sandbox keeps `.git` read-only today, including the folder a worktree points to (`protocol/src/permissions.rs`, `default_read_only_subpaths_for_writable_root`). A role that commits or fetches lists that directory, and gets these names in it and nothing else:

| Where | Names |
|---|---|
| The git directory | `objects/`, `refs/`, `logs/`, `packed-refs`, `FETCH_HEAD` |
| The working directory's own folder in it (`worktrees/<id>`, or the git directory itself for a plain clone) | `index`, `HEAD`, `ORIG_HEAD`, `COMMIT_EDITMSG`, `logs/` |

Each file comes with its `.lock`, and `packed-refs` with its `.new`. marvel knows a git directory by its `HEAD`, `objects` and `refs`; it reads `<id>` from the working directory's `.git` file and holds the launch unless that folder names the working directory back. Everything else stays closed, settings, hooks and submodules included, because git acts on those later, outside the profile, for whoever next uses the clone. In a scratch repository, `git add` and `git commit` in a worktree wrote only names in this table; M9 covers the rest.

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
  (literal "<login file>"))
(deny system-fcntl (fcntl-command 80 110))
(deny signal (require-not (target same-sandbox)))
(deny process-info* (require-not (target same-sandbox)))
(deny appleevent-send) (deny lsopen) (deny job-creation)
(deny user-preference-write)
(deny file-write* (require-all (regex #"^/dev/ttys[0-9]+")
  (require-not (extension "com.apple.sandbox.pty"))))
```

- **Second rule, the protected paths:** `.git`, `.agents`, `.codex` and `.aws` at the top of each write path, as codex protects them today, and each listed git directory. The names granted in section 4 are the only opening, and only in a listed one.
  - Each is denied as a path and with everything beneath it, whether or not it exists when the seat starts. codex renders the same pair.
  - One that is a symlink is denied at its own path and at the path it resolves to, as codex does.
  - The names hold in any letter case, because the default macOS file system ignores case. The renderer adds a `regex` form for the name; M1 shows that it loads.
- **Third rule, what must stay in place:** each write path (folder or file), the handoff folder, the login file, the granted git folders, and each folder between a write path and a protected or granted path inside it, cannot be removed or renamed. The granted git files are left out, because git replaces them by renaming its lock file. marvel builds their paths from the recorded git directory and these fixed names, and never resolves them. codex carries this rule for folders. So a one-file entry is written in place; a tool that saves by replacing the file needs the folder as its entry.
- **Fourth rule:** the login file is written in place and nothing more (section 4).
- **Fifth rule:** codex's source says these two calls change a file through a read-only descriptor and pass by `file-write*`.
- **The last six rules** put back limits that codex's profile has today (ruling 4): signals and process details only within the seat, no request to another program or to launchd to start something, no change of preferences, and no writing to a terminal the seat did not open. They bind codex and the director shim too, so M10 and M11 must pass. If one of them stops codex from working, that rule goes back to ruling 4 and is not dropped here.

**Open files.** A scoped seat, and a command under `run-sandboxed`, starts with descriptors 0, 1 and 2 only, and each is its terminal, a pipe or `/dev/null`. The launch closes any other before `sandbox-exec` starts.

**Order in the profile:** the role's own `sandbox_profile` text if it names one, then this block, then the privacy-folder block, last as it is today. Seatbelt lets the later rule win and neither block allows anything, so a role's profile can only be narrowed. `LaunchContext.SandboxProfile` stays empty for a role with no profile of its own: the goose and opencode adapters read it as containment, and this limits writes only.

**`marvel run-sandboxed`** composes the role's profile, the request and the privacy block outside the seat. It must add this block too, for a seat with both a `sandbox_profile` and `write_paths`. It takes the scope recorded on the session when it started, not the role as it stands now, so a run always has the seat's own limits.

**Staging moves.** The profile is staged today before the harness home is made. This block names that home and the login link, so a scoped profile is staged after `prepareSessionHome` and before `adapter.Prepare`.

## 6. What codex is started with

`-s danger-full-access`, with approvals `never`: `-a never` for the terminal form, `-c approval_policy="never"` for `exec`. From source, that sandbox mode has network on and an unrestricted file policy, and codex then selects no sandbox (`should_require_platform_sandbox`, `sandboxing/src/policy_transforms.rs`, read at 0.160.1). `--dangerously-bypass-approvals-and-sandbox` is not used, because it also changes approvals.

Three differences from today:

- **The whole seat is covered.** codex's sandbox wraps the commands the model runs. marvel's profile also wraps codex itself, the director shim and the hooks. That is stricter, and it is why section 4 exists.
- **Network is not limited.** Where a role's codex sandbox blocks the network today (`-s read-only`, or `workspace-write` without `network_access=true`), its commands would gain it. That is a protection too, so **such a role is not changed under this design**. marvel cannot supply the limit here: one profile covers codex and its commands, codex needs the network to reach its model, and a seatbelt network rule can name `localhost` or any host, not one server. A later design could allow only a local proxy that forwards to the model and the bus. See ruling 3.
- **Limits other than file writes go.** codex's profile refuses what it does not name; marvel's allows what it does not name. The base policy is the same at 0.154.0 and 0.160.1. Kept: the limits on file writes. The same as today: reading files, unless the role sets codex read limits of its own, and the network for a role that has it. No longer limited: signals to other processes, reading about other processes, asking other programs or launchd to start something, system services beyond a short list, changing preferences, the user's other terminals, hardware drivers, shared memory, system settings, and whatever macOS adds later. Which of these marvel's block puts back is ruling 4.

A helper that starts `codex sandbox` from inside the seat fails under this profile, as any nested sandbox does. A role that uses one changes to the plain command in the same manifest change.

## 7. How it shows

- **A refused write** fails in the seat with `Operation not permitted`. macOS also logs a sandbox denial that names the program and the path; the exact line is measurement M7.
- **`marvel describe session`** shows the write scope in force: the resolved paths and the profile's sha256.
- **`marvel doctor`** warns about each codex role on darwin that lacks either protection, so what is left of the change-over can be counted. It reports an error for a running codex seat with codex's sandbox off and no write rule, which should never occur.
- **A held launch** uses the standing `#sandbox` record and `session.sandbox-refused`, and ends by itself when its cause is fixed.

**Linux:** a role with `write_paths` is refused, with a message that says the key works on macOS only. codex's own sandbox does not clash with marvel there, so those roles keep it. The privacy deny does nothing on Linux without saying so; a declared write limit must not.

## 8. What it does not stop

- **Reading.** The seat can read what the user can, apart from the privacy folders, as today.
- **Other processes.** It limits the seat's own processes and what they start, not what a separate process does.
- **Changing the seat's own home.** The seat's commands can now write codex's home, its `config.toml` and rules file included. The write rule is held by the kernel and not by those files, so this does not widen the scope.
- **Harm inside a listed git directory.** A role that commits can move any branch in that clone and remove objects. List it only for a role that needs to commit or fetch.

## 9. To measure, outside any seat

A seat under the default deny cannot start `sandbox-exec`, so these need a shell that marvel did not start. Each uses a scratch home and no real login unless it says so.

| # | Question | Holds up |
|---|---|---|
| M1 | Does the section 5 text load, the `regex` form included, allow each listed path and refuse a sibling, `/tmp` and the home? | W1 merge |
| M2 | Are these refused: a write through a symlink that points out, a hard link to an outside file, a rename of a write path, of a listed git directory and of a folder on the way? Each protected path, both absent and present at the start, made as a file and as a folder, and in another letter case? On an outside file: truncate, `chmod`, `chown`, an extended attribute, and calls 80 and 110? Removing, renaming and replacing each granted path, a one-file entry and the login file included? The same operations inside the scope must work | W1 merge |
| M2b | Which descriptors does the first process of a scoped seat hold, in the terminal form, the headless form and under `run-sandboxed`? | W1 merge |
| M3 | Does codex with `-s danger-full-access` run a command under the profile with no nested sandbox, on each version the fleet runs? | W2 merge |
| M4 | Does a login refresh through the `auth.json` link succeed with the file's contents alone writable? Made-up file and a local token server, never a real login | W2 merge |
| M5 | Do the director shim, the codex hook and `marvel` reach the bus and the daemon's socket? | W2 merge |
| M6 | What else does codex try to write in one full turn, by the denial log? Its shared socket folder under `/tmp` (0.160.1) is one candidate | the first role |
| M7 | The text of the denial line, and how to read it for one seat | W3 merge |
| M8 | Does a login helper that reads the Keychain through `/usr/bin/security` still work? | the first role that uses one |
| M10 | Is each of these refused, with the same act working outside the profile first: a signal to a process outside the seat, its details, opening an app, an Apple Event, a launchd job, a preference change, and a write to another terminal? | W1 merge |
| M11 | Do one codex turn with a command in its own terminal, its login helper, the hooks, the director shim and a normal stop by marvel still work under those rules? | W2 merge |
| M9 | Do `git status`, `git fetch` and `git commit` work in a worktree with its git directory listed? | the first role that lists one |

## 10. Red tests

**W1, key and rule**
- `TestWritePathsRefusals`: each refusal in section 3, by name, for an entry and for the handoff folder, on the path as written and as resolved.
- `TestScopeRecordedAtApply`: for a folder entry, a file entry, an entry inside another, the handoff folder and the login file: change what the path resolves to or its kind, start again, both as the same session and as a successor, and the launch is held.
- `TestScopedRoleGoneHoldsLaunch`: the team, the role or the workspace goes between the check and the launch.
- `TestWriteBlockPathSafety`: a quote, a backslash, a newline, DEL, another control character and a relative path, through each source of a path (an entry, the workdir, the harness home, the handoff folder, the `auth.json` target, a git directory, a resolved symlink). A manifest entry is refused at apply; any other holds the launch. No profile is staged.
- `TestWriteBlockProtectedPaths`: for each protected path, the pair, the resolved target, the any-case form and every folder on the way, with entries nested in each other.
- `TestScopedDescriptors`: a file opened by the parent before the launch is not open in the seat or under `run-sandboxed`.
- `TestWriteBlockOnlyDenies`: no `allow` form, for every combination of entries.
- `TestWriteBlockOrder`: after a role's own `(allow file-write*)` and after a narrower one, `(allow file-write-data (literal ...))`, and before the privacy block.
- `TestWriteBlockPaths`: section 4's table, resolved through symlinks; a listed git directory opens the names in section 4 and no other, for a worktree and for a plain clone.
- `TestScopedLaunchHeldWhenUnstaged`: no `sandbox-exec`, a missing entry, an unwritable profile folder, a command that is not simple, a `TMPDIR` outside the scope and a failed `Prepare` each hold the launch, and no command runs.
- `TestWriteBlockOtherLimits`: each rule of ruling 4 is in the block, once, for every combination of entries.
- `TestRunSandboxedCarriesWriteBlock`: also after the role was changed under a running seat; the run carries the block the seat started with.
- `TestAbsentKeyChangesNothing`: the staged profile and command are byte for byte today's.

**W2, codex**
- `TestCodexSandboxOffOnlyWhenScoped`: across every mix of key, `tcc_deny`, host and staging result, the launch line has `danger-full-access` exactly when the staged file has both blocks. A write block with no privacy block, for each reason in section 2, holds the launch.
- `TestCodexHomeChangesWithScope`: the same seat and login with a changed scope gets a new home, an unchanged scope keeps its home, and a stand-in server left in the old one is never at the new seat's socket.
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

Director answered 1 and 3 on 2026-12-23. Rulings 2 and 4 are open with the operator. Ruling 4 decides part of W1's rule. Both recommendations are valid until 2027-01-06; the architect role re-checks them then.

1. **The key's name, `write_paths`:** yes. It is a new public manifest key.
2. **May a scoped seat write the login file its `auth.json` links to?** Recommended: yes. codex needs it to keep the login alive. The cost is that the seat's commands can write that file too, which codex's sandbox prevents today, because the kernel does not tell codex from a command it started. Needed before W2 merges. A role that signs in another way has no link and is not affected.
3. **Codex roles whose commands have no network today:** they keep codex's own sandbox, and `tcc_deny = false`, until a local proxy is designed. They cannot have the write scope, the privacy deny and no network at once before that.
4. **Which limits other than file writes does marvel's block put back?** Recommended: signals to other processes, reading about other processes, asking other programs or launchd to start something, changing preferences, and the user's other terminals. Given up: system services beyond codex's short list, drivers, shared memory, system settings, and what macOS adds later. Closing those would mean a list of what codex itself needs, kept for each codex and macOS version.
