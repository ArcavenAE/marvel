#!/usr/bin/env bash
# Copy a manifest, swapping each role's harness for marvel-simulator: image,
# command and args change, and nothing else does. The mixed1 tape and its
# transcript run examples/mixed-team.toml this way, so they need no login.
#
#   scripts/mixed1-swap.sh <manifest.toml> <out.toml>
set -euo pipefail

[[ $# -eq 2 ]] || {
  echo "usage: mixed1-swap.sh <manifest.toml> <out.toml>" >&2
  exit 2
}

awk '
  # Inside an args array that runs over several lines.
  skipping {
    if ($0 ~ /^[[:space:]]*\][[:space:]]*(#.*)?$/) skipping = 0
    next
  }
  /^[[:space:]]*\[/ {
    in_runtime = ($0 ~ /^[[:space:]]*\[team\.role\.runtime\][[:space:]]*(#.*)?$/)
    print
    if (in_runtime) {
      swapped++
      print "    image = \"simulator\""
      print "    command = \"marvel-simulator\""
      print "    args = [\"--echo\"]"
    }
    next
  }
  in_runtime && /^[[:space:]]*(image|command)[[:space:]]*=/ { next }
  in_runtime && /^[[:space:]]*args[[:space:]]*=/ {
    if ($0 !~ /\][[:space:]]*(#.*)?$/) skipping = 1
    next
  }
  { print }
  END {
    if (!swapped || skipping) {
      print "mixed1-swap: no [team.role.runtime] table to swap, or an args array never closed" > "/dev/stderr"
      exit 1
    }
  }
' "$1" >"$2"
