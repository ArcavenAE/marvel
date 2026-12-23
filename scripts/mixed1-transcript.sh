#!/usr/bin/env bash
# Write docs/media/mixed1.txt: the mixed-team beats run against a scratch marvel
# daemon, each as a "$ command" line followed by what it printed. The commands
# are the ones docs/media/mixed1.tape shows; cmd/marvel/mixed1_tape_test.go
# holds the two together. The harnesses are SIMULATED: the manifest is
# examples/mixed-team.toml after scripts/mixed1-swap.sh.
#
#   just build && scripts/mixed1-transcript.sh
#
# The script starts a real daemon and two sessions on marvel-simulator, so it
# needs tmux and no model login. Everything it starts lives under a fresh
# directory in /tmp: its own HOME, daemon socket and tmux servers. It refuses
# to run with a MARVEL_ variable set, passes --socket on every call, and ends
# what it started on the way out. MIXED1_SCRATCH_PARENT moves the scratch
# directory, and MIXED1_PATH_PREPEND puts a directory in front of the seats'
# PATH, for a sandboxed run.
set -euo pipefail

die() {
  echo "mixed1-transcript: $*" >&2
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
scratch=$(mktemp -d "${MIXED1_SCRATCH_PARENT:-/tmp}/m1.XXXXXX")
mkdir -p "$scratch/h" "$scratch/t" "$scratch/tmp" "$scratch/bin" "$scratch/w"
cp "$repo/bin/marvel" "$repo/bin/marvel-simulator" "$scratch/bin/"
mkdir -p "$scratch/w/examples"
cp "$repo/examples/mixed-team.toml" "$scratch/w/examples/mixed-team.toml"
"$repo/scripts/mixed1-swap.sh" "$repo/examples/mixed-team.toml" "$scratch/w/mixed-team.toml"
sock="$scratch/h/.marvel/run/marvel.sock"
mkdir -p "$(dirname "$sock")"
chmod 700 "$scratch/h/.marvel" "$(dirname "$sock")"

clean_env=(env -i
  "HOME=$scratch/h"
  "TMPDIR=$scratch/tmp"
  "TMUX_TMPDIR=$scratch/t"
  "LANG=${LANG:-C}"
  "TERM=xterm-256color"
  "PATH=$scratch/bin:${MIXED1_PATH_PREPEND:+$MIXED1_PATH_PREPEND:}$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin")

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
      echo "mixed1-transcript: no answer within ${limit}s: $*" >&2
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

daemon_alive() {
  [[ -n "$daemon_pid" ]] && kill -0 "$daemon_pid" 2>/dev/null
}

no_token() {
  grep -v -i token || true
}

# report prints what the scratch daemon saw, while it can still be asked.
report() {
  echo "mixed1-transcript: marvel events:"
  bounded 15 m events -n 200 2>&1 | no_token
  echo "mixed1-transcript: daemon lines about panes:"
  grep -E -i 'pane|crash|backoff' "$scratch/daemon.out" | no_token | tail -n 100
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
      echo "mixed1-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      end=$((SECONDS + 5))
      while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
      if daemon_alive; then
        kill -KILL "$daemon_pid" 2>/dev/null || true
      fi
      end=$((SECONDS + 3))
      while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
      if daemon_alive; then
        echo "mixed1-transcript: the daemon (pid $daemon_pid) is still running after KILL" >&2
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
      0) echo "mixed1-transcript: the first check of tmux server $tmux_server answered with status 0, so a server was reachable; ending it" >&2 ;;
      124) echo "mixed1-transcript: teardown timed out: the check of tmux server $tmux_server did not answer; ending it" >&2 ;;
      *) echo "mixed1-transcript: the check of tmux server $tmux_server ended with status $tmux_rc; ending it" >&2 ;;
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
      echo "mixed1-transcript: tmux server $tmux_server is not shown to be gone (status $final_rc); tmux said: $tmux_said" >&2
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
        echo "mixed1-transcript: kill-server of tmux server $tmux_server failed with status $kill_rc" >&2
      fi
      rc=1
    fi
  fi
  if ((rc == 0)); then
    echo "mixed1-transcript: clean teardown; scratch left at $scratch" >&2
  else
    echo "mixed1-transcript: failed; logs are under $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

