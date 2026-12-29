#!/usr/bin/env bash
# Run tests that also measure something: their numbers go into a public notice
# (job logs need admin rights through the API), and a failed test fails the step.
#
# usage: scripts/ci-numbers.sh TITLE TEST_FILE_PATTERN RUN_PATTERN PACKAGE   (in the prepared tree)
set -uo pipefail
title=$1 files=$2 run=$3 package=$4
log=$(mktemp)
go test -count=1 -v -run "$run" -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" \
  -ldflags "$(cat release/LDFLAGS)" "$package" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
level=notice; [ "$status" = 0 ] || level=error
grep -E -e "--- (PASS|FAIL)|^FAIL|panic:|($files)_test\.go:[0-9]+:" "$log" |
  sed ':a;N;$!ba;s/%/%25/g;s/\r/%0D/g;s/\n/%0A/g' | sed "s/^/::$level title=$title::/"
rm -f "$log"
exit "$status"
