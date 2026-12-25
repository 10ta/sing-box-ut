#!/usr/bin/env bash
# Copy the signed wintun.dll that belongs to the tree's sing-tun version, with
# its license. sing-tun loads it from beside the executable and compares its
# SHA-256 (versions before 952987e embed it and ignore the file).
#
# usage: scripts/copy-wintun.sh TREE ARCH OUT_DIR
set -euo pipefail
tree=$(cd "$1" && pwd); arch=$2; out=$3
module=github.com/sagernet/sing-tun
(cd "$tree" && go mod download "$module")
source=$(cd "$tree" && go list -m -f '{{.Dir}}' "$module")/internal/wintun
dir=$arch; [ "$arch" = 386 ] && dir=x86
for file in "$source/$dir/wintun.dll" "$source/LICENSE.txt"; do
  [ -f "$file" ] || { echo "copy-wintun: $file not found" >&2; exit 1; }
done
sum=$(sha256sum "$source/$dir/wintun.dll" | cut -d' ' -f1)
# The digest must be the one the code asks for on this architecture.
grep -qE "\"$arch\": +\"$sum\"" "$source"/*.go ||
  { echo "copy-wintun: sing-tun does not accept this wintun.dll ($arch, $sum)" >&2; exit 1; }
mkdir -p "$out"
install -m 0644 "$source/$dir/wintun.dll" "$out/wintun.dll"
install -m 0644 "$source/LICENSE.txt" "$out/LICENSE-wintun.txt"
echo "copy-wintun: $out/wintun.dll ($arch, $sum)"
