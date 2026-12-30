#!/usr/bin/env bash
# MUTANT g14-ps-lstart: falls back to ps's one-second lstart where there is no /proc
# expect: TestSecopsSweepFailsClosedWithoutProc | start-time-reader: with no /proc the reader must give nothing
# expect: TestSecopsSweepFailsClosedWithoutProc | no-proc-sweep: with no /proc the sweep must keep the process
# Applied only by CI (scripts/secops-teardown-mutants.sh) to a runner's copy of
# scripts/secops-reel.sh. Never source or run it on a fleet host.
# The secops demo reel's helpers (docs/design/secops-demo-reels.md, "The
# driver"). Source it after scripts/tape-setup.sh has set up the scratch daemon:
#
#   source scripts/tape-setup.sh || exit 1
#   source scripts/secops-reel.sh
#   trap secops_teardown EXIT
#
# The driver (T4) goes below the teardown. This file holds the teardown only.
#
# secops_teardown ends the reel so nothing is left running: it stops marvel
# (tape_teardown, which asks the daemon to stop its seats and ends the daemon by
# pid), ends the scratch tmux server, and ends by pid any seat or server that is
# still there. It is for the case `marvel stop --teardown` cannot cover, a
# daemon that is already gone: there is nobody to ask, and the seats and the
# tmux server keep running.
#
# It ends only what it can show is the reel's own:
#   - the tmux server it ends is the one under TMUX_TMPDIR, and it refuses
#     (status 2, a message naming TMUX_TMPDIR) unless TMUX_TMPDIR, with every
#     symlink resolved, lies inside TAPE_SCRATCH, also resolved;
#   - the pids it ends are the ones it read from that tmux server before it
#     ended anything, never a match on a name or a path, and each is ended only
#     while it is still the process that was recorded: its start time is read
#     when the pid is recorded and again before each TERM and each KILL, and a
#     pid whose start time differs or cannot be read is left alone, because a
#     pid freed when its seat died can be reused by any process on the host.
#     The start time is read from /proc only: on a host with no /proc the sweep
#     ends nothing and the teardown says which pids it left running. A
#     tmux server pid must also carry its recorded -L socket in its arguments.
#
# The script is sourced, so it does not set -e or -u.

if [[ -z "${BASH_VERSION:-}" ]]; then
  echo "secops-reel: source this file from bash" >&2
  return 1 2>/dev/null || exit 1
fi
if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  echo "secops-reel: source this file (source scripts/secops-reel.sh); the driver arrives in a later change" >&2
  exit 2
fi

