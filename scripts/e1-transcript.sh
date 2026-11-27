#!/usr/bin/env bash
# Write docs/media/e1.txt: the E1 beats run against a scratch marvel daemon,
# each as a "$ command" line followed by what it printed. The commands are the
# ones docs/media/e1.tape shows; cmd/marvel/e1_tape_test.go holds the two
# together.
#
#   just build && scripts/e1-transcript.sh
#
# The script starts a real daemon and real sessions on marvel-simulator, so it
# needs tmux and no model login. Everything it starts lives under a fresh
# directory in /tmp: its own HOME, daemon socket and tmux servers. It refuses
# to run with a MARVEL_ variable set, passes --socket on every call, and ends
# what it started on the way out. Run it on a scratch host, or under whatever
# isolation the host's rules require. Two settings serve a sandboxed run:
# E1_SCRATCH_PARENT moves the scratch directory under a path the sandbox
# allows, and E1_PATH_PREPEND puts a directory in front of the sessions' PATH.
set -euo pipefail

die() {
  echo "e1-transcript: $*" >&2
  exit 1
}

if env | grep -q '^MARVEL_'; then
  die "unset every MARVEL_ variable first: a recording must not reach another daemon"
fi

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
for b in marvel marvel-simulator; do
  [[ -x "$repo/bin/$b" ]] || die "bin/$b is missing; run: just build"
done
tmux_bin=$(command -v tmux) || die "tmux is not on PATH"

# A short root keeps the unix socket paths under the 104 character limit.
scratch=$(mktemp -d "${E1_SCRATCH_PARENT:-/tmp}/e1.XXXXXX")
mkdir -p "$scratch/h" "$scratch/t" "$scratch/tmp" "$scratch/bin" "$scratch/w"
cp "$repo/bin/marvel" "$repo/bin/marvel-simulator" "$scratch/bin/"
cp "$repo/examples/tour.toml" "$scratch/w/tour.toml"
sock="$scratch/h/.marvel/run/marvel.sock"
mkdir -p "$(dirname "$sock")"
chmod 700 "$scratch/h/.marvel" "$(dirname "$sock")"

clean_env=(env -i
  "HOME=$scratch/h"
  "TMPDIR=$scratch/tmp"
  "TMUX_TMPDIR=$scratch/t"
  "LANG=${LANG:-C}"
  "TERM=xterm-256color"
  "PATH=$scratch/bin:${E1_PATH_PREPEND:+$E1_PATH_PREPEND:}$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin")

watch_server="e1-watch-$$"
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
      echo "e1-transcript: no answer within ${limit}s: $*" >&2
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

cleanup() {
  local rc=$? end
  trap - EXIT
  t -L "$watch_server" kill-server >/dev/null 2>&1 || true
  if daemon_alive; then
    bounded 30 m stop --teardown >&2 || true
    end=$((SECONDS + 15))
    while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
    if daemon_alive; then
      echo "e1-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      rc=1
    fi
  fi
  if [[ -n "$tmux_server" ]] && t -L "$tmux_server" list-sessions >/dev/null 2>&1; then
    echo "e1-transcript: tmux server $tmux_server still had sessions; ending it" >&2
    t -L "$tmux_server" kill-server >/dev/null 2>&1 || true
    rc=1
  fi
  if ((rc == 0)); then
    echo "e1-transcript: clean teardown; scratch left at $scratch" >&2
  else
    echo "e1-transcript: failed; logs are under $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

# Preflight: show what this run will talk to before anything changes state.
tmux_server=$(bounded 10 m config tmux-server) || die "cannot read the tmux server name"
[[ -n "$tmux_server" ]] || die "the tmux server name is empty"
[[ "$sock" == "$scratch"/* ]] || die "the socket $sock is not under $scratch"
[[ ! -e "$sock" ]] || die "the socket $sock already exists"
echo "e1-transcript: socket $sock" >&2
echo "e1-transcript: tmux server $tmux_server under $scratch/t" >&2

(cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" daemon --socket "$sock") \
  >"$scratch/daemon.out" 2>&1 &
daemon_pid=$!

end=$((SECONDS + 30))
until bounded 5 m get sessions >/dev/null 2>&1; do
  daemon_alive || die "the daemon exited; see $scratch/daemon.out"
  ((SECONDS < end)) || die "the daemon did not answer within 30s; see $scratch/daemon.out"
  sleep 0.3
done

bounded 30 m work tour.toml >&2
end=$((SECONDS + 60))
until (($(bounded 5 m get sessions --columns name,state | grep -c ' running') >= 4)); do
  ((SECONDS < end)) || die "the tour team did not reach 4 running sessions within 60s"
  sleep 1
done
sleep 8 # let heartbeats fill the health and context columns

out="$scratch/e1.txt"

# beat prints one "$ marvel ..." line and what the command printed.
beat() {
  printf '$ marvel %s\n' "$*"
  bounded 30 m "$@"
}

{
  echo "# get sessions"
  beat get sessions
  echo

  # -w redraws until it is told to quit, so one frame is read from a scratch
  # tmux pane.
  echo "# watch"
  echo '$ marvel get sessions -w'
  watch_cmd=$(printf '%q ' "${clean_env[@]}" "$scratch/bin/marvel" --socket "$sock" get sessions -w)
  t -L "$watch_server" -f /dev/null new-session -d -s watch -x 160 -y 30 -c "$scratch/w" "$watch_cmd"
  sleep 4
  t -L "$watch_server" capture-pane -t watch -p |
    awk '{ line[NR] = $0 } /[^ ]/ { last = NR } END { for (i = 1; i <= last; i++) print line[i] }'
  t -L "$watch_server" send-keys -t watch q
  echo

  echo "# run"
  beat run marvel-simulator
  sleep 4
  echo

  echo "# attach"
  beat get sessions --columns name,desk
  desk=$(bounded 10 m get sessions --columns name,desk | awk '/^run-/ && d == "" {d = $2} END {print d}')
  [[ "$desk" =~ ^%?[0-9]+$ ]] || die "no desk for the run- session, got '$desk'"
  beat attach --print "${desk#%}"
} >"$out"

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/e1.txt"
echo "e1-transcript: wrote docs/media/e1.txt" >&2
