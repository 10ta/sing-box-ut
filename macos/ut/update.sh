#!/bin/bash
# Automatic updates, run by launchd as root at boot and every hour; 管理.command
# runs it with --now. What is due comes from settings.conf:
#   config  every CONFIG_UPDATE_HOURS, when CONFIG_URL is set: download,
#           sing-box check, replace if changed, reload the service (SIGHUP).
#   core    every CORE_UPDATE_HOURS: the newest release of UT_REPOSITORY with a
#           package for UT_ARCH; checked against the current config with the
#           new binary before it replaces the old one; rolled back if the
#           service does not come up.
# A failed download or check is retried at the next hourly run.
#
# Test hooks: UT_RELEASES_URL replaces the GitHub API URL (file:// works).
set -uo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
need_root

FORCE=0
[ "${1:-}" = --now ] && FORCE=1
NOW=$(date +%s)
mkdir -p "$DATA" "$LOGS" "$STATE" "$BACKUP" "$TMP"

# One run at a time (a stale lock from a crash is dropped after an hour).
LOCK="$TMP/update.lock"
if ! mkdir "$LOCK" 2>/dev/null; then
  if [ $((NOW - $(stat -f %m "$LOCK" 2>/dev/null || echo "$NOW"))) -gt 3600 ]; then
    rm -rf "$LOCK"; mkdir "$LOCK" || exit 0
  else
    log "另一个更新正在进行，跳过"
    exit 0
  fi
fi
trap 'rm -rf "$LOCK"' EXIT

OWNER=$(stat -f %Su "$UT_DIR")
give_back() { chown -R "$OWNER" "$@" 2>/dev/null || true; }

due() { # NAME HOURS
  [ "$FORCE" = 1 ] && return 0
  [ "$2" -gt 0 ] 2>/dev/null || return 1
  local last
  last=$(cat "$STATE/$1" 2>/dev/null || echo 0)
  # Five minutes of slack: launchd's hourly runs drift.
  [ $((NOW - last)) -ge $(($2 * 3600 - 300)) ]
}
mark() { echo "$NOW" > "$STATE/$1"; give_back "$STATE/$1"; }

update_config() {
  # The URL may carry a token: only its host goes into the log.
  local host
  host=$(printf '%s' "$CONFIG_URL" | sed -E 's#^[a-zA-Z]+://([^/@]*@)?([^/:?]*).*#\2#')
  if ! curl -fsSL --max-time 60 -A "sing-box $(core_version)" -o "$TMP/config.new" "$CONFIG_URL"; then
    log "配置：从 $host 下载失败，下个小时再试"
    return 1
  fi
  if [ -f "$CONFIG" ] && cmp -s "$TMP/config.new" "$CONFIG"; then
    rm -f "$TMP/config.new"
    log "配置：没有变化"
    mark config-updated
    return 0
  fi
  if ! check_config "$TMP/config.new" > "$TMP/check.log" 2>&1; then
    log "配置：$host 的新配置没有通过 sing-box check，继续用当前配置。错误：$(tail -n 3 "$TMP/check.log" | tr '\n' ' ')"
    return 1
  fi
  [ -f "$CONFIG" ] && cp -p "$CONFIG" "$BACKUP/config.json"
  cat "$TMP/config.new" > "$CONFIG" # in place: keeps the user as owner
  rm -f "$TMP/config.new"
  mark config-updated
  if service_running; then
    launchctl kill HUP "system/$UT_LABEL"
    log "配置：已更新并重新加载（旧配置在 backup/config.json）"
  else
    log "配置：已更新（旧配置在 backup/config.json）"
  fi
}

# Newest non-draft release with a package for this architecture, as
# "tag<TAB>url<TAB>digest". GitHub lists the releases of one day by tag as text
# (ut.9 before ut.13), so sort by time. JavaScript for Automation: macOS has neither jq nor
# python3, and plutil rejects the nulls in GitHub's JSON.
newest_release() { # FILE
  cat > "$TMP/newest.js" <<'JS'
ObjC.import('Foundation')
function run(argv) {
  const text = $.NSString.stringWithContentsOfFileEncodingError(argv[0], $.NSUTF8StringEncoding, null).js
  const published = JSON.parse(text).filter(r => !r.draft)
  published.sort((a, b) => Date.parse(b.published_at) - Date.parse(a.published_at))
  for (const release of published) {
    const asset = (release.assets || []).find(a => a.name.endsWith(argv[1]))
    if (asset) return [release.tag_name, asset.browser_download_url, asset.digest || ''].join('\t')
  }
  return ''
}
JS
  osascript -l JavaScript "$TMP/newest.js" "$1" "_darwin_${UT_ARCH}.tar.gz"
}

CORE_FILES="sing-box libcronet.dylib VERSION"

