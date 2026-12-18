# Shared by the scripts of the macOS package. Sourced, not run.
# shellcheck disable=SC2034 # the variables are used by the scripts that source this
# macOS ships bash 3.2 and BSD tools: no associative arrays, no ${x,,},
# no `sed -i` without a suffix, no GNU `stat`, `timeout` or `realpath -m`.
#
# Write ${name} when non-ASCII text follows a variable: bash 3.2 otherwise takes
# the bytes of e.g. "）" as part of the name ("unbound variable" under set -u).
#
# launchd and sudo start the scripts without a locale; text tools need UTF-8.
export LC_ALL=en_US.UTF-8

# scripts/package-macos.sh fills in the three values below.
UT_REPOSITORY="@UT_REPOSITORY@"   # owner/name of the repository releases come from
UT_LABEL="@UT_LABEL@"             # launchd label of the service
UT_ARCH="@UT_ARCH@"               # amd64 | arm64: which package update.sh fetches

UT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
UT_UPDATE_LABEL="$UT_LABEL.update"
UT_PLIST="/Library/LaunchDaemons/$UT_LABEL.plist"
UT_UPDATE_PLIST="/Library/LaunchDaemons/$UT_UPDATE_LABEL.plist"

SING_BOX="$UT_DIR/sing-box"
CONFIG="$UT_DIR/config.json"
DATA="$UT_DIR/data"
LOGS="$UT_DIR/logs"
STATE="$UT_DIR/state"
BACKUP="$UT_DIR/backup"
TMP="$UT_DIR/tmp"

# Defaults, then settings.conf (KEY="value" lines; see the file).
CONFIG_URL=""
CONFIG_UPDATE_HOURS=12
CORE_UPDATE_HOURS=24
GITHUB_TOKEN=""
SYSTEM_DNS="223.5.5.5 119.29.29.29"
if [ -f "$UT_DIR/settings.conf" ]; then
  # shellcheck disable=SC1091
  . "$UT_DIR/settings.conf"
fi

say() { printf '%s\n' "$*"; }
log() { printf '%s %s\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$*"; }
die() { say "✗ $*" >&2; exit 1; }

need_root() {
  [ "$(id -u)" = 0 ] || die "需要管理员权限（请通过 .command 文件运行）"
}

# Re-run the calling script as root; the password is asked once in Terminal.
become_root() {
  if [ "$(id -u)" != 0 ]; then
    say "需要管理员权限，请输入本机登录密码（输入时不显示）："
    exec sudo /bin/bash "$UT_DIR/.ut/$(basename "$0")" "$@"
  fi
}

core_version() {
  "$SING_BOX" version 2>/dev/null | sed -n 's/^sing-box version //p' | sed -n 1p
}

# sing-box check with the paths the service uses (-D changes the directory first).
check_config() { # FILE
  mkdir -p "$DATA"
  "$SING_BOX" check -c "$1" -D "$DATA"
}

service_loaded() { launchctl print "system/$UT_LABEL" >/dev/null 2>&1; }

service_pid() {
  launchctl print "system/$UT_LABEL" 2>/dev/null | sed -n 's/^[[:space:]]*pid = \([0-9][0-9]*\).*/\1/p' | sed -n 1p
}

service_running() { [ -n "$(service_pid)" ]; }

restart_service() {
  if service_loaded; then
    launchctl kickstart -k "system/$UT_LABEL"
  fi
}

# Wait up to $1 seconds for the service to run and keep running for 3 s.
wait_running() { # SECONDS
  local waited=0 pid
  while [ "$waited" -lt "$1" ]; do
    pid=$(service_pid)
    if [ -n "$pid" ]; then
      sleep 3
      [ "$(service_pid)" = "$pid" ] && return 0
    fi
    sleep 1
    waited=$((waited + 1))
  done
  return 1
}

# Keep a log file below 10 MB (launchd appends, so truncating in place is safe).
trim_log() { # FILE
  [ -f "$1" ] || return 0
  local size
  size=$(wc -c < "$1" | tr -d ' ')
  if [ "$size" -gt 10485760 ]; then
    tail -c 1048576 "$1" > "$1.tmp" && cat "$1.tmp" > "$1" && rm -f "$1.tmp"
  fi
}

# The dashboard address from config.json: the api service (which serves the
# dashboard), else the Clash API's external UI. plutil reads JSON.
dashboard_url() {
  local addr="" path="/" i=0 type host port
  while type=$(plutil -extract "services.$i.type" raw -o - "$CONFIG" 2>/dev/null); do
    if [ "$type" = api ]; then
      host=$(plutil -extract "services.$i.listen" raw -o - "$CONFIG" 2>/dev/null) || host=127.0.0.1
      port=$(plutil -extract "services.$i.listen_port" raw -o - "$CONFIG" 2>/dev/null) || port=
      [ -n "$port" ] && addr="$host:$port"
      break
    fi
    i=$((i + 1))
  done
  if [ -z "$addr" ]; then
    addr=$(plutil -extract experimental.clash_api.external_controller raw -o - "$CONFIG" 2>/dev/null) || addr=
    path="/ui/"
  fi
  [ -n "$addr" ] || return 1
  case $addr in
    0.0.0.0:* | :* | "[::]":*) addr="127.0.0.1:${addr##*:}" ;;
  esac
  printf 'http://%s%s\n' "$addr" "$path"
}

