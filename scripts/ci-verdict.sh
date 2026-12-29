#!/usr/bin/env bash
# The one answer of a build run, printed by its last job: OK, or what is wrong.
# There is nothing in between: green asks for nothing, red has to be looked at.
#
# Wrong is any job that failed or ran out of time (GitHub calls that
# "cancelled"), and a job that was asked for but did not run although nothing
# before it failed: a mistake in build.yml's conditions, which GitHub shows as
# green. A macOS package that waits for a free runner is OK: macos-remote.sh
# fails by itself once that takes too long.
#
# Environment: NEEDS, the calling job's needs as JSON (toJSON(needs)).
set -euo pipefail

wrong=$(jq -r '
  . as $n
  | ($n.resolve.outputs // {}) as $o
  | (($o.jobs // "") | split(" ")) as $jobs
  | ($o.mode != "test" and $o.publish == "true"
     and ($o.mode != "candidate" or $n.promote.outputs.promoted == "true")) as $publishing
  | def asked($name): $jobs | index([$name]) != null;
    [to_entries[] | select(.value.result != "success" and .value.result != "skipped")
      | "\(.key): \(if .value.result == "cancelled" then "timed out or cancelled" else "failed" end)"]
  | if . != [] then .[] else
      [ "resolve",
        (if $o.mode != "backfill" then "test", "binaries", "interop" else empty end),
        (if $o.mode == "candidate" then "promote" else empty end),
        (if asked("android") then "android", (if $publishing then "attach-android" else empty end) else empty end),
        (if asked("sfw") then "windows-client-source", "windows-client" else empty end),
        (if asked("macos") then "macos-source", "macos" else empty end),
        (if $publishing and ([$n.macos.outputs // {} | .[] | select(. == "true")] != []) then "attach-macos" else empty end),
        (if asked("dashboard") then "dashboard" else empty end),
        (if $publishing and ($o.mode != "backfill" or asked("sfw")) then "release" else empty end)
      ] | .[] | select($n[.].result != "success") | "\(.): did not run"
    end' <<< "$NEEDS")

if [ -n "$wrong" ]; then
  while IFS= read -r line; do echo "::error title=Has to be fixed::$line"; done <<< "$wrong"
  exit 1
fi
echo "OK: nothing to do"
jq -r '.macos.outputs // {} | to_entries[] | select(.value == "waiting")
  | "macOS \(.key): GitHub has no runner free, the update workflow builds it later"' <<< "$NEEDS"
