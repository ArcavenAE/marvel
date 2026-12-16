# Freehand posture: what limits a seat on a harness with no permission mode, with no sandbox (F3)

- **Date:** 2026-12-10
- **Status:** design for review. Nothing is built, and no freehand run was made for it.
- **Corrected:** 2026-12-16, section 6 and the credential acceptance line, from the model sweep in aae-orc `_kos/findings/finding-aae-orc-qn2g-freehand-bedrock-model-sweep.md`.
- **Author:** team arcaven, role architect, for bd aae-orc-5h7qm (F3 of the freehand parity plan, aae-orc `docs/design/2026-12-10-freehand-parity-plan/design.md`, rows 3 and 4 and plan item F3).
- **Pins:** marvel `7fa8de17`; freehand-ai 0.1.5 (paths below are relative to its package directory).

A freehand seat cannot be held to its role's CANNOT the way a claude seat is, because freehand has no permission mode. The operator has ruled out the marvel sandbox for now, so this note designs what limits a freehand seat without one, and says plainly that the result is not containment.

## 1. The operator's rulings

- **Q4, Desk card dir1210-1, sandbox scope** (operator, 2026-12-10, relayed by director): "we dont have sandboxing figureed out and we havent put in the work to design for it, so yes, avoid sandboxing for the moment until we get serious about it".
- **Q3, Desk card dir1210-2, the credential** (operator, 2026-12-10): "yes, sure use the bedrock credential each host has access to, it's a bedrock api key".
- **Q6, Desk card dir1210-3, the first seat:** still open. F5 (the adapter) and F6 can be built and reviewed, but no seat is cast with freehand until Q6 is ruled.

## 2. What freehand gives a seat to limit

- **No permission mode and no approval prompt.** The parity plan's row 3 records it, and marvel's `--permission-mode` injection exists only in the claude adapter (`internal/runtime/claude.go:132`).
- **One built-in tool, `bash`.** `tool_specs` declares one function, `bash` (`runtime/agent.py:273-310`); MCP servers add their own tools.
- **One guard, the `pre_bash` hook.** It runs before every `bash` call (`runtime/agent.py:1510-1511`). A non-zero exit blocks the command and returns its stderr to the model (`hooks.py:1-13`, `:104-112`). Hooks are read only from the seat's own `config.json`, never from a repository (`hooks.py:1`). The hook does not see MCP tool calls.
- **The TCC deny applies to any harness.** It is on by default and staged around any adapter's command (parity plan row 4; `internal/session/tcc_deny.go`), and its limits pass to descendants, so freehand's persistent MCP daemon stays under it.

## 3. Not containment

The adapter kit says: "A seat with an unrestricted shell tool is not called contained because of its permission list. Containment is the sandbox" (`docs/adapter-kit-checklist.md`, line 25). Kit line 7 asks that an unattended role be fail-closed or sandboxed. With no sandbox, a freehand seat meets neither. The adapter doc records line 7 as `no`, with the operator's dir1210-1 ruling as the reason, which the kit allows ("A `no` with its reason is a valid answer").

What follows limits a freehand seat. It does not contain one: a command the guard misses runs with everything the role's account and folder allow.

## 4. What limits a freehand seat

1. **The role's scope.** Freehand runs only for a role whose CANNOT does not need a wall: a role that already runs with full access in its own folder, and whose limits are its credentials, the repos it can push to and its bus grants. A builder in its own worktree is the shape. A role whose CANNOT rests on a permission mode or a projected policy is refused at launch (section 5).
2. **A private `FREEHAND_HOME`.** The adapter gives each seat its own `FREEHAND_HOME` under the seat's private leaf, never the user's `~/.freehand`. Freehand keeps its config, sessions and `auth.json` there (`runtime/auth.py:8`), so no seat reads another's.
3. **No secrets in the folder.** The seat's workdir and `FREEHAND_HOME` hold no credential file. The Bedrock key reaches freehand only as an environment variable (section 6), and `auth.json` is never written.
4. **Read-only where the role allows.** Where a role needs only to read a tree, the adapter gives it a read-only checkout, the way the clean-room readers get one, so the guard is not the only thing between the seat and a write.
5. **The `pre_bash` guard.** The adapter seeds the guard from the role into the seat's `config.json`. It blocks the commands the role's CANNOT names that a shell can be checked for (a push to `main`, a `--force`, `--no-verify`, a write outside the workdir when the command text names the target), and returns the reason to the model. It reads the command text only, so a write made through a script, a variable or a `cd` passes it. It is a second line that turns an obvious violation into a readable refusal. It sees `bash` only, never an MCP tool call.
6. **The TCC deny.** Kept on, as for every seat.

## 5. Launch refusals

