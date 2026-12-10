#!/usr/bin/env bash
# Make a prepared tree report this release's version (1.15.0-alpha.17-ut.7)
# instead of the upstream tag's, for the builds that take the version from
# git rather than from build.sh: libbox (SFA's core version) and build_boxdd
# (SFW's daemon) both use `git describe --tags`. Replaces the tags on HEAD with
# v<VERSION>, so describe has a single answer. Run it after desktop-client.sh
# (it also sets the desktop client's version.json, the version SFW's window and
# installer show) and nowhere else: prepare.sh's tree stays the upstream tag.
#
# usage: scripts/set-version.sh TREE VERSION
set -euo pipefail
tree=$(cd "$1" && pwd); version=${2#v}
[ -n "$version" ] || { echo "set-version: no version" >&2; exit 1; }

for tag in $(git -C "$tree" tag --points-at HEAD); do
  git -C "$tree" tag -d "$tag" >/dev/null
done
git -C "$tree" tag "v$version"
described=$(git -C "$tree" describe --tags)
[ "$described" = "v$version" ] || { echo "set-version: git describe says $described, not v$version" >&2; exit 1; }
echo "set-version: git describe: $described"

json="$tree/clients/desktop/version.json"
if [ -f "$json" ]; then
  # "version" only, not "go_version" (its key ends in _version", not "version").
  sed -i "s/\"version\": *\"[^\"]*\"/\"version\": \"$version\"/" "$json"
  grep -q "\"version\": \"$version\"" "$json" || { echo "set-version: could not set the version in $json" >&2; exit 1; }
  echo "set-version: version.json: $(tr -d '\n ' < "$json")"
fi
