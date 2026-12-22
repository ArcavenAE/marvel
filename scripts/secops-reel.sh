#!/usr/bin/env bash
# The secops demo reel's helpers (docs/design/secops-demo-reels.md, "The
# driver"). Source it after scripts/tape-setup.sh has set up the scratch daemon:
#
#   source scripts/tape-setup.sh || exit 1
#   source scripts/secops-reel.sh
#   trap secops_teardown EXIT
#
# Run as a command, `scripts/secops-reel.sh <reel>` (1 to 3) is the reel driver,
# below the teardown: it types each hop of the reel into its seat and waits for
# the seat's line in $SECOPS_LOG before the next hop. Sourced, the file only
# defines the helpers.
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

# secops_proc_start prints a token that changes when a pid is reused: field 22
# of /proc/<pid>/stat, a clock tick. It prints nothing when the pid cannot be
# read, and on a host with no /proc: ps's lstart has whole-second resolution,
# so a pid reused within the same second as the recorded one would read as the
# same process, and the sweep acts only where /proc gives a start time.
# SECOPS_PROC_ROOT names another root, for a test.
secops_proc_start() {
  local pid=$1 root=${SECOPS_PROC_ROOT:-/proc} stat rest
  [[ -r "$root/$pid/stat" ]] || return 0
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
  for sock in "${sockets[@]+"${sockets[@]}"}"; do
    tmux -L "$sock" kill-server >/dev/null 2>&1 || true
  done

  # What is left of the recorded pids: each is ended only if it is still the
  # process recorded.
  local rec
  for rec in "${recorded[@]+"${recorded[@]}"}"; do
    IFS='|' read -r pid start sock <<<"$rec"
    secops_end_recorded "$pid" "$start" "$sock" || true
  done
  secops_report_left "${unproven[@]+"${unproven[@]}"}"
  return 0
}

# The driver. Its hops are the ratified table in
# docs/design/secops-demo-reels-hops.md, one "<session key>|<line typed>" row
# per hop, and the line a hop waits for in $SECOPS_LOG is the typed line behind
# the seat's tag, `[<team>/<role>] <line>`, as scripts/secops-seat.sh writes it.
# No hop is in the control flow below.

secops_hops() {
  case $1 in
  1)
    cat <<'HOPS'
secops/monitoring-triager-g1-0|escalate alert dock-gw-02 to incident-response/commander
secops/incident-response-commander-g1-0|INC-0042 opened, owner commander
secops/incident-response-scribe-g1-0|stamp INC-0042 opened
secops/incident-response-commander-g1-0|root cause outdated package handed to vuln-management
secops/vuln-management-analyst-g1-0|VULN-114 filed owner security-engineering due 2026-12-31
secops/security-engineering-fixer-g1-0|write dock-gw-02.conf
secops/security-engineering-reviewer-g1-0|PASS dock-gw-02.conf
secops/vuln-management-clerk-g1-0|VULN-114 closed
secops/monitoring-tuner-g1-0|source dock-gw-02 marked quiet
secops/incident-response-commander-g1-0|INC-0042 closed, timeline stamped
HOPS
    ;;
  2)
    cat <<'HOPS'
secops/threat-intel-analyst-g1-0|advisory beacon indicator seen against dock-gw-02
secops/detection-engineering-writer-g1-0|write beacon.rule
secops/detection-engineering-tester-g1-0|PASS beacon.rule canned event
secops/monitoring-triager-g1-0|alert beacon.rule matched canned event on dock-gw-02
secops/incident-response-commander-g1-0|INC-0043 opened advisory attached
secops/incident-response-scribe-g1-0|lesson for threat-intel: add the beacon indicator to the watchlist
secops/threat-intel-analyst-g1-0|lesson landed: add the beacon indicator to the watchlist
HOPS
    ;;
  esac
}

# secops_steps <reel> prints the reel's steps, one "<kind>|<session key>|<line>"
# row each. A hop types the line into the seat. Reel 3 is reel 1 with a kill
# after its third hop: the replacement resumes from the commander's journal,
# whose last line is hop 2's, so the kill row carries that line.
secops_steps() {
  local reel=$1 key line hops n=0
  if [[ "$reel" == 3 ]]; then
    hops=$(secops_hops 1)
    while IFS='|' read -r key line; do
      n=$((n + 1))
      echo "hop|$key|$line"
      if ((n == 3)); then echo "kill|secops/incident-response-commander-g1-0|INC-0042 opened, owner commander"; fi
    done <<<"$hops"
  else
    hops=$(secops_hops "$reel")
    while IFS='|' read -r key line; do echo "hop|$key|$line"; done <<<"$hops"
  fi
}

