#!/usr/bin/env bash
# Mutation evidence for the secops teardown (.github/workflows/secops-teardown-mutants.yml).
# It runs only on a CI runner, where every process is the job's own: it refuses
# anywhere else, so no mutant runs on a fleet host.
#
# It first runs the four teardown tests against the real scripts/secops-reel.sh
# (the positive control, which must pass). Then, for each file in
# cmd/marvel/testdata/secops-teardown-mutants, it copies the mutant over the
# script in the runner's checkout, runs the tests, and requires that every test
# the mutant's "expect-fail:" header names fails. It puts the real script back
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
  go test ./cmd/marvel -run '^(TestSecopsTeardown|TestSecopsEndRecorded)' -count=1 -v >"$1" 2>&1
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
  expect=$(sed -n 's/^# expect-fail: //p' "$mutant")
  if [[ -z "$expect" ]]; then
    echo "secops-teardown-mutants: $mutant has no expect-fail header" >&2
    exit 1
  fi
  cp "$mutant" "$real"
  run_tests "$log" || true
  caught=1
  for test in $expect; do
    if ! grep -q "^--- FAIL: $test " "$log"; then
      caught=0
      echo "secops-teardown-mutants: $name was not caught: $test did not fail" >&2
    fi
  done
  echo "== $name (expect fail: $expect)"
  grep -E '^--- (PASS|FAIL)' "$log" || true
  # The assertion lines that failed, so the log shows why each variant was caught.
  grep -E '^    secops_teardown_test\.go:[0-9]+: ' "$log" | cut -c1-220 | head -8 || true
  if ((caught)); then
    echo "| $name | $expect | caught |" >>"$summary"
  else
    echo "| $name | $expect | SURVIVED |" >>"$summary"
    survived=$((survived + 1))
  fi
  restore
done

if ((survived)); then
  echo "secops-teardown-mutants: $survived mutant(s) survived" >&2
  exit 1
fi
echo "secops-teardown-mutants: every mutant was caught and the control passed"