Each goes through the refusal stub, which never runs the harness and exits marvel's reserved refusal code (kit line 8), never through a `Prepare` error, because a `Prepare` error launches the raw command. Each has its own reason slug, as goose does (`internal/runtime/goose_posture.go:13-19`).

- **`permission-mode`.** A role's `permissions` value is passed to claude as `--permission-mode`. A role that sets a restrictive mode (`plan`, or any mode short of full access) relies on the harness to enforce it, and freehand cannot. An empty value or a full-access value passes; any other value is refused. A role that holds its CANNOT through a projected policy (a settings fragment the claude harness reads, such as the coordination-contract supervisors' Bash, Write and Edit denial) is refused the same way, since freehand reads no such fragment.
- **`no-guard`.** The role declares no `pre_bash` guard. The guard is not containment, but without it nothing reads a command before it runs.
- **`tcc-deny-off`.** The role sets `tcc_deny = false`.
- **`no-credential`.** The seat's Bedrock key is missing at launch (section 6). This one cannot be decided in `Prepare`: seat secrets are resolved by the session manager in `wrapSeatSecrets` (`internal/session/manager.go:2173-2215`) after the adapter has built its command (`:1626-1627`), the value reaches the pane over a FIFO, and today a missing value only records a `SecretNote` while the command runs. So the check runs in the launch command: the adapter's command begins with a test for a non-empty value, `[ -n "${AWS_BEARER_TOKEN_BEDROCK:-}" ]`, which on failure prints the refusal and exits 78 with reason `no-credential` before `freehand` starts, the way goose's shell stub prints and exits (`internal/runtime/goose.go:245-249`). The secret wrap runs that command after it has delivered the value or failed to, so the test sees what freehand would see. A key is missing, or arrives by the wrong road, in three ways at 7fa8de17:
    - (a1) The need is mapped to `AWS_BEARER_TOKEN_BEDROCK` in the cluster's `seat_env.secrets` but the daemon holds no value (or a zero-length one): the command runs unwrapped and the driver's prefix unsets the name (`internal/tmux/driver.go:677-680`; `manager.go:2193-2196`), so the test refuses.
    - (a2) The need is not in `seat_env.secrets` at all: the driver unsets only the mapped names (`driver.go:677-680`, filled from the cluster map, `internal/daemon/seat_env.go:45-48`), and the name is not on the session denylist (`internal/seatenv/seatenv.go:73`). A key in the daemon's own environment can then reach the pane, the test would pass, and freehand would run on a key the cluster never routed.
    - (b) The need is mapped and the pane's wait ends with no delivery: the read fails and nothing is exported (`internal/seatsecret/seatsecret.go:52`, `:56`).
  - **Closing (a2): the adapter blanks the name in the pane's start environment.** Its `LaunchResult.Env` sets `AWS_BEARER_TOKEN_BEDROCK` to the empty string. tmux applies that with `-e` when it creates the pane (`driver.go:665-667`), before the driver's prefix and the secret wrap run, so an inherited value is gone at start, and a value the wrap delivers is exported after it. In case (a2) the test then sees an empty value and refuses. This is an adapter-built entry, not a role-declared one, so the bearer-name refusal for declared env (`internal/runtime/adapter.go:752`) does not apply, and it carries no value.
  - Why not the two other ways: unsetting the name inside the adapter's own command would also erase a delivered value, because the wrap runs that command after its export (`seatsecret.go:52`); and refusing when the need has no mapping needs the cluster's `seat_env`, which an adapter's `LaunchContext` does not carry (`adapter.go:130-143`), so it would move the check into the manager. The test is for a non-empty value rather than "set", so an empty export, if one ever reached the pane, is refused too.
  - Why the command and not the manager: it covers a FIFO delivery that fails after the launch was planned, which the manager learns only afterwards (`manager.go:2205-2213`); it is freehand's need, so it changes nothing for other harnesses, whose missing secret still records a note and runs; and it uses the refusal shape marvel already has. Freehand needs the check because with the `openai-chat` provider it does not check the key before its first request.

The reserved code stays clear of freehand's own exits (kit line 29). At 0.1.5 a missing credential makes freehand exit 2 before any network call, for the providers it checks (`cli.py:610-618`; `openai-chat` is not among them, `session.py:400-401`), exit 2 has other causes besides argparse, and exit 1 is a model run's `error` or `stopped_usage_limit`, told apart only by `--json` `result.status` (a no-model mapping by a second marvel-builder seat, team arcaven-kinu). No freehand exit statement returns 78. So a refusal is never read from freehand's exit code.

## 6. The credential

