#!/bin/bash
# Install or repair: run by 安装.command. Idempotent; after moving the folder,
# run it again (a folder in Downloads, Desktop, Documents etc. moves itself to
# the home folder first). Everything stays in this folder except the two launchd plists,
# which launchd only reads from /Library/LaunchDaemons.
#
# Non-interactive (tests): UT_CONFIG_URL=... or an existing config.json, and
# UT_NO_OPEN=1 to skip opening Finder and the browser.
set -euo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
become_root "$@"

# macOS protects Downloads, Desktop, Documents, iCloud Drive and external
# volumes (TCC): Terminal may read them, but the launchd service (root
# /bin/bash) gets "Operation not permitted" and never starts. Move the folder
# to the user's home folder, which is not protected, and go on from there.
# UT_HOME (tests) replaces the home folder.
owner=$(stat -f %Su "$UT_DIR")
home=${UT_HOME:-$(dscl . -read "/Users/$owner" NFSHomeDirectory 2>/dev/null | sed -n 's/^NFSHomeDirectory: //p')}
# Compared with UT_DIR, which is resolved (pwd -P; /var is /private/var).
[ -z "$home" ] || home=$(cd "$home" 2>/dev/null && pwd -P || printf '%s' "$home")
case "$UT_DIR/" in
  "$home"/Downloads/*|"$home"/Desktop/*|"$home"/Documents/*|"$home"/Library/*|\
  "$home"/Movies/*|"$home"/Music/*|"$home"/Pictures/*|"$home"/Public/*|/Volumes/*)
    [ -n "$home" ] || die "这个文件夹在系统保护的位置（$UT_DIR），后台服务读不到。请把它移到你的个人文件夹（主目录）下，再双击「安装.command」"
    target="$home/sing-box-ut"
    say "这个位置（${UT_DIR}）受 macOS 保护，开机运行的服务读不到。"
    if [ -e "$target" ]; then
      say "${target} 已经存在（以前装过）。"
      say "要更新的话不必重新下载：已安装的会自动更新。要重装就用那个文件夹里的「安装.command」；"
      say "或者先把它删掉（先用里面的「卸载.command」），再双击这里的「安装.command」。"
      [ -n "${UT_NO_OPEN:-}" ] || sudo -u "$owner" open "$target"
      die "没有移动，安装未完成"
    fi
    say "移动到 ${target} ……"
    mv "$UT_DIR" "$target" || die "移动失败，请手动把文件夹拖到个人文件夹（主目录）下，再双击那里的「安装.command」"
    cd "$target"
    exec /bin/bash "$target/.ut/install.sh" "$@"
    ;;
esac

say "== sing-box-ut 安装 =="
say "目录：$UT_DIR"

# Files downloaded with a browser carry the quarantine flag; Gatekeeper then
# refuses the unsigned binary and library.
xattr -dr com.apple.quarantine "$UT_DIR" 2>/dev/null || true
mkdir -p "$DATA" "$LOGS" "$STATE" "$BACKUP" "$TMP"

[ -x "$SING_BOX" ] || die "找不到 ${SING_BOX}，请重新解压完整的压缩包"
version=$(core_version)
[ -n "$version" ] || die "sing-box 无法运行（$(uname -m)，macOS $(sw_vers -productVersion)）。请确认下载的是本机架构的包：Intel 用 darwin_amd64，Apple 芯片用 darwin_arm64"
say "sing-box $version"

# A config: the subscription URL from settings.conf, one typed in now, or a
# config.json put into the folder.
if [ ! -f "$CONFIG" ]; then
  url=${UT_CONFIG_URL:-$CONFIG_URL}
  if [ -z "$url" ] && [ -t 0 ]; then
    say ""
    say "还没有 config.json。"
    say "粘贴配置的订阅地址（完整的 sing-box JSON 配置的下载链接）后回车；"
    say "或者直接回车，然后把 config.json 放进打开的文件夹，再双击一次「安装.command」。"
    printf '> '
    read -r url || url=
  fi
  if [ -z "$url" ]; then
    [ -n "${UT_NO_OPEN:-}" ] || open "$UT_DIR"
    die "没有配置，安装未完成"
  fi
  if [ "$url" != "$CONFIG_URL" ]; then
    # Remember it in settings.conf, so the config keeps updating.
    escaped=$(printf '%s' "$url" | sed 's/[\\"$`]/\\&/g')
    if grep -q '^CONFIG_URL=' "$UT_DIR/settings.conf" 2>/dev/null; then
      sed "s|^CONFIG_URL=.*|CONFIG_URL=\"$(printf '%s' "$escaped" | sed 's/[|&]/\\&/g')\"|" "$UT_DIR/settings.conf" > "$TMP/settings.conf"
      cat "$TMP/settings.conf" > "$UT_DIR/settings.conf"
      rm -f "$TMP/settings.conf"
    else
      printf 'CONFIG_URL="%s"\n' "$escaped" >> "$UT_DIR/settings.conf"
    fi
    CONFIG_URL=$url
  fi
  say "下载配置……"
  curl -fsSL --max-time 60 -A "sing-box $version" -o "$TMP/config.new" "$url" || die "下载失败：$url"
  check_config "$TMP/config.new" || die "下载的配置没有通过 sing-box check（见上面的错误）"
  mv "$TMP/config.new" "$CONFIG"
  date +%s > "$STATE/config-updated"
fi

say "检查配置……"
check_config "$CONFIG" || die "config.json 没有通过 sing-box check（见上面的错误），修改后再双击一次「安装.command」"

# The folder belongs to the user who unpacked it (so config.json and
# settings.conf stay editable); files the service creates are given back.
owner=$(stat -f %Su "$UT_DIR/sing-box")
chown -R "$owner" "$DATA" "$LOGS" "$STATE" "$BACKUP" "$TMP" "$CONFIG" 2>/dev/null || true

plist() { # LABEL SCRIPT EXTRA_XML
  cat <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$1</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/bash</string>
    <string>$dir_xml/.ut/$2</string>
  </array>
  <key>WorkingDirectory</key><string>$dir_xml</string>
  <key>RunAtLoad</key><true/>
$3
</dict>
</plist>
PLIST
}

xml_escape() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }
logs_xml=$(xml_escape "$LOGS")
dir_xml=$(xml_escape "$UT_DIR")

plist "$UT_LABEL" run.sh "  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>StandardOutPath</key><string>$logs_xml/sing-box.log</string>
  <key>StandardErrorPath</key><string>$logs_xml/sing-box.log</string>" > "$TMP/service.plist"

# Once at boot, then every hour; update.sh decides what is due (settings.conf).
plist "$UT_UPDATE_LABEL" update.sh "  <key>StartInterval</key><integer>3600</integer>
  <key>StandardOutPath</key><string>$logs_xml/update.log</string>
  <key>StandardErrorPath</key><string>$logs_xml/update.log</string>" > "$TMP/update.plist"

plutil -lint "$TMP/service.plist" "$TMP/update.plist" >/dev/null || die "生成的 plist 无效"

# Another copy of this package installed elsewhere uses the same labels.
if [ -f "$UT_PLIST" ] && ! grep -qF "<string>$dir_xml/.ut/run.sh</string>" "$UT_PLIST"; then
  say "注意：之前安装在别的目录，现在改为使用本目录。"
fi

for label in "$UT_LABEL" "$UT_UPDATE_LABEL"; do
  launchctl bootout "system/$label" 2>/dev/null || true
done
install -m 644 -o root -g wheel "$TMP/service.plist" "$UT_PLIST"
install -m 644 -o root -g wheel "$TMP/update.plist" "$UT_UPDATE_PLIST"
rm -f "$TMP/service.plist" "$TMP/update.plist"
launchctl bootstrap system "$UT_PLIST"
launchctl bootstrap system "$UT_UPDATE_PLIST"

say "启动中……"
if wait_running 20; then
  say "✓ sing-box 已在运行，开机会自动启动，并按 settings.conf 自动更新。"
else
  say "✗ sing-box 没能保持运行，最后的日志："
  tail -n 20 "$LOGS/sing-box.log" 2>/dev/null || true
  exit 1
fi

if url=$(dashboard_url); then
  say "面板：$url"
  [ -n "${UT_NO_OPEN:-}" ] || sudo -u "$owner" open "$url" 2>/dev/null || true
fi
say "以后用「管理.command」查看状态、立即更新或看日志。"
