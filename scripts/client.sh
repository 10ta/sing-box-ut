#!/usr/bin/env bash
# Check out one of upstream's clients inside a prepared tree, at the commit that
# matches the sing-box version being built, with its submodules:
#   android   SFA (SagerNet/sing-box-for-android)
#   windows   SFW, the native client since sing-box 1.15.0-beta.2 (WinUI app,
#             Windows service, Libbox.dll). It builds Libbox.dll from this tree
#             (make -C clients/windows libbox runs `make lib_windows` in ../..),
#             so the core carries our patches.
#   desktop   only for its submodule, the web dashboard, which the dashboard job
#             patches and publishes
#
# The submodule commit upstream pins is only right for stable tags. For
# prereleases upstream builds the client's "dev" branch, whose history carries
# one "Bump version <version>" commit per sing-box release; an older or newer
# client does not compile against that libbox. Upstream also rewrites dev, and
# then older "Bump version" commits are gone from it. So, in order:
#   1. the commit NAME-client.ref names for this version (fetched by SHA);
#   2. the dev commit titled "Bump version <version>";
#   3. that commit among the dev heads upstream's force pushes replaced
#      (scripts/find-bump-commit.sh, GitHub's activity API);
#   4. stable versions only: the pinned commit.
# A prerelease with none of 1 to 3 fails here: the pinned client would only fail
# later in the build (in Kotlin, "does not implement abstract members").
#
# usage: scripts/client.sh android|windows|desktop TREE
set -euo pipefail
name=$1
scripts=$(cd "$(dirname "$0")" && pwd)
retry=$scripts/retry.sh
tree=$(cd "$2" && pwd)
say="$name-client"; ref_file="$name-client.ref"
[ -f "$scripts/../$ref_file" ] || { echo "client: no $ref_file; the clients are android, windows and desktop" >&2; exit 1; }
version=$(sed -n 's/^UPSTREAM_REF=v\{0,1\}//p' "$tree/.ut-refs")
[ -n "$version" ] || { echo "$say: no UPSTREAM_REF in $tree/.ut-refs" >&2; exit 1; }
grep -q "clients/$name" "$tree/.gitmodules" || { echo "$say: sing-box $version has no clients/$name" >&2; exit 1; }

"$retry" git -C "$tree" submodule update --init --depth 1 "clients/$name"
client="$tree/clients/$name"
pinned=$(git -C "$client" rev-parse HEAD)

want="Bump version $version"
ref=$(awk -v v="$version" '$1 == v { print $2; exit }' "$scripts/../$ref_file")
if [ -n "$ref" ]; then
  "$retry" git -C "$client" fetch -q --depth 1 origin "$ref"
  git -C "$client" -c advice.detachedHead=false checkout -q "$ref"
  subject=$(git -C "$client" log -1 --format=%s)
  echo "$say: $ref_file commit for $version: $ref ($subject)"
  [ "$subject" = "$want" ] || { echo "::error::$ref_file: $ref is \"$subject\", not \"$want\"" >&2; exit 1; }
else
  "$retry" git -C "$client" fetch -q --depth 300 origin dev
  match=$(git -C "$client" log --format='%H %s' FETCH_HEAD |
    awk -v want="$want" '{ hash = $1; sub(/^[^ ]+ /, ""); if ($0 == want && found == "") found = hash } END { print found }')
  if [ -n "$match" ]; then
    git -C "$client" -c advice.detachedHead=false checkout -q "$match"
    echo "$say: dev commit for $version: $match"
  elif match=$("$scripts/find-bump-commit.sh" "SagerNet/sing-box-for-$name" "$client" "$want") && [ -n "$match" ]; then
    git -C "$client" -c advice.detachedHead=false checkout -q "$match"
    echo "$say: \"$want\" is no longer on dev; found it among dev's earlier heads: $match"
    echo "::notice::$say: $version uses $match (removed from dev by a force push); add \"$version $match\" to $ref_file to pin it"
  elif [ "${version#*-}" = "$version" ]; then
    echo "$say: no \"$want\" on dev, using the pinned commit $pinned (stable version)"
  else
    echo "$say: no \"$want\" on the client's dev branch, and $ref_file has no entry for $version." >&2
    echo "$say: the pinned commit $pinned is for stable versions and does not match this core." >&2
    echo "$say: add \"$version <SHA>\" to $ref_file (see the file for where to find the SHA)." >&2
    exit 1
  fi
fi
"$retry" git -C "$client" submodule update --init --recursive --depth 1
echo "$say: $(git -C "$client" log -1 --format='%h %s')"
