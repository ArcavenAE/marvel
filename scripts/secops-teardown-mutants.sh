#!/usr/bin/env bash
# Mutation evidence for the secops teardown (.github/workflows/secops-teardown-mutants.yml).
# It runs only on a CI runner, where every process is the job's own: it refuses
# anywhere else, so no mutant runs on a fleet host.
#
# It first runs the five teardown tests against the real scripts/secops-reel.sh
# (the positive control, which must pass). Then, for each file in
# cmd/marvel/testdata/secops-teardown-mutants, it copies the mutant over the
# script in the runner's checkout, runs the tests, and requires that every test
# the mutant's "# expect: <Test> | <message>" headers name fails with that message
# in its own output. It puts the real script back
# before it exits. A mutant that no test catches fails the job.
set -euo pipefail

if [[ "${GITHUB_ACTIONS:-}" != "true" ]]; then
  echo "secops-teardown-mutants: this runs only on a CI runner (GITHUB_ACTIONS is not true); a mutant never runs on a fleet host" >&2
  exit 2
fi

cd "$(dirname "$0")/.."
real=scripts/secops-reel.sh
keep=$(mktemp)
cp "$real" "$keep"
restore() { cp "$keep" "$real"; }
trap restore EXIT

run_tests() { # $1 = log file; returns go test's status
  set +e
  go test ./cmd/marvel -run '^(TestSecopsTeardown|TestSecopsEndRecorded|TestSecopsSweep)' -count=1 -v >"$1" 2>&1
  local status=$?
  set -e
  return $status
}

summary=${GITHUB_STEP_SUMMARY:-/dev/null}
{
  echo "## secops teardown mutation evidence"
  echo
  echo "| variant | expected to fail | result |"
  echo "|---|---|---|"
} >>"$summary"

log=$(mktemp)
if ! run_tests "$log"; then
  cat "$log"
  echo "secops-teardown-mutants: the positive control failed: the unmutated scripts/secops-reel.sh does not pass the tests" >&2
  echo "| unmutated (control) | none | FAIL: the control does not pass |" >>"$summary"
  exit 1
fi
grep -E '^(--- (PASS|FAIL)|ok|FAIL)' "$log" || true
echo "| unmutated (control) | none | pass |" >>"$summary"

survived=0
for mutant in cmd/marvel/testdata/secops-teardown-mutants/*.sh; do
  name=$(basename "$mutant" .sh)
  if ! grep -q '^# expect: ' "$mutant"; then
    echo "secops-teardown-mutants: $mutant has no '# expect: <Test> | <message>' header" >&2
    exit 1
  fi
  cp "$mutant" "$real"
  run_tests "$log" || true
  echo "== $name"
  grep -E '^--- (PASS|FAIL)' "$log" || true
  caught=1
  expected=""
  # A variant is caught only when each named test fails with the named message
  # in its own output: a test that fails in setup does not count.
  while IFS= read -r line; do
    test=${line#\# expect: }
    test=${test%% | *}
    want=${line#* | }
    expected="$expected $test"
    failed=$(grep -c "^--- FAIL: $test " "$log" || true)
    # go test -v streams a test's messages after its "=== RUN" line and before
    # its "--- FAIL:" line, so the block is what lies between the two.
    block=$(awk -v run="=== RUN   $test" -v fail="--- FAIL: $test " '
      $0 == run { f = 1; next }
      index($0, fail) == 1 { f = 0 }
      f { print }' "$log")
    if ((failed == 0)); then
      caught=0
      echo "secops-teardown-mutants: $name was not caught: $test did not fail" >&2
    elif [[ -z "$block" ]]; then
      caught=0
      echo "secops-teardown-mutants: runner fault: $test failed under $name but no output was found between its RUN and FAIL lines, so the message cannot be checked; this is not counted as a catch" >&2
    elif ! grep -qF -- "$want" <<<"$block"; then
      caught=0
      echo "secops-teardown-mutants: $name was not caught: $test failed, but not with \"$want\"; its output was:" >&2
      printf '%s\n' "$block" | cut -c1-220 | head -8 >&2
    else
      echo "  $test failed as expected: $want"
      printf '%s\n' "$block" | cut -c1-220 | head -6
    fi
  done < <(grep '^# expect: ' "$mutant")
  if ((caught)); then
    echo "| $name |$expected | caught |" >>"$summary"
  else
    echo "| $name |$expected | SURVIVED |" >>"$summary"
    survived=$((survived + 1))
  fi
  restore
done

if ((survived)); then
  echo "secops-teardown-mutants: $survived mutant(s) survived" >&2
  exit 1
fi
echo "secops-teardown-mutants: every mutant was caught and the control passed"
