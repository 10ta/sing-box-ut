#!/usr/bin/env bash
# Build one macOS package in a run of its own (macos.yml) and wait for it.
#
# GitHub fails a job that gets no runner within 15 minutes, and has none free
# for hours at times. That failure cannot be told from a broken build, nor
# caught in the same run. So this Linux job starts the macOS run, takes it back
# (cancels and deletes it) while it still waits for a runner, and tries the
# next label. What is left has one meaning: exit 0 and built=true with the
# package, exit 0 and built=waiting when there was no runner (the update
# workflow tries again every few hours), exit 1 when something needs fixing:
# the build failed, releases have gone without the package for MAX_DAYS, or a
# test run (MODE=test) could not test it.
#
# usage: scripts/macos-remote.sh ARCH OUT_DIR
# Environment: GH_TOKEN (actions: write), GITHUB_REPOSITORY, GITHUB_REF_NAME,
#   GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_OUTPUT, MODE, SOURCE_SHA, VERSION
set -euo pipefail
arch=$1 out=$2
export GH_REPO=$GITHUB_REPOSITORY
MAX_DAYS=${MAX_DAYS:-3}
START_WITHIN=${START_WITHIN:-600} # seconds; GitHub gives up after 900
rounds=1
[ "$MODE" != test ] || rounds=3

# Intel packages are built on Intel: another pool of machines, and no Rosetta.
case $arch in
  amd64) runners="macos-15-intel macos-26-intel" ;;
  arm64) runners="macos-latest macos-15" ;;
  *) echo "macos-remote: unknown arch $arch" >&2; exit 1 ;;
esac

retry=$(cd "$(dirname "$0")" && pwd)/retry.sh
pause() { sleep "$1" & wait $!; } # unlike a plain sleep, ends when this job is cancelled

run=
drop() { # take back a run that has not started
  gh run cancel "$run" > /dev/null 2>&1 || true
  local n
  for n in $(seq 30); do
    [ "$(gh run view "$run" --json status --jq .status 2> /dev/null)" != completed ] || break
    sleep 4
  done
  gh api -X DELETE "repos/$GH_REPO/actions/runs/$run" > /dev/null ||
    echo "macos-remote: run $run stays in the list as cancelled"
  run=
}
trap '[ -z "$run" ] || gh run cancel "$run" > /dev/null 2>&1 || true' EXIT
trap 'exit 130' INT TERM

start() { # RUNNER REQUEST -> $run
  # "|| exit": set -e does not reach into functions called from an "if".
  "$retry" gh workflow run macos.yml --ref "$GITHUB_REF_NAME" -f arch="$arch" -f runner="$1" -f source_sha="$SOURCE_SHA" \
    -f source_run="$GITHUB_RUN_ID" -f version="$VERSION" -f request="$2" > /dev/null || exit 1
  local n
  for n in $(seq 30); do
    run=$(gh run list --workflow macos.yml --limit 50 --json databaseId,displayTitle \
      --jq ".[] | select(.displayTitle | endswith(\" $2\")) | .databaseId" | sed -n 1p) || run=
    [ -z "$run" ] || return 0
    sleep 4
  done
  echo "::error::the macOS run $2 was started but does not show up"
  exit 1
}

# "waiting", "running" or the conclusion. A job GitHub gave up on has no steps.
state() {
  gh run view "$run" --json jobs --jq '.jobs[0] // {status: "queued"}
    | if .status == "completed" then (if (.steps | length) == 0 and .conclusion != "success" then "norunner" else .conclusion end)
      elif .status == "in_progress" then "running" else "waiting" end'
}

try() { # RUNNER REQUEST -> 0 built, 1 no runner; exits on a failed build
  start "$1" "$2"
  echo "macos-remote: $arch on $1: $GITHUB_SERVER_URL/$GH_REPO/actions/runs/$run"
  local begun=$SECONDS now lost=0
  while :; do
    if now=$(state 2> /dev/null); then lost=0; else
      # Up to 10 minutes without an answer from the API.
      lost=$((lost + 1)) now=unknown
      [ "$lost" -lt 40 ] || { echo "::error::GitHub's API does not answer about run $run"; exit 1; }
    fi
    case $now in
      success)
        mkdir -p "$out"
        "$retry" gh run download "$run" --name darwin-package --dir "$out" || exit 1
        run=
        return 0 ;;
      norunner) drop; return 1 ;;
      waiting)
        [ $((SECONDS - begun)) -lt "$START_WITHIN" ] || { echo "macos-remote: no $1 runner in $START_WITHIN s"; drop; return 1; } ;;
      running | unknown) ;;
      *)
        pause 20 # the log is there once the run is over, not only the job
        gh run view "$run" --log-failed 2> /dev/null | cut -f3- | tail -n 150 || true
        echo "::error title=macOS $arch::the build failed ($now): $GITHUB_SERVER_URL/$GH_REPO/actions/runs/$run"
        run=
        exit 1 ;;
    esac
    pause 15
  done
}

n=0
for _ in $(seq "$rounds"); do
  for runner in $runners; do
    n=$((n + 1))
    if try "$runner" "$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT-$arch-$n"; then
      echo "$arch=true" >> "$GITHUB_OUTPUT"
      exit 0
    fi
  done
done

if [ "$MODE" = test ]; then
  echo "::error title=macOS $arch::not tested: GitHub had no macOS runner in $n tries. Run this again before merging."
  exit 1
fi
# How long have releases gone without this package? Since the first one after
# the newest that has it.
since=$("$retry" gh api "repos/$GH_REPO/releases?per_page=100" | jq -r --arg file "sing-box_darwin_$arch.tar.gz" '
  [.[] | select(.draft | not)] | sort_by(.published_at) | reverse
  | (map(any(.assets[]; .name == $file)) | index(true)) as $has
  | .[0:($has // length)] | last // empty | .published_at')
days=0
[ -z "$since" ] || days=$((($(date +%s) - $(date -d "$since" +%s)) / 86400))
if [ "$days" -ge "$MAX_DAYS" ]; then
  echo "::error title=macOS $arch::no package for $days days, as GitHub had no macOS runner free. Look for labels with free runners and change scripts/macos-remote.sh."
  exit 1
fi
echo "macos-remote: no runner free; the update workflow tries again"
echo "$arch=waiting" >> "$GITHUB_OUTPUT"
