#!/usr/bin/env bash
# Check a release tag against its bug ledger:
#   1. every open bug has one row in docs/release/<version>-triage.tsv, with a
#      verdict and its evidence;
#   2. CHANGELOG.md has a section for the tag that names each row and verdict;
#   3. every commit a row names is one the tag reaches, and a fixed row names one;
#   4. the section names its Known reading gaps, and each one is still open.
#
#   scripts/check-release-ledger.sh <tag>
#
# The ledger and changelog are read from the tag, not from the working tree.
# "Open bug" is an open issue labelled bug or type.bug, open when the check
# runs, not when the tag was made. A label that does not exist, or no open bug
# under either, fails the check.
# It needs the full history and a GH_TOKEN that gh can use. It reads only. Exit 0 when all four
# hold, 1 when one does not or something cannot be read, 2 on a usage error.
set -euo pipefail

tag="${1:-}"
[[ $# -eq 1 && "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || {
  echo "usage: check-release-ledger.sh <tag>, as v1.2.3 or v1.2.3-rc.1" >&2
  exit 2
}

die() {
  echo "check-release-ledger: $*" >&2
  exit 1
}

# A page this size that comes back full may have been cut off.
limit=1000

ref="refs/tags/${tag}"
git rev-parse -q --verify "${ref}^{commit}" >/dev/null || die "no tag ${tag} in this clone"

path="docs/release/${tag%%-*}-triage.tsv"
ledger="$(git show "${ref}:${path}" 2>/dev/null)" || die "no ledger ${path} at ${tag}"
changelog="$(git show "${ref}:CHANGELOG.md" 2>/dev/null)" || die "no CHANGELOG.md at ${tag}"

# The section of this tag alone: from its heading to the next one.
section="$(printf '%s\n' "$changelog" | awk -v tag="$tag" '
  /^## / { inside = ($2 == tag); next }
  inside')"

bugs=""
for label in bug type.bug; do
  page="$(gh issue list --state open --label "$label" --limit "$limit" --json number --jq '.[].number')" ||
    die "could not read the open issues labelled ${label}"
  count=0
  while IFS= read -r n; do
    [[ -n "$n" ]] || continue
    [[ "$n" =~ ^[0-9]+$ ]] || die "could not read the open issues labelled ${label}: got '${n}'"
    bugs+="${n}"$'\n'
    count=$((count + 1))
  done <<<"$page"
  ((count < limit)) || die "the list of issues labelled ${label} holds ${count}, the page limit, so it may be cut off"
done

# A renamed label lists nothing and still exits 0.
labels="$(gh label list --limit "$limit" --json name --jq '.[].name')" || die "could not read the labels"
for label in bug type.bug; do
  grep -qxF -- "$label" <<<"$labels" || die "the repository has no label ${label}"
done
[[ -n "$bugs" ]] || die "no open bugs under either label, which is more likely a wrong read than none"

failed=0
fail() {
  echo "check-release-ledger: $*" >&2
  failed=1
}

rows=" "
while IFS=$'\t' read -r issue verdict sha evidence; do
  evidence="${evidence%$'\r'}"
  [[ -n "$issue" && "$issue" != \#* && "$issue" != issue ]] || continue
  rows+="${issue} "
  case "$verdict" in
    fixed | holds | rescoped | "known gap") ;;
    undecided) fail "#${issue} is undecided: a person must decide before ${tag}" ;;
    *) fail "#${issue} has the verdict '${verdict}', not fixed, holds, rescoped or known gap" ;;
  esac
  [[ -n "$evidence" && "$evidence" != - ]] || fail "#${issue} has no evidence"
  if [[ "$sha" =~ ^[0-9a-f]{7,40}$ ]]; then
    git merge-base --is-ancestor "$sha" "$ref" 2>/dev/null ||
      fail "#${issue} names ${sha}, which is not reachable from ${tag}"
  elif [[ "$verdict" == fixed || "$sha" != - ]]; then
    fail "#${issue} names no commit: '${sha}'"
  fi
  printf '%s\n' "$section" | grep -E "^- #${issue} ${verdict}([^a-z]|\$)" >/dev/null ||
    fail "the ${tag} section does not name #${issue} as ${verdict}"
done <<<"$ledger"

[[ -n "$section" ]] || fail "CHANGELOG.md has no section for ${tag}"

# Every open bug has exactly one row.
while IFS= read -r n; do
  [[ -n "$n" ]] || continue
  found=0
  for issue in $rows; do
    [[ "$issue" != "$n" ]] || found=$((found + 1))
  done
  case "$found" in
    0) fail "open bug #${n} has no row in ${path}" ;;
    1) ;;
    *) fail "open bug #${n} has ${found} rows in ${path}" ;;
  esac
done <<<"$(printf '%s' "$bugs" | sort -un)"

# The known reading gaps of this tag: "- #N" lines under the heading, or the
# one line "None.".
gaps="$(printf '%s\n' "$section" | awk '
  /^### / { inside = ($0 == "### Known reading gaps"); next }
  inside')"
named=0
item='^[[:space:]]*([-*+]|[0-9]+[.)])[[:space:]]'
while IFS= read -r line; do
  if [[ ! "$line" =~ ^-\ \#([0-9]+)([^0-9]|$) ]]; then
    [[ ! "$line" =~ $item ]] || fail "a known reading gap line does not start with \"- #N\": ${line}"
    continue
  fi
  n="${BASH_REMATCH[1]}"
  named=$((named + 1))
  state="$(gh issue view "$n" --json state --jq .state)" || die "could not read the state of #${n}"
  [[ "$state" == OPEN ]] || fail "#${n} is listed as a known reading gap and is not open: ${state}"
done <<<"$gaps"
if ((named == 0)) && ! printf '%s\n' "$gaps" | grep -x 'None\.' >/dev/null; then
  fail "the ${tag} section has no Known reading gaps list"
fi

((failed == 0)) || exit 1
echo "the ledger, changelog, commits and known gaps of ${tag} agree"
