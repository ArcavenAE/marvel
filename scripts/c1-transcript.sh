#!/usr/bin/env bash
# Write docs/media/c1.txt: the C1 beats run against a scratch NATS bus, each as a
# "$ command" line followed by what it printed. A recording must not reach a live
# bus or daemon, so the script refuses a host with a MARVEL_, DIRECTOR_ or NATS_
# variable set, before it fetches or starts anything. The commands are the ones
# docs/media/c1.tape shows; cmd/marvel/c1_tape_test.go holds the two together.
#
#   scripts/c1-transcript.sh
#
# Two identities, alice and bob, each launch the director-mcp shim once per
# command. A launch gets its requests on stdin, and stdin stays open until the
# shim's reply is written (at most 20 seconds) and then closes, so the shim ends
# on its own and the line "shim exit: N" is its own status. The shim cancels any
# call still running when its stdin closes, so closing early loses the reply
# (director-mcp serve, mcp.go). The tools
# come from scripts/c1-setup.sh, pinned by checksum; the bus is director-tape-bus
# on a port of its own with no credentials. The script needs linux amd64, curl,
# python3 and network access to GitHub, and runs on the Tapes runner.
set -euo pipefail

die() {
  echo "c1-transcript: $*" >&2
  exit 1
}

# Written without a pipe into a quiet grep, which can lose a race to the writer.
fleet_vars=$(env | grep -E '^(MARVEL|DIRECTOR|NATS)_' || true)
[[ -z "$fleet_vars" ]] || die "unset every MARVEL_, DIRECTOR_ and NATS_ variable first: a recording must not reach a live bus or daemon"

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
[[ -d "$repo/docs/media" ]] || die "docs/media is missing under $repo"

scratch=$(mktemp -d "${C1_SCRATCH_PARENT:-/tmp}/c1.XXXXXX")
mkdir -p "$scratch/h" "$scratch/tmp"
"$repo/scripts/c1-setup.sh" "$scratch/tools"
export PATH="$scratch/tools/bin:/usr/bin:/bin"

bus_dir="$scratch/bus"
bus_started=""

# dump_logs prints what a failed run left, with the scratch path hidden: the
# transcript so far, each shim's stderr, and the tail of every log the bus wrote.
dump_logs() {
  local f
  {
    for f in "$scratch/c1.txt" "$scratch/shim.err"; do
      if [[ -f "$f" ]]; then
        echo "---- ${f##*/}"
        cat "$f"
      fi
    done
    if [[ -d "$bus_dir" ]]; then
      while IFS= read -r f; do
        echo "---- bus ${f#"$bus_dir"/} (last 60 lines)"
        tail -n 60 "$f"
      done < <(find "$bus_dir" -name '*.log' -type f 2>/dev/null | sort)
    fi
  } 2>&1 | sed "s#$scratch#<scratch>#g" >&2
}

