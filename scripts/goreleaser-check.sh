#!/usr/bin/env bash
# Run goreleaser check and fail on anything it reports except the deprecated
# properties named in scripts/goreleaser-deprecations.allow.
#
# goreleaser check exits 2 when the config is valid but uses a deprecated
# property, and prints one "DEPRECATED:  <property>  should not be used anymore"
# line for each. Treating every exit 2 as a pass would let a new deprecation in
# unseen; treating it as a failure would block on brews, which waits on a
# decision (marvel#1786). So this reads the property names and compares them to
# the allow-list.
#
#   scripts/goreleaser-check.sh
#
# GORELEASER names the binary (default goreleaser). Exit 0 for a clean check or
# one whose only deprecations are allow-listed; 1 for anything else, with the
# reason on stderr.
set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
allow="$here/goreleaser-deprecations.allow"
[[ -f "$allow" ]] || { echo "goreleaser-check: no allow-list at $allow" >&2; exit 1; }

out="$("${GORELEASER:-goreleaser}" check 2>&1)"
status=$?
printf '%s\n' "$out"

if (( status == 0 )); then
  exit 0
fi
if (( status != 2 )); then
  echo "goreleaser check exited $status" >&2
  exit 1
fi

# On a CI runner goreleaser colors its output and wraps the property name in
# escape codes, so strip them before reading names. Every CSI sequence goes:
# ESC [, parameter bytes 0x30-0x3f, intermediate bytes 0x20-0x2f, one final
# byte 0x40-0x7e (color, erase-line, cursor moves, mode switches). An ESC [
# straight before a letter takes that letter as the final byte. OSC sequences,
# such as an OSC 8 hyperlink, are not stripped: they leave the name garbled, which fails
# closed by naming it as a property not on the allow-list.
# LC_ALL=C: in a UTF-8 locale BSD sed rejects these byte ranges (invalid
# character range) and the script would fail on every run.
esc="$(printf '\033')"
plain="$(printf '%s\n' "$out" | LC_ALL=C sed "s#${esc}\[[0-?]*[ -/]*[@-~]##g")"

# Property names: the first word after each "DEPRECATED:" marker, one name per
# marker. A line can hold more than one marker, so walk every marker on it
# instead of matching greedily to the last. An empty name is not printed.
props="$(printf '%s\n' "$plain" | awk '{
  s = $0
  while ((i = index(s, "DEPRECATED:")) > 0) {
    s = substr(s, i + 11)
    t = s
    sub(/^[[:space:]]+/, "", t)
    sub(/[[:space:]].*/, "", t)
    if (t != "") print t
  }
}')"
if [[ -z "$props" ]]; then
  echo "goreleaser check exited 2 but named no deprecated property" >&2
  exit 1
fi
# A marker with no readable name gives an empty field, which the for loop below
# skips under a newline IFS. Count the markers, not the lines, and the names
# read, and fail on a difference, so an empty name cannot pass beside a named one.
want="$(printf '%s\n' "$plain" | awk '{
  s = $0
  while ((i = index(s, "DEPRECATED:")) > 0) { n++; s = substr(s, i + 11) }
} END { print n + 0 }')"

# Allowed names: the first word of each non-comment line.
allowed="$(sed -e 's/#.*//' "$allow" | awk 'NF { print $1 }')"

# Whole-name match, with no pipe into a quiet grep: under pipefail that grep can
# lose to SIGPIPE and read a match as none (script_pipefail_test.go). The lists
# are walked with a for loop over newline-split words, not a loop fed by a
# here-string: a here-string needs a temp file in bash 3.2 and zsh, and where
# the shell cannot make one the loop reads nothing, bad stays 0 and a
# deprecation passes. set -f keeps a name from being read as a glob. set -f and
# IFS stay set to the end of the script, which is safe: nothing runs after the
# loops but exit.
set -f
IFS=$'\n'
bad=0
got=0
for p in $props; do
  got=$((got + 1))
  found=0
  for a in $allowed; do
    if [[ "$a" == "$p" ]]; then found=1; fi
  done
  if (( ! found )); then
    echo "goreleaser check: deprecated property not on the allow-list: $p" >&2
    bad=1
  fi
done
if (( got != want )); then
  echo "goreleaser check: $want DEPRECATED markers but $got names read; a marker has no readable name" >&2
  bad=1
fi
exit "$bad"
