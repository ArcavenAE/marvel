# Admin Guide

This guide covers daemon setup, remote access configuration, SSH key
management, and operational concerns.

## Host prerequisites

### Software the host needs

- **tmux 3.5 or later.** Every session runs in a tmux pane, so tmux is required. Version 3.5 gives a reliable exit status for a finished headless run; an older server loses the exit code for a share of exits, and marvel then treats the result as unknown and retries it, never as completion.
- **nats-server, only for a managed bus.** A cluster that declares a managed message bus needs `nats-server` on the daemon's PATH. A cluster with no bus does not. marvel needs nats-server 2.14.0 or newer, the floor `marvel doctor` checks. The fleet is verified against 2.15.0, pinned in `mise.toml`, which is in a source checkout; from a source checkout `mise install` fetches it. An install user installs a release at or above 2.14.0 by any means (for example `brew install nats-server`).
- **A logged-in harness, only for a real seat.** A seat that runs Claude Code, Codex, opencode, goose or freehand needs that harness installed and able to reach its model: logged in or, for goose, with a provider key in goose's own keychain entry or the seat's environment; goose's provider and model come from `GOOSE_PROVIDER` and `GOOSE_MODEL` in the role's env. marvel has an adapter for each; see "Freehand seats" for what freehand needs. The demo from `marvel example demo` and the simulator need no harness and no login.

`marvel doctor` reads the host and prints one line per check, with a fix line under each failure. It writes nothing itself; a harness's own status command may write that harness's files. A `login` line that passes means a login is saved, not that the vendor still accepts it, and an unknown login does not fail the command. Claude's status may also count a key set in the environment doctor runs in, and opencode's login is not checked. goose has no status command that only reads, so doctor skips it. For freehand, only a saved login counts.

### The host must stay awake

A cluster host must not idle-sleep while it carries seats. A sleeping host
stops everything at once: the daemon, the bus and its leaf link to a shared
hub, and every session. Its peers see silence, not an error. Nothing on the
bus says why, and another cluster cannot wake it.

This matters most on laptops, whose power settings usually let them
idle-sleep.

Display sleep is fine; only system sleep stops the cluster. Closing a
laptop's lid is a separate case that the settings below do not address.
Wake-on-LAN is not a remedy: its magic packet has to reach the host on the
same network segment, so a peer on another network, or across a router or a
VPN, cannot send it.

On macOS, either of these keeps the system awake (pick one):

- **Hold a power assertion** for as long as the cluster runs:

  ```sh
  caffeinate -s    # prevents system sleep; valid only on AC power
  caffeinate -i    # prevents idle sleep, on battery as well
  ```

  The assertion lasts while the `caffeinate` process runs and is released
  when it exits. No system setting changes. To tie it to the daemon's
  lifetime, pass the daemon's process id:

  ```sh
  caffeinate -i -w <daemon-pid>    # released when that process exits
  ```
- **Turn off system sleep on AC power:**

  ```sh
  sudo pmset -c sleep 0
  ```

  This needs admin rights and changes a system setting that persists until
  you set it back.

To check what is holding the system awake, and when it last slept:

```sh
pmset -g assertions    # current power assertions, by process
pmset -g log           # history of sleeps and wakes
```

On Linux, run the daemon under `systemd-inhibit --what=idle:sleep`, which
holds an inhibitor lock for as long as the daemon runs. A desktop
environment's own automatic suspend setting (GNOME's, for example) is
separate and must also be off. To rule out sleep on the host entirely:

```sh
sudo systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target
```

That changes a system setting until the targets are unmasked. These Linux
lines were not verified on a Linux cluster host.

### macOS: grant the terminal Local Network access

On macOS, an app needs the Local Network permission (System Settings, Privacy
& Security, Local Network) before it can reach hosts on the LAN. Without it,
every LAN connection from that terminal fails with `No route to host`, which
reads as a routing problem. The permission prompt can sit unanswered on a
fresh machine, so grant it to the terminal that will run the daemon and its
checks before testing any LAN path.

### macOS: seats do not read the privacy folders

On macOS a command a seat runs is charged to the daemon, so a seat that walks
the home folder (`du -sh ~`, a `find` from `~`) makes macOS ask "marvel would
like to access" Music, Photos, Documents and the like. Marvel starts every seat
under a sandbox-exec profile that refuses those paths, so the walk fails inside
the seat and no prompt is raised. It needs no setting.

The profile denies read and write on `Desktop`, `Documents`, `Downloads`,
`Music`, `Pictures`, `Movies`, `Library/Mobile Documents`, `Library/Calendars`,
`Library/Mail`, `Library/Messages`, `Library/Safari` and
`Library/Application Support/AddressBook` under the home folder, on
`~/OrbStack`, on `/Volumes`, and on every mount of type `nfs`, `smbfs`, `afpfs`
or `webdav` found when the seat starts. A network mount made after a seat starts
is covered by that seat's next start. A seat's own working directory is allowed
back when it lies under one of these folders.

