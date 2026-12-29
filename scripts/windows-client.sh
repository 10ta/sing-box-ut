#!/usr/bin/env bash
# Check out sing-box-for-windows (SFW, upstream's native Windows client since
# sing-box 1.15.0-beta.2: WinUI app + Windows service + Libbox.dll) inside a
# prepared tree, at the commit that matches the sing-box version being built.
#
# Same rules as android-client.sh and desktop-client.sh: the commit upstream
# pins is only right for stable tags; for prereleases upstream builds the
# client's "dev" branch, which carries one "Bump version <version>" commit per
# sing-box release. In order:
#   1. the commit windows-client.ref names for this version (fetched by SHA);
#   2. the dev commit titled "Bump version <version>";
#   3. that commit among the dev heads upstream's force pushes replaced
#      (scripts/find-bump-commit.sh, GitHub's activity API);
#   4. stable versions only: the pinned commit.
#
# The client builds Libbox.dll from this tree (make -C clients/windows libbox
# runs `make lib_windows` in ../..), so the core carries our patches.
#
# usage: scripts/windows-client.sh TREE
set -euo pipefail
retry=$(cd "$(dirname "$0")" && pwd)/retry.sh
tree=$(cd "$1" && pwd)
version=$(sed -n 's/^UPSTREAM_REF=v\{0,1\}//p' "$tree/.ut-refs")
[ -n "$version" ] || { echo "windows-client: no UPSTREAM_REF in $tree/.ut-refs" >&2; exit 1; }
grep -q 'clients/windows' "$tree/.gitmodules" 2>/dev/null ||
  { echo "windows-client: sing-box $version has no clients/windows (the native client starts with 1.15.0-beta.2)" >&2; exit 1; }

"$retry" git -C "$tree" submodule update --init --depth 1 clients/windows
client="$tree/clients/windows"
pinned=$(git -C "$client" rev-parse HEAD)

want="Bump version $version"
ref=$(awk -v v="$version" '$1 == v { print $2; exit }' "$(dirname "$0")/../windows-client.ref" 2>/dev/null || true)
if [ -n "$ref" ]; then
  "$retry" git -C "$client" fetch -q --depth 1 origin "$ref"
  git -C "$client" -c advice.detachedHead=false checkout -q "$ref"
  subject=$(git -C "$client" log -1 --format=%s)
  echo "windows-client: windows-client.ref commit for $version: $ref ($subject)"
  [ "$subject" = "$want" ] || { echo "::error::windows-client.ref: $ref is \"$subject\", not \"$want\"" >&2; exit 1; }
else
  "$retry" git -C "$client" fetch -q --depth 300 origin dev
  match=$(git -C "$client" log --format='%H %s' FETCH_HEAD |
    awk -v want="$want" '{ hash = $1; sub(/^[^ ]+ /, ""); if ($0 == want && found == "") found = hash } END { print found }')
  if [ -n "$match" ]; then
    git -C "$client" -c advice.detachedHead=false checkout -q "$match"
    echo "windows-client: dev commit for $version: $match"
  elif match=$("$(dirname "$0")/find-bump-commit.sh" SagerNet/sing-box-for-windows "$client" "$want") && [ -n "$match" ]; then
    git -C "$client" -c advice.detachedHead=false checkout -q "$match"
    echo "windows-client: \"$want\" is no longer on dev; found it among dev's earlier heads: $match"
    echo "::notice::windows-client: $version uses $match (removed from dev by a force push); add \"$version $match\" to windows-client.ref to pin it"
  elif [ "${version#*-}" = "$version" ]; then
    echo "windows-client: no \"$want\" on dev, using the pinned commit $pinned (stable version)"
  else
    echo "windows-client: no \"$want\" on the client's dev branch, and windows-client.ref has no entry for $version." >&2
    echo "windows-client: the pinned commit $pinned is for stable versions and does not match this core." >&2
    echo "windows-client: add \"$version <SHA>\" to windows-client.ref (see the file for where to find the SHA)." >&2
    exit 1
  fi
fi
echo "windows-client: $(grep -o '<Version>[^<]*</Version>' "$client/Directory.Build.props")"
