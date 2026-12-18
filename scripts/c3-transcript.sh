#!/usr/bin/env bash
# Write docs/media/c3.txt: the C3 beats run against a scratch marvel daemon on a
# Mac, each as a "$ command" line followed by what it printed. The commands are
# the ones docs/media/c3.tape shows; cmd/marvel/c3_tape_test.go holds the two
# together.
#
#   just build && scripts/c3-transcript.sh
#
# The script starts a real daemon and one real /usr/bin/caffeinate session from
# examples/keepawake.toml (marvel runs it; this script never runs caffeinate),
# so it needs macOS, tmux and no model login. It reads the host's power
# assertions with pmset and asks it for nothing else. Everything it starts lives
# under a fresh directory: its own HOME, daemon socket and tmux server. It
# refuses to run with a MARVEL_ variable set, passes --socket on every call, and
# ends what it started on the way out. Run it on a scratch host or in CI.
# C3_SCRATCH_PARENT moves the scratch directory.
#
# What the transcript holds is what the run printed, with three changes so no
# detail of the recording host lands in a committed file: the scratch socket path
# is written as <scratch-socket>, an absolute path in pmset's output as <path>,
# and pmset's entries for processes other than caffeinate are counted, not shown.
# The transcript is written only if the keepawake session reads running in the
# first listing and every command printed something.
set -euo pipefail

die() {
  echo "c3-transcript: $*" >&2
  exit 1
}

if env | grep '^MARVEL_' >/dev/null; then
  die "unset every MARVEL_ variable first: a recording must not reach another daemon"
fi

[[ "$(uname -s)" == "Darwin" ]] || die "this recording needs macOS"

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
[[ -x "$repo/bin/marvel" ]] || die "bin/marvel is missing; run: just build"
tmux_bin=$(command -v tmux) || die "tmux is not on PATH"

# A short root keeps the unix socket path under the 104 character limit.
scratch=$(mktemp -d "${C3_SCRATCH_PARENT:-/tmp}/c3.XXXXXX")
mkdir -p "$scratch/h" "$scratch/t" "$scratch/tmp" "$scratch/bin" "$scratch/w/examples"
cp "$repo/bin/marvel" "$scratch/bin/"
cp "$repo/examples/keepawake.toml" "$scratch/w/examples/keepawake.toml"
sock="$scratch/h/.marvel/run/marvel.sock"
mkdir -p "$(dirname "$sock")"
chmod 700 "$scratch/h/.marvel" "$(dirname "$sock")"

clean_env=(env -i
  "HOME=$scratch/h"
  "TMPDIR=$scratch/tmp"
  "TMUX_TMPDIR=$scratch/t"
  "LANG=${LANG:-C}"
  "TERM=xterm-256color"
  "PATH=$scratch/bin:$(dirname "$tmux_bin"):/usr/bin:/bin:/usr/sbin:/sbin")

daemon_pid=""
tmux_server=""
key="host/keepawake-caffeinate-g1-0"
team="host/keepawake"
out="$scratch/c3.txt"

