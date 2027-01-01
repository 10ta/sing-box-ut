# sing-box-ut

**English** · [简体中文](README.zh-CN.md)

sing-box builds with what upstream lacks: Xray's XHTTP client with split upload and download, WARP over MASQUE, the hachimi QUIC proxy, quality-based groups and a richer web dashboard.

[![build](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml/badge.svg)](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml)

Each build is the untouched sing-box tag in `upstream.ref` plus patches, released for Linux, Windows, Android and macOS. What it adds:

| Feature | What it does | Page |
|---|---|---|
| XHTTP client | VLESS + XHTTP to an Xray server, with uploads and downloads through two servers (Xray `downloadSettings`), VLESS encryption, X-Padding, XMUX, uTLS, BBR or Brutal over HTTP/3 | [docs/xhttp.md](docs/xhttp.md) |
| WARP over MASQUE | A `warp` mode for upstream's `masque-client` endpoint: Cloudflare WARP and Zero Trust without Xray or usque | [docs/warp.md](docs/warp.md) |
| hachimi | QUIC proxy inbound and outbound with its own congestion controller, optional path selection and Meow framing | [docs/hachimi.md](docs/hachimi.md) |
| mambo | A dial option that carries the UDP of any outbound as TCP-shaped segments to a server that runs Mimic, for Windows, Linux and rooted Android clients | [docs/mambo.md](docs/mambo.md) |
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

One sing-box core supports split XHTTP uploads and downloads, WARP over MASQUE, hachimi, quality-based groups and the web dashboard.

