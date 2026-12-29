#!/usr/bin/env bash
# Apply sing-box-ut's dashboard changes to a checkout of SagerNet/sing-box-dashboard:
# dashboard/overlay/ is copied in, then dashboard/patches/*.patch are applied in
# name order. Source only; the build (pnpm) is the caller's.
#
# The checkout is the dashboard submodule of the desktop client that
# scripts/desktop-client.sh selected, so the dashboard matches the daemon's API:
#   scripts/prepare.sh work && scripts/desktop-client.sh work
#   scripts/dashboard.sh work/clients/desktop/dashboard
#
# Same rules as prepare.sh: everything before the last patch is staged, so
# "git -C DIR diff" shows exactly the last patch (copy edited overlay files back
# to dashboard/overlay/; they are untracked and stay out of that diff). A patch
# that no longer applies is retried as a 3-way merge against the commit it was
# generated on (dashboard/BASE): drifted context merges with a notice, a real
# conflict fails with its files.
#
# usage: scripts/dashboard.sh DIR
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
dir=$(cd "$1" && pwd)
repo=https://github.com/SagerNet/sing-box-dashboard.git
base=$(sed -n 's/^DASHBOARD_REF=//p' "$root/dashboard/BASE" 2>/dev/null || true)

echo "dashboard: source $(git -C "$dir" rev-parse HEAD) ($(git -C "$dir" log -1 --format=%s))"
[ "$(git -C "$dir" rev-parse HEAD)" = "$base" ] || echo "dashboard: patches were generated on $base"
cp -R "$root/dashboard/overlay/." "$dir/"

apply_3way() { # PATCH LAST
  if [ -z "$base" ]; then
    echo "dashboard: no dashboard/BASE, cannot retry with a 3-way merge" >&2
    return 1
  fi
  git -C "$dir" cat-file -e "$base^{commit}" 2>/dev/null || "$root/scripts/retry.sh" git -C "$dir" fetch -q --depth 1 "$repo" "$base"
  git -C "$dir" add -A
  local staged
  staged=$(git -C "$dir" write-tree)
  if ! git -C "$dir" apply --3way "$1"; then
    echo "dashboard: PATCH CONFLICT in $(basename "$1"): the dashboard and the patch changed the same lines." >&2
    echo "dashboard: conflicted files:" >&2
    git -C "$dir" diff --name-only --diff-filter=U | sed 's/^/  /' >&2
    git -C "$dir" diff --diff-filter=U | sed -n 1,80p >&2
    return 1
  fi
  if [ "$2" = 1 ]; then git -C "$dir" read-tree "$staged"; fi
  echo "::notice::dashboard: $(basename "$1") applied with a 3-way merge against $base"
}

patches=("$root"/dashboard/patches/*.patch)
err=$(mktemp)
trap 'rm -f "$err"' EXIT
for i in "${!patches[@]}"; do
  last=0
  if [ "$i" -eq $((${#patches[@]} - 1)) ]; then
    last=1
    # Stage what came before, overlay files excluded (they stay untracked).
    git -C "$dir" add -u
  fi
  echo "dashboard: apply $(basename "${patches[$i]}")"
  if ! git -C "$dir" apply "${patches[$i]}" 2> "$err"; then
    sed 's/^/  /' "$err" >&2
    apply_3way "${patches[$i]}" "$last"
  fi
done
