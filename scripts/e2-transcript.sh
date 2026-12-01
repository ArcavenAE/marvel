#!/usr/bin/env bash
# Write docs/media/e2.txt: the E2 beats run against a scratch marvel daemon,
# each as a "$ command" line followed by what it printed. The commands are the
# ones docs/media/e2.tape shows; cmd/marvel/e2_tape_test.go holds the two
# together.
#
#   just build && scripts/e2-transcript.sh
#
# The script starts a real daemon and real sessions on marvel-simulator, so it
# needs tmux and no model login. Everything it starts lives under a fresh
# directory in /tmp: its own HOME, daemon socket and tmux servers. It refuses
# to run with a MARVEL_ variable set, passes --socket on every call, and ends
# what it started on the way out. Run it on a scratch host, or under whatever
# isolation the host's rules require. Two settings serve a sandboxed run:
# E2_SCRATCH_PARENT moves the scratch directory under a path the sandbox
# allows, and E2_PATH_PREPEND puts a directory in front of the sessions' PATH.
#
# The transcript is written only if the three sessions read running, healthy or
# alive, at both listings, and the killed worker is gone from the second. Before teardown the
# daemon's events and its lines about panes go to stderr; a failed run adds the
# unfinished transcript and one extra simulator run, to show how it behaves in a
# pane. Lines naming a token are left out.
set -euo pipefail

die() {
  echo "e2-transcript: $*" >&2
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
scratch=$(mktemp -d "${E2_SCRATCH_PARENT:-/tmp}/e2.XXXXXX")
mkdir -p "$scratch/h" "$scratch/t" "$scratch/tmp" "$scratch/bin" "$scratch/w"
cp "$repo/bin/marvel" "$repo/bin/marvel-simulator" "$scratch/bin/"
cp "$repo/examples/e2.toml" "$scratch/w/e2.toml"
sock="$scratch/h/.marvel/run/marvel.sock"
mkdir -p "$(dirname "$sock")"
chmod 700 "$scratch/h/.marvel" "$(dirname "$sock")"

clean_env=(env -i
  "HOME=$scratch/h"
  "TMPDIR=$scratch/tmp"
  "TMUX_TMPDIR=$scratch/t"
  "LANG=${LANG:-C}"
  "TERM=xterm-256color"
  "PATH=$scratch/bin:${E2_PATH_PREPEND:+$E2_PATH_PREPEND:}$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin")

watch_server="e2-watch-$$"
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
      echo "e2-transcript: no answer within ${limit}s: $*" >&2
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
  echo "e2-transcript: marvel events:"
  bounded 15 m events -n 200 2>&1 | no_token
  echo "e2-transcript: daemon lines about panes:"
  grep -E -i 'pane|crash|backoff' "$scratch/daemon.out" | no_token | tail -n 100
}

# probe_simulator runs one more simulator, with a worker's flags, in a pane
# that stays after exit. marvel closes a worker pane when its command ends, so the
# daemon cannot say how the simulator ended.
probe_simulator() {
  local cmd
  cmd=$(printf '%q ' "${clean_env[@]}" "$scratch/bin/marvel-simulator" --tick 1000 \
    --name probe --workspace demo --team crew --role worker --socket "$sock")
  echo "e2-transcript: simulator probe, 6 seconds:"
  t -L "$watch_server" -f /dev/null new-session -d -s probe -x 160 -y 40 -c "$scratch/w" "sleep 1; exec $cmd"
  t -L "$watch_server" set-option -w -t probe remain-on-exit on
  sleep 6
  t -L "$watch_server" list-panes -t probe -F 'pane dead=#{pane_dead} status=#{pane_dead_status} signal=#{pane_dead_signal}'
  t -L "$watch_server" capture-pane -t probe -p -S - | no_token
}

