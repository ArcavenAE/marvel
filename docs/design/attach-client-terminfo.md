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
`MSG_IDENTIFY_TERMINFO`). The server keeps those strings and expands them
itself when it draws (`server-client.c` stores them, `tty.c` builds the
terminal from them, `tty-term.c` runs `tparm` or `tiparm_s`). All read at tmux
3.5a. Measured on macOS with tmux 3.7c
on a scratch server: a `TERM` with a made-up name fails with `missing or
unsuitable terminal`, and attaches when the client has
`TERMINFO_DIRS=:<scratch>`. The server was not given the variable.

## 3. The request

A channel request `terminfo@marvel`, sent before `pty-req`, with a reply
wanted. Payload: `TERM` as a string, then the entry as a string. One per
channel; a second is answered `false`.

The daemon answers `true` to a request it understands, whether or not it will
use the entry. When it will not, it writes one line to the channel before
`tmux` starts: `marvel: ignored the terminfo entry sent: <which rule>`. If the
host knows the terminal, the attach goes on and the line is seen after detach.

### 3.1 Old and new, both ways

- **New client, old daemon.** The daemon answers `false` to any request it does
  not know (`runAttach`). The client carries on, and prints one line saying the
  daemon is too old to take its terminfo.
- **Old client, new daemon.** The request never arrives. The attach behaves as
  today, plus the message of section 6.
- The `pty-req` payload does not change. It cannot grow: `ssh.Unmarshal`
  refuses trailing data.

### 3.2 What the sent bytes reach

They reach two programs. ncurses parses the entry in the `tmux` client of that
one attach. The capability strings it holds then go to the `tmux` **server**,
which expands them while drawing. One server holds every desk on the daemon,
and every agent the daemon runs is a process inside it. So if a damaged entry
brings the server down, **every agent on that host stops**, and what it was
doing is lost except for what it had already written down: a handoff, or files
and commits on disk. marvel then notices the lost panes and, for roles whose
`restart_policy` is `always` (the default), starts new seats after a backoff.
Those are new agents, not the old ones resumed. A role set to `never`, or one
that has used up `max_restarts`, stays stopped until someone acts.

Whether bad strings can in fact crash a current tmux has not been tested.

An admin key could already do that on purpose: attach needs an admin key and
`allow_remote_attach`, and an admin key can apply a manifest that runs a
command of its choosing. What is new is that a broken file on someone's machine
could do it by accident. Expanding terminfo strings has had memory bugs
(CVE-2023-29491). `tiparm_s`, where tmux is built with it, checks the number
and type of parameters and narrows this; it does not remove it.

### 3.3 Checks on what the client sends

The daemon walks the whole entry and uses it only if every check holds. All
arithmetic is on values no larger than 32767, in a wider type.

| part | rule |
|---|---|
| `TERM` | `^[A-Za-z0-9][A-Za-z0-9+._-]{0,63}$`. It names the file. The leading class rules out `.`, `..` and a leading `-`; `/` is not in the set. It equals the `TERM` of the later `pty-req` |
| magic | legacy (octal 0432) or 32-bit numbers (octal 01036) |
| total length | legacy at most 4096 bytes, 32-bit at most 32768, as ncurses reads them (`read_entry.c`, 6.4) |
| header | six 16-bit values; the five after the magic are not negative |
| names | 1 to 512 bytes, ending in the only NUL; `TERM` is exactly one of the `\|`-separated names |
| booleans, pad | present in full; one pad byte when names plus booleans is odd |
| numbers | count times 2 bytes (legacy) or 4 bytes |
| string offsets | each is -1, -2, or inside the string table, with a NUL between it and the table's end |
| end | the entry ends here (after one pad byte if the table is odd), or one extended part follows |
| extended header | five 16-bit values, none negative; the declared counts and table fit what is left |
| extended offsets | each value offset is -1, -2 or in the table; each name offset, counted from the end of the value strings as ncurses reads it, is in the table; every string ends inside it |
| nothing after | no byte follows the last table |

**Still left to ncurses and tmux:** what the strings mean. The daemon does not
read the escape sequences or the `%` parameter programs, so these checks bound
the structure and not the behavior. That is why the host's own entry wins and
why the test of section 11 feeds the server bad strings.

## 4. The scratch directory

- Under the daemon's run directory: `<marvel home>/run/ti/attach-XXXXXX`,
  made with `os.MkdirTemp`.
