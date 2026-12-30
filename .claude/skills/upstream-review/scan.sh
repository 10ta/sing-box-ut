#!/usr/bin/env bash
# What the reference projects changed since the last review.
#
# usage: scan.sh [NAME…]          fetch, then list new commits, tags and branches
#        scan.sh src NAME [REF]   check a tree out to read and search; prints its path
#        scan.sh git NAME log|show|diff|ls-tree ARG…   read-only git in a clone
#        scan.sh pins             what is pinned here and fell behind, and projects
#                                 missing from sources.tsv (a full scan ends with it)
#        scan.sh done [NAME…]     record what the last scan listed as reviewed
# The projects are in sources.tsv. "*" marks a commit that touches a file this
# repository copies, patches or replaces.
# environment:
#   UT_REVIEWED   state file, "name<TAB>sha<TAB>date" (for the scan and done)
#   UT_UPSTREAM_CACHE   bare clones (default ~/.cache/ut-upstream)
#
# The clones have no file contents: "git log/show/diff" on a few commits is
# quick, "git grep", "log -S" and "log -p" fetch file by file and take minutes.
# Search in the directory "scan.sh src" gives.
set -euo pipefail
root=$(cd "$(dirname "$0")/../../.." && pwd)
cache=${UT_UPSTREAM_CACHE:-$HOME/.cache/ut-upstream}
lx_branch=$(sed -n 's/^ *LX_BRANCH: *//p' "$root/.github/workflows/update.yml")
sources=$(dirname "$0")/sources.tsv
# name, repository, branch
repos=$(awk -F'\t' -v lx="$lx_branch" '$1 == "review" {print $2, $3, ($4 == "@LX_BRANCH" ? lx : $4)}' "$sources")
mkdir -p "$cache/src"

git_() { git -C "$cache/$1.git" "${@:2}"; }

update() { # NAME REPOSITORY
  if [ ! -d "$cache/$1.git" ]; then
    git clone -q --bare --filter=blob:none "https://github.com/$2" "$cache/$1.git"
    # A rebased branch must not take the reviewed commit with it.
    git_ "$1" config gc.pruneExpire never
  fi
  git_ "$1" config remote.origin.fetch '+refs/heads/*:refs/heads/*'
  git_ "$1" fetch -q --prune --tags --force origin
}

watched() { # NAME -> the paths there that this repository copies, patches or replaces
  case $1 in
    sing-box) sed -n 's#^+++ b/##p' "$root"/patches/*.patch; echo protocol/hysteria2 ;;
    sing-quic) printf '%s\n' hysteria2 congestion_meta2 ;;
    dashboard) sed -n 's#^+++ b/##p' "$root"/dashboard/patches/*.patch ;;
    android) (cd "$root/android/overlay" && find . -type f | sed 's#^\./##'); echo app/proguard-rules.pro ;;
    windows) sed -n 's/^edit("\([^"]*\)".*/\1/p' "$root/scripts/windows-update.sh"; echo Directory.Build.props ;;
    desktop) printf '%s\n' version.json dashboard ;;
  esac | sort -u
}

