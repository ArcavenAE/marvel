#!/usr/bin/env bash
# Every workflow step that submits to Apple's notary service must pass only on a
# zero exit and an answer that is one JSON object whose status is exactly
# "Accepted". Each such step's own script is run here with stand-ins for the
# signing tools. No credential is used and nothing leaves the machine.
#
# notarytool's own --timeout has not held on a runner, so the step ends each
# call itself. It submits, prints the id, then waits for that id.
# NOTARY_SUBMIT_SECONDS and NOTARY_WAIT_SECONDS set those two limits; only
# this test sets them.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
command -v yq >/dev/null || { echo "yq is required" >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 2; }

scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
mkdir -p "$scratch/bin"

printf '#!/usr/bin/env bash\nexit 0\n' > "$scratch/bin/ditto"
cp "$scratch/bin/ditto" "$scratch/bin/codesign"
cat > "$scratch/bin/xcrun" <<'STUB'
#!/usr/bin/env bash
if [[ "$1" == stapler ]]; then echo stapled >> "$STAPLED"; exit 0; fi
[[ "$1" == notarytool ]] || exit 64
[[ " $* " == *" --output-format json "* ]] || exit 64
echo "$*" >> "$CALLS"
kind="$2"
[[ "$2" == submit ]] && echo s >> "$SUBMITS"
[[ "$2" == submit && " $* " == *" --wait "* ]] && kind=wait
if [[ "$kind" == submit ]]; then out="$STUB_SUBMIT_OUT" rc="$STUB_SUBMIT_RC"; else out="$STUB_OUT" rc="$STUB_RC"; fi
printf %s "$out"
printf %s stderr-marker >&2
if [[ "$STUB_HANG" == "$kind" ]]; then
  # A tool that ignores its --timeout and the polite signals, after it has
  # already written a good looking answer. Bounded, so a step with no limit
  # of its own fails these checks instead of hanging the test.
  trap '' HUP INT TERM ALRM
  sleep 12 &
  wait
fi
exit "$rc"
STUB
chmod +x "$scratch/bin/"*

fails=0
check() { # check <label> <got> <want>
  if [[ "$2" == "$3" ]]; then echo "ok: $1"; else echo "FAIL: $1 (got $2, want $3)"; fails=$((fails + 1)); fi
}

answer() { printf '{"id":"sub-123","status":"%s"}' "$1"; }

submitted='{"id":"sub-123","message":"Successfully uploaded file"}'

# run <step script> <final answer> <rc> [submit answer] [submit rc] [hang]:
# prints "<rc> <output>"
run() {
  local work out rc=0
  work="$(mktemp -d "$scratch/work.XXXXXX")"
  mkdir -p "$work/scripts" "$work/tool_1_darwin_arm64" "$work/marvel_1_darwin_arm64"
  : > "$work/marvel_1_darwin_arm64/marvel"
  : > "$work/marvel-arm64.pkg"
  : > "$work/marvel-arm64.dmg"
  : > "$work/marvel-amd64.pkg"
  : > "$work/marvel-amd64.dmg"
  cp "$root"/scripts/notar*.sh "$work/scripts/" 2>/dev/null || true
  local s
  for s in create-app create-dmg create-pkg; do
    printf '#!/usr/bin/env bash\nexit 0\n' > "$work/scripts/$s.sh"
  done
  : > "$scratch/stapled"
  : > "$scratch/submits"
  : > "$scratch/calls"
  out="$(cd "$work" && env -i PATH="$scratch/bin:$PATH" STAPLED="$scratch/stapled" SUBMITS="$scratch/submits" CALLS="$scratch/calls" \
    STUB_OUT="$2" STUB_RC="$3" STUB_SUBMIT_OUT="${4-$submitted}" STUB_SUBMIT_RC="${5:-0}" STUB_HANG="${6:-}" \
    NOTARY_SUBMIT_SECONDS=2 NOTARY_WAIT_SECONDS=2 VERSION=0.0.0 \
    APPLE_SIGNING_IDENTITY=cred-identity APPLE_INSTALLER_IDENTITY=cred-installer \
    APPLE_NOTARIZATION_APPLE_ID=cred-apple-id APPLE_NOTARIZATION_PASSWORD=cred-password \
    APPLE_NOTARIZATION_TEAM_ID=cred-team \
    bash --noprofile --norc -e -c "$1" 2>&1)" || rc=$?
  printf '%s %s' "$rc" "$out"
}

