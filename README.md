# sing-box-ut

**English** · [简体中文](README.zh-CN.md)

sing-box builds with what upstream lacks: Xray's XHTTP client with split upload and download, WARP over MASQUE, the hachimi QUIC proxy, quality-based groups and a richer web dashboard.

[![build](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml/badge.svg)](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml)

Each build is the untouched sing-box tag in `upstream.ref` plus patches, released for Linux, Windows, Android and macOS. What it adds:

| Feature | What it does | Page |
|---|---|---|
| XHTTP client | VLESS + XHTTP to an Xray server, with uploads and downloads through two servers (Xray `downloadSettings`), VLESS encryption, X-Padding, XMUX, uTLS, BBR or Brutal over HTTP/3 | [docs/xhttp.md](docs/xhttp.md) |
| WARP over MASQUE | A `warp` mode for upstream's `masque-client` endpoint: Cloudflare WARP and Zero Trust without Xray or usque | [docs/warp.md](docs/warp.md) |
| hachimi | A QUIC proxy inbound and outbound: Hysteria 2's wire format with a congestion control that stops filling the bottleneck queue | [docs/hachimi.md](docs/hachimi.md) |
| Quality groups | Quality tests per node, `ut_quality` selection in `urltest`, the `ut_balance` group, and route checks for hysteria2 (`ut_reroute`) | [docs/groups.md](docs/groups.md) |
| Dashboard | Upstream's web dashboard with right-click and quality tests, a test URL setting and a custom background, served by the `api` service | [docs/dashboard.md](docs/dashboard.md) |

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

It started with one gap: Xray's XHTTP can send uploads to one server and downloads to another, and no sing-box build could, so such a client had to run xray-core next to sing-box. The same held for Cloudflare WARP over MASQUE. Both are now in the sing-box core, together with features of our own: hachimi, quality-based groups and dashboard additions.

