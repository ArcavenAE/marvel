#!/usr/bin/env bash
# Write docs/media/secops3.txt: reel 3 of the secops demo reels run against a
# scratch marvel daemon. It holds the four commands docs/media/secops3.tape types
# in view, each as a "$ command" line, and the ten log lines the reel leaves in
# the handoff log. The watch and log panes of the frame are filled by commands
# the tape starts out of view, and the transcript excludes them.
# cmd/marvel/secops_3_tape_test.go holds the tape and the transcript together.
#
#   just build && scripts/secops3-transcript.sh
#
# The script starts a real daemon and eleven seats that are shell loops, so it
# needs tmux and no model login. Everything it starts lives under a fresh
# directory: its own HOME, daemon socket and tmux servers. It refuses to run
# with a MARVEL_ variable set, passes --socket on every marvel call it shows,
# and ends what it started on the way out. Every line of the transcript is a
# shown command line, printed from the arguments of the bounded call that runs,
# the output of that call, or a line of the handoff log, which is the output of
# the driver; the script holds no listing of its own. The step headings and the
# blank lines are not written. Two settings serve a sandboxed run:
# SECOPS3_SCRATCH_PARENT moves the scratch directory under a path the sandbox
# allows, and SECOPS3_PATH_PREPEND puts a directory in front of the seats' PATH.
set -euo pipefail

die() {
  echo "secops3-transcript: $*" >&2
  exit 1
}

if env | grep '^MARVEL_' >/dev/null; then
  die "unset every MARVEL_ variable first: a recording must not reach another daemon"
fi

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
for b in marvel marvel-simulator; do
  [[ -x "$repo/bin/$b" ]] || die "bin/$b is missing; run: just build"
done
tmux_bin=$(command -v tmux) || die "tmux is not on PATH"

# A short root keeps the unix socket paths under the 104 character limit.
scratch=$(mktemp -d "${SECOPS3_SCRATCH_PARENT:-/tmp}/s3.XXXXXX")
mkdir -p "$scratch/h" "$scratch/t" "$scratch/tmp" "$scratch/bin" "$scratch/d" "$scratch/w/examples" "$scratch/w/scripts"
cp "$repo/bin/marvel" "$repo/bin/marvel-simulator" "$scratch/bin/"
cp "$repo/examples/secops.toml" "$scratch/w/examples/secops.toml"
cp "$repo/scripts/secops-reel.sh" "$repo/scripts/secops-seat.sh" "$scratch/w/scripts/"
sock="$scratch/h/.marvel/run/marvel.sock"
mkdir -p "$(dirname "$sock")"
chmod 700 "$scratch/h/.marvel" "$(dirname "$sock")"
log="$scratch/d/handoff.log"
: >"$log"

clean_env=(env -i
  "HOME=$scratch/h"
  "TMPDIR=$scratch/tmp"
  "TMUX_TMPDIR=$scratch/t"
  "SECOPS_DIR=$scratch/d"
  "SECOPS_LOG=$log"
  "TAPE_SCRATCH=$scratch"
  "LANG=${LANG:-C}"
  "TERM=xterm-256color"
  "PATH=$scratch/bin:${SECOPS3_PATH_PREPEND:+$SECOPS3_PATH_PREPEND:}$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin")

daemon_pid=""
tmux_server=""

# bounded runs a command with a limit in seconds and stops it by pid at the
# limit, so no step of the recording can hang: TERM first, a short poll for it
# to go, then KILL, and then the wait that reaps it.
bounded() {
  local limit=$1 pid end grace
  shift
  "$@" &
  pid=$!
  end=$((SECONDS + limit))
  while kill -0 "$pid" 2>/dev/null; do
    if ((SECONDS >= end)); then
      kill -TERM "$pid" 2>/dev/null || true
      grace=$((SECONDS + 3))
      while kill -0 "$pid" 2>/dev/null && ((SECONDS < grace)); do sleep 0.2; done
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      echo "secops3-transcript: no answer within ${limit}s: $*" >&2
      return 124
    fi
    sleep 0.2
  done
  wait "$pid"
}

