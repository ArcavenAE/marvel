# A seat's write scope: codex runs without its own sandbox, and marvel's profile limits writes

- **Status:** design, 2026-12-23. Nothing here is built. It answers marvel#1787 and piece 3 of marvel#1725 for writes only.
- **Scope:** darwin seats. The key is generic; codex is the only harness whose launch changes.
- **Read at:** marvel 76b1de36; codex 0.154.0 and 0.160.1 source (`openai/codex`, tags `rust-v0.154.0` and `rust-v0.160.1`). Nothing was run under `sandbox-exec` for this note. Section 9 lists what must be measured.

## 1. Why

macOS refuses a sandbox inside a sandbox. A codex role therefore has one protection or the other today: codex's own write scope with `tcc_deny = false`, or marvel's privacy-folder deny with every local command failing.

The operator chose option 1 of dir1204-1, in director's words: "codex seats run with codex's own sandbox off, and marvel's profile carries the write scope as well as the privacy deny". The acceptance line is that no codex seat is ever without both protections. Where a role's codex sandbox also keeps its commands off the network, that counts as a protection as well.

## 2. The rule that keeps both

**One value decides both.** When marvel plans a launch, a role that declares `write_paths` gets a write rule in its staged profile, and only then does the codex adapter turn codex's sandbox off. The adapter reads one field, `LaunchContext.WriteScoped`, which is set after the profile is on disk and read back.

- If the rule cannot be staged, the launch is held with a reason. It never falls back to the raw command or to the privacy deny alone, as a seat with only that deny does today.
- A role that does not declare `write_paths` starts exactly as it does now.
- No flag in a role or a wrapper script can widen the result, because the kernel applies it. A wrapper that adds `-s workspace-write` back makes that seat's commands fail; it does not free them.

**A leftover codex server must not be reachable.** codex can leave a server running in a seat's home after its pane ends, and a new codex may attach to it (`docs/design/codex-account-failover.md`, section 1). A server started before the change runs under no marvel profile. A new seat attached to it, with codex's sandbox off, would have neither protection. So a codex home belongs to one login **and one write scope**: marvel#1834 records homes by seat and login, and this adds a digest of the rendered write rule to that record. A changed scope gets a new home, and with it a new socket name. This work is built on marvel#1834.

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
- an entry that is, or contains, the user's home, marvel's home or `/`, and any entry inside marvel's home. That folder holds other seats' homes, tokens and staged profiles.

Held when the seat starts: an entry that does not exist. Every path is resolved through its symlinks first, because the kernel compares real paths, and the seat's record shows the resolved ones.

## 4. What every scoped seat gets without asking

| Path | Why |
|---|---|
| The seat's private harness home | codex keeps its sessions, databases, logs and control socket there |
| `<home>/tmp`, set as `TMPDIR` and `TMPPREFIX` | `/tmp` and the user's shared temp folder stay closed, as `exclude_slash_tmp` and `exclude_tmpdir_env_var` have them today. A role that sets its own `TMPDIR` must put it inside its scope, or the launch is held |
| `<home>/director-state`, set as `DIRECTOR_STATE` | The director shim writes its drain stamp and log there. This is what a profile that names the shim gets today |
| The folder of the role's `shift.handoff` path, when that path contains `{session}` | Without it the seat cannot hand off. A handoff path with no `{session}` must be covered by `write_paths` |
| The file `auth.json` links to, when the home has that link | codex refreshes its login by rewriting that file in place (`login/src/auth/storage.rs`, both versions). A refused write there could lose the login for every seat that shares it. See ruling 2 |
| `/dev` | Terminals and `/dev/null`, as in `examples/sandbox/goose-ollama.sb` |

**Git's shared directory is not on this list.** A worktree keeps its index and objects in the main clone's `.git`, and codex's own sandbox keeps `.git` read-only today, including the folder a worktree points to (`protocol/src/permissions.rs`, `default_read_only_subpaths_for_writable_root`). A role that commits or fetches lists that directory. Even then `hooks/`, `config` and `config.worktree` in it stay closed, because a program written there would run later, outside the profile, for whoever next uses the clone.

## 5. The rendered rule

It only denies, so the rule in `seat-tcc-deny.md` holds as written: "The block never contains an allow rule".

