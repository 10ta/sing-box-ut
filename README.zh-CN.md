# sing-box-ut

[English](README.md) · **简体中文**

补上上游没有的功能的 sing-box 构建：Xray 的 XHTTP 客户端（上下行分离）、走 MASQUE 的 WARP、hachimi QUIC 代理、按质量选节点的分组，以及功能更多的网页面板。

[![build](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml/badge.svg)](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml)

每次构建都是 `upstream.ref` 里原封不动的 sing-box tag 加上补丁，发布 Linux、Windows、Android 和 macOS 版本。新增的功能：

| 功能 | 作用 | 页面 |
|---|---|---|
| XHTTP 客户端 | 用 VLESS + XHTTP 连 Xray 服务端，上行和下行可以走两台服务器（Xray `downloadSettings`），支持 VLESS encryption、X-Padding、XMUX、uTLS，HTTP/3 下可用 BBR 或 Brutal | [docs/xhttp.zh-CN.md](docs/xhttp.zh-CN.md) |
| 走 MASQUE 的 WARP | 给上游的 `masque-client` 端点加 `warp` 模式：不用 Xray 或 usque 就能连 Cloudflare WARP 和 Zero Trust | [docs/warp.zh-CN.md](docs/warp.zh-CN.md) |
| hachimi | QUIC 代理入站和出站，自有拥塞控制、可选实测选路与 Meow 封装 | [docs/hachimi.zh-CN.md](docs/hachimi.zh-CN.md) |
| mambo | 拨号选项：把任意出站的 UDP 以 TCP 报文段的样子发往运行 Mimic 的服务器，客户端支持 Windows、Linux 和已 root 的 Android | [docs/mambo.zh-CN.md](docs/mambo.zh-CN.md) |
| 质量分组 | 节点质量测试、`urltest` 的 `ut_quality` 选节点、`ut_balance` 组，以及 hysteria2 的通路检查（`ut_reroute`） | [docs/groups.zh-CN.md](docs/groups.zh-CN.md) |
| 面板 | 上游的网页面板，加上右键测速、质量测试、测速地址设置和自定义背景，由 `api` 服务提供 | [docs/dashboard.zh-CN.md](docs/dashboard.zh-CN.md) |

## 目录

