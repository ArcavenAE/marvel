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

# A seat that cannot keep its journal or log must say so and stop: a replacement
# resumes from the journal, so a record that was silently not kept would hand it
# the wrong line.
die() {
	printf '[%s] %s\n' "$tag" "$*" >&2
	exit 1
}

# POSIX does not require an EXIT trap to run when the shell dies on a signal
# (dash does not run it). marvel ends a pane with tmux kill-pane, which sends
# its process HUP, and a person may send INT or TERM. So each of the three
# restores echo itself and exits with the status of its signal, 128 plus its
# number. The traps come before stty -echo, so no signal can land between
# echo going off and its restore being set. KILL cannot be trapped.
trap 'stty echo 2>/dev/null || true' EXIT
trap 'stty echo 2>/dev/null || true; exit 129' HUP
trap 'stty echo 2>/dev/null || true; exit 130' INT
trap 'stty echo 2>/dev/null || true; exit 143' TERM
stty -echo 2>/dev/null || true

mkdir -p "$(dirname "$journal")" "$dir/out" "$(dirname "$log")" || die "cannot create its journal, out or log directory under $dir"

printf '[%s] ready\n' "$tag"
if [ -s "$journal" ]; then
	printf '[%s] resuming: %s\n' "$tag" "$(tail -n 1 "$journal")"
fi

while IFS= read -r line || [ -n "$line" ]; do
	printf '%s\n' "$line" >>"$journal" || die "cannot append to its journal $journal"
	printf '[%s] %s\n' "$tag" "$line" >>"$log" || die "cannot append to the log $log"
	printf '[%s] %s\n' "$tag" "$line"
	case $line in
	"write "*)
		name=${line#write }
		case $name in
		"" | */* | .*) ;;
		*) printf 'written by %s\n' "$tag" >"$dir/out/$name" || die "cannot write $dir/out/$name" ;;
		esac
		;;
	esac
done
