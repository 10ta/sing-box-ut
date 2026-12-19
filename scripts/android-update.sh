#!/usr/bin/env bash
# Point the Android client's update check at this repository's releases, and
# install updates through the system installer. Copies android/overlay/ over
# the client and fills in the repository:
#   GitHubUpdateChecker.kt     what the settings page, the startup check and
#                              the background UpdateWorker all call
#   SystemPackageInstaller.kt  the "package installer" method: hands the
#                              downloaded APK to the system installer
# Fails when an upstream file no longer has the signatures its replacement
# implements: a change upstream is noticed here rather than as a Kotlin error,
# or not at all.
#
# usage: scripts/android-update.sh CLIENT_DIR REPOSITORY   (work/clients/android 10ta/sing-box-ut)
set -euo pipefail
client=$(cd "$1" && pwd); repo=$2
case "$repo" in */*) ;; *) echo "android-update: repository must be OWNER/NAME, got \"$repo\"" >&2; exit 1 ;; esac
overlay="$(cd "$(dirname "$0")/.." && pwd)/android/overlay"
vendor=app/src/github/java/io/nekohasekai/sfa/vendor
rel=$vendor/GitHubUpdateChecker.kt

need() { # FILE SIGNATURE
  [ -f "$client/$1" ] || { echo "android-update: $client/$1 is gone; update android/overlay and this script" >&2; exit 1; }
  grep -qF "$2" "$client/$1" || { echo "android-update: upstream's $1 no longer has \"$2\"; update android/overlay" >&2; exit 1; }
}
need "$rel" 'fun checkUpdate(track: UpdateTrack, githubToken: String): UpdateInfo?'
# The libbox calls the replacement makes, as upstream's checker makes them
# (sing-ffi bindings since 1.15.0-beta.3; gomobile's Libbox.* before).
need "$rel" 'import io.nekohasekai.libbox.newHTTPClient'
need "$rel" 'it.getContent()'
need "$vendor/SystemPackageInstaller.kt" 'fun install(context: Context, apkFile: File)'
need "$vendor/SystemPackageInstaller.kt" 'fun canSystemSilentInstall(): Boolean'
# The replacement installer serves the APK through this FileProvider.
# shellcheck disable=SC2016 # the literal ${applicationId} of the manifest
need app/src/main/AndroidManifest.xml 'android:authorities="${applicationId}.cache"'
need app/src/main/res/xml/cache_paths.xml '<cache-path'

cp -R "$overlay/." "$client/"
sed -i "s|@UT_REPOSITORY@|$repo|" "$client/$rel"
grep -q '@UT_REPOSITORY@' "$client/$rel" && { echo "android-update: placeholder left in $rel" >&2; exit 1; }
echo "android-update: update check → https://github.com/$repo/releases; installs through the system installer"