# m replaces the shell that calls it, so that a stop by pid reaches marvel
# itself. Call it only through bounded, which gives it a shell of its own.
m() {
  cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" --socket "$sock" "$@"
}

# t replaces the shell that calls it, like m, so that a stop by pid reaches
# tmux itself. Call it only through bounded.
t() {
  exec "${clean_env[@]}" "$tmux_bin" "$@"
}

# driver runs the reel driver as the tape types it, in the scratch directory the
# tape's own working directory stands for, under the same clean environment. The
# daemon's pid is given as the tape gives it, for the driver's own teardown.
driver() {
  cd "$scratch/w" && exec "${clean_env[@]}" "TAPE_DAEMON_PID=$daemon_pid" "PATH=$scratch/bin:$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin" scripts/secops-reel.sh "$@"
}

# shown prints the command line the viewer sees, from the arguments it then
# runs under bounded, so a shown line cannot differ from the call that ran.
shown() {
  local limit=$1
  shift
  echo "\$ marvel $*"
  bounded "$limit" m "$@"
}

# shown_driver does the same for the reel driver, whose line starts with its
# path and not with "marvel".
shown_driver() {
  local limit=$1
  shift
  echo "\$ scripts/secops-reel.sh $*"
  bounded "$limit" driver "$@"
}

daemon_alive() {
  [[ -n "$daemon_pid" ]] && kill -0 "$daemon_pid" 2>/dev/null
}

no_token() {
  grep -v -i token || true
}

# report prints what the scratch daemon saw, while it can still be asked.
report() {
  echo "secops3-transcript: marvel events:"
  bounded 15 m events -n 200 2>&1 | no_token
  echo "secops3-transcript: the handoff log so far:"
  cat "$log" 2>/dev/null || true
}

cleanup() {
  local rc=$? end tmux_rc=0 kill_rc=0 tmux_bad=0 final_rc tmux_dir tmux_sock tmux_err tmux_said
  trap - EXIT
  if daemon_alive; then
    report >&2 || true
  fi
  if daemon_alive; then
    bounded 30 m stop --teardown >&2 || true
    end=$((SECONDS + 15))
    while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
    if daemon_alive; then
      # TERM, a bounded wait, then KILL, then the check that the daemon is gone.
      echo "secops3-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      end=$((SECONDS + 5))
      while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
      if daemon_alive; then
        kill -KILL "$daemon_pid" 2>/dev/null || true
      fi
      end=$((SECONDS + 3))
      while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
      if daemon_alive; then
        echo "secops3-transcript: the daemon (pid $daemon_pid) is still running after KILL" >&2
      fi
      rc=1
    fi
  fi
  if [[ -n "$tmux_server" ]]; then
    # A reachable server with no sessions returns 0 from list-sessions, and 1 is
    # any failure to connect, so a status of 1 alone does not prove the server is
    # gone, and the socket file, which tmux leaves behind, proves nothing either.
    # So kill-server always runs, and a second list-sessions then says what tmux
    # found. The server is gone only on status 1 with exactly "no server running
    # on <P>" (a refused connection) or "error connecting to <P> (No such file or
    # directory)" (no socket file), where <P> is this run's socket path. tmux
    # resolves TMUX_TMPDIR with realpath(), so <P> is built from the physical
    # path of $scratch/t. Any other text or status, or a timeout, fails the run
    # and prints what tmux said. A first check that found a server, or that did
    # not answer 1, fails the run as well.
    bounded 10 t -L "$tmux_server" list-sessions >/dev/null 2>&1 || tmux_rc=$?
    case "$tmux_rc" in
      1) ;;
      0) echo "secops3-transcript: the first check of tmux server $tmux_server answered with status 0, so a server was reachable; ending it" >&2 ;;
      124) echo "secops3-transcript: teardown timed out: the check of tmux server $tmux_server did not answer; ending it" >&2 ;;
      *) echo "secops3-transcript: the check of tmux server $tmux_server ended with status $tmux_rc; ending it" >&2 ;;
    esac
    bounded 10 t -L "$tmux_server" kill-server >/dev/null 2>&1 || kill_rc=$?
    tmux_dir=$(cd -P "$scratch/t" 2>/dev/null && pwd -P) || tmux_dir="$scratch/t"
    tmux_sock="$tmux_dir/tmux-$(id -u)/$tmux_server"
    tmux_err="$scratch/tmux-final.err"
    final_rc=0
    bounded 10 t -L "$tmux_server" list-sessions >/dev/null 2>"$tmux_err" || final_rc=$?
    tmux_said=$(cat "$tmux_err" 2>/dev/null || true)
    if ((final_rc != 1)) || [[ "$tmux_said" != "no server running on $tmux_sock" && "$tmux_said" != "error connecting to $tmux_sock (No such file or directory)" ]]; then
      tmux_bad=1
      echo "secops3-transcript: tmux server $tmux_server is not shown to be gone (status $final_rc); tmux said: $tmux_said" >&2
    fi
    if ((tmux_rc != 1)); then
      tmux_bad=1
    fi
    # The final check decides, and a kill-server status alone does not fail the
    # run: tmux returns 1 from kill-server when no server is there to end. The
    # status is named only when the run fails for a tmux reason, so the log
    # carries the cause.
    if ((tmux_bad != 0)); then
      if ((kill_rc != 0)); then
        echo "secops3-transcript: kill-server of tmux server $tmux_server failed with status $kill_rc" >&2
      fi
      rc=1
    fi
  fi
  if ((rc == 0)); then
    echo "secops3-transcript: clean teardown; scratch left at $scratch" >&2
  else
    echo "secops3-transcript: failed; logs are under $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

