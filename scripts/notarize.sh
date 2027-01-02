#!/usr/bin/env bash
# Notarize and staple each artifact named on the command line.
#
# notarytool's own --timeout has not held on a runner: one call ran 88 minutes
# against a 20 minute limit and took the whole job with it. So each call here
# has a limit that ends the process. The artifact is submitted first and its
# submission id printed, then that id is waited for.
#
# Nothing notarytool writes is printed. The tool is closed, so its error text
# cannot be shown to be free of the credentials it was given.
set -euo pipefail

submit_seconds="${NOTARY_SUBMIT_SECONDS:-300}"
wait_seconds="${NOTARY_WAIT_SECONDS:-1260}"
staple_seconds="${NOTARY_STAPLE_SECONDS:-300}"

: "${APPLE_NOTARIZATION_APPLE_ID:?}" "${APPLE_NOTARIZATION_PASSWORD:?}" "${APPLE_NOTARIZATION_TEAM_ID:?}"

# limit <seconds> <command...>: run the command in its own process group and
# kill the group when the time is up (exit 124) or on a cancel (128 plus the
# signal). A notarytool call gets the credentials added to its arguments here.
# macOS runners have no timeout command.
limit() {
  perl -MPOSIX=:signal_h -e '
    my $seconds = shift;
    my $held = POSIX::SigSet->new(SIGHUP, SIGINT, SIGTERM);
    sigprocmask(SIG_BLOCK, $held) or exit 125;
    my $pid = fork // exit 125;
    if (!$pid) {
      setpgrp(0, 0) or exit 125;
      sigprocmask(SIG_UNBLOCK, $held) or exit 125;
      push @ARGV, "--apple-id", $ENV{APPLE_NOTARIZATION_APPLE_ID}, "--password", $ENV{APPLE_NOTARIZATION_PASSWORD}, "--team-id", $ENV{APPLE_NOTARIZATION_TEAM_ID} if $ARGV[1] eq "notarytool";
      exec @ARGV;
      exit 127;
    }
    setpgrp($pid, $pid);
    my %code = (ALRM => 124, HUP => 129, INT => 130, TERM => 143);
    my $end = sub { kill "KILL", -$pid; waitpid $pid, 0; exit $code{$_[0]} };
    @SIG{keys %code} = ($end) x keys %code;
    sigprocmask(SIG_UNBLOCK, $held) or $end->("TERM");
    alarm $seconds;
    waitpid $pid, 0;
    alarm 0;
    my $status = $?;
    # The group number is free once its leader is reaped; the kill follows at
    # once, and it is what frees a pipe a grandchild holds.
    kill "KILL", -$pid;
    exit($status & 127 ? 128 + ($status & 127) : $status >> 8);
  ' "$@"
}

# The submission id in an answer, only when it has the expected form.
id_of() {
  local id
  id="$(jq -rs 'if length == 1 then (.[0] | objects | .id | strings) else empty end' <<<"$1" 2>/dev/null || true)"
  [[ "$id" =~ ^[A-Za-z0-9-]{1,64}$ ]] || id=unreadable
  printf '%s' "$id"
}

# Every name must be a file before anything is submitted. A pattern that
# matched nothing arrives as itself and fails here.
if [[ "$#" -eq 0 ]]; then
  echo "::error title=Nothing to notarize::no artifact was named"
  exit 1
fi
for artifact in "$@"; do
  if [[ ! -f "$artifact" ]]; then
    echo "::error title=Missing artifact::$artifact is not a file"
    exit 1
  fi
done

for artifact in "$@"; do
  echo "Notarizing $artifact..."

  rc=0
  answer="$(limit "$submit_seconds" xcrun notarytool submit "$artifact" \
    --output-format json 2>/dev/null)" || rc=$?
  id="$(id_of "$answer")"
  if [[ "$rc" -ne 0 || "$id" == unreadable ]]; then
    echo "::error title=Notarization not submitted::notarytool submit gave no usable answer for $artifact; exit code $rc (124 is this script's ${submit_seconds}s limit); submission id: $id"
    exit 1
  fi
  echo "Submitted $artifact; submission id: $id"

  # Only a zero exit and one JSON object for this id with status exactly
  # "Accepted" passes. A wait that was ended early passes nothing, whatever it
  # had already written.
  rc=0
  answer="$(limit "$wait_seconds" xcrun notarytool wait "$id" \
    --timeout 20m --output-format json 2>/dev/null)" || rc=$?
  if [[ "$rc" -ne 0 ]] || ! jq -es --arg id "$id" \
    'length == 1 and (.[0] | type == "object" and .id == $id and .status == "Accepted")' \
    <<<"$answer" >/dev/null 2>&1; then
    echo "::error title=Notarization not accepted::notarytool did not return a single Accepted answer for $artifact; exit code $rc (124 is this script's ${wait_seconds}s limit); submission id: $id"
    # Only a wait that did not finish leaves the answer open.
    if [[ "$rc" -ne 0 ]]; then
      echo "Apple may still accept this submission later. To look it up: xcrun notarytool info $id (or log $id) with the same Apple ID and team. Running the job again makes a new submission, which does no harm."
    fi
    exit 1
  fi
  echo "notarytool status: Accepted; submission id: $id"
  rc=0
  limit "$staple_seconds" xcrun stapler staple "$artifact" || rc=$?
  if [[ "$rc" -ne 0 ]]; then
    echo "::error title=Staple failed::stapler did not finish for $artifact; exit code $rc (124 is this script's ${staple_seconds}s limit); submission id: $id"
    exit 1
  fi
  echo "Notarized: $artifact"
done
