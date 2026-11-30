#!/usr/bin/env bash
# Write docs/media/m3.txt: the M3 beats run against a scratch marvel daemon,
# each as a "$ command" line followed by what it printed. The commands are the
# ones docs/media/m3.tape shows; cmd/marvel/m3_tape_test.go holds the two
# together.
#
#   just build && scripts/m3-transcript.sh
#
# The story: marvel capture reads a running agent's pane, marvel inject types
# into it, and tmux capture-pane and tmux send-keys do the same on the tmux
# server marvel started. The agent is the marvel simulator. It prints a line on
# each tick and does not read input, so a typed line shows in the pane and the
# agent does not answer it. It needs tmux and no model login.
#
# ThreeDoors is a directory this script makes in scratch and works from. It is
# never the checkout under ~/work and nothing is fetched.
#
# Everything the script starts lives under a fresh directory in /tmp: its own
# HOME, daemon socket and tmux server. It refuses to run with a MARVEL_ variable
# set, passes --socket on every call, and ends what it started on the way out.
# Run it on a scratch host, or under whatever isolation the host's rules
# require. Two settings serve a sandboxed run: M3_SCRATCH_PARENT moves the
# scratch directory under a path the sandbox allows, and M3_PATH_PREPEND puts a
# directory in front of the sessions' PATH.
#
# The recording stays short on purpose: the simulator prints a line with a
# non-ASCII dash once its context passes about 75 percent, and the script stops
# if that line or any non-ASCII byte reaches the transcript. The scratch socket
# path is written as <scratch-socket>.
set -euo pipefail

die() {
  echo "m3-transcript: $*" >&2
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
scratch=$(mktemp -d "${M3_SCRATCH_PARENT:-/tmp}/m3.XXXXXX")
mkdir -p "$scratch/h" "$scratch/t" "$scratch/tmp" "$scratch/bin" "$scratch/w/ThreeDoors"
cp "$repo/bin/marvel" "$repo/bin/marvel-simulator" "$scratch/bin/"
sock="$scratch/h/.marvel/run/marvel.sock"
mkdir -p "$(dirname "$sock")"
chmod 700 "$scratch/h/.marvel" "$(dirname "$sock")"

clean_env=(env -i
  "HOME=$scratch/h"
  "TMPDIR=$scratch/tmp"
  "TMUX_TMPDIR=$scratch/t"
  "LANG=${LANG:-C}"
  "TERM=xterm-256color"
  "PATH=$scratch/bin:${M3_PATH_PREPEND:+$M3_PATH_PREPEND:}$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin")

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
      echo "m3-transcript: no finish within ${limit}s: $*" >&2
      return 124
    fi
    sleep 0.2
  done
  wait "$pid"
}

# m replaces the shell that calls it, so that a stop by pid reaches marvel
# itself. Call it only through bounded, which gives it a shell of its own.
m() {
  cd "$scratch/w/ThreeDoors" && exec "${clean_env[@]}" "$scratch/bin/marvel" --socket "$sock" "$@"
}

t() {
  "${clean_env[@]}" "$tmux_bin" "$@"
}

daemon_alive() {
  [[ -n "$daemon_pid" ]] && kill -0 "$daemon_pid" 2>/dev/null
}