- ✅ Good fit: a sing-box client (CLI, SFA, SFW or macOS service) that talks to Xray over XHTTP, uses WARP over MASQUE, runs hysteria2 or hachimi, or wants groups that select by failure rate rather than one delay.
- ❌ Not a fit: you need the Vision flow (not supported for now), an XHTTP server (client only; keep Xray on the server), WARP over HTTP/2, or a stable release line (every build is a prerelease that follows sing-box's newest tag).

## 🚀 Quick Start

Download the file for your platform from the newest [release](https://github.com/10ta/sing-box-ut/releases) (see [Installation](#-installation)), or build from source on Linux with git, bash, python3 and the Go version upstream builds with (`scripts/go-version.sh work` prints it after the first step):

```bash
git clone https://github.com/10ta/sing-box-ut
cd sing-box-ut
scripts/prepare.sh work
scripts/build.sh work sing-box
./sing-box version
```

`prepare.sh` assembles the source in `work/` from the sing-box tag in `upstream.ref` and the sing-box-lx commit in `lx.ref`. The version ends in `-ut`:

```text
sing-box version 1.15.0-beta.4-ut
```

## 📦 Installation

Every build is a prerelease: `<tag>-ut`, then `<tag>-ut.2`, `<tag>-ut.3`, … for later builds of the same sing-box tag. Package managers order them correctly. Every file is named `sing-box_<version>_<os>_<arch>.<ext>`, except the Windows client, `SFW_<version>_windows_<arch>.exe`, and the dashboard, `sing-box-dashboard_<version>.zip`.

| File | For |
|---|---|
| `sing-box_<version>_linux_amd64.deb`, `…_arm64.deb` | Debian and Ubuntu. Replaces the official `sing-box` package (same name and layout), with `/usr/lib/libcronet.so` for the naive outbound |
| `sing-box_<version>_linux_amd64.tar.gz`, `…_arm64.tar.gz` | Any Linux with glibc: `sing-box` and `libcronet.so`, no installation |
| `sing-box_<version>_windows_amd64.zip`, `…_arm64.zip` | Windows: `sing-box.exe` and `libcronet.dll` (keep them together) |
| `sing-box_<version>_android_arm64.apk` | Android: SFA with the patched core; updates itself from this repository |
| `SFW_<version>_windows_amd64.exe`, `…_arm64.exe` | Windows: installer of SFW, upstream's native client, with the patched core |
| `sing-box_<version>_darwin_amd64.tar.gz`, `…_arm64.tar.gz` | macOS 12 or later: a folder that installs itself as a service and updates its config and itself |
| `sing-box-dashboard_<version>.zip` | The web dashboard for the `api` service; also on the `dashboard-pages` branch |

> [!NOTE]
> The APK keeps the official application id, so it replaces the official SFA (uninstall that first). SFW is signed with a self-signed certificate; leave its own update check off, it offers the official installer. Details for Android, SFW and macOS: [docs/clients.md](docs/clients.md).

## 🧭 Usage

Use the binary as any sing-box: `sing-box run -c config.json`. The added outbounds, endpoints and groups are configured as in [Configuration](#-configuration); everything else is upstream's ([sing-box documentation](https://sing-box.sagernet.org/)).

To verify a build against a real Xray server (needs curl and unzip, ports 1080, 6501, 6502 and 8000 free on 127.0.0.1):

```bash
curl -fsSL -o xray.zip https://github.com/XTLS/Xray-core/releases/download/v26.11.9/Xray-linux-64.zip
unzip -q xray.zip xray -d xray-bin
test/interop/run.sh ./sing-box xray-bin/xray
```

Each case fetches a 5 MB file through the proxy (cleartext, full TLS + HTTP/2 + uTLS + encryption + padding + XMUX, HTTP/3, HTTP/3 with Brutal) and checks the download went through the second address; the last line is `PASS`.

Cross-compile or pack a .deb:

```bash
env GOOS=windows GOARCH=arm64 scripts/build.sh work sing-box.exe
scripts/package-deb.sh work sing-box amd64 1.15.0-beta.4-ut sing-box_amd64.deb
```

## 🔧 Configuration

The additions are new types and objects in an ordinary sing-box config; an official core refuses them. sing-box accepts `//` comments, so the examples work as they are once every `<…>` placeholder is replaced.

| Where | Added | Page |
|---|---|---|
| `vless` outbound, `transport` | `type: xhttp`, with `download` (split download) and `quic_params` (HTTP/3 congestion control) | [docs/xhttp.md](docs/xhttp.md) |
| `masque-client` endpoint | `warp`, `quic_params` | [docs/warp.md](docs/warp.md) |
| inbounds, outbounds | `type: hachimi` | [docs/hachimi.md](docs/hachimi.md) |
| `urltest` group | `ut_quality` | [docs/groups.md](docs/groups.md) |
| outbounds | `type: ut_balance` (group) | [docs/groups.md](docs/groups.md) |
| `hysteria2` outbound | `ut_reroute` | [docs/groups.md](docs/groups.md) |
| `api` service | the dashboard from the `dashboard-pages` branch | [docs/dashboard.md](docs/dashboard.md) |

Complete commented configs are in [`examples/`](examples/), with an Xray server and a Caddyfile for the XHTTP pair. Xray settings that have no counterpart here are listed at the end of [docs/xhttp.md](docs/xhttp.md#xray-settings-without-a-counterpart).

## 🔄 Update & Maintenance

`main` only holds combinations that passed. `upstream.ref` (a sing-box tag) and `lx.ref` (a sing-box-lx commit) pin what each commit builds. Every day the `update` workflow tries a newer sing-box tag, then a newer sing-box-lx commit, and moves the pin and publishes a release only when the unit tests, the Linux and Windows builds and the Xray interop test pass. A failed update leaves `main` alone, sends a Telegram message and opens an `auto-update` issue with the failed jobs and their log lines; hand that issue to whoever fixes the build.

A push to `main` builds and releases. A push to any other branch runs the lighter `test` workflow: core checks on linux/amd64, linux/arm64 and windows/amd64, and the Android, SFW, macOS and dashboard builds only when their own inputs changed. The workflow commits to `main` itself, so pull before pushing (`git pull --rebase`).

Failures, new sing-box minor versions, the Xray pin, test runs and the repository secrets: [docs/maintenance.md](docs/maintenance.md).

## 🧠 How It Works

```mermaid
flowchart LR
  U[sing-box tag<br/>upstream.ref] --> P[prepare.sh]
  L[sing-box-lx files<br/>lx.ref] --> P
  O[overlay/<br/>our own files] --> P
  X[patches/*.patch] --> P
  P --> W[work/ source tree] --> B[binaries, APK, SFW,<br/>macOS folder, dashboard]
```

- **Upstream source, not a fork** → every build starts from the untouched sing-box tag, so there is no merge to maintain. Our code lives in its own files (`overlay/`); the patches only insert the calls into upstream files.
- **Pins, not branches** → the daily update moves `upstream.ref` and `lx.ref` only after the checks pass, so `main` is always a tested combination.
- **The XHTTP download endpoint is a second XHTTP client** → it reuses every request-shaping rule and gets its own connection pool; both pooled connections are released together.
- **WARP mode is upstream's CONNECT-IP client with Cloudflare's quirks switched on**, so standard MASQUE stays upstream's.
- **hachimi is sing-quic's Hysteria 2 with its own controller** → the copied BBR only calls hooks; the changes live in one file and are tested in a network simulation against plain BBR.

## 📁 Project Structure

```text
.
├── upstream.ref, lx.ref      # what each commit builds: the sing-box tag, the sing-box-lx commit
├── lx-files.txt              # which sing-box-lx files are copied
├── *-client.ref              # Android, desktop and Windows client commits gone from their dev branches
├── patches/                  # insertions into upstream and lx files (BASE: what they were made on)
├── overlay/                  # our own Go files, copied over the tree (XHTTP download, WARP, hachimi, groups, …)
├── dashboard/                # the web dashboard: BASE, patches/, overlay/src/ut/
├── android/overlay/          # the Android client's update check
├── macos/                    # the macOS folder: .command files and service scripts
├── scripts/                  # prepare, build, package, client checkouts, update, issue and Telegram reports
├── test/                     # Xray interop test, example check, naive and macOS smoke tests
├── examples/                 # commented client configs, Xray server, Caddyfile
├── docs/                     # feature pages, maintenance, NOTES.zh-CN.md (decision log)
├── .github/workflows/        # build.yml (test, build, release), update.yml (daily), test.yml (branches)
└── AGENTS.md                 # commands and conventions for AI coding agents
```

## 🔨 Development

Patches insert into upstream files; new code goes in `*_ut.go` files under `overlay/`; lines added to copied lx files are marked `// ut:`. To change a patch, edit in `work/` and regenerate it as [AGENTS.md](AGENTS.md) describes, then check that a fresh `scripts/prepare.sh` applies everything.

Vet and test the patched packages in a prepared tree (the package list CI uses is in `.github/workflows/build.yml`):

```bash
cd work
go test -count=1 -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/... ./transport/v2rayxhttp/ ./protocol/group/ ./protocol/masque/
```

Each package reports `ok`. For a full check without a release, push a branch and let the `test` workflow run.

## 🚧 Limitations & Roadmap

- No Vision flow for now. XHTTP is client only (sing-box-lx has no server).
- WARP: HTTP/3 only; tested against a local stand-in for Cloudflare's edge, not Cloudflare itself. Cloudflare can tell third-party MASQUE clients from its own ([XTLS/BBS#50](https://github.com/XTLS/BBS/issues/50)).
- hachimi: checked by a network simulation, loopback tests and one server in the field; `path_selection` (measured choice among source ports) only on loopback so far. Next: the same path selection for hysteria2 in place of `ut_reroute`, then forward error correction for tail losses (a new wire format).
- Quality groups and `ut_reroute` are checked by unit tests; SFW does not show quality results. The dashboard changes are checked by lint, type check and unit tests, not in a browser.
- Not tested: a CDN in front of XHTTP, REALITY on the download endpoint, the Windows builds, the macOS package on a real Mac. The naive outbound needs `libcronet` next to the binary (macOS: 13 or later).

## 🔀 Upstream & Differences

Built from [SagerNet/sing-box](https://github.com/SagerNet/sing-box) at the tag in `upstream.ref` (`v1.15.0-beta.4` at the time of writing), with files from [Leadaxe/sing-box-lx](https://github.com/Leadaxe/sing-box-lx) at the commit in `lx.ref`. Both are followed automatically.

| Aspect | sing-box | sing-box-lx | This repository |
|---|---|---|---|
| XHTTP client, VLESS encryption | ❌ | ✅ | ✅ |
| Download through another server | ❌ | ❌ | ✅ |
| HTTP/3 congestion control (BBR, Brutal) for XHTTP and MASQUE | ❌ | ❌ | ✅ |
| Cloudflare WARP over MASQUE | ❌ | ✅ | ✅ HTTP/3 only |
| hachimi | ❌ | ❌ | ✅ |
| Quality tests, `ut_quality`, `ut_balance`, `ut_reroute` | ❌ | ❌ | ✅ |
| Dashboard: right-click and quality tests, test URL, background | ❌ | ❌ | ✅ |
| Everything else in sing-box-lx | ❌ | ✅ | ❌ |

## 📚 Documentation

- [docs/xhttp.md](docs/xhttp.md): XHTTP client options, minimal and complete examples, Xray settings without a counterpart.
- [docs/warp.md](docs/warp.md): WARP and Zero Trust over MASQUE.
- [docs/hachimi.md](docs/hachimi.md): the hachimi inbound and outbound and their congestion control.
- [docs/groups.md](docs/groups.md): quality tests, `ut_quality`, `ut_balance`, `ut_reroute`.
- [docs/dashboard.md](docs/dashboard.md): the web dashboard and its setup.
- [docs/clients.md](docs/clients.md): Android, SFW and the macOS folder.
- [docs/maintenance.md](docs/maintenance.md): daily updates, failures, test runs, secrets.
- [AGENTS.md](AGENTS.md): commands, conventions and pitfalls for AI coding agents.
- [docs/NOTES.zh-CN.md](docs/NOTES.zh-CN.md): research, decisions and test record (Chinese).

## 📄 License

[GPL-3.0-or-later](LICENSE). The patches modify sing-box and sing-box-lx source code, which carry the same license.
