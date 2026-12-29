#!/usr/bin/env bash
# Assemble the sing-box-ut source tree:
#   upstream sing-box at a tag
#   + files copied from sing-box-lx (lx-files.txt)
#   + overlay/ (our own files)
#   + patches/*.patch, in order
#   + patches/deps/: patched Go dependencies (scripts/patch-deps.py)
#
# usage: scripts/prepare.sh [OUT_DIR]          (default: work)
# environment:
#   UPSTREAM_REF   sing-box tag or branch; default: the tag pinned in upstream.ref
#   LX_REF         sing-box-lx branch, tag or full commit SHA; default: the commit pinned in lx.ref
#   UPSTREAM_REPO, LX_REPO   override the clone URLs
# Prints the resolved refs and writes them to OUT_DIR/.ut-refs.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
out=${1:-work}
UPSTREAM_REPO=${UPSTREAM_REPO:-https://github.com/SagerNet/sing-box}
LX_REPO=${LX_REPO:-https://github.com/Leadaxe/sing-box-lx}
UPSTREAM_REF=${UPSTREAM_REF:-$(tr -d '[:space:]' < "$root/upstream.ref")}
LX_REF=${LX_REF:-$(tr -d '[:space:]' < "$root/lx.ref")}

[ ! -e "$out" ] || { echo "prepare: $out already exists, remove it first" >&2; exit 1; }
lx=$(mktemp -d)
trap 'rm -rf "$lx"' EXIT

echo "prepare: upstream $UPSTREAM_REF"
"$root/scripts/retry.sh" git -c advice.detachedHead=false clone -q --depth 1 --branch "$UPSTREAM_REF" "$UPSTREAM_REPO" "$out"

echo "prepare: lx $LX_REF"
git init -q "$lx"
"$root/scripts/retry.sh" git -C "$lx" fetch -q --depth 1 "$LX_REPO" "$LX_REF"
git -C "$lx" checkout -q FETCH_HEAD
lx_sha=$(git -C "$lx" rev-parse HEAD)

echo ".ut-refs" >> "$out/.git/info/exclude"

# Copy the lx files lx-files.txt selects.
files=$(git -C "$lx" ls-files | python3 "$root/scripts/lx-files.py" "$root/lx-files.txt") ||
  { echo "prepare: lx-files.txt does not fit lx $LX_REF" >&2; exit 1; }
copied=0
while IFS= read -r rel; do
  mkdir -p "$out/$(dirname "$rel")"
  cp "$lx/$rel" "$out/$rel"
  copied=$((copied + 1))
done <<< "$files"
echo "prepare: copied $copied files from lx"

# Our own files.
cp -r "$root/overlay/." "$out/"

# libbox is built by sing-ffi from experimental/libbox/ffi.json since sing-box
# 1.15.0-beta.2 (before: cmd/internal/build_libbox, where an overlay file added
# the tag). Add with_xhttp to its shared tags, so SFA's and SFW's cores carry
# the XHTTP transport. A JSON edit rather than a patch: that tag list changes
# with every new upstream option.
if [ -f "$out/experimental/libbox/ffi.json" ]; then
  python3 - "$out/experimental/libbox/ffi.json" <<'PY' || { echo "prepare: cannot add with_xhttp to ffi.json" >&2; exit 1; }
import json, sys
path = sys.argv[1]
with open(path, encoding="utf-8") as f:
    data = json.load(f)
tags = data["build"]["tags"]
if "with_xhttp" not in tags:
    tags.append("with_xhttp")
with open(path, "w", encoding="utf-8") as f:
    json.dump(data, f, indent=2, ensure_ascii=False)
    f.write("\n")
PY
  echo "prepare: added with_xhttp to experimental/libbox/ffi.json"
fi

# Patches, in name order. Everything before the last patch is staged (not
# committed), so "git diff" in the tree shows exactly the last patch and can
# regenerate it after edits:
#   git -C work add -N . && git -C work diff > patches/<last>.patch
#
# A patch that no longer applies is retried as a 3-way merge against the
# versions it was generated on (patches/BASE): drifted context then merges by
# itself, and a real conflict is reported with its files. A patch applied that
# way works, but should be regenerated; it is listed in .ut-refs (PATCH_3WAY).
base_upstream=$(sed -n 's/^UPSTREAM_REF=//p' "$root/patches/BASE" 2>/dev/null || true)
base_lx=$(sed -n 's/^LX_REF=//p' "$root/patches/BASE" 2>/dev/null || true)
base_fetched=""
merged=()
apply_3way() { # PATCH LAST
  if [ -z "$base_upstream" ] || [ -z "$base_lx" ]; then
    echo "prepare: no patches/BASE, cannot retry with a 3-way merge" >&2
    return 1
  fi
  if [ -z "$base_fetched" ]; then
    echo "prepare: fetching the base versions (upstream $base_upstream, lx $base_lx) for a 3-way merge"
    git -C "$out" fetch -q --depth 1 "$UPSTREAM_REPO" "refs/tags/$base_upstream" ||
      git -C "$out" fetch -q --depth 1 "$UPSTREAM_REPO" "$base_upstream"
    "$root/scripts/retry.sh" git -C "$out" fetch -q --depth 1 "$LX_REPO" "$base_lx"
    base_fetched=1
  fi
  # --3way works on the index too: stage everything first, and for the last
  # patch put the index back afterwards so "git diff" still shows that patch.
  git -C "$out" add -A
  local staged
  staged=$(git -C "$out" write-tree)
  if ! git -C "$out" apply --3way "$1"; then
    echo "prepare: PATCH CONFLICT in $(basename "$1"): upstream and the patch changed the same lines." >&2
    echo "prepare: conflicted files:" >&2
    git -C "$out" diff --name-only --diff-filter=U | sed 's/^/  /' >&2
    git -C "$out" diff --diff-filter=U | sed -n 1,80p >&2
    return 1
  fi
  if [ "$2" = 1 ]; then git -C "$out" read-tree "$staged"; fi
  echo "::notice::prepare: $(basename "$1") applied with a 3-way merge against $base_upstream"
  merged+=("$(basename "$1")")
}
patches=("$root"/patches/*.patch)
for i in "${!patches[@]}"; do
  last=0
  if [ "$i" -eq $((${#patches[@]} - 1)) ]; then last=1; git -C "$out" add -A; fi
  echo "prepare: apply $(basename "${patches[$i]}")"
  if ! git -C "$out" apply "${patches[$i]}" 2> "$lx/apply.err"; then
    sed 's/^/  /' "$lx/apply.err" >&2
    apply_3way "${patches[$i]}" "$last"
  fi
done

# Patched Go dependencies (patches/deps/<module>/*.patch): unpacked into
# third_party/, patched, and replaced in go.mod. The go.mod edit is staged
# like the patches before the last one, so "git diff" still shows only the
# last patch (when that patch leaves go.mod alone).
echo "third_party/" >> "$out/.git/info/exclude"
gomod_clean=0
git -C "$out" diff --quiet -- go.mod && gomod_clean=1
deps=$(python3 -I "$root/scripts/patch-deps.py" "$out" "$root/patches/deps") ||
  { echo "prepare: cannot patch the Go dependencies" >&2; exit 1; }
[ -z "$deps" ] || echo "prepare: patched dependencies: $deps"
if [ -n "$deps" ] && [ "$gomod_clean" = 1 ]; then git -C "$out" add go.mod; fi

{
  echo "UPSTREAM_REF=$UPSTREAM_REF"
  echo "UPSTREAM_SHA=$(git -C "$out" rev-parse HEAD)"
  echo "LX_REF=$LX_REF"
  echo "LX_SHA=$lx_sha"
  echo "PATCH_3WAY=${merged[*]:-}"
  echo "DEPS_PATCHED=$(echo $deps)"
} | tee "$out/.ut-refs"