A role that must read one of these folders sets `tcc_deny = false` (YAML:
`tcc_deny: false`). A role that runs `sandbox-exec` itself sets it, because an
inner `sandbox-exec` fails under an outer profile ("sandbox_apply: Operation not
permitted"); such a role carries the same deny rules in its own profile. A role
that names `sandbox_profile` gets the deny rules appended after its profile.
Linux hosts are unchanged. The design is in `docs/design/seat-tcc-deny.md`.

### A plain command under `sandbox_profile`

A role whose image has no adapter runs a plain command. Under `sandbox_profile`
marvel makes a private directory for the seat, passes it to the profile as
`SESSION_DIR`, and sets `MARVEL_SEAT_HOME` to it for the command. A
`MARVEL_SEAT_HOME` in the role's own env is replaced by marvel's. Without a
profile no directory is made and marvel does not set the variable.

Do not assume the directory is empty. It is derived from the session name, so a
seat restarted under the same name finds the files of the run before, and
successive firings of a scheduled role normally share it. A script clears what it
does not want. A profile that names `DIRECTOR_MCP_BIN` also has a director state
folder made in it.

Removing a session for good removes the directory only in some cases. A shift
stops the old seat without removing its directory, which stays until
`marvel reap --homes --confirm`. A directory with a non-empty `sessions` folder,
or with a daemon marvel cannot account for, is kept.

If the command changes the directory's mode from 0700, later launches under that
name are refused until the mode is put back.

A `MARVEL_SEAT_HOME` in an account's env is applied after marvel's and wins, so
the variable can then name a different directory from the profile's
`SESSION_DIR`. A cluster's `seat_env.unset` that names the variable still
removes it from the pane.

`HOME` is unchanged. A command that writes under `$HOME` is still refused unless
the profile allows it, so point its state at `$MARVEL_SEAT_HOME` or grant the
path in the profile.

### The path to a private harness home

This applies to every harness that gets a private home, a plain command under a
profile included. marvel does not start a seat in a private harness home when
another account could change the path to it. Every directory on that path, links
followed, must belong to the daemon's user or to root, and must not be writable
by its group or by others unless it is sticky. marvel reads owners and modes;
access control lists are not read.

The setups this usually stops are a home under a folder that is group-writable
and not sticky (mode 0775 included, also when the group is the user's own), and
a home under a folder owned by another account that is not root (some mapped
mounts, or a daemon running as root over another user's folder).

The check applies at the next launch of an existing seat. That seat is held,
with the directory named, and tried again on a later pass. Running seats are
left alone, and files stay where they are.

The refusal names the directory; correct its owner or mode, or move marvel's
home. A codex seat relaunched under the same name keeps the home its record
names, which is checked again.

## Starting the daemon

### Local only (default)

```bash
marvel daemon
```

Listens on `~/.marvel/run/marvel.sock`. Only processes on the same machine can
connect. No authentication required: anyone who can reach the socket
can issue commands.

**When to use:** Personal development machine, single-user, no remote
access needed.

### With remote access

```bash
marvel daemon --mrvl
```

Starts both the Unix socket (local) and the mrvl:// listener (remote,
port 6785). The mrvl:// listener is an embedded SSH server, with no dependency
on the system's sshd.

On first run, the daemon generates an ed25519 host key at
`~/.marvel/ssh_host_ed25519_key`. This key identifies the daemon to
connecting clients.

Output:
```
marvel daemon listening on ~/.marvel/run/marvel.sock (unix)
mrvl:// listener on :6785
remote access: --cluster <name>  (config: mrvl://<host>:6785)
```

**When to use:** You want to manage agents from another machine, or
you're running a shared daemon that multiple people connect to.

### Custom port

```bash
marvel daemon --mrvl :7000
```

**When to use:** Port 6785 is taken, or you're running multiple daemons
on the same host.

### Custom socket path

```bash
marvel daemon --socket "$HOME/.marvel/run/second.sock" --mrvl
```

**When to use:** System service configuration, multiple daemons on one
host (each with a different socket path). Put the socket in a directory only
the daemon's user can enter (mode 0700), such as `<marvel home>/run`, and not
in a shared directory such as `/tmp` or `/var/run`.

### Starting the daemon on macOS

On macOS the daemon's session decides whether its seats can log in. Claude Code
reads its credential from the login keychain, and macOS grants keychain access by
security session, not by environment or `HOME`. A daemon parented under a
detached tmux server runs in a session with no access to the login keychain, so
every seat it starts comes up at the login prompt while `marvel get sessions`
reads `running`. Nothing in marvel's own health checks shows it
([finding-041](../_kos/findings/finding-041-daemon-needs-a-keychain-capable-session.md)).

Start the daemon from your own login terminal: a Terminal or iTerm window you
opened as yourself, not a detached tmux session and not an ssh session that has
no keychain. If the shell is a Claude Code shell, drop its session markers on the
way in:

```bash
env -u CLAUDECODE -u CLAUDE_CODE_ENTRYPOINT -u AI_AGENT marvel daemon &
```

Finding-041 reports that a daemon started in such a terminal passes the
terminal's keychain access to the seats it spawns. Then run `marvel doctor`. Its
`keychain` line asks the daemon, from the daemon's own session, whether it can
reach the default keychain's settings. The check runs `security show-keychain-info`
with no keychain named, which reads those settings and never an item. The daemon's
answer to doctor carries two booleans and, on a failure, a short class (an exit
status, a timeout or a missing program). The rendered line carries no keychain
content.

The line is a fact and not a verdict. When the settings are reachable it prints
`INFO`, not `PASS`, because finding-041's failure is a refused item read and
nobody has yet shown that this command fails in such a session, so a reachable
answer does not prove the credential is. It does not say a seat's credential is
valid either; the `login` lines cover that. When the command fails, the line is a
`FAIL` that names how it failed and says to start the daemon again from a login
terminal if it was not started from one. The failure of that command in a bad
session has not been measured, so the `FAIL` branch is covered by tests that stand
in for the command and not by a run in a session without keychain access.
Measuring it on a seat in such a session is open follow-up work.

### Background daemon

```bash
marvel daemon --mrvl &
```

Marvel ships no systemd unit and no launchd plist. What is supported today is
starting the daemon yourself from a login terminal, as above. Whether a launchd agent that
runs in your login session can reach the keychain has not been measured in this
repository: finding-041 measured only the detached tmux case, and only that case
is known to fail. A shipped unit file or plist, with its keychain behavior
measured, is follow-up work.

By default the daemon tees its stderr into `~/.marvel/log/daemon.log`
and writes its pid to `~/.marvel/run/daemon.pid`. Both are created
with marvel-standard permissions (log 0600, pid 0644) inside the
0700 data directory. A second daemon started while the first is
still running refuses with a clear error.

Tail the log from anywhere on the daemon host:

```bash
tail -f ~/.marvel/log/daemon.log
```

Override the paths with `--log-file PATH` or `--pidfile PATH`, or
disable either with an empty string:

```bash
marvel daemon --log-file="" --pidfile=""     # pure stderr, no pidfile
marvel daemon --log-file /var/log/marvel.log # systemd-friendly path
```

Stop with:
```bash
marvel stop              # detach: agents keep running
marvel stop --teardown   # end every agent, then stop
```

### Shift timeout

A rolling shift that never reaches readiness (for example a heartbeat-checked
role whose new generation never beats) is aborted and rolled back with a
`team.shift-timed-out` event. The bound defaults to 10 minutes. Tune it with
`--shift-timeout` (a Go duration) or the `MARVEL_SHIFT_TIMEOUT` environment
variable:

```bash
marvel daemon --shift-timeout 2m        # abort a stuck shift after 2 minutes
MARVEL_SHIFT_TIMEOUT=15s marvel daemon  # same, via the environment
```

The flag wins when set; otherwise `MARVEL_SHIFT_TIMEOUT` is parsed; unset keeps
the 10-minute default. A short value is also how you demonstrate the timeout
without a 10-minute wait (see the Act 1d beat in `docs/demo.md`).

### Quota readings across a restart

The daemon keeps the account quota readings it receives (the series behind
`account.series` and `account.delta`) in memory for eight days, and also appends
each one to a day file under `state/account-series/` in the marvel home, one
`YYYY-MM-DD.jsonl` per UTC day, mode 0600. On start it reads the last eight days
back, so a restart no longer empties the series. A line that cannot be read is
skipped and logged. Day files whose day ended more than the retention ago are
removed at start and when a new day's first reading arrives.

The retention defaults to 90 days. Set it with `--account-series-retention` (a Go
duration) or the `MARVEL_ACCOUNT_SERIES_RETENTION` environment variable; the flag
wins when set, and unset keeps 90 days. A retention under eight days is raised to
eight, the length of the memory window, so a short setting cannot shorten what a
restart reads back. A negative value is refused at start:

```bash
marvel daemon --account-series-retention 720h   # keep 30 days of day files
```

If the directory cannot be made or written, the daemon logs it and keeps
answering from memory.

### Detach vs teardown

`marvel stop`, SIGINT, and SIGTERM all *detach*: the daemon
checkpoints its state file and exits while every agent keeps running
in its tmux pane. The next `marvel daemon` reads that state back and
adopts the live panes, so restarts and upgrades cost no agent context.
Agents whose panes died while no daemon was running are reaped on the
first reconcile pass, exactly as if the daemon had never left.

`marvel stop --teardown` is the clean-machine variant: every session
is deleted and every workspace tmux session killed before the daemon
exits, leaving nothing to adopt.

Detach relies on the state file. With `--state-bolt=""` there is no
recorded intent to come back to, so the next start kills every
`marvel-*` pane it finds.

## A suspended cluster, and `marvel status`

A suspended cluster is one whose tmux server and recorded seat processes are
stopped in place, not killed, so each seat keeps its context and its in-flight
turn. The daemon records a suspend before it signals anything: who asked, when,
the tmux server, and every other process it stopped, each with the start time
it was recorded with. A cluster with no record is running.

This build can read and settle a suspend record; no marvel verb starts one. The
freeze and resume mechanism is in the `internal/suspend` package, and the
daemon calls it only at start, to settle a record that exists (below). Nothing
in the CLI freezes a fleet yet, so a record can come only from a later binary.
The rest of this section is what an operator can see and do about one.

### Reading it: `marvel status`

```sh
marvel status
marvel --cluster <name> status
```

It prints whether the cluster is running or suspended. A running cluster prints
`cluster: running`. A suspended one prints, on stdout:

- `cluster: <state> since <time> (<elapsed> ago) by <actor> via <source>`, where
  the state is `suspended`, `suspending` or `resuming`;
- how many seats were recorded at stop time, plus the tmux server;
- a line saying bus presence lapses while suspended, so a presence reader shows
  every seat as gone until resume;
- the manual resume recipe (below).

The daemon answers from its suspend record without taking its controller lock
and without calling tmux, so `marvel status` answers while the fleet is frozen,
which is when nothing else does. If the daemon does not answer, `status` reads
the mirror the daemon keeps beside its socket, `<socket>.suspend.json`, and its
first line says `daemon not answering; read from the suspend mirror beside its
socket`. A TCP or `mrvl://` address has no mirror on the host that runs the
command, so there `status` reports an error and exits 1. A daemon that predates
the verb answers `unknown method`, and `status` says so and exits 1.

If the daemon answers but its stored record could not be read or parsed,
`status` prints `cluster: unknown`, with the reason, and says the mirror was
left in place and that, if the fleet is frozen, the resume is by hand from it.
`unknown` comes only from a daemon that answers. With the daemon down, a mirror
that cannot be parsed, or no mirror at all, is an error and exit 1; a missing
mirror is not read as `cluster: running`.

Exit codes: 0 running; 3 suspended, partway through a suspend or resume, or
unknown; 1 an error. This is not `marvel bus status`, which reports the message
broker.

### What a daemon does with a record at start

The daemon reads the record before it adopts anything, because adopting under a
stopped tmux would block the whole start.

| Record at start | What the daemon does |
|---|---|
| `suspended`, and its tmux server is alive | Serves held: it does not adopt or call tmux, and refuses every request except the read methods that answer while starting, with `cluster suspended; run marvel resume`. That names a verb this build does not have, and nothing in this build ends the hold in a running daemon (see "Resuming by hand"). The log says it is serving without adopting. |
| `suspended`, and its tmux server is gone (a reboot, or a server killed by hand) | Clears the record, records `cluster.suspend-cleared` at warning severity, and adopts as usual. |
| `suspending` or `resuming`, left by a daemon that stopped partway | Resumes every recorded process that is still the one recorded, clears the record, and records `cluster.suspend-interrupted` at warning severity. It keeps serving held if a record remains. |
| `suspended`, and the daemon cannot tell whether the server is alive | Keeps the record and serves suspended. |
| A stored record that cannot be read or parsed | Keeps the mirror and serves held. `marvel status` reads `unknown`. |
| A record whose state is none of the above | Keeps the record and serves suspended, with a log line naming the state. A later binary could write one. |

Read the two events with `marvel events --kind cluster.suspend-cleared` and
`marvel events --kind cluster.suspend-interrupted`. The log lines carry the same
text.

### Resuming by hand

`marvel status` on a suspended cluster lists a recipe for the operator to run
only if marvel cannot resume. It is one line per recorded process, the tmux
server and then each seat:

```
kill -CONT <pid>   # tmux server, started <time>, pgid <pgid>
kill -CONT <pid>   # seat, started <time>, pgid <pgid>
```

Each line carries the start time and process group recorded with the pid. Before
you signal one, check that the pid still names that process, because a pid that
now belongs to another process must not be signalled. Every recorded process
needs its own `kill -CONT`. The resume is the operator's by hand, never a
seat's and never a remote key's.

In this build the recipe brings the processes back and not the daemon. A
`kill -CONT` does not touch the record, and the held daemon has no verb that
clears it, so after a hand resume the daemon keeps refusing work and `marvel status`
still reads `suspended`. A restart finds the same record with a live server and
holds again. What clears a `suspended` record is a daemon start that finds the
recorded tmux server gone: it clears the record, records
`cluster.suspend-cleared`, and adopts as usual. A `suspending` or `resuming`
record is cleared at start by resuming its processes. The missing verb is
tracked in
[marvel#1254](https://github.com/ArcavenAE/marvel/issues/1254).

## SSH key management

The mrvl:// listener authenticates clients using SSH public keys stored
in `~/.marvel/authorized_keys` (OpenSSH format, same as `~/.ssh/authorized_keys`).

For the full client + daemon key workflow, including generating
dedicated marvel keys, permission conventions, the `~/.marvel/` layout,
and `marvel keys doctor`, see the [keys guide](keys.md).

### Typical workflow

1. **Client:** `marvel keys generate` creates `~/.marvel/keys/client_ed25519`
2. **Client:** `marvel keys show | pbcopy` copies the public key
3. **Admin:** `marvel keys authorize /path/to/client.pub` on the daemon machine
4. **Client:** `marvel config add-cluster prod mrvl://host` (auto-attaches the default identity)
5. **Client:** `marvel --cluster prod get sessions`

### Authorizing a client

On the daemon machine:

```bash
marvel keys authorize /path/to/client.pub
# or, if you received the pubkey as text:
echo 'ssh-ed25519 AAAA... alice@laptop' | marvel keys authorize /dev/stdin
```

`authorize` is aliased as `add` for compatibility with earlier releases.

Each file holds one public key (blank and `#` comment lines are ignored).
A file with two keys, other text, or options on the key line is refused and
nothing is written. To hand someone a key that can only push, list and
delete credentials, add `--scope credential-push`; the command prints
`authorized <fingerprint> scope=<scope>` when it succeeds. `--scope file`
makes a key that may only call `marvel cp`, and only where the daemon owner's
cp policy also allows it (see [The cp policy](#the-cp-policy)).

```bash
marvel keys authorize --scope credential-push /path/to/client.pub
```

**If you edited `authorized_keys` by hand:** a line with any option other than
`marvel-scope` (`from=`, `restrict`, `command=` and the like) no longer
authenticates, because marvel enforces none of them. A quoted or misspelled
`marvel-scope` is refused too. Remove the other options from the line; the
daemon log names the one it refused.

### Listing authorized clients

```bash
marvel keys authorized
```

Output:
```
FINGERPRINT                                         TYPE         COMMENT
SHA256:abc...                                       ssh-ed25519  <user>@laptop
SHA256:def...                                       ssh-ed25519  deploy@ci
```

### Revoking a client

```bash
marvel keys revoke SHA256:abc...
```

The client can no longer connect via mrvl://. Local Unix socket access
is unaffected (it has no authentication).

### Viewing the host key fingerprint

```bash
marvel keys host-fingerprint
```

Share the fingerprint with clients so they can verify they're connecting
to the right daemon. Clients record trusted daemon keys in
`~/.marvel/known_hosts`; first connection prompts interactively, and
`marvel keys trust <cluster>` shows the fingerprint and asks before it records
the key (`--yes` skips the question for scripted bootstraps). Host key changes are
detected and refused; see the [keys guide](keys.md) for details.

## Cluster configuration

Clusters are stored in `~/.marvel/config.yaml`. This is the client-side
config; it tells the CLI how to reach each daemon.

### Add a cluster

```bash
marvel config add-cluster <host> mrvl://<host>
marvel config add-cluster staging mrvl://deploy@staging.example.com:7000
marvel config add-cluster dev ~/.marvel/run/dev.sock
```

Use a DNS name for a remote host, not an IPv4 literal. A name lets the dial recover on
its own when the host moves; a literal keeps dialing the old address until a person
edits the config. `add-cluster` warns on a literal (for example `mrvl://192.0.2.7:6785`)
and still writes it.

### List clusters

```bash
marvel config list
```

Output:
```
* local           ~/.marvel/run/marvel.sock
  <host>          mrvl://<user>@<host>
  staging         mrvl://deploy@staging.example.com:7000
```

The `*` marks the current cluster.

### Read every cluster

`marvel get sessions --all-clusters` reads each cluster in this file in
parallel, and `--cluster a,b` reads the ones you name. The client config needs
at least one entry; an empty list is refused. Each cluster gets its own
10 second timer and its own status line. Two entries with the same address
are dialled once; two that reach one daemon some other way are both read and
then merged when the daemon reports the same pid and start time to each. The [user guide](user-guide.md#reading-several-clusters)
has the output, the `-o json` document and the exit codes.

### Switch clusters

```bash
marvel config use-cluster <host>
```

All subsequent commands go to the `<host>` daemon until you switch again.

### Remove a cluster

```bash
marvel config remove-cluster staging
```

### Config file location

`~/.marvel/config.yaml`. Created automatically on first use with a
`local` cluster resolving to `~/.marvel/run/marvel.sock`.

### Keys this release does not know

A newer marvel may write team, role or config keys that an older one does not
know. After going back to the older one:

- A stored role with such a key is held. No session of it starts, a shift or
  replacement of it is refused and none is triggered, and its stored bytes are
  kept. marvel starts no session of a held role and ends none by itself, apart
  from a scheduled run's own deadline and an end that was already asked for (a
  prune, or a retirement already pending). A person can still end one by name.
  A scale-down or a hibernate of the role is refused, and a shift in progress
  passes over it. The other roles of the team run as before. `marvel doctor` and
  `marvel describe team` name the role and the keys, never their values. To release it,
  apply an entry with no unknown key; apply names what it dropped. An entry
  that still has an unknown key leaves the role held.
- A stored team key with no role key holds nothing. It is kept, and `marvel
  doctor` names it. Applying the team replaces it, and apply says which.
- `marvel config` keeps keys it does not know when it writes `config.yaml`.

A team file with an unknown role or team key is reported by `marvel work` and
applied without it. To refuse such a file instead, set this on the cluster and
restart the daemon:

```yaml
clusters:
  - name: local
    team_file_unknown_keys: refuse   # report is the default
```

Whatever the setting, `marvel work` refuses a TOML file whose team or role
entry has two `name` keys, and a file whose unknown keys it cannot read.

### The environment of a seat (`seat_env`)

A seat's pane starts with the environment of the daemon's tmux server, which is
the environment the daemon was started with. A launchd or systemd daemon has a
short `PATH` and carries whatever its service file set, so a seat can miss tools
an interactive shell finds, and can hold variables it should not. The cluster
entry the daemon runs for can correct both, once, for every seat it starts:

```yaml
clusters:
  - name: local
    socket: ~/.marvel/run/marvel.sock
    seat_env:
      path_prepend: ["~/.local/bin", /opt/homebrew/bin]
      unset: [AWS_PROFILE]
```

- `path_prepend` puts these directories in front of the daemon's own `PATH` in
  the pane. A leading `~` is the home of the user the daemon runs as. A role
  that sets `PATH` in its own `env` keeps its value, and `seat_env` does not
  touch it.
- `unset` removes these variables in the pane, beside the session credentials
  marvel always removes. A name has to be a plain variable name (letters,
  digits and `_`, not starting with a digit).
- `secrets` maps a need a role can declare to the environment variable that
  carries it. Left out, it is `bd: BEADS_DOLT_PASSWORD`; write `secrets: {}` to
  opt out. The block holds names and never a value. The daemon reads each
  variable once at start, removes it from its own environment and holds it in
  memory only, and the variable is kept out of the tmux server the daemon starts,
  out of every tmux client it runs, and out of every pane (`env -u` in the pane
  command). A tmux server that is already running has the name removed from its
  global environment (`tmux set-environment -g -u NAME`, a name and no value on
  the argument list), which is what new panes read. A role gets the value only
  when its manifest says so:

  ```yaml
  roles:
    - name: builder
      seat_secrets: [bd]
  ```

  The pane of such a seat reads the value once from a private FIFO (mode 0700
  directory, removed after one write), so the value is on no command line and in
  no file. A role that does not list the need never sees the variable, so a
  seat that runs `bd` needs `seat_secrets: [bd]` in its role. If the cluster maps
  nothing for a need, or the pane does not read in time, the seat starts without
  the value and `marvel doctor` shows a `WARN seat-secret` line that names the
  need. A restart of the daemon with `marvel upgrade` carries the held value in
  memory across the reexec; if that fails the seat lacks it until an operator
  restart. A pane started before the daemon change keeps what it already had.
- The block is read when the daemon starts, so a change takes effect at the
  next daemon start and for seats started after it. Seats already running keep
  the environment they started with.
- A block that does not check out (a name with a space or an `=`, a relative
  directory, a colon inside one) is refused when the config loads. The daemon
  logs it and starts seats with no `seat_env` instead of failing to start.

It is host policy, so it lives in the daemon's own cluster entry and never in a
workspace manifest.

### Libraries a role may use

A role may name a `definition` from a library the team pins with `company` (and optionally `recipes`). marvel checks the library against the accepted list under `companies` in the client config and starts the role from the checked text and recipe, on the claude adapter. A refusal shows in `marvel describe` and `marvel events`. A refusal for a library that is not on the accepted list names its name, version and hash. A role refused for what its library, definition, recipe or the accepted list say is held, across restarts of the daemon, until `marvel reset-health <workspace>/<team> --role <role>` or an apply that changes what the check read. A check that runs longer than one minute, and a local read or write that fails, are retried for an hour before the role is held. Fixing the accepted list or a library folder alone does not release a hold. `marvel describe` lists held roles with the command; when you read through another cluster, add `--cluster <name>` to the command it prints.

The keys and the check are in [companies.md](design/companies.md#checking-a-roles-libraries).

## The message bus

A cluster may declare a message broker. Marvel provisions it, keeps its
structure correct, and can attach it to a shared hub. This section covers what
you declare, what marvel does with it, and what it does when something is
wrong.

### Declaring it

The broker is a cluster Services entry in the client config, under the cluster
that owns it:

```yaml
clusters:
  - name: local
    services:
      - name: bus
        class: message-bus
        provider: nats-server
        mode: managed
        listen: 127.0.0.1:4222
current_cluster: local
```

A managed bus needs an explicit `listen` address; marvel does not derive one,
and an entry without it is refused when the config is read. Pick any free port.
An entry written at the top of the file, outside a cluster, is not read at all.

`class` and `provider` are checked against registries, so a typo is refused at
read time rather than at attach. `mode` is one of:

| Mode | What marvel does today |
|---|---|
| `managed` | Renders the broker's config, starts it, supervises it, provisions its objects, mints the credentials sessions present, and keeps the structure correct. |
| `adopted` | Does not start or supervise the broker. Sessions receive `NATS_URL` and nothing else. |
| `external` | The same path as `adopted`: sessions receive `NATS_URL` and nothing else. |

The split that matters in the code is managed against not-managed, and
`adopted` and `external` are on the same side of it. The daemon branches once,
on whether the mode is `managed`; both other modes take the identical arm and
get a record that carries a URL. The declared mode is kept and reported, so
`marvel bus status` tells you which one you wrote, but nothing in the daemon
behaves differently between them yet. Choose by what you mean, and do not
expect the choice to change marvel's behaviour today.

The consequences of not-managed are worth stating plainly, because they are
what an operator actually feels:

- no credentials. Marvel mints nothing for a broker it did not render, and
  there is deliberately no field for a foreign credential, because holding one
  would be custody rather than issuance (ADR-009). Sessions get the URL and
  must be authorized some other way, or the broker must not require it.
- no structural health, no hold. Everything in the next two sections is
  managed-only. A not-managed broker is not read for structure and does not
  gate spawns.
- no leaf management. `marvel bus leaf connect` and `disconnect` act on a
  managed broker's rendered config, so they do not apply. `bus status` reports
  the leaf as `n/a`.
- a `url` is required. A not-managed entry with neither `url` nor `listen` is
  refused at read time.

A `bus:` block is the same record under an older spelling, lifted at read time
as the entry named `bus`. Declaring both is refused, with an error naming the
cluster and asking you to keep one spelling.

A `seat:` block gives a human director seat its own broker user:

```yaml
    seat:
      workspace: <ws>
      team: <team>
```

That user is named `director` and its password is written to
`<state dir>/nats/director.pass`. Sessions marvel spawned get their own
credentials stamped into their environment instead; the seat exists for a
session marvel did not start. `hub.ca_file` trusts a TLS hub from the leaf
remote; it must be an absolute path, or `~`-relative, because the broker
process resolves it rather than the daemon.

`leaf_class: leaf-director` marks the one cluster whose broker also carries the
director seat. On that cluster the seat user also gets the director's grants on
the hub: send to any cluster's supervisor inbox, read its own hub inbox, and
write director presence. These limits stop mistakes; they are not a hard
boundary between your own users on that broker. The link's credential on the hub
must also be of the `leaf-director` class. Leave the key out everywhere else.

The key needs both `seat` and `hub`. Any other value, or the key without them,
refuses the cluster's service list: the daemon starts, logs why, and attaches no
bus. After a reexec, a broker that was already running is left as it was, with
its old grants and nothing supervising it: connected seats keep working, new
seats get no bus, and the class line in `nats-server.conf` still shows the
earlier render. Fix the key and reexec again.

A change to `leaf_class` takes effect only after a daemon reexec. A cluster
with a `hub` says which class it renders in `nats-server.conf`, so check the line
before relying on it: `# leaf_class: leaf-director`, or `# leaf_class: none`.

### Switching a running broker to managed

If a broker is already running on the port you declare, and a service manager
supervises it (launchd, systemd), stopping the process is not enough: the
manager starts it again, or a `RunAtLoad` job brings it back at the next login,
and it holds the port that marvel needs. Marvel refuses to adopt a stranger on
its port, and that refusal is not a check you should rely on. In this order:

1. Check the new config on a copy, and leave the live file alone for now. A
   daemon that restarts with a managed entry while the old broker still holds the
   port does not start at all. Copy `~/.marvel/config.yaml` (or the one in your
   marvel home) into an empty scratch directory with a short path, keeping the
   name `config.yaml`; marvel refuses a home too long for its socket path. In the
   copy, write the
   `mode: managed` entry in place of any bus entry the cluster has; a second one
   under another name passes this check and then stops the daemon from starting,
   so look for one by eye. Run the new build by its path, with an absolute path for the directory:

   ```bash
   <new marvel> --marvel-home <scratch directory> config list
   ```

   It reads the copy, refuses a bad bus entry and prints why, without touching the
   daemon. The step passes only when it exits 0 and lists your own cluster's name:
   with no `config.yaml` there it lists a default cluster and exits 0. An older build ignores a key it does not know, so a check with one
   proves nothing about that key.
2. Move the old job's service file aside to a directory you keep, so a restart
   or login does not load it again and you can put it back.
3. Stop the job through the service manager (`launchctl bootout <domain>/<label>`,
   `systemctl stop <unit>`), not with `kill`. A killed job that is set to
   restart comes back.
4. Check the port is free (`lsof -nP -iTCP:<port> -sTCP:LISTEN` prints nothing).
   Do not start the managed broker while it is occupied.
5. Keep the old `config.yaml`, put the checked copy in its place, and restart
   the daemon, which reads its config only at start.
6. If the cluster leafs into a hub, push the leaf seed again
   (`marvel credential put bus/leaf --value-file <seed file>`); a stop and
   start of the daemon drops it.

To go back, reverse it: stop the managed broker, check the port free again,
restore the old config, and put the service file back before loading the job.

### What survives a restart

Passwords are recovered from the `authorization.conf` marvel rendered last
time, so a daemon restart or a `daemon reexec` leaves running sessions'
credentials valid. The daemon logs how many it recovered.

### Structural health

Readiness on a managed broker is structural, and it is read from the running
broker rather than inferred from the files marvel wrote:

- every declared service-scope object exists
- `/varz` reports `auth_required`
- `/varz` reports `tls_required`, which is recorded but does not yet join the
  ready predicate; until the client listener is rendered with TLS, false is
  the interim posture rather than a miss

It is structural only, by design. Consumer counts, undelivered durables and
stream age are vital signs and never enter this reading.

It is read at start, after a reload, and on the same thirty-second poll that
checks the leaf link.

### What a miss does, and what it does not

On a structural miss marvel re-provisions and holds new spawns. It does not
restart the broker. Specifically:

- the missing objects are re-provisioned
- an authorization miss gets one SIGHUP
- readiness drops while the problem stands, so new sessions are held rather
  than launched onto a broker that cannot carry them
- `bus.unprovisioned` is emitted once per change in the problem set, not once
  per tick

A held spawn carries the reason, so you read the problem from the hold rather
than from the event ring. It names the listener and then what is wrong: the
missing objects, or that authorization has not loaded and a reload is
outstanding, or that the broker is down and which restart is waiting on
backoff.

### How long mail is kept

`AGENT_INBOX` keeps a message for 7 days. It kept 24 hours until marvel#1146, so
a seat that sat idle for a day lost its mail unread. A broker that already holds
the stream with a shorter, finite age is raised to 7 days when the daemon next
starts, and the daemon logs `bus: stream AGENT_INBOX max_age raised from <old>
to <new>`. An age marvel finds longer is never lowered. `AGENT_AUDIT`, which
holds the records `marvel bus audit` reads, keeps 30 days.

### Choosing the nats-server binary

By default the daemon takes the first `nats-server` on its PATH when it starts.
Where PATH leads to a version manager's shim, the shim's answer depends on the
working directory, so the same daemon can run different broker versions. A
managed bus can name the file instead, with one key beside `listen` on the bus
entry:

```yaml
        binary: /opt/nats/2.2.2/bin/nats-server
```

The path must be absolute. A bare name, a relative path, a `~` path and any path
with a `shims` directory in it are refused when the config is read, and so is
the key on an adopted or external bus, because marvel runs no broker there. At
start the daemon checks that the file exists and is executable, and it refuses
to start the bus when it is not. It never falls back to PATH: that binary
receives the hub leaf seed in its environment, so a substitute you did not
choose is not a safe default. With the key unset nothing changes. A symlink is
followed by the operating system as usual; marvel checks the spelling of the
path you gave, not where a link leads. The daemon logs the version of the binary
it started, and `marvel bus status` shows it.

### Capping the stores, and the warning before one fills

A managed bus can cap the JetStream stores. Two optional keys sit beside
`listen` on the bus entry:

```yaml
        max_file_store: 10GiB
        max_memory_store: 512MiB
```

Each is a whole number of bytes or a count with a binary unit (`KiB`, `MiB`,
`GiB`, `TiB`). A decimal unit such as `GB` is refused as ambiguous, and so is a
cap on an adopted or external bus, because marvel renders no broker config for
those. Both errors are raised when the config is read. With neither key set the
rendered config is the same as before, and the broker keeps its own default.

On each structural check (the thirty-second poll above) the daemon reads the
broker's `/jsz` and the free space under the store directory, and records
`bus.store.low` at warning severity, once per change in the set of low stores.
A store is low at 80 percent of its cap, and the store's filesystem is low under
10 percent or under 1 GiB free. Read it with `marvel events --kind
bus.store.low`; the message names the low stores. It is a warning only: marvel
does not restart the broker and does not hold spawns. JetStream refuses writes
once a store is full, so free space or raise the cap. A read error leaves the
last reading in place, and the daemon logs when the warning clears.

### A reload the broker refuses

When marvel rewrites the broker's conf for a change a running broker can take on a reload (a team added, the leaf toggled), it sends the broker SIGHUP and then reads the broker's own answer from its log. The reload marvel asks for when it adopts a running broker after a reexec is read the same way. A broker that declines the whole reload, as nats-server does when a setting that cannot be reloaded changed, keeps its old configuration and applies none of the rest. marvel records `bus.reload-refused` at error severity with the broker's reason, and the render reports it as a `bus.rendered` warning that reads "bus config rendered, but the broker refused the reload". The leaf connect and disconnect toggle treats a refusal as a failure: it rolls the toggle back and does not persist the decision. The daemon-side path from the toggle to the event is not tested end to end. A reload the broker accepts records `bus.reloaded` as before. Read it with `marvel events --kind bus.reload-refused`. The files on disk are in force again after the broker restarts. If no answer is read within three seconds, or the log cannot be read, marvel records a `bus.reload-unanswered` warning in place of the broker supervisor's `bus.reloaded` and does not treat the reload as failed. A leaf connect or disconnect records the daemon's own `bus.reloaded` only when the broker's answer was read; without one the toggle still succeeds and is persisted.

### The write probe

Every structural check above only reads, so a store that refuses writes passes
all of them. On each check the daemon also writes and removes a canary in every
declared stream and in the state bucket: a put, get and delete on the bucket,
and a publish with ack to a subject inside each stream, followed by deleting
that one message. A refused or timed-out write is a failure.

A change in the failing set records `bus.store.write-failed` at error severity,
once per change; read it with `marvel events --kind bus.store.write-failed`.
Like the headroom warning it never restarts the broker and never holds spawns,
and the next check re-reads once the store is freed. An unreachable broker is no
reading, not a failure. An object that is absent is the structural check's miss
and is skipped. Where a cap would make the canary evict a real message or be
refused, the probe keeps one message of headroom below the cap and skips that
object, and the daemon logs the skip.

### Reading an audit record

A send that is refused or fails on a cluster's bus leaves a numbered record in
the broker's `AGENT_AUDIT` stream, and the sender is told the number. Read it
by number:

```sh
marvel bus audit 42
marvel bus audit 42 -o json
marvel --cluster <name> bus audit 42
```

It prints `seq`, `time`, `subject`, `outcome` (`sent` or `refused`) and, for a
refusal, `stage` and `refusal`, then `msg_id` and the `envelope`. `-o json`
prints the same fields as one JSON object. Exit 0 is a record; exit 1 is a
refusal or a number with no record. A daemon that cannot be reached or used
exits 5 to 9 instead, the codes listed in the cluster-set exit codes of the
[user guide](user-guide.md#reading-several-clusters). The number is a whole number of 1 or more.

It reads through marvel's own admin login to the broker, so it works only on a
cluster where marvel runs the broker, and `--cluster` reads another cluster's
record because the command runs on that cluster's daemon. A record holds the
full envelope of the send, text included, and any admin caller on that daemon
can read any record by number. Text from the record is escaped, never printed
raw: a character a terminal could act on prints as `\uXXXX`, or as a Go
escape such as `\x1b` in the plain output, in the `refusal`, `msg_id` and a
non-JSON envelope. Under `-o json` every field is JSON-escaped instead.

### Connecting to a shared hub

A leaf link attaches a managed local broker to a shared hub:

```sh
marvel bus status              # pid, listener, readiness, hub leaf link
marvel bus leaf connect        # attach without bouncing the broker
marvel bus leaf disconnect     # detach without bouncing the broker
```

Connect and disconnect are reload-only: marvel renders the leaf block and
reloads, so agents on the broker keep running.

The hub itself is declared on the cluster's bus entry, before the daemon
starts. In the Services spelling from "Declaring it", it goes inside the
entry, which sits under its cluster as above:

```yaml
services:
  - name: bus
    class: message-bus
    provider: nats-server
    mode: managed
    listen: 127.0.0.1:4222
    hub:
      url: nats-leaf://<hub-address>:7442
```

Prefer a hostname that every leaf can resolve through ordinary DNS from its own
network, not a `.local` (mDNS) name, which does not resolve across subnets
(marvel#575). A literal IP breaks when the hub host changes subnet: the leaf
keeps dialing the old address. Whether a leaf then follows the hub with no
restart is not settled: the record is mixed. On 2026-10-04 one leaf followed.
On 2026-10-05 a third cluster, whose hub was named by a `.local` name, did not:
after the hub host moved, the broker kept dialing the old addresses while the
host's resolver already returned the new ones. The cause is not established.
`url` takes one address. A hub reachable at more than one address (two names,
or a name and a fallback address) takes `urls` instead, and the leaf remote
lists every entry so NATS rotates between them:

```yaml
    hub:
      urls:
        - nats-leaf://<hub-name-a>:7442
        - nats-leaf://<hub-name-b>:7442
```

Set one of `url` or `urls`, not both; every entry gets the same scheme check.
A list does not make the leaf re-resolve a name when a dial fails: the record
above (marvel#575) shows a restart can still dial stale addresses.

A cluster written in the older `bus:` block spelling puts the same `hub:` key
under its `bus:` block instead; the third cluster's bring-up
used that spelling. Use one spelling per cluster, never both: a cluster that
declares a `bus:` block and a message-bus Services entry is refused at load
("keep one spelling"), and a `hub:` key at the top of the file is ignored.

The daemon reads its client config once, at start, and there is no reload
verb (marvel#514). A hub block added to a running daemon's config is not
seen: `marvel bus leaf connect` answers that the daemon's start-time config
declares no hub, and names the fix. If that happens, `marvel daemon reexec`
re-reads the config. A reexec carries the leaf seed across in memory when the
new binary can read the handoff (see "Under mise: reexec from the new binary");
check the result with `marvel bus status --require-leaf`, and push the seed
again only if it says the leaf is not up.

The seed does not have to live on the cluster. The hub operator can push it
from the hub's host, over the cluster's `mrvl://` listener, once that host is
enrolled (see SSH key management):

```sh
marvel --cluster <name> credential put bus/leaf --value-file <seed-file>
```

So the cluster holds no copy, and after every daemon stop or start, and after
a reexec whose target could not carry it, the push comes from the hub's side.

`credential put` prints how many bytes it sent, for either kind. For a bus seed,
`credential list` also shows how many bytes the daemon holds. Compare them with
the length you expect: a cut value is shorter. A wrong value of the right length
does not show. Surrounding whitespace, such as a trailing newline, is trimmed
and not counted. The table shows `-` for a seat secret, whose length the daemon
does not give out, and for a daemon from before the count.

Check the cluster name before you push. While marvel#502 is open, an unknown
`--cluster` name only warns and then acts on the local daemon, so a typo
stores the seed in the hub host's own daemon rather than the cluster's.

The exception is the leaf seed, which rides in the broker's environment and is
read once at start. A broker already running with the seed takes a connect on
a reload. A broker that booted without one, or one whose stored seed has since
rotated, needs a fresh process, so marvel restarts it; clients reconnect, and
that restart is counted separately from a crash and is not subject to backoff.
Storing the same seed again is not a rotation and restarts nothing.

A leaf link that goes down is reported and nothing is restarted: the local
broker keeps serving its own sessions.

A leaf that stays down is reported again. The event (`bus.leaf.down`) fires when
the link drops (once, including for a leaf you disconnected); when a leaf that
is enrolled and connected is found already down at the first poll after a start
or reexec; when a down leaf becomes enrolled (its seed is stored) or connected
and has not been reported yet; and every 30 minutes after that while it stays
down, each repeat naming how long. A hub with no seed is never reported as
down, and a leaf you disconnected is not repeated while it stays
disconnected: neither promised a link. `marvel bus status` shows how long the
current state has lasted (`leaf: down for 2h9m`; `leaf_since` in the JSON). The
duration is kept in the daemon's memory, so a restart or reexec starts it over;
it is not stored with the record. The 30 minutes is one fleet value, set by the
operator's ruling of 2026-10-06 on the repeat bound (design/wake-service.md
Q1), and changes as one constant.

Leaf events carry `since`, the time the current state was entered: a repeat of
`bus.leaf.down` names the original drop, and `bus.leaf.up` carries the recovery
time, which pairs with the down's `since` to give the outage length.
`bus.leaf.up` is a warning when the down it ends was reported, so it shows at
warning level; an up at the first poll, or after a down that was never reported,
stays info.

### Publishing to peer supervisors on one cluster

A role a team declares global has its own broker user (the per-role user). Since
marvel#1133 that user may also publish to the role inbox of every global role of
the other applied teams on the same cluster, whatever workspace they are in, at
`agent.<workspace>.<team>.role.<role>.inbox`. Before it, a supervisor reached a
peer on its cluster only through the cluster fan-out, which every supervisor
receives.

The grant is narrow on purpose:

- publish only; nothing is added to any subscribe list;
- on the per-role user, never the team user;
- exact subjects, one per global role, so a team applied later, or a role the
  cluster does not admit, is not reachable until it is rendered into the
  declared global roles;
- not a seat's own inbox, which would take a wildcard over every seat in the team;
- not another cluster: a local `agent.` publish does not cross the hub, so the
  reach ends at the cluster.

It renders only on a cluster that has a hub, because with no hub no per-role
user renders. A host picks it up on a daemon build that has it, at the next
render, and the broker reloads on SIGHUP.

### Letting a supervisor publish to the teams it supervises

A role declares the teams it supervises with `supervises` in its manifest
(`examples/supervises.toml`):

```toml
[[team.role]]
name = "supervisor"
supervises = ["alpha", "beta"]
```

On the cluster's own bus the role may then publish to the role inbox of every
role of each named team, at `agent.<workspace>.<team>.role.<role>.inbox`, and
every role of a named team may publish to the supervisor role's inbox. A
cross-team sender addresses the role, not a seat: a seat's agent id changes at
every shift, so no grant names one.

The grant is narrow on purpose:

- publish only; nothing is added to any subscribe list;
- on a per-role user minted for exactly the roles in the relation (the
  supervisor, and each role of a named team), never the team user;
- exact role-inbox subjects: no agent-id subject and no wildcard;
- only the named teams, in the supervisor's own workspace. An unnamed team, a
  sibling supervised team and a team of another workspace get nothing from it;
- no hub required, unlike the peer grant above. With a hub, a supervisor that
  also holds the global tier keeps its global grants and gains these.

A name is checked when the manifest is parsed (one address token, not the
role's own team, no repeats). Whether the named team exists is resolved at
every render of the broker's files, not at apply, so the teams of one
relation can be applied in any order. A name that matches no applied team in
the supervisor's workspace grants nothing and is reported once as
`bus.supervises-unresolved`; the render after its team is applied picks it
up. Removing `supervises`, or the supervisor's team, removes the users and the
grants in the same render. A host picks the change up at the next render, and
the broker reloads on SIGHUP.

### Moving a cluster to another network

If a cluster's hub URL has to change (the hub host moved subnets and the URL
is a literal IP), the sequence two clusters ran on 2026-10-04 is:

1. Change the hub URL in the client config.
2. Restart the daemon so it re-reads the config, which it reads once, at start.
   `marvel daemon reexec` does this and keeps the agents running.
3. Run `marvel bus status --require-leaf`. If it exits nonzero, push `bus/leaf`
   again from the hub's side and run it once more.

Step 3 is a check first because a reexec now carries the leaf seed (marvel#339),
while a stop and start does not: until the seed is pushed again after a plain
restart, the cluster runs local-only. A hostname that still
resolves may make these steps unnecessary, but the record is mixed (one leaf
followed, one kept a stale lookup and did not; see marvel#575), so do not
count on it.

### Ports

A managed broker's monitoring endpoint is on loopback at the listen port plus
4000, or 4000 below the listen port when plus would exceed 65535. So a broker
listening on 4222 monitors on 8222, and one on a high port relocates downward
rather than failing to start. The relocated port is always valid and always
distinct from the listen port.

### Stopping the daemon without stopping the bus

```sh
marvel stop --keep-bus   # detach, leave a managed broker up for the next daemon
```


## Choosing the provider for an opencode seat

An opencode seat sends its prompts to whichever provider and model opencode
resolves, and marvel does not choose one. The bus message text a seat is
sent is part of the prompt, so it goes to that provider too. The choice is
the operator's, and it is worth making on purpose, because a seat with no
`-m` argument and no `model` setting does not get a fixed default. As read
from opencode 1.18.15's source, opencode resolves the model in this order:
the `model` in its configuration, then the most recent model recorded in its
state directory (`model.json`, under the `state` path that
`opencode debug paths` prints), then the first provider it can load. Seats
on one host that run as the same user share that state directory, so a seat
can inherit whatever model the operator or another seat last picked.

Marvel reads and writes none of opencode's configuration. It launches
`opencode` with the role's `runtime.args` as given (headless seats run
`opencode run --format json <args> <prompt>`), so there are two places to set
the choice.

**Per role, in the manifest.** `-m` takes `provider/model`:

```toml
    [team.role.runtime]
    image = "opencode"
    command = "opencode"
    args = ["-m", "<provider>/<model>"]
```

The placeholders show the form only. Pick the provider and model yourself;
`opencode models [provider]` lists what the host can reach, and
`opencode providers` manages the credentials.

**Per host, in opencode's configuration.** opencode reads a global
`opencode.json` (or `opencode.jsonc`) from its config directory;
`opencode debug paths` prints it (typically `~/.config/opencode`). The keys
that decide where a seat's prompts go, from opencode's published schema
(`https://opencode.ai/config.json`):

| Key | Meaning |
|---|---|
| `model` | The model to use, as `provider/model`. |
| `small_model` | A smaller model for tasks such as title generation, as `provider/model`. Set it as well when the egress choice matters, because it is a second model. |
| `agent.<name>.model` | A model for one agent, as `provider/model`. It overrides the top-level `model` for that agent. |
| `provider` | Custom provider configurations and model overrides. |
| `enabled_providers` | When set, only these providers are enabled; all others are ignored. |
| `disabled_providers` | Providers that are loaded automatically but should not be. |
| `share` | Session sharing: `manual`, `auto` or `disabled`. |

A `-m` on the role's `args` sets the model for that role's seat from the
manifest. For a headless seat given a plain prompt, `-m` wins over the `model`
of the agent that answers it: as read from opencode 1.18.15's source,
`opencode run` sends the model on the prompt as `input.model`, which comes
before the agent's. It does not cover a `--command` in `args`, where the
command's own `model` or its agent's comes first, or title generation, where
`agent.title.model` comes first. Which one wins in the interactive TUI is not
checked here. `opencode debug config` and `opencode debug agent <name>` show
what a host resolves.

## Freehand seats

freehand has no permission mode and no sandbox of its own, so marvel starts it only for a role that does not rely on either. A guard that reads shell commands is required:

```toml
[team.role.runtime]
image = "freehand"
command = "freehand"
mode = "headless"
prompt = "..."

  [team.role.runtime.freehand]
  guard = "/absolute/path/to/guard"
```

`image = "freehand"` picks the adapter. Set it when `command` is a path: a role that names freehand and resolves to another adapter is refused with `no-adapter`, and a `runtime.freehand` table on such a role is refused at apply. That refusal goes by the command's name, so a link or a wrapper under another name is not caught.

The guard is an executable that gets a shell command as JSON on stdin; a non-zero exit blocks the command. It reads the command text only. The guard is a check, not containment: a command it lets through can change freehand's settings for the rest of the run, so a guard should allow a short list. It does not see MCP tool calls.

The role declares the Bedrock key by name (`seat_secrets = ["bedrock"]`), and the cluster's `seat_env.secrets` maps that name to `AWS_BEARER_TOKEN_BEDROCK`. Naming `seat_env.secrets` replaces marvel's default mapping, so keep the `bd` entry beside it if seats use bd.

A role whose command reads its own key, from an operator's keychain for example, sets `key_source = "command"` in `[team.role.runtime.freehand]`. marvel then never holds the key, and `command` must name something other than `freehand`.

The key is left out of the environment of freehand's commands; that is not a security boundary.

A role may pass `--model` and `--effort` in `args`; everything else is refused. The task goes last, as `--print=<prompt>`.

A refused launch exits 78 and prints `marvel: freehand launch refused: <reason>`:

| Reason | What to change |
|---|---|
| `no-prompt` | give the headless role a prompt |
| `relative-root` | the seat's private home could not be made |
| `permission-mode` | drop `permissions` (or set `bypassPermissions`) and any `policy` |
| `no-guard` | set `guard` to an absolute, executable file |
| `tcc-deny-off` | remove `tcc_deny = false` |
| `role-env-conflict` | remove `FREEHAND_HOME` from the env of the role and of any account it fails over to |
| `command` | make `runtime.command` one plain path or name and put the words after it in `runtime.args` |
| `no-role` | start freehand from a team role, not as an ad hoc session |
| `no-adapter` | set `image = "freehand"` |
| `model-route` | name `openai.gpt-oss-*` or GPT 5.4 or later, pass no `--provider`, `--api-base` or `--api-key-env`, and use a region of the commercial or government partitions. The check reads only the shape of the name, so a name that is no real region, such as `us-north-1`, passes and the seat fails after it starts |
| `role-args` | pass only `--model` and `--effort`, one value each |
| `key-source` | with `key_source = "command"`, set a `command` not named `freehand` and leave the key out of `seat_secrets` |
| `no-credential` | supply the key and its mapping |

The routes were measured in `us-east-1` only. Each launch starts in a new home. The home and its transcript stay after the run, and the home sweep lists a used one as `kept-history`. The seat's work folder stays untrusted, so its `AGENTS.md` and project skills are not loaded.

## The cp policy

`marvel cp` is off until the host's owner installs a policy file.

**Any seat on the host can read what lands.** Every seat runs as the daemon's
user and marvel cannot tell one from another, so a jail is not private: put
nothing private or secret in it. Treat a landed file as untrusted input. A
policy that lets `local` put also lets any seat leave a file for every other.
Jail files are writable by any process running as the daemon's user, so
leaving out `local` does not keep files out.

The daemon
looks for one file per host, and no flag or variable moves it:

| Host | Path |
|---|---|
| Linux | `/etc/marvel/cp.toml` |
| macOS | `/private/etc/marvel/cp.toml` (`/etc` is a link there) |

The file and every directory above it must belong to a user other than the
daemon's and must not be writable by the daemon's user, so create it with
administrator rights. It is read on every call: removing it, or setting
`enabled = false`, takes effect on the next one.

Before this version every cp call was refused, even with a valid policy. If
this host already has a policy with `enabled = true`, it takes effect when the
daemon is upgraded. To keep cp off, set `enabled = false` or remove the file
first.

A policy with `enabled = true` takes effect on the next call. Make the jail
directory first: cp does not create it, the daemon's user must be able to
write it, and it must sit outside marvel's home and every seat's working
directory.

```bash
sudo install -d -m 0755 -o root /etc/marvel
sudo install -m 0644 -o root cp.toml /etc/marvel/cp.toml
```

```toml
enabled = true

[workspaces.build]
jail = "/srv/marvel-cp/build"
directions = ["put", "get"]

[[workspaces.build.callers]]
id = "SHA256:..."   # a key fingerprint; read the warning on "local" below
directions = ["put", "get"]
```

A caller row with `id = "local"` names the daemon's own socket, which every
seat on the host holds: it allows any of them, and marvel cannot yet tell one
from another (A5). Name `local` for nothing unless that is what you mean.

The schema and each refusal are in [`design/marvel-cp.md`](design/marvel-cp.md)
(A1 to A8). Daemons on one host share the file, and it names workspaces, so two
daemons with a workspace of the same name get the same rule. A daemon protects
its own home only, so list a second daemon's home in `refuse_roots`. It also
does not yet know where libraries are installed, so list each installed library
folder there, including sideshow's store (`~/.local/share/sideshow`, written
as an absolute path). List only folders that exist: a listed folder
that is missing refuses every call for that workspace.

A call with no policy is refused as A2. A served call writes its audit lines,
and each refusal writes one line to
`~/.marvel/log/cp-audit.jsonl`, including a key whose scope does not allow the
method and a request whose parameters do not parse. A line that cannot be
written is the exception. A put whose intent line cannot be written places no
file at its target. A get whose line cannot be written sends no bytes. A put
whose folder cannot be synced after the file is placed has only its first line.
Three kinds write none,
because the daemon is not serving the call: one made while it is adopting at
start or held by a suspend, and a request too large to be read. If the daemon
cannot open the audit file it says so in its log and refuses every call, also
without a line.

## Data directory

All marvel daemon and client state lives in `~/.marvel/`:

```
~/.marvel/
  config.yaml                 Client cluster configuration
  ssh_host_ed25519_key        Daemon SSH host key (auto-generated)
  ssh_host_ed25519_key.pub    Host key public part (shareable)
  authorized_keys             Authorized client SSH public keys
```

Permissions: the directory is created with `0700`, key files with `0600`.

## Typical deployment scenarios

### Personal development machine

One machine, one user, local access only.

```bash
marvel daemon &
marvel work manifests/my-team.yaml
marvel get sessions
```

No SSH, no keys, no config file needed. The Unix socket handles everything.

### Two machines (laptop + workstation)

You develop on a laptop but run agents on a workstation with more resources.

**On the workstation:**
```bash
marvel daemon --mrvl
# authorize yourself: copy laptop's ~/.marvel/keys/client_ed25519.pub here
marvel keys authorize /tmp/laptop.pub
```

**On the laptop:**
```bash
marvel keys generate                                  # once
marvel keys show | ssh workstation 'cat > /tmp/laptop.pub'
marvel config add-cluster workstation mrvl://workstation.local
marvel config use-cluster workstation
marvel work manifests/big-team.yaml
marvel get sessions -w
```

**Why:** The workstation has more CPU/RAM for running multiple Claude
instances. You manage everything from your laptop.

### Team shared daemon

Multiple people connect to a shared daemon on a team server.

**On the server:**
```bash
marvel daemon --mrvl
# Authorize each team member
marvel keys authorize alice.pub
marvel keys authorize bob.pub
marvel keys authorize carol.pub
```

**Each team member:**
```bash
marvel config add-cluster team mrvl://team-server.internal
marvel config use-cluster team
marvel get sessions
```

**Why:** Shared visibility into agent fleet state. Anyone on the team
can check session health, capture output, or trigger shifts. The daemon
runs on infrastructure with stable uptime.

### CI/CD pipeline

A CI job runs agents for automated code review or testing.

```yaml
# .github/workflows/review.yml
- name: Start marvel
  run: |
    marvel daemon --mrvl &
    echo "${{ secrets.CI_SSH_PUBKEY }}" | marvel keys authorize /dev/stdin
    marvel work manifests/review-team.yaml
    sleep 300  # let agents work
    marvel stop --teardown
```

**Why:** Ephemeral agent fleets for automated tasks. The daemon starts,
runs the team, and stops. No persistent state needed.

## Upgrading

A private harness home is now refused when another account could change the path
to it, at a seat's next launch. See
[The path to a private harness home](#the-path-to-a-private-harness-home).

If this host has a cp policy with `enabled = true`, cp calls start being served
when the daemon is upgraded to a version with no reader check. See
[The cp policy](#the-cp-policy) first.

Before you install a version that has the home path check, run this as the
daemon's user, with `MARVEL_HOME` set as the daemon has it. It reads names,
owners and modes, changes nothing and does not stop the install. If you use
`MARVEL_HOME`, it must be exported.

```bash
/bin/sh <<'EOF'
me=$(id -u)
nl='
'
if [ -z "${MARVEL_HOME:-}${HOME:-}" ]; then
  echo "not checked: HOME and MARVEL_HOME are both empty"; exit
fi
home="${MARVEL_HOME:-$HOME/.marvel}"
case $home in
  *"$nl"*) echo "not checked: the path has a newline in it"; exit ;;
  */..|*/../*) echo "not checked: the path has .. in it"; exit ;;
  /*) ;;
  *) echo "not checked: MARVEL_HOME is not an absolute path"; exit ;;
esac
home="$home/h"
real="$home"
while [ ! -e "$real" ] && [ ! -L "$real" ] && [ "$real" != / ] && [ "$real" != . ]; do
  real=$(dirname "$real") && [ -n "$real" ] || { echo "not checked: dirname failed"; exit; }
done
failed=0
if to=$(cd -P "$real" && pwd -P && echo x); then
  to=${to%x}
  real=${to%"$nl"}
else
  why="not a folder you can enter"
  [ -e "$real" ] || why="a link to nothing"
  printf 'could not read: %s (%s)\n' "$real" "$why"
  failed=1
  real="$home"
fi
case $real in
  *"$nl"*) echo "not checked: the path has a newline in it"; exit ;;
esac
{ for d in "$home" "$real"; do
  while :; do
    printf '%s\n' "$d"
    case $d in /|.) break ;; esac
    d=$(dirname "$d") && [ -n "$d" ] || { echo failed; break; }
  done
done | sort -u && echo end; } | {
  found=$failed
  count=0
  complete=0
  while IFS= read -r d; do
    case $d in
      end) complete=1; continue ;;
      failed) found=1; continue ;;
    esac
    [ -e "$d" ] || [ -L "$d" ] || continue
    count=$((count + 1))
    if ! owner=$(find "$d" -prune ! -user "$me" ! -user root) ||
      ! mode=$(find -H "$d" -prune \( -perm -020 -o -perm -002 \) ! -perm -1000) ||
      { [ -d "$d" ] && [ ! -x "$d" ]; }; then
      printf 'could not read: %s\n' "$d"; found=1
    elif [ -n "$owner$mode" ]; then
      printf 'marvel would refuse: %s\n' "$d"; found=1
    fi
  done
  if [ "$count" = 0 ] || [ "$complete" = 0 ]; then
    printf 'not checked: the folders of %s were not all read\n' "$home"
  elif [ "$found" = 0 ]; then
    printf 'checked %s: no folder on its path would be refused\n' "$home"
  else
    printf 'checked %s: see the lines above\n' "$home"
  fi
}
EOF
```

For each folder it names, correct the owner or mode, or move marvel's home, as
[The path to a private harness home](#the-path-to-a-private-harness-home) says.
The command has two limits: it does not follow a chain of links hop by hop,
and it does not read access control lists.
It checks marvel's home plus `/h` and the folders above it only. It does not list
each seat's own folder, a home a seat has recorded, or another base marvel falls
back to.

Then upgrade:

```bash
marvel upgrade
```

If installed via Homebrew:
```
Installed via Homebrew. Running: brew upgrade arcavenae/tap/marvel
```

If installed as a direct binary:
```
Checking for updates...
Downloading marvel-darwin-arm64 (alpha-20260413-054538-659ceb1)...
Upgraded to alpha-20260413-054538-659ceb1
```

Pin to a specific version:
```bash
marvel upgrade --version v0.2.0
```

On a Homebrew install, `marvel upgrade` delegates to `brew upgrade`, and a tap
offers only its latest formula, so an exact pin cannot be held there once a
newer alpha ships (marvel#485). For an exact version, install with mise (see
the README). If a host ends up with both, the first `marvel` on `PATH` is the
one that runs, which may be the stale one; check it with `command -v marvel`
and `marvel version`, or call the pinned binary by its full path.

### The version store

A direct-binary upgrade keeps the build it replaced under the marvel home, at
`versions/<version>/marvel`, and drops the one before that, so one prior build
is kept. When the release publishes `checksums.txt`, the download is checked
against it before anything is installed, and a mismatch is refused. A release
that publishes none (every release before aae-orc-r770g) installs as before,
with a note, and the build is recorded unverified.

`versions/record.json` names the active build and the prior one: version,
install channel, path, sha256, and whether the sum was verified. A Homebrew
keg and a mise install are recorded where they are and never moved; a mise
install is replaced in place as before, so no prior is recorded for it.
Nothing reads the record yet. `upgrade --check` and the fallback to the prior
binary will (docs/design/zero-downtime-upgrade.md section 5).

### Under mise: reexec from the new binary

`marvel daemon reexec` run on the daemon's host names the binary it runs from,
and the daemon execs that file. After `mise use`, run the new marvel's
`daemon reexec` and the daemon adopts the new build, with its sessions and
broker kept (marvel#523, marvel#592). The daemon first checks the target: a
regular executable file owned by its own user, not writable by group or
others, in a directory chain where every directory up to `/` is owned by root or
that user and is not group- or world-writable unless sticky (a group-writable
install directory is refused on purpose, since whoever can write it could swap
the file before the exec), that records marvel's main module and a stamped version in its build
information (read from the file, never run), and is not older than the running
daemon. A build that cannot be proven this way is refused with the stop and
start path below. Any failed check is refused with the reason, and the daemon keeps
serving. Each accepted reexec logs and emits one `daemon.reexec` event naming
the old and new path and version.

The client also checks the daemon before it sends anything. A reexec runs the
new binary with the old daemon's argument list, so a daemon that was started
with a word the new `marvel daemon` rejects (a mistyped subcommand before
marvel#606 was ignored and started a daemon anyway) would die in the exec while
the command reported success. `daemon reexec` and `upgrade --daemon` read the
daemon's pid from `marvel version`, read its exact arguments from the kernel
(`/proc/<pid>/cmdline` on Linux, the `kern.procargs2` sysctl on macOS, since `ps`
flattens an empty argument away), and run them through the real `marvel daemon`
flag parse and argument check. A daemon this
build would reject, or one whose pid or arguments cannot be read, is refused
with the stop and start path above, and the daemon keeps serving. A remote
daemon is not checked, because its pid is on another host; the client says so
before it sends, and the arguments of that daemon are worth checking by hand.

#### The hub leaf across a reexec

The daemon holds credentials such as the hub leaf seed in memory only, and a
reexec replaces the process image. So before the exec the daemon asks its target
binary whether it can read a credential handoff (`marvel version --capabilities
--json`, which answers locally and never dials a daemon). If it can, the daemon
writes the credentials to a pipe, passes the pipe's descriptor number in
`MARVEL_REEXEC_HANDOFF_FD` and nothing else, and the new daemon reads and closes
it before it opens anything else. The seed is never written to disk, to an
environment value, to a log or to an event. If the target cannot read the
handoff, or the payload is over 12 KiB, or the pipe fails, nothing is carried;
the daemon logs `dropped N` with the reason, and the reexec goes ahead.

The broker's identity file records a fingerprint of the leaf seed the broker was
started with, never the seed. A new daemon that adopts a broker holding a leaf
seed its own store does not hold raises `bus.leaf.dropped` at error severity,
naming the cause it can see (`handoff unread`, `seed differs from the broker's`,
or `unknown`) and the command that fixes it. `marvel bus status` shows
`leaf-src: dropped-on-adopt` for that case, and a warning row with
`leaf-src: unknown` for a broker whose identity file predates the record.

After the exec, `daemon reexec` and `upgrade --daemon` read the leaf for up to
90 seconds and print what they measured. A cluster with no hub, or with no bus
at all, passes and says so. A cluster with a hub whose leaf is not up on a current reading exits
nonzero, prints how long it waited, the cause, the line `not carried: ...` when
the old daemon declined or could not hand the credentials over, and the one
command that puts the seed back. For a script:

```sh
marvel --cluster <name> bus status --require-leaf   # exit 0 only when a hub is configured, the leaf is attached and up
```

It exits nonzero with one of: `no hub`, `detached by operator`, `dropped on
adopt`, `not enrolled`, `down` or `unknown` (a reading older than two polls).
A cluster with no bus at all reads `no hub` too; plain `bus status` there still
prints the daemon's sentence about adding a bus section.

A downgrade across this change needs the bus stopped first. The broker's
identity file is now schema 2, and a binary older than this change reads only
schema 1: it treats the file as stale, removes the pidfile and the file, finds
the broker still answering on its port, and refuses to start with "port held,
child unproven". The broker keeps running with no pidfile, and neither that
binary nor a later upgrade can adopt it. So before a downgrade, by `daemon
reexec` or by `upgrade --daemon`, stop the daemon and the broker together:

```sh
marvel --cluster <name> stop      # no --keep-bus: the broker stops with the daemon
```

If a broker was stranded anyway, stop that one process by its pid and nothing
else. Find the pid from the port the cluster's `bus.listen` names, read its
command line to confirm it is the broker, then signal that pid:

```sh
pid="$(lsof -nP -iTCP:<port> -sTCP:LISTEN -t)"
ps -p "$pid" -o command=          # expect nats-server with the cluster's own conf path
kill -TERM "$pid"                 # only when the line above is that broker
```

Then start the daemon; it renders a fresh broker. Do not use `pkill` or any
match on the name: other clusters on the host run the same binary.

Two cases still re-execute the daemon's own path, the way reexec always has: a
remote daemon (`--cluster` over `mrvl://`, where a path on your host means
nothing), and a daemon older than this change, which ignores the path and says
so. For those, detach the old daemon and start the new one from its mise path:

```sh
mise use -g github:ArcavenAE/marvel@<tag>
marvel --cluster <name> stop --keep-bus     # agents keep running; the broker stays up
"$(mise where github:ArcavenAE/marvel@<tag>)/marvel" daemon --mrvl
```

The new daemon adopts the running sessions and the broker. On the third
cluster's bring-up that path took one second between the stop
and the start, adopted all four sessions and the running broker, and the
daemon then reported the new version. Start it from the same working
directory and with the same flags as before. A stop and start does not carry
credentials, and `stop --keep-bus` says so before it detaches. Then put the leaf
seed back and check it, in the form a script runs (name the seed source, never
print it; see "Connecting to a shared hub"):

```sh
marvel --cluster <name> credential put bus/leaf --value-file <seed-file>
marvel --cluster <name> bus status --require-leaf
```

### Version skew

A fleet is rarely on one build at once. These are the rules for a mixed one
(`docs/design/zero-downtime-upgrade.md` section 6). A row marked planned
describes behavior that has not shipped; do not rely on it yet.

| Pair | Rule |
|---|---|
| CLI against daemon | Either may be newer. The daemon keeps each RPC method and field for at least one release after its replacement ships. `marvel version` shows both builds. Every command that reaches the selected daemon prints one `warning: the running daemon is a different build ...` line on stderr when the daemon's version or channel differs from the client's, or when the version is the same and the commit differs. It prints once per command, however many calls the command makes. The multi-cluster read of `get sessions --cluster a,b` and `--all-clusters`, and `marvel keys trust`, do not print it, because each dials its daemon directly. The line ends by saying that `marvel daemon reexec`, run on the daemon's host, adopts the binary it is run from. A daemon that predates the build stamp prints nothing. A difference marvel cannot rule out, such as a dirty build or a dev build with no commit, is a note that only `marvel version` prints. |
| A verb the daemon does not support | Planned, item 10: the CLI refuses and names the missing capability. Today there is no daemon-side capability answer, and `marvel version --capabilities` is local: it dials no daemon and reports only this binary's reexec handoff format. A verb the daemon lacks fails with whatever the daemon returns. |
| Daemon downgrade | Not by reexec: reexec refuses a target older than the running daemon. A downgrade is a stop and a fresh start of the older binary, and is safe only where that binary reads every record the newer one wrote: the store schema (a binary refuses a store whose schema is newer than its own) and the broker identity record, which carries its own schema version. |
| Daemon and the director shim | Out of marvel's scope. The shim has its own contract (`docs/design/shim-heartbeat-feed.md`). |
| Daemon and nats-server | The broker version is pinned in `mise.toml`, and the daemon logs the version it started. The broker's own activation is in `docs/design/bus-as-service.md` section 5. |

Across clusters, activate one cluster at a time and read each cluster's
result before the next. A person says go; nothing proceeds on a timer, so a
quiet cluster is not a pass. The pre-flight `marvel upgrade --check` and the
wider post-reexec health check are planned (items 4 and 6), so today the
reading is by hand. The order is open decision Z2 in the design. Its
recommendation is the cluster with the fewest live seats first, and the cluster
that hosts director last.

## Monitoring

### Watch mode

```bash
marvel get sessions -w
```

Live dashboard showing all sessions, their state, health, context
percentage, and generation. Updates every second.

### Daemon logs

The daemon logs to stderr. In production, redirect to a file or
journal:

```bash
marvel daemon --mrvl 2>&1 | tee /var/log/marvel.log
```

Key log messages:
```
session dev/squad-worker-g1-0 using forestage adapter    # adapter selection
session dev/squad-worker-g1-0 running in pane %5         # session created
health: session ... failed (restart_policy=always)       # health failure
shift: initiated for dev/squad gen 1→2                   # shift started
ssh: client connected: <user>@10.0.0.42 (SHA256:abc...)  # remote connection
inject: dev/squad-worker-g1-0 <- 42 bytes                # executive injection
```

### Host vitals

`marvel get vitals` reads the daemon's latest host sample. It is off until the
cluster entry in `~/.marvel/config.yaml` sets `host_vitals: true`. It shows swap
used in GiB (with swap-ins between samples where the host keeps a counter), the
summed RSS of the seats against physical memory, the free space of the volumes
under marvel's home and the teams' work directories, the top processes by RSS
with the seat each belongs to, and the orphans with their memory, start time and
parent chain. Nothing gates or acts on these figures.

The daemon names the computer it runs on: the short host name, read on each
reply. `get vitals` puts it in its heading, the `get sessions` header has a
`host` line, and `describe daemon` and `get vitals -o json` have a `hostname`
key. When no name arrives, as from an older daemon, the text says
`not reported` and the key is left out. Two computers can share a short name.

In `get sessions`, the `hostname` column shows the same name on each row, and
`-` when none arrived. The `cluster` column names the cluster on a read of one
cluster too. It shows `-` by design where the address is no cluster's own:
through `--socket` or `MARVEL_SOCKET`, when no cluster is named and
`current_cluster` is unset, and for a named cluster with no socket or server in
the client config, which is read on the default socket. The `-` there does not
mean the read failed. Both columns are opt-in: name them in `--columns` or
`display.session_columns`.

`get vitals` across clusters groups the ones whose daemons run on one computer,
told by a hash of the boot id that is never printed. It prints the computer's
figures once, from the newest sample, keeps process rows, top processes and
orphans per cluster, and adds up seat memory. The sum reads `at least` when a
cluster sent no figure, or its sample is more than 3 minutes behind the newest on
that computer (its rows then say how old it is), and `unknown` when two entries
may be one daemon or no current figure is left. A cluster whose daemon sends no
boot id is not grouped, so its computer may be listed twice.

A process of the user's own that started under a seat and lost its parent shows
up as an orphan, since marvel cannot tell a wanted app from a leftover. To keep
such a process out of the list, name its bundle or executable path in the cluster
entry:

```yaml
clusters:
  - name: local
    host_vitals: true
    host_vitals_orphan_exclude:
      - /path/to/Some.app
      - /path/to/bin/model-server
```

A process is excluded when the path it runs from equals an entry or sits under
it, matched on whole path elements (`/path/to/Some.app` does not match
`/path/to/Some.app2`). The list is empty by default, and marvel carries no app
names of its own.

## Troubleshooting

### "connect to daemon: no such file or directory"

The daemon isn't running or the socket path is wrong.

```bash
# Check if daemon is running
ps aux | grep 'marvel daemon'

# Start it
marvel daemon &
```

### "daemon disconnected" in watch mode

The daemon was stopped or crashed. Watch mode shows the last known state
and reconnects automatically when the daemon restarts.

### "unknown key for user"

Your SSH public key isn't authorized on the daemon. Ask the admin to run:

```bash
marvel keys authorize your.pub
```

### "no SSH auth available"

No marvel client key, no ssh-agent, no usable `~/.ssh/` key.

```bash
marvel keys generate                 # create a marvel client key
# or
eval $(ssh-agent) && ssh-add ~/.ssh/id_ed25519
```

### "permissions ... are too open"

A private key is group- or world-readable. Fix with:

```bash
marvel keys doctor --fix
```

### Sessions keep restarting

Check the restart policy and health check configuration. A session that
can't send heartbeats will be marked unhealthy and restarted:

```bash
marvel describe session dev/squad-worker-g1-0
```

Lower the `failure_threshold` or increase the `timeout` if agents need
more time to initialize.

### A spawn was refused

Two different conditions hold a role back, and they look alike from the
outside. Tell them apart first:

```bash
marvel get budgets                                  # where each ceiling stands
marvel events --kind admission.refused              # a budget refused it
marvel events --kind health.crashloop-backoff       # a crash loop is cooling
marvel describe team fanout/crew                    # the declared budget
```

A budget refusal names its arithmetic, so the fix is usually visible in the
message. `marvel get budgets` gives the standing picture:

```
WORKSPACE  TEAM  DIMENSION     LIMIT    OBSERVED  HEADROOM  STATE       WINDOW  NOTE
fanout     crew  max_sessions  6        6         0         at-ceiling  -       -
fanout     crew  max_tokens    2000000  412118    1587882   ok          14m3s   partial: some sessions unobserved or behind, so this is a floor
```

Read the STATE column carefully, because two of its values look alike and
mean different things:

| STATE | Meaning |
|---|---|
| `ok` | Headroom left. |
| `at-ceiling` | No headroom for growth, and nothing is being refused. This is the resting state of a healthy team, since declared replicas are allowed to equal the ceiling and replacing a crashed replica is exempt. |
| `refusing` | A refusal is standing right now: the reconciler is holding a role back, and the NOTE column carries the arithmetic. Cross-check with `marvel describe team` (`Admission.held`) and `marvel events --kind admission.refused`. |
| `unmetered` | Nothing has been measured for this dimension yet, so the figure is absence rather than zero. |

A session row can also read OBSERVED above LIMIT with a `shift` note. That
is a rotation in flight: the new generation runs beside the old, and a
session ceiling exempts the overlap. It resolves itself when draining
finishes.

Two ways out of a session ceiling: raise `max_sessions` in the manifest and
re-apply, or free headroom with `marvel scale ... --replicas N-1` (a
scale-down is never refused). Either takes effect on the next reconcile
tick, within a couple of seconds. There is no clear command and no resume
verb, because the condition is recomputed from live state every tick.

A token ceiling has no shedding move: retired spend stays counted, since a
fan-out's cost is mostly in sessions that already exited. Killing sessions
does not un-spend tokens. Raise `max_tokens` and re-apply.

Two notes in the table matter for trust. `partial` means some contributing
session was never observed, or that a freehand session's count fell behind its
run or got no result line. Either way the figure is a floor rather than a small
number, which is why a refusal against it is still sound while an admission
carries a caveat. `suspect` means the meter caught a cumulation violation
and the figure may be inflated, so check `marvel daemon logs` before raising
a ceiling on its account.

One limit to know: `max_tokens` counts from when accounting started, and the
meter lives in the daemon's memory. A daemon restart or `marvel daemon
reexec` resets the window, and the daemon says so in its log at startup for
every team that declares one. The `WINDOW` column dropping back near zero is
the visible signal that it happened.
