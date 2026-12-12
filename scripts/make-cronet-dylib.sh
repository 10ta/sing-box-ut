#!/usr/bin/env bash
# Link libcronet.dylib for the naive outbound on macOS, from the static
# library cronet-go ships for this tag. Built with with_purego, sing-box loads
# it at run time from beside the binary, as on Linux and Windows: the library
# needs macOS 13 (Chromium dropped 12), the binary does not, so on macOS 12
# only the naive outbound is missing. Link flags come from cronet-go's own
# cgo file, so they follow upstream. Runs on macOS (Xcode's clang).
#
# usage: scripts/make-cronet-dylib.sh TREE ARCH OUT
set -euo pipefail
tree=$(cd "$1" && pwd); arch=$2; out=$3
case $arch in
  amd64) clang_arch=x86_64 ;;
  arm64) clang_arch=arm64 ;;
  *) echo "make-cronet-dylib: unknown arch $arch" >&2; exit 1 ;;
esac
module=github.com/sagernet/cronet-go/lib/darwin_$arch
cd "$tree"
go mod download "$module"
dir=$(go list -m -f '{{.Dir}}' "$module")
[ -f "$dir/libcronet.a" ] || { echo "make-cronet-dylib: no libcronet.a in $dir" >&2; exit 1; }
flags=$(sed -n 's|^// #cgo LDFLAGS: ||p' "$dir/libcronet_cgo.go" | sed "s|\${SRCDIR}|$dir|g")
[ -n "$flags" ] || { echo "make-cronet-dylib: no #cgo LDFLAGS in $dir/libcronet_cgo.go" >&2; exit 1; }
# The archive's own minimum (13.0, from its objects) applies anyway; say it.
min=13.0
mkdir -p "$(dirname "$out")"
# -all_load keeps every Cronet symbol, which purego looks up by name.
# shellcheck disable=SC2086
clang -dynamiclib -arch "$clang_arch" -mmacosx-version-min="$min" \
  -install_name @loader_path/libcronet.dylib \
  -Wl,-all_load $flags -lc++ -Wl,-dead_strip_dylibs \
  -o "$out"
nm -gU "$out" | grep -q ' _Cronet_Engine_Create$' || { echo "make-cronet-dylib: Cronet_Engine_Create not exported" >&2; exit 1; }
echo "make-cronet-dylib: $out ($(du -h "$out" | cut -f1), $(sed -n 's/^const Version = "\(.*\)"/\1/p' "$dir/libcronet_cgo.go"), macOS $min+)"
