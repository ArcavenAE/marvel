#!/usr/bin/env bash
# Write docs/media/hero.txt: the hero beats run against a scratch marvel daemon,
# each as a "$ command" line followed by what it printed, with the session list
# the tape's watch view shows taken at three moments. The commands are the ones
# docs/media/hero.tape types; cmd/marvel/hero_tape_test.go holds the two
# together.
#
#   just build && scripts/hero-transcript.sh
#
# The script starts a real daemon and real sessions on marvel-simulator, so it
# needs tmux and no model login. Everything it starts lives under a fresh
# directory in /tmp: its own HOME, daemon socket and tmux servers. It refuses
# to run with a MARVEL_ variable set, passes --socket on every call, and ends
# what it started on the way out. The step headings and the blank lines are
# labels the script writes itself, and cmd/marvel/hero_script_r2_test.go holds
# the headings to the words of the tape's beats. Every other line of the
# transcript is a shown command line, printed from the arguments of a bounded
# marvel call, or that call's output; the script reads no committed transcript
# and holds no listing of its own. Two settings serve a sandboxed
# run: HERO_SCRATCH_PARENT moves the scratch directory under a path the sandbox
# allows, and HERO_PATH_PREPEND puts a directory in front of the sessions' PATH.
#
# The transcript is written only if the team reads four running sessions, a
# killed worker is replaced, and after the shift all four are generation 2.
set -euo pipefail

die() {
  echo "hero-transcript: $*" >&2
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
scratch=$(mktemp -d "${HERO_SCRATCH_PARENT:-/tmp}/hero.XXXXXX")
mkdir -p "$scratch/h" "$scratch/t" "$scratch/tmp" "$scratch/bin" "$scratch/w/examples"
cp "$repo/bin/marvel" "$repo/bin/marvel-simulator" "$scratch/bin/"
cp "$repo/examples/tour.toml" "$scratch/w/examples/tour.toml"
sock="$scratch/h/.marvel/run/marvel.sock"
mkdir -p "$(dirname "$sock")"
chmod 700 "$scratch/h/.marvel" "$(dirname "$sock")"

clean_env=(env -i
  "HOME=$scratch/h"
  "TMPDIR=$scratch/tmp"
  "TMUX_TMPDIR=$scratch/t"
  "LANG=${LANG:-C}"
  "TERM=xterm-256color"
  "PATH=$scratch/bin:${HERO_PATH_PREPEND:+$HERO_PATH_PREPEND:}$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin")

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
      echo "hero-transcript: no answer within ${limit}s: $*" >&2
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

# time_left prints the seconds a call may take before the deadline $1, less the
# 3 s bounded allows after its limit. It is at least 1, so a call started with
# less than 4 s left runs 1 s and then has the 3 s grace, and it can end about
# 4 s after the deadline. That is a bound, not a strict maximum: a call that
# ends on TERM was measured at 3.09 s past its limit.
time_left() {
  local left=$(($1 - SECONDS - 3))
  ((left >= 1)) || left=1
  echo "$left"
}

# shown prints the command line the viewer sees, from the arguments it then
# runs under bounded, so a shown line cannot differ from the call that ran.
shown() {
  local limit=$1
  shift
  echo "\$ marvel $*"
  bounded "$limit" m "$@"
}

daemon_alive() {
  [[ -n "$daemon_pid" ]] && kill -0 "$daemon_pid" 2>/dev/null
}

no_token() {
  grep -v -i token || true
}

# report prints what the scratch daemon saw, while it can still be asked.
report() {
  echo "hero-transcript: marvel events:"
  bounded 15 m events -n 200 2>&1 | no_token
  echo "hero-transcript: daemon lines about panes:"
  grep -E -i 'pane|crash|backoff' "$scratch/daemon.out" | no_token | tail -n 100
}

cleanup() {
  local rc=$? end tmux_rc=0 kill_rc=0 tmux_bad=0 final_rc tmux_dir tmux_sock tmux_err tmux_said
  trap - EXIT
  if daemon_alive; then
    report >&2 || true
  fi
  if ((rc != 0)) && [[ -s "$scratch/transcript.txt" ]]; then
    echo "hero-transcript: the unfinished transcript, not written to docs/media:" >&2
    no_token <"$scratch/transcript.txt" >&2
  fi
  if daemon_alive; then
    bounded 30 m stop --teardown >&2 || true
    end=$((SECONDS + 15))
    while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
    if daemon_alive; then
      # TERM, a bounded wait, KILL, and a bounded poll as the confirm. A wait on
      # the pid has no bound, so the confirm polls kill -0 with a deadline.
      echo "hero-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      end=$((SECONDS + 5))
      while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
      if daemon_alive; then
        kill -KILL "$daemon_pid" 2>/dev/null || true
        end=$((SECONDS + 3))
        while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
        if daemon_alive; then
          echo "hero-transcript: the daemon (pid $daemon_pid) is still running after KILL" >&2
        fi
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
      0) echo "hero-transcript: the first check of tmux server $tmux_server answered with status 0, so a server was reachable; ending it" >&2 ;;
      124) echo "hero-transcript: teardown timed out: the check of tmux server $tmux_server did not answer; ending it" >&2 ;;
      *) echo "hero-transcript: the check of tmux server $tmux_server ended with status $tmux_rc; ending it" >&2 ;;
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
      echo "hero-transcript: tmux server $tmux_server is not shown to be gone (status $final_rc); tmux said: $tmux_said" >&2
      rc=1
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
        echo "hero-transcript: kill-server of tmux server $tmux_server failed with status $kill_rc" >&2
      fi
      rc=1
    fi
  fi
  if ((rc == 0)); then
    echo "hero-transcript: clean teardown; scratch left at $scratch" >&2
  else
    echo "hero-transcript: failed; logs are under $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