- **What it is.** Each host's Bedrock API key (dir1210-2). Freehand reads a Bedrock key from `AWS_BEARER_TOKEN_BEDROCK` in both of its Bedrock presets (`session.py:89-97`).
- **Which model.** Whatever the key allows (director, 2026-12-10). The first draft of this note said every Claude model was refused and fixed the provider as `openai-chat`. A later sweep of the models the key can call (aae-orc `_kos/findings/finding-aae-orc-qn2g-freehand-bedrock-model-sweep.md`; freehand 0.1.5, us-east-1, one run per model and route, a two-turn bash tool fixture) measured otherwise:
  - **Claude.** 14 of the 16 Claude models tried pass both turns on `us.anthropic.*` inference profiles, through freehand's `anthropic` provider (the `bedrock` preset). `us.anthropic.claude-sonnet-4-5` is refused as Legacy, and `us.anthropic.claude-opus-4-1` returns HTTP 404 (Legacy in the model listing, so the same block is inferred, not measured). All 15 `global.anthropic.*` profiles are refused with HTTP 403 from an explicit deny in an organization service control policy. The earlier run had tried `global.` ids only. That the deny is a limit on regions is an inference: the policy text was not read.
  - **GPT 5.4 to 6.3.** They pass both turns on `openai-responses`. On `openai-chat`, gpt-5.4 and 5.5 pass, and GPT 5.6 and 6.x fail with HTTP 400 when an output cap is set, because freehand picks `max_completion_tokens` by slug prefix (`runtime/providers.py:944-946`) and a Bedrock profile id starts with `us.openai.`.
  - **Open-weight families.** On `openai-chat`, gpt-oss passes, as do most Kimi, GLM, DeepSeek, Qwen, MiniMax, Grok, Nemotron and Mistral models, with the exceptions in the finding's table (for example two GLM models the account cannot call, and several models that answered without calling the tool).
  - **Which route a seat uses** follows its model and is F5's to set. Whether seats run Claude on this key stays open with the operator. This note no longer fixes the provider.
- **How it is read.** At launch, from the role's `seat_secrets` (a name, never a value; the cluster's `seat_env.secrets` maps it to a variable, `internal/api/manifest.go:177-179`). No keychain source for a seat secret exists at 7fa8de17 (no keychain reader under `internal/config` or `internal/session`; the one keychain mention, `internal/config/config.go:388-391`, is about the login-expiry check), so a host whose key lives only in the keychain needs that source added; that is F5's to design. The adapter exports the key into freehand's process environment as `AWS_BEARER_TOKEN_BEDROCK` only.
- **How the adapter passes it.** `--provider` and `--api-base` for the chosen model's route (`openai-chat` and `openai-responses` use `https://bedrock-runtime.{region}.amazonaws.com/openai/v1`, `anthropic` the `/anthropic` base on the same host), and `--api-key-env AWS_BEARER_TOKEN_BEDROCK` (`cli.py:1221-1226`). Freehand reads the variable first (`runtime/providers.py:1798-1804`).
- **Why marvel checks the key itself.** Freehand's own pre-flight credential check returns early for `openai-chat` (`session.py:400-401`), so with that provider a missing key is not caught before the first request. The sweep did not test the pre-flight of the other routes, so the `no-credential` refusal in section 5 is marvel's check for every route, not freehand's exit 2.
- **Never `auth.json`.** The adapter never runs `freehand login`, which saves a key into `$FREEHAND_HOME/auth.json` (`runtime/auth.py:8`, `runtime/providers.py:1805-1806`). With the variable set, freehand never falls back to that file.

## 7. Acceptance (ADR-011)

- `permission-mode`: an adapter test with `permissions = "plan"` asserts the launch command is the refusal stub with that reason, and that `Prepare` returns no error.
- `no-guard`, `tcc-deny-off`: one adapter test each asserts the refusal stub and its reason.
- `no-credential`: an adapter test asserts the launch command begins with the variable test that exits 78 with that reason before `freehand`. Three session tests, each with a stand-in `freehand` on PATH and `AWS_BEARER_TOKEN_BEDROCK` set in the daemon's own environment (so an inherited value is present and the test does not pass only because the test environment is clean), cover the three paths: (a1) the need is mapped and the daemon holds no value; (a2) the need is not mapped at all; (b) the need is mapped and the pane's wait ends with no delivery. Each asserts exit 78, the reason `no-credential` on stderr, and that the stand-in never ran.
- Credential: an adapter test asserts the command carries the `--provider` and `--api-base` of the route chosen for the model (one case each for `openai-chat`, `openai-responses` and `anthropic`) and `--api-key-env AWS_BEARER_TOKEN_BEDROCK`, the environment carries the variable, and no `auth.json` exists in the seat's `FREEHAND_HOME` after `Prepare`.
- Private home: an adapter test asserts `FREEHAND_HOME` is under the seat's private leaf and differs between two seats.
- The live check that the TCC deny reaches freehand's MCP daemon is F4's. Not yet measurable here.

This design is valid until 2026-12-17, or until Q6 is ruled, whichever comes first; the architect seat re-checks it then.
