#!/bin/bash
# Double-click in Finder (the first time: right click → 打开). Runs .ut/uninstall.sh.
cd "$(dirname "$0")" || exit 1
/bin/bash ./.ut/uninstall.sh
status=$?
echo
read -r -p "按回车关闭窗口…" _ || true
exit $status