# secops_proc_start prints a token that changes when a pid is reused: field 22
# of /proc/<pid>/stat, a clock tick. It prints nothing when the pid cannot be
# read, and on a host with no /proc: ps's lstart has whole-second resolution,
# so a pid reused within the same second as the recorded one would read as the
# same process, and the sweep acts only where /proc gives a start time.
# SECOPS_PROC_ROOT names another root, for a test.
secops_proc_start() {
  local pid=$1 root=${SECOPS_PROC_ROOT:-/proc} stat rest
  [[ -r "$root/$pid/stat" ]] || { ps -o lstart= -p "$pid" 2>/dev/null; return 0; }
  stat=$(cat "$root/$pid/stat" 2>/dev/null) || return 0
  rest=${stat##*) }
  set -- $rest
  echo "${20:-}"
}

# secops_proc_args prints the process's arguments on one line, or nothing.
secops_proc_args() {
  local pid=$1 root=${SECOPS_PROC_ROOT:-/proc}
  if [[ -r "$root/$pid/cmdline" ]]; then
    tr '\0' ' ' <"$root/$pid/cmdline" 2>/dev/null
  else
    ps -o args= -p "$pid" 2>/dev/null
  fi
}

# secops_end_recorded <pid> <start> [<socket>] ends pid only while its start
# time still equals the one recorded, and, when a socket is given, while its
# arguments carry it as a whole word. It asks with TERM, waits up to 3 seconds,
# and reads the start time again before it sends KILL. It returns 1 and sends
# nothing when the record is empty or the process is not the one recorded.
secops_end_recorded() {
  local pid=$1 want=$2 sock=${3:-} now args end
  [[ "$pid" =~ ^[0-9]+$ && -n "$want" ]] || return 1
  now=$(secops_proc_start "$pid")
  [[ -n "$now" && "$now" == "$want" ]] || return 1
  if [[ -n "$sock" ]]; then
    args=$(secops_proc_args "$pid")
    [[ " $args " == *" $sock "* ]] || return 1
  fi
  kill -TERM "$pid" 2>/dev/null || return 0
  end=$((SECONDS + 3))
  while ((SECONDS < end)) && [[ "$(secops_proc_start "$pid")" == "$want" ]]; do sleep 0.1; done
  now=$(secops_proc_start "$pid")
  if [[ -n "$now" && "$now" == "$want" ]]; then
    kill -KILL "$pid" 2>/dev/null || true
  fi
  return 0
}

# secops_report_left <pid>... says which of the given pids are still running, and
# signals none of them. The teardown uses it for the pids it could not prove
# were the reel's own, on a host with no /proc.
secops_report_left() {
  local pid alive=()
  for pid in "$@"; do
    [[ "$pid" =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null && alive+=("$pid")
  done
  if ((${#alive[@]})); then
    echo "secops-teardown: left running, because this host has no /proc start time to prove they are the reel's own: ${alive[*]}" >&2
  fi
  return 0
}

# secops_teardown returns 0 when the reel is ended and 2 when it refuses.
secops_teardown() {
  local scratch real_scratch real_tmux
  scratch=${TAPE_SCRATCH:-}
  if [[ -z "$scratch" || ! -d "$scratch" ]]; then
    echo "secops-teardown: TAPE_SCRATCH is not set to a directory, so TMUX_TMPDIR cannot be shown to be the reel's; not ending any tmux server or seat" >&2
    return 2
  fi
  if [[ -z "${TMUX_TMPDIR:-}" || ! -d "$TMUX_TMPDIR" ]]; then
    echo "secops-teardown: TMUX_TMPDIR is not set to a directory; not ending any tmux server or seat" >&2
    return 2
  fi
  real_scratch=$(cd -P "$scratch" 2>/dev/null && pwd -P) || real_scratch=""
  real_tmux=$(cd -P "$TMUX_TMPDIR" 2>/dev/null && pwd -P) || real_tmux=""
  if [[ -z "$real_scratch" || -z "$real_tmux" || "$real_tmux/" != "$real_scratch"/* ]]; then
    echo "secops-teardown: TMUX_TMPDIR $TMUX_TMPDIR resolves to ${real_tmux:-nothing}, which is not inside the reel's scratch directory ${real_scratch:-$scratch}; not ending any tmux server or seat" >&2
    return 2
  fi

  # Read the pids first, from the reel's own tmux servers, before anything ends.
  local sockets=() recorded=() unproven=() path sock pid start
  for path in "$real_tmux"/tmux-*/*; do
    [[ -S "$path" ]] || continue
    sock=${path##*/}
    sockets+=("$sock")
    while read -r pid; do
      [[ "$pid" =~ ^[0-9]+$ ]] || continue
      start=$(secops_proc_start "$pid")
      if [[ -n "$start" ]]; then recorded+=("$pid|$start|"); else unproven+=("$pid"); fi
    done < <(tmux -L "$sock" list-panes -a -F '#{pane_pid}' 2>/dev/null)
    pid=$(tmux -L "$sock" display -p '#{pid}' 2>/dev/null)
    if [[ "$pid" =~ ^[0-9]+$ ]]; then
      start=$(secops_proc_start "$pid")
      if [[ -n "$start" ]]; then recorded+=("$pid|$start|$sock"); else unproven+=("$pid"); fi
    fi
  done

  if declare -F tape_teardown >/dev/null; then
    tape_teardown >/dev/null 2>&1 || true
  fi
  for sock in "${sockets[@]}"; do
    tmux -L "$sock" kill-server >/dev/null 2>&1 || true
  done

  # What is left of the recorded pids: each is ended only if it is still the
  # process recorded.
  local rec
  for rec in "${recorded[@]}"; do
    IFS='|' read -r pid start sock <<<"$rec"
    secops_end_recorded "$pid" "$start" "$sock" || true
  done
  secops_report_left "${unproven[@]}"
  return 0
}