cleanup() {
  local rc=$? end
  trap - EXIT
  if daemon_alive; then
    report >&2 || true
    if ((rc != 0)); then
      probe_simulator >&2 || true
    fi
  fi
  if ((rc != 0)) && [[ -s "$scratch/e2.txt" ]]; then
    echo "e2-transcript: the unfinished transcript, not written to docs/media:" >&2
    no_token <"$scratch/e2.txt" >&2
  fi
  t -L "$watch_server" kill-server >/dev/null 2>&1 || true
  if daemon_alive; then
    bounded 30 m stop --teardown >&2 || true
    end=$((SECONDS + 15))
    while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
    if daemon_alive; then
      echo "e2-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      rc=1
    fi
  fi
  if [[ -n "$tmux_server" ]] && t -L "$tmux_server" list-sessions >/dev/null 2>&1; then
    echo "e2-transcript: tmux server $tmux_server still had sessions; ending it" >&2
    t -L "$tmux_server" kill-server >/dev/null 2>&1 || true
    rc=1
  fi
  if ((rc == 0)); then
    echo "e2-transcript: clean teardown; scratch left at $scratch" >&2
  else
    echo "e2-transcript: failed; logs are under $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

# Preflight: show what this run will talk to before anything changes state.
tmux_server=$(bounded 10 m config tmux-server) || die "cannot read the tmux server name"
[[ -n "$tmux_server" ]] || die "the tmux server name is empty"
[[ "$sock" == "$scratch"/* ]] || die "the socket $sock is not under $scratch"
[[ ! -e "$sock" ]] || die "the socket $sock already exists"
echo "e2-transcript: socket $sock" >&2
echo "e2-transcript: tmux server $tmux_server under $scratch/t" >&2

(cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" daemon --socket "$sock") \
  >"$scratch/daemon.out" 2>&1 &
daemon_pid=$!

end=$((SECONDS + 30))
until bounded 5 m reap >/dev/null 2>&1; do
  daemon_alive || die "the daemon exited; see $scratch/daemon.out"
  ((SECONDS < end)) || die "the daemon did not answer within 30s; see $scratch/daemon.out"
  sleep 0.3
done

echo "e2-transcript: bringing the team up" >&2
work_out=$(bounded 30 m work e2.toml) || die "marvel work failed"
end=$((SECONDS + 60))
names=""
until (($(printf '%s' "$names" | wc -w) == 3)); do
  ((SECONDS < end)) || die "the team did not reach 3 running sessions within 60s"
  sleep 1
  names=$(bounded 5 m get sessions --columns name,state |
    awk '$1 ~ /^crew-/ && $2 == "running" { printf "%s ", $1 }')
done
sleep 8 # let heartbeats fill the health column

out="$scratch/e2.txt"
scribe="away/crew-scribe-g1-0"
worker="away/crew-worker-g1-0"

# listing runs get sessions and fails the run unless it reads three running
# sessions, each healthy or alive, and $1 is "has" or "lacks" the killed worker.
listing() {
  local text
  text=$(bounded 30 m get sessions)
  printf '%s\n' "$text"
  printf '%s\n' "$text" | awk -v mode="$1" '
    $1 == "away" {
      n++
      if ($0 !~ / running /) bad = 1
      if ($0 !~ / (healthy|alive) /) bad = 1
      if ($0 ~ /crew-worker-g1-0/) old = 1
    }
    END { exit (n == 3 && !bad && ((mode == "has" && old) || (mode == "lacks" && !old))) ? 0 : 1 }
  ' || die "the listing does not read three running sessions that $1 crew-worker-g1-0"
}

{
  echo "# work"
  echo '$ marvel work examples/e2.toml'
  printf '%s\n' "${work_out//"$sock"/<scratch-socket>}"
  echo
  echo "# sessions, team up"
  echo '$ marvel get sessions'
  listing has
  echo

  echo "# kill a worker"
  printf '$ marvel kill %s\n' "$worker"
  bounded 30 m kill "$worker" | sed "s# (socket .*)\$##"
  end=$((SECONDS + 60))
  while :; do
    rows=$(bounded 5 m get sessions --columns name,state) || rows=""
    running=$(printf '%s\n' "$rows" | awk '$1 ~ /^crew-/ && $2 == "running"' | wc -l)
    if ((running == 3)) && [[ $rows != *crew-worker-g1-0* ]]; then
      break
    fi
    ((SECONDS < end)) || die "the team did not replace the killed worker within 60s"
    sleep 1
  done
  sleep 8 # let the replacement report its first heartbeat
  echo

  echo "# sessions, worker replaced"
  echo '$ marvel get sessions'
  listing lacks
  echo

  echo "# read the scribe"
  printf '$ marvel capture %s\n' "$scribe"
  bounded 30 m capture "$scribe" | awk '{ line[NR] = $0 } /[^ ]/ { last = NR } END { for (i = 1; i <= last; i++) print line[i] }'
  echo

  echo "# type into the scribe"
  printf "\$ marvel inject %s 'back from lunch' --key Enter\n" "$scribe"
  bounded 30 m inject "$scribe" 'back from lunch' --key Enter | sed "s# (socket .*)\$##"
  sleep 2
  echo

  echo "# read the scribe again"
  printf '$ marvel capture %s\n' "$scribe"
  bounded 30 m capture "$scribe" | awk '{ line[NR] = $0 } /[^ ]/ { last = NR } END { for (i = 1; i <= last; i++) print line[i] }'
} >"$out"

# A truncated or new path in some listing would slip past a label.
if grep -q -F "${scratch%/*}/" "$out"; then
  die "the transcript still shows a path on the recording host"
fi
grep -q 'back from lunch' <(awk '/read the scribe again/ {f=1} f' "$out") || die "the scribe's pane does not show the typed text"

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/e2.txt"
echo "e2-transcript: wrote docs/media/e2.txt" >&2
