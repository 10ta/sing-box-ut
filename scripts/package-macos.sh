#!/usr/bin/env bash
# Pack the macOS archive: one folder, sing-box-ut/, that installs itself as a
# launchd service and updates itself in place (macos/: the .command files,
# settings.conf, the guide and .ut/ with the scripts). The folder has no
# version in its name, unlike the other archives: it is kept and updated, so a
# versioned name would go stale with the first update.
#
# usage: scripts/package-macos.sh TREE BIN_DIR ARCH VERSION REPOSITORY OUT
#   BIN_DIR     holds sing-box and libcronet.dylib
#   REPOSITORY  owner/name the installed copy takes its updates from
set -euo pipefail
tree=$(cd "$1" && pwd); bin=$(cd "$2" && pwd); arch=$3; version=${4#v}; repo=$5; out=$6
src="$(cd "$(dirname "$0")/.." && pwd)/macos"
case "$repo" in */*) ;; *) echo "package-macos: repository must be OWNER/NAME, got \"$repo\"" >&2; exit 1 ;; esac
owner=$(printf '%s' "${repo%%/*}" | tr '[:upper:]' '[:lower:]' | tr -c 'a-z0-9\n-' '-')
label="io.github.$owner.sing-box-ut"

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
dir="$stage/sing-box-ut"
mkdir -p "$dir/.ut"
cp "$bin/sing-box" "$bin/libcronet.dylib" "$tree/LICENSE" "$dir/"
cp "$src"/*.command "$src/settings.conf" "$src/使用说明.txt" "$dir/"
cp "$src"/ut/*.sh "$dir/.ut/"
printf '%s\n' "$version" > "$dir/VERSION"
sed -e "s|@UT_REPOSITORY@|$repo|" -e "s|@UT_LABEL@|$label|" -e "s|@UT_ARCH@|$arch|" \
  "$src/ut/common.sh" > "$dir/.ut/common.sh"
if grep -q '@UT_' "$dir/.ut/common.sh"; then
  echo "package-macos: placeholder left in common.sh" >&2; exit 1
fi
chmod 755 "$dir/sing-box" "$dir"/*.command "$dir"/.ut/*.sh
chmod 644 "$dir/libcronet.dylib" "$dir/LICENSE" "$dir/VERSION" "$dir/settings.conf" "$dir/使用说明.txt"
mkdir -p "$(dirname "$out")"
out=$(cd "$(dirname "$out")" && pwd)/$(basename "$out")
# No ._ AppleDouble files from extended attributes when packed on macOS.
(cd "$stage" && COPYFILE_DISABLE=1 tar -czf "$out" sing-box-ut)
echo "package-macos: $out ($label, updates from $repo, $arch)"
