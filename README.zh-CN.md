# sing-box-ut

[English](README.md) · **简体中文**

一组补丁，让 sing-box 原生支持 Xray 的 XHTTP 客户端（上下行分离）和走 MASQUE 的 WARP，客户端不再需要 xray-core。

[![build](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml/badge.svg)](https://github.com/10ta/sing-box-ut/actions/workflows/build.yml)

目前已经实现的功能，XHTTP 相关的每一项都对真实的 Xray 服务端测过：

- 上行和下行走两台不同的服务器（Xray 的 `downloadSettings`），各有各的地址、TLS 和 XHTTP 选项。
- `stream-up` 和 `packet-up` 两种模式，可走 HTTP/2、HTTP/3（QUIC）和 HTTP/1.1。
- VLESS encryption（`mlkem768x25519plus`）、X-Padding 混淆、XMUX、uTLS 指纹。
- HTTP/3 的拥塞控制可选 BBR 或 Brutal（Xray `finalmask.quicParams` 的 `force-brutal`）。
- `masque-client` 端点支持走 MASQUE（HTTP/3）连接 Cloudflare WARP 和 Zero Trust，同样可用 Brutal 或 BBR。只对本地模拟的 Cloudflare 边缘测过，还没对 Cloudflare 本身测过。
- 每个节点的质量测试（失败率、中位、p90），按它选节点并避开劣化节点的 `urltest` 选项，以及把网站分散到同一台服务器多个协议上的 `ut_balance` 组。hysteria2 出站可以拿新的源端口检查自己的通路，并把新连接换到更好的那条上（`ut_reroute`）。
- 新的 QUIC 代理入站和出站 `hachimi`：沿用 Hysteria 2 的线上格式，换了一套不再塞满瓶颈队列的拥塞控制（延迟刹车、丢包补偿、限速器识别、共享的 `max_mbps` 上限）。CI 里有网络模拟和本机回环测试，还没在真实服务器上用过。
- 上游的网页面板，加上右键测速、点击质量测试、可设置的测速地址和自定义背景，由 sing-box 的 `api` 服务提供。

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

Xray 的 XHTTP 可以把上行发到一台服务器、下行发到另一台（`downloadSettings`）。没有哪个 sing-box 构建支持这一点，所以需要它的 sing-box 客户端只能在旁边再跑一个 xray-core。本仓库用最新的 sing-box alpha，加上 [sing-box-lx](https://github.com/Leadaxe/sing-box-lx) 的 XHTTP 客户端和 VLESS encryption，再补上缺的上下行分离，构建出成品。

走 MASQUE 连 Cloudflare WARP 也是同样的情况：Xray 用 `masqueSettings.warp` 就能连，但上游的 `masque-client` 只会标准的 CONNECT-IP，Cloudflare 的边缘不接受。本仓库给它加了 `warp` 模式。

- ✅ 适合：sing-box 客户端通过 VLESS + XHTTP 连接 Xray 服务端，用不用 `downloadSettings` 都可以；或者想走 MASQUE 用 WARP、Zero Trust，又不想另跑 Xray 或 usque。
- ❌ 不适合：需要 Vision flow（暂时不支持 `xtls-rprx-vision`）；需要 XHTTP 服务端（只有客户端，服务端继续用 Xray）；想在 `stream-one` 模式下分离下行；需要 WARP 走 HTTP/2（TCP），这部分还没做。

## 🚀 快速开始

在 Linux 上从源码构建。需要 git、bash、python3，以及上游构建所用的 Go 版本（`v1.15.0-alpha.17` 对应 1.27.4）。

```bash
git clone https://github.com/10ta/sing-box-ut
cd sing-box-ut
scripts/prepare.sh work
scripts/build.sh work sing-box
./sing-box version
```

`prepare.sh` 用 `upstream.ref` 里的 sing-box tag 和 `lx.ref` 里的 sing-box-lx 提交，在 `work/` 里拼出源码。最后一条命令打印版本号，以 `-ut` 结尾：

```text
sing-box version 1.15.0-alpha.17-ut
```

## 📦 安装

编译好的文件挂在每个 [release](https://github.com/10ta/sing-box-ut/releases) 上，每次构建一个 prerelease：`<tag>-ut`，同一个 sing-box tag 之后的构建依次为 `<tag>-ut.2`、`<tag>-ut.3`……包管理器能正确排序，升级时总会选到最新的那个。所有文件都按 `sing-box_<版本>_<系统>_<架构>.<扩展名>` 命名，只有 Windows 客户端安装包叫 `SFW_<版本>_windows_<架构>.exe`，面板叫 `sing-box-dashboard_<版本>.zip`。

| 文件 | 用途 |
|---|---|
| `sing-box_<version>_linux_amd64.deb`、`…_arm64.deb` | Debian 和 Ubuntu。包名和文件布局与官方 `sing-box` 包相同，安装后替换官方包。包含 naive 出站需要的 `/usr/lib/libcronet.so` |
| `sing-box_<version>_linux_amd64.tar.gz`、`…_arm64.tar.gz` | 任何带 glibc 的 Linux：`sing-box` 和 `libcronet.so` 在同一个目录里，免安装 |
| `sing-box_<version>_windows_amd64.zip`、`…_arm64.zip` | Windows：一个文件夹，里面是 `sing-box.exe` 和 naive 出站需要的 `libcronet.dll`（两者要放在一起） |
| `sing-box_<version>_android_arm64.apk` | Android：sing-box for Android（SFA），内核换成打过补丁的，适用于 arm64-v8a 设备。应用和内核显示的都是 `-ut` 版本号 |
| `SFW_<version>_windows_amd64.exe`、`…_arm64.exe` | Windows：SFW 安装包，上游的原生 Windows 客户端（[sing-box-for-windows](https://github.com/SagerNet/sing-box-for-windows)，sing-box 1.15.0-beta.2 起取代 Electron 版），服务里跑的是打过补丁的内核。应用和内核显示的都是 `-ut` 版本号 |
| `sing-box_<version>_darwin_amd64.tar.gz`、`…_arm64.tar.gz` | macOS 12 及以上（Intel 用 amd64，Apple 芯片用 arm64）：一个文件夹，安装成系统服务，开机自启，自动更新配置和本体，见 [macOS](#macos) |
| `sing-box-dashboard_<version>.zip` | `api` 服务用的网页面板，见[面板](#面板dashboard)。`dashboard-pages` 分支上也有 |

Android 应用沿用官方的 application id，所以不能和官方 SFA 同时安装，两者之间切换要先卸载。文件名以 `_throwaway-key` 结尾的 APK 是用一次性密钥签的，不能覆盖升级。

应用里的检查更新（**设置 → 应用 → 检查更新**，以及通过 Shizuku 或 root 静默安装的**自动更新**）查的是本仓库的 release，不是官方的，不管更新通道选的是哪个；更新来源保持 GitHub（F-Droid 给的是官方 APK，装不上）。它读 `sing-box_<版本>_android_arm64.json`（版本号码 = 上游的 × 100 + `-ut.N` 的 N），所以每个 `-ut` 构建都算更新。更早的 APK（到 `v1.15.0-alpha.18-ut` 为止，还在查官方 release）需要手动更新一次。

安装方式用默认的（系统软件包安装程序）时，点**更新**会下载 APK，然后打开 Android 自己的安装界面，点**更新**确认即可（第一次 Android 会要求允许 SFA 安装应用）。上游的静默安装在下载完后什么都不显示。打开安装界面前 VPN 会被停止；如果在那里取消，需要手动再打开。Root 和 Shizuku 仍是上游的静默安装；后台的**自动更新**只有用这两种方式时才会安装，否则下次打开应用时提示更新。安装失败时，更新对话框里的**查看发布**会打开 release 页面，可以在那里下载 APK 手动安装。

Windows 客户端用自签名证书签名，首次运行 SmartScreen 会拦（点**更多信息 → 仍要运行**）。安装后替换已装的官方 SFW；旧的 Electron 版 SFW（`1.15.0-beta.1-ut.*` 及以前）先卸载。不要打开它的检查更新：它提供的是上游官方安装包，会把打过补丁的内核换掉。原生客户端用自己的界面，不是网页面板：面板上的新增功能（质量徽标、右键测速、测试 URL、背景图）只在浏览器里有；内核的功能（`ut_quality`、`ut_balance`、`ut_reroute`、XHTTP、WARP）在 SFW 里照样生效。某个 release 没编出安装包时，等 Windows 客户端跟上，每日更新会补上。

### macOS

上游的 macOS 客户端（SFM）要求 macOS 13，也没有这些补丁。macOS 包是一个文件夹 `sing-box-ut/`，把打过补丁的内核作为 launchd 服务运行：

1. 解压到哪里都可以（以后移动了的话，再运行一次安装）。macOS 不允许后台服务读取「下载」「桌面」「文稿」、iCloud 云盘和外接磁盘，所以在这些位置运行安装时，它会先把文件夹移到个人文件夹（`~/sing-box-ut`），再接着安装。
2. 右键 `安装.command` → **打开**（只有第一次需要，因为脚本没有签名），输入本机登录密码。
3. 粘贴配置的订阅地址（完整的 sing-box JSON，和 SFA 的远程配置一样）；或者直接回车，把 `config.json` 放进文件夹后再运行一次安装。

服务以 root 运行（TUN 需要），开机自启，退出后自动拉起。每小时按 `settings.conf` 看哪些更新到期了：`CONFIG_URL` 的配置（默认每 12 小时：`sing-box check` 通过、内容有变化才替换，然后重新加载），以及本仓库的新 release（每 24 小时：先用新本体检查当前配置再安装，服务起不来就回滚）。`管理.command` 查看状态、启动、停止、立即更新、看日志、打开面板；`卸载.command` 删除服务。macOS 上的 sing-box 不会修改系统 DNS（SFM 会），发往路由器的查询（路由器地址通常被排除在 TUN 之外）会绕过它，拿到被污染的结果：所以配置里有 TUN 时，服务会把所有网络的 DNS 设为 `settings.conf` 里的 `SYSTEM_DNS`（`223.5.5.5 119.29.29.29`，TUN 会截获这些公网地址的查询，服务停止时也能直接用；留空则不改），卸载时恢复原来的设置。所有文件（包括日志、备份和下载）都在这个文件夹里，只有两个 launchd plist 放在 `/Library/LaunchDaemons`。

本体支持 macOS 12 及以上。naive 出站要加载文件夹里的 `libcronet.dylib`，它需要 macOS 13（当前的 Chromium）：在 macOS 12 上，带 naive 出站的配置用不了。USB/IP 服务（`with_usbip`）没有编进去，和上游给旧版 macOS 的构建一样：它需要 macOS 15 的 API。服务以 root 身份运行用户自己的文件夹里的程序，所以能改动这个文件夹的程序就能以 root 执行代码。

## 🧭 使用

### 对接真实的 Xray 服务端验证构建

需要 bash、python3、curl 和 unzip，并且 127.0.0.1 上的 1080、6501、6502、8000 端口空闲。

```bash
curl -fsSL -o xray.zip https://github.com/XTLS/Xray-core/releases/download/v26.11.9/Xray-linux-64.zip
unzip -q xray.zip xray -d xray-bin
test/interop/run.sh ./sing-box xray-bin/xray
```

每个用例通过代理取回一个 5 MB 的文件，并检查下行请求确实走了第二个地址。`plain` 是明文 HTTP/1.1。`full` 同时启用 TLS 1.3、HTTP/2、uTLS、VLESS encryption、X-Padding 混淆和 XMUX。`h3` 是走 HTTP/3 的 `full`。`brutal` 是 `h3` 加上 `quic_params`（上行 Brutal、下行 BBR），并检查客户端日志里 Brutal 确实在跑。预期输出：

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

### 为其他平台构建，或打 .deb 包

```bash
env GOOS=windows GOARCH=arm64 scripts/build.sh work sing-box.exe
scripts/package-deb.sh work sing-box amd64 1.15.0-alpha.17-ut sing-box_amd64.deb
```

## 🔧 配置

相对 sing-box-lx 的 XHTTP 配置，多了两个对象：XHTTP transport 里的 `download`（上下行分离）和 `quic_params`（HTTP/3 拥塞控制）。`masque-client` 端点多了 `warp`（Cloudflare WARP，见[下文](#走-masque-连接-cloudflare-warp)）和同样的 `quic_params`。每个字段的默认值和行为写在[完整示例](#完整示例)的注释里。sing-box 接受 `//` 注释，示例可以直接用。把 `<…>` 占位符换成自己的值。

### 最小示例

能连上 [`examples/xray-server.json`](examples/xray-server.json) 那个服务端的最少字段：

```jsonc
{
  "type": "vless",
  "tag": "xhttp",
  "server": "up.example.com",
  "server_port": 443,
  "uuid": "<UUID>",
  "encryption": "<VLESS_ENCRYPTION>", // 服务端 decryption 为 "none" 时不写
  "tls": {
    "enabled": true,
    "server_name": "up.example.com"   // 不写 alpn：HTTP/2
  },
  "transport": {
    "type": "xhttp",                  // 不写 mode：auto = packet-up
    "path": "/<SECRET_PATH>/",
    // 和服务端的 xPadding* 一致（placement 默认就是 queryInHeader）
    "x_padding_obfs_mode": true,
    "x_padding_key": "<PADDING_KEY>",
    "x_padding_header": "X-Cache",
    "x_padding_method": "tokenish"
  }
}
```

### 完整示例

所有能生效的字段都写上了，并注明默认值；只在别的模式或搭配下才生效的字段以注释列出。这里上行走 HTTP/3 经 CDN 并开 Brutal，下行走 HTTP/2 直连另一台服务器。文件版：[`examples/sing-box-client.jsonc`](examples/sing-box-client.jsonc)。

```jsonc
{
  "type": "vless",
  "tag": "xhttp-split",
  "server": "up.example.com",
  "server_port": 443,
  "uuid": "<UUID>",
  // = 服务端的 "decryption"；那边是 "none" 时不写
  "encryption": "<VLESS_ENCRYPTION>",
  // "flow"：不支持（没有 Vision）
  // 默认 "xudp"；也可 "packetaddr"，或 "" 表示不用
  "packet_encoding": "xudp",
  // 拨号字段（detour、bind_interface 等）照常可用，上下行两半共用
  "tls": {
    "enabled": true,
    "server_name": "up.example.com",
    // 决定 HTTP 版本：恰好 ["h3"] = HTTP/3（QUIC，服务器要能走 UDP），
    // 恰好 ["http/1.1"] = HTTP/1.1，其余 = HTTP/2；REALITY 总是 HTTP/2
    "alpn": ["h3"],
    "min_version": "1.3"
    // "utls"：HTTP/3 上不生效（QUIC 用 Chrome 指纹，日志有警告）
    // "ech"：HTTP/3 上不支持
  },
  "transport": {
    "type": "xhttp",
    // auto | packet-up | stream-up | stream-one
    // auto = packet-up（REALITY：stream-one）；有 "download" 时 = packet-up（REALITY：stream-up）
    // stream-one 不能配 "download"
    "mode": "stream-up",
    // 原样发送（结尾的 / 要留着）；"?" 之后的部分作为 query
    "path": "/<SECRET_PATH>/",
    // 默认取 tls.server_name，没有则用服务器地址
    "host": "up.example.com",
    // 附加请求头。不写 User-Agent：自动补 Chrome 风格的请求头；
    // "User-Agent": "golang"：什么都不补；其他 User-Agent：原样发送，不补
    "headers": {},
    // 默认 "100-1000"；必须落在服务端 xPaddingBytes 范围内
    "x_padding_bytes": "92-1254",
    // 下面的 x_padding_* 要和服务端的 xPadding* 一致
    // 默认 false（padding 放在 Referer 的 query 里，旧方式）；true 启用后面四项
    "x_padding_obfs_mode": true,
    "x_padding_key": "<PADDING_KEY>",       // 默认 "x_padding"；placement 为 header 时不用
    "x_padding_header": "X-Cache",          // 默认 "X-Padding"
    "x_padding_placement": "queryInHeader", // 默认值；或 cookie | header | query
    "x_padding_method": "tokenish",         // 默认 "repeat-x"
    // session id 放哪，要和服务端一致：path（默认）| query | header | cookie
    "session_placement": "path",
    // "session_key": "X-Session",   // placement 不是 path 时用；默认 X-Session（header）、x_session（query、cookie）
    // session id 的字符表和长度，要么都写要么都不写；默认是带横杠的 UUID
    // "session_table": "Base62",    // ASCII 字符表，或 hex HEX number alphabet Alphabet ALPHABET base36 BASE36 Base62
    // "session_length": "16-24",    // len(字符表)^最小长度 要大于 2^31
    // 默认 "POST"；"GET" 只能用于 packet-up（其他模式退回 POST 并警告）
    "uplink_http_method": "POST",
    // 默认 false：流式请求体（stream-up、stream-one）带 Content-Type: application/grpc，
    // CDN 和反代因此不缓冲
    "no_grpc_header": false,
    // 只用于 packet-up：
    // "seq_placement": "path",             // path | query | header | cookie，要和服务端一致
    // "seq_key": "X-Seq",                   // placement 不是 path 时用；默认 X-Seq（header）、x_seq（query、cookie）
    // "uplink_data_placement": "auto",     // auto（= body）| body | header | cookie
    // "uplink_data_key": "X-Data",          // header/cookie 承载数据时的名字；默认 X-Data（header）、x_data（cookie）
    // "uplink_chunk_size": "3000-4000",     // header/cookie 分块大小；默认 header 3000-4000、cookie 2048-3072
    // "sc_max_each_post_bytes": "1000000",  // 单个上行 POST 上限，默认 1000000
    // "sc_min_posts_interval_ms": "30",     // 上行 POST 最小间隔，默认 30
    // HTTP 连接复用。不写或 {}：max_connections 3、h_max_request_times 600-900、
    // h_max_reusable_secs 1800-3000。写了任何一项，其余没写的范围都是不限
    // 范围写法："min-max"、一个数或 [min, max]，每条连接只随机一次
    "xmux": {
      "max_concurrency": "8-16",            // 每条连接承载的流数
      // "max_connections": "3",            // 连接池的连接数；不能和 max_concurrency 同时写
      "c_max_reuse_times": 0,               // 一条连接被复用的次数；0 = 不限
      "h_max_request_times": "600-900",     // 每条连接的 HTTP 请求数
      "h_max_reusable_secs": "1800-3000",   // 连接可复用的秒数
      "h_keep_alive_period": 30             // 保活间隔，秒；0 = 默认（HTTP/2 45、HTTP/3 10）；负数 = 关
    },
    // 只对 HTTP/3（alpn ["h3"]）生效，其他版本警告并忽略。对应 Xray 的 finalmask.quicParams。
    // 只管客户端发出的包，所以写在这里就是加速上行
    "quic_params": {
      // "" = quic-go 默认（Xray 默认是 bbr）| bbr | brutal（Xray 写作 force-brutal）
      "congestion": "brutal",
      // brutal 必填：发送速率，Mbps（Xray：brutalUp "60 mbps"）；填真实上行带宽
      "up_mbps": 60,
      // "bbr_profile": "standard",  // 只用于 bbr：standard（默认）| conservative | aggressive
      "brutal_debug": false          // 只用于 brutal：在 debug 日志里打印 ACK 和丢包率
    },
    // 下行那一半（Xray 的 downloadSettings）。不从上行继承任何一项：
    // 除 mode 和 download 外的所有 transport 字段都能写在这里，默认值同上
    "download": {
      "server": "down.example.com", // 必填
      "server_port": 443,           // 必填
      // 不写就是明文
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
      // "quic_params"：可以写，用处不大：客户端在这边只发请求和 ACK
      // "uuid"、"encryption"、"flow"：会报错；出站本身的 VLESS 设置管两半
    }
  }
}
```

对应的服务端在 [`examples/`](examples/) 里：[`xray-server.json`](examples/xray-server.json)（一个 Xray inbound）和 [`Caddyfile`](examples/Caddyfile)（在它前面做 TLS 终结，两台服务器都用）。全部五份客户端示例（这两份、下面 WARP 的两份和组示例）每次构建都由 `test/check-examples.py` 跑 `sing-box check`，并核对和两份 README 里的一致；服务端示例通过了 `xray run -test`；Caddyfile 本文档的作者没有实际运行过。

### HTTP/3

上下行各自的 `alpn` 决定 HTTP 版本，可以只有一边走 HTTP/3。服务器必须能通过 UDP 访问：Caddy 在与 HTTPS 端口同号的 UDP 端口上提供 HTTP/3，转发给 Xray 时仍然是 h2c，所以 Caddyfile 不用改。

### 走 MASQUE 连接 Cloudflare WARP

`masque-client` 端点（上游自 sing-box 1.15 起提供）多了一个 `warp` 对象，开启后它就是 Cloudflare WARP 或 Zero Trust 客户端，对应 Xray 带 `masqueSettings.warp` 的 `masque` 出站。流量从 Cloudflare 的网络出去，不需要自己的服务器。`quic_params` 在这里同样适用。目前只支持 HTTP/3。

密钥和地址来自用 [usque](https://github.com/Diniboy1123/usque) 注册设备：免费 WARP 用 `usque register`，Zero Trust 团队用 `usque register --jwt <team token>`（token 在 `https://<team>.cloudflareaccess.com/warp` 登录成功页上，几分钟内过期）。生成的 `config.json` 里有 `warp` 需要的全部值：`private_key`、`endpoint_pub_key`（→ `public_key`）、`ipv4` 和 `ipv6`（→ `address`）。Zero Trust 注册拿到的是 `100.96.x.x` 地址；如果是 `172.16.0.2`，说明退回成了免费 WARP。Zero Trust 下 IPv6 不通时，运行 `usque enroll` 刷新地址。

能连上的最少字段：

```jsonc
{
  "type": "masque-client",
  "tag": "warp",
  "server": "162.159.197.2",            // Zero Trust；免费 WARP 用 162.159.198.2
  "server_port": 443,
  // 不写 version：3（HTTP/3）；不写 tls：开启、不发 SNI、按 public_key 校验服务端
  "warp": {
    "private_key": "<WARP_PRIVATE_KEY>", // usque config.json 的 private_key
    "public_key": "<WARP_PUBLIC_KEY>",   // usque config.json 的 endpoint_pub_key
    "address": ["100.96.0.1/32", "2606:4700:11:1000::1/128"] // usque 的 ipv4、ipv6
  }
}
```

所有生效的字段，上行用 Brutal。文件：[`examples/sing-box-warp.jsonc`](examples/sing-box-warp.jsonc)。

```jsonc
{
  "type": "masque-client",
  "tag": "warp",
  // Xray 的 settings.address / port。Zero Trust 162.159.197.2，免费 WARP 162.159.198.2，WARP+ 162.159.199.2
  // （IPv6 为 2606:4700:102::2、103::2、104::2），也可以填优选 IP 或域名
  "server": "162.159.197.2",
  // 443、500、1701、4443、4500、8095 或 8443
  "server_port": 443,
  // HTTP 版本：默认 3（HTTP/3，QUIC）。开 warp 时目前只接受 3：写 2 或 1 会在加载时报错
  "version": 3,
  // 开 warp 时不管怎么写都是 true：不回退到 HTTP/2 或 HTTP/1.1
  "disable_version_fallback": true,
  // Cloudflare WARP 模式（Xray 的 masqueSettings.warp）；值都来自 usque 的 config.json
  "warp": {
    // 必填：usque 的 private_key，ECDSA P-256 私钥（base64 DER 或 PEM）；用来签 mTLS 客户端证书
    "private_key": "<WARP_PRIVATE_KEY>",
    // 必填：usque 的 endpoint_pub_key（base64 DER 或 PEM）；服务端证书必须是这把公钥，不做 CA 校验
    "public_key": "<WARP_PUBLIC_KEY>",
    // 必填：usque 的 ipv4 / ipv6，各至多一个；不带掩码时为 /32、/128。
    // 隧道建立后直接使用，不发 ADDRESS_REQUEST；服务端下发的 ADDRESS_ASSIGN 会被忽略
    "address": ["100.96.0.1/32", "2606:4700:11:1000::1/128"],
    // 默认值；CONNECT-IP 的 authority（Xray 的 masqueSettings.host）
    "host": "cloudflareaccess.com"
  },
  // 开 warp 时固定、没有选项：:protocol 为 cf-connect-ip、路径 "/"、SETTINGS 0x276、QUIC 连接 ID 20 字节
  // 开 warp 时拒绝：username、password、path、protocol、address、advertise_routes
  "tls": {
    "enabled": true,    // 开 warp 时总是开启
    // 留空：不发 SNI（Xray 的 serverName ""）；也可以填伪装 SNI
    "server_name": "",
    "alpn": ["h3"]      // 开 warp 时：不写，或写 ["h3"]
    // 开 warp 时拒绝：insecure、certificate*、client_*、disable_sni、ech、utls、reality
  },
  // 额外请求头。不在这里设 User-Agent 就不发；开 warp 时拒绝 Host 和 Capsule-Protocol
  "headers": {},
  // 只对 version 3 生效（version 2 时忽略并打警告）。Xray：finalmask.quicParams。
  // 只改变客户端发出去的速度：提升上行，下行由 Cloudflare 那边控制
  "quic_params": {
    // "" = quic-go 默认（Xray 默认 bbr）| bbr | brutal（Xray：force-brutal）
    "congestion": "brutal",
    // brutal 必填：发送速率，单位 Mbps（Xray：brutalUp "60 mbps"）；填真实的上行带宽
    "up_mbps": 60,
    // "bbr_profile": "standard",  // 仅 bbr：standard（默认）| conservative | aggressive
    "brutal_debug": false          // 仅 brutal：在 debug 级别记录 ACK 率和丢包率
  },
  // QUIC 连接
  "initial_packet_size": 1331,          // 默认 mtu + 51
  "disable_path_mtu_discovery": false,
  "keep_alive_period": "10s",           // 默认 10s（Xray 的 xmux.hKeepAlivePeriod）
  // "idle_timeout": "30s",             // 默认：quic-go 的 30s
  // "stream_receive_window": "", "connection_receive_window": "", "max_concurrent_streams": 0：quic-go 默认值
  // 隧道
  "mtu": 1280,                          // 默认值，与 WARP 的 MTU 一致
  "system": false,                      // 默认：用户态网络栈；true：建真实网卡，需要 root
  // "name": "masque",                  // 仅 system：网卡名
  "on_demand": false,                   // true：空闲时允许断开，有流量再连
  "udp_timeout": "5m",                  // 默认值
  "udp_mapping": "endpoint_independent",    // 默认值
  "udp_filtering": "endpoint_independent",  // 默认值
  "udp_nat_max": 0                      // 0：按总内存自动选择
  // 拨号字段（detour、bind_interface……）照常可用；HTTP/3 走 UDP，detour 必须能转发 UDP
}
```

开启 `warp` 后的变化，加载配置时检查：

| 设置 | 开启 `warp` 时 |
|---|---|
| `version` | 只能是 3：写 2（HTTP/2）或 1 会报错，没有 QUIC 的构建同样报错 |
| `disable_version_fallback` | 总是开启 |
| `username`、`password`、`path`、`protocol`、`address`、`advertise_routes` | 拒绝（`protocol`、`address` 由 warp 设置） |
| `headers` | 拒绝 `Host` 和 `Capsule-Protocol`（用 `warp.host`）。不在这里设 `User-Agent` 就不发 |
| `tls` | 总是开启。`server_name` 留空时不发 SNI。`alpn` 只能是 `["h3"]`。拒绝：`insecure`、`certificate*`、`client_*`、`disable_sni`、`ech`、`utls`、`reality` |
| `warp.address` | 必填，IPv4、IPv6 各至多一个 |
| 固定、没有选项 | `:protocol` 为 `cf-connect-ip`、路径 `/`，发送并接受 SETTINGS `0x276`（草案版 HTTP Datagrams），QUIC 连接 ID 20 字节，不发 ADDRESS_REQUEST |

不开 `warp` 时，`masque-client` 的行为和上游完全一样，唯一的新增是 `quic_params`。

### 质量测试与负载均衡

一次 URL 测试只测一个请求。在丢包的线路上，延迟最低的节点可能恰好最不稳。**质量测试**经一个节点发多次请求（每次新建连接），记录失败率、中位延迟、p90 延迟和抖动（p90 − 中位）。在它之上有两个组选项，只有本仓库的内核认识，官方内核会拒绝。

- `urltest` 组的 `ut_quality`：每轮检查改为质量测试，按分数 = p90 + 失败率 × `loss_penalty` 选节点，仍以 `tolerance` 防抖。成员劣化期间不被选用：连续两轮失败率超过 `degrade_loss`，或某一轮全部失败。不配 `ut_quality` 时，行为和上游完全一样。
- 新的组类型 `ut_balance`：每个网站（注册域名，如 `example.co.uk`；没有域名时用 IP 地址）总是走同一个成员，在质量测试达标的成员之间用 rendezvous 哈希选出。不同网站分散到不同成员上，用于同一台服务器的多个协议：每个协议只承载一部分流量，某个协议或端口被封时，它承载的网站会挪到其余成员上。只有掉出的成员上的网站会挪动，其他网站不动。没有成员达标时，用最好的那个。已经建立的连接从不中断，也不能手动选成员。对按 IP 地址的封锁和统计没有帮助：所有成员连的仍是同一台服务器。
- `hysteria2` 出站的 `ut_reroute`：检查它走的通路。路由器按地址和端口的哈希把流量分到并行的链路上，所以同一台服务器，换一个源端口可能从 95 ms 变成 340 ms；hysteria2 客户端把所有连接都放在一条 QUIC 连接里，它的 socket 抽到哪条路由，就一直用到这条连接关闭。每次检查新开 `candidates` 条连接，每条用一个新 socket，和当前这条同时测：每条路发 `probes` 个 UDP 探测包，即发往 `probe` 的 DNS 查询，走 QUIC 数据报，丢了不重传，所以没回的比例就是这条路的丢包率，每个回包就是一次干净的往返（URL 测试看不到丢包：QUIC 会重传，请求只是晚一个来回结束）。分数 = p90 往返 + 每 1 % 丢包 10 毫秒；所有通路都没有探测包回来时（服务端关了 UDP），改用 `samples` 次 URL 测试打分。某条明显更好时（分数低 `margin` 毫秒以上，且低于当前分数的 15 %；或者当前通路全部失败），新连接就改走它。进行中的连接留在原处；旧的 QUIC 连接在最后一个流结束后关闭，最晚 10 分钟。不做连接迁移，服务端不用改。定时检查每 `interval` 一次，只在上次检查后有真实流量时才做；在面板里对这个节点做质量测试会立即检查，并在徽章（⇄N）和悬停提示里显示测到的各条通路。每次检查都以 info 级写进日志（`ut_reroute: route kept` 或 `new connections take a new route`）。不能和 `realm` 一起用。思路（多个源端口就是多条路由；用探测包逐条测量，先看丢包；留在最好的那条上并留余量）来自 tsubasa，它在自己的协议里逐包做这件事。

下面的组和一个带 `ut_reroute` 的成员放进 `outbounds`，成员的 tag 换成自己的节点。文件：[`examples/sing-box-groups.jsonc`](examples/sing-box-groups.jsonc)。

```jsonc
[
  {
    "type": "urltest",
    "tag": "auto",
    "outbounds": ["us-hy2", "us-anytls", "kr-hy2"],
    "url": "https://cp.cloudflare.com",
    "interval": "3m", // 默认 3m；每轮检查对每个成员发 ut_quality.samples 次请求
    "tolerance": 50, // 分数的毫秒数，默认 50；别的成员要好出这么多才切换
    // "idle_timeout": "30m",
    // "interrupt_exist_connections": false,
    "ut_quality": {
      "samples": 6, // 每个成员每轮的请求数，1-50，默认 6
      "loss_penalty": 1000, // 毫秒，默认 1000；分数 = p90 延迟 + 失败率 × loss_penalty
      "degrade_loss": 20 // 百分比，默认 20；连续两轮超过（或一轮全部失败）：暂不使用
    }
  },
  {
    "type": "ut_balance", // 每个网站（注册域名）固定一个成员，只用达标的成员
    "tag": "spread-us",
    "outbounds": ["us-hy2", "us-anytls", "us-naive"], // 用于同一台服务器的不同协议
    "url": "https://cp.cloudflare.com",
    "interval": "3m"
    // "idle_timeout": "30m",
    // "ut_quality": { "samples": 6, "loss_penalty": 1000, "degrade_loss": 20 } // 默认值，这里总是开启
  },
  {
    "type": "hysteria2", // 一个成员；ut_reroute 只用于 hysteria2 出站
    "tag": "us-hy2",
    "server": "203.0.113.10",
    "server_port": 443,
    "password": "<PASSWORD>",
    "tls": { "enabled": true, "server_name": "example.com" },
    "ut_reroute": {
      "candidates": 2, // 每次检查新试几条通路，1-4，默认 2；每条是一个新 socket，也就是新的源端口
      "probes": 60, // 每条通路的 UDP 探测包数，20-200，默认 60：经 QUIC 数据报发 DNS 查询，丢了不重传，没回的比例就是这条路的丢包率
      // "probe": "1.1.1.1:53", // 默认值；探测发往哪里，服务端能到达的 DNS 服务器的 IP:端口
      "samples": 6, // 每条通路的 URL 测试数，1-50，默认 6；只在所有通路都没有探测包回来时使用（服务端关了 UDP）
      "interval": "10m", // 默认 10m，至少 1m；节点有真实流量时才做定时检查
      "margin": 30 // 毫秒，默认 30；分数 = p90 往返 + 每 1 % 丢包 10 毫秒；新通路的分数要比当前通路低这么多，且低于当前分数的 15 %
      // "url": "" // URL 测试用的地址；默认用 urltest 的默认地址；面板的质量测试用面板设置的测速地址
    }
  }
]
```

### hachimi

`hachimi` 是以 hysteria2 为蓝本的一对新入站和出站：线上格式、选项和端口跳跃都相同，两端各用自己的拥塞控制（下载方向由服务端的决定）。Hysteria 2 满载时要么按固定速率发（Brutal），要么让 sing-quic 的 BBR 把瓶颈队列塞满；晚高峰实测，下载时延迟增加 BBR（任何 profile）326–375 ms，Brutal 159 ms，tsubasa rc3 54 ms。hachimi 的拥塞控制是改过的 BBR：

- 延迟刹车：不在探测时，一轮里最小的 RTT 样本仍高于最小 RTT × 1.25 + 10 ms，说明带宽估高了：估计值重置为这一轮实际送达的速率，排空队列，并减少探测（最少每 8 个周期一次）。
- 丢包补偿：发送速率 = 增益 × 带宽 / (1 − p)。p 只用排空阶段发出的包测（低于容量，丢的是线路的包，不是自己挤掉的），上限 25 %。
- 限速器识别：探测阶段的包明显比巡航阶段丢得多（多 5 个百分点且超过 2 个标准误）时，估计值封顶在巡航阶段实际送达的速率，并减少探测（最少每 64 个周期一次）；某次探测没有多丢，就解除封顶。
- 稳态在途数据最多 1.5 BDP（BBR 是 2），ACK 聚合的补偿最多再加 0.25 BDP。
- `max_mbps`：可选的速率上限，单位 Mbit/s，按线上字节计，同一个入站（服务端发出的）或出站（客户端发出的）的所有连接共用。

和 hysteria2 选项的区别：没有 `up_mbps`、`down_mbps`、`ignore_client_bandwidth`、`bbr_profile`、`brutal_debug`、`realm`；`obfs` 只有 `gecko`（salamander 会被拒绝：gecko 就是 salamander 加上拆分、填充握手包，首批包不再是固定长度）。hysteria2 客户端可以连 hachimi 服务端（下载由 hachimi 控制，不会用 Brutal），hachimi 客户端也可以连 hysteria2 服务端。`ut_reroute` 暂不适用于 hachimi。

服务端（`inbounds`）：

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

客户端（`outbounds`）：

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

后续：用前向纠错补尾部丢包（会改线上格式），再按实测在多个服务端端口之间选择，取代 `ut_reroute`。

### 面板（dashboard）

每个 release 还会构建上游的网页面板 [sing-box-dashboard](https://github.com/SagerNet/sing-box-dashboard)，由 sing-box 自己的 `api` 服务提供，不再需要 Clash API 或外部面板。在上游基础上加了：

- 右键节点卡片（触屏长按）：直接测这个节点，不弹菜单。
- 右键组卡片的空白处、标题栏或收起时的圆点：测整组。内核会逐层进入嵌套的组。组里每个节点都转圈，直到它自己的结果回来；结果逐个节点到达（官方内核要等组里最慢的节点回应或 15 秒超时后，才一次性显示整组结果）。
- 左键组的标题栏或收起时的圆点：展开或收起（1.15.0-beta.3 起上游自带，替换了我们的实现）。
- 点节点的延迟（没测过时是“—”）：对这个节点做一次[质量测试](#质量测试与负载均衡)。显示“中位 ms · 丢包 %”，按分数着色；悬停提示里有 p90、抖动和样本数，⚠ 表示 `ut_quality` 或 `ut_balance` 暂不使用这个成员。带 `ut_reroute` 的节点，这次测试还会检查它的通路：徽章末尾出现 ⇄N（N 为累计切换次数），悬停提示里显示当前通路和新试通路的结果，以及新连接是否已经换过去。组的 URL 测试按钮旁的图标对整组做质量测试，逐个节点出结果。
- **设置 → 偏好**（`#/settings/preferences`）：背景图片（URL 或本地文件），以及卡片不透明度、背景模糊和遮罩；还有测速地址，默认 `https://cp.cloudflare.com`；以及每次质量测试的样本数，默认 10（3 到 30）。
- 在浏览器里，面板的实时更新（组、状态、日志等）走 WebSocket，不再占着一直打开的 HTTP 请求。浏览器对同一主机只开 6 个 HTTP/1.1 连接（所有标签页共用），以前这些更新会把连接占满，测速请求要等好几秒才发得出去。如果中间的代理不转发 WebSocket，各个更新会退回原来的方式。

测速地址用于单个节点和 selector 组。`urltest` 组仍用它自己配置里的 `url`，因为它要根据这些结果选节点；没配 `url` 时用 sing-box 的默认值 `https://www.gstatic.com/generate_204`。面板通过请求头 `X-UT-URLTest-URL` 发送这个地址，用 `X-UT-URLTest-Samples` 请求质量测试；内核把结果放进它本来就在推送的组数据里（一个其他客户端会跳过的未知 protobuf 字段）。官方内核会忽略这个头、用默认地址；如果从别的源（origin）跨域连接官方内核，它会拒绝这个头（CORS），测速失败。

把 `api` 服务的面板指向 `dashboard-pages` 分支，每个 release 都会更新它（GitHub 不能直连时加上 `http_client`）：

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

然后打开 `http://<主机>:9010/dashboard/`。内核必须是本仓库的构建（侧栏显示的是内核的版本）：官方内核换了 URL 之后，要等 `update_interval` 过完才会换掉旧文件，而且不认测速地址。不管哪个内核，想马上换成新面板：停掉 sing-box，删掉 `path` 目录，再启动。想固定版本，就改用某个 release 里的 `sing-box-dashboard_<版本>.zip`。面板取自同一 sing-box 版本的 Windows 客户端所带的那个提交，所以它的 API 和内核一致；SFW 里也有同样的改动。

### 没有对应项的 Xray 设置

| Xray 客户端设置 | 这里 |
|---|---|
| `flow: xtls-rprx-vision` | 暂时不支持。两端都不要配 |
| `finalmask.quicParams` | 只支持拥塞控制（`congestion`、`brutalUp`、`bbrProfile`、`debug`），即 `quic_params`（XHTTP transport 和 `masque-client`）。接收窗口、`udpHop` 等其他项不支持 |
| `finalmask.udp`（noise） | 不支持 |
| `testpre` | 不支持 |
| `xhttpSettings` 里只对服务端有用的 `noSSEHeader`、`scMaxBufferedPosts`、`scStreamUpServerSecs`、`serverMaxHeaderBytes`，以及旧的 `scMaxConcurrentPosts` | 写了不报错，但不生效 |
| MASQUE 开 `warp` 时的 `alpn: ["h2"]` | 暂不支持：只能用 `version` 3 |
| MASQUE 的 `settings.remoteDns` | 加一个 DNS 服务器，`detour` 填这个端点的 tag |
| MASQUE 的 `xmux` | 只有一条 QUIC 连接，断了会重建；`hKeepAlivePeriod` 对应 `keep_alive_period` |
| MASQUE 开 `warp` 时的 `masqueSettings.path`、`user`、`pass` | 拒绝 |
| MASQUE 的 `headers` 没写 `User-Agent` | Xray 会发 Chrome 的 User-Agent，这里不发（和 usque 一样）；要发就设 `headers.User-Agent` |
| `downloadSettings` 里的 `id`、`encryption`、`flow`、`testpre` | 去掉：`download` 遇到不认识的字段会报错。它们是 VLESS 的设置，不是传输层设置，Xray 在这个位置也会忽略它们。见下 |

为什么 `download` 里没有 `uuid` 和 `encryption`：两台服务器承载的是同一条连接的两半，不是两条连接。客户端只在隧道里做一次 VLESS 握手（UUID、encryption），Xray 的 inbound 先按 session id 把上行和下行请求拼起来，再读这次握手。所以两台服务器最终必须通到同一个 Xray inbound，VLESS 设置也只有一组，写在出站本身。

## 🔄 更新与维护

### 更新是怎么发生的

`main` 上只放验证通过的组合。两个文件钉住每个提交构建的内容：`upstream.ref`（一个 sing-box tag）和 `lx.ref`（一个 sing-box-lx 提交）。`update` workflow 每天：

1. 在 `main` 之上试更新的 sing-box tag。
2. 试更新的 sing-box-lx 提交。如果本项目复制的文件都没变，只提交新的 `lx.ref`，不构建。
3. 最新的 release 缺 APK 或 Windows 客户端时，补编缺的那个。

试验的变化只有在单元测试、Linux 和 Windows 构建、Xray 互通测试全部通过后，才会成为 `main` 上的提交并发布。失败的不会动 `main` 和已发布的版本，会发一条 Telegram 消息，并开一个标签为 `auto-update` 的 issue，写明试了什么、哪些 job 失败、相关的日志行。sing-box 的更新失败不会挡住 sing-box-lx 的更新，反之亦然。

| Release | 对应的构建 |
|---|---|
| `v1.15.0-alpha.17-ut` | 一个 sing-box tag 的第一次构建 |
| `v1.15.0-alpha.17-ut.2`、`.3`、… | 同一个 tag 的后续构建：sing-box-lx 更新，或本仓库的改动 |

### 更新失败时

把 issue 链接交给修复的人。修复推到 `main`、它自己的构建通过之后，会马上重试同一个变化（否则下一次每日更新也会重试）；关闭 issue 也会让它重试。issue 在这个变化通过时自动关闭，而不是在修复本身的构建通过时：那次构建用的还是当前钉住的版本。想手动重试，运行 **Actions → update → Run workflow**。

issue 开头写明问题类型（补丁冲突、编译、链接、单元测试、互通、示例、Android、网络）以及每类该从哪里查起。补丁只是上下文移动了的话，会对照 `patches/BASE` 里的版本用三方合并打上，不会让更新失败；这次运行会带一条警告，提醒重新生成那个补丁。

workflow 会自己往 `main` 提交，所以推送自己的改动前先拉取：

```bash
git pull --rebase
```

### sing-box 换小版本

sing-box-lx 每个 sing-box 小版本一个分支（目前是 `lx-1.15`）。sing-box 进入下一个小版本后，更新会一直失败，直到把 `.github/workflows/update.yml` 里的 `LX_BRANCH` 改成 lx 的新分支。

### Xray 出新版本

互通测试钉死了 Xray 版本（`build.yml` 里的 `XRAY_VERSION`），因为服务端默认值会随版本变化。改掉版本号后推送，构建会告诉你测试是否还能通过。

### Secrets

| Secret | 必填 | 用途 |
|---|---|---|
| `ANDROID_KEYSTORE_BASE64` | ❌ | APK 签名用的 keystore 的 Base64。不设的话每次运行用一次性密钥 |
| `ANDROID_KEYSTORE_PASS` | 配了 keystore 就必填 | keystore 密码 |
| `ANDROID_KEY_ALIAS`、`ANDROID_KEY_PASS` | ❌ | 密钥别名（默认取 keystore 里的第一个密钥）和密钥密码（默认同 keystore 密码） |
| `WINDOWS_SIGNING_P12_BASE64`、`WINDOWS_SIGNING_P12_PASS` | ❌ | Windows 客户端签名用的 PKCS#12 证书的 Base64 和密码。不设的话每次运行用一次性自签名证书 |
| `TG_BOT_TOKEN`、`TG_CHAT_ID` | ❌ | 每次构建后发 Telegram 汇总，成功失败都发 |

`scripts/make-keystore.sh` 用 openssl 生成 keystore，并打印要保存的两个值。keystore 要留好：丢了的话，以后的 APK 无法覆盖升级已安装的版本。`scripts/make-windows-cert.sh` 同样生成 Windows 证书（自签名即可，客户端只要求应用和它的服务是同一个签名者）。

仓库 60 天没有活动时，GitHub 会停用定时 workflow，需要到 Actions 页面重新启用。

## 🧠 工作原理

```mermaid
flowchart LR
  C[sing-box client] -- "upload: POST, session id" --> U[upload server]
  C -- "download: GET, same session id" --> D[download server]
  U --> X[Xray XHTTP inbound]
  D --> X
```

- **钉住版本，不靠分支** → `upstream.ref` 和 `lx.ref` 确定每个提交构建什么，每日更新只在全部检查通过后才移动它们，所以 `main` 上始终是测过的组合。
- **用上游源码，不 fork** → 每次构建都从原样的 sing-box tag 开始，没有合并要维护。文件从 sing-box-lx 复制进来，再用几个小补丁接上。
- **下行端点就是第二个 XHTTP 客户端** → 请求构造的所有规则（padding、placement、headers、HTTP 版本）直接复用，连接池各用各的。
- **两条池化连接一起释放** → 连接关闭或失败时，两个池都不会漏掉占用。
- **WARP 模式就是上游的 CONNECT-IP 客户端打开了 Cloudflare 的那些特殊行为** → 协议名和静态地址直接用上游自带的 `protocol`、`address` 选项，草案版 datagram 设置和连接 ID 长度是同一条代码路径上的选项，标准 MASQUE 仍是上游的原样。

## 📁 项目结构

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

## 🔨 开发

在拼好的源码树里跑补丁涉及的包的单元测试：

```bash
cd work
go vet -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" ./option/ ./common/quicparams/ ./transport/http/ ./transport/masque/ ./transport/v2rayxhttp/ ./protocol/group/ ./protocol/masque/ ./protocol/vless/...
go vet -unsafeptr=false -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" ./daemon/
go test -count=1 -tags "with_quic,with_utls,with_xhttp,badlinkname,tfogo_checklinkname0" -ldflags "$(cat release/LDFLAGS)" ./option/ ./common/quicparams/ ./transport/v2rayxhttp/ ./protocol/group/ ./protocol/masque/ ./daemon/
```

六个测试包都显示 `ok`。要改下行、`quic_params` 或 WARP 的逻辑，先改 `work/` 里的文件，再按 [AGENTS.md](AGENTS.md) 的说明重新生成对应的补丁。加进 lx 文件的行都带 `// ut:` 标记；新代码放在 `*_ut.go` 文件里。

## 🚧 局限与路线

- 暂时不支持 Vision flow；QUIC 只能选拥塞控制，不能调窗口，见[配置](#-配置)。
- WARP 模式只支持 HTTP/3，HTTP/2 还没做。只对照 usque 和 Xray 的做法搭了本地模拟的 Cloudflare 边缘来测，还没对 Cloudflare 测过。据 [XTLS/BBS#50](https://github.com/XTLS/BBS/issues/50)，Cloudflare 能区分第三方 MASQUE 客户端和官方客户端，这个实现大概也一样。
- Linux、Windows 和 macOS 的构建带上游的全部功能，包括 naive 出站（macOS 要 13 及以上）；macOS 构建没有 USB/IP（需要 macOS 15）。自己手动编出的二进制要启动 naive 出站，需要把 `libcronet.so` 放在它旁边、`LD_LIBRARY_PATH` 里或 `/usr/lib` 下（`scripts/fetch-cronet.sh work linux amd64 .`）。
- 自动化测试跑在 Linux amd64 上，对接的是自己做 TLS 终结的 Xray。发布的 Linux 和 Android 构建也在真实的双服务器部署（前面是 Caddy）上跑通了。没测过：CDN、下行端点用 REALITY、经 detour 拨号、Windows 构建（命令行和 SFW）、真实 Mac 上的 macOS 包（CI 在 macOS runner 上做了安装、更新和回滚）。
- 只有客户端。sing-box-lx 没有 XHTTP 服务端。
- 面板的改动在 CI 里过了上游的 lint、类型检查和单元测试，还没在浏览器里对着运行中的内核试过。
- 质量测试、`ut_quality` 和 `ut_balance` 只有 CI 里的单元测试，还没在真实部署上用过；原生 SFW 不显示质量结果。一次质量测试对每个节点发 `samples` 次请求，节点多、间隔短时请求量会累积。`ut_balance` 分散的是协议，不是 IP 地址。`ut_reroute` 只有用替身客户端的单元测试；每次检查会开 `candidates` 条 QUIC 连接，持续几秒。
- `hachimi` 只有 CI 里的网络模拟（深缓冲、随机丢包、限速器、共享上限）和本机回环测试，还没在真实服务器上用过。还没有前向纠错。

## 🔀 上游与差异

用 [SagerNet/sing-box](https://github.com/SagerNet/sing-box) 在 `upstream.ref` 里的 tag 构建（撰写时为 `v1.15.0-alpha.17`），文件取自 [Leadaxe/sing-box-lx](https://github.com/Leadaxe/sing-box-lx) 在 `lx.ref` 里的那个提交。

| 方面 | sing-box | sing-box-lx | 本仓库 |
|---|---|---|---|
| XHTTP 客户端 | ❌ | ✅ | ✅ |
| VLESS encryption | ❌ | ✅ | ✅ |
| 下行走另一台服务器 | ❌ | ❌ | ✅ |
| HTTP/3 拥塞控制（BBR、Brutal） | ❌ | ❌ | ✅ |
| 走 MASQUE 连接 Cloudflare WARP | ❌ | ✅ | ✅ 仅 HTTP/3 |
| 质量测试、`ut_quality` 选节点、`ut_balance` 组 | ❌ | ❌ | ✅ |
| hysteria2 通路检查（`ut_reroute`） | ❌ | ❌ | ✅ |
| `hachimi`（换了感知延迟的拥塞控制的 Hysteria 2） | ❌ | ❌ | ✅ |
| 面板：右键测速、质量测试、测速地址、背景 | ❌ | ❌ | ✅ |
| sing-box-lx 的其他改动 | ❌ | ✅ | ❌ |

与两者的同步都是自动的，见[更新与维护](#-更新与维护)。

## 📚 文档地图

- [AGENTS.md](AGENTS.md)：给 AI 编码代理的命令、约定和注意事项。
- [docs/NOTES.zh-CN.md](docs/NOTES.zh-CN.md)：候选实现的调研、设计决策、测试记录和踩过的坑（中文）。

## 📄 许可

[GPL-3.0-or-later](LICENSE)。补丁修改的是 sing-box 和 sing-box-lx 的源码，它们用的是同一个许可证。
