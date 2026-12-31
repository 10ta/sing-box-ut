#!/usr/bin/env bash
# Take a newer Twemoji release (10ta/twemoji-color-font) into windows/: its
# Twemoji.ttf goes through windows-font.py, which also checks it, and the font
# and windows/twemoji.ref are committed to main. No build and no release: a
# push with GitHub's own token starts neither, and the next release takes the
# font along.
#
# Runs in a checkout of main, with fontTools for $PYTHON. Environment: GH_TOKEN,
# optional PYTHON (python3) and TWEMOJI_REPO.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=${TWEMOJI_REPO:-10ta/twemoji-color-font}
pinned=$(tr -d '[:space:]' < windows/twemoji.ref)
base=$(git rev-parse HEAD)

release=$(scripts/retry.sh gh api "repos/$repo/releases/latest" \
  --jq '.tag_name as $tag | .assets[] | select(.name == "Twemoji.ttf") | "\($tag) \(.digest) \(.browser_download_url)"')
read -r tag digest url <<< "$release" || true
[ -n "${url:-}" ] || { echo "::error::twemoji-update: the latest release of $repo has no Twemoji.ttf" >&2; exit 1; }
if [ "$tag" = "$pinned" ]; then
  echo "twemoji-update: $pinned is the newest release"
  exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
scripts/retry.sh curl -fsSL -o "$tmp/Twemoji.ttf" "$url"
echo "${digest#sha256:}  $tmp/Twemoji.ttf" | sha256sum -c --quiet
"${PYTHON:-python3}" scripts/windows-font.py "$tmp/Twemoji.ttf" windows/Twemoji.ttf
echo "$tag" > windows/twemoji.ref
git -c user.name="github-actions[bot]" -c user.email="41898282+github-actions[bot]@users.noreply.github.com" \
  commit -q -m "auto: twemoji $pinned → $tag" -- windows/Twemoji.ttf windows/twemoji.ref
if scripts/retry.sh git push -q origin HEAD:main; then
  echo "twemoji-update: $pinned → $tag, in the next release"
else
  now=$(scripts/retry.sh git ls-remote origin refs/heads/main | cut -f1)
  [ "$now" != "$base" ] || { echo "::error::twemoji-update: cannot push the font to main" >&2; exit 1; }
  echo "twemoji-update: main moved meanwhile, the next run takes the font along"
fi
