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
# limit, so no step of the recording can hang.
bounded() {
  local limit=$1 pid end
  shift
  "$@" &
  pid=$!
  end=$((SECONDS + limit))
  while kill -0 "$pid" 2>/dev/null; do
    if ((SECONDS >= end)); then
      kill -TERM "$pid" 2>/dev/null || true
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

t() {
  "${clean_env[@]}" "$tmux_bin" "$@"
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
  local rc=$? end
  trap - EXIT
  if daemon_alive; then
    report >&2 || true
  fi
  if ((rc != 0)) && [[ -s "$scratch/mixed1.txt" ]]; then
    echo "mixed1-transcript: the unfinished transcript, not written to docs/media:" >&2
    no_token <"$scratch/mixed1.txt" >&2
  fi
  if daemon_alive; then
    bounded 30 m stop --teardown >&2 || true
    end=$((SECONDS + 15))
    while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
    if daemon_alive; then
      echo "mixed1-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      rc=1
    fi
  fi
  if [[ -n "$tmux_server" ]] && t -L "$tmux_server" list-sessions >/dev/null 2>&1; then
    echo "mixed1-transcript: tmux server $tmux_server still had sessions; ending it" >&2
    t -L "$tmux_server" kill-server >/dev/null 2>&1 || true
    rc=1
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
    text=$(bounded 30 m get sessions)
    (($(printf '%s\n' "$text" | awk '$1 == "mixed" && / running /' | wc -l) == 2))
  do
    ((SECONDS < end)) || die "the team does not read two running seats: $text"
    sleep 1
  done
  show 'marvel get sessions'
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
