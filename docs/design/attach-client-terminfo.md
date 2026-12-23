# Attach: the client sends its own terminfo entry

Status: proposed design, no code. 2026-12-23.

## 1. Problem and aim

`marvel attach` to a remote desk fails with `missing or unsuitable terminal`
when the daemon's host has no terminfo entry for the client's `TERM`. The
client sends `TERM` in the pty request (`internal/daemonrpc/attach.go`) and the
daemon hands it to `tmux` unchanged (`internal/daemon/attach_exec.go`).

The aim is that a user keeps the terminal they chose, on any daemon host. A
fixed fallback alone would take that choice away.

## 2. Design

1. The client finds its compiled terminfo entry for `TERM` and sends it with
   the attach, in a new channel request.
2. The daemon checks it, writes it to a scratch directory of its own, and adds
   that directory to `TERMINFO_DIRS` for that one `tmux` client.
3. The host's own entry wins. The sent entry is used when the host has none.
4. Nothing is written system-wide or in the user's home, and no new process is
   started.

This works because the `tmux` client, not the server, reads terminfo: it calls
`setupterm` and sends the capabilities to the server (`client.c`,
`MSG_IDENTIFY_TERMINFO`, read at tmux 3.5a). Measured on macOS with tmux 3.7c
on a scratch server: a `TERM` with a made-up name fails with `missing or
unsuitable terminal`, and attaches when the client has
`TERMINFO_DIRS=:<scratch>`. The server was not given the variable.

## 3. The request

A channel request `terminfo@marvel`, sent before `pty-req`, with a reply
wanted. Payload: `TERM` as a string, then the entry as a string.

### 3.1 Old and new, both ways

- **New client, old daemon.** The daemon answers `false` to any request it does
  not know (`runAttach`). The client carries on, and prints one line saying the
  daemon is too old to take its terminfo.
- **Old client, new daemon.** The request never arrives. Behavior is today's,
  plus the fallback of section 6.
- The `pty-req` payload does not change. It cannot grow: `ssh.Unmarshal`
  refuses trailing data.

### 3.2 Checks on what the client sends

The entry is input from the client. The daemon accepts it only if all hold,
and otherwise ignores it, says so in one line, and continues without it.

| check | rule |
|---|---|
| `TERM` | `^[A-Za-z0-9][A-Za-z0-9+._-]{0,63}$`. It names the file. The leading class rules out `.`, `..` and a leading `-`; `/` is not in the set |
| same `TERM` | equal to the one in the later `pty-req` |
| size | at least 12 bytes and at most 32768, the format's own limit (`term(5)`) |
| magic | legacy (octal 0432) or 32-bit numbers (octal 01036) |
| header | the section sizes it declares fit inside the length received |
| names | the names section includes `TERM` |

The daemon does not interpret capabilities. ncurses does, in the `tmux`
client. A malformed entry is therefore parser input to ncurses, a class that
has had memory bugs (CVE-2023-29491). This adds no new authority: attach needs
an admin key and `allow_remote_attach`, and an admin key can already apply a
manifest that runs a command of its choosing. It does add a way to reach a
parser, which is why the checks above are strict and the host's entry wins.

## 4. The scratch directory

- Under the daemon's run directory: `<marvel home>/run/ti/attach-XXXXXX`,
  made with `os.MkdirTemp`.
- Directories 0700, the file 0600. Only the daemon's user reads them.
- The entry is written twice, at `<c>/<TERM>` and `<hex>/<TERM>`, where `<c>`
  is the first letter and `<hex>` its code. Linux builds of ncurses use the
  letter; on macOS, Homebrew's ncurses found only the hex layout when measured.
- Removed when the attach's `tmux` command has been waited for, and on any
  failure to start it.
- After a crash: at start, the daemon removes the `attach-*` entries in
  `run/ti`. Nothing else writes there, so it removes only what attaches made.
  The `tmux` client reads terminfo once at startup, so removal cannot break a
  client that is already attached.

## 5. Which entry wins

**The host's.** It is what the host's administrator installed, today's sessions
keep behaving as they do, and the sent bytes are parsed only when nothing else
matches. The cost: an old host entry under the same name shadows a newer one,
and the user loses features until the host is updated.

ncurses reads, in order: `TERMINFO`, `~/.terminfo`, `TERMINFO_DIRS`, then its
built-in places. So the daemon sets no `TERMINFO` (that would put the sent
entry first) and sets:

```
TERMINFO_DIRS=:/etc/terminfo:/lib/terminfo:/usr/share/terminfo:<scratch>
```

The leading empty item stands for the library's default directory. The named
directories are there because, reading `ncurses/tinfo/db_iterator.c`, the
built-in list is searched after `TERMINFO_DIRS`, so a distribution that keeps
entries in a listed directory would otherwise lose to the sent one. Measured
on macOS: with `:<scratch>` the host's entry wins, a name only in scratch is
found, and `~/.terminfo` beats both. The Linux order is read from source and
not measured; CI must prove it.

The attach environment does not pass `TERMINFO` or `TERMINFO_DIRS` today, so
nothing of the daemon's is overridden.

