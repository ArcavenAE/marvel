#!/usr/bin/env bash
# Fresh-host setup shared by the tapes that need a running marvel (M1, E2, M2,
# M6): source it from a tape's hidden setup, from the repository root, after
# `just build`. End the shell when it fails: VHS types the tape's next commands
# whatever the status, and a failed setup can leave the shell pointing at the
# caller's own daemon.
#
#   Type `source scripts/tape-setup.sh || exit 1` Enter
#
# It leaves the shell with a scratch HOME, a scratch TMUX_TMPDIR, bin/ first on
# PATH, and a marvel daemon that has finished adopting tmux state, so it
# accepts `marvel work` and `marvel run` (it answers `marvel reap`). The tape's own
# commands then run as they are shown, with no --socket. A tape's hidden
# teardown calls tape_teardown.
#
# The script is sourced, so it does not set -e or -u: either would change the
# shell the tape goes on to type into. Every step checks its own status.
#
# It never reaches anyone's real daemon or tmux server:
#   - it refuses to run while any MARVEL_, DIRECTOR_ or NATS_ variable is set,
#     since each one points marvel at a live daemon or bus, or while TMUX or
#     TMUX_PANE is set, since marvel attach opens a window on the tmux server
#     TMUX names and TMUX_TMPDIR does not redirect that;
#   - the daemon, the tmux server and every marvel command run under a HOME and
#     TMUX_TMPDIR made fresh under TAPE_SCRATCH_PARENT (default /tmp);
#   - the daemon gets an explicit --socket, checked to lie under that HOME;
#   - it stops only the daemon it started, by that daemon's pid, and never by a
#     process name.
# Settings: TAPE_SCRATCH_PARENT, TAPE_SETUP_WAIT (seconds to wait for the daemon,
# default 30), TAPE_TEARDOWN_WAIT (seconds to wait after stop, default 10).
# Exports: TAPE_SCRATCH, TAPE_DAEMON_PID.

if [[ -z "${BASH_VERSION:-}" ]]; then
  echo "tape-setup: source this file from bash" >&2
  return 1
fi
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  echo "tape-setup: source this file (source scripts/tape-setup.sh); running it would set up a shell that ends with it" >&2
  exit 1
fi

_tape_repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# _tape_wait_gone returns 0 once the pid has ended, 1 if it is still there after
# the given number of seconds.
_tape_wait_gone() {
  local pid=$1 end=$((SECONDS + $2))
  while kill -0 "$pid" 2>/dev/null; do
    ((SECONDS < end)) || return 1
    sleep 0.2
  done
}

# _tape_bounded runs a command with its output dropped and returns its status,
# or 124 if it was still running after the given number of seconds and had to be
# ended. Stock macOS has no timeout. The command is a background job of this
# shell, so marvel is run directly, with no subshell around it that would take
# the TERM instead. The job notices are silenced, since this file is sourced
# into interactive shells.
_tape_bounded() {
  local limit=$1 job end
  shift
  { "$@" >/dev/null 2>&1 & } 2>/dev/null
  job=$!
  end=$((SECONDS + limit))
  while kill -0 "$job" 2>/dev/null; do
    if ((SECONDS > end)); then
      kill -TERM "$job" 2>/dev/null || true
      { wait "$job"; } 2>/dev/null || true
      return 124
    fi
    sleep 0.2
  done
  { wait "$job"; } 2>/dev/null
}

# _tape_end_daemon ends the daemon this shell started: TERM by pid, KILL by pid
# if it stays, then a wait so the pid is reaped and gone for good.
_tape_end_daemon() {
  local pid=$1
  kill -TERM "$pid" 2>/dev/null || true
  if ! _tape_wait_gone "$pid" 5; then
    kill -KILL "$pid" 2>/dev/null || true
    _tape_wait_gone "$pid" 5 || true
  fi
  { wait "$pid"; } 2>/dev/null || true
}

