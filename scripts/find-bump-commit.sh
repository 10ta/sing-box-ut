#!/usr/bin/env bash
# Find a client's "Bump version <version>" commit that upstream's force pushes
# removed from its dev branch (seen for alpha.13, .14-.16 and .18). GitHub's
# activity API lists each push to dev with the branch head before and after
# it, and a commit no longer on any branch still fetches by its SHA. Each of
# those heads is fetched with a little history and searched for the subject.
#
# usage: scripts/find-bump-commit.sh OWNER/REPO CLIENT_DIR "Bump version X"
# Prints the full SHA, or nothing when it is not found (or the API fails).
# Uses GH_TOKEN when set (the API's anonymous limit is 60 requests an hour).
set -euo pipefail
repo=$1
client=$2
want=$3

auth=()
[ -z "${GH_TOKEN:-}" ] || auth=(-H "Authorization: Bearer $GH_TOKEN")
heads=$(curl -fsSL --retry 3 "${auth[@]}" -H "Accept: application/vnd.github+json" \
  "https://api.github.com/repos/$repo/activity?ref=refs/heads/dev&per_page=100" |
  python3 -c '
import json, sys
for activity in json.load(sys.stdin):
    for key in ("after", "before"):
        sha = activity.get(key) or ""
        if sha.strip("0"):
            print(sha)
' | awk '!seen[$0]++') || {
  echo "find-bump-commit: cannot read the activity of $repo" >&2
  exit 0
}

for head in $heads; do
  git -C "$client" fetch -q --depth 10 origin "$head" 2>/dev/null || continue
  match=$(git -C "$client" log --format='%H %s' FETCH_HEAD |
    awk -v want="$want" '{ hash = $1; sub(/^[^ ]+ /, ""); if ($0 == want && found == "") found = hash } END { print found }')
  if [ -n "$match" ]; then
    echo "$match"
    exit 0
  fi
done
