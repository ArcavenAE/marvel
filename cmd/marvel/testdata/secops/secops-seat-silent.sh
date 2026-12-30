#!/bin/sh
# A seat that prints "ready" and each line it reads, and never writes
# $SECOPS_LOG. TestSecopsDriverDeadline uses it for the commander, so the
# driver's wait for the commander's line runs out. It restores echo and ends on
# HUP, INT and TERM as scripts/secops-seat.sh does. Test data only.
tag=${1:?usage: secops-seat-silent.sh <team>/<role>}
trap 'stty echo 2>/dev/null || true' EXIT
trap 'stty echo 2>/dev/null || true; exit 129' HUP
trap 'stty echo 2>/dev/null || true; exit 130' INT
trap 'stty echo 2>/dev/null || true; exit 143' TERM
stty -echo 2>/dev/null || true
printf '[%s] ready\n' "$tag"
while IFS= read -r line || [ -n "$line" ]; do
	printf '[%s] %s\n' "$tag" "$line"
done
