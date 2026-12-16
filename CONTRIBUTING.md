# Contributing to Marvel

Thank you for your interest in contributing! This guide will help you get started.

## Development Model

This project uses a **solo maintainer + AI agent team** development model. The human maintainer (arcaven) directs a team of AI agents that handle most implementation work. All PRs are reviewed by the maintainer before merge.

You don't need to use AI agents to contribute -- just follow this guide and submit a PR like any other open-source project.

## Prerequisites

- **Go 1.26+** (see `go.mod`) -- [install](https://go.dev/doc/install)
- **just** -- [install](https://github.com/casey/just)
- **gofumpt v0.7.0** -- `go install mvdan.cc/gofumpt@v0.7.0` (the version CI checks against)
- **golangci-lint** -- [install](https://golangci-lint.run/welcome/install/)

## Getting Started

```bash
git clone https://github.com/ArcavenAE/marvel.git
cd marvel
just build    # Build
just test     # Run tests
just lint     # Run linter (golangci-lint)
just fmt      # Format code (gofumpt)
```

## How to Contribute

### Reporting Bugs

Open a [Bug Report](https://github.com/ArcavenAE/marvel/issues/new?template=bug-report.yml) and include:

- Version or commit hash
- Operating system
- Steps to reproduce
- Expected vs actual behavior

### Suggesting Features

Open a [Feature Request](https://github.com/ArcavenAE/marvel/issues/new?template=feature-request.yml).

This project is part of the [Arcaven Agentic Engineering](https://github.com/ArcavenAE) platform. Features should align with the project's design values: user sovereignty, composability over frameworks, and gradual elaboration.

### Submitting Code

1. Fork the repo and create a feature branch from `main`:
   ```bash
   git checkout -b feat/your-feature
   ```
2. Write tests for your changes
3. Run the full quality gate:
   ```bash
   just fmt
   just lint
   just test
   ```
4. Create a PR using the PR template

### Commit Message Format

[Conventional Commits](https://www.conventionalcommits.org/):

```
type(scope): description
```

Types: `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`

Examples:
- `feat: add session timeout configuration`
- `fix: prevent crash on empty input`
- `docs: update installation guide`

Rules:
- Imperative, present tense ("add feature" not "added feature")
- No capitalized first letter in description
- No period at end

## Code Standards

- **Formatting:** gofumpt (stricter than gofmt)
- **Linting:** golangci-lint with zero warnings
- **Testing:** Table-driven tests using stdlib `testing` (no testify)
- **Error handling:** Always check errors, wrap with `%w` for context
- **No `init()` functions** -- pass dependencies explicitly
- **Timestamps:** Always `time.Now().UTC()`

See [CLAUDE.md](CLAUDE.md) for the complete coding standards.

## Testing a daemon by hand

When testing a daemon by hand, unset every `MARVEL_*` variable and pass
`--socket` explicitly. Before sending anything, confirm the socket path is
one you started.

A seat carries `MARVEL_*` variables that point at the live fleet, and each
one redirects something:

- `MARVEL_SOCKET` sends your client to the live daemon. The client resolves
  its socket as `--socket`, then `MARVEL_SOCKET`, then the selected
  cluster's entry, then the default under `HOME`
  (`cmd/marvel/main.go:62-97`), so pointing `HOME` at a scratch directory
  does not isolate it. A hand-run daemon resolves its own listen path as
  `--socket`, then `MARVEL_SOCKET`, then the default under `HOME`, with no
  cluster step (`main.go:232-235`). It cannot take over the live socket:
  it takes the socket lock before unlinking and fails if the lock is held
  (`internal/daemon/daemon.go:447-457`).
- `MARVEL_TMUX_SOCKET` points a hand-run daemon at the live tmux server
  (`internal/tmux/driver.go:117-133`), where it would adopt or kill the
  fleet's panes. This is the worst of them.
- `MARVEL_BACKEND_OVERLAY_DIR` points it at another overlay directory
  (`internal/session/manager.go:183`).

Unsetting the whole prefix covers these and any added later.

Confirm before the first real request. The home-mismatch warning prints
only after a request has run, so make the first call read-only (`$D` is
a scratch directory you created, and the daemon you started listens on
`$D/m.sock`):

```sh
env | grep '^MARVEL_'                          # must print nothing
HOME="$D" marvel --socket "$D/m.sock" bus status   # read-only; no "is rooted at" warning
```

Why: on 2026-10-03 a test meant for a throwaway daemon reached the live
one, because the seat running it inherited `MARVEL_SOCKET`. It was the
client that crossed over, and no harm came of it (#504).

## Running tests under sandbox-exec (macOS)

A `sandbox-exec` profile can limit a test run to writes under one scratch
directory and a network that reaches only localhost. It cannot run `ps`. This
was measured: `ps` is setuid root, and under a profile that allows everything,

```sh
sandbox-exec -p '(version 1)(allow default)' /bin/ps -o pid= -p $$
```

prints `sandbox-exec: execvp() of '/bin/ps' failed: Operation not permitted`
and exits 71, where `/bin/echo` under the same profile runs. Marvel execs `ps`
in five places (the tmux driver, its absence check and its test-support sweep,
the process-stat reader and the suspend collector), so tmux-backed tests such
as those in `internal/session` fail under the profile for a reason that has
nothing to do with the change being tested.

A `ps` stub in a scratch directory, placed first on `PATH`, gets past it:

```sh
mkdir -p "$SCRATCH/stub" && printf '#!/bin/sh\nexit 0\n' > "$SCRATCH/stub/ps"
chmod 755 "$SCRATCH/stub/ps"
PATH="$SCRATCH/stub:$PATH"     # for the command that runs under sandbox-exec
```

The stub prints nothing. Tests that stay red under the profile with the stub fall
into three kinds: a `mkdir` under `/tmp` outside the scratch directory, which the
profile refuses; a test that needs real process data, which the empty stub cannot
give; and the codex control-socket length test, which fails when the scratch
directory is long enough to push the socket path past 104 bytes, so keep the
scratch path short. The first and third come from the profile and the path, not
from the change under test. Run the second outside the profile. Point
`TMUX_TMPDIR` at a scratch directory, since tmux keeps its sockets there.

## What NOT to Contribute

- Heavy dependencies where the standard library suffices
- Telemetry, analytics, or phone-home features
- Features that create vendor lock-in or external service dependencies
- Code that stores or manages credentials (auth is always delegated)
- Testify or other test framework dependencies

## License

This project is [MIT licensed](LICENSE). By contributing, you agree that your contributions will be licensed under the same license.