# Preflight: show what this run will talk to before anything changes state.
tmux_server=$(bounded 10 m config tmux-server) || die "cannot read the tmux server name"
[[ -n "$tmux_server" ]] || die "the tmux server name is empty"
[[ "$sock" == "$scratch"/* ]] || die "the socket $sock is not under $scratch"
[[ ! -e "$sock" ]] || die "the socket $sock already exists"
echo "secops3-transcript: socket $sock" >&2
echo "secops3-transcript: tmux server $tmux_server under $scratch/t" >&2

(cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" daemon --socket "$sock") \
  >"$scratch/daemon.out" 2>&1 &
daemon_pid=$!

end=$((SECONDS + 30))
until bounded 5 m reap >/dev/null 2>&1; do
  daemon_alive || die "the daemon exited; see $scratch/daemon.out"
  ((SECONDS < end)) || die "the daemon did not answer within 30s; see $scratch/daemon.out"
  sleep 0.3
done

out="$scratch/transcript.txt"

echo "secops3-transcript: running the reel" >&2
{
  work_out=$(shown 60 work examples/secops.toml | sed "s# (socket .*)\$##") || die "marvel work failed"
  printf '%s\n' "${work_out//"$sock"/<scratch-socket>}"
  shown_driver 120 3 | sed "s# (socket .*)\$##" || die "the reel driver failed"
  shown 30 capture secops/incident-response-commander-g1-0 -S 0 -E 1 || die "marvel capture failed"
  shown 30 events --kind session.deleted | sed -E 's/^[0-9]{2}:[0-9]{2}:[0-9]{2}/<time>/' || die "marvel events failed"
  cat "$log"
} >"$out"

# The transcript is written only if the log holds the ten hops, in order.
expected=10
[[ "$(grep -c '^\[[a-z-]*/[a-z-]*\] ' "$log")" == "$expected" ]] || die "the handoff log does not hold $expected hop lines"

# A path on the recording host would slip past a label.
if grep -q -F "$scratch" "$out"; then
  grep -n -F "$scratch" "$out" >&2 || true
  die "the transcript still shows a path on the recording host"
fi

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/secops3.txt"
echo "secops3-transcript: wrote the transcript to docs/media" >&2