# Preflight: show what this run will talk to before anything changes state.
tmux_server=$(bounded 10 m config tmux-server) || die "cannot read the tmux server name"
[[ -n "$tmux_server" ]] || die "the tmux server name is empty"
[[ "$sock" == "$scratch"/* ]] || die "the socket $sock is not under $scratch"
[[ ! -e "$sock" ]] || die "the socket $sock already exists"
echo "mixed1-transcript: socket $sock" >&2
echo "mixed1-transcript: tmux server $tmux_server under $scratch/t" >&2

(cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" daemon --socket "$sock") \
  >"$scratch/daemon.out" 2>&1 &
daemon_pid=$!

end=$((SECONDS + 30))
until bounded 5 m reap >/dev/null 2>&1; do
  daemon_alive || die "the daemon exited; see $scratch/daemon.out"
  ((SECONDS < end)) || die "the daemon did not answer within 30s; see $scratch/daemon.out"
  sleep 0.3
done

sup="mixed/crew-supervisor-g1-0"
seat="mixed/crew-opencode-g1-0"
out="$scratch/mixed1.txt"

# show prints a command exactly as the tape types it.
show() {
  printf '$ %s\n' "$1"
}

trim() {
  awk '{ line[NR] = $0 } /[^ ]/ { last = NR } END { for (i = 1; i <= last; i++) print line[i] }'
}

# listing fails the run unless it reads both seats running.
listing() {
  local text end=$((SECONDS + 60))
  until
    text=$(bounded 30 m get sessions --columns name,role,state,age)
    (($(printf '%s\n' "$text" | awk '$1 ~ /^crew-/ && / running /' | wc -l) == 2))
  do
    ((SECONDS < end)) || die "the team does not read two running seats: $text"
    sleep 1
  done
  show 'marvel get sessions --columns name,role,state,age'
  printf '%s\n' "$text"
}

# ask types a task into a seat, then reads the pane until it shows the task
# was received.
ask() {
  local key=$1 task=$2 end pane
  show "marvel inject $key \"$task\" -e"
  bounded 30 m inject "$key" "$task" -e | sed "s# (socket .*)\$##"
  end=$((SECONDS + 30))
  until
    pane=$(bounded 30 m capture "$key")
    [[ $pane == *"[agent ${key#*/}] received: $task"* ]]
  do
    ((SECONDS < end)) || die "$key did not print the task it was sent"
    sleep 0.5
  done
  echo
  show "marvel capture $key"
  printf '%s\n' "$pane" | trim
}

echo "mixed1-transcript: bringing the team up" >&2
{
  banner="SIMULATED: each seat is marvel-simulator; no model answers, CTX% is made up"
  show "echo \"$banner\""
  echo "$banner"
  echo
  show "grep 'command =' examples/mixed-team.toml"
  (cd "$scratch/w" && grep 'command =' examples/mixed-team.toml)
  echo
  show 'marvel work $MIXED/mixed-team.toml'
  work_out=$(bounded 30 m work mixed-team.toml) || die "marvel work failed"
  printf '%s\n' "${work_out//"$sock"/<scratch-socket>}"
  echo
  listing
  echo
  ask "$sup" "list the team"
  echo
  ask "$seat" "say ready"
  echo
  show "marvel kill $seat"
  bounded 30 m kill "$seat" | sed "s# (socket .*)\$##"
  sleep 8
  echo
  listing
  echo
  ask "$seat" "say again"
} >"$out"

# A truncated or new path in some listing would slip past a label.
if grep -q -F "${scratch%/*}/" "$out"; then
  die "the transcript still shows a path on the recording host"
fi

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/mixed1.txt"
echo "mixed1-transcript: wrote docs/media/mixed1.txt" >&2