cleanup() {
  local rc=$?
  trap - EXIT
  if [[ -n "$bus_started" ]]; then
    director-tape-bus stop "$bus_dir" >&2 || rc=1
  fi
  if ((rc == 0)); then
    echo "c1-transcript: clean teardown" >&2
  else
    dump_logs
    echo "c1-transcript: failed" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT

bus_out=$(env -i HOME="$scratch/h" TMPDIR="$scratch/tmp" PATH="$PATH" director-tape-bus start --dir "$bus_dir") || die "the scratch bus did not start"
bus_started=1
nats_url=$(printf '%s\n' "$bus_out" | sed -n 's/^NATS_URL=//p')
[[ "$nats_url" == nats://127.0.0.1:* ]] || die "the scratch bus url is not on localhost: $nats_url"
echo "c1-transcript: scratch bus at $nats_url" >&2

# bounded waits for a pid, and ends it by pid at the limit in seconds.
bounded() {
  local pid=$1 limit=$2 end
  end=$((SECONDS + limit))
  while kill -0 "$pid" 2>/dev/null; do
    if ((SECONDS >= end)); then
      kill -TERM "$pid" 2>/dev/null || true
      break
    fi
    sleep 0.2
  done
}

# mcp ID TOOL ARGS launches the shim as ID, sends it initialize, the ready
# notice and one tool call, closes its stdin once the reply is written, and prints
# the text of the reply and the shim's exit status. The tape types the same
# function, holding stdin open for 2 seconds instead of watching for the reply.
mcp() {
  local id=$1 tool=$2 args=$3 pid status=0 end
  local init='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"tape","version":"0"}}}'
  : >"$scratch/mcp.out"
  : >"$scratch/mcp.err"
  {
    printf '%s\n' "$init"
    printf '%s\n' '{"jsonrpc":"2.0","method":"notifications/initialized"}'
    printf '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"%s","arguments":%s}}\n' "$tool" "$args"
    # Hold stdin open until the reply is written, at most 20 seconds, then let
    # the reply finish before closing: the shim cancels a call still running
    # when its stdin closes.
    end=$((SECONDS + 20))
    until grep -F '"id":2' "$scratch/mcp.out" >/dev/null; do
      ((SECONDS < end)) || break
      sleep 0.1
    done
    sleep 0.5
  } | env -i HOME="$scratch/h" TMPDIR="$scratch/tmp" PATH="$PATH" NATS_URL="$nats_url" \
    DIRECTOR_TEAM=demo DIRECTOR_WORKSPACE=demo DIRECTOR_AGENT_ID="$id" \
    director-mcp >"$scratch/mcp.out" 2>"$scratch/mcp.err" &
  pid=$!
  bounded "$pid" 30
  wait "$pid" || status=$?
  {
    echo "== $id $tool (exit $status)"
    cat "$scratch/mcp.err"
  } >>"$scratch/shim.err"
  grep -F '"id":2' "$scratch/mcp.out" >/dev/null || die "$id $tool: the shim wrote no reply (exit $status)"
  sed -n '/"id":2/{s/.*"text":"//;s/"}\],.*$//;s/"}\]}}$//;s/\\n/\n/g;s/\\"/"/g;p;}' "$scratch/mcp.out"
  echo "shim exit: $status"
}

out="$scratch/c1.txt"
question="Deploy to staging now, or wait for the freeze to lift?"
answer="Wait. The freeze lifts at 14:00."

# beat prints the command line as the tape types it, then runs it.
beat() {
  printf '$ mcp %s %s %s\n' "$1" "$2" "'$3'"
  mcp "$1" "$2" "$3"
  echo
}

{
  echo "# alice asks"
  beat alice send_message '{"to":"agent://demo/bob","workspace":"demo","cold":true,"performative":"REQUEST","text":"'"$question"'"}'
  echo "# bob is away, and the question waits for him"
  beat bob inbox_summary '{}'
  echo "# bob reads it"
  beat bob wait_for_message '{"max":1}'
  echo "# bob answers"
  beat bob send_message '{"to":"agent://demo/alice","workspace":"demo","cold":true,"performative":"INFORM","text":"'"$answer"'"}'
  echo "# alice reads the answer"
  beat alice wait_for_message '{"max":1}'
} >"$out"

# The recording is only worth keeping if the question and the answer both
# arrived and every shim ended cleanly.
count=$(grep -c '^shim exit: 0$' "$out" || true)
[[ "$count" == 5 ]] || die "$count of 5 shims ended with status 0"
bob_reads=$(awk '/^# bob reads it/ {f=1; next} /^# bob answers/ {f=0} f' "$out")
alice_reads=$(awk '/^# alice reads the answer/ {f=1; next} f' "$out")
[[ "$bob_reads" == *"$question"* ]] || die "the question never reached bob"
[[ "$alice_reads" == *"$answer"* ]] || die "the answer never reached alice"
if grep -q -F "${scratch%/*}/" "$out"; then
  die "the transcript shows a path on the recording host"
fi

cp "$out" "$repo/docs/media/c1.txt"
echo "c1-transcript: wrote docs/media/c1.txt" >&2
