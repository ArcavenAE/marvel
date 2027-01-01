# Companies: installed definition libraries, and the cast pinned to one

Status: design, for a ruling. Revised 2026-11-20, after the first recommendation lapsed on 2026-11-08 and was sent back for revision. `internal/company` decodes `company.toml` and recipe files, resolves a pin, runs the launch checks and computes the tree hash. The launch path calls it to check a role that names a `definition`, and does not start that role ("Checking a role's libraries"). No verb uses it, and no definition is applied. Sections "What changed since 2026-11-01" and "What is now understood" are new; the rest is the 2026-11-01 design with the changes those sections name.

## Why

A team's roles today get their prompts from whatever a launch script reads at spawn. marvel cannot say which library a running team came from, at which version, or whether two teams on one cluster run the same text. Rolling a library forward or back means editing files on each host, and any seat or person can change those files in place. This design gives marvel a native object for the library, the **company**. Each team pins one version. Only a tool writes the files a cast is drawn from, and seats get a working copy with a digest back to its source. marvel reads, pins and records, and installs nothing from outside, so it still works with nothing but its own binary.

Vocabulary (ruled): a **company** is a library of team, workflow and agent definitions. The **cast** is the set of teams running on one cluster, each drawn from a company. "Pack" is not a marvel word.

## What changed since 2026-11-01

Read at marvel main 41c8dff1.

