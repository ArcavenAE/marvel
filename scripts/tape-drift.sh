#!/usr/bin/env bash
# Compare a transcript a run just wrote with the committed copy and print a
# Markdown report for the run summary. A difference is reported and is not a
# failure: a transcript holds times and ids that change from run to run, and a
# tape that has gone stale should be visible without blocking anything. A file
# that cannot be read is a failure.
#
#   scripts/tape-drift.sh <committed> <rendered>
set -euo pipefail

if (($# != 2)); then
  echo "usage: tape-drift.sh <committed> <rendered>" >&2
  exit 2
fi
committed=$1
rendered=$2
for f in "$committed" "$rendered"; do
  if [[ ! -f "$f" || ! -r "$f" ]]; then
    echo "tape-drift: cannot read $f" >&2
    exit 2
  fi
done

name=$(basename "$rendered")
status=0
changes=$(diff -u --label committed --label rendered "$committed" "$rendered") || status=$?
case $status in
  0)
    printf '### %s matches the committed copy\n' "$name"
    ;;
  1)
    # The backticks are a literal Markdown fence.
    # shellcheck disable=SC2016
    printf '### %s differs from the committed copy\n\n```diff\n%s\n```\n' "$name" "$changes"
    ;;
  *)
    echo "tape-drift: diff ended with status $status comparing $committed and $rendered" >&2
    exit 2
    ;;
esac
