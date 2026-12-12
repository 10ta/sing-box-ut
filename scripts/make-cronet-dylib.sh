#!/usr/bin/env bash
# Link libcronet.dylib for the naive outbound on macOS, from the static
# library cronet-go ships for this tag. Built with with_purego, sing-box loads
# it at run time from beside the binary, as on Linux and Windows: the library
# needs macOS 13 (Chromium dropped 12), the binary does not, so on macOS 12
# only the naive outbound is missing. Runs on macOS (Xcode's clang).
#
# The link flags come from cronet-go's cgo file, and the exported symbols are
# exactly the ones its purego loader looks up (internal/cronet/loader_unix.go):
# each is forced in with -u, so only the archive members they need are linked
# (-all_load would pull all of Chromium's objects), and each is checked.
#
# usage: scripts/make-cronet-dylib.sh TREE ARCH OUT
set -euo pipefail
tree=$(cd "$1" && pwd); arch=$2; out=$3
case $arch in
  amd64) clang_arch=x86_64 ;;
  arm64) clang_arch=arm64 ;;
  *) echo "make-cronet-dylib: unknown arch $arch" >&2; exit 1 ;;
esac
mkdir -p "$(dirname "$out")"
out=$(cd "$(dirname "$out")" && pwd)/$(basename "$out")
cd "$tree"
lib_module=github.com/sagernet/cronet-go/lib/darwin_$arch
go mod download "$lib_module" github.com/sagernet/cronet-go
lib=$(go list -m -f '{{.Dir}}' "$lib_module")
src=$(go list -m -f '{{.Dir}}' github.com/sagernet/cronet-go)
[ -f "$lib/libcronet.a" ] || { echo "make-cronet-dylib: no libcronet.a in $lib" >&2; exit 1; }
flags=$(sed -n 's|^// #cgo LDFLAGS: ||p' "$lib/libcronet_cgo.go" | sed "s|\${SRCDIR}|$lib|g")
[ -n "$flags" ] || { echo "make-cronet-dylib: no #cgo LDFLAGS in $lib/libcronet_cgo.go" >&2; exit 1; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
grep -o 'registerFunc([^,]*, "[A-Za-z_0-9]*"' "$src/internal/cronet/loader_unix.go" |
  sed 's/.*"\(.*\)"$/_\1/' | sort -u > "$work/exports"
count=$(wc -l < "$work/exports" | tr -d ' ')
[ "$count" -gt 100 ] || { echo "make-cronet-dylib: only $count symbols found in loader_unix.go" >&2; exit 1; }
undefined=()
while read -r sym; do undefined+=("-Wl,-u,$sym"); done < "$work/exports"

# The archive's objects say macOS 13.0; the library claims the same.
min=13.0
# shellcheck disable=SC2086 # flags is a list
clang -dynamiclib -arch "$clang_arch" -mmacosx-version-min="$min" \
  -install_name @loader_path/libcronet.dylib \
  "${undefined[@]}" -Wl,-exported_symbols_list,"$work/exports" \
  $flags -lc++ -Wl,-dead_strip_dylibs \
  -o "$out"

nm -gUj "$out" | sort -u > "$work/exported"
missing=$(comm -23 "$work/exports" "$work/exported")
[ -z "$missing" ] || { echo "make-cronet-dylib: not exported:" >&2; printf '%s\n' "$missing" >&2; exit 1; }
echo "make-cronet-dylib: $out ($(du -h "$out" | cut -f1), Cronet $(sed -n 's/^const Version = "\(.*\)"/\1/p' "$lib/libcronet_cgo.go"), $count symbols, macOS $min+)"
