#!/bin/sh
# One seat of the secops demo cluster (examples/secops.toml,
# docs/design/secops-demo-reels.md, "The seat script"). It prints what is typed
# into its pane with a [<tag>] prefix, so a handoff reads as one line per seat.
#
# Usage: secops-seat.sh <team>/<role>
# Needs: SECOPS_DIR, a scratch directory. SECOPS_LOG defaults to
# $SECOPS_DIR/handoff.log, the single log every seat appends to.
#
# The handoffs are staged: marvel's part is real (it starts, watches, replaces
# and records every seat), and the lines are typed by scripts/secops-reel.sh.

set -u

tag=${1:?usage: secops-seat.sh <team>/<role>}
dir=${SECOPS_DIR:?SECOPS_DIR is not set}
log=${SECOPS_LOG:-$dir/handoff.log}
journal=$dir/journal/$tag

stty -echo 2>/dev/null || true
trap 'stty echo 2>/dev/null || true' EXIT

mkdir -p "$(dirname "$journal")" "$dir/out" "$(dirname "$log")"

printf '[%s] ready\n' "$tag"
if [ -s "$journal" ]; then
	printf '[%s] resuming: %s\n' "$tag" "$(tail -n 1 "$journal")"
fi

while IFS= read -r line || [ -n "$line" ]; do
	printf '[%s] %s\n' "$tag" "$line"
	printf '[%s] %s\n' "$tag" "$line" >>"$log"
	printf '%s\n' "$line" >>"$journal"
	case $line in
	"write "*)
		name=${line#write }
		case $name in
		"" | */* | .*) ;;
		*) printf 'written by %s\n' "$tag" >"$dir/out/$name" ;;
		esac
		;;
	esac
done
