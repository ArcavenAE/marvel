#!/usr/bin/env bash
# Launch the director-mcp shim once for one identity, send it one tool call, and
# print the text of its reply and the line "shim exit: N". The C1 tape and
# scripts/c1-transcript.sh both call this script, so the recording and its
# transcript cannot differ in how a command runs.
#
#   scripts/c1-mcp.sh ID TOOL ARGS-JSON [FIELD]
#
# FIELD, when given, names one top-level field of the reply's JSON text, and
# only that field is printed (its lines as the shim wrote them, without a
# trailing comma). It is typed in the command, so what a viewer sees typed is
# what produced the output; with no FIELD the whole reply text is printed. A
# FIELD the reply does not hold ends the run.
#
# The caller sets HOME (a scratch directory), NATS_URL, DIRECTOR_TEAM and
# DIRECTOR_WORKSPACE, and has director-mcp on PATH. Nothing else of the caller's
# environment reaches the shim.
#
# The shim cancels a tool call that is still running when its stdin closes, and
# it answers every call with a "bus connecting" error until its bus is up. So
# stdin stays open until a real reply is written: a call that gets the
# "bus connecting" error is sent again, and a reply that is an error ends the
# run. The whole wait is at most 20 seconds, and the shim is ended at 30.
set -euo pipefail

die() {
  echo "c1-mcp: $*" >&2
  exit 1
}

id=${1:-}
tool=${2:-}
args=${3:-}
field=${4:-}
[[ -n "$id" && -n "$tool" && -n "$args" ]] || die "usage: c1-mcp.sh ID TOOL ARGS-JSON [FIELD]"
for v in HOME NATS_URL DIRECTOR_TEAM DIRECTOR_WORKSPACE; do
  [[ -n "${!v:-}" ]] || die "$v is not set"
done
command -v director-mcp >/dev/null || die "director-mcp is not on PATH"

out="$HOME/mcp.out"
err="$HOME/mcp.err"
: >"$out"
: >"$err"

init='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"tape","version":"0"}}}'
callfmt='{"jsonrpc":"2.0","id":%s,"method":"tools/call","params":{"name":"%s","arguments":%s}}\n'

{
  printf '%s\n' "$init"
  printf '%s\n' '{"jsonrpc":"2.0","method":"notifications/initialized"}'
  n=2
  printf "$callfmt" "$n" "$tool" "$args"
  end=$((SECONDS + 20))
  while ((SECONDS < end)); do
    sleep 0.1
    reply=$(grep -F "\"id\":$n," "$out" || true)
    [[ -n "$reply" ]] || continue
    if [[ "$reply" == *"bus connecting"* ]]; then
      sleep 0.3
      n=$((n + 1))
      printf "$callfmt" "$n" "$tool" "$args"
      continue
    fi
    break
  done
  # Let the reply and the ack that follows it finish before stdin closes.
  sleep 0.5
} | env -i HOME="$HOME" TMPDIR="${TMPDIR:-/tmp}" PATH="$PATH" NATS_URL="$NATS_URL" \
  DIRECTOR_TEAM="$DIRECTOR_TEAM" DIRECTOR_WORKSPACE="$DIRECTOR_WORKSPACE" DIRECTOR_AGENT_ID="$id" \
  director-mcp >"$out" 2>"$err" &
pid=$!

end=$((SECONDS + 30))
while kill -0 "$pid" 2>/dev/null; do
  if ((SECONDS >= end)); then
    kill -TERM "$pid" 2>/dev/null || true
    break
  fi
  sleep 0.2
done
status=0
wait "$pid" || status=$?

if [[ -n "${C1_SHIM_LOG:-}" ]]; then
  {
    echo "== $id $tool (exit $status)"
    cat "$err"
  } >>"$C1_SHIM_LOG"
fi

# The last reply to one of our calls (ids 2 and up; id 1 is initialize).
line=$(grep -E '"id":([2-9]|[1-9][0-9]+),' "$out" | tail -n 1 || true)
[[ -n "$line" ]] || die "$id $tool: the shim wrote no reply (exit $status)"
# json.Marshal sorts keys, so a reply reads {"content":[{"text":...,"type":"text"}]}
# and an error adds ,"isError":true after the content.
text=$(printf '%s\n' "$line" | sed -n 's/.*"text":"//;s/","type":"text"}\].*$//;s/\\n/\n/g;s/\\"/"/g;p')
if [[ "$line" == *'"isError":true'* ]]; then
  die "$id $tool: the shim returned an error: $text"
fi
if [[ -n "$field" ]]; then
  # The shim pretty-prints its reply with two spaces of indent, so a top-level
  # field starts on a line of the form `  "name": ` and ends before the next
  # line at that indent or the closing brace.
  text=$(printf '%s\n' "$text" | awk -v key="$field" '
    /^  "/ { on = (index($0, "  \"" key "\":") == 1) }
    /^}/ { on = 0 }
    on { lines[++n] = $0 }
    END { for (i = 1; i <= n; i++) { l = lines[i]; if (i == n) sub(/,$/, "", l); print l } }')
  [[ -n "$text" ]] || die "$id $tool: the reply holds no top-level field named $field"
fi
printf '%s\n' "$text"
echo "shim exit: $status"
