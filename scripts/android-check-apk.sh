#!/usr/bin/env bash
# Check that R8 left the client's stubs of hidden system classes alone: each
# file under app/src/main/java/android/ stands for a class the device provides,
# and code that uses a renamed or removed stub fails there (the silent update
# install did, with a ClassCastException). Only a release build shows it.
#
# usage: scripts/android-check-apk.sh CLIENT_DIR APK
set -euo pipefail
stubs=$1/app/src/main/java; apk=$2
dex=$(mktemp); trap 'rm -f "$dex"' EXIT
unzip -p "$apk" 'classes*.dex' > "$dex"
missing=; n=0
while IFS= read -r file; do
  class=${file#"$stubs"/}; class=${class%.java}; n=$((n + 1))
  grep -qaF "L$class;" "$dex" || missing+=" $class"
done < <(find "$stubs/android" -name '*.java')
[ "$n" -gt 0 ] || { echo "::error::no stubs under $stubs/android; update android/keep-rules.pro and this check" >&2; exit 1; }
[ -z "$missing" ] || { echo "::error::R8 renamed or removed$missing; add them to android/keep-rules.pro" >&2; exit 1; }
echo "android-check-apk: $n system class stubs kept"
