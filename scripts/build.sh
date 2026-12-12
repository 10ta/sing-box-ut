#!/usr/bin/env bash
# Compile sing-box from a prepared tree with upstream's release settings plus
# the XHTTP tag. Cross-compile by setting GOOS and GOARCH.
#
# Linux and Windows get upstream's full tag set, naive outbound included, in
# the pure-Go variant: no C toolchain, but naive needs libcronet.so /
# libcronet.dll at run time (scripts/fetch-cronet.sh). macOS the same with
# libcronet.dylib (scripts/make-cronet-dylib.sh), built on macOS with cgo and
# MACOSX_DEPLOYMENT_TARGET (default 12.0) so the binary runs on older macOS
# than upstream's Go allows (with the Go of upstream's setup_go_for_macos1013.sh).
# Other systems get upstream's tag set without naive.
#
# usage: scripts/build.sh TREE OUTPUT [VERSION]
#   TREE     prepared source tree (scripts/prepare.sh output)
#   OUTPUT   path of the binary to write
#   VERSION  version string to embed; default: <upstream tag without v>-ut
set -euo pipefail
tree=$(cd "$1" && pwd)
mkdir -p "$(dirname "$2")"
output=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
version=${3:-}
if [ -z "$version" ]; then
  version=$(sed -n 's/^UPSTREAM_REF=v\{0,1\}//p' "$tree/.ut-refs")-ut
fi
cgo=0
case ${GOOS:-$(go env GOOS)} in
  linux) tags="$(cat "$tree/release/DEFAULT_BUILD_TAGS"),with_purego" ;;
  windows) tags=$(cat "$tree/release/DEFAULT_BUILD_TAGS_WINDOWS") ;;
  darwin)
    # Apple's linker writes the minimum macOS version from this (upstream's
    # legacy macOS build does the same); it needs cgo.
    cgo=1
    export MACOSX_DEPLOYMENT_TARGET=${MACOSX_DEPLOYMENT_TARGET:-12.0}
    tags="$(cat "$tree/release/DEFAULT_BUILD_TAGS"),with_purego"
    # sing-usbip's macOS host uses IOUSBHostControllerInterface (macOS 15),
    # which clang refuses below that target; upstream's legacy build drops it too.
    if [ "${MACOSX_DEPLOYMENT_TARGET%%.*}" -lt 15 ]; then
      tags=$(printf '%s' "$tags" | sed 's/,with_usbip//')
    fi ;;
  *) tags=$(cat "$tree/release/DEFAULT_BUILD_TAGS_OTHERS") ;;
esac
tags="$tags,with_xhttp"
cd "$tree"
CGO_ENABLED=$cgo go build -trimpath -tags "$tags" \
  -ldflags "-X github.com/sagernet/sing-box/constant.Version=$version $(cat release/LDFLAGS) -s -w -buildid=" \
  -o "$output" ./cmd/sing-box
echo "build: $output ($version, ${GOOS:-$(go env GOOS)}/${GOARCH:-$(go env GOARCH)})"
