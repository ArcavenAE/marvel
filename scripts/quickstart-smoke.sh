#!/usr/bin/env bash
# Run the README quick start with the marvel in a directory, in a HOME of its
# own, and check that each step did what it says. It runs the README's commands,
# with `get sessions` once instead of watching.
#
#   scripts/quickstart-smoke.sh <directory holding marvel>
#
# It starts a daemon and a tmux server for that HOME and stops both. Run it on a
# machine with no fleet, such as a CI runner. QUICKSTART_WAIT is how many seconds
# each step may take (default 60). Needs tmux and jq.
set -euo pipefail

[[ $# -eq 1 && -x "$1/marvel" ]] || { echo "usage: quickstart-smoke.sh <directory holding marvel>" >&2; exit 2; }
bin="$(cd "$1" && pwd)"
wait_for="${QUICKSTART_WAIT:-60}"

# A short path: the daemon's socket is under it.
work="$(mktemp -d /tmp/mqs.XXXXXX)"
export HOME="$work" PATH="${bin}:${PATH}" TMUX_TMPDIR="$work"
unset MARVEL_SOCKET TMUX
cd "$work"

daemon=""
# The sockets of this run's tmux servers: TMUX_TMPDIR is ours alone.
tmux_sockets() {
  local s
  for s in "$TMUX_TMPDIR"/tmux-"$(id -u)"/*; do
    [[ -e "$s" ]] && printf '%s\n' "$s"
  done
  return 0
}
tmux_answers() {
  local s
  while IFS= read -r s; do
    [[ -n "$s" ]] && tmux -S "$s" list-sessions >/dev/null 2>&1 && return 0
  done <<<"$(tmux_sockets)"
  return 1
}

# A daemon that died leaves its tmux server, so that is ended either way.
cleanup() {
  local s
  if [[ -n "$daemon" ]] && kill -0 "$daemon" 2>/dev/null; then
    marvel stop --teardown >/dev/null 2>&1 || true
    kill "$daemon" 2>/dev/null || true
    wait "$daemon" 2>/dev/null || true
  fi
  while IFS= read -r s; do
    [[ -z "$s" ]] || tmux -S "$s" kill-server >/dev/null 2>&1 || true
  done <<<"$(tmux_sockets)"
}
trap cleanup EXIT

die() {
  echo "quickstart-smoke: $*" >&2
  [[ ! -s "$work/daemon.log" ]] || tail -n 50 "$work/daemon.log" >&2
  exit 1
}

# sessions <jq filter> prints the demo team's sessions through the filter.
sessions() {
  marvel get sessions -o json 2>/dev/null |
    jq -r '[.[] | select(.Workspace == "demo" and .Team == "squad")] | '"$1" 2>/dev/null
}

# until_true <what> <command...>: retry until it succeeds, the daemon dies or the
# time is up.
until_true() {
  local what="$1" end=$((SECONDS + wait_for))
  shift
  until "$@"; do
    kill -0 "$daemon" 2>/dev/null || die "the marvel daemon exited while waiting for ${what}"
    ((SECONDS < end)) || die "gave up after ${wait_for}s waiting for ${what}"
    sleep 0.5
  done
}

answers() { marvel get sessions -o json >/dev/null 2>&1; }
two_running() { [[ "$(sessions 'map(select(.State == "running")) | length')" == 2 ]]; }
# Two sessions, both running and both newer than the generation given.
shifted() { [[ "$(sessions "[length, (map(select(.State == \"running\" and .Generation > $1)) | length)] | join(\" \")")" == "2 2" ]]; }
gone() { ! kill -0 "$daemon" 2>/dev/null; }

listed="$(marvel example)" || die "marvel example failed"
grep -qx demo <<<"$listed" || die "marvel example does not list demo"
marvel daemon >"$work/daemon.log" 2>&1 &
daemon=$!
until_true "the daemon to answer" answers

marvel example demo >demo.toml || die "marvel example demo failed"
marvel work demo.toml || die "marvel work demo.toml failed"
until_true "2 running sessions" two_running
table="$(marvel get sessions)" || die "marvel get sessions failed"
printf '%s\n' "$table"
[[ "$(grep -c squad <<<"$table")" -ge 2 ]] || die "marvel get sessions does not show the two sessions"
before="$(sessions 'map(.Generation) | max')"
[[ "$before" =~ ^[0-9]+$ ]] || die "could not read the generation before the shift: '${before}'"

marvel shift demo/squad || die "marvel shift demo/squad failed"
until_true "2 running sessions, and no old one, after the shift" shifted "$before"

marvel stop --teardown || die "marvel stop --teardown failed"
end=$((SECONDS + wait_for))
until gone; do
  ((SECONDS < end)) || die "the daemon is still running ${wait_for}s after marvel stop --teardown"
  sleep 0.5
done
wait "$daemon" || die "the marvel daemon exited with an error after marvel stop --teardown"
daemon=""
if tmux_answers; then
  die "a tmux server still answers after marvel stop --teardown"
fi
echo "the quick start works"
