#!/usr/bin/env bash
# Let the desktop client (SFW) show the dashboard's custom background.
# The client's page CSP (electron.vite.config.ts) allows images only from
# 'self' and data:, which blocks a background URL (http/https) and a picked
# local file (a blob: URL). Adds blob:, http: and https: to img-src, images
# only; the rest of the policy stays upstream's. Fails if upstream's line is
# no longer there, so a change upstream is noticed rather than ignored.
#
# usage: scripts/desktop-csp.sh CLIENT_DIR   (work/clients/desktop)
set -euo pipefail
file="$1/electron.vite.config.ts"
old="\"img-src 'self' data:\","
new="\"img-src 'self' data: blob: http: https:\", // sing-box-ut: dashboard background"
if ! grep -qF "$old" "$file"; then
  echo "desktop-csp: $file no longer has $old; update scripts/desktop-csp.sh" >&2
  exit 1
fi
python3 - "$file" "$old" "$new" <<'PY'
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
assert text.count(old) == 1, f"{old} appears {text.count(old)} times"
open(path, "w").write(text.replace(old, new))
PY
grep -n "img-src" "$file"
