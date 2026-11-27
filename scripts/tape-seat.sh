#!/usr/bin/env bash
# The stand-in seat for the M1, E2 and M2 tapes (aae-orc-90kp4). It plays an
# agent with no model and no login: it reports context, cost and account
# figures through "marvel ctx-forward", writes a handoff when marvel asks for
# one, and says which seat it replaces. Every figure it reports is made up.
#
# marvel starts it with MARVEL_SESSION, MARVEL_WORKSPACE, MARVEL_SOCKET and,
# where they apply, MARVEL_HANDOFF_PATH and MARVEL_PREDECESSOR. It needs
# "marvel" on PATH. A tape host copies it into a bin that is first on the
# daemon's PATH, and the manifests run it by name.
#
#   tape-seat.sh [--window TOKENS] [--profile climb|flat]
#                [--five-hour PCT] [--seven-day PCT] [--cost USD]
#                [--interval SECONDS] [--lifetime SECONDS]
#                [--print-payload TICK]
#
# climb fills the context window a step per report, for the seat that will be
# asked to hand off. flat holds it low. A successor is always flat, so a tape
# shows one handoff. --lifetime ends a seat nobody stopped.
set -uo pipefail

die() {
  echo "tape-seat: $*" >&2
  exit 2
}

window=200000
profile=flat
five_hour=41
seven_day=63
cost=1.25
interval=2
lifetime=900
print_tick=""

while (($#)); do
  (($# >= 2)) || die "$1 needs a value"
  case "$1" in
    --window) window=$2 ;;
    --profile) profile=$2 ;;
    --five-hour) five_hour=$2 ;;
    --seven-day) seven_day=$2 ;;
    --cost) cost=$2 ;;
    --interval) interval=$2 ;;
    --lifetime) lifetime=$2 ;;
    --print-payload) print_tick=$2 ;;
    *) die "unknown argument $1" ;;
  esac
  shift 2
done

whole='^[1-9][0-9]*$'
number='^(0|[1-9][0-9]*)(\.[0-9]+)?$'
[[ $window =~ $whole ]] || die "--window must be a whole number of tokens"
[[ $interval =~ $whole ]] || die "--interval must be whole seconds"
[[ $lifetime =~ $whole ]] || die "--lifetime must be whole seconds"
[[ -z $print_tick || $print_tick =~ $whole ]] || die "--print-payload takes a report number, from 1"
for v in "$five_hour" "$seven_day" "$cost"; do
  [[ $v =~ $number ]] || die "'$v' is not a number"
done
[[ $profile == climb || $profile == flat ]] || die "--profile is climb or flat"

session=${MARVEL_SESSION:-}
predecessor=${MARVEL_PREDECESSOR:-}
predecessor=${predecessor##*/} # marvel gives the key, workspace/name

# The reset instants are fixed at start, so the account figure does not read as
# new on every report.
started=$(date +%s)
five_reset=$((started + 3 * 3600))
seven_reset=$((started + 3 * 86400))

# percent_at prints how full the window is, in whole percent, on report $1.
percent_at() {
  if [[ -n $predecessor ]]; then
    echo 20
  elif [[ $profile == flat ]]; then
    echo 25
  elif (($1 > 11)); then
    echo 90
  else
    echo $((30 + 6 * ($1 - 1)))
  fi
}

# payload prints report $1 in the shape of a statusline payload, with the token
# classes adding up to the percentage, which ctx-forward checks.
payload() {
  local pct used read_tokens write_tokens
  pct=$(percent_at "$1")
  used=$((window * pct / 100))
  read_tokens=$((used * 6 / 10))
  write_tokens=$((used / 10))
  printf '{"model":{"display_name":"stand-in"},'
  printf '"cost":{"total_cost_usd":%s,"total_api_duration_ms":%d},' "$cost" $(($1 * 500))
  printf '"context_window":{"context_window_size":%d,"used_percentage":%d,' "$window" "$pct"
  printf '"current_usage":{"input_tokens":%d,"output_tokens":%d,' $((used - read_tokens - write_tokens)) 2000
  printf '"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d}},' "$write_tokens" "$read_tokens"
  printf '"rate_limits":{"five_hour":{"used_percentage":%s,"resets_at":%d},' "$five_hour" "$five_reset"
  printf '"seven_day":{"used_percentage":%s,"resets_at":%d}}}\n' "$seven_day" "$seven_reset"
}

if [[ -n $print_tick ]]; then
  payload "$print_tick"
  exit 0
fi

# The pid file below is named for the session, so the name has to be one path
# element.
[[ -n $session && $session != */* ]] ||
  die "MARVEL_SESSION '$session' cannot name a pid file: it is empty or holds a slash"

echo "stand-in seat: reports every ${interval}s, ends after ${lifetime}s"

mkdir -p "$HOME/seat-pids" && echo $$ >"$HOME/seat-pids/$session"

if [[ -n $predecessor ]]; then
  echo "stand-in seat: replaces $predecessor"
  own=${MARVEL_HANDOFF_PATH:-}
  if [[ -n $own && -n $session ]]; then
    theirs=${own//"$session"/$predecessor}
    if [[ $theirs != "$own" && -f $theirs ]]; then
      first=""
      IFS= read -r first <"$theirs" || true
      echo "stand-in seat: $predecessor left: $first"
    fi
  fi
fi

# write_handoff answers marvel's request. The marker is the one the notice
# names, on the last line, with the state above it; the file is renamed into
# place so marvel never reads half of it.
write_handoff() {
  local rest marker path=${MARVEL_HANDOFF_PATH:-}
  rest=${1#*ending with the line \"}
  [[ -n $path && $rest != "$1" ]] || return 0
  marker=${rest%%\"*}
  mkdir -p "$(dirname "$path")" &&
    printf '%s\n' "next: finish the parser tests" \
      "done: read the issue and wrote the first test" "$marker" >"$path.tmp" &&
    mv "$path.tmp" "$path" &&
    echo "stand-in seat: wrote its handoff"
}

end=$((SECONDS + lifetime))
due=$SECONDS
tick=0
while ((SECONDS < end)); do
  if ((SECONDS >= due)); then
    tick=$((tick + 1))
    # A failed report is not fatal: the next one is due soon.
    payload "$tick" | marvel ctx-forward || true
    due=$((SECONDS + interval))
  fi
  before=$SECONDS
  line=""
  if IFS= read -r -t 1 line; then
    case "$line" in
      *"write your handoff now"*) write_handoff "$line" ;;
    esac
  elif ((SECONDS == before)); then
    sleep 1 # the input has ended, so read returns at once: do not spin
  fi
done
echo "stand-in seat: lifetime over"
