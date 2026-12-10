# Freehand posture: what contains a seat on a harness with no permission mode (F3)

- **Date:** 2026-12-10
- **Status:** design for review, two readings side by side. Nothing is built, and no freehand run was made for it. The choice between the readings is the operator's, on Desk card dir1210-1, through director.
- **Author:** team arcaven, role architect, for bd aae-orc-5h7qm (F3 of the freehand parity plan, aae-orc `docs/design/2026-12-10-freehand-parity-plan/design.md`, rows 3 and 4 and plan item F3).
- **Pins:** marvel `7fa8de17`; freehand-ai 0.1.5 as installed on kinu (paths below are relative to its package directory).

A freehand seat cannot be held to its role's CANNOT the way a claude seat is, because freehand has no permission mode. This note lays out the two ways the operator's dir1210-1 answer can go, so the adapter (F5) can be built on whichever is picked without redoing this design.

## 1. What freehand gives a seat to contain

- **No permission mode and no approval prompt.** The parity plan's row 3 records it ("Freehand has no sandbox", README), and marvel's `--permission-mode` injection exists only in the claude adapter (`internal/runtime/claude.go:130-133`).
- **One built-in tool, `bash`.** `tool_specs` declares one function, `bash` (`runtime/agent.py:273-310`); MCP servers add their own tools.
- **One guard, the `pre_bash` hook.** It runs before every `bash` call (`runtime/agent.py:1510-1511`). A non-zero exit blocks the command and returns its stderr to the model (`hooks.py:1-13`, `:104-112`). Hooks are read only from the seat's own `config.json`, never from a repository (`hooks.py:1`). The hook does not see MCP tool calls.
- **marvel's wraps apply to any harness.** A role's `sandbox_profile` wraps whatever command the adapter built (parity plan row 3; `internal/session/manager.go`, the sandbox and seat-secret wrap). The TCC deny is on by default and staged around any adapter's command (row 4; `internal/session/tcc_deny.go`). sandbox-exec limits pass to descendants, so freehand's persistent MCP daemon stays under them (row 4).

The adapter kit sets the bar both readings must meet. Line 25: "A seat with an unrestricted shell tool is not called contained because of its permission list. Containment is the sandbox." Line 8: a posture fault is refused through the refusal path, never a `Prepare` error, because a `Prepare` error launches the raw command (`docs/adapter-kit-checklist.md`, lines 8 and 25).

## 2. Reading 1: the role's sandbox_profile plus the TCC deny contain the seat

This is the parity plan's F3 as written.

- **Containment.** The role's `sandbox_profile` and the TCC deny. The `pre_bash` guard is a second line that turns an obvious violation into a readable refusal, and is never called containment (kit line 25).
- **Which roles may run freehand.** A role whose launch is sandboxed: a `sandbox_profile` path is set, or the placement is a container. This is goose's rule: `auto-unsandboxed` refuses when neither is in force, and a field nothing set counts as unsandboxed (`internal/runtime/goose_posture.go:19`, `:69-70`; `internal/runtime/adapter.go:136-142`).
- **What the adapter refuses at launch**, each through the refusal stub with its own reason slug, as goose does (`goose_posture.go:13-19`):
  - `unsandboxed`: no sandbox profile and no container placement;
  - `tcc-deny-off`: the role sets `tcc_deny = false`;
  - `permission-mode`: the role's CANNOT rests on a permission mode (section 4).

## 3. Reading 2: the operator's CANCEL holds, and there is no marvel sandbox

The operator, I-1106 (2026-12-08), verbatim: "you cant run sandboxed, you have no idea what you are doing and i frankly dont even know where this sandbox bullshit arose and poisoned our work".

