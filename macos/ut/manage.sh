#!/bin/bash
# The menu behind 管理.command.
set -uo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
become_root "$@"

ago() { # FILE: "N 小时前" from a timestamp file
  local t
  t=$(cat "$1" 2>/dev/null) || { echo "从未"; return; }
  local m=$((($(date +%s) - t) / 60))
  if [ "$m" -lt 60 ]; then echo "$m 分钟前"; else echo "$((m / 60)) 小时前"; fi
}

status() {
  say ""
  say "== sing-box-ut =="
  say "目录：$UT_DIR"
  say "版本：$(cat "$UT_DIR/VERSION" 2>/dev/null || echo 未知)（macOS $(sw_vers -productVersion)，${UT_ARCH}）"
  if [ ! -f "$UT_PLIST" ]; then
    say "服务：未安装（双击「安装.command」）"
  elif ! service_loaded; then
    say "服务：已停止（选 1 启动；重启电脑也会自动启动）"
  elif service_running; then
    say "服务：运行中（pid $(service_pid)）"
  else
    say "服务：没有运行，最后的日志："
    tail -n 5 "$LOGS/sing-box.log" 2>/dev/null | sed 's/^/  /'
  fi
  if [ -n "$CONFIG_URL" ]; then
    say "配置：订阅更新于 $(ago "$STATE/config-updated")，每 $CONFIG_UPDATE_HOURS 小时"
  else
    say "配置：本地 config.json（settings.conf 里没有订阅地址）"
  fi
  say "本体：上次检查 $(ago "$STATE/core-checked")，每 $CORE_UPDATE_HOURS 小时"
  if [ -f "$STATE/core-incompatible" ]; then
    say "  ⚠ 新版本 $(cat "$STATE/core-incompatible") 没有装上（不接受当前配置或启动失败），详见更新日志"
  fi
  if url=$(dashboard_url); then say "面板：$url"; fi
}

while true; do
  status
  say ""
  say "1) 启动/重启   2) 停止   3) 立即更新（配置和本体）"
  say "4) 看运行日志  5) 看更新日志  6) 打开面板  7) 打开文件夹  0) 退出"
  printf '> '
  read -r choice || exit 0
  case $choice in
    1)
      if [ ! -f "$UT_PLIST" ]; then
        say "服务未安装，请先双击「安装.command」"
      elif check_config "$CONFIG"; then
        if service_loaded; then launchctl kickstart -k "system/$UT_LABEL"; else launchctl bootstrap system "$UT_PLIST"; fi
        if wait_running 15; then say "✓ 已启动"; else say "✗ 没能保持运行，看运行日志"; fi
      else
        say "✗ config.json 没有通过检查，未重启"
      fi ;;
    2)
      # Unloaded, the KeepAlive job stays stopped; the plist loads it again at boot.
      launchctl bootout "system/$UT_LABEL" 2>/dev/null
      say "已停止（重启电脑或选 1 会再启动）" ;;
    3) /bin/bash "$UT_DIR/.ut/update.sh" --now 2>&1 | tee -a "$LOGS/update.log" ;;
    4) tail -n 40 "$LOGS/sing-box.log" 2>/dev/null ;;
    5) tail -n 40 "$LOGS/update.log" 2>/dev/null ;;
    6) if url=$(dashboard_url); then sudo -u "$(stat -f %Su "$UT_DIR")" open "$url"; else say "config.json 里没有 api 服务或 clash_api"; fi ;;
    7) sudo -u "$(stat -f %Su "$UT_DIR")" open "$UT_DIR" ;;
    0 | q | "") exit 0 ;;
  esac
done