report() { # NAME BRANCH
  local name=$1 branch=$2 old date head
  head=$(git_ "$name" rev-parse "refs/heads/$branch")
  echo "$head" > "$cache/$name.seen"
  read -r old date < <(awk -F'\t' -v n="$name" '$1 == n {print $2, $3}' "$UT_REVIEWED") || true
  if [ -z "${old:-}" ]; then
    echo "== $name $branch ${head:0:12}: never reviewed; the last 30 commits"
    git_ "$name" log --no-merges -30 --format='  %h %cs %s' "$head" | cut -c1-180
    return
  fi
  if [ "$old" = "$head" ]; then
    echo "== $name $branch ${head:0:12}: no new commit since $date"
  else
    echo "== $name $branch ${old:0:12}..${head:0:12} since $date"
    if ! git_ "$name" cat-file -e "$old^{commit}" 2>/dev/null && ! git_ "$name" fetch -q --filter=blob:none origin "$old" 2>/dev/null; then
      echo "  the reviewed commit is gone (rewritten history): by date instead"
      old=$(git_ "$name" rev-list -1 --before="$date 00:00" "$head")
    fi
    # sing-box rebases its branch: leave out commits whose subject was there before.
    git_ "$name" log --no-merges --format='%s' "$head..$old" | sort -u > "$cache/$name.before"
    git_ "$name" log --no-merges --format='%h %cs%x09%s' "$old..$head" |
      awk -F'\t' 'FILENAME == ARGV[1] {seen[$0]; next} !(substr($0, index($0, "\t") + 1) in seen) {print "  " $1 " " substr($0, index($0, "\t") + 1)}' \
        "$cache/$name.before" - | cut -c1-180 > "$cache/$name.new"
    local paths
    mapfile -t paths < <(watched "$name")
    if [ ${#paths[@]} -gt 0 ]; then
      git_ "$name" log --no-merges --format='%h' "$old..$head" -- "${paths[@]}" > "$cache/$name.touched"
      awk 'FILENAME == ARGV[1] {hit[$1]; next} {if ($1 in hit) sub(/^ /, "*"); print}' "$cache/$name.touched" "$cache/$name.new" > "$cache/$name.tmp"
      mv "$cache/$name.tmp" "$cache/$name.new"
    fi
    sed -n 1,120p "$cache/$name.new"
    [ "$(wc -l < "$cache/$name.new")" -le 120 ] || echo "  … $(wc -l < "$cache/$name.new") in all: $cache/$name.new"
  fi
  git_ "$name" for-each-ref --sort=-creatordate --format='%(creatordate:short) %(refname:short) %(subject)' refs/heads refs/tags |
    awk -v d="$date" -v b="$branch" '$1 >= d && $2 != b && $2 !~ /dependabot|renovate/ {print "  ref " $0}' | cut -c1-160 | sed -n 1,12p
}

newest() { # REPOSITORY PATTERN -> its highest tag that matches
  git -c versionsort.suffix=- ls-remote --tags --refs --sort=-v:refname "https://github.com/$1" |
    sed 's#.*refs/tags/##' | awk -v p="$2" '$0 ~ p && !n++'
}

compare() { # WHAT HERE THERE SOURCE; THERE may hold several values
  if [ -z "$2" ] || [ -z "$3" ]; then echo "  ?? $1: cannot read it (here \"$2\", $4 \"$(echo $3)\"): fix scan.sh"
  elif grep -qxF -- "$2" <<< "$3"; then echo "  ok $1 $2"
  else echo "  BEHIND $1: $2 here, $(echo $3) in $4"; fi
}

pins() {
  local tag version build theirs name value action used file
  build=$root/.github/workflows/build.yml
  tag=$(cat "$root/upstream.ref"); version=${tag#v}
  echo "== pins (toolchains follow the sing-box tag built here, not the newest release)"
  compare sing-box "$tag" "$(newest SagerNet/sing-box '^v[0-9]')" "the newest tag; update.yml moves it"
  compare lx "$(cat "$root/lx.ref")" "$(git ls-remote "https://github.com/Leadaxe/sing-box-lx" "refs/heads/$lx_branch" | cut -f1)" "$lx_branch; update.yml moves it"
  compare Xray "$(sed -n 's/^ *XRAY_VERSION: *//p' "$build")" "$(newest XTLS/Xray-core '^v[0-9.]+$')" "the newest release"
  compare Mimic "$(sed -n 's#.*mimic/releases/download/##p' "$root/.github/workflows/mambo.yml" | sort -u)" "$(newest hack3ric/mimic '^v[0-9.]+$')" "the newest release"
  theirs=$(git_ sing-box show "$tag:.github/workflows/build.yml")
  for name in ndk java dotnet; do
    for value in $(sed -n "s/^ *$name-version: *//p" "$build" | sort -u); do
      compare "$name" "$value" "$(sed -n "s/^ *$name-version: *//p" <<< "$theirs" | sort -u)" "sing-box $tag"
    done
  done
  compare zig "$(grep -A2 'setup-zig@' "$build" | sed -n 's/^ *version: *//p')" "$(grep -A2 'setup-zig@' <<< "$theirs" | sed -n 's/^ *version: *//p')" "sing-box $tag"
  compare kotlin "$(sed -n 's/.*kotlin-compiler-\([0-9.]*\)\.zip -o.*/\1/p' "$build")" "$(sed -n 's/.*kotlin-compiler-\([0-9.]*\)\.zip -o.*/\1/p' <<< "$theirs")" "sing-box $tag"
  for name in android desktop windows; do
    value=$(awk -v v="$version" '$1 == v {print $2}' "$root/$name-client.ref")
    if [ -n "$value" ]; then echo "  ok $name-client.ref $version ${value:0:12}"
    else echo "  MISSING $name-client.ref: no line for $version"; fi
    [ "$name" != desktop ] || used=$value
  done
  if [ -n "$used" ]; then
    used=$(git_ desktop ls-tree "$used" dashboard | awk '{print $3}')
    compare node "$(sed -n 's/^ *node-version: *//p' "$build")" "$(git_ dashboard show "$used:.github/workflows/ci.yml" | sed -n 's/^ *node-version: *//p' | sort -u)" "the dashboard's ci.yml"
  fi
  while read -r action value; do
    compare "$action" "$value" "$(newest "$action" '^v[0-9.]+$' | cut -d. -f1)" "the newest release"
  done < <(git -C "$root" grep -hoE 'uses: [A-Za-z0-9_-]+/[A-Za-z0-9_-]+@v[0-9]+' -- .github/workflows | sed 's/^uses: //;s/@/ /' | sort -u)

  echo "== projects the tree mentions that sources.tsv does not"
  {
    git -C "$root" grep -hoiE '(^|[^.[:alnum:]])github\.com[/:][a-z0-9_-]+/[a-z0-9_.-]+' -- . | sed 's#.*github\.com[/:]##I'
    git_ sing-box show "$tag:.gitmodules" | sed -n 's#.*github\.com/##p'
  } | sed 's/\.git$//;s/\.$//' | tr '[:upper:]' '[:lower:]' | grep -v '^10ta/' | sort -u > "$cache/mentioned"
  awk -F'\t' '!/^#/ {print tolower($3)}' "$sources" | sort -u | comm -23 "$cache/mentioned" - | sed 's/^/  UNLISTED /'
}

selected() { # [NAME…] -> lines of $repos
  if [ $# -eq 0 ]; then printf '%s\n' "$repos"; return; fi
  local n
  for n in "$@"; do
    printf '%s\n' "$repos" | grep "^$n " || { echo "scan: unknown project $n" >&2; return 1; }
  done
}

if [ "${1:-}" = src ]; then
  name=${2:?which project}
  read -r _ _ branch < <(selected "$name")
  sha=$(git_ "$name" rev-parse "${3:-$branch}^{commit}")
  dir=$cache/src/$name
  if [ -e "$dir/.git" ]; then git -C "$dir" checkout -q --detach "$sha"; else git_ "$name" worktree add -q --force --detach "$dir" "$sha"; fi
  echo "$dir"
  exit 0
fi

if [ "${1:-}" = git ]; then
  selected "${2:?which project}" > /dev/null
  case "${3:-}" in log | show | diff | ls-tree) ;; *) echo "scan: only log, show, diff and ls-tree" >&2; exit 1 ;; esac
  for arg in "${@:4}"; do
    case "$arg" in --out* | --ext-diff | --textconv | --no-index) echo "scan: $arg is not allowed" >&2; exit 1 ;; esac
  done
  GIT_PAGER=cat git_ "${@:2}"
  exit 0
fi

if [ "${1:-}" = pins ]; then pins; exit 0; fi

: "${UT_REVIEWED:?set UT_REVIEWED to the state file}"
touch "$UT_REVIEWED"
if [ "${1:-}" = "done" ]; then
  shift
  list=$(selected "$@")
  while read -r name _ _; do
    [ -f "$cache/$name.seen" ] || { echo "scan: $name was not scanned" >&2; exit 1; }
    { awk -F'\t' -v n="$name" '$1 != n' "$UT_REVIEWED"; printf '%s\t%s\t%s\n' "$name" "$(cat "$cache/$name.seen")" "$(date +%F)"; } |
      sort > "$cache/reviewed.tmp"
    cat "$cache/reviewed.tmp" > "$UT_REVIEWED"
  done <<< "$list"
  exit 0
fi

list=$(selected "$@")
pids=()
while read -r name repo _; do update "$name" "$repo" & pids+=($!); done <<< "$list"
failed=0
for pid in "${pids[@]}"; do wait "$pid" || failed=1; done
[ "$failed" = 0 ] || { echo "scan: a project could not be fetched" >&2; exit 1; }
while read -r name _ branch; do report "$name" "$branch"; done <<< "$list"

echo "== pinned here"
echo "  upstream.ref $(cat "$root/upstream.ref"), lx.ref $(cut -c1-12 "$root/lx.ref"), Xray $(sed -n 's/^ *XRAY_VERSION: *//p' "$root/.github/workflows/build.yml")"
if git_ sing-box cat-file -e "$(cat "$root/upstream.ref"):go.mod" 2>/dev/null; then
  git_ sing-box show "$(cat "$root/upstream.ref"):go.mod" | grep -E 'sagernet/(quic-go|sing|sing-quic|sing-tun) ' | sed 's/^[[:space:]]*/  /'
fi
[ $# -gt 0 ] || pins