tape_setup() {
  local held name
  held=$(env | grep -E '^((MARVEL_|DIRECTOR_|NATS_).*|TMUX|TMUX_PANE)=' | cut -d= -f1 | tr '\n' ' ')
  if [[ -n "$held" ]]; then
    echo "tape-setup: unset these variables first, each can point marvel at a live daemon, bus or tmux server: $held" >&2
    return 1
  fi
  for name in marvel marvel-simulator; do
    if [[ ! -x "$_tape_repo/bin/$name" ]]; then
      echo "tape-setup: bin/$name is missing; run: just build" >&2
      return 1
    fi
  done
  if ! command -v tmux >/dev/null 2>&1; then
    echo "tape-setup: tmux is not on PATH" >&2
    return 1
  fi

  # A short root keeps the unix socket path under the 104 character limit.
  local scratch scratch_home scratch_tmux sock
  scratch=$(mktemp -d "${TAPE_SCRATCH_PARENT:-/tmp}/tape.XXXXXX") || {
    echo "tape-setup: cannot make a scratch directory" >&2
    return 1
  }
  scratch_home="$scratch/h"
  scratch_tmux="$scratch/t"
  mkdir -p "$scratch_home/.marvel/run" "$scratch_tmux" || return 1
  chmod 700 "$scratch_home/.marvel" "$scratch_home/.marvel/run"
  sock="$scratch_home/.marvel/run/marvel.sock"
  if [[ "$sock" != "$scratch"/* || "$scratch_home" == "$HOME" || -e "$sock" ]]; then
    echo "tape-setup: the socket $sock is not a fresh path under $scratch" >&2
    return 1
  fi

  local old_home=$HOME old_path=$PATH old_tmux=${TMUX_TMPDIR-} had_tmux=0
  [[ -n "${TMUX_TMPDIR+x}" ]] && had_tmux=1
  export HOME="$scratch_home" TMUX_TMPDIR="$scratch_tmux"
  export PATH="$_tape_repo/bin:$PATH"
  export TAPE_SCRATCH="$scratch"

  # The daemon's output goes to a file, so nothing holds the tape's terminal or
  # a caller's pipe open after the setup returns.
  "$_tape_repo/bin/marvel" daemon --socket "$sock" >"$scratch/daemon.out" 2>&1 </dev/null &
  local pid=$!
  export TAPE_DAEMON_PID=$pid

  local limit=${TAPE_SETUP_WAIT:-30} end
  end=$((SECONDS + limit))
  local why=""
  # The daemon answers `get sessions` while it adopts tmux state, and refuses
  # `work` and `run` until it is done (marvel#1818). `reap` with no flags only
  # lists, and it is held until adoption ends, so a reap that answers means the
  # next `work` is accepted.
  until _tape_bounded 5 marvel reap; do
    if ! kill -0 "$pid" 2>/dev/null; then
      why="the daemon exited; see $scratch/daemon.out"
      break
    fi
    if ((SECONDS >= end)); then
      why="the daemon did not finish adopting within ${limit}s; see $scratch/daemon.out"
      break
    fi
    sleep 0.3
  done
  if [[ -n "$why" ]]; then
    echo "tape-setup: $why" >&2
    _tape_end_daemon "$pid"
    export HOME="$old_home" PATH="$old_path"
    if ((had_tmux)); then export TMUX_TMPDIR="$old_tmux"; else unset TMUX_TMPDIR; fi
    unset TAPE_DAEMON_PID TAPE_SCRATCH
    return 1
  fi
  echo "tape-setup: daemon pid $pid, scratch $scratch" >&2
}

# tape_teardown asks marvel to stop the team and the daemon, waits for the
# daemon, and ends it by its pid only if it stays up.
tape_teardown() {
  local pid=${TAPE_DAEMON_PID:-}
  if [[ ! "$pid" =~ ^[0-9]+$ ]]; then
    echo "tape-setup: this shell started no daemon" >&2
    return 1
  fi
  if kill -0 "$pid" 2>/dev/null; then
    marvel stop --teardown >/dev/null 2>&1 || true
    if ! _tape_wait_gone "$pid" "${TAPE_TEARDOWN_WAIT:-10}"; then
      echo "tape-setup: the daemon (pid $pid) did not stop; ending it by pid" >&2
      _tape_end_daemon "$pid"
    fi
  fi
  { wait "$pid"; } 2>/dev/null || true
  unset TAPE_DAEMON_PID
}

tape_setup || return 1
