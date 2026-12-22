#!/usr/bin/env bash
# The typing pane of docs/media/secops1.tape sources this file from its rc file.
# It puts the two commands the tape types in view under a deadline, without
# changing what the viewer sees: `marvel work examples/secops.toml` and
# `scripts/secops-reel.sh 1`. A command that never returns would take the lines
# the tape types next (the teardown) as its input, and only the render's final
# Wait would end the run.
#
# A DEBUG trap runs before each command the pane shell starts, with the command
# in BASH_COMMAND. It writes a fresh token to $TAPE_SCRATCH/deadline, which
# cancels the watchdog of the command before. For the two commands above it then
# starts a watchdog that, at the deadline and only while its token is still the
# one on file, ends every descendant of the pane shell with KILL. KILL, because
# a TERM-resistant process must end too and a TERM would run the driver's own
# teardown, which the tape's cleanup does later. Each deadline is shorter than
# the Sleep that follows its command in the tape, so a hung command is gone
# before the next line is typed.
#
# The watchdog is a grandchild of the pane shell, started in a subshell of a
# subshell, so it prints no job line into the recording, it is not among the
# descendants it ends, and it ends by itself: at its deadline, when its token is
# replaced, or when the pane shell is gone.

secops1_pane_limit() {
  case $1 in
  "marvel work "*) echo 7 ;;
  "scripts/secops-reel.sh "*) echo 27 ;;
  "marvel capture "*) echo 3 ;;
  "marvel events "*) echo 5 ;;
  esac
}

# secops1_pane_descendants <pid> prints the pids below pid, deepest first.
secops1_pane_descendants() {
  local k
  for k in $(pgrep -P "$1" 2>/dev/null); do
    secops1_pane_descendants "$k"
    echo "$k"
  done
}

secops1_pane_deadline() {
  local limit token file=$TAPE_SCRATCH/deadline
  limit=$(secops1_pane_limit "$1")
  token="$BASHPID.$RANDOM.$RANDOM"
  echo "$token" >"$file"
  [[ -n "$limit" ]] || return 0
  (
    (
      shell=$$
      end=$((SECONDS + limit))
      while ((SECONDS < end)); do
        [[ "$(<"$file")" == "$token" ]] || exit 0
        kill -0 "$shell" 2>/dev/null || exit 0
        sleep 0.2
      done
      [[ "$(<"$file")" == "$token" ]] || exit 0
      pids=$(secops1_pane_descendants "$shell")
      [[ -z "$pids" ]] || kill -KILL $pids 2>/dev/null
    ) </dev/null >/dev/null 2>&1 &
  )
}

trap 'secops1_pane_deadline "$BASH_COMMAND"' DEBUG
