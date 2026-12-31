#!/usr/bin/env bash
# Check that an inbound can bind to the interface of a WireGuard endpoint in the
# same config: the interface has to exist before the inbounds start. Linux, as
# root (it creates an interface). No peer is involved.
# usage: test/wireguard-bind.sh SING_BOX_BIN
set -euo pipefail
singbox=$(realpath "$1")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cat > "$work/config.json" <<'JSON'
{
  "log": { "level": "info" },
  "inbounds": [
    {
      "type": "direct",
      "tag": "bound",
      "listen": "::",
      "listen_port": 17931,
      "bind_interface": "utwgbind0",
      "override_address": "127.0.0.1",
      "override_port": 9
    }
  ],
  "endpoints": [
    {
      "type": "wireguard",
      "tag": "wg",
      "system": true,
      "name": "utwgbind0",
      "address": ["10.254.77.1/32"],
      "private_key": "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA=",
      "peers": [
        {
          "address": "127.0.0.1",
          "port": 9,
          "public_key": "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8=",
          "allowed_ips": ["10.254.77.2/32"]
        }
      ]
    }
  ],
  "outbounds": [
    { "type": "direct", "tag": "direct" }
  ],
  "route": { "final": "direct" }
}
JSON
"$singbox" run -c "$work/config.json" >"$work/log" 2>&1 &
pid=$!
for _ in $(seq 100); do
  if grep -q "sing-box started" "$work/log" || ! kill -0 "$pid" 2>/dev/null; then break; fi
  sleep 0.1
done
bound=$(ss -Hlnu "sport = :17931" || true)
kill "$pid" 2>/dev/null || true
wait "$pid" 2>/dev/null || true
if grep -q "sing-box started" "$work/log" && [[ $bound == *%utwgbind0:17931* ]]; then
  echo "ok: the inbound listens on utwgbind0"
else
  echo "FAIL: the inbound is not bound to the WireGuard interface"; echo "socket: $bound"; cat "$work/log"; exit 1
fi