```
(deny file-write*
  (require-not (require-any
    (subpath "<harness home>") (subpath "<handoff folder>") (subpath "/dev")
    (literal "<auth.json target>")
    (subpath "<each write path>"))))
(deny file-write* (subpath "<write path>/.git") (subpath "<write path>/.agents")
                  (subpath "<write path>/.codex") (subpath "<write path>/.aws"))
(deny file-write* (subpath "<listed git dir>/hooks") (literal "<listed git dir>/config")
                  (literal "<listed git dir>/config.worktree"))
(deny file-write-unlink (require-all (vnode-type DIRECTORY)
  (require-any (literal "<each write path>") (literal "<listed git dir>"))))
(deny system-fcntl (fcntl-command 80 110))
```

- **Second rule:** what codex protects at the top of each writable folder today. A listed git directory is left out of it.
- **Fourth rule:** without it, a seat could rename a folder, move a protected path away with it and make a new one in its place. codex carries the same rule.
- **Fifth rule:** codex's source says these two calls change a file through a read-only descriptor and pass by `file-write*`.

**Order in the profile:** the role's own `sandbox_profile` text if it names one, then this block, then the privacy-folder block, last as it is today. Seatbelt lets the later rule win and neither block allows anything, so a role's profile can only be narrowed. `LaunchContext.SandboxProfile` stays empty for a role with no profile of its own: the goose and opencode adapters read it as containment, and this limits writes only.

**`marvel run-sandboxed`** composes the role's profile, the request and the privacy block outside the seat. It must add this block too. Otherwise a seat with both a `sandbox_profile` and `write_paths` could write anywhere by asking the daemon.

**Staging moves.** The profile is staged today before the harness home is made. This block names that home and the login link, so a scoped profile is staged after `prepareSessionHome` and before `adapter.Prepare`.

## 6. What codex is started with

`-s danger-full-access`, with approvals `never`: `-a never` for the terminal form, `-c approval_policy="never"` for `exec`. From source, that sandbox mode has network on and an unrestricted file policy, and codex then selects no sandbox (`should_require_platform_sandbox`, `sandboxing/src/policy_transforms.rs`, read at 0.160.1). `--dangerously-bypass-approvals-and-sandbox` is not used, because it also changes approvals.

Two differences from today:

- **The whole seat is covered.** codex's sandbox wraps the commands the model runs. marvel's profile also wraps codex itself, the director shim and the hooks. That is stricter, and it is why section 4 exists.
- **Network is not limited.** Where a role's codex sandbox blocks the network today (`-s read-only`, or `workspace-write` without `network_access=true`), its commands would gain it. That is a protection too, so **such a role is not changed under this design**. marvel cannot supply the limit here: one profile covers codex and its commands, codex needs the network to reach its model, and a seatbelt network rule can name `localhost` or any host, not one server. A later design could allow only a local proxy that forwards to the model and the bus. See ruling 3.

A helper that starts `codex sandbox` from inside the seat fails under this profile, as any nested sandbox does. A role that uses one changes to the plain command in the same manifest change.

## 7. How it shows

- **A refused write** fails in the seat with `Operation not permitted`. macOS also logs a sandbox denial that names the program and the path; the exact line is measurement M7.
- **`marvel describe session`** shows the write scope in force: the resolved paths and the profile's sha256.
- **`marvel doctor`** warns about each codex role on darwin that lacks either protection, so what is left of the change-over can be counted. It reports an error for a running codex seat with codex's sandbox off and no write rule, which should never occur.
- **A held launch** uses the standing `#sandbox` record and `session.sandbox-refused`, and ends by itself when its cause is fixed.

**Linux:** a role with `write_paths` is refused, with a message that says the key works on macOS only. codex's own sandbox does not clash with marvel there, so those roles keep it. The privacy deny does nothing on Linux without saying so; a declared write limit must not.

## 8. What it does not stop

- **Reading.** The seat can read what the user can, apart from the privacy folders, as today.
- **Asking a process outside the profile to act.** marvel's tmux server and the daemon's socket are both reachable, and a command started through them is not in the profile. codex's sandbox with network on may allow the same today; that was not checked. Closing the tmux socket is separate work.
- **Changing the seat's own home.** The seat's commands can now write codex's home, its `config.toml` and rules file included. The write rule is held by the kernel and not by those files, so this does not widen the scope.
- **Writing to another terminal** of the same user through `/dev`.

## 9. To measure, outside any seat