- ✅ Good fit: a sing-box client (CLI, SFA, SFW or macOS service) that talks to Xray over XHTTP, uses WARP over MASQUE, runs hysteria2 or hachimi, or wants groups that select by failure rate rather than one delay.
- ❌ Not a fit: you need the Vision flow (not supported for now), an XHTTP server (client only; keep Xray on the server), WARP over HTTP/2, or builds of stable sing-box only (every release here follows sing-box's newest tag, alphas and betas included).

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
sing-box version 1.15.0-beta.5-ut
```

## 📦 Installation

Every build that passes the checks is a full release and becomes the latest one, whatever sing-box tag it is built from (the tag in its name says alpha or beta): `<tag>-ut`, then `<tag>-ut.2`, `<tag>-ut.3`, … for later builds of the same sing-box tag. Package managers order them correctly. File names carry no version, so `https://github.com/10ta/sing-box-ut/releases/latest/download/<file>` always gets the newest build; `sing-box version` shows which one it is. Every file is named `sing-box_<os>_<arch>.<ext>`, except the Windows client, `SFW_windows_<arch>.exe`, and the dashboard, `sing-box-dashboard.zip`.

| File | For |
|---|---|
| `sing-box_linux_amd64.deb`, `…_arm64.deb` | Debian and Ubuntu. Replaces the official `sing-box` package (same name and layout), with `/usr/lib/libcronet.so` for the naive outbound |
| `sing-box_linux_amd64.tar.gz`, `…_arm64.tar.gz` | Any Linux with glibc: `sing-box` and `libcronet.so`, no installation |
| `sing-box_windows_amd64.zip`, `…_arm64.zip` | Windows: `sing-box.exe`, `libcronet.dll` and `wintun.dll` (keep them together) |
| `sing-box_android_arm64.apk` | Android: SFA with the patched core; updates itself from this repository |
| `SFW_windows_amd64.exe`, `…_arm64.exe` | Windows: installer of SFW, upstream's native client, with the patched core |
| `sing-box_darwin_amd64.tar.gz`, `…_arm64.tar.gz` | macOS 12 or later: a folder that installs itself as a service and updates its config and itself |
| `sing-box-dashboard.zip` | The web dashboard for the `api` service; also on the `dashboard-pages` branch |

On Debian and Ubuntu, install or update as root:

```bash
curl -fL -o sing-box.deb https://github.com/10ta/sing-box-ut/releases/latest/download/sing-box_linux_amd64.deb
dpkg -i --force-confold sing-box.deb
systemctl restart sing-box
```

> [!NOTE]
> The APK keeps the official application id, so it replaces the official SFA (uninstall that first). SFW is signed with a self-signed certificate; leave its own update check off, it offers the official installer. Details for Android, SFW and macOS: [docs/clients.md](docs/clients.md).

## 🧭 Usage

Use the binary as any sing-box: `sing-box run -c config.json`. The added outbounds, endpoints and groups are configured as in [Configuration](#-configuration); everything else is upstream's ([sing-box documentation](https://sing-box.sagernet.org/)).

To verify a build against a real Xray server (needs curl and unzip, ports 1080, 6501, 6502 and 8000 free on 127.0.0.1):

```bash
curl -fsSL -o xray.zip https://github.com/XTLS/Xray-core/releases/download/v26.12.22/Xray-linux-64.zip
unzip -q xray.zip xray -d xray-bin
test/interop/run.sh ./sing-box xray-bin/xray
```

Each case fetches a 5 MB file through the proxy (cleartext, full TLS + HTTP/2 + uTLS + encryption + padding + XMUX, HTTP/3, HTTP/3 with Brutal) and checks the download went through the second address; the last line is `PASS`.

Cross-compile or pack a .deb:

```bash
env GOOS=windows GOARCH=arm64 scripts/build.sh work sing-box.exe
scripts/package-deb.sh work sing-box amd64 1.15.0-beta.5-ut sing-box_amd64.deb
```

## 🔧 Configuration

The additions are new types and objects in an ordinary sing-box config; an official core refuses them. sing-box accepts `//` comments, so the examples work as they are once every `<…>` placeholder is replaced.

| Where | Added | Page |
|---|---|---|
| `vless` outbound, `transport` | `type: xhttp`, with `download` (split download) and `quic_params` (HTTP/3 congestion control) | [docs/xhttp.md](docs/xhttp.md) |
| `masque-client` endpoint | `warp`, `quic_params` | [docs/warp.md](docs/warp.md) |
| inbounds, outbounds | `type: hachimi` | [docs/hachimi.md](docs/hachimi.md) |
| outbounds (dial options) | `mambo` | [docs/mambo.md](docs/mambo.md) |
| `urltest` group | `ut_quality` | [docs/groups.md](docs/groups.md) |
| outbounds | `type: ut_balance` (group) | [docs/groups.md](docs/groups.md) |
| `hysteria2` outbound | `ut_reroute` | [docs/groups.md](docs/groups.md) |
| `experimental` | `ut_urltest_url`, the test URL of every client | [docs/groups.md](docs/groups.md#test-url) |
| `api` service | the dashboard from the `dashboard-pages` branch | [docs/dashboard.md](docs/dashboard.md) |

Complete commented configs are in [`examples/`](examples/), with an Xray server and a Caddyfile for the XHTTP pair. Xray settings that have no counterpart here are listed at the end of [docs/xhttp.md](docs/xhttp.md#xray-settings-without-a-counterpart).

## 🔄 Update & Maintenance

`upstream.ref` (a sing-box tag) and `lx.ref` (a sing-box-lx commit) pin what each commit builds. Every day the `update` workflow tries a newer sing-box tag, then a newer sing-box-lx commit, and moves the pin and publishes a release only when the unit tests, the Linux and Windows builds and the Xray interop test pass. A failed update leaves `main` alone, sends a Telegram message and opens an `auto-update` issue with the failed jobs and their log lines; hand that issue to whoever fixes the build.

A push to `main` matching the `build.yml` path filter builds and publishes. Markdown-only edits outside those paths do not trigger it. Other branches except `dashboard-pages` run `test` without publishing. Sync before pushing: automation can also update `main`.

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
- **Pinned build inputs** → `upstream.ref` and `lx.ref` select the source versions. The update workflow checks candidate versions.
- **The XHTTP download endpoint is a second XHTTP client** → it reuses every request-shaping rule and gets its own connection pool; both pooled connections are released together.
- **WARP mode is upstream's CONNECT-IP client with Cloudflare's quirks switched on**, so standard MASQUE stays upstream's.
- **hachimi is sing-quic's Hysteria 2 with its own controller** → the copied BBR only calls hooks; the changes live in one file and are tested in a network simulation against plain BBR.

## 📁 Project Structure

```text
.
├── upstream.ref, lx.ref      # what each commit builds: the sing-box tag, the sing-box-lx commit
├── lx-files.txt              # which sing-box-lx files are copied
├── *-client.ref              # pinned Android, desktop and Windows client revisions
├── patches/                  # insertions into upstream and lx files (BASE: what they were made on)
├── overlay/                  # our own Go files, copied over the tree (XHTTP download, WARP, hachimi, groups, …)
├── dashboard/                # the web dashboard: BASE, patches/, overlay/src/ut/
├── android/overlay/          # the Android client's update check
├── windows/                  # the emoji font of the Windows client
├── macos/                    # the macOS folder: .command files and service scripts
├── scripts/                  # prepare, build, package, client checkouts, update, issue and Telegram reports
├── test/                     # Xray interop test, example check, naive and macOS smoke tests
├── examples/                 # commented client configs, Xray server, Caddyfile
├── docs/                     # current feature and maintenance guides
├── protocol/NOTES.md         # Hachimi priorities and exclusions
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
- WARP requires HTTP/3. The local edge tests do not establish live Cloudflare availability.
- Meow requires Hachimi on both ends. `path_selection` conflicts with `server_ports`. See the [Hachimi backlog](protocol/NOTES.md).
- Quality badges and dashboard customizations are browser features, not native SFW controls.
- The naive outbound requires `libcronet` next to the executable and macOS 13 or later on Mac.

## 🔀 Upstream & Differences

Built from [SagerNet/sing-box](https://github.com/SagerNet/sing-box) at the tag in `upstream.ref`, with files from [Leadaxe/sing-box-lx](https://github.com/Leadaxe/sing-box-lx) at the commit in `lx.ref`. Both are followed automatically.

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
- [docs/mambo.md](docs/mambo.md): UDP over Mimic, server and client.
- [docs/groups.md](docs/groups.md): quality tests, `ut_quality`, `ut_balance`, `ut_reroute`.
- [docs/dashboard.md](docs/dashboard.md): the web dashboard and its setup.
- [docs/clients.md](docs/clients.md): Android, SFW and the macOS folder.
- [docs/maintenance.md](docs/maintenance.md): daily updates, failures, test runs, secrets.
- [AGENTS.md](AGENTS.md): commands, conventions and pitfalls for AI coding agents.
- [protocol/NOTES.md](protocol/NOTES.md): Hachimi priorities and exclusions (Chinese).

## 📄 License

[GPL-3.0-or-later](LICENSE). The patches modify sing-box and sing-box-lx source code, which carry the same license.
