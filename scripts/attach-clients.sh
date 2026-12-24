#!/usr/bin/env bash
# The client packages of a release: what its notes say about them, and
# attaching one that was built after the release was published. The release
# does not wait for the slow ones (build.yml: Android, macOS); each is
# attached as soon as it is ready.
#
# usage: scripts/attach-clients.sh notes < FILE_NAMES   print the notes' client paragraphs
#        scripts/attach-clients.sh refresh FILE_NAMES < NOTES
#                                                       print NOTES with those paragraphs up to date
#        scripts/attach-clients.sh attach TAG FILE...   upload, then refresh the release's notes
#                                                       (GH_TOKEN, GITHUB_REPOSITORY)
# FILE_NAMES: the release's files, one per line.
set -euo pipefail

client_notes() { # FILE_NAMES
  local names=$1 macos="" arch
  if grep -q '_android_arm64.*\.apk$' <<< "$names"; then
    echo "Android APK: included."
  else
    echo "Android APK: not here yet. It takes longer to build than the rest and is attached a few minutes after the release; if its build fails, the update workflow tries again."
  fi
  echo
  if grep -q '^SFW_.*\.exe$' <<< "$names"; then
    echo "Windows client (SFW, \`SFW_*.exe\`): upstream's native client (sing-box-for-windows), its core is this build. Signed with a self-signed certificate unless the repository has one configured: Windows SmartScreen warns on first run."
  else
    echo "Windows client (SFW): not built in this run (usually the Windows client has not caught up with this sing-box version yet). The daily update retries and attaches it here."
  fi
  echo
  for arch in amd64 arm64; do
    ! grep -qx "sing-box_darwin_$arch.tar.gz" <<< "$names" || macos+=" $arch"
  done
  if [ -n "$macos" ]; then
    echo "macOS (\`sing-box_darwin_*.tar.gz\`): included for$macos. Unpack, right-click \`安装.command\` → Open: a service that starts at boot and updates its config and itself. Runs on macOS 12 and later; the naive outbound needs macOS 13."
  fi
  if [ "$macos" != " amd64 arm64" ]; then
    [ -z "$macos" ] || echo
    echo "macOS packages not included yet are built separately and attached here; when GitHub has no macOS runner free, the daily update tries again."
  fi
}

refresh() { # FILE_NAMES, notes on stdin
  # The first client paragraph gives way to the new ones, the others go. Lines
  # inside ``` fences are the commit message and stay.
  CLIENTS=$(client_notes "$1") awk '
    { sub(/\r$/, "") }
    /^```/ { fence = !fence }
    !fence && /^(Android APK: |Windows client \(SFW|macOS \(`|macOS packages not included yet)/ {
      if (!done) { print ENVIRON["CLIENTS"]; done = 1 } else skip = 1
      next
    }
    skip && /^$/ { skip = 0; next }
    { skip = 0; print }
    END { if (!done) { print ""; print ENVIRON["CLIENTS"] } }'
}

retry() { # COMMAND...: GitHub's API fails now and then
  local attempt
  for attempt in 1 2 3 4 5; do
    "$@" && return 0
    [ "$attempt" != 5 ] || break
    echo "::warning::attempt $attempt failed, retrying in $((attempt * 15))s: ${*:1:3}" >&2
    sleep $((attempt * 15))
  done
  echo "::error::failed 5 times: ${*:1:3}" >&2
  return 1
}

case ${1:-} in
  notes) client_notes "$(cat)" ;;
  refresh) refresh "$2" ;;
  attach)
    tag=$2; shift 2
    retry gh release upload "$tag" "$@" --clobber --repo "$GITHUB_REPOSITORY"
    release=$(retry gh release view "$tag" --repo "$GITHUB_REPOSITORY" --json assets,body)
    notes=$(mktemp)
    jq -r .body <<< "$release" | refresh "$(jq -r '.assets[].name' <<< "$release")" > "$notes"
    retry gh release edit "$tag" --repo "$GITHUB_REPOSITORY" --notes-file "$notes"
    rm -f "$notes"
    echo "attach-clients: $tag now has: ${*##*/}" ;;
  *) sed -n '2,14s/^# \{0,1\}//p' "$0" >&2; exit 2 ;;
esac