# secops_tag <session key> prints the seat's tag: secops/<team>-<role>-g1-0
# becomes <team>/<role>. A role name has no hyphen, and a team's name may.
secops_tag() {
  local k=${1#secops/}
  k=${k%-g1-0}
  echo "${k%-*}/${k##*-}"
}

# secops_resolve <path> prints the path with every link followed, and nothing
# and status 1 when no directory above it can be entered or when the path is
# still a link after 20 links (a longer chain, or a loop, cannot be shown to end
# inside any directory). The last part need not exist, so a socket that is not
# yet there resolves through its directory.
secops_resolve() {
  local p=$1 n=0 target dir base
  while [[ -L "$p" ]] && ((n < 20)); do
    target=$(readlink "$p") || return 1
    if [[ "$target" == /* ]]; then p=$target; else p=$(dirname "$p")/$target; fi
    n=$((n + 1))
  done
  [[ -L "$p" ]] && return 1
  if [[ -d "$p" ]]; then
    (cd -P "$p" 2>/dev/null && pwd -P)
    return
  fi
  dir=$(cd -P "$(dirname "$p")" 2>/dev/null && pwd -P) || return 1
  base=$(basename "$p")
  echo "$dir/$base"
}

# secops_bytes <string> prints the string's length in bytes, whatever the locale.
secops_bytes() {
  local LC_ALL=C
  local s=$1
  echo "${#s}"
}

# secops_clean <path> prints the path as the marvel client cleans it for the
# cases the guard lets through (no dot part): repeated slashes become one, and a
# trailing slash goes.
secops_clean() {
  local p
  p=$(printf '%s' "$1" | tr -s '/')
  [[ "$p" == / ]] || p=${p%/}
  printf '%s' "$p"
}

# secops_config_check <config.yaml> <real scratch> succeeds only when the file
# can be shown not to send the marvel client anywhere else. The client reads it
# as YAML and this reads it as text, and no marvel command reports the address
# it would dial without dialing it, so the check fails closed: a file that
# cannot be read, or is a link to nothing, is refused (a readable link is checked
# by its content); so is any backslash (a
# double-quoted YAML scalar decodes \x and \u escapes, so "current\x5fcluster"
# is the key current_cluster); so is the text current_cluster in any form
# (plain, quoted, in a flow map, with its value on the next line, or empty); so
# is a server key or a token with a scheme or an at sign; so is any comment mark
# and any exclamation mark, ampersand or asterisk anywhere in the text (a tag,
# an anchor or an alias can stand for a key this check reads by its text, and in
# a flow map one can follow a question mark or a colon with no space, so no
# token shape is matched). Every other token of
# the file, whatever its key or list form, that contains a slash or starts with
# a dot or a tilde is a path and must resolve, by the cwd when relative, inside
# the scratch directory. The value after a socket key is checked when it is a
# path; a bare scheme such as 'bare:' is not, and is inert while current_cluster
# is refused. A token that is only a colon (the colon of a quoted, spaced or
# explicit key) does not reset which token came before. It prints the reason on
# failure. A file that does not exist passes.
secops_config_check() {
  local cfg=$1 scratch=$2 text raw tok prev="" real
  [[ -e "$cfg" || -L "$cfg" ]] || return 0
  if ! text=$(cat "$cfg" 2>/dev/null); then
    echo "cannot be read, so it cannot be shown to name nothing outside the scratch directory"
    return 1
  fi
  if [[ "$text" == *\\* ]]; then
    echo "holds a backslash, so a YAML escape could spell a key or path this check cannot read"
    return 1
  fi
  if [[ "$text" == *"#"* ]]; then
    echo "holds a comment mark, which can sit between a key and its value where this check cannot tell what it hides"
    return 1
  fi
  if [[ "$text" == *"!"* || "$text" == *"&"* || "$text" == *"*"* ]]; then
    echo "holds an exclamation mark, an ampersand or an asterisk, which start a YAML tag, anchor or alias that the client reads and this check reads only as text (in a flow map one can follow a question mark or a colon with no space)"
    return 1
  fi
  if [[ "$text" == *current_cluster* ]]; then
    echo "names a current cluster, so the client may reach a socket or server that is not the reel's"
    return 1
  fi
  if printf '%s\n' "$text" | grep -Eq "(^|[^[:alnum:]_])server[\"']?[[:space:]]*:|://|@"; then
    echo "names a cluster server, which is not inside the scratch directory"
    return 1
  fi
  while IFS= read -r raw; do
    [[ "$raw" == : ]] && continue
    tok=${raw%:}
    if [[ "$prev" == socket && "$raw" != *: ]] || [[ "$tok" == */* || "$tok" == .* || "$tok" == "~"* ]]; then
      [[ -n "$tok" ]] || continue
      real=$(secops_resolve "$tok") || real=""
      if [[ -z "$real" || "$real" != "$scratch"/* ]]; then
        echo "names $tok, which resolves to ${real:-nothing}, not inside the scratch directory"
        return 1
      fi
    fi
    prev=$tok
  done < <(printf '%s\n' "$text" | grep -oE "[^][{}[:space:],\"']+")
  return 0
}

# secops_guard refuses (status 2) before any marvel call unless four things
# hold, each with every link resolved and none of them allowed to stop at a link
# it cannot follow: the marvel home (MARVEL_HOME, or HOME/.marvel when unset) is
# inside TAPE_SCRATCH; MARVEL_SOCKET, when it is set, is inside it; the home's
# config.yaml, when it exists, passes secops_config_check, since the client reads
# that file when MARVEL_SOCKET is unset; and, when MARVEL_SOCKET is unset, the
# file <marvel home>/run/marvel.sock, which the client then dials, resolves
# inside it. The marvel client cleans the home as a string (so a link followed by
# a dot-dot part leads elsewhere than the guard's physical walk) and measures
# that string against the 104 bytes a unix socket path holds, so the home must be
# an absolute path with no dot or dot-dot part, and no socket path may be over
# 104 bytes as written; the physical walk decides only whether a path is inside
# scratch.
# An inject that reaches a live daemon types into a live seat.
secops_guard() {
  local scratch real_scratch home home_note real_home sock real_sock why
  scratch=${TAPE_SCRATCH:-}
  if [[ -z "$scratch" || ! -d "$scratch" ]]; then
    echo "secops-reel: TAPE_SCRATCH is not set to a directory, so MARVEL_HOME and MARVEL_SOCKET cannot be shown to lie inside it; no inject was sent" >&2
    return 2
  fi
  real_scratch=$(cd -P "$scratch" 2>/dev/null && pwd -P) || real_scratch=""
  if [[ -n "${MARVEL_HOME:-}" ]]; then
    home=$MARVEL_HOME
    home_note="MARVEL_HOME $home"
  else
    home=${HOME:-}/.marvel
    home_note="MARVEL_HOME (unset, so ${HOME:-}/.marvel)"
  fi
  if [[ "$home" != /* ]]; then
    echo "secops-reel: $home_note is not an absolute path, so the marvel client would not look in it as written; TAPE_SCRATCH is ${scratch}; no inject was sent" >&2
    return 2
  fi
  case "/$home/" in
  */./* | */../*)
    echo "secops-reel: $home_note has a dot or dot-dot part, which the marvel client cleans as text while the guard follows links first; TAPE_SCRATCH is ${scratch}; no inject was sent" >&2
    return 2
    ;;
  esac
  real_home=$(secops_resolve "$home") || real_home=""
  if [[ -z "$real_scratch" || -z "$real_home" || "$real_home/" != "$real_scratch"/* ]]; then
    echo "secops-reel: $home_note resolves to ${real_home:-nothing}, which is not inside TAPE_SCRATCH ${real_scratch:-$scratch}; no inject was sent" >&2
    return 2
  fi
  sock=${MARVEL_SOCKET:-}
  if [[ -n "$sock" ]]; then
    real_sock=$(secops_resolve "$sock") || real_sock=""
    if [[ -z "$real_sock" || "$real_sock" != "$real_scratch"/* ]]; then
      echo "secops-reel: MARVEL_SOCKET $sock resolves to ${real_sock:-nothing}, which is not inside TAPE_SCRATCH $real_scratch; no inject was sent" >&2
      return 2
    fi
  fi
  if ! why=$(secops_config_check "$home/config.yaml" "$real_scratch"); then
    echo "secops-reel: $home/config.yaml $why; TAPE_SCRATCH is $real_scratch; no inject was sent" >&2
    return 2
  fi
  if [[ -n "$sock" ]] && (( $(secops_bytes "$sock") > 104 )); then
    echo "secops-reel: MARVEL_SOCKET $sock is over 104 bytes, more than a unix socket path holds, so the client would not dial it; TAPE_SCRATCH is $real_scratch; no inject was sent" >&2
    return 2
  fi
  if [[ -z "$sock" ]]; then
    # The client measures the cleaned string, not the resolved path.
    if (( $(secops_bytes "$(secops_clean "$home/run/marvel.sock")") > 104 )); then
      echo "secops-reel: the default socket $home/run/marvel.sock is over 104 bytes as written, more than a unix socket path holds, so the client falls back to another socket; TAPE_SCRATCH is $real_scratch; no inject was sent" >&2
      return 2
    fi
    # Nothing names a socket, so the client dials the file the layout names.
    real_sock=$(secops_resolve "$home/run/marvel.sock") || real_sock=""
    if [[ -z "$real_sock" || "$real_sock" != "$real_scratch"/* ]]; then
      echo "secops-reel: the default socket $home/run/marvel.sock resolves to ${real_sock:-nothing}, which is not inside TAPE_SCRATCH $real_scratch; no inject was sent" >&2
      return 2
    fi
  fi
  return 0
}

# secops_wait_for <seconds> <command...> runs the command until it succeeds, and
# fails once more than the given whole seconds have passed, so the wait is at
# least that long and under one second more. The wait is the command's success,
# not a pause: the sleep only spaces the checks.
secops_wait_for() {
  local limit=$1 began
  shift
  began=$(date +%s)
  until "$@"; do
    (($(date +%s) - began > limit)) && return 1
    sleep 0.1
  done
}

# secops_log_has <lines already in the log before the hop> <line> succeeds when
# the line is among the lines the log gained since.
secops_log_has() {
  tail -n +"$(($1 + 1))" "$SECOPS_LOG" 2>/dev/null | grep -qxF -- "$2"
}

# secops_bounded <seconds> <command...> runs the command and ends it by its own
# pid when it has not finished in the given whole seconds, returning 124 then,
# and the command's status otherwise. Stock macOS has no timeout, so this is the
# bound on each marvel call: a call that never returns would otherwise hold the
# wait past its deadline.
secops_bounded() {
  local limit=$1 pid end rc
  shift
  "$@" &
  pid=$!
  end=$((SECONDS + limit))
  while kill -0 "$pid" 2>/dev/null; do
    if ((SECONDS >= end)); then
      kill -TERM "$pid" 2>/dev/null || true
      sleep 0.2
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      return 124
    fi
    sleep 0.1
  done
  wait "$pid"
  rc=$?
  return $rc
}

# secops_step_left prints the whole seconds (at least 1) left in the current
# step, whose end is SECOPS_STEP_END.
secops_step_left() {
  local left=$((${SECOPS_STEP_END:-0} - SECONDS))
  ((left < 1)) && left=1
  echo "$left"
}

# secops_pane_has <session key> <text> succeeds when the seat's pane shows the
# text. The capture is bounded by what is left of the step.
secops_pane_has() {
  local out
  out=$(secops_bounded "$(secops_step_left)" marvel capture "$1" 2>/dev/null) || return 1
  printf '%s\n' "$out" | grep -qF -- "$2"
}

# secops_end_reel runs the teardown, then names a daemon the fallback left
# running because it could not be shown to be the recorded one.
secops_end_reel() {
  secops_teardown || true
  if [[ -n "${SECOPS_DAEMON_LEFT:-}" ]]; then
    echo "secops-teardown: left running, because its start time is not the one recorded when the driver began, so it cannot be shown to be the reel's own daemon: $SECOPS_DAEMON_LEFT" >&2
  fi
  return 0
}

# secops_deadline names the seat and the line a wait ran out on, ends the reel
# through the teardown, and returns 1.
secops_deadline() {
  echo "secops-reel: reel $1, step $2: $3 did not show the line within 10 s; waited for: $4" >&2
  secops_end_reel
  return 1
}

# secops_driver_abort ends the reel when the driver is interrupted, so a stopped
# recording leaves no seat behind.
secops_driver_abort() {
  trap - INT TERM HUP
  secops_end_reel
  exit $((128 + $1))
}

secops_driver() {
  local reel=${1:-} steps kind key line before want tag rc n=0
  case $reel in
  1 | 2 | 3) ;;
  *)
    echo "usage: secops-reel.sh <1|2|3>" >&2
    return 2
    ;;
  esac
  secops_guard || return $?
  if [[ -z "${SECOPS_LOG:-}" ]]; then
    echo "secops-reel: SECOPS_LOG is not set; no inject was sent" >&2
    return 2
  fi
  # A child process does not inherit the shell function the tape sourced from
  # scripts/tape-setup.sh, and sourcing that file would start a second daemon.
  # So the teardown gets a function of the same name when none is defined: ask
  # marvel to stop its seats and the daemon, then end the daemon by its pid, but
  # only while that pid still has the start time read when the driver began.
  # A pid freed when the daemon died can be reused by any process, so a start
  # time that differs, or cannot be read, leaves the pid alone and names it.
  SECOPS_DAEMON_LEFT=""
  SECOPS_DAEMON_START=""
  if [[ "${TAPE_DAEMON_PID:-}" =~ ^[0-9]+$ ]]; then
    SECOPS_DAEMON_START=$(secops_proc_start "$TAPE_DAEMON_PID")
  fi
  if ! declare -F tape_teardown >/dev/null; then
    tape_teardown() {
      local pid=${TAPE_DAEMON_PID:-} want=${SECOPS_DAEMON_START:-} end
      [[ "$pid" =~ ^[0-9]+$ ]] || return 1
      kill -0 "$pid" 2>/dev/null || return 0
      secops_bounded 10 marvel stop --teardown >/dev/null 2>&1 || true
      end=$((SECONDS + ${TAPE_TEARDOWN_WAIT:-10}))
      while kill -0 "$pid" 2>/dev/null && ((SECONDS < end)); do sleep 0.2; done
      kill -0 "$pid" 2>/dev/null || return 0
      if [[ -z "$want" || "$(secops_proc_start "$pid")" != "$want" ]]; then
        SECOPS_DAEMON_LEFT=$pid
        return 0
      fi
      kill -TERM "$pid" 2>/dev/null || true
      end=$((SECONDS + 5))
      while kill -0 "$pid" 2>/dev/null && [[ "$(secops_proc_start "$pid")" == "$want" ]] && ((SECONDS < end)); do sleep 0.2; done
      kill -0 "$pid" 2>/dev/null || return 0
      if [[ "$(secops_proc_start "$pid")" == "$want" ]]; then
        kill -KILL "$pid" 2>/dev/null || true
      else
        SECOPS_DAEMON_LEFT=$pid
      fi
      return 0
    }
  fi
  # The traps come before the first inject, the first state change.
  trap 'secops_driver_abort 2' INT
  trap 'secops_driver_abort 1' HUP
  trap 'secops_driver_abort 15' TERM

  steps=$(secops_steps "$reel")
  while IFS='|' read -r kind key line <&3; do
    n=$((n + 1))
    tag=$(secops_tag "$key")
    case $kind in
    hop)
      want="[$tag] $line"
      before=$({ wc -l <"$SECOPS_LOG"; } 2>/dev/null || echo 0)
      before=$((before + 0))
      SECOPS_STEP_END=$((SECONDS + 10))
      secops_bounded 10 marvel inject "$key" "$line" --key Enter
      rc=$?
      if ((rc == 124)); then
        secops_deadline "$reel" "$n" "$key" "$want"
        return 1
      elif ((rc != 0)); then
        echo "secops-reel: reel $reel, step $n: marvel inject to $key failed; waited for: $want" >&2
        secops_end_reel
        return 1
      fi
      secops_wait_for "$(($(secops_step_left) - 1))" secops_log_has "$before" "$want" || { secops_deadline "$reel" "$n" "$key" "$want"; return 1; }
      ;;
    kill)
      want="[$tag] resuming: $line"
      SECOPS_STEP_END=$((SECONDS + 10))
      secops_bounded 10 marvel kill "$key"
      rc=$?
      if ((rc == 124)); then
        secops_deadline "$reel" "$n" "$key" "$want"
        return 1
      elif ((rc != 0)); then
        echo "secops-reel: reel $reel, step $n: marvel kill $key failed; waited for: $want" >&2
        secops_end_reel
        return 1
      fi
      secops_wait_for "$(($(secops_step_left) - 1))" secops_pane_has "$key" "$want" || { secops_deadline "$reel" "$n" "$key" "$want"; return 1; }
      ;;
    esac
  done 3<<<"$steps"
  return 0
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  secops_driver "$@"
  exit $?
fi
