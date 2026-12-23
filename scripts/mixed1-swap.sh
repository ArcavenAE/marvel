#!/usr/bin/env bash
# Copy a manifest, swapping each role's harness for marvel-simulator: image,
# command and args change, and nothing else does. A manifest it cannot swap in
# every role, it refuses. The mixed1 tape and its
# transcript run examples/mixed-team.toml this way, so they need no login.
#
#   scripts/mixed1-swap.sh <manifest.toml> <out.toml>
set -euo pipefail

[[ $# -eq 2 ]] || {
  echo "usage: mixed1-swap.sh <manifest.toml> <out.toml>" >&2
  exit 2
}

awk '
  # The line without its quoted strings and its comment.
  function bare(line) {
    gsub(/"([^"\\]|\\.)*"/, "", line)
    gsub(/\047[^\047]*\047/, "", line)
    sub(/#.*/, "", line)
    return line
  }
  # Inside an args array that runs over several lines. It closes on the line
  # whose last character outside strings and comments is its bracket.
  skipping {
    if (bare($0) ~ /\][[:space:]]*$/) skipping = 0
    next
  }
  /^[[:space:]]*\[/ {
    header = $0
    sub(/#.*/, "", header)
    # A quoted key would hide a role from the count below.
    if (header ~ /["\047]/) quoted = 1
    gsub(/[[:space:]]/, "", header)
    if (header == "[[team.role]]") roles++
    in_runtime = (header == "[team.role.runtime]")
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
    if (bare($0) !~ /\][[:space:]]*$/) skipping = 1
    next
  }
  { print }
  END {
    if (!swapped || swapped != roles || skipping || quoted) {
      print "mixed1-swap: not every role has a [team.role.runtime] table to swap, a table header is quoted, or an args array never closed" > "/dev/stderr"
      exit 1
    }
  }
' "$1" >"$2"
