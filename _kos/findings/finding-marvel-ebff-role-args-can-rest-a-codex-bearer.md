# finding-marvel-ebff: a role arg can carry a codex bearer token, and marvel stores args at rest

**Date:** 2026-12-17
**Confidence:** frontier. Read from code at marvel main 3edda6bb and openai/codex main 03c1097d.
Nothing was run, and no live state file or log was read.
**Placement:** marvel. The subject is what marvel core keeps at rest from a role's runtime args; codex
is an object.
**Source:** a read-only custody review raised by an assessment (ask I-1244); codex's config
schema and CLI override source; the codex config pages on learn.chatgpt.com, read 2026-12-17.
**Companion:** finding-marvel-7m0d, on CRED. A planned codex credential-source classifier there reads
declared `-c` keys, and should depend on the refusal proposed here.
**Status (2026-12-17):** filed as ArcavenAE/marvel#1755; the fix is ArcavenAE/marvel#1757, open. The
sections below describe 3edda6bb. Two rulings by director changed the refused set:
`shell_environment_policy.set`, with or without a profile, is refused too, and
`features.network_proxy.credentials.<name>.env` (also under a profile), a list of variable names,
is the one exception.

## Why this matters

marvel's custody rule lets marvel core hold third-party bearer material in memory while it runs. At
rest, the material may live only in an operator-owned store marvel cannot write, and never in a file,
store bucket, log line or credential entry marvel owns. A role arg is a store bucket entry and a log
line, so a bearer token passed as an arg puts marvel core outside the rule without anyone noticing.

## What was found

- **codex takes a literal bearer through `-c`.** Its config schema defines
  `model_providers.<id>.experimental_bearer_token`: "Value to use with `Authorization: Bearer <token>`
  header. Use of this config is discouraged in favor of `env_key` for security reasons, but this may be
  necessary when using this programmatically." The `-c`/`--config` override is marked deprecated but
  still accepts it, through a frozen list of legacy fields. The same list accepts
  `mcp_servers.*.bearer_token`, `mcp_servers.*.env`, `*.http_headers` and `*.query_params`, each able to
  hold a literal secret.
- **marvel keeps args verbatim in three places at rest.**
  - The teams bucket: apply copies them at `internal/api/manifest.go:1262` and stores them at
    `internal/api/store.go:594`.
  - The sessions bucket: each spawn copies `role.Runtime` at `internal/team/controller.go:1668`,
    `:2814` and `internal/team/replace.go:359`, stored at `store.go:439` and `:580`. Both buckets are
    JSON in the bbolt state file (`internal/api/bolt.go:482`).
  - The daemon log: `internal/session/manager.go:1640` logs the full launch command on every spawn, and
    codex appends the role args to it at `internal/runtime/codex.go:118`.
- **The wire carries args unredacted.** `api.Redact` masks `Runtime.Env` values only
  (`internal/api/redact.go:250` to `:255`), so every daemon response, event streams and the log ring
  carry Args as written. The command is also in the process table through `tmux new-window`
  (`internal/tmux/driver.go:681` to `:683`).
- **Not carried.** The handoff code and the fleet-suspend record hold no `Runtime`.
- **The nearest control does not cover args.** `MergeDeclaredEnv` (`internal/runtime/adapter.go:752`)
  refuses literal-bearer env keys through `api.BackendBearerEnv` (`internal/api/backend.go:126`), judging
  the key and never the value. It runs only at launch.
- **Env has the same gap at apply.** By reading, apply has no literal-bearer env check. The stored
  record keeps Env values on purpose (`internal/api/redact.go:146` to `:149`), so a refused
  `*_API_KEY` value already sits in both buckets by the time launch refuses it.

## How to check

A role that passes `-c model_providers.<id>.experimental_bearer_token=<placeholder>` to codex keeps
that text wherever args are kept. Use a placeholder, never a real token, on a build without #1757:

```bash
marvel get teams -o json
```

From the code above, the role's args show the text as written. A role that uses codex's
`auth.command` with `auth.args`, or `env_key`, passes a pointer or a name instead, which the custody
rule permits.

## Verdict

At risk. At 3edda6bb nothing enforces the rule for args, or for env at apply.

## Remedies weighed

- **Refuse at apply and again at launch, by key name** (director ruled it to go ahead, after T1 of the I-1244 plan). Cover the codex
  `-c` keys listed above, logging the key only. Add the apply-time literal-bearer env check in the same
  PR or the next.
  - Cost: about a day.
  - No change for a role that passes a helper pointer or a variable name.
  - Every refused shape has a helper alternative: `auth.command`/`auth.args`; `env_key` or
    `bearer_token_env_var` with the value delivered through `seat_secrets`; `env_http_headers`.
  - Gap: other harnesses take secrets in other args, such as a JSON MCP config with headers or env, so
    a general rule needs a per-adapter key list.
- **Redact at persist.** Set aside: relaunch and successors rebuild from the stored record and need
  the real args.
- **Never persist args.** Set aside: rehydrate (`internal/api/bolt.go:265`) and successors depend on
  the stored team record.
- **Mask in the log line and on the wire.** Worth adding with the refusal; on its own it leaves the
  stored copies.

## Not verified

- No code was run. The paths above come from reading.
- No live state file or daemon log was read.
- The installed codex version was not checked.
- The public docs were read through a truncated fetch, so the schema and override source are the
  evidence.