# Preflight: show what this run will talk to before anything changes state.
tmux_server=$(bounded 10 m config tmux-server) || die "cannot read the tmux server name"
[[ -n "$tmux_server" ]] || die "the tmux server name is empty"
[[ "$sock" == "$scratch"/* ]] || die "the socket $sock is not under $scratch"
[[ ! -e "$sock" ]] || die "the socket $sock already exists"
echo "hero-transcript: socket $sock" >&2
echo "hero-transcript: tmux server $tmux_server under $scratch/t" >&2

(cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" daemon --socket "$sock") \
  >"$scratch/daemon.out" 2>&1 &
daemon_pid=$!

end=$((SECONDS + 30))
until bounded "$(time_left "$end")" m reap >/dev/null 2>&1; do
  daemon_alive || die "the daemon exited; see $scratch/daemon.out"
  ((SECONDS < end)) || die "the daemon did not answer within 30s; see $scratch/daemon.out"
  sleep 0.3
done

out="$scratch/transcript.txt"
killed="demo/crew-worker-g1-1"

# listing prints the session list of the tape's watch view and fails the run
# unless it reads four running sessions that match $1: "up" (all generation 1,
# holding the worker to be killed), "replaced" (all generation 1, without it) or
# "shifted" (all generation 2).
listing() {
  local text
  text=$(shown 30 get sessions --columns role,generation,name,state,health,context,age)
  printf '%s\n' "$text"
  printf '%s\n' "$text" | awk -v mode="$1" -v killed="${killed#demo/}" '
    $3 ~ /^crew-/ {
      n++
      if ($4 != "running") bad = 1
      if ($3 == killed) old = 1
      if (mode == "shifted" && $2 != "2") bad = 1
      if (mode != "shifted" && $2 != "1") bad = 1
    }
    END { exit (n == 4 && !bad && ((mode == "up" && old) || (mode == "replaced" && !old) || mode == "shifted")) ? 0 : 1 }
  ' || die "the listing does not read four running sessions that match the $1 step"
}

# wait_listing polls the listing quietly until it matches mode $1, within $2 s.
wait_listing() {
  local end=$((SECONDS + $2)) text
  while :; do
    text=$(bounded "$(time_left "$end")" m get sessions --columns role,generation,name,state) || text=""
    if printf '%s\n' "$text" | awk -v mode="$1" -v killed="${killed#demo/}" '
      $3 ~ /^crew-/ {
        n++
        if ($4 != "running") bad = 1
        if ($3 == killed) old = 1
        if (mode == "shifted" && $2 != "2") bad = 1
        if (mode != "shifted" && $2 != "1") bad = 1
      }
      END { exit (n == 4 && !bad && ((mode == "up" && old) || (mode == "replaced" && !old) || mode == "shifted")) ? 0 : 1 }
    '; then
      return 0
    fi
    ((SECONDS < end)) || die "the team did not reach the $1 step within $2 s"
    sleep 1
  done
}

echo "hero-transcript: bringing the team up" >&2
work_out=$(shown 30 work examples/tour.toml) || die "marvel work failed"
wait_listing up 60
sleep 8 # let heartbeats fill the health column

{
  echo "# declare the team and bring it up"
  printf '%s\n' "${work_out//"$sock"/<scratch-socket>}"
  echo

  echo "# the watch view, team up"
  listing up
  echo

  echo "# a worker dies, and the team replaces it"
  shown 30 kill demo/crew-worker-g1-1 | sed "s# (socket .*)\$##"
  wait_listing replaced 60
  sleep 8 # let the replacement report its first heartbeat
  echo

  echo "# the watch view, worker replaced"
  listing replaced
  echo

  echo "# the team shifts to a fresh generation"
  shown 60 shift demo/crew | sed "s# (socket .*)\$##"
  wait_listing shifted 120
  sleep 8 # let the new generation report its first heartbeat
  echo

  echo "# the watch view, after the shift"
  listing shifted
} >"$out"

# A truncated or new path in some listing would slip past a label.
if grep -q -F "${scratch%/*}/" "$out"; then
  die "the transcript still shows a path on the recording host"
fi

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/hero.txt"
echo "hero-transcript: wrote the transcript to docs/media" >&2