cleanup() {
  local rc=$? end
  trap - EXIT
  if daemon_alive; then
    echo "m3-transcript: marvel events:" >&2
    bounded 15 m events -n 100 >&2 2>&1 || true
    echo "m3-transcript: daemon lines about panes:" >&2
    grep -E -i 'pane|crash|backoff' "$scratch/daemon.out" | tail -n 50 >&2 || true
  fi
  if ((rc != 0)) && [[ -s "$scratch/m3.txt" ]]; then
    echo "m3-transcript: the unfinished transcript, not written to docs/media:" >&2
    cat "$scratch/m3.txt" >&2
  fi
  if daemon_alive; then
    bounded 30 m stop --teardown >&2 || true
    end=$((SECONDS + 15))
    while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
    if daemon_alive; then
      echo "m3-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      rc=1
    fi
  fi
  if [[ -n "$tmux_server" ]] && t -L "$tmux_server" list-sessions >/dev/null 2>&1; then
    echo "m3-transcript: tmux server $tmux_server still had sessions; ending it" >&2
    t -L "$tmux_server" kill-server >/dev/null 2>&1 || true
    rc=1
  fi
  if ((rc == 0)); then
    echo "m3-transcript: clean teardown; scratch left at $scratch" >&2
  else
    echo "m3-transcript: failed; logs are under $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

# Preflight: show what this run will talk to before anything changes state.
tmux_server=$(bounded 10 m config tmux-server) || die "cannot read the tmux server name"
[[ -n "$tmux_server" ]] || die "the tmux server name is empty"
[[ "$sock" == "$scratch"/* ]] || die "the socket $sock is not under $scratch"
[[ ! -e "$sock" ]] || die "the socket $sock already exists"
echo "m3-transcript: socket $sock" >&2
echo "m3-transcript: tmux server $tmux_server under $scratch/t" >&2

(cd "$scratch/w/ThreeDoors" && exec "${clean_env[@]}" "$scratch/bin/marvel" daemon --socket "$sock") \
  >"$scratch/daemon.out" 2>&1 &
daemon_pid=$!

end=$((SECONDS + 30))
until bounded 5 m get sessions >/dev/null 2>&1; do
  daemon_alive || die "the daemon exited; see $scratch/daemon.out"
  ((SECONDS < end)) || die "the daemon was not up within 30s; see $scratch/daemon.out"
  sleep 0.3
done

out="$scratch/m3.txt"
socket_label='<scratch-socket>'

# beat prints one "$ marvel ..." line and what the command printed, with the
# scratch socket path written as a label.
beat() {
  local text
  printf '$ marvel %s\n' "$*"
  text=$(bounded 30 m "$@")
  printf '%s\n' "${text//"$sock"/$socket_label}"
}

# pane_lines prints a pane as tmux reads it, without the blank lines below the
# last written line.
pane_lines() {
  awk '{ line[NR] = $0 } /[^ ]/ { last = NR } END { for (i = 1; i <= last; i++) print line[i] }'
}

prompt='note to self, ThreeDoors is a scratch fixture'
typed='typed straight into the pane'

{
  echo "# run"
  beat run marvel-simulator
  sleep 4
  echo

  echo "# list"
  listing=$(beat get sessions --columns name)
  printf '%s\n' "$listing"
  name=$(printf '%s\n' "$listing" | awk '/^run-/ {print $1; exit}')
  [[ -n "$name" ]] || die "no run- session in the listing"
  key="default/$name"
  state=$(bounded 10 m get sessions --columns name,state)
  printf '%s\n' "$state" | grep -E "^$name +running\$" >/dev/null || die "$name does not read running: $state"
  echo

  echo "# capture"
  echo "\$ marvel capture $key"
  bounded 15 m capture "$key" | pane_lines
  echo

  echo "# inject"
  echo "\$ marvel inject $key \"$prompt\" --enter"
  injected=$(bounded 15 m inject "$key" "$prompt" --enter)
  printf '%s\n' "${injected//"$sock"/$socket_label}"
  sleep 3
  echo
  echo "\$ marvel capture $key"
  bounded 15 m capture "$key" | pane_lines
  echo

  echo "# tmux"
  desk=$(bounded 10 m get sessions --columns name,desk | awk -v n="$name" '$1 == n {print $2; exit}')
  [[ "$desk" =~ ^%?[0-9]+$ ]] || die "no desk for $name, got '$desk'"
  pane="%${desk#%}"
  echo "\$ tmux -L $tmux_server capture-pane -p -t $pane"
  t -L "$tmux_server" capture-pane -p -t "$pane" | pane_lines
  echo
  echo "\$ tmux -L $tmux_server send-keys -t $pane -l \"$typed\""
  t -L "$tmux_server" send-keys -t "$pane" -l "$typed"
  sleep 1
  echo "\$ tmux -L $tmux_server capture-pane -p -t $pane"
  t -L "$tmux_server" capture-pane -p -t "$pane" | pane_lines
} >"$out"

# The recording must stay plain text and short of the simulator's compression
# line, and must show no path from the recording host.
if LC_ALL=C grep -q '[^[:print:][:space:]]' "$out"; then
  die "the transcript holds a non-ASCII byte; the recording ran too long"
fi
if grep -q -F "${scratch%/*}/" "$out"; then
  die "the transcript still shows a path on the recording host"
fi
grep -q -F "$prompt" "$out" || die "the typed line never reached the transcript"

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/m3.txt"
echo "m3-transcript: wrote docs/media/m3.txt" >&2
