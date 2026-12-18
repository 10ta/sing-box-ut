#!/bin/bash
# Behind 卸载.command: stop the service and remove the two launchd plists.
# The folder stays; delete it yourself when it is no longer wanted.
set -uo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
become_root "$@"
for label in "$UT_LABEL" "$UT_UPDATE_LABEL"; do
  launchctl bootout "system/$label" 2>/dev/null || true
done
rm -f "$UT_PLIST" "$UT_UPDATE_PLIST"
dns_restore
say "✓ 已停止并取消开机启动。这个文件夹可以直接删除（里面的 config.json 和 settings.conf 请自行保留）。"
