#!/usr/bin/env bash
# End-to-end check of the macOS package on a macOS runner (needs passwordless
# sudo): install as a launchd service, proxy a request, update the config from
# a subscription (reload), update the core, refuse a core that rejects the
# config, roll back a core that does not start, uninstall. Releases and
# subscriptions are local files (file:// URLs); only the proxied request goes
# out to the network.
#
# usage: test/macos-smoke.sh PACKAGE.tar.gz ARCH
set -euo pipefail
pkg=$(cd "$(dirname "$1")" && pwd)/$(basename "$1"); arch=$2
root=$(mktemp -d)
# Unpacked into Downloads (protected by TCC, the service could not read it):
# install moves the folder to the home folder, here UT_HOME. Paths with spaces
# must work.
home="$root/with space"
src="$home/Downloads/sing-box-ut"
dir="$home/sing-box-ut"
mkdir -p "$home/Downloads" "$root/releases"
tar -xzf "$pkg" -C "$home/Downloads"
label=$(sed -n 's/^UT_LABEL="\([^"]*\)".*/\1/p' "$src/.ut/common.sh")
[ -n "$label" ] || { echo "FAIL: no label in common.sh"; exit 1; }
version=$(cat "$src/VERSION")

cleanup() {
  for d in "$dir" "$src"; do [ -f "$d/.ut/uninstall.sh" ] && { sudo /bin/bash "$d/.ut/uninstall.sh" >/dev/null 2>&1 || true; }; done
  sudo rm -rf "$root"
}
trap cleanup EXIT
fail() { echo "FAIL: $*"; echo "--- sing-box.log"; tail -n 30 "$dir/logs/sing-box.log" 2>/dev/null || true
  echo "--- update.log"; tail -n 30 "$dir/logs/update.log" 2>/dev/null || true; exit 1; }
step() { echo; echo "== $*"; }

