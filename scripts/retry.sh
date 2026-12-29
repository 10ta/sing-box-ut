#!/usr/bin/env bash
# Run a command that only talks to the network, up to 4 times: a hiccup of a
# server must not fail a build. Never for a build or a test: those that pass
# only sometimes are broken.
#
# usage: scripts/retry.sh COMMAND [ARG...]
set -uo pipefail
for attempt in 1 2 3 4; do
  "$@" && exit 0
  status=$?
  [ "$attempt" = 4 ] || { echo "retry: failed ($status), again in $((attempt * 10)) s: ${*:1:4}" >&2; sleep $((attempt * 10)); }
done
exit "$status"