update_core() {
  local api=${UT_RELEASES_URL:-https://api.github.com/repos/$UT_REPOSITORY/releases?per_page=30}
  local auth=()
  [ -n "$GITHUB_TOKEN" ] && auth=(-H "Authorization: Bearer $GITHUB_TOKEN")
  if ! curl -fsSL --max-time 60 -H "Accept: application/vnd.github+json" ${auth[@]+"${auth[@]}"} -o "$TMP/releases.json" "$api"; then
    log "本体：查询 release 失败，下个小时再试"
    return 1
  fi
  local line tag url digest current
  line=$(newest_release "$TMP/releases.json") || line=
  rm -f "$TMP/releases.json"
  if [ -z "$line" ]; then
    log "本体：没有找到 darwin_$UT_ARCH 的发布包"
    mark core-checked
    return 0
  fi
  tag=$(printf '%s' "$line" | cut -f1); url=$(printf '%s' "$line" | cut -f2); digest=$(printf '%s' "$line" | cut -f3)
  current=$(cat "$UT_DIR/VERSION" 2>/dev/null || echo unknown)
  if [ "${tag#v}" = "$current" ]; then
    log "本体：已是最新（${current}）"
    mark core-checked
    return 0
  fi

  log "本体：下载 ${tag}（当前 ${current}）"
  rm -rf "$TMP/pkg" "$TMP/pkg.tar.gz"; mkdir -p "$TMP/pkg"
  if ! curl -fsSL --max-time 600 -o "$TMP/pkg.tar.gz" "$url"; then
    log "本体：下载失败，下个小时再试"
    return 1
  fi
  if [ -n "$digest" ]; then
    local sum
    sum=$(shasum -a 256 "$TMP/pkg.tar.gz" | cut -d' ' -f1)
    if [ "sha256:$sum" != "$digest" ]; then
      log "本体：校验失败（$sum ≠ ${digest#sha256:}），丢弃"
      rm -f "$TMP/pkg.tar.gz"
      return 1
    fi
  fi
  if ! tar -xzf "$TMP/pkg.tar.gz" -C "$TMP/pkg"; then
    log "本体：解压失败"
    return 1
  fi
  rm -f "$TMP/pkg.tar.gz"
  local new="$TMP/pkg/sing-box-ut" f
  for f in $CORE_FILES .ut/run.sh .ut/update.sh; do
    [ -e "$new/$f" ] || { log "本体：发布包里缺少 ${f}，跳过"; return 1; }
  done
  if ! "$new/sing-box" version >/dev/null 2>&1; then
    log "本体：$tag 无法在本机运行（macOS $(sw_vers -productVersion)），继续用 $current"
    mark core-checked
    return 1
  fi
  if [ -f "$CONFIG" ] && ! "$new/sing-box" check -c "$CONFIG" -D "$DATA" > "$TMP/check.log" 2>&1; then
    log "本体：$tag 不接受当前配置，暂不更新，继续用 ${current}。错误：$(tail -n 3 "$TMP/check.log" | tr '\n' ' ')"
    echo "$tag" > "$STATE/core-incompatible"; give_back "$STATE/core-incompatible"
    mark core-checked
    return 1
  fi

  # Swap: new files are moved into place, so the running binary and this
  # script keep their old inodes.
  rm -rf "$BACKUP/core"; mkdir -p "$BACKUP/core"
  for f in $CORE_FILES; do cp -p "$UT_DIR/$f" "$BACKUP/core/" 2>/dev/null || true; done
  for f in $CORE_FILES LICENSE 使用说明.txt; do
    [ -e "$new/$f" ] || continue
    cp -p "$new/$f" "$UT_DIR/.$f.new" && mv -f "$UT_DIR/.$f.new" "$UT_DIR/$f"
  done
  restart_service
  if service_loaded && ! wait_running 15; then
    log "本体：$tag 启动失败，回滚到 ${current}。最后的日志：$(tail -n 5 "$LOGS/sing-box.log" | tr '\n' ' ')"
    for f in $CORE_FILES; do
      [ -e "$BACKUP/core/$f" ] && cp -p "$BACKUP/core/$f" "$UT_DIR/.$f.new" && mv -f "$UT_DIR/.$f.new" "$UT_DIR/$f"
    done
    restart_service
    echo "$tag" > "$STATE/core-incompatible"; give_back "$STATE/core-incompatible"
    mark core-checked
    return 1
  fi

  # The scripts and the .command files of the new package.
  for f in "$new"/.ut/*.sh; do
    cp -p "$f" "$UT_DIR/.ut/.$(basename "$f").new" && mv -f "$UT_DIR/.ut/.$(basename "$f").new" "$UT_DIR/.ut/$(basename "$f")"
  done
  for f in "$new"/*.command; do
    [ -e "$f" ] || continue
    cp -p "$f" "$UT_DIR/.$(basename "$f").new" && mv -f "$UT_DIR/.$(basename "$f").new" "$UT_DIR/$(basename "$f")"
  done
  # settings.conf stays the user's; config.json is never part of the package.
  # shellcheck disable=SC2086 # CORE_FILES is a list
  give_back "$UT_DIR/.ut" "$UT_DIR"/*.command $CORE_FILES "$UT_DIR/LICENSE" "$UT_DIR/使用说明.txt" "$BACKUP"
  rm -rf "$TMP/pkg" "$STATE/core-incompatible"
  mark core-checked
  log "本体：已更新到 ${tag}（旧版本在 backup/core）"
}

cd "$UT_DIR" || exit 1
status=0
if [ -n "$CONFIG_URL" ] && due config-updated "$CONFIG_UPDATE_HOURS"; then
  update_config || status=1
fi
if due core-checked "$CORE_UPDATE_HOURS"; then
  update_core || status=1
fi
trim_log "$LOGS/update.log"
exit "$status"