config() { # PORT
  cat <<JSON
{
  "log": { "level": "info" },
  "inbounds": [ { "type": "mixed", "listen": "127.0.0.1", "listen_port": $1 } ],
  "outbounds": [ { "type": "direct" } ]
}
JSON
}
through() { # PORT: a request through the proxy
  local _
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    if [ "$(curl -s -o /dev/null -w '%{http_code}' --noproxy '' --max-time 10 \
      -x "socks5h://127.0.0.1:$1" https://www.gstatic.com/generate_204)" = 204 ]; then
      return 0
    fi
    sleep 1
  done
  return 1
}
running() { sudo launchctl print "system/$label" 2>/dev/null | grep -q 'pid = '; }

# A release list with one package, after an older release that GitHub may list
# first (the releases of one day come by tag as text). sing-box replaced by FAKE (a script) if given.
release() { # VERSION [FAKE]
  local v=$1 stage name sum
  stage=$(mktemp -d)
  tar -xzf "$pkg" -C "$stage"
  echo "$v" > "$stage/sing-box-ut/VERSION"
  if [ -n "${2:-}" ]; then printf '%s\n' "$2" > "$stage/sing-box-ut/sing-box"; chmod 755 "$stage/sing-box-ut/sing-box"; fi
  name="sing-box_darwin_${arch}.tar.gz"
  (cd "$stage" && tar -czf "$root/releases/$name" sing-box-ut)
  rm -rf "$stage"
  sum=$(shasum -a 256 "$root/releases/$name" | cut -d' ' -f1)
  cat > "$root/releases/list.json" <<JSON
[
  { "tag_name": "v0.0.0-ut.9", "draft": false, "prerelease": false, "body": null, "published_at": "2026-01-01T10:00:00Z",
    "assets": [ { "name": "$name", "browser_download_url": "file://$root/releases/older", "digest": null, "label": null } ] },
  { "tag_name": "v$v", "published_at": "2026-01-01T12:00:00Z", "draft": false, "prerelease": false, "body": null,
    "assets": [ { "name": "$name", "browser_download_url": "file://$root/releases/$name", "digest": "sha256:$sum", "label": null } ] }
]
JSON
}
update_now() {
  # launchd's own run (at load) holds the lock for a moment: wait for it.
  local _
  for _ in $(seq 1 60); do [ -d "$dir/tmp/update.lock" ] || break; sleep 1; done
  sudo UT_RELEASES_URL="file://$root/releases/list.json" /bin/bash "$dir/.ut/update.sh" --now 2>&1 | sudo tee -a "$dir/logs/update.log" || true
}

step "install ($version, $label)"
config 20808 > "$src/config.json"
# launchd runs update.sh at load, against the real GitHub releases: mark both
# updates as just done so that run has nothing to do (otherwise it may download
# a real release, a candidate's version being unpublished, and hold the lock
# while the steps below run update.sh).
mkdir -p "$src/state"
date +%s > "$src/state/core-checked"
date +%s > "$src/state/config-updated"
sudo UT_NO_OPEN=1 UT_HOME="$home" /bin/bash "$src/.ut/install.sh" < /dev/null || fail "install"
[ ! -e "$src" ] && [ -x "$dir/sing-box" ] || fail "folder not moved out of Downloads"
[ -f "/Library/LaunchDaemons/$label.plist" ] && [ -f "/Library/LaunchDaemons/$label.update.plist" ] || fail "plists missing"
running || fail "service not running"
through 20808 || fail "no request through port 20808"
echo "ok: moved out of Downloads, installed, request through the proxy"

step "config from a subscription, reloaded"
config 20818 > "$root/sub.json"
printf 'CONFIG_URL="file://%s/sub.json"\n' "$root" >> "$dir/settings.conf"
release "$version" # the core is current
update_now
cmp -s "$root/sub.json" "$dir/config.json" || fail "config not replaced"
[ -f "$dir/backup/config.json" ] || fail "no config backup"
through 20818 || fail "no request through the new port 20818 after reload"
grep -q '已是最新' "$dir/logs/update.log" || fail "core not reported current"
echo "ok: config replaced and reloaded; core current"

step "a subscription that fails sing-box check is not applied"
echo '{ "inbounds": [ { "type": "no-such-type" } ] }' > "$root/sub.json"
update_now
config 20818 | cmp -s - "$dir/config.json" || fail "a bad config replaced the good one"
echo "ok: bad config refused"
config 20818 > "$root/sub.json"

step "core update"
release 9.9.1-test
update_now
[ "$(cat "$dir/VERSION")" = 9.9.1-test ] || fail "VERSION is $(cat "$dir/VERSION"), not 9.9.1-test"
running || fail "service not running after the update"
through 20818 || fail "no request through the proxy after the update"
[ -f "$dir/backup/core/sing-box" ] || fail "no backup of the old core"
echo "ok: updated to 9.9.1-test"

step "a core that rejects the config is not installed"
# shellcheck disable=SC2016 # a script for the fake core
release 9.9.2-test '#!/bin/sh
case $1 in version) echo "sing-box version 9.9.2-test" ;; check) echo "FATAL test: rejected" >&2; exit 1 ;; *) exit 1 ;; esac'
update_now
[ "$(cat "$dir/VERSION")" = 9.9.1-test ] || fail "an incompatible core was installed"
[ "$(cat "$dir/state/core-incompatible" 2>/dev/null)" = v9.9.2-test ] || fail "core-incompatible not recorded"
running || fail "service not running"
echo "ok: incompatible core refused"

step "a core that does not start is rolled back"
# shellcheck disable=SC2016 # a script for the fake core
release 9.9.3-test '#!/bin/sh
case $1 in version) echo "sing-box version 9.9.3-test" ;; check) exit 0 ;; *) exit 1 ;; esac'
update_now
[ "$(cat "$dir/VERSION")" = 9.9.1-test ] || fail "no rollback: VERSION is $(cat "$dir/VERSION")"
grep -q '回滚' "$dir/logs/update.log" || fail "rollback not logged"
sleep 2
running || fail "service not running after the rollback"
through 20818 || fail "no request through the proxy after the rollback"
echo "ok: rolled back"

step "uninstall"
sudo /bin/bash "$dir/.ut/uninstall.sh" || fail "uninstall"
[ ! -e "/Library/LaunchDaemons/$label.plist" ] || fail "plist left behind"
if sudo launchctl print "system/$label" >/dev/null 2>&1; then fail "service still loaded"; fi
echo
echo PASS