check_step() { # check_step <label> <step script>
  local where="$1" script="$2" got ok_answer
  ok_answer="$(answer Accepted)"
  got="$(run "$script" "$ok_answer" 0)"
  check "$where: Accepted passes" "${got%% *}" 0
  check "$where: Accepted prints the submission id" "$([[ "$got" == *sub-123* ]] && echo 1 || echo 0)" 1
  check "$where: no credential or diagnostic is printed" \
    "$([[ "$got" == *cred-* || "$got" == *stderr-marker* ]] && echo 1 || echo 0)" 0

  refuses() { # refuses <case> <stdout> <rc>
    local got; got="$(run "$script" "$2" "$3")"
    check "$where: $1 fails with an error" \
      "$([[ "${got%% *}" != 0 && "$got" == *"::error"* ]] && echo 1 || echo 0)" 1
    check "$where: $1 staples nothing and prints no answer text" \
      "$([[ -s "$scratch/stapled" || "$got" == *cred-* || "$got" == *marker* || "$got" == *Invalid* ]] && echo 1 || echo 0)" 0
  }
  refuses "Invalid" "$(answer Invalid)" 0
  refuses "Rejected" "$(answer Rejected)" 0
  refuses "In Progress" "$(answer 'In Progress')" 0
  refuses "another status" '{"id":"sub-123","status":"status-marker"}' 0
  refuses "empty output" "" 0
  refuses "broken output" '{"id":"sub-123","status":"Accep' 0
  refuses "a second document" "$ok_answer {}" 0
  refuses "trailing garbage" "$ok_answer garbage" 0
  refuses "a status with a newline" '{"id":"sub-123","status":"Accepted\n"}' 0
  refuses "a nested status only" '{"id":"sub-123","x":{"status":"Accepted"}}' 0
  refuses "an array" "[$ok_answer]" 0
  refuses "Accepted for another id" '{"id":"sub-999","status":"Accepted"}' 0
  refuses "a nonzero exit with Accepted" "$ok_answer" 1
  refuses "a nonzero exit with no output" "" 69

  got="$(run "$script" "$ok_answer" 0)"
  check "$where: submit does not wait" "$(grep -c -e '^notarytool submit .* --wait ' "$scratch/calls" || true)" 0
  check "$where: each submission is waited for by its id" \
    "$(grep -c '^notarytool wait sub-123 ' "$scratch/calls" || true)" 4

  # stops <case> <final> <rc> <submit answer> <submit rc>: a submission that
  # gives no usable id is never waited for and never stapled.
  stops() {
    local got; got="$(run "$script" "$2" "$3" "$4" "$5")"
    check "$where: $1 fails with an error" \
      "$([[ "${got%% *}" != 0 && "$got" == *"::error"* ]] && echo 1 || echo 0)" 1
    check "$where: $1 waits for nothing, staples nothing, prints no answer text" \
      "$([[ -s "$scratch/stapled" || "$got" == *cred-* || "$got" == *marker* ]] || grep '^notarytool wait' "$scratch/calls" >/dev/null && echo 1 || echo 0)" 0
  }
  stops "a failed submit" "$ok_answer" 0 "$submitted" 69
  stops "an empty submit answer" "$ok_answer" 0 "" 0
  stops "a broken submit answer" "$ok_answer" 0 '{"id":"sub-1' 0
  stops "a submit id with a space" "$ok_answer" 0 '{"id":"bad id marker"}' 0

  got="$(run "$script" "" 69)"
  check "$where: a failed wait prints the exit code" "$([[ "$got" == *"exit code 69"* ]] && echo 1 || echo 0)" 1
  got="$(run "$script" "$ok_answer" 0 "" 70)"
  check "$where: a failed submit prints the exit code" "$([[ "$got" == *"exit code 70"* ]] && echo 1 || echo 0)" 1

  # hangs <call that hangs>: the step ends it, and what it had written counts
  # for nothing.
  hangs() {
    local got began="$SECONDS" took
    got="$(run "$script" "$ok_answer" 0 "$submitted" 0 "$1")"
    took=$((SECONDS - began))
    check "$where: a hung $1 is ended by the step" "$([[ "$took" -lt 10 ]] && echo 1 || echo 0)" 1
    check "$where: a hung $1 fails with an error" \
      "$([[ "${got%% *}" != 0 && "$got" == *"::error"* ]] && echo 1 || echo 0)" 1
    check "$where: a hung $1 staples nothing and prints no diagnostic" \
      "$([[ -s "$scratch/stapled" || "$got" == *cred-* || "$got" == *stderr-marker* ]] && echo 1 || echo 0)" 0
  }
  hangs submit
  check "$where: a hung submit is not waited for" "$(grep -c '^notarytool wait' "$scratch/calls" || true)" 0
  hangs wait
  got="$(run "$script" "$ok_answer" 0 "$submitted" 0 wait)"
  check "$where: a hung wait still shows the submission id" "$([[ "$got" == *sub-123* ]] && echo 1 || echo 0)" 1

  got="$(run "$script" "$(answer Invalid)" 0)"
  check "$where: a refusal prints a well formed submission id" "$([[ "$got" == *sub-123* ]] && echo 1 || echo 0)" 1
  got="$(run "$script" '{"id":"bad id marker","status":"Invalid"}' 0)"
  check "$where: a refusal does not print an unexpected id" "$([[ "$got" == *marker* ]] && echo 1 || echo 0)" 0
}

