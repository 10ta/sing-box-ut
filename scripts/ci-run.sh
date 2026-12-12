#!/usr/bin/env bash
# Run a command in CI; when it fails, also put its last lines into an error
# annotation. Job logs can only be read through the API with admin rights,
# annotations can be read by anyone (the check run's annotations endpoint).
#
# usage: scripts/ci-run.sh TITLE COMMAND [ARG...]
set -uo pipefail
title=$1; shift
log=$(mktemp)
"$@" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
if [ "$status" != 0 ]; then
  # Workflow commands: % and newlines are escaped as %25 and %0A.
  msg=$(tail -n 60 "$log" | tr -d '\r' | sed 's/%/%25/g' | awk '{ printf "%s%%0A", $0 }')
  echo "::error title=$title::$msg"
fi
rm -f "$log"
exit "$status"