## 6. No entry to send

A client may have `TERM` set and no entry for it, and an old client sends
none. For that case only, the daemon looks for the name with `os.Stat` in
`~/.terminfo` and the system terminfo directories, both layouts. This builds a
path from `TERM`, and only after the check of section 3.2. If the name is found
nowhere, it uses `xterm-256color` and says:

```
marvel: this host has no terminfo for <TERM>; using xterm-256color
```

The list cannot be exact for every ncurses build. A miss there means a session
on `xterm-256color` with a line saying so, which is still a working session.
Ghostty's `+ssh` falls back the same way.

The line goes to the channel before `tmux` starts, followed by a two second
pause, so the full-screen switch does not hide it at once. The pause has to
run after the `shell` request is answered, or the client is not yet reading.

## 7. What each client sends

The client searches the way ncurses does: `$TERMINFO`, `~/.terminfo`,
`$TERMINFO_DIRS`, then `/etc/terminfo`, `/lib/terminfo`,
`/usr/share/terminfo` and Homebrew's ncurses directory, in both layouts. It
reads the file and runs nothing.

| client | where its entry is | if none |
|---|---|---|
| macOS | `$TERMINFO` when the terminal sets it (Ghostty points it inside its app bundle, seen on one host), else the system or Homebrew directories | sends nothing; section 6 |
| Linux | the distribution's directories, or `~/.terminfo` | sends nothing; section 6 |
| Windows | no Windows build is released (`.goreleaser.yml` lists linux and darwin). WSL is a Linux client | as Linux |

Encoded `TERMINFO` values (`hex:`, `b64:`) and hashed databases are not read in
the first version; such a client sends nothing.

## 8. Format compatibility

ncurses 6.1 added a format with 32-bit numbers. Older libraries cannot read
it: macOS `/usr/bin/infocmp` (6.0) rejects an entry that Homebrew's `tic`
wrote for `xterm-256color`'s capabilities, and reads the legacy one. Ghostty's
own `xterm-ghostty` entry is legacy format, 3854 bytes.

The design sends compiled bytes as they are. A daemon whose `tmux` uses an
ncurses older than 6.1 cannot read a 32-bit entry, and the attach fails as it
does today.

Sending source and compiling it on the daemon would cover that case. It is
worse: it starts `tic`, a new process under the exec inventory, and parses a
richer input whose `use=` lines pull in other entries.

## 9. tmux settings

None needed. The server builds the terminal from the capabilities the client
sends. `default-terminal` governs what programs inside a pane see, which this
does not change. `terminal-features` matches on the `TERM` name, so the
built-in `xterm*` entry applies to `xterm-ghostty`, and the entry carries its
own `Tc` and true-color strings.

## 10. The exec inventory

No new process. `attach_exec.go` keeps its one call with the same arguments;
only the command's environment gains `TERMINFO_DIRS`. The pinned inventory in
`limitwiring_exec_test.go` passes unchanged.

## 11. Tests without a remote host

- **Checks:** a table of `TERM` values and entry bytes, valid and each rule
  broken in turn.
- **Request:** the in-process SSH harness of `sshattach_test.go` with the
  command seam. Assert the environment, the modes, both layout files, and
  removal after exit and after a failed start.
- **Crash:** leave a directory behind, start, assert only `attach-*` is gone.
- **Old and new:** a server that refuses the request; a client that never
  sends it.
- **Real tmux:** `attach_real_test.go` already runs the real attach line on a
  scratch server. Add a made-up `TERM` with a sent entry, the same without one
  as the control, and a host entry that must win. This has to run on Linux and
  on macOS.
- **Client lookup:** a fake set of roots.

## 12. Prior art

- kitty's `ssh` kitten copies kitty's own terminfo to the remote's
  `~/.terminfo` and compiles it there
  (`shell-integration/ssh/bootstrap-utils.sh`, `compile_terminfo`).
- Ghostty's `ghostty +ssh` installs `xterm-ghostty` with `tic` on first
  connect, caches that, and uses `TERM=xterm-256color` when the install fails
  (`src/cli/ssh.zig`).

Both write into the remote user's home, run a process there, and carry their
own terminal only. marvel owns both ends of the channel, so it can carry any
terminal's entry and leave the host as it found it.

## 13. Choices that need a ruling

Each recommendation is valid until 2027-01-15; the builder or the supervisor
re-checks it then.

| choice | recommendation | cost |
|---|---|---|
| R1. Accept terminfo bytes from the client | yes, with section 3.2 | a new path into ncurses' parser for admin keys |
| R2. Which entry wins | the host's (section 5) | a stale host entry shadows the client's |
| R3. No entry: daemon fallback by `os.Stat` | yes (section 6); it also fixes old clients | a list of directories that can miss one |
| R4. 32-bit entries on an old daemon host | accept as a known limit (section 8) | those attaches fail as they do today |

Not measured: the Linux search order and layout, a macOS client attaching to a
Linux daemon, and ncurses older than 6.1 under `tmux`.
