#!/bin/bash
# What the launchd service runs (as root): sing-box with this folder's config,
# working directory data/. launchd restarts it when it exits.
set -u
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
mkdir -p "$DATA" "$LOGS"
trim_log "$LOGS/sing-box.log"
if [ ! -f "$CONFIG" ]; then
  log "没有 config.json，等待配置……"
  sleep 30
  exit 1
fi
dns_take
# Absolute paths: -D changes the directory before the config is read.
exec "$SING_BOX" run -c "$CONFIG" -D "$DATA"
