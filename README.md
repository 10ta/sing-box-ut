# sing-box-ut

**English** · [简体中文](README.zh-CN.md)

Patches that give sing-box Xray's XHTTP client (split upload/download) and WARP over MASQUE, so clients can drop xray-core.

[![build](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml/badge.svg)](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml)

What works today, each XHTTP item tested against a real Xray server:

- Upload and download through two different servers (Xray `downloadSettings`), each with its own address, TLS and XHTTP options.
- `stream-up` and `packet-up` modes, over HTTP/2, HTTP/3 (QUIC) and HTTP/1.1.
- VLESS encryption (`mlkem768x25519plus`), X-Padding obfuscation, XMUX, uTLS fingerprints.
- BBR or Brutal congestion control over HTTP/3 (`force-brutal` in Xray's `finalmask.quicParams`).
- Cloudflare WARP and Zero Trust over MASQUE (HTTP/3) in the `masque-client` endpoint, Brutal or BBR included. Tested against a local stand-in for Cloudflare's edge, not yet against Cloudflare itself.
- Quality tests (failure rate, median, p90) per node, a `urltest` option that selects by them and leaves out degraded nodes, and a `ut_balance` group that spreads sites over several protocols of one server. A hysteria2 outbound can check its route against fresh source ports and move new connections to a better one (`ut_reroute`).
- `hachimi`, a new QUIC proxy inbound and outbound: Hysteria 2's wire format with a congestion control that stops filling the bottleneck queue (delay brake, loss compensation, policer detection, a shared `max_mbps` cap). Checked in CI by a network simulation and loopback tests, not yet on a real server.
- Upstream's web dashboard with right-click URL tests, click-for-quality tests, a configurable test URL and a custom background, served by sing-box's `api` service.

## Contents

- [Why sing-box-ut?](#-why-sing-box-ut)
- [Quick Start](#-quick-start)
- [Installation](#-installation)
- [Usage](#-usage)
- [Configuration](#-configuration)
- [Update & Maintenance](#-update--maintenance)
- [How It Works](#-how-it-works)
- [Project Structure](#-project-structure)
- [Development](#-development)
- [Limitations & Roadmap](#-limitations--roadmap)
- [Upstream & Differences](#-upstream--differences)
- [Documentation](#-documentation)
- [License](#-license)

## 💡 Why sing-box-ut?

Xray's XHTTP can send uploads to one server and downloads to another (`downloadSettings`). No sing-box build could, so a sing-box client that needs it has to run xray-core next to it. This repository builds the latest sing-box alpha with the XHTTP client and VLESS encryption of [sing-box-lx](https://github.com/Leadaxe/sing-box-lx), plus the missing split download.

The same goes for Cloudflare WARP over MASQUE: Xray reaches it with `masqueSettings.warp`, but upstream's `masque-client` speaks only standard CONNECT-IP, which Cloudflare's edge does not accept. This repository adds a `warp` mode to it.

- ✅ Good fit: a sing-box client that talks to an Xray server over VLESS + XHTTP, with or without `downloadSettings`; or one that uses WARP or Zero Trust over MASQUE instead of running Xray or usque.
- ❌ Not a fit: you need the Vision flow (`xtls-rprx-vision` is not supported for now), an XHTTP server (client only, keep Xray on the server), `stream-one` mode with a split download, or WARP over HTTP/2 (TCP), which is not done yet.

## 🚀 Quick Start

Build from source on Linux. Needs git, bash, python3 and the Go version upstream builds with (1.27.4 for `v1.15.0-alpha.17`).

```bash
git clone https://github.com/10ta/sing-box-ut
cd sing-box-ut
scripts/prepare.sh work
scripts/build.sh work sing-box
./sing-box version
```

`prepare.sh` assembles the source in `work/` from the sing-box tag in `upstream.ref` and the sing-box-lx commit in `lx.ref`. The last command prints the version, which ends in `-ut`:

```text
sing-box version 1.15.0-alpha.17-ut
```

## 📦 Installation

Prebuilt files are attached to each [release](https://github.com/10ta/sing-box-ut/releases), one prerelease per build: `<tag>-ut`, then `<tag>-ut.2`, `<tag>-ut.3`, … for later builds of the same sing-box tag. Package managers order them correctly, so the newest one always wins an upgrade. Every file is named `sing-box_<version>_<os>_<arch>.<ext>`, except the Windows client installer, `SFW_<version>_windows_<arch>.exe`, and the dashboard, `sing-box-dashboard_<version>.zip`.

| File | For |
|---|---|
| `sing-box_<version>_linux_amd64.deb`, `…_arm64.deb` | Debian and Ubuntu. Same package name and layout as the official `sing-box` package, which it replaces. Includes `/usr/lib/libcronet.so` for the naive outbound |
| `sing-box_<version>_linux_amd64.tar.gz`, `…_arm64.tar.gz` | Any Linux with glibc: `sing-box` and `libcronet.so` in one directory, no installation |
| `sing-box_<version>_windows_amd64.zip`, `…_arm64.zip` | Windows: one folder with `sing-box.exe` and `libcronet.dll` for the naive outbound (keep them together) |
| `sing-box_<version>_android_arm64.apk` | Android: sing-box for Android (SFA) with the patched core, for arm64-v8a devices. The app and its core report the `-ut` version |
| `SFW_<version>_windows_amd64.exe`, `…_arm64.exe` | Windows: installer of SFW, upstream's native Windows client ([sing-box-for-windows](https://github.com/SagerNet/sing-box-for-windows), since sing-box 1.15.0-beta.2; it replaced the Electron client), whose service runs the patched core. The app and its core report the `-ut` version |
| `sing-box_<version>_darwin_amd64.tar.gz`, `…_arm64.tar.gz` | macOS 12 or later (Intel: amd64, Apple silicon: arm64): a folder that installs itself as a service, starts at boot and updates its config and itself, see [macOS](#macos) |
| `sing-box-dashboard_<version>.zip` | The web dashboard for the `api` service, see [Dashboard](#dashboard). Also on the `dashboard-pages` branch |

The Android app keeps the official application id, so it cannot be installed next to the official SFA, and switching between the two needs an uninstall first. An APK whose name ends in `_throwaway-key` was signed with a one-off key and cannot be updated in place.

The app's update check (**Settings → App → Check for updates**, and **Auto update** for a silent install through Shizuku or root) asks this repository's releases, not the official ones, whatever the track setting says; keep the update source on GitHub (F-Droid offers the official APK, which does not install over this one). It reads `sing-box_<version>_android_arm64.json` (the version code: upstream's × 100 + N of `-ut.N`), so every `-ut` build counts as newer. An APK from an earlier release (up to `v1.15.0-alpha.18-ut`; it still asks the official releases) has to be updated by hand once.

With the default install method (system package installer), **Update** downloads the APK and opens Android's own install screen for it: confirm with **Update** (the first time, Android asks to allow SFA to install apps). Upstream's silent install showed nothing once the download finished. The VPN is stopped before the install screen opens; if you cancel there, start it again. Root and Shizuku keep upstream's silent install; background **Auto update** installs only with one of those, otherwise the update is offered at the next launch. If installing fails, **View release** in the update dialog opens the release page, where the APK can be downloaded and installed by hand.

The Windows client is signed with a self-signed certificate, so SmartScreen warns on first run (**More info → Run anyway**). It replaces an installed official SFW; uninstall the old Electron SFW (releases up to `1.15.0-beta.1-ut.*`) first. Leave its update check off: it offers upstream's official installer, which would replace the patched core. The native client has its own interface, not the web dashboard: the dashboard's additions (quality badges, right-click tests, test URL, background) are in the browser only, while the core's (`ut_quality`, `ut_balance`, `ut_reroute`, XHTTP, WARP) work in SFW too. A release without the installer gets it from the daily update once the Windows client has caught up.

### macOS

Upstream's macOS client (SFM) needs macOS 13 and lacks these patches. The macOS archive is a folder, `sing-box-ut/`, that runs the patched core as a launchd service:

1. Unpack it anywhere (moved later: run the installer again). macOS does not let a background service read Downloads, Desktop, Documents, iCloud Drive or external disks, so an installer started there first moves the folder to your home folder (`~/sing-box-ut`) and goes on from there.
2. Right-click `安装.command` (Install) → **Open** (the first time only: the scripts are unsigned), enter your login password.
3. Paste the URL of your config (a complete sing-box JSON, like SFA's remote profiles), or press Enter and put `config.json` into the folder, then run the installer again.

The service runs as root (TUN needs it), starts at boot and restarts when it exits. Every hour it checks what `settings.conf` says is due: the config from `CONFIG_URL` (every 12 h by default: `sing-box check`, replaced only if it changed, then reloaded), and a newer release of this repository (every 24 h: checked with the current config by the new binary before it is installed, rolled back if the service does not come up). `管理.command` (Manage) shows the state, starts, stops, updates now, shows the logs and opens the dashboard; `卸载.command` (Uninstall) removes the service. sing-box on macOS does not change the system's DNS servers (SFM does), so queries to a router (often excluded from the TUN) would skip it and get polluted answers: while the config has a TUN inbound, the service sets every network service's DNS to `SYSTEM_DNS` in `settings.conf` (`223.5.5.5 119.29.29.29`, public addresses the TUN captures, still usable directly when it is stopped; empty: left alone) and the uninstaller puts the old settings back. Everything, logs, backups and downloads included, stays in the folder; only the two launchd plists go to `/Library/LaunchDaemons`.

The binary runs on macOS 12 and later. The naive outbound loads `libcronet.dylib` from the folder, which needs macOS 13 (current Chromium): on macOS 12 a config with a naive outbound does not work. The USB/IP service (`with_usbip`) is left out, as in upstream's own build for older macOS: it needs macOS 15 APIs. Since the service runs as root from a folder you own, whatever can change that folder can run code as root.

## 🧭 Usage

### Verify a build against a real Xray server

Needs bash, python3, curl and unzip, with ports 1080, 6501, 6502 and 8000 free on 127.0.0.1.

```bash
curl -fsSL -o xray.zip https://github.com/XTLS/Xray-core/releases/download/v26.11.9/Xray-linux-64.zip
unzip -q xray.zip xray -d xray-bin
test/interop/run.sh ./sing-box xray-bin/xray
```

Each case fetches a 5 MB file through the proxy and checks that the download request went through the second address. `plain` is cleartext HTTP/1.1. `full` uses TLS 1.3, HTTP/2, uTLS, VLESS encryption, X-Padding obfuscation and XMUX together. `h3` is `full` over HTTP/3. `brutal` is `h3` plus `quic_params` (Brutal on the upload half, BBR on the download half) and checks the client log shows Brutal running. Expected output:

```text
== stream-up / plain
ok: payload intact, 1 connection(s) via the download server
== packet-up / plain
ok: payload intact, 1 connection(s) via the download server
== stream-up / full
ok: payload intact, 1 connection(s) via the download server
== packet-up / full
ok: payload intact, 1 connection(s) via the download server
== stream-up / h3
ok: payload intact, 1 connection(s) via the download server
== packet-up / h3
ok: payload intact, 1 connection(s) via the download server
== stream-up / brutal
ok: payload intact, 1 connection(s) via the download server
PASS
```

### Build for another platform, or pack a .deb

```bash
env GOOS=windows GOARCH=arm64 scripts/build.sh work sing-box.exe
scripts/package-deb.sh work sing-box amd64 1.15.0-alpha.17-ut sing-box_amd64.deb
```

## 🔧 Configuration

On top of sing-box-lx's XHTTP options there are two objects in the XHTTP transport: `download` (split upload and download) and `quic_params` (HTTP/3 congestion control). The `masque-client` endpoint gets `warp` (Cloudflare WARP, [below](#cloudflare-warp-over-masque)) and the same `quic_params`. Defaults and behaviour of every field are in the comments of the [complete example](#complete-example). sing-box accepts `//` comments, so the examples work as they are. Replace every `<…>` placeholder with your own value.

### Minimal example

The fewest fields that connect to the server in [`examples/xray-server.json`](examples/xray-server.json):

```jsonc
{
  "type": "vless",
  "tag": "xhttp",
  "server": "up.example.com",
  "server_port": 443,
  "uuid": "<UUID>",
  "encryption": "<VLESS_ENCRYPTION>", // omit when the server's decryption is "none"
  "tls": {
    "enabled": true,
    "server_name": "up.example.com"   // no alpn: HTTP/2
  },
  "transport": {
    "type": "xhttp",                  // no mode: auto = packet-up
    "path": "/<SECRET_PATH>/",
    // match the server's xPadding* (placement queryInHeader is the default)
    "x_padding_obfs_mode": true,
    "x_padding_key": "<PADDING_KEY>",
    "x_padding_header": "X-Cache",
    "x_padding_method": "tokenish"
  }
}
```

### Complete example

Every field that takes effect is written out with its default; fields that only take effect in another mode or combination are listed as comments. Here the upload goes over HTTP/3 through a CDN with Brutal, the download over HTTP/2 straight to a second server. As a file: [`examples/sing-box-client.jsonc`](examples/sing-box-client.jsonc).

```jsonc
{
  "type": "vless",
  "tag": "xhttp-split",
  "server": "up.example.com",
  "server_port": 443,
  "uuid": "<UUID>",
  // = the server's "decryption"; omit when that is "none"
  "encryption": "<VLESS_ENCRYPTION>",
  // "flow": not supported (no Vision)
  // default "xudp"; also "packetaddr", or "" for none
  "packet_encoding": "xudp",
  // dial fields (detour, bind_interface, ...) work as usual and serve both halves
  "tls": {
    "enabled": true,
    "server_name": "up.example.com",
    // picks the HTTP version: exactly ["h3"] = HTTP/3 (QUIC, needs UDP to the server),
    // exactly ["http/1.1"] = HTTP/1.1, anything else = HTTP/2; REALITY is always HTTP/2
    "alpn": ["h3"],
    "min_version": "1.3"
    // "utls": ignored over HTTP/3 (QUIC uses a Chrome profile, a warning is logged)
    // "ech": not supported over HTTP/3
  },
  "transport": {
    "type": "xhttp",
    // auto | packet-up | stream-up | stream-one
    // auto = packet-up (REALITY: stream-one); with "download": packet-up (REALITY: stream-up)
    // stream-one cannot have "download"
    "mode": "stream-up",
    // sent as written (keep the trailing slash); text after "?" becomes the query
    "path": "/<SECRET_PATH>/",
    // default: tls.server_name, else the server address
    "host": "up.example.com",
    // extra request headers. No User-Agent: Chrome-like headers are added;
    // "User-Agent": "golang": none added; any other User-Agent: sent as is, none added
    "headers": {},
    // default "100-1000"; must lie inside the server's xPaddingBytes
    "x_padding_bytes": "92-1254",
    // the x_padding_* below must match the server's xPadding* settings
    // default false (padding in a Referer query, legacy); true enables the next four
    "x_padding_obfs_mode": true,
    "x_padding_key": "<PADDING_KEY>",       // default "x_padding"; unused with placement header
    "x_padding_header": "X-Cache",          // default "X-Padding"
    "x_padding_placement": "queryInHeader", // default; or cookie | header | query
    "x_padding_method": "tokenish",         // default "repeat-x"
    // where the session id goes, must match the server: path (default) | query | header | cookie
    "session_placement": "path",
    // "session_key": "X-Session",   // placement not path; default X-Session (header), x_session (query, cookie)
    // session id alphabet and length, both or neither; default a dashed UUID
    // "session_table": "Base62",    // literal ASCII, or hex HEX number alphabet Alphabet ALPHABET base36 BASE36 Base62
    // "session_length": "16-24",    // len(table)^min must exceed 2^31
    // default "POST"; "GET" only in packet-up (elsewhere it falls back to POST with a warning)
    "uplink_http_method": "POST",
    // default false: streamed bodies (stream-up, stream-one) carry Content-Type: application/grpc,
    // which stops CDNs and reverse proxies from buffering them
    "no_grpc_header": false,
    // packet-up only:
    // "seq_placement": "path",             // path | query | header | cookie, must match the server
    // "seq_key": "X-Seq",                   // placement not path; default X-Seq (header), x_seq (query, cookie)
    // "uplink_data_placement": "auto",     // auto (= body) | body | header | cookie
    // "uplink_data_key": "X-Data",          // header/cookie payload name; default X-Data (header), x_data (cookie)
    // "uplink_chunk_size": "3000-4000",     // header/cookie chunk; default header 3000-4000, cookie 2048-3072
    // "sc_max_each_post_bytes": "1000000",  // largest upload POST, default 1000000
    // "sc_min_posts_interval_ms": "30",     // gap between upload POSTs, default 30
    // HTTP connection reuse. Absent or {}: max_connections 3, h_max_request_times 600-900,
    // h_max_reusable_secs 1800-3000. With any field set, each unset range is unlimited.
    // Ranges: "min-max", a number or [min, max], rolled once per connection
    "xmux": {
      "max_concurrency": "8-16",            // streams per connection
      // "max_connections": "3",            // connections in the pool; not with max_concurrency
      "c_max_reuse_times": 0,               // times a connection is handed out; 0 = unlimited
      "h_max_request_times": "600-900",     // HTTP requests per connection
      "h_max_reusable_secs": "1800-3000",   // seconds a connection stays reusable
      "h_keep_alive_period": 30             // ping, seconds; 0 = default (HTTP/2 45, HTTP/3 10); <0 = off
    },
    // HTTP/3 only (alpn ["h3"]); ignored with a warning otherwise. Xray: finalmask.quicParams.
    // Changes only what the client sends, so here it speeds up the upload
    "quic_params": {
      // "" = quic-go's default (Xray defaults to bbr) | bbr | brutal (Xray: force-brutal)
      "congestion": "brutal",
      // brutal, required: send rate in Mbps (Xray: brutalUp "60 mbps"); the real upload bandwidth
      "up_mbps": 60,
      // "bbr_profile": "standard",  // bbr only: standard (default) | conservative | aggressive
      "brutal_debug": false          // brutal only: log ACK and loss rates at debug level
    },
    // the download half (Xray downloadSettings). Nothing is inherited from the upload side:
    // every transport field except mode and download may be set here, with the same defaults
    "download": {
      "server": "down.example.com", // required
      "server_port": 443,           // required
      // omit for cleartext
      "tls": {
        "enabled": true,
        "server_name": "down.example.com",
        "alpn": ["h2", "http/1.1"],
        "min_version": "1.3",
        "utls": {
          "enabled": true,
          "fingerprint": "ios"
        }
      },
      "path": "/<SECRET_PATH>/",
      "x_padding_bytes": "92-1254",
      "x_padding_obfs_mode": true,
      "x_padding_key": "<PADDING_KEY>",
      "x_padding_header": "X-Cache",
      "x_padding_placement": "queryInHeader",
      "x_padding_method": "tokenish",
      "xmux": {
        "max_concurrency": "8-16",
        "c_max_reuse_times": 0,
        "h_max_request_times": "600-900",
        "h_max_reusable_secs": "1800-3000",
        "h_keep_alive_period": 30
      }
      // "quic_params": allowed, little use: the client only sends requests and ACKs here
      // "uuid", "encryption", "flow": rejected; the outbound's VLESS settings cover both halves
    }
  }
}
```

The matching server side is in [`examples/`](examples/): [`xray-server.json`](examples/xray-server.json) (one Xray inbound) and [`Caddyfile`](examples/Caddyfile) (TLS termination in front of it, on both servers). Every build runs all five client examples (these two, the two WARP ones and the groups below) through `sing-box check` and checks the READMEs carry them unchanged (`test/check-examples.py`); the server example passes `xray run -test`; the Caddyfile has not been run by the author of this document.

### HTTP/3

Each half's `alpn` picks its HTTP version, so one half may use HTTP/3 alone. The server must be reachable on UDP: Caddy serves HTTP/3 on the UDP port with the same number as its HTTPS port and still forwards h2c to Xray, so the Caddyfile does not change.

### Cloudflare WARP over MASQUE

The `masque-client` endpoint (upstream, since sing-box 1.15) gains a `warp` object that makes it a Cloudflare WARP or Zero Trust client, the counterpart of Xray's `masque` outbound with `masqueSettings.warp`. Traffic leaves from Cloudflare's network; no server of your own is involved. `quic_params` applies here too. HTTP/3 only for now.

Keys and addresses come from registering a device with [usque](https://github.com/Diniboy1123/usque): `usque register` for free WARP, `usque register --jwt <team token>` for a Zero Trust team (the token is on the success page of `https://<team>.cloudflareaccess.com/warp` and expires within minutes). Its `config.json` holds every value `warp` needs: `private_key`, `endpoint_pub_key` (→ `public_key`), `ipv4` and `ipv6` (→ `address`). A Zero Trust registration gets a `100.96.x.x` address; `172.16.0.2` means it fell back to free WARP. When IPv6 stops working on Zero Trust, `usque enroll` refreshes the addresses.

The fewest fields that connect:

```jsonc
{
  "type": "masque-client",
  "tag": "warp",
  "server": "162.159.197.2",            // Zero Trust; free WARP 162.159.198.2
  "server_port": 443,
  // no version: 3 (HTTP/3); no tls: on, no SNI, the server checked against public_key
  "warp": {
    "private_key": "<WARP_PRIVATE_KEY>", // usque config.json: private_key
    "public_key": "<WARP_PUBLIC_KEY>",   // usque config.json: endpoint_pub_key
    "address": ["100.96.0.1/32", "2606:4700:11:1000::1/128"] // usque: ipv4, ipv6
  }
}
```

Every field that takes effect, with Brutal on the upload. As a file: [`examples/sing-box-warp.jsonc`](examples/sing-box-warp.jsonc).

```jsonc
{
  "type": "masque-client",
  "tag": "warp",
  // Xray settings.address / port. Zero Trust 162.159.197.2, free WARP 162.159.198.2, WARP+ 162.159.199.2
  // (IPv6 2606:4700:102::2, 103::2, 104::2), or a preferred IP or a domain
  "server": "162.159.197.2",
  // 443, 500, 1701, 4443, 4500, 8095 or 8443
  "server_port": 443,
  // HTTP version: default 3 (HTTP/3, QUIC). With warp only 3 is accepted for now: 2 and 1 fail at load
  "version": 3,
  // with warp always true, whatever is written: no fallback to HTTP/2 or HTTP/1.1
  "disable_version_fallback": true,
  // Cloudflare WARP mode (Xray masqueSettings.warp); the values come from usque's config.json
  "warp": {
    // required: usque private_key, an ECDSA P-256 key (base64 DER or PEM); signs the mTLS client certificate
    "private_key": "<WARP_PRIVATE_KEY>",
    // required: usque endpoint_pub_key (base64 DER or PEM); the server certificate must carry it, no CA check
    "public_key": "<WARP_PUBLIC_KEY>",
    // required: usque ipv4 / ipv6, at most one of each; a bare address = /32, /128.
    // Used at once: no ADDRESS_REQUEST; an ADDRESS_ASSIGN from the server is ignored
    "address": ["100.96.0.1/32", "2606:4700:11:1000::1/128"],
    // default; the CONNECT-IP authority (Xray masqueSettings.host)
    "host": "cloudflareaccess.com"
  },
  // fixed with warp, no options: :protocol cf-connect-ip on path "/", SETTINGS 0x276, 20-byte QUIC connection IDs
  // refused with warp: username, password, path, protocol, address, advertise_routes
  "tls": {
    "enabled": true,    // with warp always on
    // empty: no SNI (Xray serverName ""); or a cover SNI
    "server_name": "",
    "alpn": ["h3"]      // with warp: omit it or ["h3"]
    // refused with warp: insecure, certificate*, client_*, disable_sni, ech, utls, reality
  },
  // extra request headers. No User-Agent is sent unless set here; Host and Capsule-Protocol are refused with warp
  "headers": {},
  // version 3 only (ignored with a warning on 2). Xray: finalmask.quicParams.
  // Changes only what the client sends: speeds up the upload, the download is Cloudflare's to pace
  "quic_params": {
    // "" = quic-go's default (Xray defaults to bbr) | bbr | brutal (Xray: force-brutal)
    "congestion": "brutal",
    // brutal, required: send rate in Mbps (Xray: brutalUp "60 mbps"); the real upload bandwidth
    "up_mbps": 60,
    // "bbr_profile": "standard",  // bbr only: standard (default) | conservative | aggressive
    "brutal_debug": false          // brutal only: log ACK and loss rates at debug level
  },
  // the QUIC connection
  "initial_packet_size": 1331,          // default mtu + 51
  "disable_path_mtu_discovery": false,
  "keep_alive_period": "10s",           // default 10s (Xray xmux.hKeepAlivePeriod)
  // "idle_timeout": "30s",             // default: quic-go's 30s
  // "stream_receive_window": "", "connection_receive_window": "", "max_concurrent_streams": 0: quic-go's defaults
  // the tunnel
  "mtu": 1280,                          // default, WARP's MTU
  "system": false,                      // default: userspace stack; true: a real interface, needs root
  // "name": "masque",                  // system only: interface name
  "on_demand": false,                   // true: may disconnect while idle, reconnects on traffic
  "udp_timeout": "5m",                  // default
  "udp_mapping": "endpoint_independent",    // default
  "udp_filtering": "endpoint_independent",  // default
  "udp_nat_max": 0                      // 0: chosen from total memory
  // dial fields (detour, bind_interface, ...) work as usual; HTTP/3 is UDP, so a detour must carry UDP
}
```

What `warp` changes, checked when the configuration loads:

| Setting | With `warp` |
|---|---|
| `version` | 3 only: 2 (HTTP/2) and 1 fail with an error, and so does a build without QUIC |
| `disable_version_fallback` | Always on |
| `username`, `password`, `path`, `protocol`, `address`, `advertise_routes` | Refused (warp sets `protocol` and `address`) |
| `headers` | `Host` and `Capsule-Protocol` refused (use `warp.host`). No `User-Agent` unless set here |
| `tls` | Always enabled. An empty `server_name` sends no SNI. `alpn` only `["h3"]`. Refused: `insecure`, `certificate*`, `client_*`, `disable_sni`, `ech`, `utls`, `reality` |
| `warp.address` | Required, at most one IPv4 and one IPv6 address |
| Fixed, no option | `:protocol` `cf-connect-ip` on path `/`, SETTINGS `0x276` (draft HTTP Datagrams) sent and accepted, 20-byte QUIC connection IDs, no ADDRESS_REQUEST |

Without `warp`, `masque-client` behaves exactly as upstream's; `quic_params` is the only addition there.

### Quality tests and balancing

A single URL test measures one request. On a lossy route the fastest node can still be the least reliable. A **quality test** sends several requests through a node, each over a new connection, and records the failure rate, the median and p90 delay, and the jitter (p90 − median). Two group options build on it. They live only in this repository's core; an official core refuses both.

- `ut_quality` in a `urltest` group: each check is a quality test. The group selects by score = p90 + failure rate × `loss_penalty`, and keeps `tolerance` as hysteresis. A member is left out while it is degraded: over `degrade_loss` percent failed in two checks in a row, or every sample failed once. Without `ut_quality` the group behaves exactly as upstream's.
- `ut_balance`, a new group type: each site (registrable domain, e.g. `example.co.uk`; an IP address when there is none) always goes through the same member, chosen by rendezvous hashing among the members that pass their quality test. Different sites spread over different members, which is meant for several protocols of one server: each protocol carries a share of the traffic, and if one protocol or port is blocked, the sites it carried move to the rest. Only the sites of a member that drops out move; the others stay where they are. When no member passes, the group uses the best one. Connections that are already open are never interrupted, and you cannot select a member by hand. It does not help against blocking or statistics by IP address: every member still reaches the same server.
- `ut_reroute` on a `hysteria2` outbound: a check of its route. Routers spread flows over parallel links by a hash of addresses and ports, so the same server can be 95 ms away through one source port and 340 ms through another; a hysteria2 client carries every connection over one QUIC connection and keeps the route its socket drew until that connection closes. A check opens `candidates` fresh connections, each on a new socket, and measures them and the one in use at the same time by `probes` UDP probes each: DNS queries to `probe`, carried as QUIC datagrams, which are never retransmitted, so the unanswered share is the route's packet loss and each answer one clean round trip (a URL test cannot see loss: QUIC retransmits it and the request merely ends a round trip later). Score = p90 round trip + 10 ms per percent of loss; when no probe comes back on any route (UDP off on the server), it scores by `samples` URL tests instead. When one is clearly better (by `margin` ms and by 15 % of the score in use, or the route in use failed every sample) new connections take it. Connections under way stay where they are; the old QUIC connection closes once its last stream ends, after 10 minutes at the latest. Nothing is migrated and the server needs no change. A timed check runs every `interval`, only if real traffic used the node since the last one; a quality test of the node from the dashboard checks at once, and then shows the measured routes on its badge (⇄N) and in its tooltip. Each check is logged at info level (`ut_reroute: route kept` or `new connections take a new route`). Not with `realm`. The idea (several source ports are several routes; measure each by probes, loss first; keep the best with a margin) is tsubasa's, which does it per packet inside its own protocol.

The groups below, and a member with `ut_reroute`, go into `outbounds`; the member tags are your own nodes. As a file: [`examples/sing-box-groups.jsonc`](examples/sing-box-groups.jsonc).

```jsonc
[
  {
    "type": "urltest",
    "tag": "auto",
    "outbounds": ["us-hy2", "us-anytls", "kr-hy2"],
    "url": "https://cp.cloudflare.com",
    "interval": "3m", // default 3m; each check sends every member ut_quality.samples requests
    "tolerance": 50, // ms of score, default 50; keeps the current member unless another beats it by more
    // "idle_timeout": "30m",
    // "interrupt_exist_connections": false,
    "ut_quality": {
      "samples": 6, // requests per member and check, 1-50, default 6
      "loss_penalty": 1000, // ms, default 1000; score = p90 delay + failure rate × loss_penalty
      "degrade_loss": 20 // %, default 20; over it in two checks in a row (or all failed once): left out
    }
  },
  {
    "type": "ut_balance", // one member per site (registrable domain), only members that pass
    "tag": "spread-us",
    "outbounds": ["us-hy2", "us-anytls", "us-naive"], // meant for different protocols of one server
    "url": "https://cp.cloudflare.com",
    "interval": "3m"
    // "idle_timeout": "30m",
    // "ut_quality": { "samples": 6, "loss_penalty": 1000, "degrade_loss": 20 } // defaults, always on here
  },
  {
    "type": "hysteria2", // a member; ut_reroute is for hysteria2 outbounds only
    "tag": "us-hy2",
    "server": "203.0.113.10",
    "server_port": 443,
    "password": "<PASSWORD>",
    "tls": { "enabled": true, "server_name": "example.com" },
    "ut_reroute": {
      "candidates": 2, // fresh routes per check, 1-4, default 2; each is a new socket, so a new source port
      "probes": 60, // UDP probes per route, 20-200, default 60: DNS queries over QUIC datagrams, never retransmitted, so the unanswered share is the route's packet loss
      // "probe": "1.1.1.1:53", // default; where probes go, IP:port of a DNS resolver the server reaches
      "samples": 6, // URL tests per route, 1-50, default 6; only when no probe came back on any route (UDP off on the server)
      "interval": "10m", // default 10m, at least 1m; a timed check runs only if real traffic used the node
      "margin": 30 // ms, default 30; score = p90 round trip + 10 ms per % of loss; a fresh route must beat the one in use by this and by 15 % of its score
      // "url": "" // the URL tests' URL; default: urltest's default; the dashboard's quality test uses its own test URL
    }
  }
]
```

### hachimi

`hachimi` is a new inbound and outbound pair built from hysteria2: the same wire format, options and port hopping, with its own congestion control at both ends (the server's governs downloads). Hysteria 2 under load either sends at a fixed rate (Brutal) or lets sing-quic's BBR fill the bottleneck queue; measured at peak hours, a download added 326–375 ms of latency with BBR (any profile), 159 ms with Brutal and 54 ms with tsubasa rc3. hachimi's controller is BBR with these changes:

- Delay brake: when a round's smallest RTT sample stays above min RTT × 1.25 + 10 ms while not probing, the bandwidth estimate was too high: it is reset to the rate the round delivered, the queue is drained, and probing backs off (up to every 8th cycle).
- Loss compensation: pacing = gain × bandwidth / (1 − p), with p measured on packets sent in the drain phase (below capacity, so their loss is the path's), capped at 25 %.
- Policer detection: when probe packets lose clearly more than cruise packets (by 5 points and 2 standard errors), the estimate is capped at what the cruise phase delivered and probing backs off (up to every 64th cycle); a probe without extra loss lifts the cap.
- At most 1.5 BDP in flight in steady state (BBR: 2), and at most 0.25 BDP more for ACK aggregation.
- `max_mbps`: an optional cap in Mbit/s on the wire, shared by all connections of the inbound (what the server sends) or outbound (what the client sends).

Differences from hysteria2's options: no `up_mbps`, `down_mbps`, `ignore_client_bandwidth`, `bbr_profile`, `brutal_debug` or `realm`; `obfs` is `gecko` only (salamander is refused: gecko is salamander plus a split, padded handshake, so its first packets have no fixed size). A hysteria2 client can use a hachimi server (it gets hachimi's control for downloads, never Brutal), and a hachimi client can use a hysteria2 server. `ut_reroute` does not apply to hachimi yet.

Server (`inbounds`):

```json
{
  "type": "hachimi",
  "tag": "hachimi-in",
  "listen": "::",
  "listen_port": 443,
  "users": [{ "name": "me", "password": "<PASSWORD>" }],
  "obfs": { "type": "gecko", "password": "<OBFS_PASSWORD>" },
  "max_mbps": 50,
  "tls": { "enabled": true, "certificate_path": "/etc/hachimi/cert.pem", "key_path": "/etc/hachimi/key.pem" }
}
```

Client (`outbounds`):

```json
{
  "type": "hachimi",
  "tag": "hachimi-out",
  "server": "example.com",
  "server_port": 443,
  "password": "<PASSWORD>",
  "obfs": { "type": "gecko", "password": "<OBFS_PASSWORD>" },
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

Next: repairing tail losses with forward error correction (changes the wire format), then choosing among several server ports by measurement, in place of `ut_reroute`.

### Dashboard

Each release also builds upstream's web dashboard, [sing-box-dashboard](https://github.com/SagerNet/sing-box-dashboard), which sing-box's own `api` service serves; no Clash API or external panel is needed. Added to it:

- Right click a node card (long press on touch): tests that node at once, without a menu.
- Right click the blank area, the header or the collapsed dots of a group card: tests the whole group. The core goes through nested groups level by level. Every node of the group spins until its own result arrives; results come in node by node (an official core shows a group's results only once its slowest node has answered or timed out after 15 s).
- Left click a group's header or its collapsed dots: expands or collapses it (upstream's own since 1.15.0-beta.3, replacing ours).
- Click a node's delay (or "—" when it has none): runs a [quality test](#quality-tests-and-balancing) of that node. It shows "median ms · loss %", coloured by score; the tooltip has p90, jitter and the sample count, and ⚠ marks a member that `ut_quality` or `ut_balance` leaves out. For a node with `ut_reroute` the test also checks its route: the badge then ends in ⇄N (N = moves to a fresh route so far), and the tooltip shows the route in use against the fresh ones and whether new connections moved. The icon next to a group's URL test button quality-tests the whole group, node by node.
- **Settings → Preferences** (`#/settings/preferences`): a background image (URL or local file) with card opacity, background blur and a mask; the test URL, `https://cp.cloudflare.com` by default; and the samples per quality test, 10 by default (3 to 30).
- In a browser, the dashboard's live updates (groups, status, logs, …) run over WebSocket instead of HTTP requests that stay open. Browsers allow six HTTP/1.1 connections per host across all tabs, and these updates used to fill them, so a URL test waited seconds before it was even sent. Behind a proxy that does not pass WebSocket, each update falls back to the old way.

The test URL applies to single nodes and selector groups. A `urltest` group keeps the `url` from its own configuration, since it picks its node from those results; without one it uses sing-box's default, `https://www.gstatic.com/generate_204`. The dashboard sends the URL in an `X-UT-URLTest-URL` request header, and asks for a quality test with `X-UT-URLTest-Samples`; the core returns the results in the groups it already streams (an unknown protobuf field that other clients skip). An official core ignores the header and uses its default; reached from another origin, an official core rejects the header (CORS) and the test fails.

Point the `api` service at the `dashboard-pages` branch, which every release updates (add `http_client` if GitHub is not reachable directly):

```json
"services": [
  {
    "type": "api",
    "tag": "dashboard-in",
    "listen": "0.0.0.0",
    "listen_port": 9010,
    "dashboard": {
      "enabled": true,
      "path": "dashboard",
      "download_url": "https://github.com/10ta/sing-box-ut/archive/refs/heads/dashboard-pages.zip",
      "update_interval": "1d"
    }
  }
]
```

Then open `http://<host>:9010/dashboard/`. The core must be this repository's build (the sidebar shows the core's version): an official core keeps the old files until `update_interval` has passed after a URL change, and ignores the test URL. To get the new dashboard at once on any core, stop sing-box, delete the `path` directory and start it again. For a fixed version, use a release's `sing-box-dashboard_<version>.zip` instead. The dashboard is built from the commit that the Windows client of the same sing-box version bundles, so its API matches the core; SFW carries the same changes.

### Xray settings without a counterpart

| Xray client setting | Here |
|---|---|
| `flow: xtls-rprx-vision` | Not supported for now. Use it on neither side |
| `finalmask.quicParams` | Congestion control only (`congestion`, `brutalUp`, `bbrProfile`, `debug`), as `quic_params` (XHTTP transport and `masque-client`). Receive windows, `udpHop` and the rest are not supported |
| `finalmask.udp` (noise) | Not supported |
| `testpre` | Not supported |
| Server-only `xhttpSettings` fields `noSSEHeader`, `scMaxBufferedPosts`, `scStreamUpServerSecs`, `serverMaxHeaderBytes`, and the old `scMaxConcurrentPosts` | Accepted, no effect |
| MASQUE `alpn: ["h2"]` with `warp` | Not supported yet: `version` 3 only |
| MASQUE `settings.remoteDns` | A DNS server whose `detour` is the endpoint's tag |
| MASQUE `xmux` | One QUIC connection, set up again when it drops; `hKeepAlivePeriod` is `keep_alive_period` |
| MASQUE `masqueSettings.path`, `user`, `pass` with `warp` | Refused |
| MASQUE `headers` without `User-Agent` | Xray sends a Chrome User-Agent, this sends none (as usque); set `headers.User-Agent` for one |
| `id`, `encryption`, `flow`, `testpre` inside `downloadSettings` | Drop them: `download` rejects unknown fields. They are VLESS settings, not transport settings, and Xray ignores them there too. See below |

Why `download` has no `uuid` or `encryption`: the two servers carry the two halves of one connection, not two connections. The client makes a single VLESS handshake (UUID, encryption) inside the tunnel, and the Xray inbound joins the upload and download requests by session id before it reads that handshake. So both servers must lead to the same Xray inbound, and there is only one set of VLESS settings, on the outbound itself.

## 🔄 Update & Maintenance

### How updates happen

`main` only holds combinations that passed. Two files pin what each commit builds: `upstream.ref` (a sing-box tag) and `lx.ref` (a sing-box-lx commit). Every day the `update` workflow:

1. Tries a newer sing-box tag on top of `main`.
2. Tries a newer sing-box-lx commit. If none of the files this project copies changed, it only commits the new `lx.ref`, without a build.
3. Builds the APK and the Windows client of the newest release if that release lacks them.

A tried change becomes a commit on `main` and a release only when the unit tests, the Linux and Windows builds and the Xray interop test pass. A failed one leaves `main` and the releases untouched, sends a Telegram message, and opens an issue labelled `auto-update` with what was tried, the failed jobs and their relevant log lines. A failed sing-box update does not hold back a sing-box-lx update, and the other way round.

| Release | Built for |
|---|---|
| `v1.15.0-alpha.17-ut` | the first build of a sing-box tag |
| `v1.15.0-alpha.17-ut.2`, `.3`, … | later builds of the same tag: a sing-box-lx update, or a change to this repository |

### When an update fails

Hand the issue's link to whoever fixes the build. Once the fix is on `main` and its build passes, the update retries the same change at once (and at the next daily run otherwise); closing the issue makes it retry as well. The issue closes itself when the change passes, not when the fix's own build passes: that build uses the current pins. To retry by hand, run **Actions → update → Run workflow**.

The issue opens with the failure's type (patch conflict, build, link, unit test, interop, examples, Android, network) and where to start for each. A patch whose context merely moved is applied with a 3-way merge against the versions in `patches/BASE` and does not fail the update; the run then carries a warning to regenerate that patch.

The workflow commits to `main` itself, so pull before pushing your own changes:

```bash
git pull --rebase
```

### A new sing-box minor version

sing-box-lx keeps one branch per sing-box minor version (`lx-1.15` now). When sing-box moves to the next minor version, the update fails until `LX_BRANCH` in `.github/workflows/update.yml` names lx's new branch.

### A new Xray version

The interop test pins Xray (`XRAY_VERSION` in `build.yml`) because server defaults change between releases. Change the pin and push; the build shows whether the test still passes.

### Secrets

| Secret | Required | Purpose |
|---|---|---|
| `ANDROID_KEYSTORE_BASE64` | ❌ | Base64 of the keystore that signs the APK. Without it each run uses a throwaway key |
| `ANDROID_KEYSTORE_PASS` | with the keystore | Keystore password |
| `ANDROID_KEY_ALIAS`, `ANDROID_KEY_PASS` | ❌ | Key alias (default: the first key in the keystore) and key password (default: the keystore password) |
| `WINDOWS_SIGNING_P12_BASE64`, `WINDOWS_SIGNING_P12_PASS` | ❌ | Base64 and password of the PKCS#12 certificate that signs the Windows client. Without it each run uses a throwaway self-signed certificate |
| `TG_BOT_TOKEN`, `TG_CHAT_ID` | ❌ | Telegram summary of every build, successful or not |

`scripts/make-keystore.sh` creates a keystore with openssl and prints the two values to store. Keep the keystore: without it, later APKs cannot update installed ones. `scripts/make-windows-cert.sh` does the same for the Windows certificate (self-signed, which the client accepts as long as the app and its service share it).

GitHub disables scheduled workflows after 60 days without repository activity; re-enable it on the Actions page.

## 🧠 How It Works

```mermaid
flowchart LR
  C[sing-box client] -- "upload: POST, session id" --> U[upload server]
  C -- "download: GET, same session id" --> D[download server]
  U --> X[Xray XHTTP inbound]
  D --> X
```

- **Pins, not branches** → `upstream.ref` and `lx.ref` fix what every commit builds, and the daily update moves them only after the full checks pass, so `main` is always a tested combination.
- **Upstream source, not a fork** → every build starts from the untouched sing-box tag, so there is no merge to maintain. Files are copied in from sing-box-lx, and a few small patches connect them.
- **The download endpoint is a second XHTTP client** → it reuses every request-shaping rule (padding, placement, headers, HTTP version) and gets its own connection pool.
- **Both pooled connections are released together** → a closed or failed connection can never leak a slot in either pool.
- **WARP mode is upstream's CONNECT-IP client with Cloudflare's quirks switched on** → the protocol name and static addresses are upstream's own `protocol` and `address` options, the draft datagram setting and the connection ID length are options of the same code path, so standard MASQUE stays upstream's.

## 📁 Project Structure

```text
.
├── upstream.ref              # the sing-box tag the build starts from
├── lx.ref                    # the sing-box-lx commit the build copies files from
├── lx-files.txt              # which sing-box-lx files are copied
├── android-client.ref        # Android client commits no longer on its dev branch
├── desktop-client.ref        # the same for the desktop client (source of the web dashboard)
├── windows-client.ref        # the same for the native Windows client (SFW)
├── patches/
│   ├── BASE                           # the upstream tag and lx commit the patches were generated on
│   ├── 0001-upstream-seams.patch      # hooks XHTTP and VLESS encryption into upstream files
│   ├── 0002-lx-xhttp-download.patch   # the download endpoint, on the copied lx files
│   ├── 0003-xhttp-quic-params.patch   # quic_params (QUIC congestion control), on the copied lx files
│   ├── 0004-masque-warp.patch         # masque-client warp mode and quic_params, on upstream files
│   ├── 0005-urltest-url.patch         # dashboard URL and quality tests: test URL, samples, results node by node
│   ├── 0006-dashboard-url.patch       # a changed dashboard download_url takes effect at once
│   ├── 0007-group-quality.patch       # urltest ut_quality and the ut_balance group
│   ├── 0008-hysteria2-reroute.patch   # ut_reroute: a hysteria2 outbound checks its route against fresh ones
│   └── 0009-hachimi.patch             # registers the hachimi inbound and outbound
├── overlay/                  # our own files, copied over the tree (quic_params, WARP mode, libbox build tag)
├── dashboard/                # the web dashboard: BASE (commit), patches/, overlay/src/ut/
├── android/overlay/          # files copied over the Android client (its update check)
├── macos/                    # the macOS folder: .command files, settings.conf, guide, ut/ scripts
├── scripts/
│   ├── prepare.sh            # assembles the source tree
│   ├── lx-files.py           # applies lx-files.txt to a list of lx paths
│   ├── build.sh              # compiles sing-box from it
│   ├── fetch-cronet.sh       # downloads the library the naive outbound needs
│   ├── package-deb.sh        # packs a .deb
│   ├── package-macos.sh      # packs the macOS folder (macos/)
│   ├── make-cronet-dylib.sh  # links libcronet.dylib for the naive outbound on macOS
│   ├── android-update.sh     # points the Android app's update check at this repository (android/overlay)
│   ├── android-client.sh     # checks out the matching Android client (android-client.ref)
│   ├── find-bump-commit.sh   # finds a client commit a force push removed from dev
│   ├── desktop-client.sh     # checks out the matching desktop client, for its dashboard (desktop-client.ref)
│   ├── dashboard.sh          # applies dashboard/ to the client's dashboard submodule
│   ├── make-keystore.sh      # creates the APK signing keystore, once
│   ├── make-windows-cert.sh  # creates the Windows client's signing certificate, once (optional)
│   ├── set-version.sh        # makes the SFA / SFW builds report the -ut version
│   ├── windows-client.sh     # checks out the matching native Windows client (windows-client.ref)
│   ├── go-version.sh         # the Go version upstream builds with
│   ├── auto-update.sh        # decides what the daily update tries
│   ├── lx-diff.sh            # did a new lx commit change the copied files?
│   ├── next-release-tag.sh   # <tag>-ut, <tag>-ut.2, …
│   ├── report-issue.sh       # the issue opened when a build fails
│   └── notify-telegram.sh    # the Telegram summary
├── test/interop/             # runs the client against a real Xray server
├── examples/                 # complete configs: sing-box XHTTP and WARP clients, quality groups, Xray server, Caddyfile
├── .github/workflows/
│   ├── build.yml             # test, build, promote to main, release
│   └── update.yml            # the daily update
├── docs/NOTES.zh-CN.md       # research, decisions and pitfalls (Chinese)
└── AGENTS.md                 # commands and conventions for AI coding agents
```

## 🔨 Development

Run the unit tests of the patched packages in a prepared tree:

```bash
cd work
go vet -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" ./option/ ./common/quicparams/ ./transport/http/ ./transport/masque/ ./transport/v2rayxhttp/ ./protocol/group/ ./protocol/masque/ ./protocol/vless/...
go vet -unsafeptr=false -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" ./daemon/
go test -count=1 -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" -ldflags "$(cat release/LDFLAGS)" ./option/ ./common/quicparams/ ./transport/v2rayxhttp/ ./protocol/group/ ./protocol/masque/ ./daemon/
```

All six test packages report `ok`. To change the download, `quic_params` or WARP logic, edit the files in `work/`, then regenerate that patch as described in [AGENTS.md](AGENTS.md). Lines added to lx files are marked `// ut:`; new code goes in `*_ut.go` files.

## 🚧 Limitations & Roadmap

- No Vision flow for now. QUIC offers a choice of congestion control but no window settings, see [Configuration](#-configuration).
- WARP mode: HTTP/3 only, no HTTP/2 yet. Tested against a local stand-in for Cloudflare's edge built from what usque and Xray do, not yet against Cloudflare. According to [XTLS/BBS#50](https://github.com/XTLS/BBS/issues/50), Cloudflare can tell third-party MASQUE clients from its own; expect the same of this one.
- The Linux, Windows and macOS builds carry upstream's full feature set, naive outbound included (on macOS 13 and later); the macOS build lacks USB/IP, which needs macOS 15. A binary built by hand needs `libcronet.so` next to it, in `LD_LIBRARY_PATH` or in `/usr/lib` to start a naive outbound (`scripts/fetch-cronet.sh work linux amd64 .`).
- The automated tests run on Linux amd64 against Xray terminating TLS itself. The released Linux and Android builds also work against a real two-server deployment behind Caddy. Not tested: a CDN, REALITY on the download endpoint, dialing through a detour, the Windows builds (CLI and SFW), the macOS package on a real Mac (CI installs, updates and rolls it back on a macOS runner).
- Client only. sing-box-lx has no XHTTP server.
- The dashboard changes are checked by upstream's lint, type check and unit tests in CI, not yet in a browser against a running core.
- Quality tests, `ut_quality` and `ut_balance` are checked by unit tests in CI, not yet on a real deployment; SFW (native) does not show them. A quality test sends `samples` requests per node, so short intervals over many nodes add up. `ut_balance` spreads traffic over protocols, not over IP addresses. `ut_reroute` is checked by unit tests with stand-in clients; each check opens `candidates` QUIC connections for a few seconds.
- `hachimi` is checked by a network simulation (deep buffer, random loss, policer, shared cap) and loopback tests in CI, not yet on a real server. No forward error correction yet.

## 🔀 Upstream & Differences

Built from [SagerNet/sing-box](https://github.com/SagerNet/sing-box) at the tag in `upstream.ref` (`v1.15.0-alpha.17` at the time of writing), with files from [Leadaxe/sing-box-lx](https://github.com/Leadaxe/sing-box-lx) at the commit in `lx.ref`.

| Aspect | sing-box | sing-box-lx | This repository |
|---|---|---|---|
| XHTTP client | ❌ | ✅ | ✅ |
| VLESS encryption | ❌ | ✅ | ✅ |
| Download through another server | ❌ | ❌ | ✅ |
| HTTP/3 congestion control (BBR, Brutal) | ❌ | ❌ | ✅ |
| Cloudflare WARP over MASQUE | ❌ | ✅ | ✅ HTTP/3 only |
| Quality tests, `ut_quality` selection, `ut_balance` group | ❌ | ❌ | ✅ |
| hysteria2 route checks (`ut_reroute`) | ❌ | ❌ | ✅ |
| `hachimi` (Hysteria 2 with a delay-aware congestion control) | ❌ | ❌ | ✅ |
| Dashboard: right-click tests, quality tests, test URL, background | ❌ | ❌ | ✅ |
| Everything else in sing-box-lx | ❌ | ✅ | ❌ |

Sync with both is automatic, see [Update & Maintenance](#-update--maintenance).

## 📚 Documentation

- [AGENTS.md](AGENTS.md): commands, conventions and pitfalls for AI coding agents.
- [docs/NOTES.zh-CN.md](docs/NOTES.zh-CN.md): research on the candidate implementations, design decisions, test record and pitfalls (Chinese).

## 📄 License

[GPL-3.0-or-later](LICENSE). The patches modify sing-box and sing-box-lx source code, which carry the same license.