# m runs marvel in the scratch directory, against the scratch socket.
m() {
  (cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" --socket "$sock" "$@")
}

# mb is m without the subshell, for bounded alone: run in the background, the
# shell that "&" forks is the one exec replaces, so the pid bounded ends is
# marvel's own. Never call it in the foreground: its exec would replace the
# script. (m keeps its parentheses because the script calls it in the foreground.)
mb() {
  cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" --socket "$sock" "$@"
}

# bounded runs a command for at least the given number of seconds and returns
# 124 if it had to end it. It sends TERM within about 1.2s after the limit: the
# whole second SECONDS hides plus the 0.2s poll. SECONDS counts whole seconds,
# so the test is ">". The old ">=" test gave up as much as a second early
# (marvel#1689). Give it mb: a command with a subshell around its exec would
# leave marvel running when the TERM reached the subshell.
bounded() {
  local limit=$1 bounded_pid end
  shift
  "$@" &
  bounded_pid=$!
  end=$((SECONDS + limit))
  while kill -0 "$bounded_pid" 2>/dev/null; do
    if ((SECONDS > end)); then
      kill -TERM "$bounded_pid" 2>/dev/null || true
      wait "$bounded_pid" 2>/dev/null || true
      echo "c3-transcript: no answer within ${limit}s: $*" >&2
      return 124
    fi
    sleep 0.2
  done
  wait "$bounded_pid"
}

# t runs tmux with the scratch tmux directory.
t() {
  "${clean_env[@]}" "$tmux_bin" "$@"
}

daemon_alive() {
  [[ -n "$daemon_pid" ]] && kill -0 "$daemon_pid" 2>/dev/null
}

# redact keeps what the page can say and nothing of the host: the system-wide
# assertion counts, and the entries held by caffeinate, whoever started it. The
# entries of every other process (an app on a developer's Mac, for one) are
# counted and left out, as is the kernel section. An absolute path of two or more
# parts in what is kept is written as <path>.
redact() {
  awk -v owner=caffeinate '
    /^Listed by owning process:/ { print; listing = 1; next }
    /^Kernel Assertions:/ { listing = 0; kernel = 1; next }
    kernel { next }
    !listing { print; next }
    $1 == "pid" { keep = (index($2, "(" owner ")") > 0); if (!keep) others++ }
    keep { print }
    END { if (others > 0) printf "   (%d assertions held by other processes are not shown)\n", others }
  ' | sed -E 's#(^|[[:space:]=(])(/[A-Za-z0-9._@+-]+){2,}#\1<path>#g'
}

# show prints the "$ command" line of a beat.
show() {
  printf '$ %s\n' "$*"
}

# beat prints one "$ marvel ..." line and what the command printed, with the
# scratch socket path written as <scratch-socket>. The words are marvel and its
# arguments, as the tape types them.
beat() {
  local text
  show "$@"
  shift
  text=$(m "$@")
  printf '%s\n' "${text//"$sock"/<scratch-socket>}"
}

cleanup() {
  local rc=$? end
  trap - EXIT
  if daemon_alive; then
    # A suspended cluster is thawed first, so the teardown can reach its panes.
    m resume >/dev/null 2>&1 || true
    m stop --teardown >&2 || true
    end=$((SECONDS + 15))
    while daemon_alive && ((SECONDS < end)); do sleep 0.2; done
    if daemon_alive; then
      echo "c3-transcript: the daemon (pid $daemon_pid) did not stop; ending it by pid" >&2
      kill -TERM "$daemon_pid" 2>/dev/null || true
      rc=1
    fi
  fi
  if [[ -n "$tmux_server" ]] && t -L "$tmux_server" list-sessions >/dev/null 2>&1; then
    echo "c3-transcript: tmux server $tmux_server still had sessions after the teardown" >&2
    rc=1
  fi
  if ((rc == 0)); then
    echo "c3-transcript: clean teardown; scratch left at $scratch" >&2
  else
    echo "c3-transcript: failed; logs are under $scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

# Preflight: show what this run will talk to before anything changes state.
tmux_server=$(m config tmux-server) || die "cannot read the tmux server name"
[[ -n "$tmux_server" ]] || die "the tmux server name is empty"
[[ "$sock" == "$scratch"/* ]] || die "the socket $sock is not under $scratch"
[[ ! -e "$sock" ]] || die "the socket $sock already exists"
echo "c3-transcript: socket $sock" >&2
echo "c3-transcript: tmux server $tmux_server under $scratch/t" >&2

(cd "$scratch/w" && exec "${clean_env[@]}" "$scratch/bin/marvel" daemon --socket "$sock") \
  >"$scratch/daemon.out" 2>&1 &
daemon_pid=$!

end=$((SECONDS + 30))
until bounded 5 mb reap >/dev/null 2>&1; do
  daemon_alive || die "the daemon exited; see $scratch/daemon.out"
  ((SECONDS < end)) || die "the daemon did not answer within 30s; see $scratch/daemon.out"
  sleep 0.3
done

{
  echo "# apply"
  beat marvel work examples/keepawake.toml
  end=$((SECONDS + 60))
  until m get sessions --columns name,state | awk '$1 ~ /keepawake-caffeinate/ && $2 == "running" { ok = 1 } END { exit !ok }'; do
    ((SECONDS < end)) || die "the keepawake session did not read running within 60s"
    sleep 1
  done
  sleep 3
  echo

  echo "# sessions, session up"
  beat marvel get sessions
  echo

  echo "# assertions, session up"
  show pmset -g assertions
  /usr/bin/pmset -g assertions 2>&1 | redact
  echo

  echo "# end the session by hand (the role restarts it)"
  beat marvel kill "$key"
  sleep 6
  echo

  echo "# sessions after ending the session"
  beat marvel get sessions
  echo

  echo "# assertions after ending the session"
  show pmset -g assertions
  /usr/bin/pmset -g assertions 2>&1 | redact
  echo

  echo "# suspend"
  beat marvel suspend --yes
  echo

  echo "# assertions while suspended"
  show pmset -g assertions
  /usr/bin/pmset -g assertions 2>&1 | redact
  echo

  echo "# resume"
  beat marvel resume
  sleep 4
  echo

  echo "# sessions after the resume"
  beat marvel get sessions
  echo

  # The role restarts a killed session and suspend leaves it holding its
  # assertions, so what lets the Mac sleep is no session at all: scale the role
  # to 0, wait for the session to go, then read pmset once more. marvel retires
  # a seat it removes: it types a handoff notice into the pane and waits up to
  # the default handoff window (5 minutes) before it ends the pane, and a
  # caffeinate session cannot answer, so the wait is the window plus a settle.
  echo "# let the Mac sleep: scale the role to 0 (marvel first gives the seat a handoff window, about five minutes)"
  beat marvel scale "$team" --role caffeinate --replicas 0
  end=$((SECONDS + 480))
  while m get sessions --columns name | grep 'keepawake-caffeinate' >/dev/null; do
    if ((SECONDS >= end)); then
      # A diagnostic for the log only; none of it reaches the transcript.
      echo "c3-transcript: sessions at the give-up (all columns):" >&2
      m get sessions -o json >&2 || true
      echo "c3-transcript: last 200 events:" >&2
      m events -n 200 >&2 || true
      echo "c3-transcript: last 200 daemon log lines:" >&2
      m daemon logs -n 200 >&2 || true
      die "the keepawake session was still listed 480s after the scale to 0"
    fi
    sleep 1
  done
  sleep 3
  echo

  echo "# assertions after the scale to 0"
  show pmset -g assertions
  /usr/bin/pmset -g assertions 2>&1 | redact
} >"$out"

# Checks before anything is committed: the story must have run as told, and the
# file must carry nothing from the recording host.
[[ $(grep -c -E '^\$ [a-z]+ ' "$out") -eq 12 ]] || die "the transcript does not hold the 12 commands"
awk '/^\$ marvel get sessions/ { n++ } n == 1 && /keepawake-caffeinate-g1-0/ && / running / { ok = 1 } END { exit !ok }' "$out" ||
  die "the first listing does not show the keepawake session running"
if grep -q -E '/(Users|home|private|var/folders|tmp|Library)/' "$out"; then
  die "the transcript still shows a path on the recording host"
fi
if LC_ALL=C grep -q '[^[:print:][:space:]]' "$out"; then
  die "the transcript holds a byte that is not plain text"
fi

mkdir -p "$repo/docs/media"
cp "$out" "$repo/docs/media/c3.txt"
echo "c3-transcript: wrote docs/media/c3.txt" >&2