A seat under the default deny cannot start `sandbox-exec`, so these need a shell that marvel did not start. Each uses a scratch home and no real login unless it says so.

| # | Question | Holds up |
|---|---|---|
| M1 | Does the section 5 text load, allow each listed path and refuse a sibling, `/tmp` and the home? | W1 merge |
| M2 | Are these refused: a write through a symlink that points out, a hard link to an outside file, a rename of a write path and of a listed git directory? | W1 merge |
| M3 | Does codex with `-s danger-full-access` run a command under the profile with no nested sandbox, on each version the fleet runs? | W2 merge |
| M4 | Does a login refresh through the `auth.json` link succeed? Made-up file and a local token server, never a real login | W2 merge |
| M5 | Do the director shim, the codex hook and `marvel` reach the bus and the daemon's socket? | W2 merge |
| M6 | What else does codex try to write in one full turn, by the denial log? Its shared socket folder under `/tmp` (0.160.1) is one candidate | the first role |
| M7 | The text of the denial line, and how to read it for one seat | W3 merge |
| M8 | Does a login helper that reads the Keychain through `/usr/bin/security` still work? | the first role that uses one |
| M9 | Do `git status`, `git fetch` and `git commit` work in a worktree with its git directory listed? | the first role that lists one |

## 10. Red tests

**W1, key and rule**
- `TestWritePathsRefusals`: each refusal in section 3, by name.
- `TestWriteBlockOnlyDenies`: no `allow` form, for every combination of entries.
- `TestWriteBlockOrder`: after a role's own `(allow file-write*)`, and before the privacy block.
- `TestWriteBlockPaths`: section 4's table, resolved through symlinks; a listed git directory keeps `hooks` and `config` closed.
- `TestScopedLaunchHeldWhenUnstaged`: no `sandbox-exec`, a missing entry, an unwritable profile folder, a command that is not simple, a `TMPDIR` outside the scope and a failed `Prepare` each hold the launch, and no command runs.
- `TestRunSandboxedCarriesWriteBlock`.
- `TestAbsentKeyChangesNothing`: the staged profile and command are byte for byte today's.

**W2, codex**
- `TestCodexSandboxOffOnlyWhenScoped`: across every mix of key, `tcc_deny`, host and staging result, the launch line has `danger-full-access` exactly when the staged profile has the write rule.
- `TestCodexHomeChangesWithScope`: the same seat and login with a changed scope gets a new home, and a stand-in server left in the old one is never at the new seat's socket.
- `TestCodexScopedHeadlessAndTerminal`: the approval flag for each form.

**W3, report**
- `TestDescribeShowsWriteScope`, `TestDoctorCodexProtections`: a role with one protection warns, a role with both does not, and sandbox off with no rule is an error.

The real `sandbox-exec` tests for M1 and M2 go beside `run_real_exec_darwin_test.go`, and skip inside a seat as those do.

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

**At no step does a seat have neither.** Before its change, a role has codex's write scope and no privacy deny, as now. After it, a role has both, or its seat does not start.

**If the steps are done out of order,** an older marvel ignores `write_paths`. The role then starts under the privacy deny with codex's own sandbox on, and its commands fail. It is broken and not exposed.

**A role needs more than the common edit when:**

- `command` is `sh` with a script: marvel puts its flags before the role's arguments, so they would go to `sh`. Name codex as the command; `workdir` already sets the folder;
- a wrapper script writes a log outside the seat's folder: list that file;
- a helper calls `codex sandbox`: use the plain command.

## 12. Rulings needed

None holds up W1. Each recommendation is valid until 2027-01-06; the architect role re-checks it then.

1. **The key's name, `write_paths`.** Recommended. It is a new public manifest key.
2. **May a scoped seat write the login file its `auth.json` links to?** Recommended: yes. codex needs it to keep the login alive. The cost is that the seat's commands can write that file too, which codex's sandbox prevents today, because the kernel does not tell codex from a command it started. Needed before W2 merges. A role that signs in another way has no link and is not affected.
3. **Codex roles whose commands have no network today.** They cannot have the write scope, the privacy deny and no network at once until the proxy above exists. Recommended: they stay as they are, with codex's sandbox and `tcc_deny = false`, and the proxy gets its own design if those roles are to stay. The other choices are to accept network for their commands, or to retire the roles. Nothing else waits on this.
