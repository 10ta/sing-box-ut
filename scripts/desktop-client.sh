#!/usr/bin/env bash
# Check out sing-box-for-desktop inside a prepared tree, at the commit that
# matches the sing-box version being built, with its submodules: the web
# dashboard, which the dashboard job patches and publishes. The native Windows
# client is selected separately by windows-client.sh.
#
# Same rules as android-client.sh: the commit upstream pins is only right for
# stable tags; for alpha tags upstream builds the client's "dev" branch, which
# carries one "Bump version <version>" commit per sing-box release (its
# version.json names the version and the Go release the client builds with).
# In order:
#   1. the commit desktop-client.ref names for this version (fetched by SHA);
#   2. the dev commit titled "Bump version <version>";
#   3. that commit among the dev heads upstream's force pushes replaced
#      (scripts/find-bump-commit.sh, GitHub's activity API);
#   4. stable versions only: the pinned commit.
#
# usage: scripts/desktop-client.sh TREE
set -euo pipefail
retry=$(cd "$(dirname "$0")" && pwd)/retry.sh
tree=$(cd "$1" && pwd)
version=$(sed -n 's/^UPSTREAM_REF=v\{0,1\}//p' "$tree/.ut-refs")
[ -n "$version" ] || { echo "desktop-client: no UPSTREAM_REF in $tree/.ut-refs" >&2; exit 1; }

"$retry" git -C "$tree" submodule update --init --depth 1 clients/desktop
client="$tree/clients/desktop"
pinned=$(git -C "$client" rev-parse HEAD)

want="Bump version $version"
ref=$(awk -v v="$version" '$1 == v { print $2; exit }' "$(dirname "$0")/../desktop-client.ref" 2>/dev/null || true)
if [ -n "$ref" ]; then
  "$retry" git -C "$client" fetch -q --depth 1 origin "$ref"
  git -C "$client" -c advice.detachedHead=false checkout -q "$ref"
  subject=$(git -C "$client" log -1 --format=%s)
  echo "desktop-client: desktop-client.ref commit for $version: $ref ($subject)"
  [ "$subject" = "$want" ] || { echo "::error::desktop-client.ref: $ref is \"$subject\", not \"$want\"" >&2; exit 1; }
else
  "$retry" git -C "$client" fetch -q --depth 300 origin dev
  match=$(git -C "$client" log --format='%H %s' FETCH_HEAD |
    awk -v want="$want" '{ hash = $1; sub(/^[^ ]+ /, ""); if ($0 == want && found == "") found = hash } END { print found }')
  if [ -n "$match" ]; then
    git -C "$client" -c advice.detachedHead=false checkout -q "$match"
    echo "desktop-client: dev commit for $version: $match"
  elif match=$("$(dirname "$0")/find-bump-commit.sh" SagerNet/sing-box-for-desktop "$client" "$want") && [ -n "$match" ]; then
    git -C "$client" -c advice.detachedHead=false checkout -q "$match"
    echo "desktop-client: \"$want\" is no longer on dev; found it among dev's earlier heads: $match"
    echo "::notice::desktop-client: $version uses $match (removed from dev by a force push); add \"$version $match\" to desktop-client.ref to pin it"
  elif [ "${version#*-}" = "$version" ]; then
    echo "desktop-client: no \"$want\" on dev, using the pinned commit $pinned (stable version)"
  else
    echo "desktop-client: no \"$want\" on the client's dev branch, and desktop-client.ref has no entry for $version." >&2
    echo "desktop-client: the pinned commit $pinned is for stable versions and does not match this daemon." >&2
    echo "desktop-client: add \"$version <SHA>\" to desktop-client.ref (see the file for where to find the SHA)." >&2
    exit 1
  fi
fi
"$retry" git -C "$client" submodule update --init --recursive --depth 1
echo "desktop-client: version.json: $(tr -d '\n ' < "$client/version.json")"
