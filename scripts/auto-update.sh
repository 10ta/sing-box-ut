#!/usr/bin/env bash
# Decide what the daily update does, in this order, and stop at the first
# thing that needs a build:
#
#   1. sing-box has a tag newer than upstream.ref
#        -> candidate: build the new tag on top of main
#   2. the sing-box-lx branch moved past lx.ref
#        copied files identical -> commit the new lx.ref to main, no build
#        copied files changed   -> candidate: build the new lx on top of main
#   3. the newest release lacks the APK, the Windows client (SFW) or a macOS
#      package
#        -> backfill: try to build what is missing and attach it
#
# A candidate that already failed on this exact main commit is not built again
# (its open "auto-update" issue records the commit), so step 1 failing does not
# block step 2. It goes into the output "blocked", which keeps the daily run
# red until it is fixed. Fixing main, or closing the issue, makes it try again.
#
# Step 3 also closes the issue "发布缺文件" (report-issue.sh) once the newest
# release has the files it names.
#
# Runs in a checkout of main. Environment: GH_TOKEN, GITHUB_REPOSITORY,
# GITHUB_OUTPUT, LX_BRANCH; optional UPSTREAM_REPO, LX_REPO, BACKFILL_ONLY=1
# (only step 3) or BACKFILL_ONLY=macos (only its macOS packages).
# Writes action=none|candidate|backfill, the inputs for build.yml and blocked to GITHUB_OUTPUT.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"
UPSTREAM_REPO=${UPSTREAM_REPO:-https://github.com/SagerNet/sing-box}
export LX_REPO=${LX_REPO:-https://github.com/Leadaxe/sing-box-lx}
export LX_BRANCH=${LX_BRANCH:?set LX_BRANCH, e.g. lx-1.15}
repo=$GITHUB_REPOSITORY

main_sha=$(git rev-parse HEAD)
upstream_ref=$(tr -d '[:space:]' < upstream.ref)
lx_ref=$(tr -d '[:space:]' < lx.ref)

output() { printf '%s\n' "$@" >> "$GITHUB_OUTPUT"; }

failed_here() { # SUBJECT -> success if this change already failed on the current main
  local title="自动更新失败：$1" base
  base=$(gh issue list --repo "$repo" --label auto-update --state open --limit 100 --json title,body \
    --jq ".[] | select(.title == \"$title\") | .body" |
    sed -n 's/.*<!-- ut-base: \([0-9a-f]*\) -->.*/\1/p' | sed -n 1p)
  [ -n "$base" ] && [ "$base" = "$main_sha" ]
}

blocked=
block() { # SUBJECT
  echo "auto-update: already failed on this main, waits for a fix: $1"
  blocked+="${blocked:+; }$1"
}
finish() { output "blocked=$blocked" "$@"; exit 0; }

candidate() { # UPSTREAM_REF LX_REF SUBJECT BODY
  echo "auto-update: candidate: $3"
  finish "action=candidate" "upstream_ref=$1" "lx_ref=$2" "base_sha=$main_sha" "subject=$3" \
    "body<<UT_BODY_EOF" "$4" "UT_BODY_EOF"
}

if [ -z "${BACKFILL_ONLY:-}" ]; then # steps 1 and 2

# 1. sing-box
newest_upstream=$(scripts/retry.sh git -c versionsort.suffix=- ls-remote --tags --refs --sort=-v:refname "$UPSTREAM_REPO" 'v*' |
  sed -n '1s#.*refs/tags/##p')
[ -n "$newest_upstream" ] || { echo "auto-update: cannot list sing-box tags" >&2; exit 1; }
if [ "$newest_upstream" != "$upstream_ref" ]; then
  subject="auto: upstream $upstream_ref → $newest_upstream"
  if failed_here "$subject"; then
    block "$subject"
  else
    candidate "$newest_upstream" "$lx_ref" "$subject" "sing-box: $upstream_ref → $newest_upstream
sing-box-lx: unchanged ($lx_ref)"
  fi
else
  echo "auto-update: sing-box $upstream_ref is the newest tag"
fi

# 2. sing-box-lx
newest_lx=$(scripts/retry.sh git ls-remote "$LX_REPO" "refs/heads/$LX_BRANCH" | cut -f1)
[ -n "$newest_lx" ] || { echo "auto-update: sing-box-lx has no branch $LX_BRANCH" >&2; exit 1; }
if [ "$newest_lx" != "$lx_ref" ]; then
  diff=$(scripts/lx-diff.sh "$lx_ref" "$newest_lx")
  if [ "$(printf '%s\n' "$diff" | sed -n 1p)" = unchanged ]; then
    echo "$newest_lx" > lx.ref
    git -c user.name="github-actions[bot]" -c user.email="41898282+github-actions[bot]@users.noreply.github.com" \
      commit -q -m "auto: lx ${lx_ref:0:12} → ${newest_lx:0:12} (copied files unchanged)" -- lx.ref
    if scripts/retry.sh git push -q origin HEAD:main; then
      echo "auto-update: lx.ref → $newest_lx, copied files unchanged, no build"
      main_sha=$(git rev-parse HEAD)
      lx_ref=$newest_lx
    else
      now=$(scripts/retry.sh git ls-remote origin refs/heads/main | cut -f1)
      [ "$now" != "$main_sha" ] || { echo "::error::cannot push the lx.ref update to main"; exit 1; }
      echo "auto-update: main moved meanwhile, the next run takes lx.ref along"
      git reset -q --hard "$main_sha"
    fi
  else
    subject="auto: lx ${lx_ref:0:12} → ${newest_lx:0:12}"
    if failed_here "$subject"; then
      block "$subject"
    else
      candidate "$upstream_ref" "$newest_lx" "$subject" "sing-box-lx $LX_BRANCH: $lx_ref → $newest_lx
$(printf '%s\n' "$diff" | sed 1d)"
    fi
  fi
else
  echo "auto-update: sing-box-lx $LX_BRANCH is at lx.ref"
fi

fi # BACKFILL_ONLY

# 3. APK, Windows client and macOS packages of the newest release
# A build of main that still runs attaches its own; this workflow follows it.
running=$(gh run list --repo "$repo" --workflow build.yml --branch main --limit 20 --json status \
  --jq '[.[] | select(.status != "completed")] | length')
if [ "$running" != 0 ]; then
  echo "auto-update: a build of main is running, completing the release after it"
  finish "action=none"
fi
latest=$(gh release list --repo "$repo" --exclude-drafts --limit 1 --json tagName --jq '.[0].tagName // empty')
if [ -n "$latest" ]; then
  assets=$(gh release view "$latest" --repo "$repo" --json assets --jq '.assets[].name')
  missing=
  grep -q '\.apk$' <<< "$assets" || missing+=" apk"
  # Only releases with the native Windows client's script (sing-box 1.15.0-beta.2
  # and later): build.yml no longer has the old Electron client's jobs.
  # (Asked of GitHub: this checkout is shallow and has no tags.)
  if ! grep -q '^SFW_.*\.exe$' <<< "$assets" &&
    gh api --silent "repos/$repo/contents/scripts/windows-client.sh?ref=$latest" 2>/dev/null; then
    missing+=" sfw"
  fi
  for arch in amd64 arm64; do
    grep -qx "sing-box_darwin_$arch.tar.gz" <<< "$assets" || missing+=" macos-$arch"
  done
  # Settled: the newest release has every file the issue names.
  lacks=$missing
  grep -qx 'sing-box-dashboard.zip' <<< "$assets" || lacks+=" dashboard"
  gh issue list --repo "$repo" --label auto-update --state open --limit 100 --json number,title,body \
    --jq '.[] | select(.title == "发布缺文件") | "\(.number) \(.body | capture("<!-- ut-parts: (?<p>[a-z0-9 -]*) -->").p)"' |
    while read -r number parts; do
      for part in $parts; do
        case " $lacks " in *" $part "*) continue 2 ;; esac
      done
      gh issue close "$number" --repo "$repo" --comment "$latest has all of: $parts."
    done
  if [ "${BACKFILL_ONLY:-}" = macos ]; then
    missing=$(tr ' ' '\n' <<< "$missing" | { grep '^macos-' || true; } | tr '\n' ' ')
    missing=${missing% }
  fi
  missing=${missing# }
  if [ -n "$missing" ]; then
    echo "auto-update: $latest lacks: $missing; building it"
    finish "action=backfill" "release_tag=$latest" "backfill=$missing"
  fi
fi

echo "auto-update: nothing to do"
finish "action=none"
