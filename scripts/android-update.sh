#!/usr/bin/env bash
# Point the Android client's update check at this repository's releases, and
# install updates through the system installer. Copies android/overlay/ over
# the client and fills in the repository:
#   GitHubUpdateChecker.kt     what the settings page, the startup check and
#                              the background UpdateWorker all call
#   SystemPackageInstaller.kt  the "package installer" method: checks the
#                              downloaded APK and hands it to the system installer
#   ApkInstaller.kt            upstream's, except that the package installer
#                              method no longer stops the VPN first, and is
#                              used whenever "Silent Install" is off
# and appends android/keep-rules.pro to the client's R8 rules, without which
# the root and Shizuku installs fail in a release build.
# Fails when an upstream file no longer has the signatures its replacement
# implements: a change upstream is noticed here rather than as a Kotlin error,
# or not at all.
#
# usage: scripts/android-update.sh CLIENT_DIR REPOSITORY   (work/clients/android 10ta/sing-box-ut)
set -euo pipefail
client=$(cd "$1" && pwd); repo=$2
case "$repo" in */*) ;; *) echo "android-update: repository must be OWNER/NAME, got \"$repo\"" >&2; exit 1 ;; esac
android="$(cd "$(dirname "$0")/.." && pwd)/android"
overlay=$android/overlay
rules=app/proguard-rules.pro
vendor=app/src/github/java/io/nekohasekai/sfa/vendor
rel=$vendor/GitHubUpdateChecker.kt

need() { # FILE SIGNATURE
  [ -f "$client/$1" ] || { echo "android-update: $client/$1 is gone; update android/overlay and this script" >&2; exit 1; }
  grep -qF -- "$2" "$client/$1" || { echo "android-update: upstream's $1 no longer has \"$2\"; update android/overlay" >&2; exit 1; }
}
need "$rel" 'fun checkUpdate(track: UpdateTrack, githubToken: String): UpdateInfo?'
# The libbox calls the replacement makes, as upstream's checker makes them
# (sing-ffi bindings since 1.15.0-beta.3; gomobile's Libbox.* before).
need "$rel" 'import io.nekohasekai.libbox.newHTTPClient'
need "$rel" 'it.getContent()'
need "$vendor/SystemPackageInstaller.kt" 'fun install(context: Context, apkFile: File)'
need "$vendor/SystemPackageInstaller.kt" 'fun canSystemSilentInstall(): Boolean'
# ApkInstaller.kt is replaced whole: upstream's must still be the one copied
# (same API, same installers called), or the replacement drops a change.
inst=app/src/other/java/io/nekohasekai/sfa/vendor/ApkInstaller.kt
for sig in 'enum class InstallMethod' 'PACKAGE_INSTALLER,' 'SHIZUKU,' 'ROOT,' \
  'private suspend fun stopServiceIfRunning()' 'fun getConfiguredMethod(): InstallMethod' \
  'suspend fun install(context: Context, apkFile: File, method: InstallMethod = getConfiguredMethod())' \
  'InstallMethod.SHIZUKU -> ShizukuInstaller.install(apkFile)' 'InstallMethod.ROOT -> RootInstaller.install(apkFile)' \
  'InstallMethod.PACKAGE_INSTALLER -> SystemPackageInstaller.install(context, apkFile)' \
  'fun canSystemSilentInstall(): Boolean = SystemPackageInstaller.canSystemSilentInstall()' \
  'suspend fun canSilentInstall(): Boolean' 'XposedActivation.isActivated(Application.application)' \
  'InstallMethod.valueOf(Settings.silentInstallMethod)'; do
  need "$inst" "$sig"
done
[ "$(grep -c . "$client/$inst")" -le 70 ] || { echo "android-update: upstream's $inst grew; compare it with android/overlay's copy" >&2; exit 1; }
# What SystemPackageInstaller uses of upstream's update state.
need app/src/main/java/io/nekohasekai/sfa/update/UpdateState.kt 'val cachedApkFile = mutableStateOf<File?>(null)'
need app/src/main/java/io/nekohasekai/sfa/database/Settings.kt 'var cachedApkPath by'
# The replacement installer serves the APK through this FileProvider.
# shellcheck disable=SC2016 # the literal ${applicationId} of the manifest
need app/src/main/AndroidManifest.xml 'android:authorities="${applicationId}.cache"'
need app/src/main/res/xml/cache_paths.xml '<cache-path'
# The release build must read the rules file that is appended to.
need app/build.gradle.kts '"proguard-rules.pro"'
need "$rules" '-keep class'

cp -R "$overlay/." "$client/"
cat "$android/keep-rules.pro" >> "$client/$rules"
sed -i "s|@UT_REPOSITORY@|$repo|" "$client/$rel"
grep -q '@UT_REPOSITORY@' "$client/$rel" && { echo "android-update: placeholder left in $rel" >&2; exit 1; }
echo "android-update: update check → https://github.com/$repo/releases; installs through the system installer"