# The step's two limits, times the artifacts it submits, leave at least five
# minutes of the job's limit for everything else, and the tool's own --timeout
# is inside the step's wait limit. Otherwise the job is cut off first.
check_limits() { # check_limits <label> <step script> <job timeout-minutes>
  local where="$1" script="$2" job_min="$3" n src tool_s=0 submit_s=0 wait_s=0
  local re_tool='--timeout[ =]([0-9]+)([smh]?)'
  local re_submit='NOTARY_SUBMIT_SECONDS:-([0-9]+)' re_wait='NOTARY_WAIT_SECONDS:-([0-9]+)'
  run "$script" "$(answer Accepted)" 0 >/dev/null
  n="$(grep -c . "$scratch/submits" || true)"
  src="$script
$(cat "$root"/scripts/notar*.sh 2>/dev/null || true)"
  if [[ "$src" =~ $re_tool ]]; then
    tool_s="${BASH_REMATCH[1]}"
    case "${BASH_REMATCH[2]}" in m) tool_s=$((tool_s * 60)) ;; h) tool_s=$((tool_s * 3600)) ;; esac
  fi
  [[ "$src" =~ $re_submit ]] && submit_s="${BASH_REMATCH[1]}"
  [[ "$src" =~ $re_wait ]] && wait_s="${BASH_REMATCH[1]}"
  check "$where: the job has a time limit" "$([[ "$job_min" -gt 0 ]] && echo 1 || echo 0)" 1
  check "$where: the step has a limit for both calls" "$([[ "$submit_s" -gt 0 && "$wait_s" -gt 0 ]] && echo 1 || echo 0)" 1
  check "$where: the tool's limit ${tool_s}s is inside the step's ${wait_s}s" \
    "$([[ "$tool_s" -gt 0 && "$tool_s" -lt "$wait_s" ]] && echo 1 || echo 0)" 1
  check "$where: $n submission(s) of ${submit_s}s and ${wait_s}s fit in a ${job_min} minute job" \
    "$([[ "$n" -gt 0 && "$wait_s" -gt 0 && $((n * (submit_s + wait_s) + 300)) -le $((job_min * 60)) ]] && echo 1 || echo 0)" 1
}

steps=0
for wf in "$root"/.github/workflows/*.yml; do
  while IFS= read -r job; do
    [[ -n "$job" ]] || continue
    count="$(yq -r ".jobs.\"$job\".steps // [] | length" "$wf")"
    for ((i = 0; i < count; i++)); do
      script="$(yq -r ".jobs.\"$job\".steps[$i].run // \"\"" "$wf")"
      [[ "$script" == *"notarytool submit"* || "$script" == *"scripts/notarize.sh"* ]] || continue
      steps=$((steps + 1))
      check_step "$(basename "$wf") $job" "$script"
      check_limits "$(basename "$wf") $job" "$script" "$(yq -r ".jobs.\"$job\".\"timeout-minutes\" // 0" "$wf")"
    done
  done < <(yq -r '.jobs | keys | .[]' "$wf")
done

check "no workflow overrides the limits" \
  "$(cat "$root"/.github/workflows/*.yml | grep -c 'NOTARY_[A-Z]*_SECONDS' || true)" 0

check "every notarizing step was found" "$steps" "${EXPECTED_STEPS:-2}"

# The release job in ci.yml runs when signing succeeded, or when it was skipped
# because signing is switched off. A failed signing job publishes nothing.
cond="$(yq -r '.jobs.release.if' "$root/.github/workflows/ci.yml" | tr '\n' ' ')"
releases() { # releases <build result> <sign result> <SIGNING_ENABLED> [event]: 1 or 0
  python3 -I -c '
import re, sys
e, build, sign, enabled, event = sys.argv[1:6]
e = e.replace("!cancelled()", "True").replace("github.event_name", repr(event))
e = e.replace("needs.build-binaries.result", repr(build)).replace("needs.sign-and-notarize.result", repr(sign))
e = e.replace("vars.SIGNING_ENABLED", repr(enabled)).replace("&&", " and ").replace("||", " or ")
if not re.fullmatch(r"(\s|True|False|and|or|\(|\)|==|!=|\x27[\w-]*\x27)*", e):
    sys.exit("refused expression: " + e)
print(1 if eval(e, {"__builtins__": {}}, {}) else 0)
' "$cond" "$1" "$2" "$3" "${4:-push}"
}
check "release: signing succeeded" "$(releases success success true push)" 1
check "release: signing switched off" "$(releases success skipped '' push)" 1
check "release: signing set to false" "$(releases success skipped false push)" 1
check "release: signing failed" "$(releases success failure true push)" 0
check "release: signing cancelled" "$(releases success cancelled true push)" 0
check "release: signing skipped while switched on" "$(releases success skipped true push)" 0
check "release: build failed" "$(releases failure skipped true push)" 0
check "release: not a push" "$(releases success success true pull_request)" 0

[[ "$fails" -eq 0 ]] || { echo "$fails check(s) failed" >&2; exit 1; }
echo "all notarize checks passed"