- Directories 0700, the file 0600. Only the daemon's user reads them.
- The entry is written twice, at `<c>/<TERM>` and `<hex>/<TERM>`, where `<c>`
  is the first letter and `<hex>` its code. Linux builds of ncurses use the
  letter; on macOS, Homebrew's ncurses found only the hex layout when measured.
- **Made** when `shell` arrives, just before `tmux` starts. Until then the
  entry is held in memory, so a channel closed early leaves nothing behind.
- **Removed** when the attach's `tmux` command has been waited for, or has
  failed to start.
- **After a crash:** at start, after the daemon takes its root lock and before
  it opens the listener, it removes the `attach-*` entries in `run/ti`.
  Nothing else writes there. The lock keeps a second daemon, about to be
  refused, from removing a directory in use.
- **Re-exec** ends every attach with the old process image. A `tmux` client
  still starting may then find its directory gone; its channel is already
  closed, so nothing is lost.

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

## 6. No entry, or one the host cannot read

The daemon does not swap anyone's terminal. When `tmux` exits with `missing or
unsuitable terminal` or `can't find terminfo database`, the daemon adds, after
`tmux`'s own line:

```
marvel: this host has no terminfo for <TERM> that tmux can read.
marvel: to attach with a generic terminal: TERM=xterm-256color marvel attach ...
```

and the attach ends. The user decides. This covers a client with no entry, an
old client, a rejected entry and a 32-bit entry on an old library. It needs no
pause, no list of terminfo directories and no change to the order in which
`shell` is answered. Lines end in a carriage return and a newline, since the
client's terminal is in raw mode.

An automatic fallback was considered and not taken (section 13, F).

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
ncurses older than 6.1 cannot read a 32-bit entry, and the attach ends with the
message of section 6. This is accepted as a known limit.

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
  of section 3.3 broken in turn, for both formats and for the extended part.
- **Bad strings:** entries that pass the checks and carry malformed capability
  strings (an unfinished `%?`, a pop from an empty stack, `%s` on a number, a
  very wide `%d`, a very long string). Attach each on a scratch server, then
  assert the server still answers `has-session`. Never on a live server.
- **Request:** the in-process SSH harness of `sshattach_test.go` with the
  command seam. Assert the environment, the modes, both layout files, and
  removal after exit and after a failed start.
- **Crash:** leave a directory behind, start, assert only `attach-*` is gone.
- **Old and new:** a server that refuses the request; a client that never
  sends it.
- **Real tmux:** `attach_real_test.go` already runs the real attach line on a
  scratch server. Add a made-up `TERM` with a sent entry, and the same without
  one, which must end with the message of section 6.
- **Search order, on Linux:** send a changed entry under a name the host has,
  such as `xterm`, and fail if `tmux` uses the sent value. A name that exists
  only in scratch proves the other half. The Linux job must fail, not skip,
  when `tmux` is missing; today it relies on the runner image for `tmux`. Run
  both on macOS too.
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

### For the operator

**R1. May a person with an admin key send their terminal's description file to
the daemon's host?** If a damaged file brought down the terminal server, every
agent on that host would stop and lose what it had not written down. marvel
would start new ones for roles set to restart, which is the default. Whether a
damaged file can do this to a current tmux has not been tested. Without the
file, that person's terminal cannot attach unless the host already knows it.
Recommendation: yes, with the checks of section 3.3.

**R2. If the host has its own description of that terminal, use the host's or
the person's?** The host's is safer, since the sent file is then never parsed,
but it can be older and lack features the person's terminal has.
Recommendation: the host's.

### Decided: F, end the attach and do not switch the terminal

Director chose F1 on 2026-12-23 at 04:31Z (I-1327). The stop message names the
cause and gives the `TERM=` command to type. The cost: the first try fails.

Not taken, F2: run `tmux` once more with `xterm-256color` and say so. The first
try would attach, but the terminal is swapped unasked, one that is not
xterm-compatible can get wrong keys or a garbled screen, the daemon would have
to hold back output and restart on the same terminal, and the line would be
hidden by `tmux` until detach unless it also paused.

Not measured: the Linux search order and layout, a macOS client attaching to a
Linux daemon, ncurses older than 6.1 under `tmux`, and whether bad strings can
in fact crash a current `tmux` server.