- **Containment.** No seat is contained in kit line 25's sense, and the design says so rather than calling the rest containment. What limits the seat is the TCC deny, a `pre_bash` guard the adapter seeds from the role, and the role's own limits: its workdir, its credentials, the repos it can push to, its bus grants.
- **Which roles may run freehand.** Only a role whose CANNOT rests on none of the above being a wall. In practice that is a role that already runs with full access in its own folder and whose limits are its credentials and grants, a builder with its own worktree for one. Any role whose CANNOT needs a wall a guard cannot give (read-only review, a coordination-contract supervisor, anything that must not write outside its folder) is refused.
- **What the adapter refuses at launch:**
  - `tcc-deny-off`, as in reading 1;
  - `permission-mode` (section 4);
  - `no-guard`: the role declares no `pre_bash` guard. The guard is not containment, but without it nothing reads a command before it runs.

## 4. A role whose CANNOT rests on a permission mode (both readings)

Today a claude role's `permissions` value is passed as `--permission-mode` (`claude.go:130-133`). A role that sets a restrictive mode (`plan`, or any mode short of full access) relies on the harness to enforce it. Freehand cannot, so under both readings:

- the adapter reads the role's `permissions`;
- an empty value or a full-access value passes this check;
- any other value is refused at launch with reason `permission-mode`, through the refusal stub that never runs the harness and exits marvel's reserved refusal code (kit line 8), never through a `Prepare` error;
- the reserved code stays clear of freehand's own exits (kit line 29). At 0.1.5 a missing credential exits 2 before any network call (`cli.py:610-618`), exit 2 has other causes besides argparse, and exit 1 is a model run's `error` or `stopped_usage_limit`, told apart only by `--json` `result.status` (marvel-builder g58-1's no-model F4 mapping). No freehand path returns 78. So a refusal is never read from freehand's exit code, and marvel's reserved code never collides with one;
- the refusal reason names the role and the mode, so the supervisor sees which role was mis-cast, and the session ends as a configuration refusal, not a crash loop.

A role that holds its CANNOT through a policy projection (a settings fragment the claude harness reads) is refused the same way: freehand reads no such fragment. That covers the coordination-contract supervisors, whose Bash, Write and Edit denial is a projected policy.

## 5. What each reading costs and leaves open

| | Reading 1 (sandbox) | Reading 2 (no sandbox) |
|---|---|---|
| Contained in kit line 25's sense | yes | no, and the design says so |
| Roles that may run freehand | any role with a sandbox profile or container placement, minus permission-mode roles | full-access roles whose limits are credentials and grants, minus permission-mode roles |
| Launch refusals | unsandboxed, tcc-deny-off, permission-mode | tcc-deny-off, permission-mode, no-guard |
| What a guard miss costs | a refusal the sandbox would also have stopped | the command runs with the role's full access |
| MCP tool calls | under the sandbox and the TCC deny | under the TCC deny only; no guard sees them |
| Open | the sandbox profile per role (F4 runs under it) | whether a guard-only seat is acceptable for any unattended role |

Both readings keep the TCC deny and the permission-mode refusal. They differ only in whether the marvel sandbox is required, which is the question dir1210-1 asks.

## 6. Acceptance (ADR-011)

- Permission-mode refusal: an adapter test with `permissions = "plan"` asserts the launch command is the refusal stub with reason `permission-mode`, and that `Prepare` returns no error.
- Reading 1: an adapter test with no sandbox profile and a non-container placement asserts reason `unsandboxed`; with a profile set, it asserts a freehand command.
- Reading 2: an adapter test with no `pre_bash` guard declared asserts reason `no-guard`.
- Both: a role with `tcc_deny = false` asserts reason `tcc-deny-off`.
- The live check that the TCC deny reaches freehand's MCP daemon is F4's, and runs under whichever reading is picked. Not yet measurable here.

## 7. Ruling needed

dir1210-1: is the freehand seat contained by its role's `sandbox_profile` plus the TCC deny (reading 1), or does I-1106 hold, leaving the TCC deny, a `pre_bash` guard and role limits (reading 2)? This note recommends neither over the other; the question is the operator's. Every other part of F3 is the same under both.

This design is valid until 2026-12-17; the architect seat re-checks it then.
