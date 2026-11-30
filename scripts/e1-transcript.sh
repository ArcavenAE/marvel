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
#
# The transcript is written only if the four tour sessions read running at every
# listing, healthy or alive where the listing shows health. The scratch socket
# path in the watch header is written as <scratch-socket>. Before teardown the
# daemon's events and its lines about panes go to stderr; a failed run adds the
# unfinished transcript and one extra simulator run, to show how it behaves in a
# pane. Lines naming a token are left out.
set -euo pipefail

die() {
  echo "e1-transcript: $*" >&2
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

# all_up fails the run unless the listing in $2 has each tour session on a row
# reading running, and no other tour row. With a third argument of "health" each
# row must also read healthy or alive.
all_up() {
  printf '%s\n' "$2" | awk -v want="$tour_names" -v health="${3:-}" '
    BEGIN { n = split(want, w, " "); for (i = 1; i <= n; i++) need[w[i]] = 1 }
    {
      name = ""
      up = 0
      well = (health == "")
      for (i = 1; i <= NF; i++) {
        if ($i ~ /^crew-/) name = $i
        if ($i == "running") up = 1
        if ($i == "healthy" || $i == "alive") well = 1
      }
      if (name == "") next
      if ((name in need) && up && well) { seen[name] = 1; next }
      bad = 1
      print "e1-transcript: not up: " $0 > "/dev/stderr"
    }
    END {
      for (k in need) if (!(k in seen)) { bad = 1; print "e1-transcript: no running row for " k > "/dev/stderr" }
      exit bad
    }' || die "$1: the four tour sessions do not all read running"
}

no_token() {
  grep -v -i token || true
}

# report prints what the scratch daemon saw, while it can still be asked.
report() {
  echo "e1-transcript: marvel events:"
  bounded 15 m events -n 200 2>&1 | no_token
  echo "e1-transcript: daemon lines about panes:"
  grep -E -i 'pane|crash|backoff' "$scratch/daemon.out" | no_token | tail -n 100
}

# probe_simulator runs one more simulator, with a tour worker's flags, in a pane
# that stays after exit. marvel closes a tour pane when its command ends, so the
# daemon cannot say how the simulator ended.
probe_simulator() {
  local cmd
  cmd=$(printf '%q ' "${clean_env[@]}" "$scratch/bin/marvel-simulator" --tick 1000 \
    --name probe --workspace demo --team crew --role worker --socket "$sock")
  echo "e1-transcript: simulator probe, 6 seconds:"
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
  if ((rc != 0)) && [[ -s "$scratch/e1.txt" ]]; then
    echo "e1-transcript: the unfinished transcript, not written to docs/media:" >&2
    no_token <"$scratch/e1.txt" >&2
  fi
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
tour_names=""
until (($(printf '%s' "$tour_names" | wc -w) == 4)); do
  ((SECONDS < end)) || die "the tour team did not reach 4 running sessions within 60s"
  sleep 1
  tour_names=$(bounded 5 m get sessions --columns name,state |
    awk '$1 ~ /^crew-/ && $2 == "running" { printf "%s ", $1 }')
done
sleep 8 # let heartbeats fill the health and context columns
state=$(bounded 10 m get sessions --columns name,state)
all_up "after the warm-up" "$state"

out="$scratch/e1.txt"
socket_label='<scratch-socket>'

# beat prints one "$ marvel ..." line and what the command printed.
beat() {
  printf '$ marvel %s\n' "$*"
  bounded 30 m "$@"
}

{
  echo "# get sessions"
  listing=$(beat get sessions)
  printf '%s\n' "$listing"
  all_up "get sessions" "$listing" health
  echo

  # -w redraws until it is told to quit, so one frame is read from a scratch
  # tmux pane.
  echo "# watch"
  echo '$ marvel get sessions -w'
  watch_cmd=$(printf '%q ' "${clean_env[@]}" "$scratch/bin/marvel" --socket "$sock" get sessions -w)
  t -L "$watch_server" -f /dev/null new-session -d -s watch -x 160 -y 30 -c "$scratch/w" "$watch_cmd"
  sleep 4
  listing=$(t -L "$watch_server" capture-pane -t watch -p |
    awk '{ line[NR] = $0 } /[^ ]/ { last = NR } END { for (i = 1; i <= last; i++) print line[i] }')
  listing=${listing//"$sock"/$socket_label}
  printf '%s\n' "$listing"
  all_up "the watch frame" "$listing" health
  printf '%s\n' "$listing" | grep -E '^totals +4 sessions' >/dev/null ||
    die "the watch frame does not count 4 sessions"
  t -L "$watch_server" send-keys -t watch q
  echo

  echo "# run"
  beat run marvel-simulator
  sleep 4
  echo

  echo "# attach"
  # This listing has no state column, so state is read on both sides of it.
  state=$(bounded 10 m get sessions --columns name,state)
  all_up "before the desk listing" "$state"
  beat get sessions --columns name,desk
  desk=$(bounded 10 m get sessions --columns name,desk | awk '/^run-/ && d == "" {d = $2} END {print d}')
  [[ "$desk" =~ ^%?[0-9]+$ ]] || die "no desk for the run- session, got '$desk'"
  beat attach --print "${desk#%}"
  state=$(bounded 10 m get sessions --columns name,state)
  all_up "after the last beat" "$state"
} >"$out"

# A truncated or new path in some listing would slip past the label above.
if grep -q -F "${scratch%/*}/" "$out"; then
  die "the transcript still shows a path on the recording host"
fi

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/e1.txt"
echo "e1-transcript: wrote docs/media/e1.txt" >&2