- [为什么是 sing-box-ut？](#-为什么是-sing-box-ut)
- [快速开始](#-快速开始)
- [安装](#-安装)
- [使用](#-使用)
- [配置](#-配置)
- [更新与维护](#-更新与维护)
- [工作原理](#-工作原理)
- [项目结构](#-项目结构)
- [开发](#-开发)
- [局限与路线](#-局限与路线)
- [上游与差异](#-上游与差异)
- [文档地图](#-文档地图)
- [许可](#-许可)

## 💡 为什么是 sing-box-ut？

一个 sing-box 内核即可使用 XHTTP 分离上下行、通过 MASQUE 连接 WARP，并提供 hachimi、质量分组和网页面板。

- ✅ 适合：sing-box 客户端（命令行、SFA、SFW 或 macOS 服务）通过 XHTTP 连 Xray、走 MASQUE 用 WARP、使用 hysteria2 或 hachimi，或者想让分组按失败率而不是单次延迟选节点。
- ❌ 不适合：需要 Vision flow（暂不支持）；需要 XHTTP 服务端（只有客户端，服务端继续用 Xray）；需要 WARP 走 HTTP/2；只想要基于 sing-box 稳定版的构建（这里的每个 release 都跟随 sing-box 最新的 tag，包括 alpha 和 beta）。

## 🚀 快速开始

从最新的 [release](https://github.com/10ta/sing-box-ut/releases) 下载对应平台的文件（见[安装](#-安装)），或者在 Linux 上从源码构建，需要 git、bash、python3 和上游构建所用的 Go 版本（做完第一步后 `scripts/go-version.sh work` 会打印出来）：

```bash
git clone https://github.com/10ta/sing-box-ut
cd sing-box-ut
scripts/prepare.sh work
scripts/build.sh work sing-box
./sing-box version
```

`prepare.sh` 用 `upstream.ref` 里的 sing-box tag 和 `lx.ref` 里的 sing-box-lx 提交，在 `work/` 里拼出源码。版本号以 `-ut` 结尾：

```text
sing-box version 1.15.0-beta.5-ut
```

## 📦 安装

每次通过检查的构建都是正式 release，并成为 latest，不管它基于哪个 sing-box tag（名字里的 tag 会写明 alpha 或 beta）：`<tag>-ut`，同一个 sing-box tag 之后的构建依次是 `<tag>-ut.2`、`<tag>-ut.3`……包管理器能正确排序。文件名不带版本号，所以 `https://github.com/10ta/sing-box-ut/releases/latest/download/<文件名>` 总是最新的构建，具体版本用 `sing-box version` 查看。所有文件都叫 `sing-box_<os>_<arch>.<ext>`，只有 Windows 客户端叫 `SFW_windows_<arch>.exe`，面板叫 `sing-box-dashboard.zip`。

| 文件 | 用途 |
|---|---|
| `sing-box_linux_amd64.deb`、`…_arm64.deb` | Debian 和 Ubuntu。替换官方 `sing-box` 包（包名和布局相同），带 naive 出站要用的 `/usr/lib/libcronet.so` |
| `sing-box_linux_amd64.tar.gz`、`…_arm64.tar.gz` | 任何 glibc 的 Linux：`sing-box` 和 `libcronet.so`，无需安装 |
| `sing-box_windows_amd64.zip`、`…_arm64.zip` | Windows：`sing-box.exe`、`libcronet.dll` 和 `wintun.dll`（放在一起） |
| `sing-box_android_arm64.apk` | Android：带补丁内核的 SFA，从本仓库自动更新 |
| `SFW_windows_amd64.exe`、`…_arm64.exe` | Windows：上游原生客户端 SFW 的安装包，带补丁内核 |
| `sing-box_darwin_amd64.tar.gz`、`…_arm64.tar.gz` | macOS 12 及以上：一个文件夹，自己装成服务，自动更新配置和本体 |
| `sing-box-dashboard.zip` | `api` 服务用的网页面板；`dashboard-pages` 分支上也有 |

Debian 和 Ubuntu 上用 root 安装或更新：

```bash
curl -fL -o sing-box.deb https://github.com/10ta/sing-box-ut/releases/latest/download/sing-box_linux_amd64.deb
dpkg -i --force-confold sing-box.deb
systemctl restart sing-box
```

> [!NOTE]
> APK 沿用官方的 application id，会替换官方 SFA（先卸载官方的）。SFW 用自签名证书签名；不要打开它自带的检查更新，那会装回官方安装包。Android、SFW 和 macOS 的细节见 [docs/clients.zh-CN.md](docs/clients.zh-CN.md)。

## 🧭 使用

和普通 sing-box 一样用：`sing-box run -c config.json`。新增的出站、端点和分组按[配置](#-配置)里的页面写；其余都是上游的（[sing-box 文档](https://sing-box.sagernet.org/)）。

对接真实的 Xray 服务端验证构建（需要 curl 和 unzip，127.0.0.1 上的 1080、6501、6502、8000 端口空闲）：

```bash
curl -fsSL -o xray.zip https://github.com/XTLS/Xray-core/releases/download/v26.12.22/Xray-linux-64.zip
unzip -q xray.zip xray -d xray-bin
test/interop/run.sh ./sing-box xray-bin/xray
```

每个用例经代理下载一个 5 MB 的文件（明文；完整的 TLS + HTTP/2 + uTLS + encryption + padding + XMUX；HTTP/3；HTTP/3 加 Brutal），并检查下行确实走了第二个地址；最后一行是 `PASS`。

交叉编译或打 .deb 包：

```bash
env GOOS=windows GOARCH=arm64 scripts/build.sh work sing-box.exe
scripts/package-deb.sh work sing-box amd64 1.15.0-beta.5-ut sing-box_amd64.deb
```

## 🔧 配置

新增的都是普通 sing-box 配置里的新类型和新对象；官方内核会拒绝它们。sing-box 接受 `//` 注释，把 `<…>` 占位符换成自己的值后示例可以直接用。

| 位置 | 新增 | 页面 |
|---|---|---|
| `vless` 出站的 `transport` | `type: xhttp`，以及 `download`（下行分离）和 `quic_params`（HTTP/3 拥塞控制） | [docs/xhttp.zh-CN.md](docs/xhttp.zh-CN.md) |
| `masque-client` 端点 | `warp`、`quic_params` | [docs/warp.zh-CN.md](docs/warp.zh-CN.md) |
| 入站、出站 | `type: hachimi` | [docs/hachimi.zh-CN.md](docs/hachimi.zh-CN.md) |
| 出站（拨号选项） | `mambo` | [docs/mambo.zh-CN.md](docs/mambo.zh-CN.md) |
| `urltest` 组 | `ut_quality` | [docs/groups.zh-CN.md](docs/groups.zh-CN.md) |
| 出站 | `type: ut_balance`（组） | [docs/groups.zh-CN.md](docs/groups.zh-CN.md) |
| `hysteria2` 出站 | `ut_reroute` | [docs/groups.zh-CN.md](docs/groups.zh-CN.md) |
| `experimental` | `ut_urltest_url`，所有客户端的测速地址 | [docs/groups.zh-CN.md](docs/groups.zh-CN.md#测速地址) |
| `api` 服务 | 从 `dashboard-pages` 分支取面板 | [docs/dashboard.zh-CN.md](docs/dashboard.zh-CN.md) |

带注释的完整配置在 [`examples/`](examples/)，XHTTP 那一对还有 Xray 服务端和 Caddyfile。没有对应项的 Xray 设置列在 [docs/xhttp.zh-CN.md](docs/xhttp.zh-CN.md#没有对应项的-xray-设置) 末尾。

## 🔄 更新与维护

`upstream.ref`（sing-box tag）和 `lx.ref`（sing-box-lx 提交）决定每个提交构建什么。`update` 工作流每天先试新的 sing-box tag，再试新的 sing-box-lx 提交，只有单元测试、Linux 和 Windows 构建、Xray 互通测试都通过，才移动版本并发布。失败的更新不动 `main`，发一条 Telegram 消息，并开一个 `auto-update` issue，写明失败的作业和相关日志；把这个 issue 交给修构建的人。

推送到 `main` 且命中 `build.yml` 的路径过滤器时会构建并发布；只改过滤范围外的 Markdown 文档不触发。除 `main` 和 `dashboard-pages` 外的分支推送触发 `test`，不发布。自动更新也会写入 `main`，推送前先同步当前分支。

失败处理、sing-box 换小版本、Xray 版本、测试运行和仓库 secrets：见 [docs/maintenance.zh-CN.md](docs/maintenance.zh-CN.md)。

## 🧠 工作原理

```mermaid
flowchart LR
  U[sing-box tag<br/>upstream.ref] --> P[prepare.sh]
  L[sing-box-lx files<br/>lx.ref] --> P
  O[overlay/<br/>our own files] --> P
  X[patches/*.patch] --> P
  P --> W[work/ source tree] --> B[binaries, APK, SFW,<br/>macOS folder, dashboard]
```

- **用上游源码，不是 fork** → 每次构建都从原封不动的 sing-box tag 开始，不用维护合并。我们的代码在自己的文件里（`overlay/`），补丁只是把调用插进上游文件。
- **固定构建输入** → `upstream.ref` 和 `lx.ref` 指定源码版本；自动更新按工作流检查候选版本。
- **XHTTP 的下行端点是第二个 XHTTP 客户端** → 复用全部请求塑形规则，有自己的连接池；两个池里的连接一起释放。
- **WARP 模式就是上游的 CONNECT-IP 客户端打开 Cloudflare 的那些特殊设置**，所以标准 MASQUE 仍是上游的行为。
- **hachimi 是 sing-quic 的 Hysteria 2 换上自己的拥塞控制** → 拷来的 BBR 只调用钩子，改动集中在一个文件里，并在网络模拟里和原版 BBR 对照测试。

## 📁 项目结构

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

## 🔨 开发

补丁只往上游文件里插入；新代码放在 `overlay/` 下的 `*_ut.go` 文件里；加进 lx 拷贝文件的行标 `// ut:`。要改补丁，在 `work/` 里改好后按 [AGENTS.md](AGENTS.md) 的说明重新生成，再确认全新的 `scripts/prepare.sh` 能全部应用。

在准备好的源码树里测试打过补丁的包（CI 用的完整包列表在 `.github/workflows/build.yml`）：

```bash
cd work
go test -count=1 -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/... ./transport/v2rayxhttp/ ./protocol/group/ ./protocol/masque/
```

每个包都报 `ok`。想不发布地完整检查一遍，推一个分支，让 `test` 工作流去跑。

## 🚧 局限与路线

- 暂不支持 Vision flow。XHTTP 只有客户端（sing-box-lx 没有服务端）。
- WARP 仅支持 HTTP/3；本机模拟测试不代表真实 Cloudflare 服务可用。
- Hachimi 的 Meow 需要两端同时支持。`path_selection` 不能与 `server_ports` 同用。后续工作见 [Hachimi 待做清单](protocol/NOTES.md)。
- 质量徽标和面板自定义项在网页端显示，原生 SFW 不显示这些面板元素。
- naive 出站需要二进制旁的 `libcronet`，在 macOS 上需要 13 或更高版本。

## 🔀 上游与差异

用 [SagerNet/sing-box](https://github.com/SagerNet/sing-box) 在 `upstream.ref` 里的 tag 构建，文件取自 [Leadaxe/sing-box-lx](https://github.com/Leadaxe/sing-box-lx) 在 `lx.ref` 里的提交。两者都自动跟进。

| 方面 | sing-box | sing-box-lx | 本仓库 |
|---|---|---|---|
| XHTTP 客户端、VLESS encryption | ❌ | ✅ | ✅ |
| 下行走另一台服务器 | ❌ | ❌ | ✅ |
| XHTTP 和 MASQUE 的 HTTP/3 拥塞控制（BBR、Brutal） | ❌ | ❌ | ✅ |
| 走 MASQUE 连接 Cloudflare WARP | ❌ | ✅ | ✅ 仅 HTTP/3 |
| hachimi | ❌ | ❌ | ✅ |
| 质量测试、`ut_quality`、`ut_balance`、`ut_reroute` | ❌ | ❌ | ✅ |
| 面板：右键测速和质量测试、测速地址、背景 | ❌ | ❌ | ✅ |
| sing-box-lx 的其他改动 | ❌ | ✅ | ❌ |

## 📚 文档地图

- [docs/xhttp.zh-CN.md](docs/xhttp.zh-CN.md)：XHTTP 客户端选项、最小和完整示例、没有对应项的 Xray 设置。
- [docs/warp.zh-CN.md](docs/warp.zh-CN.md)：走 MASQUE 的 WARP 和 Zero Trust。
- [docs/hachimi.zh-CN.md](docs/hachimi.zh-CN.md)：hachimi 入站、出站及其拥塞控制。
- [docs/mambo.zh-CN.md](docs/mambo.zh-CN.md)：经 Mimic 传输 UDP，服务端和客户端。
- [docs/groups.zh-CN.md](docs/groups.zh-CN.md)：质量测试、`ut_quality`、`ut_balance`、`ut_reroute`。
- [docs/dashboard.zh-CN.md](docs/dashboard.zh-CN.md)：网页面板及其设置。
- [docs/clients.zh-CN.md](docs/clients.zh-CN.md)：Android、SFW 和 macOS 文件夹。
- [docs/maintenance.zh-CN.md](docs/maintenance.zh-CN.md)：每日更新、失败处理、测试运行、secrets。
- [AGENTS.md](AGENTS.md)：给 AI 编码代理的命令、约定和坑（英文）。
- [protocol/NOTES.md](protocol/NOTES.md)：Hachimi 待做清单、优先级与已排除方向。

## 📄 许可

[GPL-3.0-or-later](LICENSE)。补丁修改的是 sing-box 和 sing-box-lx 的源码，它们使用同一许可。