| change | where | what it means here |
|---|---|---|
| The company and recipe schema | `docs/design/company-recipe-schema.md` (#1346) | The keys of `company.toml`, the two library kinds (`definitions`, `recipes`), the recipe format and the refusal table are written down. This design points at it and does not restate it. |
| Strict decoders | `internal/company/company.go`, `recipe.go` (#1351) | `DecodeCompany` and `DecodeRecipe` read the schema and refuse what it refuses. |
| The pin resolver and the launch checks | `internal/company/resolve.go`, `check.go` (#1359) | `Resolve` turns a pin into a library through an `Env` the caller supplies; `Check` runs the per-launch checks (definition present, status, recipe fit). The launch check of a role with a `definition` calls both. |
| The tree hash | `internal/company/treehash.go`, with the worked vector below as a test | The v1 definition below is code, and an installer can be checked against it. |
| A per-role sandbox profile | `sandbox_profile` on a role (`internal/api/manifest.go`), launch under `sandbox-exec` (#1260); example profiles for opencode (#1494, #1497) | E1 no longer needs a new launch path. marvel already launches a role under a profile; E1 becomes the deny rules for company roots that marvel adds to the profile it applies. |
| Teams mix harnesses | claude, codex, opencode and goose seats run in one team today | A recipe per role, pinned beside the company, is how a team says which harness and model each seat uses. |

## What is now understood

- **A library may carry more than marvel reads.** `Check` reads `company.toml` and `roles/<id>.md` relative to the version folder, and checks that each `templates/<name>.txt` a recipe's prompt names is a regular file there (refusal N6, `internal/company/check.go`); it lists nothing else, so a release folder can hold other content beside them (for example the source tree and the scripts its own launcher uses). marvel ignores what it does not name. A library can therefore ship one folder, one version and one tree hash for every reader, instead of a separate marvel-only package.
- **A package store is already a valid root.** A store laid out `<store>/<name>/<version>/` with a `current` link, staging entries starting with `.`, and other content beside it, fits "Stores and roots" as written. Adding such a store with `marvel config companies add` is the whole integration. The installer needs no marvel code, and marvel needs no installer code.
- **A company can be generated.** A library built from someone else's release (a generator plus a pinned upstream version, writing one definition per seat) is still a company: `company.toml` lists its definitions and records the upstream in `source`. marvel neither knows nor checks how it was built, only the hash of what is installed.
- **The per-team pin is what lets two versions run side by side.** Two teams on one cluster can pin two versions of the same library, and moving one never moves the other. Nothing global changes on an upgrade.
- **Knowing which company a team runs is the blocker for the cast view.** `marvel get cast` (#946) cannot be built until a team records the `name@version` it launched from, which is the first wiring step below.

## Three tiers

| tier | what | written by | never written by |
|---|---|---|---|
| **master** | the library's git repository, at a commit | its owner, through that repository's review | marvel, sideshow, any seat at run time |
| **reference copy** | one installed version, `<root>/<name>/<version>/` | the tool that owns the store it sits in: sideshow for its store, marvel for its own (below) | seats, launchers, people, `marvel cp` |
| **working copy** | what one session runs from | marvel, at launch, into that session's directory | any installer; it is never promoted |

A reference copy is installed from the master at a version. A working copy is derived from a reference copy. Nothing flows back up: a working copy is never installed as a reference copy, and a reference copy is never edited into a new version.

## Stores and roots

- marvel reads reference copies from **company roots**, each laid out `<root>/<name>/<version>/`.
- **marvel's own store** is `~/.local/share/marvel/companies`. marvel writes only one thing there: the **builtin** company, which it embeds in the binary as it already embeds `marvel example`. At daemon start it materializes the builtin as `builtin/<marvel version>/` if that version is absent, by the same staged, read-only, no-replace steps an installer uses. That is not an install of outside content: the bytes come from marvel's own binary. The name `builtin` is reserved in every other root.
- **Other roots** come from the config key `companies.roots`, set with `marvel config companies add|remove <path>` (never by hand-editing `~/.marvel`). A root belongs to the tool that writes it. The sideshow store is the expected one.
- Roots are read from config, never from the environment, so a daemon started by launchd or systemd resolves the same paths as a shell. marvel reads the key **each time it checks or starts a team from a library**, so an added or removed root applies to the next one, with no restart. A running session is not affected.
- **What marvel skips:** any entry whose name starts with `.` (an installer's staging and lock files), any `<version>` without a `company.toml`, and any `<name>` with no such version. A root can therefore be a general package store holding other content.
- **Ambiguity:** a name held in two roots is refused, for an exact pin and for a name-only pin alike, naming both roots. marvel never picks one.
- Planned, not built: marvel is to refuse a root that is inside, or contains, a `marvel cp` jail (`docs/design/marvel-cp.md`), so that the file channel can never write a reference copy, reading the same set of paths, the same way, as `marvel cp` refuses.

### Layout of a version

```
<name>/<version>/
  company.toml        name, version, kind, schema, requires_marvel, source (the master's URL and commit), definitions index
  roles/<id>.md       role definitions
  identities/<id>.md  identity definitions (optional)
  templates/cast.txt  the sentence that opens a prompt (optional)
  teams/<id>.toml     team templates (optional)
  workflows/<id>.md   workflow definitions (optional)
  recipes/<name>.toml launch recipes (a library of kind "recipes" holds these and no definitions)
```

The keys of `company.toml`, the recipe file format, the two library kinds and the refusal messages are in [company-recipe-schema.md](company-recipe-schema.md).

`company.toml` lists each definition with a `status`: `ratified`, `proposal` or `retired`. marvel refuses to launch a `retired` definition, and launches a `proposal` only when the role sets `allow_proposal = true`.

## How write ownership is enforced

Convention is not enough, because in a single-user fleet every seat runs as the same user as the tools. So:

- **E1, at launch (marvel, every host).** marvel starts each session under a write-deny profile covering every company root and every working copy but the session's own (macOS `sandbox-exec`; Linux Landlock). A seat therefore cannot write a reference copy, whatever its mode bits say. The profile denies only those paths; everything else the harness does is unchanged. A refused write is the sandbox's own error, and marvel records the profile it applied on the session.
- **E2, by ownership (opt-in, per host).** For people and tools that marvel does not launch, a host owner can make a store belong to a dedicated user, writable only through that user (the owning tool run with `sudo -u`). This needs elevated rights once per host, which is the point, as for `marvel cp`'s policy file. marvel checks nothing about E2; it is the owner's.
- **E0, detection (always).** Every reference copy is read-only (no write bit on any file or directory), and marvel records its tree hash on first sight. Mode bits and the hash detect a change; they do not prevent one. A version that fails either is refused.

## The tree hash (v1)

- **Entries:** every file, directory and symbolic link under `<version>/`. The version directory itself (`.`) is not an entry. Nothing is followed: a link is recorded as a link.
- **Path:** relative to `<version>/`, components joined by `/`, as the raw bytes on disk. A path may hold any byte but NUL and `/`, a newline included.
- **Record:** `<type> NUL <path> NUL <value> NUL`, where type is `f`, `d` or `l`; value is the lowercase hex sha256 of a file's bytes, empty for a directory, and a link's target bytes as `readlink` returns them.
- **Order:** records sorted by path bytes. **Hash:** lowercase hex sha256 of the records concatenated. Mode bits, owners and times are not hashed; read-only is checked separately (E0).

Worked vector. A version holding `company.toml` with bytes `name = "x"\n`, a directory `roles`, an empty file `roles/a\nb.md` (a newline in its name), a file `roles/x.md` with bytes `hi\n`, and a link `top` pointing at `roles/x.md`:

```
f\0company.toml\03eb10e9d710d38dc9fe5566f14f7d2cb97ca68a5c6c6b00150b73c69064410cc\0
d\0roles\0\0
f\0roles/a<LF>b.md\0e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\0
f\0roles/x.md\098ea6e4f216f2fb4b69fff9b3a44842c38686ca685f3f55dc48c5d3fb1107be4\0
l\0top\0roles/x.md\0
```

264 bytes, tree hash `d44bd0c103e09a4e353971211d892ffcd9c5aad767eeff24a258211f7e0f5dcf`. (`<LF>` is the single byte 0x0a; the line breaks above are for reading and are not in the input.) An installer that records a hash uses this definition, so its record and marvel's can be compared.

## Working copies

- At launch marvel writes the session's working copy under its own state, `~/.marvel/run/sessions/<session>/company/`. It holds the rendered definition the harness is given and `origin.json`: `name@version`, the reference copy's tree hash, and the sha256 of each file it wrote.
- The rendered prompt's hash is stamped on the session as today (`marvel.prompt_artifact.sha256`). The seat's working directory is its `workdir`, never a root and never the working copy.
- A seat may read its working copy. E1 lets it write only its own, and marvel reports a working copy whose files no longer match `origin.json` in `marvel describe session`. A change made there does not change what the running harness was given.
- A change worth keeping goes to the master by its owner's review, and comes back as a new reference copy. marvel refuses a root that contains an `origin.json` tree, and a sideshow source that holds one is refused there too, so a working copy cannot be installed by pointing a tool at it.
- A working copy is removed with its session's state.

## Pinning a team

```toml
[[teams]]
name = "core"
company = "acme-roles@2026-11-01-ecc28ac"        # exact pin
# company = "acme-roles"                          # follows that name's current

[[teams.roles]]
name = "builder"
definition = "role/builder"
scope = "marvel"                                  # a parameter, not a role
```

- **Exact pin** (`name@version`): reproducible. Apply refuses a pin that is in no root.
- **A second pin** (`recipes = "name"` or `"name@version"`) names a library of kind `recipes`, checked on its own and then against the `company` pin (company-recipe-schema.md).
- **Name only:** the team follows that name's `current`, so a library rolls forward with no edit at the host: the owning tool flips `current`, and the next launch or shift picks it up.
- **How `current` is read:** a company name is a real directory under its root, each version a real directory inside it that holds a `company.toml`, and `current` is a symbolic link beside them. marvel reads the link once, as a single path element that names a listed version, and then reads everything through that version's directory. Entries whose names start with `.`, the name `current` itself, symbolic links standing in for a name or a version, and directories with no `company.toml` are not listed. A link that is missing, is not a link, points outside the company, or names a version that is not listed refuses the launch, naming the team key and the pin, and marvel does not fall back to another version.
- Either way, the version is **resolved once per launch** and recorded on the session. A running session never changes version.
- A role with no `definition` behaves as today. Nothing existing changes until a manifest opts in.

## Checking a role's libraries

What this version does, ahead of the rest of this page. A role with a `definition` has its team's libraries resolved, hashed and compared with the host's accepted list, then checked as [company-recipe-schema.md](company-recipe-schema.md) lists. A role that passes is started from the checked bytes. A role that fails is not started: it must never start without the text it names. A role with no `definition` starts as before, also when its team's pin is broken.

The client config holds these. `marvel config companies add|remove|accept|drop|spawn-log|list`, `marvel config tools set|list` and `marvel config vars set|list` write and show them. A change by these new commands keeps the file's other settings and comments (blank lines may move). They refuse a file that holds a second document or only comments, and they refuse to change a key a YAML merge supplies or an anchored value; `remove` and `drop` take out an anchored entry when nothing else uses its anchor. The older commands that write the file (`add-cluster`, `use-cluster`, `remove-cluster`, `repoint`) do none of that: they write the file anew, so comments and any second document are dropped, and merged keys and aliases are written out as plain values. Every command that writes the file replaces it whole, needs its folder writable, refuses a config that is read-only or belongs to another user, and takes one lock, so two run at once lose neither change; it waits five seconds for the lock and then refuses, naming the lock file. `accept` compares the hash with an installed copy and says when there is none to compare; it refuses a second hash for a version already listed. There is no command to unset a tool, a var or the spawn log.

```yaml
companies:
  roots: [/path/to/libraries]
  accepted:
    - {name: acme-roles, version: 2026-11-01-ecc28ac, hash: <the 64-character tree hash>}
  tools: {director-mcp: /absolute/path/to/director-mcp}
  vars: {bus.global_domain: hub}
  spawn_log: ~/.local/state/wardrobe/spawn.log
  checks:
    - {path: /absolute/path/to/director-mcp, env: [DIRECTOR_GLOBAL_DOMAIN]}
  check_timeout_max: 5m
```

- `recipe`, `params` and `allow_proposal` on a role with no `definition` are refused at parse. `recipe = ""` and `allow_proposal = false` count as not set.
- A check that has not finished after one minute (plus its pre-flight's limit, when it runs one) is a refusal that says so, until it answers. An answer that comes later than that is dropped.
- A library is accepted when its name, version and tree hash are one entry. No list refuses every library, and the refusal names the hash it read.
- The check runs in the background, one per role at a time. The first pass says the libraries are still being checked. A check still running is not replaced on its own.
- A role refused for what its library, definition, recipe or the accepted list say is held: no check is made again until `marvel reset-health <workspace>/<team> --role <role>`, or an apply that changes what the check read (the libraries pinned, the role's definition, recipe, parameters, env, runtime or run mode, or the workspace's placement). The hold and its reason are kept over a restart. A hold that could not be written to disk is gone after a restart; the role is then checked again before anything starts. A headless or scheduled role is never held; its refusal stands for one minute. What fails about the runtime of a one-off `marvel run` never holds the role; a refusal of the role's libraries does, whoever asked. That hold stands even when enough seats of the role are running, because the role's next start would be refused the same way. A start already past its check when the hold is reset may still start, and writes no hold or count.
- What waiting may mend (a check over one minute, a local read or write that fails, a library that changed while it was read) is retried instead: 30 seconds after the failed check ends, then 1, 2 and 4 minutes, then every 5 minutes. After an hour of that the role is held. The count starts again when a seat starts, when the role changes (once the next check is asked for), when the last failure is more than 10 minutes old, and on a restart of the daemon.
- A check that never returns is held after an hour and no second check runs beside it. `reset-health`, an apply that changes the inputs, removing the role and scaling it to zero put a running check out of date: its answer is dropped and the next start checks again. With three earlier checks of one role still running, no other is started; restart the daemon if they do not end. A restart keeps a hold already made; a count still running starts again.
- A passing check starts one seat, and only if the pane is asked for within thirty seconds of the check's end. The accepted list is read again when it is used, and once more before the pane is made. What starts is the bytes that were hashed, whatever the files say by then.
- A refusal after a pass to apply the definition (by marvel or by the adapter) or for the accepted list holds the role. A launch file or spawn line that cannot be written is retried as above. A failure that is not about the definition (tmux) stands for one minute, unless a newer check has begun.
- A name the seat's failover account sets wins over the recipe, in set and in unset.
- A recipe's args, env and params show on the command line or in the seat's environment, so they are no place for a secret.
- The prompt and the MCP servers go in files only the daemon's user reads, removed with the session.
- With `spawn_log` set, each start appends one line in wardrobe's form; a line that cannot be written, or a `spawn_log` that is not a regular file, refuses the start. The line means a start was asked for: tmux may still refuse it. Unset, the role starts, the record is kept on the session, and `marvel describe team` says no spawn log is set.
- Refused, never left out: `notes`, a container placement, a runtime `backend`, any adapter but `claude`, a wrapper or shell-text command, and a role or recipe that passes a flag marvel writes (`--append-system-prompt`, `--system-prompt`, `--settings`, `--mcp-config`, `--strict-mcp-config`) or `--`, a recipe that sets `DIRECTOR_GLOBAL_DOMAIN` for a role that does not hold the global tier, a scheduled run that skips permission checks, and a schedule with `concurrency = "replace"`.
- An apply waits for a launch that is past its last check; the seat it then meets is a running one, and stays. A slow launch therefore delays an apply, and a waiting apply delays every other launch; a launch can make four tmux calls of up to 10 s each.
- A health restart of an interactive definition role is a standing replacement with the cause `health-restart`: the new seat starts beside the old one, which is ended only once the new one is ready. Admission is not asked, since the seat count ends where it began. A held posture, the bus gate, a hibernate, an exposure hold, a prune or a shift holds the start of the restart and the making of the new seat. Once the new seat is ready, the old one is ended whatever they say. One replacement stands per role, so a second unhealthy seat waits. A restart is counted when the old seat has been ended for a ready new one. A start that is refused, and a new seat still not ready at the shift timeout, count nothing: the old seat stays and is asked for again. A new seat that crashes is made again only after the role's backoff window, and `max_restarts` stops new tries with the old seat kept. A kill of the old seat that fails is tried again. For every cause of a definition role's replacement, an old seat marked failed, with no failed kill recorded on it, is kept until the new one is ready, and past the shift timeout it stays. One whose kill has already failed is still ended. A headless or scheduled definition role runs tasks, not a standing seat, and restarts as a role with no definition does: the run is ended first, and its successor waits out the backoff and needs a new library check, which may refuse it. A shift and a replacement also start the new seat first.
- Not checked: that a library's files are read-only, and, for a recipes library the role does not use, anything beyond its hash and its place on the accepted list.
- A team with no `company` is refused: the builtin company is not built.

### Pre-flight checks

A recipe's `[preflight]` is a command that has to exit 0 before the role is started. A library picks its arguments and marvel runs it outside any session's sandbox, so the host says which programs may run. `companies.checks` lists them, each an absolute `path` and an optional `env` list of names. There is no verb for it: edit the config by hand. With no list, every pre-flight is refused.

A listed program must be safe with any arguments, so never list a shell or an interpreter. marvel follows the path one part at a time, as the system does, and runs the file it reaches. Every folder and link passed through, and that file, must belong to root or to the daemon's user, and no folder or file may be writable by everyone (a sticky folder excepted). A group that can write is trusted: `/opt/homebrew/bin`, for one, is writable by a Mac's admin group. The list allows a path, not bytes, and it does not guard against another process of the same user.

The environment is built from nothing:

- `HOME`, `USER`, `LOGNAME` and `PATH=/usr/bin:/bin:/usr/sbin:/sbin`.
- The seat's names and bus settings as the launch builds them: `MARVEL_SESSION`, `MARVEL_TEAM`, `MARVEL_ROLE`, `MARVEL_WORKSPACE`, `NATS_URL` (without any user or password), `DIRECTOR_AGENT_ID`, `DIRECTOR_TEAM`, `DIRECTOR_WORKSPACE`, `DIRECTOR_CLUSTER`, `DIRECTOR_GLOBAL_ROLE`, `DIRECTOR_NATS_USER`.
- `DIRECTOR_NATS_PASS_FILE`, the path of the seat's own bus password file, when it has one. The seat that starts uses the same file. It is removed when the check does not pass, when the launch is refused, and when a pass is put out of date or left unused for 30 seconds. Once the seat's pane is up the file is the seat's, whatever fails afterwards. One case is left: a daemon killed between writing and removing it leaves a file that the start-up sweep removes only under the sweep's own conditions.
- An address that cannot be parted from its password is left out of `NATS_URL`. When none is left, the check is refused, since an empty address would send it to `director-mcp`'s default bus.
- From the recipe's and the role's env, only the names the host lists for that program. Others are not passed, and a refusal names them without values. A name that contains `TOKEN`, `PASSWORD`, `PASSWD`, `PASSPHRASE`, `SECRET`, `CREDENTIAL` or `APIKEY`, or ends in `_KEY`, `_PASS`, `_CREDS` or `_PAT`, in any case, does not pass, listed or not, and neither do the seat's own login names. A list that names a loader or lookup variable (`PATH`, `HOME`, `LD_*`, `DYLD_*` and the like) allows nothing.

The command runs in `/` with no input, and its output is discarded. It must not print a secret anyway. Do not pass a secret as an argument: other users can read arguments with `ps`.

Exit 0 starts the seat. Exit 75, a run past its time limit, death by a signal, or a start the OS refuses is retried on the schedule above. Any other status holds the role. The refusal gives the command as the recipe writes it, with `{param:}` and `{var:}` unfilled, to run by hand. Until `director-mcp` exits 75 when it cannot reach the bus, a dead bus holds the role. A bus that is up while JetStream is not ready yet makes `director-mcp` exit 1, so that holds the role too, until a person resets it with `marvel reset-health`.

Marvel kills the whole process group at the limit, and again after the command exits and before it is reaped. A program that leaves the group is not followed. Stopping or re-executing the daemon ends running checks, and waits for a launch that has its pass and a password file until the seat's pane is attached and its record write has been tried, or the file is removed. That wait has no limit of its own: a launch that is stuck, or a killed check that does not exit, holds the stop. A launch that asks after the stop has begun gets no pass and is not started.

## Verbs marvel owns

| verb | does |
|---|---|
| `marvel get companies` | each `name@version` in every root: root, hash, source, whether it is `current`, which teams use it |
| `marvel describe company <name[@version]>` | its definitions and their status |
| `marvel get cast` (#946) | the running teams, each with `name@version` and hash as resolved at launch |
| `marvel describe session <s>` | adds the working copy's origin and whether it still matches |
| `marvel work` / `apply` | refuses a missing pin, an ambiguous name, a hash mismatch, a writable version or a retired definition |
| `marvel doctor` | reports root and working-copy problems, read-only |
| `marvel config companies add|remove <path>` | sets the roots by command |
| `marvel config companies accept|drop <name> <version> <hash>` | sets the accepted list |
| `marvel config companies spawn-log [<path>]`, `marvel config tools set <name> <path>`, `marvel config vars set <var> <value>` | the other host settings a start reads; each group has `list` |
| `marvel company export builtin <dir>` | writes the builtin out to a path the user names, for forking into a new master |

marvel writes reference copies only in its own store, and only the builtin. It has no `install`, `fetch` or `activate` for outside content: another library comes from an installer that owns its own store (sideshow `docs/marvel-company-target.md`). Unpacking a tree into a root by hand is not a supported install; such a tree has no owning tool, and on a host using E2 the owner cannot write the store anyway.

## Build order

Each step is its own PR, red test first, and lands before the next one starts. The tests are in the next-but-one section.

1. **Wire the pins.** `company` and `recipes` keys on a team in the manifest; at launch, `Resolve` and `Check`; the resolved `name@version` and tree hash recorded on the session. A role with neither key launches as today.
2. **Roots by command.** `companies.roots` in the client config, `marvel config companies add|remove`, read at each apply and launch.
3. **The views.** `marvel get companies`, `marvel describe company`, and `marvel get cast` (#946).
4. **The builtin.** Embed and materialize `builtin/<marvel version>/`, and `marvel company export builtin`.
5. **E1.** Add deny-write rules for every root and every other session's working copy to the profile a session launches under.
6. **Working copies.** `origin.json` and the mismatch report in `describe session` and `doctor`.

Steps 1 to 3 give a team a pinned library and a view of it. Steps 4 to 6 can follow in any order.

## What it replaces

Launch scripts that read a library at spawn and pass the slice in `--append-system-prompt`. With a company pinned, the claude adapter passes the rendered definition as its one system prompt (the same single-prompt rule as today, claude.go). Wrapper commands stay supported for anything else they do.

## Tests (for the builder's red/green PR)

- Given a role with neither `company` nor `definition`, when it launches, then its command and args are today's, and no root is read.
- Given a role with a `definition` and a team with no `company`, when it launches, then the prompt is the builtin's definition.
- Given a fresh marvel store, when the daemon starts, then `builtin/<marvel version>/` exists, read-only, with the hash of the embedded bytes; a second start writes nothing.
- Given `company = "x@1"` in no root, when `marvel work` runs, then it refuses and names the roots it read.
- Given `x` in two roots, when a team pins `x` or `x@1`, then apply refuses and names both roots.
- Given a root added with `marvel config companies add` while the daemon runs, then the next apply sees it, with no restart.
- Given `x@1` recorded with hash H and its tree later changed, when a role launches from it, then the launch is refused and names both hashes.
- Given `x@1` whose files are read-only but one directory is writable, then apply refuses and names the directory.
- Given a root holding `x/.1.partial/` and `x/.lock`, then neither is listed or hashed. Given a name whose versions have no `company.toml`, then it is not listed.
- Given the worked vector's tree, then the computed hash equals the one above.
- Given a session launched under E1, when it writes into a root, then the write fails with the sandbox's own error, and a write into its own working copy succeeds.
- Given a working copy edited after launch, then `describe session` reports the mismatch, and a root or sideshow source containing it is refused.
- Given `company = "x"` and `current` flipped from 1 to 2 while a session runs, then that session's record still shows `x@1`, and the next launch shows `x@2`.
- Given a definition with `status = "retired"`, then apply refuses.
- Given any of the above, the daemon writes nothing under any root but its own store (sandbox profile denying writes outside scratch, with a blocked-write control).

## Open for the ruling

1. Name-only pins as the default for fleet teams, with exact pins for experiments and rollback. I recommend this; it is what removes the per-host edit.
2. E1 on by default for every session marvel launches, once step 5 lands. I recommend it: without it, write ownership is convention. Since #1260 it is a set of rules added to the launch profile, not a new launch path.
3. E2 per host, the owner's choice.
4. The build order above, starting with step 1. I recommend it: step 1 is the smallest change that makes a team's library visible, and #946 waits on it.

This recommendation is valid until 2026-12-04, or until a manifest key for `company` or `recipes` lands, whichever comes first. The architect re-checks it then.