# System DNS. sing-box on macOS (unlike SFM) leaves the system's DNS servers
# alone, and its TUN only sees queries to addresses routed into it: a router
# (192.168.x.x, excluded by most configs) or an IPv6 router address is asked
# directly, and the GFW answers for it. So while a config with a TUN inbound is
# in use, every network service gets SYSTEM_DNS: public addresses, which the TUN
# captures (hijack-dns), and which still work directly when sing-box is stopped.
# The user's own settings are saved once in state/dns-original and put back by
# dns_restore (uninstall, a config without TUN, or SYSTEM_DNS="").
DNS_ORIGINAL="$STATE/dns-original"

config_has_tun() {
  grep -Eq '"type"[[:space:]]*:[[:space:]]*"tun"' "$CONFIG" 2>/dev/null
}

network_services() { # one per line; a leading * marks a disabled one
  networksetup -listallnetworkservices 2>/dev/null | sed 1d | sed 's/^\*//'
}

dns_take() {
  [ -n "$SYSTEM_DNS" ] && config_has_tun || { dns_restore; return 0; }
  mkdir -p "$STATE"
  if [ ! -f "$DNS_ORIGINAL" ]; then
    network_services | while IFS= read -r svc; do
      cur=$(networksetup -getdnsservers "$svc" 2>/dev/null < /dev/null | tr '\n' ' ' | sed 's/ *$//')
      case "$cur" in ""|There*) cur=Empty ;; esac
      printf '%s\t%s\n' "$svc" "$cur"
    done > "$DNS_ORIGINAL.new" && mv "$DNS_ORIGINAL.new" "$DNS_ORIGINAL"
  fi
  network_services | while IFS= read -r svc; do
    # shellcheck disable=SC2086 # one argument per server
    networksetup -setdnsservers "$svc" $SYSTEM_DNS 2>/dev/null < /dev/null || true
  done
  log "系统 DNS 设为 ${SYSTEM_DNS}（原设置在 state/dns-original）"
}

dns_restore() {
  [ -f "$DNS_ORIGINAL" ] || return 0
  while IFS="$(printf '\t')" read -r svc servers; do
    [ -n "$svc" ] || continue
    # shellcheck disable=SC2086 # one argument per server
    networksetup -setdnsservers "$svc" $servers 2>/dev/null < /dev/null || true
  done < "$DNS_ORIGINAL"
  rm -f "$DNS_ORIGINAL"
  log "系统 DNS 已恢复原设置"
}
