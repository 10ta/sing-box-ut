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
