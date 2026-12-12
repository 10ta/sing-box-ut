#!/usr/bin/env bash
# Point the Android client's update check at this repository's releases.
# Copies android/overlay/ over the client (GitHubUpdateChecker.kt, which the
# settings page, the startup check and the background UpdateWorker all call)
# and fills in the repository. Fails when upstream's checker no longer has the
# signature the replacement implements: a change upstream is noticed here
# rather than as a Kotlin error, or not at all.
#
# usage: scripts/android-update.sh CLIENT_DIR REPOSITORY   (work/clients/android 10ta/sing-box-ut)
set -euo pipefail
client=$(cd "$1" && pwd); repo=$2
case "$repo" in */*) ;; *) echo "android-update: repository must be OWNER/NAME, got \"$repo\"" >&2; exit 1 ;; esac
overlay="$(cd "$(dirname "$0")/.." && pwd)/android/overlay"
rel=app/src/github/java/io/nekohasekai/sfa/vendor/GitHubUpdateChecker.kt
sig='fun checkUpdate(track: UpdateTrack, githubToken: String): UpdateInfo?'

[ -f "$client/$rel" ] || { echo "android-update: $client/$rel is gone; update android/overlay and this script" >&2; exit 1; }
grep -qF "$sig" "$client/$rel" || { echo "android-update: upstream's checker no longer has \"$sig\"; update android/overlay" >&2; exit 1; }

cp -R "$overlay/." "$client/"
sed -i "s|@UT_REPOSITORY@|$repo|" "$client/$rel"
grep -q '@UT_REPOSITORY@' "$client/$rel" && { echo "android-update: placeholder left in $rel" >&2; exit 1; }
echo "android-update: update check → https://github.com/$repo/releases"
