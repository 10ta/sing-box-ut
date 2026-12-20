# 设计记录：sing-box 客户端去掉 xray-core（XHTTP 上下行分离 + VLESS encryption）

这份是调研、决策和踩坑的完整记录（原 README）。怎么用看 [README](../README.zh-CN.md)，给 AI 接手用的命令和约定看 [AGENTS.md](../AGENTS.md)。

## 背景
客户端现在是 sing-box（TUN）→ 本机 socks 127.0.0.1:1234 → xray-core（VLESS + XHTTP + vlessenc）。目标是做一个 sing-box 的定制构建，原生支持这条链路，从而去掉客户端上的 xray。要求：跟进 sing-box 最新 tag（含 alpha，因为上游是半年一个大版本）；用 GitHub Actions 自动产出 Linux `.deb` 和 Android `arm64-v8a` APK；失败时发 TG 通知，用户再手动处理。
**当前状态（2026-11-12）：构建流水线已写好，等 Actions 首跑。** download 补丁和整条"上游 tag + lx 文件 + 补丁"路线本地都验证过（含 H3）。`build` workflow 会出 Linux deb（amd64、arm64）、Windows exe（amd64、arm64）和 Android arm64-v8a APK，并发 prerelease。本地验证到的是：`prepare.sh`、vet 和单元测试、Linux 两个架构的二进制、deb 打包、6 个互通用例。workflow 本身、完整的 Windows 二进制、Android 这三样还没在任何地方跑过。

## 运行环境
- 服务端：Caddy 按 path 反代到 `h2c://127.0.0.1:6501` 的 xray inbound（vless + xhttp `mode:auto`，`security:none`，开了 decryption 和 xPadding 混淆），保持不变。xray 只能做服务端，sing-box 各个移植版本都只实现了客户端。
- 客户端：Debian 旁路由虚拟机上跑 sing-box；Android 端需要自己编 APK（官方 SFA 不带这些功能）；iOS 不做。
- 用户本地没有开发环境。计划用公开 GitHub 仓库（Actions 不限分钟数）加 Codespaces（处理补丁冲突）。

## 必须支持的客户端功能（来自用户的 xray 配置）
- VLESS `encryption`（mlkem768x25519plus），不需要 flow/Vision。
- XHTTP `mode: stream-up`，H2 + TLS，uTLS 指纹 `ios`，`minVersion` 1.3，alpn h2 / http/1.1。
- xPadding：`xPaddingBytes` 92-1254，`xPaddingObfsMode`，`xPaddingMethod: tokenish`，`xPaddingPlacement: queryInHeader`，自定义 `xPaddingKey`，`xPaddingHeader: X-Cache`。
- xmux：`maxConcurrency` 8-16，`cMaxReuseTimes` 0，`hMaxRequestTimes` 600-900，`hMaxReusableSecs` 1800-3000，`hKeepAlivePeriod` 30。
- **`downloadSettings`：下行走另一台服务器，有独立的 address、TLS、serverName 和 xhttp 参数。这项必须支持。**
- 丢弃：`finalmask.quicParams`、`finalmask.udp`、`testpre`、Vision。理由（2026-11-12 更正）：不是"只走 TCP/H2 所以不生效"。Xray 的 XHTTP 在 alpn 为 `h3` 时走 QUIC，`quicParams` 是生效的，还能穿过支持 QUIC 的 CDN。丢弃的真实原因是 lx 的 HTTP/3 传输把 `quic.Config` 写死了（没有拥塞控制和窗口的配置项），也没有 udp noise。H3 本身是支持的，已测。
- **Vision 的代价（2026-11-12 实测）**：Xray 26.11.9 里 `settings` 层的 `"flow": "xtls-rprx-vision"` 是生效的，不带 flow 的客户端会被拒（`rejected since the client flow is empty`）。所以服务端要改：去掉 `settings` 层的 `flow`，给 sing-box-ut 单独一个不带 `flow` 的 client，原有 xray 客户端的 client 项各自写 `flow`。这会影响这个 inbound 上的所有现有客户端，要一起改。用户已确认不要 Vision、接受这个代价。

## 候选实现调研结论
| 实现 | XHTTP | 下载走另一台服务器 | VLESS enc | 维护方式 |
|---|---|---|---|---|
| 上游 sing-box | 无 | — | 无 | — |
| Leadaxe/sing-box-lx（分支 `lx`） | 有，支持 queryInHeader 和 xmux | **不支持**（文档明确说明，代码忽略该字段） | 有，仅客户端 | 手动 merge `upstream/stable`；只跟稳定版；所有改动用 `lx:begin` 标记 |
| justinwoo280/sing-xhttp（Go 库） | 有 | 不支持（只能换 host/path，拨号和 TLS 共用） | 无 | v0.1.x |
| shtorm-7/sing-box-extended（分支 `extended`） | 有 | **支持**：`transport.download` 下可单独设 server、TLS、detour | 有 `encryption` 字段 | 改动分散在各处，不跟上游 tag rebase |

### 2026-11-11 更新：选 (b)，在 lx 上补 download
- **lx 新开了 `lx-1.15` 分支**，已合并上游 `testing`（v1.15.0-alpha.13 + 2 个提交），有预发布 tag `v1.15.0-lx.1-rc.1`。之前"lx 只跟稳定版"的结论过时了；`LX_BRANCH` 应改为 `lx-1.15`。
- lx 的 XHTTP 结构干净（`Client` 自带请求构造、meta/padding、xmux 池），补 download 只需要：下行端点再建一个 `Client`，下行 GET 用它构造并走它的连接池。净改动约 60 行（4 个 lx 文件）+ 3 个新文件，不引入任何新依赖。
- extended 方案的代价没变：要搬 `common/xray/*`、`common/congestion` 等一串包，而且它不跟上游 tag。所以不再考虑 (a)。
- lx 文件对上游 alpha.13 的依赖闭包（按包和导出符号核对过）：比原 `lx-files.txt` 多一项 **`common/lxtrace/`**（只需 `doc.go` 和 `*_stub.go`；`*_lx.go` 带 `with_lx_command` 标签且引用 lx 独有的 `adapter.GroupNow`，不要复制）。`transport/v2rayxhttp/conntest_lx.go` 引用了它。
- 上游文件的接缝改动和原来一致（`git diff v1.15.0-alpha.13 lx-1.15` 核对过，并实际编译验证）：`constant/v2ray.go`（加 `V2RayTransportTypeXHTTP`，原方案放在 overlay 里）、`option/v2ray_transport.go`、`option/vless.go`、`transport/v2ray/transport.go`、`protocol/vless/outbound.go`。lx 在 `protocol/vless/outbound.go` 里另有一行 `DialedThroughDetour: tls.DialedThroughDetour(...)`，上游没有这个函数，接缝里不能带。
- lx 的 `go.mod` 用本地路径 replace 了三个子模块（`submodules/sing-tun`、`wireguard-go`、`utls`），直接编 lx 必须先 `git submodule update --init`。复制到上游的那些文件不依赖这三个 fork（已编译验证）。

#### download 的行为（对照 Xray `splithttp/dialer.go`）
- 配置：`transport.download`，字段为 `server`、`server_port`、`tls`，加上一整套 xhttp 选项（`host`、`path`、`headers`、`x_padding_*`、`xmux` 等）。和 Xray 一样**不从上行继承任何 xhttp 参数**，下行要的都得写全。
- 下行 GET 用 download 的地址、TLS、Host、path、padding 和它自己的 xmux 池；session id 与上行共用；拨号用 outbound 自己的 dialer（detour、bind 等照常生效）。
- `mode`：`stream-one` 不能配 download（报错）；`auto` 在有 download 时解析为 `packet-up`，REALITY 下为 `stream-up`。`download.mode` 留空，取上行的。
- 连接池：conn 关闭/失败时上下行两个池的占用一起释放（幂等）；下行 body 读失败记在下行连接的熔断器上，首次读成功两边都记成功。
- xray `downloadSettings` → 这里的对应：`address/port` → `server/server_port`；`security/tlsSettings` → `tls`；`xhttpSettings.*` → 同名 snake_case 字段。

#### 验证（2026-11-11 实测）
| 项目 | 结果 | 环境 |
|---|---|---|
| lx `lx-1.15`（`20723b7`）+ 补丁：`go vet`、`go test -race ./option/ ./transport/v2rayxhttp/` | 通过 | Go 1.26.6 |
| 新增测试 `TestDownload*`（分流、拒绝非法配置、无 download 时行为不变、下行端点拒绝连接 / 返回 400）`-count=30 -race` | 通过 | 同上 |
| 同一棵树编出的客户端对 Xray 26.11.9 互通，4 个用例 | 通过 | 同上 |
| 上游 `v1.15.0-alpha.13` + 复制的 lx 文件 + 5 处接缝 + 补丁，编出的客户端跑同样 4 个用例 | 通过 | 同上，构建标签去掉了 `with_openvpn,with_openconnect` |
| `sing-box schema`、`sing-box format` 对递归的 download 选项类型 | 正常 | 同上 |

- 互通用例是 `stream-up` / `packet-up` × `plain` / `full` / `h3`（`h3` 是 2026-11-12 加的：`full` 改走 HTTP/3，下行经 UDP 转发，同样通过）。服务端 `clients` 里并排放了一个要求 Vision 的 client 和一个不带 flow 的 client。`full` 对应真实部署的功能集：TLS 1.3 + H2 + uTLS `ios` + vlessenc（mlkem768x25519plus）+ xPadding 混淆（tokenish、queryInHeader、自定义 key 和 header）+ xmux + download。
- 互通的"下行服务器"是 `tcp_tap.py`：监听 6502，转发到 Xray 的 6501，并记录每条连接的首行。`plain` 下断言只见到 `GET /ut/…`；`full` 下 TLS 看不到请求行，只断言有连接走了下行地址。
- 没有覆盖：下行用 REALITY、经 detour 拨号、真实的两台服务器（Caddy → h2c → xray）、Android。
- 本地能编译靠的是变通办法（见"踩过的坑"），CI 上不需要。

### 历史记录：extended 方案需要的东西（已不采用）
要用 extended 的 XHTTP，需要的东西：
- 目录 `transport/v2rayxhttp/`（约 2.2k 行）。
- 上游没有、它自带的包：`common/xray/{,buf,net,pipe,signal/done,utils,uuid}`、`common/congestion`、`common/kmutex`、`common/force_close`。
- 选项类型写在它改过的 `option/v2ray_transport.go` 里：`V2RayXHTTPBaseOptions`、`V2RayXHTTPOptions`、`V2RayXHTTPDownloadOptions`、`V2RayXHTTPXmuxOptions`，以及 Placement 常量。这些需要搬到 overlay 文件里。
- 它的 `transport/v2ray/transport.go` 也有改动。

还没评估过的：extended 的 congestion 和 xray 包还会再引入多少依赖；它的 vlessenc 是否和 lx 的实现等价。

## 历史记录：最初的 init.sh 方案（文件已丢失，2026-11-12 重建为 scripts/，见文末）
- `init.sh` 子命令：
  - `scaffold`：默认命令，生成仓库骨架。
  - `check`：对比上游最新 tag 和 lx 提交与 `state.json`，输出 `changed` 和 `seams_changed`。
  - `prepare [TAG]`：浅克隆上游 → 复制 `lx-files.txt` 列出的文件 → 复制 `overlay/` → 提交为 "xenc base" → `git apply patches/*`。
  - `build`：`DEFAULT_BUILD_TAGS_OTHERS` 加 `with_xhttp`，`CGO_ENABLED=0`，`-mod=mod`。
  - `deb`：使用上游 `.fpm_systemd`，版本号形如 `1.15.0~alpha.13+xenc.<lx7>`。
  - `export`：把相对 xenc base 的全部改动写成一个补丁，lx 文件的修正也包含在内。
  - `save-state`。
  - `keystore`：生成到 `.secrets/`，已加入 gitignore。
  - 退出码：10 拉取失败，11 lx 文件缺失，12 补丁失败，13 编译失败，14 打包失败。
- 仓库结构：`lx-files.txt`、`overlay/`（`constant/v2ray_xenc.go`；`cmd/internal/build_libbox/xenc_tags.go`，用 init() 追加 `with_xhttp`，利用文件名排序晚于 main.go 执行）、`patches/0001-xenc-seams.patch`、`state.json`、`sfa-patches/`、`test/`。
- 补丁只改 4 个上游文件：
  - `option/v2ray_transport.go`：加 xhttp 分支和 enum。
  - `option/vless.go`：加 `Encryption` 字段。
  - `transport/v2ray/transport.go`：switch 的 default 分支改为查 lx 的 registry。
  - `protocol/vless/outbound.go`：接入 encryption 的 Init 和 `wrapEncryption`。
- 从 lx 复制的文件：`transport/v2rayxhttp/`、`transport/v2ray/registry.go`、`include/v2rayxhttp.go`、`option/v2ray_xhttp*.go`、`common/badh2/`、`common/tls/std_config_quic_lx.go`、`protocol/vless/encryption/`（排除 `lx_vision*`）、`protocol/vless/lx_encryption.go`。
- 如果改用 extended，`init.sh` 的整体结构可以保留，需要改的是：`LX_REPO`/`LX_BRANCH`、`lx-files.txt`、overlay 中的选项文件，以及补丁。

## 关键决策
- **用补丁文件模式，不 fork。** 上游自带 `.github/workflows`，rebase 时 `GITHUB_TOKEN` 推不了改动 workflow 的提交；换成 PAT 又会触发上游那一堆 workflow。
- **lx 的文件每次原样复制，只手工维护补丁**：lx 更新能自动跟上。
- **新增文件一律放 overlay**，例如 tag 和常量，避免改动上游文件中频繁变化的行（`DEFAULT_BUILD_TAGS*`、libbox 的 `sharedTags` 那一行）。
- **公开仓库**：Actions 不限分钟。60 天无提交会停用定时任务，用每次提交 `state.json` 解决。
- **Android App 版本不单独跟踪**：上游每个 tag 用 `clients/android` 子模块固定了配套的 SFA 提交。

## 踩过的坑
- **推荐任何实现之前，先对照用户配置逐个字段核对是否支持。** 这次就是只看了功能列表，漏掉了 `downloadSettings`。
- Vision 在 XHTTP 上只有开了 vlessenc 才能用，而且只剩 padding 作用；用户已决定不用。
- lx 的 README 里说"每周自动 rebase"已经过时，它现在手动 merge：`lx` 分支跟稳定版，`lx-1.15` 分支跟 `testing`（alpha）。
- 代理环境里 proxy.golang.org、golang.org、go.dev 都访问不了。变通办法（2026-11-11 用过，能编能测）：Go 工具链用 `pip install go-bin==1.26.6`；`GOPROXY=direct GOSUMDB=off GOFLAGS=-mod=mod`；在**临时副本**的 `go.mod` 里把非 GitHub 模块 replace 到 GitHub 镜像（`golang.org/x/*` → `github.com/golang/*`、`google.golang.org/grpc` → `github.com/grpc/grpc-go` 等）；`go.mod` 里钉的 `sagernet/sing`、`sing-tun` 提交不在任何分支上，要 `git fetch origin '+refs/pull/*:refs/pull/*'` 后用本地路径 replace；`sing-openvpn`、`sing-openconnect` 钉的提交取不到，去掉这两个构建标签。这些改动只留在临时副本里，不进补丁。
- Xray 的服务端默认值会随版本变：26.11.9 的 freedom 出站默认拦截回环地址（要加 `finalRules` 放行），服务端 `xPaddingBytes` 默认 100-1000，客户端范围超出就回 400。所以互通里 Xray 版本是钉死的。
- `curl --socks5-hostname` 在环境变量 `NO_PROXY` 含 `127.0.0.1` 时会直接绕过代理，测试会假通过。互通脚本里用 `--noproxy ''` 关掉。
- `build_libbox` 要求 Java 版本恰好是 openjdk 17；它只会把 aar 复制到 `../sing-box-for-android/app/libs`，需要手动复制到 `clients/android/app/libs`。
- deb 的包名就是 `sing-box`，会替换官方包；如果配置了官方 apt 源会被覆盖回去，需要 `apt-mark hold`。

## 待办
1. 推送后看 `build` workflow 的首次运行，按日志修，Android 优先。
2. 在真实的两台服务器（Caddy → h2c → xray）上实测 H2 和 H3。
3. 配 Secrets：APK 签名 keystore、TG 通知。
4. 以后可做：Android 改 applicationId 以便和官方 SFA 共存；下行端点的日志加标签区分上下行。

## 2026-11-12 更新：构建流水线
- 原来的 `init.sh`、`lx-files.txt`、overlay、接缝补丁都没进过仓库，已经丢了。这次重建为 `scripts/prepare.sh` + `lx-files.txt` + `overlay/` + `patches/0001-upstream-seams.patch`，结构和原方案一致。
- **lx 改为钉死提交（`lx.ref`），不跟分支。** 原因：`lx-1.15` 在 `20723b7` 之后给 XHTTP 加了对 `common/lxdatagram` 和 `adapter.OutboundTypeFromContext` 的依赖（lx 专有），直接跟分支当天就编不过。换提交要人工确认依赖闭包并跑互通。
- `lx-files.txt` 比原方案多两项：`common/lxtrace` 的 stub，和 `common/tls/utls_client_std_lx.go`。后者不带的话，H3 + `utls` 的配置会报 `unsupported usage for uTLS`，lx 自己的三个测试也会失败。带上之后，复制过来的 lx 测试在上游树上全部通过。
- deb 不用 fpm（ruby 依赖，且本地没法测），改用 `dpkg-deb`，文件清单从上游的 `.fpm_systemd` 解析，所以跟着上游走。包名仍是 `sing-box`，版本 `1.15.0~alpha.13+ut`：比同 tag 的官方包新，比下一个 alpha 旧。
- Linux 和 Windows 都用 `DEFAULT_BUILD_TAGS_OTHERS` + `with_xhttp`，纯 Go（`CGO_ENABLED=0`），所以没有 naive 出站。上游的 musl + cronet 构建太重，没有照搬。
- Android：只编 arm64 的 libbox，`with_xhttp` 通过 overlay 里的 `ut_tags.go` 追加；用上游 tag 钉住的 SFA 提交；`assembleOtherRelease` 后取 arm64-v8a 的 APK。没配签名 secrets 时用一次性密钥，文件名带 `-UNSIGNED-KEY`。applicationId 没改，和官方 SFA 不能共存。
- 版本号：二进制是 `<tag>-ut`；libbox 的版本来自 `git describe`，是上游原版本号，所以 `prepare.sh` 只暂存不提交。
- 定时任务每天一次，只在"上游最新 tag 还没有对应 release"时构建。推送改到构建输入时也会构建并覆盖同名 release 的文件。
- **Android 客户端版本（2026-11-12，Actions 实测）**：上游 tag 里 `clients/android` 钉的提交只对稳定版有效。alpha tag 钉的是旧客户端（alpha.13 钉的是 `Bump version 1.14.4`），没有实现新 libbox 接口，Kotlin 编译报 `does not implement abstract members`。上游自己编 alpha 时用的是客户端的 `dev` 分支。`dev` 上每个 sing-box 版本有一个 `Bump version <版本>` 提交，`scripts/android-client.sh` 就取这个提交，找不到才退回钉住的提交。
- 客户端仓库自带上游的 `app/release.keystore`，要先删掉再放我们的，否则 `keytool` 报密码错误。
- **naive 出站（2026-11-13）**：用户的配置里有 naive 出站，最初的构建用的是不含 naive 的标签集，启动直接 FATAL。改为上游的 purego 方案：Linux 用 `DEFAULT_BUILD_TAGS` + `with_purego`，Windows 用 `DEFAULT_BUILD_TAGS_WINDOWS`，仍然是纯 Go（`CGO_ENABLED=0`），运行时加载预编译的 `libcronet.so` / `libcronet.dll`（取自 cronet-go 仓库，版本由上游的 `.github/CRONET_GO_VERSION` 决定）。查找顺序：可执行文件所在目录、`LD_LIBRARY_PATH`、`/usr/local/lib`、`/usr/lib`。deb 装到 `/usr/lib/libcronet.so`。没有照搬上游官方 deb 用的 musl + 静态链接 cronet，那个要 Chromium 工具链。上面"不含 naive"的说法作废。
- **实测结果（2026-11-13，用户）**：Actions 上 deb、exe、APK 都出来了。Linux 和 Android 客户端在真实的双服务器部署（Caddy → h2c → xray）上调通。Windows 待测。
- **`download` 里不能写 `uuid` / `encryption`**：用户照 xray 的 `downloadSettings` 写了，启动报 `unknown field "uuid"`。原因是一条连接只有一次 VLESS 握手，上下行两半在服务端同一个 inbound 按 session id 拼起来；xray 的 `downloadSettings` 是传输层配置，里面的 `id`、`encryption`、`flow` 本来就被忽略。README 里补了说明。
- release 多了 Linux 的 `tar.gz`（二进制 + `libcronet.so` + LICENSE）。TG 通知改为每次构建都发，成功失败都发，定时检查没有新 tag 时不发；消息用 HTML 格式（版本号里的 `.` 和 `-` 在 Telegram 的 Markdown 里要逐个转义，HTML 不用）。

## 2026-11-13 更新：每日自动更新
- 目标是"上游和 lx 更新时合并要省事"。方案和用户一起定的：上游和 lx 都钉住（`upstream.ref`、`lx.ref`），每天先试上游新 tag，再试 lx 新提交，通过全部核心检查才晋升到 main 并发布；同一个 tag 的再次构建发 `-ut.2`、`-ut.3`。Android 不卡晋升，最新 release 缺 APK 时每天补编。
- **自动补缺不做（实测否决）**：用 lx 最新提交模拟"缺什么就从 lx 补只存在于 lx 的文件"：`common/lxdatagram` → `adapter/carrier_lx.go`、`option/lx.go` → `option/lx.go` 需要上游 `option.Options` 里的 `LX` 字段（lx 改了上游原文件）。补文件补不出来。正确修法是给不要的 lx 功能写桩。
- **没有推真实的 `next` 分支**：最初定的是"试验分支叫 next"。实现时改成在同一次运行里用 main 的脚本加新的钉值去构建，通过后由 `promote` 直接往 main 提交钉值文件。原因：用 `GITHUB_TOKEN` 推送一个分支时，如果推送范围里有改动 workflow 文件的提交，GitHub 可能拒绝（`GITHUB_TOKEN` 拿不到 `workflows` 权限），这个行为我没法事先验证；另外少一个会被并发推送弄乱的分支。效果和原方案一致：失败不碰 main。
- 判断"复制的文件变没变"用 `scripts/lx-diff.sh`：只拉提交和树（不拉文件内容），用同一套 `lx-files.txt` 规则选出两边的文件，比较对象 id。对真实历史验证过：钉住提交对 lx 最新提交是 changed（5 个文件，列出 SPEC 151 那个提交），对中间一个无关提交是 unchanged，耗时约 1 秒。
- 失败交接：每个变化一个 `auto-update` issue，附失败 job 的错误行和失败那一步结束前 60 行日志。issue 里记录尝试时的 main 提交；main 没变就不重试，修复推上 main 或关闭 issue 就会重试，通过后自动关闭。用真实的 Android 失败日志验证过摘录能抓到 Kotlin 的 `e:` 行和 Gradle 的 "What went wrong"。
- 预期：上线后第一次运行会在 lx 那一步失败（SPEC 151），然后用桩修。
- **发布文件命名（2026-11-14）**：统一为 `sing-box_<版本>_<系统>_<架构>.<扩展名>`。用下划线是因为版本号里有横杠，只有下划线分隔字段才能无歧义拆分；也是 Debian 对 .deb 文件名的约定，和官方 .deb 同形，用户的 `upsing.sh` 不用为 ut 改。压缩包里都是一个同名目录；APK 改为 `…_android_arm64.apk`，一次性签名的加 `_throwaway-key`。

## 2026-11-15：第一次自动更新失败与修复
- 每日更新按设计工作：试 lx `797433f`，失败，main 未动，开了 issue #1，发了 TG。
- 失败原因：lx 改了 `conn.go` 里我们补丁上下文的那一行（`connCtx` 加了 `sniffGuardRequestContext`），`0002` 打不上；同时 lx 的 XHTTP 开始调用 lx.sniff_guard（`common/lxsniffguard`、`common/lxdatagram`、`adapter` 的 carrier 函数），这些都依赖 lx 自己的 `lx` 配置段。
- 修法：给这几个 lx 专有 API 写桩（`overlay/` 下），一律返回 nil 或原样透传。lx 自己就把 nil 的 guard、node、attempt 当作"功能关闭"，所以行为等同于 lx 不开 sniff_guard。`sniff_guard_lx_test.go` 需要真实实现，在 `lx-files.txt` 里排除。`0002` 只是上下文跟着 lx 变了，改动行不变。
- 验证：vet、`-race` 单元测试、6 个互通用例（含经过桩的 H3）、naive 启动、Windows/Android 交叉编译。整树和从仓库重新 prepare 的结果逐字节一致。
- 顺带发现：lx 自带的 `TestHTTP1PacketUp` 在多个包并行加 `-race` 时偶发失败（检查连接复用，对时序敏感），单独跑 40 次、整包跑 6 次都通过，旧钉住版本同样。CI 的测试改为失败后重跑一次。
- issue 里每个 job 都写着"日志不可用"：`report-issue.sh` 取 job 日志失败，原因被丢掉了，不确定是日志尚未就绪还是权限。现在会重试 4 次（间隔 15 秒）、写明失败的步骤名（这个不需要日志），取不到时把错误原文写进 issue。

## 2026-11-20：quic_params（HTTP/3 拥塞控制）与 hy2tcp 讨论
- **目标**：上行经 CDN 走 H3 时吃到 Brutal。Brutal 是发送方拥塞控制，客户端单方面装上就生效，服务端（Xray）和 CDN 回源不用动。下行若直连挂了 brutal-cn 的 VPS（TCP/H2），下行吃内核 TCP Brutal；下行也走 CDN 则是 CDN 边缘的拥塞控制，吃不到。
- **实现**：照 sing-quic 的 Hysteria 2 客户端，QUIC 连上后 `quicConn.SetCongestionControl(...)`，用上游已有的 `sing-quic/hysteria/congestion`（Brutal）和 `congestion_meta2`（BBR），零新依赖。fork 里的 `SetCongestionControl` 带锁，可在 dial 后从别的 goroutine 调。
- **配置**：`transport.quic_params`：`congestion`（空 / `bbr` / `brutal`，兼容 Xray 的 `force-brutal`）、`up_mbps`、`bbr_profile`、`brutal_debug`。不写 = 原来的 quic-go 默认（Xray 不写默认 bbr，这里不跟，避免改变现有行为）。非 H3 时警告并忽略；值写错启动报错。`download` 里也能写，不继承。
- **补丁成本**：新增 `0003-xhttp-quic-params.patch`，只碰 3 个 lx 文件共 14 行（选项字段、`client.go` 解析调用、`http3.go` 加 `newHTTP3TransportUT` 并在 dial 后装控制器）。`newHTTP3Transport` 保留原签名转调，lx 自己的 3 处测试调用不用改。逻辑全在 overlay（`quic_params*_ut.go`）。
- **坑**：Brutal 窗口 = 速率 × RTT × 2。本机回环 RTT≈0 时窗口小于一个包，每个包都等延迟 ACK：2 MB@8 Mbps 用了 39 s。单测前面加了 20 ms 单向延迟的 UDP 中继后稳定在 2.18 s（BBR 0.3 s，默认 0.5–2 s 不等）。互通用例用 `up_mbps: 1000`。真实网络不受影响，Hysteria 2 本身也一样。
- **验证（本地）**：vet（linux / windows / android）、`-race` 单测（含新的解析表驱动测试和 H3 限速测试）、`sing-box check` 通过、坏配置报错、H2 下警告。新增互通用例 `stream-up:brutal`（上行 Brutal + `brutal_debug`、下行 BBR，断言日志有 `[brutal]`），**本地没跑**：拿不到 Xray 二进制，交给 CI。
- **hy2tcp（hy2 over 伪 TCP，mimic 那种）结论：暂不做。** 用户的论点成立：流量既不像 AnyTLS（没有 TLS 握手可指纹），又避开 UDP QoS，hy2 的 Brutal 双向都在。但这正是现在 hy2 + mimic 已经拿到的；问题只是伪 TCP 层放在哪。放进 sing-box 用户态 = udp2raw/phantun 路线：要 root（raw socket 或 TUN）+ 压内核 RST，只能跑在 Linux；Android 非 root 的 VpnService 发不了原始 TCP 段，Windows 原生 raw socket 不能发 TCP。能跑的平台 mimic 已覆盖且更快（内核 eBPF）。兼容 mimic 对端要复刻无规范的握手/seq/窗口探测；mimic 是 GPL-2.0-only，代码不能进 GPL-3.0 的 sing-box。唯一值得做的场景：某台 Linux 跑不了 mimic（内核 < 6.1、没 BTF/DKMS，如部分 OpenWrt）。
- **示例改版（2026-11-20，用户要求）**：完整示例是手册，所有能生效的字段都写出来，`//` 注释极简地写默认值、约束、和 Xray 的差别；当前取值下不生效的（别的模式才用的、互斥的）以注释行列出。另给最小示例（能连上示例服务端的最少字段）。Xray 有而这里没有的设置只放在"没有对应项"表里。README 不再为单个功能另开长段落。示例文件改为 `.jsonc`（sing-box 接受 `//` 注释）；`test/check-examples.py` 核对两份 README 与示例文件一致并跑 `sing-box check`，接进 CI 的 interop job。

## 2026-11-26：masque-client 的 WARP 模式，quic_params 共享
- **目标**：WARP / Zero Trust 走 MASQUE，在 sing-box 里替代 Xray 的 `masque` 出站（`masqueSettings.warp`），用户的 Zero Trust 在 Xray 上已经跑通（XTLS/BBS#50 的方案）。上行要能用 Brutal。
- **为什么不搬 lx**：lx 有完整的 `masque` 出站（`profile: cloudflare`，h3/h2 都有），但它基于上游 1.14，目录 `transport/masque`、`protocol/masque` 和上游 1.15 新加的 masque 实现重名；本体约 3400 行（自带约 960 行 connect-ip），还依赖 `lxmtu`、`lxtrace`、`lxsniffguard`、`lxdatagram` 约 4600 行。搬过来要整体改名、适配 1.15 接口，每次跟进都可能冲突。改为在上游 `masque-client` 上加开关：补丁 `0004` 只碰 5 个上游文件共 21 行，逻辑都在 overlay。
- **Cloudflare 和 RFC 9484 的差别**（照 usque、Xray 源码，未用真实边缘核对）：`:protocol` 是 `cf-connect-ip`；双方 SETTINGS 带草案的 `0x276`，Cloudflare 不发 H3_DATAGRAM（`0x33`），quic-go 因此不把 datagram 分给流，要直接读 QUIC 连接；QUIC 连接 ID 要 20 字节，否则偶发 PROTOCOL_VIOLATION；地址在注册时给定，不发 ADDRESS_REQUEST；mTLS 用自签证书（Cloudflare 只认登记过的公钥），服务端证书只按 `endpoint_pub_key` 钉死。
- **和用户定下的配置规则**：`quic_params` 是共享的选项结构（XHTTP、masque-client 共用 `common/quicparams`），放在端点顶层；不配 `warp` 时 masque-client 与上游完全一致；`warp` + `version` 3 走 WARP；`warp` + 其他版本在加载时报错（不是静默无效），`disable_version_fallback` 强制开启。`server_name` 留空不发 SNI（对应 Xray 的 `serverName: ""`）。User-Agent 默认不发（usque 的做法；Xray 默认发 Chrome UA），可用 `headers` 设。这些规则写进了完整示例的注释、README 的规则表和"没有对应项"表。
- **TLS 的一个细节**：钉公钥用上游的 `certificate_public_key_sha256`，它会关掉 CA 校验并在 `VerifyPeerCertificate` 里比对。但 `disable_sni` 不带 `insecure` 时会另加一次主机名 + CA 校验，Cloudflare 的证书过不了，所以 WARP 模式内部同时置 `insecure`（只去掉 CA 校验，钉死照常生效）。
- **测试**：本地搭了一个模拟边缘（quic-go http3 服务端，只发 `0x276`、要求客户端证书），端到端验证 mTLS、钉死、`cf-connect-ip`、双向草案 datagram、静态地址、不发 capsule、不发 UA。变异检查：去掉草案 datagram、协议名或 `0x276` 任意一项，测试都会失败。坑：quic-go 服务端只要客户端声明 H3_DATAGRAM 就自己起 datagram 读取循环，模拟边缘直接读 QUIC 连接会和它抢包，所以模拟边缘改为从请求流收发。
- **本地验证**：vet（linux / windows / android / 不带 `with_quic`）、`-race` 单测、`check-examples.py`（四份示例）、全部 7 个互通用例。`stream-up:brutal` 是第一次在本地跑通（这次 GitHub release 能下载 Xray）。
- **待办**：在真实 Zero Trust 上实测（用户）；需要的话再做 h2（`version` 2）：Cloudflare 的 h2 握手也不标准（usque 发 `cf-connect-proto: cf-connect-ip` 头和 `pq-enabled: false`），lx 的 `transport/masque/client_h2.go` 可参考。

## 2026-11-27：APK 编译失败（客户端 dev 分支被重写）
- 现象：ut.6 的 Build APK 失败，Kotlin 报 `ProxyService` / `VPNService` 没实现 `createAutoRedirect`、`usePlatformAutoRedirect`。libbox（Go）那步是过的，和 WARP 补丁无关。
- 原因：上游发 alpha.14 时重写了 sing-box-for-android 的 dev 分支，之前每个 alpha 的 `Bump version` 提交都没了；`android-client.sh` 在 dev 上找不到 `Bump version 1.15.0-alpha.13`，静默退回 tag 钉的 1.14.4 客户端。
- 修法：新增 `android-client.ref`，记"版本 → 客户端提交"，按完整 SHA 拉取（被 force push 掉的提交 GitHub 仍然能按 SHA 取到，本地验证过 `07376b1`）。顺序：ref 文件 → dev 上的 `Bump version` → 仅正式版退回钉住的提交；alpha 两者都没有就当场报错，不再拖到 Kotlin 编译才失败。SHA 从最后一次出了 APK 的构建日志里拿（`Fetch the Android client` 这一步）。
- 另：sing-box alpha.14 已发布，`0001` 打不上（`protocol/vless/outbound.go` 变了），并带来 quic-go 0.66、Go 1.27，要单独适配；预计每日更新会为它开 issue。

## 2026-11-27：升级到 alpha.14（issue #2），以及更新失败的分类
- **issue #2 本身**：六个 job 都停在 Prepare source；issue 里每个 job 只有"日志不可用：响应含终端转义序列"。新版 gh 不肯输出带转义序列的响应，而 job 日志总是带的。改为 curl 取日志，并清掉所有控制字符。
- **这次的三个原因**：① `0001` 里 lx 加的 `tlsConfig != nil` 保护，alpha.14 自己也加了（写法不同，三方合并也解决不了，手工删掉这一段）；② alpha.14 重写了 HTTP/3 客户端（连接池、`dialOffer`），还新增了"服务端没宣告 Extended CONNECT 就拒绝隧道"的检查，Cloudflare 不宣告它，所以 `0004` 重做，并加了 `SkipExtendedConnectCheck`；③ 测试二进制链接 `service/oomkiller` 后需要 `-checklinkname=0`，CI 的测试步骤原来没带，会在链接时失败。lx `4f13ce0` 不用动。
- **问题类型（issue 里的"问题类型"一节按这张表自动判断）**：

| 类型 | 典型表现 | 处理 |
|---|---|---|
| 补丁冲突 | Prepare source：`patch does not apply`、`PATCH CONFLICT` | 只是上下文移动时 prepare 会自动三方合并（警告，不失败）；真冲突时在新版本上重做补丁，更新 `patches/BASE` |
| lx 文件清单不匹配 | `lx-files.txt does not fit` | 调整清单；缺 lx 专有符号写桩 |
| 编译失败 | `file.go:行:列:`、`undefined`、参数个数不对 | 上游或 lx 改了 API，改 overlay 或补丁 |
| 链接失败 | `invalid reference to`、`link:` | 工具链 / 链接参数，测试和构建都带 `release/LDFLAGS` |
| 单元测试失败 | `--- FAIL` | 行为变化，单独跑失败的测试 |
| 互通测试失败 | interop 步骤失败 | 和钉住的 Xray 不兼容 |
| 示例检查失败 | `check-examples.py` 的 `FAIL:` | 示例、两份 README、`sing-box check` 对齐 |
| Android 构建失败 | Kotlin `does not implement abstract members` | 客户端和 libbox 不配，看 `android-client.ref` |
| 网络或外部服务 | 解析失败、连接重置、5xx、限流 | 先重跑 |

- **以后怎么避免**：`patches/BASE` 记下补丁生成时的上游 tag 和 lx 提交，`prepare.sh` 在补丁打不上时把这两个版本的对象取进来，用 `git apply --3way` 重试。上下文漂移（最常见的失败）就不会再卡住每日更新，只留一条重新生成补丁的警告。用本地假上游测过：`0001` 和最后一个补丁的上下文漂移都能合并（最后一个补丁合并后 `git diff` 仍只显示它）；重叠修改照常失败并列出文件。上游自己用另一种写法实现了同一处改动（这次的 ①）、上游 API 变化（②）仍要人来改，能做的是让 issue 一眼看出是哪一类。

## 2026-12-07：升级到 alpha.17（issue #3、#4）
- **原因**：alpha.16 起上游给 QUIC 拨号加了 `codec quic.PacketCodec` 参数（`qtls.DialEarly(ctx, conn, tls, quic, codec)`，ECH 的各个 Dial 也一样），HTTP/3 客户端里那一行变成 `…, c.quicConfig, nil)`。`0004` 正好替换这一行，三方合并只能报冲突。
- **改动**：`0004` 的上下文跟上新写法；`overlay/transport/http/client_h3_ut.go` 里的 `qtls.DialEarly` 补上 `nil`（和上游一样不用 codec；WARP 自建 `quic.Transport` 的那条路径不受影响）。`patches/BASE` 的上游改成 alpha.17。`0001` 碰到的五个上游文件在 alpha.14→17 之间没变，lx 也没变，`0002`、`0003` 不用动。Go 仍是 1.27.4。
- Android 客户端的 dev 分支又被重写了（alpha.14–16 的 `Bump version` 提交都没了），alpha.17 的 `c9ca21f` 已记进 `android-client.ref`。
- **之后在这台机器上不再编译、不再跑测试**（机器太弱：构建把 1.1 GB 的 /tmp 塞满）。在本地打补丁、vet 和单元测试（含 WARP 端到端）在 /tmp 满之前已经通过；构建、互通测试、示例检查、APK 都交给 CI。

## 2026-12-10：发布里加上 SFW（上游的 Windows 图形客户端）
- **需求**：release 里除了命令行 zip，再带上上游的 SFW 安装包，内核换成我们的。
- **上游怎么编**：SFW 是子模块 `clients/desktop`（SagerNet/sing-box-for-desktop：Electron + Rust 模块 + 后台服务 boxdd）。`pnpm package:win` 在 `clients/desktop` 的 `../..`（也就是 sing-box 源码树）里跑 `go run ./cmd/internal/build_boxdd`，标签读 `release/DEFAULT_BUILD_TAGS_WINDOWS`。所以把我们准备好的树放进去编，服务就带上我们的补丁；只需在那个标签文件末尾加 `with_xhttp`。
- **客户端版本**：和 Android 一样，tag 钉的提交只适用于稳定版（alpha.17 钉的是 `Bump version 1.14.8`），alpha 要用 dev 分支上的 `Bump version <版本>`（alpha.17 是 `b4cfebe`，它的 version.json 写着 1.15.0-alpha.17 和 go1.27.4）。新增 `scripts/desktop-client.sh` 和 `desktop-client.ref`，规则照抄 `android-client.sh`。
- **签名**：客户端不签名就不打包。服务端（`experimental/boxdd/authenticode_windows.go`）接受不受信任的签名者，条件是自签名、在有效期内、带代码签名用途，并要求应用、服务、更新安装包是同一个签名者。所以每次运行生成一次性自签名证书就能用；想让各版本签名者一致，用 `scripts/make-windows-cert.sh` 生成证书放进 secrets。副作用（正好是想要的）：应用内更新提供的官方安装包签名者不同，会被拒，不会被官方版覆盖。
- **CI 结构**：`windows-client-source` 在 Linux 上跑 `prepare.sh`（要 bash 和 python3）和 `desktop-client.sh`，把整棵树连 `.git` 打成 tar 包（版本号来自 git）；`windows-client` 在 windows-latest 上照上游 `build_windows_client` 编 x64、arm64。不阻塞发布，失败不补编，`apk` 模式不跑。文件名 `SFW_<版本>_windows_<架构>.exe`：字段格式不变，换个产品名，免得和命令行版混淆。
- **未验证**：Windows 任务本身（第一次 CI 运行才知道）和安装包在真机上的表现。应用和服务的版本号是上游的（`1.15.0-alpha.17`），不是 `-ut.N`。

## 2026-12-10：面板改用上游 sing-box-dashboard，以补丁形式加功能
- **需求**：原来用 zashboard 的 fork（上游已归档，靠 clash_api）。改用 `services[].api.dashboard`（上游 SagerNet/sing-box-dashboard，React，通过 gRPC-web 连内核 daemon），从 zashboard 搬四个功能，按优先级：右键节点直接测速、右键组空白处整组递归测速；背景图片、卡片透明度、背景模糊和遮罩；测速地址可在面板里设置（默认 `https://cp.cloudflare.com`）；左键组空白处展开 / 收起。
- **补丁还是另开 fork（和用户一起定的：补丁）**：fork 加定时 merge 合并能力更强，但会多一条流水线，还得自己判断哪个面板提交对应哪个内核。补丁沿用内核的路线和发布流程；第 3 条本来就要改内核，放在一个仓库里两边能同步；SFW 也能用同一个补丁。约定照搬内核：逻辑放 `dashboard/overlay/src/ut/` 的新文件，上游文件只留接缝，加的行标 `// ut:`。
- **面板版本**：面板的 proto 必须和内核一致。gh-pages 还是 10 月 main 的 `3e4bf08`；alpha.17 的桌面客户端 `b4cfebe` 把子模块钉在 dev 的 `ed54661`。所以面板提交 = `desktop-client.sh` 选中的那个客户端提交里的子模块，不另设 pin，跟着 sing-box tag 一起动。代价：两个内核版本之间的面板修复不会单独跟进。
- **测速地址写死在内核里**：`common/urltest/urltest.go` 里 link 为空就用 gstatic；`URLTestRequest` 只有 `outboundTag`。要改内核（`0005`）。没有给 proto 加字段：那样补丁里得带重新生成的 `started_service.pb.go`（描述符二进制），上游每改一次 proto 都会冲突，3-way 也合并不了。改为请求头 `X-UT-URLTest-URL`，内核从 gRPC metadata 读，和上游读 `accept-language` 的做法（`daemon/locale.go`）一样。CORS 白名单加上这个头。官方内核忽略这个头；跨域连官方内核时预检会拒绝，测速失败（同源不受影响）。
- **urltest 组（用户选择：用自己的 url）**：它根据测速结果自动选节点，结果必须和它自己的定时检测一致，所以面板地址只用于单个节点和 selector 组。想换地址就在 urltest 出站里配 `url`。
- **递归测速**：不用面板一层层去调，内核 `protocol/group/urltest.go` 的 `urlTestBatch.test` 本来就会进入嵌套的 selector（嵌套的 urltest 组跑它自己的检测）；结果通过 `SubscribeGroups` 流实时推回来。面板只调一次 `urlTest(group)`，转圈显示到结果到达（测试时间变化）或超时。
- **背景**：不逐个列组件 class（CSS modules 的类名带哈希）。在 `<html>` 上把主题色存成 `--ut-base-*`，在 `<body>` 上把 `--card/--surface/--inset` 重定义成 `color-mix(... 透明)`，`--bg` 设成透明，这样所有表面自动变透明，变量也不会引用自己。菜单和对话框保持不透明。模糊作用在背景图本身（`filter`），遮罩用主题的页面底色（深色主题变暗，浅色主题变亮）。图片加载成功后才启用。本地图片以 Blob 存 IndexedDB，不放偏好存储（SFW 里偏好存储在宿主那边）。
- **发布地址（用户选择：分支归档）**：release 全是 prerelease，`/releases/latest/download` 不能用；固定 tag 的滚动 release 如果哪天排到列表第一个，会让 `upsing.sh`（取列表里第一个 release）坏掉。所以 `release` 任务把构建产物作为一个孤儿提交强推到 `dashboard-pages` 分支，`download_url` 用 `https://github.com/10ta/sing-box-ut/archive/refs/heads/dashboard-pages.zip`，和上游 gh-pages 的用法相同。每个 release 里也附带 `sing-box-dashboard_<版本>.zip`。面板失败不阻塞发布，旧的分支内容继续提供服务。
- **未验证**：本机不编译，以上全部没编译过（Go 测试、tsc、eslint、stylelint、vitest、vite build 都等第一次 CI）。在本机核对过：补丁能干净打到 `ed54661`（也能打到旧的 main `3e4bf08`）、workflow 能解析、Telegram 预览、README 代码块检查。浏览器里的实际效果等用户试。

## 2026-12-10（续）：SFW 补编，SFA / SFW 显示 -ut 版本号
- **补编**：每日更新原来只给最新 release 补 APK。现在缺 APK 或缺 SFW 都补：`build.yml` 的模式 `apk` 改名 `backfill`，新输入 `backfill` 写要补的东西（`apk`、`sfw`），`android` 和 `windows-client-source` 按它决定跑不跑；补上后在 release 说明末尾追加"Added later"。只有该 release 的提交里有 `scripts/desktop-client.sh` 才补 SFW（更早的 release 没有构建它的脚本）。
- **版本号**：用户装上 SFW 后，侧栏和 Core → Version 都显示 `1.15.0-alpha.17`。侧栏是应用版本，来自 `clients/desktop/version.json`；Core 是服务的 `C.Version`，`build_boxdd` 用 `git describe --tags` 取（Android 的 libbox 也一样，所以 SFA 的内核版本号也是上游的）。新增 `scripts/set-version.sh`：在拉完客户端之后，把 HEAD 上的 tag 换成 `v<release 版本>`（上游 tag 是轻量 tag，两个轻量 tag 同指一个提交时 describe 选哪个不可靠，所以删掉而不是并存），并改 `version.json`。客户端只检查"运行中的服务"和"安装包自带的服务"版本一致，两者都是我们的，不受影响；`1.15.0-alpha.17-ut.7` 是合法 semver，命令行版一直用这个格式。
- **补编构建的是 release 当时的提交**，那时可能还没有 `set-version.sh`，所以这一步用 `hashFiles` 判断有才跑。

## 2026-12-11：面板第一次实测的问题（ut.4）
- **SFW 里保存设置报 “unknown renderer preference”**：上游的 `src/lib/storage.ts` 在 SFW 里把偏好交给主进程，主进程（`src/main/preferences.ts`）只认它列出的那几个名字。面板自己的 `ut.*` 设置改为直接存 localStorage（前缀和上游在浏览器里用的一样，网页版已有的设置不丢）。
- **SFW 里背景图加载失败**：SFW 页面的 CSP 是 `img-src 'self' data:`，挡掉了远程图片和本地文件的 `blob:` 地址。SFW 是我们自己编的，`scripts/desktop-csp.sh` 把 img-src 放宽到 `blob: http: https:`（只放宽图片；`connect-src` 本来就允许 http/https）。上游那一行改了，脚本会直接失败，不会悄悄跳过。
- **网页版没有新功能、版本号不对**：服务器上的文件和上游 gh-pages 的完全一样（`index-CvdWH0XG.js`），`dashboard-pages` 分支本身没问题（`index-Cw3Gbn9Y.js`）。侧栏显示的是内核的版本：那台机器跑的还是旧的 `1.15.0-alpha.17-ut`。另外上游内核不看 `download_url` 有没有变：启动时把 `.etag` 的修改时间当成上次更新时间，要等 `update_interval`（默认 1 天）过完才重新下载。`0006` 让内核记下文件来自哪个 URL（`.download-url`），URL 一变就立刻重新下载（不带旧的 ETag）。
- **issue 没自动关**：push 到 main 构建失败开的是 `构建失败：<提交>` issue，原来只有候选更新的 `自动更新失败：` 会被关掉。现在 release 模式发布成功后，会把所有还开着的 `构建失败：` issue 关掉。

## 2026-12-11（续）：网页面板测速慢（ut.5）
- **现象**：网页版右键测速要 2–10 秒才出结果，同一内核下 zashboard 是秒回；右键组只发 1 个 POST，约 10 秒后整组结果一起出来；Network 里偶尔有一个 URLTest 请求一直 pending、0 字节。
- **原因一：浏览器连接数**。上游面板的订阅（`SubscribeServiceStatus`、`SubscribeGroups` 等）是 gRPC-web 的 fetch 长连接，走 HTTP/1.1 时每个订阅占一个连接；浏览器对同一主机最多 6 个，所有标签页共用，刚刷新的页面的旧连接也会占一会儿。占满后 URLTest 只能排队。zashboard 用 REST + WebSocket，没有这个问题。排除过的：内核推送节流 250ms、桥接每条消息都 flush、测速地址本身（cp.cloudflare.com 46ms）。
- **修复一**：面板在浏览器里把服务端流改走 `api` 服务本来就支持的 `grpc-websockets`（上游只拿它做双向流），见 `dashboard/overlay/src/ut/transport.ts`。要点：先发头部帧，再发一个数据帧，最后发半关闭字节 `1`——不发的话 grpc-go 读完请求后还会等下一条数据，流就卡住。一元调用（URLTest 等）还走 gRPC-web。WebSocket 5 秒内连不上（代理不转发升级）就对这次调用退回 gRPC-web。SFW 用自己的 transport，不受影响。
- **原因二：内核整批存结果**。`protocol/group/urltest.go` 的 `urlTestOutbounds` 把所有节点测完（`b.Wait()`）才 `UpdateURLTestHistory`，最慢的节点要么回应要么等满 `C.TCPTimeout`（15 秒），在那之前面板什么都看不到。
- **修复二**：`overlay/protocol/group/urltest_ut.go` 复制了这段遍历（嵌套 selector 用面板的地址，嵌套 urltest 组用自己的 `url`），但每个节点测完就 `StoreURLTestHistory` / `DeleteURLTestHistory`，各自触发推送。只在面板的 URLTest 里用（`0005` 改了两处调用）；urltest 组的定时检测、后台检测仍是上游的整批逻辑。
- **转圈**：右键组时，组里每个节点卡片都转圈，直到它自己的测速时间变了；所有节点都有结果、或 16 秒内没有任何新结果（之前没有结果、这次又失败的节点，时间不会变），转圈就结束。
- **刷新时弹出 NetworkError**：刷新会中止还在进行的 URLTest 请求，fetch 报错后弹了错误框。现在页面卸载时（`beforeunload` / `pagehide`）不再为测速请求弹框。
- **未验证**：本机不编译，Go vet / 测试、tsc、eslint、vitest 都等 CI；然后要在浏览器里看：订阅走 WebSocket（Network 里是 101）、测速秒回、组内逐个出结果。

## 2026-12-11：alpha.18 候选的单元测试偶发失败（issue #6）
- **现象**：补丁、vet、编译都过了；第一轮 `TestWARPAgainstFakeEdge` 失败（"no packet back"），CI 重跑一轮时它过了，换 lx 的 `TestHTTP1PacketUp` 失败（三个上传 POST 没共用一条连接）。两个都是偶发，和 alpha.18 的改动无关（alpha.17→18 没动 quic-go 和 HTTP/3 客户端）。
- **WARP 测试**：上游 `updateConfiguration` 先调 `handler.UpdateConfiguration`，再置 `ready = true`；`WritePacketBuffers` 在 ready 之前静默丢包。测试一收到配置就发 ping，偶尔落在这个窗口里。改为先 `client.WaitReady`（真实 endpoint 也是这样等的）。这是我们自己测试的竞态，代码没问题。
- **lx 的 HTTP/1 测试**：lx 客户端在 HTTP/1.1 下本来就等上一个 POST 结束才发下一个；新连接来自 net/http：写循环 50 ms 内（`maxWriteWaitBeforeConnReuse`）没报告完成，连接就不放回池子。加了 -race 的繁忙 runner 偶尔超时。`0002` 里改成"至少有一个 POST 复用了连接"，保留 keep-alive 这个性质。
- 未在本机编译或运行测试（只做了 `git apply --check` 和 gofmt），由 CI 验证。

## 2026-12-12：修复推上去后 issue 不关；补丁冲突能不能少一点
- **issue #6 没自动关**：修复推到 main 触发的构建用的是当前钉住的 alpha.17，只有 alpha.18 的候选通过才会关 issue，而候选要等下一次每日更新。现在 `update.yml` 也在 main 的 `build` 成功结束后运行（`workflow_run`），但只在有打开的 `自动更新失败：` issue 时才真的试（Gate 步骤），所以推完修复不用再手动点 update。
- **冲突的实际情况**：5 个 issue，真正的补丁冲突只有 3 次：#1 lx 改了上下文行；#2 alpha.14 重写了 HTTP/3 客户端，并且自己加了 `0001` 里的那段保护；#3/#4 是同一个变化（alpha.16 改了 `0004` 替换的那一行），试了两次；#6 不是冲突，是偶发测试。三次里两次在 `0004`，正好是上游每个 alpha 都在改的 `transport/http/client_h3.go`。
- **原则 1（补丁只加东西，逻辑放 overlay）**：已经是这样做的，但还能更彻底：补丁里"改上游的行"比"在上游行之间插新行"容易冲突得多（上游只要碰那一行就冲突）。`0004` 现在改了 7 行上游代码，其中大约 4 行可以改写成纯插入（`streams int` 对齐、`AdditionalSettings`、`c.conn` 那一行、Extended CONNECT 检查）；`DialEarly`、`OpenTunnel` 的返回、masque 的 `:protocol` 和 ADDRESS_REQUEST 必须替换。`0001` 整段替换了 `transport/v2ray/transport.go` 的 switch（lx 的写法），也可以改成在 switch 前插一个 XHTTP 分支。插入行贴着上游改过的行时 3-way 仍会冲突，所以是减少，不是消除。
- **原则 2（上游有的就用上游的）**：方向对，alpha.14 那次已经这么做了（删掉我们自己的保护）。目前上游 alpha.18 没有 WARP、没有 HTTP/3 客户端的拥塞控制、没有 XHTTP，暂时没有可换的。每次升级时检查一遍：上游做了同样的事就删掉我们的。要注意：建立在上游正在重写的代码上并不会更少冲突，alpha 阶段尤其如此；1.15 正式版之后这些文件会稳定很多。
- **同日，按用户要求做了"只插入、不改上游行"**：`0001` 现在不删上游任何一行：`transport.go` 保留上游的 switch，只在 `default:` 里查 lx 的注册表（只有 xhttp 走它；内置类型本来就是注册表照抄的上游 switch，行为一样，而且以后上游改内置类型时直接跟上游）；`encryption` 字段单独成块放在 `network` 后面，上游的 `UUID`/`Flow`/`Network` 不再被重新对齐。`0004` 只替换 4 处（QUIC 拨号、`OpenTunnel` 的返回、`:protocol`、ADDRESS_REQUEST），其余全是插入：`AdditionalSettings` 和 `ut` 由 overlay 的 `newHTTP3ClientUT` 在上游构造函数之后设置（`init` 里多一行让 `NewHTTP3Client` 指向它），Extended CONNECT 的跳过、`quicConn` 都改成在上游语句后插一行，所有新加的字段和字面量键都用空行隔开。唯一能看到的差别是 JSON 输出里字段的顺序。验证：重新 `prepare.sh` 得到的树和改好的树完全一样，alpha.17 和 alpha.18 都不需要三方合并；gofmt。没有在本机编译，等 CI。
- **同日，修正 update.yml 的一个错误**：Decide 的条件原来是 `steps.gate.outputs.open != '0'`。手动和每日运行时 Gate 被跳过，输出是 null，GitHub 比较时把 null 和 `'0'` 都转成数字 0，于是 Decide 也被跳过，什么都没做（用户手动跑的 update 48926724475 没去试 alpha.18）。改为 `github.event_name != 'workflow_run' || …`。

## 2026-12-12：Android 应用的检查更新改查本仓库
- **问题**：SFA 的检查更新（设置页、启动时提示、后台 `UpdateWorker` 自动更新）都调用 `app/src/github/.../GitHubUpdateChecker.kt`，写死查 `SagerNet/sing-box` 的 release。官方 APK 签名不同，装不上我们的，所以这个功能对 ut 版完全没用。
- **做法**：`android/overlay/` 里放一份替换的 `GitHubUpdateChecker.kt`（公开接口和上游一样：`checkUpdate(track, githubToken)`），`scripts/android-update.sh` 在 android 任务里拷进客户端，并把 `@UT_REPOSITORY@` 换成 `$GITHUB_REPOSITORY`（fork 也能用）。上游的签名行不见了就失败，免得静默失效。整文件替换而不是补丁：要改的是这个文件的全部逻辑。
- **版本判断用版本号码，不用 tag**：`Libbox.compareSemver`（`badversion.Parse`）按 `-` 拆分只看第二段，`1.15.0-alpha.17-ut.3` 被当成 alpha.17，ut.2 和 ut.3 相等；而且应用缓存和"已提示过"都按 `versionCode` 判断（`info.versionCode <= BuildConfig.VERSION_CODE` 就丢弃）。所以 APK 的 `VERSION_CODE` 改为 上游的 × 100 + N（`-ut` 算 1，N 必须 < 100），release 里多一个 `sing-box_<版本>_android_arm64.json`（`{"version_code": N}`，和上游 `SFA-version-metadata.json` 同内容，名字按本仓库的命名规则）。一次性密钥签的 APK 不发这个文件，检查也只认 `_android_arm64.apk` 结尾（跳过 `_throwaway-key`）。
- **通道**：ut 的 release 全是 prerelease，`releases/latest` 一个都拿不到，所以不管设置里选稳定还是测试通道，都查最新 10 个 release，取第一个有 APK 和 json 的。
- 补编旧 release 用的是那个 release 的提交，没有 `android-update.sh`，保持原样（版本号码不变）。之前发布的 APK 还在查官方，需要手动更新一次。
- 没有在本机编译（Kotlin），等 CI：android 任务的编译，以及装上下一个版本后应用能不能看到再下一个版本。

## 2026-12-12：alpha.18 已升级，但第一个版本缺 APK、SFW 和 dashboard
- update 候选通过，main 升到 alpha.18（`edf818c`）。之后推送触发的构建（run 48997886528）里"Fetch the Android/desktop client"失败：上游当天早上把两个客户端的 dev 分支强推成了 `Bump version 1.15.0-beta.1`，alpha.18 的 `Bump version` 提交不在 dev 上了。二进制和 interop 都过了，所以版本照样发布，只是没有这三样。
- **这次**：在 `android-client.ref` / `desktop-client.ref` 里记下 alpha.18（Android `faf6a7f`、desktop `f9983c3`）。SHA 是从 GitHub 的 activity API 找到的：它列出 dev 每次推送前后的 head，被强推掉的提交仍然能按 SHA 取到。
- **以后**：两个脚本在 dev 上找不到时，用新的 `scripts/find-bump-commit.sh` 自动从 activity API 里找，找到后打印一条 notice，提示把那一行加进 `.ref`。本机用 alpha.18 的树、清空 `.ref` 测过：两个客户端都找对了（SFW 的 dashboard 子模块也取到了）。
- sing-box `v1.15.0-beta.1` 已发布，每日更新下一步会试它。

## 2026-12-12：macOS 包（给停在 macOS 12 的 MBP）
- **需求**：用户的 MBP16（Intel，Touch Bar）停在 macOS 12，上游 SFM 要求 13 且没有补丁。要求：功能和其他平台对齐（naive 也要），解压后运行一个脚本就开机自启、自动更新本体和配置，尽量傻瓜式，所有文件都留在解压目录里。
- **约束**：上游 Go 1.27 编出的程序要求 macOS 13；cronet-go 的 `libcronet.a`（Chromium 154）目标文件里的最低版本也是 13.0（Chrome 150 是最后一个支持 Monterey 的版本）。上游自己有 macOS 10.13 的 legacy 构建：`.github/setup_go_for_macos1013.sh`（打补丁的 Go）+ cgo + `MACOSX_DEPLOYMENT_TARGET`，但那个构建去掉了 naive。
- **做法**：沿用上游 legacy 的 Go，目标 12.0；naive 和 Linux/Windows 一样走 purego，运行时加载目录里的 `libcronet.dylib`（`make-cronet-dylib.sh` 用 `libcronet.a` 链接，链接参数取自 cronet-go 的 cgo 文件）。静态链接会把整个程序抬到 13。**用户决定**：不为 macOS 12 做特殊处理，12 上 naive 用不了就算了（配置报错的话他自己拆成两份）。
- **包的形式**：顶层目录 `sing-box-ut/`（不带版本号，因为目录会原地更新，这是对命名惯例的有意例外）。三个 `.command`（安装、管理、卸载）+ `.ut/` 脚本 + `settings.conf`。launchd 两个任务：主服务（root，KeepAlive）和每小时一次的更新任务。plist 是唯一放在目录外的东西（launchd 只读 `/Library/LaunchDaemons`）。
- **更新**：配置按 `CONFIG_URL` 下载，`sing-box check` 通过、内容变了才替换，SIGHUP 重新加载（上游 `run` 支持）。本体查本仓库 release 里本机架构的包，用 GitHub 返回的 sha256 `digest` 校验，用新本体检查当前配置，不通过就不装；装上后 15 秒内服务没起来就回滚。脚本和 `.command` 用"复制到临时名再 mv"替换，正在运行的 bash 读的还是旧 inode。
- **macOS 12 的工具限制**：bash 3.2、BSD 工具，没有 jq 和 python3，plutil 不接受 JSON 里的 null，所以 release 列表用 `osascript -l JavaScript` 解析。
- **取舍**：目录归用户、服务是 root，能改目录的程序就能以 root 执行（个人电脑可接受）；`.command` 没签名，第一次要右键打开；只支持完整的 sing-box JSON 订阅。
- 本机只做了 bash -n、shellcheck、假文件打包、YAML 解析。macOS 上的一切（打补丁的 Go、amd64 交叉编译、dylib 链接、Rosetta、sudo 下的 JXA、launchd）等第一次 CI；`test/macos-smoke.sh` 在 runner 上做安装、经代理请求、订阅更新和重载、坏配置拒绝、本体更新、不兼容本体拒绝、回滚、卸载。
- **第一次 CI（run 49001955445）**：两个 macOS 构建都在 Build 步骤失败（131 秒，已经过了下载依赖）。日志 API 要仓库管理员权限，读不到。推断的原因：sing-usbip 的 macOS 部分用了 `IOUSBHostControllerInterface`（macOS 15 的 API），部署目标 12.0 时 clang 会拒绝；上游的旧版 macOS 构建也正是因此去掉了 `with_usbip`。所以 macOS 构建去掉 USB/IP（在 12 上本来也用不了）。同时：dylib 不再用 `-all_load` 拉进整个 Chromium 归档，改为只导出 cronet-go 的 purego 加载器要的符号（从它的 `loader_unix.go` 读出，用 `-u` 拉进，逐个检查）；新增 `scripts/ci-run.sh`，失败时把最后 60 行写进公开可读的 annotation，下次不用管理员权限也能看到错误。

## 2026-12-12：sing-box v1.15.0-beta.1（issue #7）

- **失败原因**：`0004-masque-warp.patch` 在四个文件上冲突。上游 beta.1 重写了 masque 客户端：新增 `protocol`、`address`（静态地址：不发 ADDRESS_REQUEST，忽略 ADDRESS_ASSIGN）、`http2_connect_mode`、`capsule_include_context_id`；`OpenTunnel` 改为接收 `*ClientTunnelRequest`；HTTP/3 拨号改用 `dialCtx`；`option/masque.go` 的字段整体重新对齐。
- **按用户的原则 2（上游已有的就用上游的）**：WARP 的 `:protocol cf-connect-ip` 和静态地址，现在由 `warp_ut.go` 直接填上游的 `protocol`、`address` 选项；用户自己再写这两项就报错。于是 `0004` 不再改 `transport/masque/`，`overlay/transport/masque/client_ut.go` 删除，被替换的上游语句从 4 条减到 2 条（QUIC 拨号、`OpenTunnel` 的返回）。
- **行为差别**：以前服务端发 ADDRESS_ASSIGN 会覆盖静态地址，现在照上游忽略（WARP 本来就不发）。
- `patches/BASE` 改为 beta.1 / lx `26f44ac`；两个客户端的 beta.1 提交写进 `.ref`（Android `4593912`，desktop `22da085`）。
- **本机检查**：新的 beta.1 树上六个补丁全部直接应用（不走 3-way）、gofmt、测试用到的符号都存在。没编译。
- **为什么用 `[skip ci]` 推送**：补丁现在只适配 beta.1，`upstream.ref` 还是 alpha.18，推送触发的构建必然失败。等下一次 `update`（每天或手动）把 beta.1 当候选构建，通过后自动提升、关闭 #7。


## 2026-12-13：Android 应用内更新卡在下载完成之后
- **现象**：下载条走完后没有任何反应，不管安装方式选系统安装程序、root 还是 Shizuku；用上游版时也一样。用户拿不到日志。
- **读代码的推测（未证实）**：系统安装方式是 PackageInstaller 会话 + 静默安装（`USER_ACTION_NOT_REQUIRED`）。应用不是自己装的（是浏览器或文件管理器装的）时，系统要用户确认，`InstallResultReceiver` 在 BroadcastReceiver 里 `startActivity` 打开确认界面，Android 10 起后台启动界面会被拦下，于是什么都没有。root/Shizuku 也无反应，可能是安装失败而错误没显示出来。
- **用户的提议**：设置里加个按钮，用浏览器打开最新 APK。其实更新对话框里已经有"查看发布"按钮（打开 release 页面）。
- **决定（和用户确认）**：系统安装方式改成把已下载的 APK 交给系统安装界面（`ACTION_VIEW` + 现成的 FileProvider `<applicationId>.cache`），从用户点"更新"的那个界面启动：确认一次即可，失败时系统安装界面自己会说原因。整文件替换 `SystemPackageInstaller.kt`，和检查更新一样放在 `android/overlay`，`android-update.sh` 检查上游的函数签名、manifest 的 authority 和 `cache_paths.xml`。它不是静默的，所以 `canSystemSilentInstall()` 返回 false：后台自动更新没有 root/Shizuku 时不装，下次打开应用时提示。root/Shizuku 不动。
- 本机只验证了脚本在 beta.1 客户端（`4593912`）上能跑。Kotlin 编译等 CI；手机上要等下一个 release 才能验证（应用内只会提示比已装版本新的 release）。

## 2026-12-14：节点质量测试、`ut_quality` 和 `ut_balance`
- **起因**：用户研究了 mimic、tachyon-core、tsubasa/yamabiko，想从中找对 sing-box 有实际提升的东西。结论：mimic（eBPF 伪 TCP）在 Windows/Android 上无法用纯用户态实现；tachyon-core 闭源，不值得追；tsubasa/yamabiko 是 PolyForm-Noncommercial 许可，代码不能进 GPL 的 sing-box，只借鉴思路："测分布，不只测一次延迟"。
- **不做的**：预连接池 / 预热备用节点。hy2、tuic、naive、AnyTLS、XHTTP 都是多路复用的，第一条连接建好后新请求不再握手；预连接只在空闲超时后的第一个请求上省 1–2 个 RTT，代价是长期挂着带心跳的空闲连接，正是 sing-box 主动关闭空闲连接想避开的特征。多路径：等 portprobe 的测量结果再定。FEC、自动避开包长区间也不做（包长用 gecko 的 `min/max_packet_size` 手动避开）。
- **做的（和用户确认）**：① 质量测试：每个节点连发 N 次请求（每次新建连接），得到失败率、中位、p90、抖动。面板里点延迟徽章触发（用户要求不占右键、长按；双击和选中、展开冲突，没用），组标题栏加一个按钮。② urltest 的 `ut_quality`：按 p90 + 失败率 × 惩罚选节点，保留 `tolerance`，连续两轮丢包超标（或一轮全失败）就不用它。不配时与上游一致。③ 新组 `ut_balance`：用户的想法是把流量分到同一台服务器的多个协议上，让特征分散、难统计。按注册域名做 rendezvous 哈希，只在达标成员之间分；掉出一个成员只挪它的网站。不中断已有连接，不实现 `Referrer`，让所有成员都保持空闲连接（和 ② 一起，成员是否可用由质量测试决定）。对按 IP 的封锁没有帮助，README 里写明。
- **数据怎么到面板**：改 proto 会让补丁和上游的每次 proto 改动冲突；响应头和 trailer 在 SFW 的 IPC 传输里会丢。所以内核在 `GroupItem` 末尾追加未知字段 9001（JSON），protobuf-es 把它留在 `$unknown` 里，其他客户端直接跳过。请求方向沿用测速地址的做法，加请求头 `X-UT-URLTest-Samples`。
- `0005` 顺便改成纯插入：`URLTest` 在上游代码之前交给 `group.URLTestUT`。
- 本机只检查了 gofmt、补丁在干净的 beta.1 上不用 3-way 就能应用且结果和编辑过的树一致、面板补丁在干净的 `ed54661` 上无警告、README 的示例块一致。编译、vet、单元测试、面板 lint/tsc/vitest 都等 CI；SFW 是否保留字段 9001、浏览器里的实际效果、真实部署上的行为都没验证。

## 2026-12-14：tinyfecVPN、queqiao 调研；把 tsubasa 的做法搬进 ut 要做什么
- **先做二进制实测**：用户的一台服务器上跑 `tsubasa-tun` 服务端（不开 `-gateway`，隧道只通本机，出口交给本机 sing-box 的 mixed 入站），Windows 上 yamabiko 走 SOCKS 模式，sing-box 用 socks 出站经它出去。部署和验收清单在用户的私有配置仓库里。
- **tinyfecVPN**（wangyu-，MIT，C++，2017 年起）：Reed-Solomon 分组 FEC，固定冗余比例，可把一组打散到一段时间里抗突发丢包；不自适应、不测路径。值得学的只有"突发丢包要打散"。
- **queqiao**（bojieli，MIT，Go，2026-08 起）：QUIC 为主、TLS/TCP 兜底的长距离传输，本地给 SOCKS5（含 UDP ASSOCIATE）。所有流共用一个路径模型；丢包不当拥塞信号，刹车是"RTT 不超过最小 RTT 的两倍"，按测得的丢包率定 FEC 冗余；滑动窗口编码；上下行分开控制；交互流量优先。它公布的对比里大流量快过 hy2、TUIC，但大流量下 SSH p99 更差。MIT 许可，代码可以合法进 GPL 的 ut，这点和 tsubasa 不同。
- **tsubasa 的核心做法**（PolyForm-Noncommercial，只借鉴思路，不照搬代码或线格式）：避开被丢弃的包长区间并自动测出区间；系统性随机线性码 FEC，按接收端丢包率自适应、按尾部定冗余，再加 HARQ；多源端口多路径，每条路径各自测丢包和 RTT，只走好的；接收端重排序。
- **对 ut 的判断**：
  - 服务器跑的也是 ut 内核，两端都能改。
  - 只有 UDP 上的协议受益（hy2、TUIC、HTTP/3 的 XHTTP、masque）；anytls、naive（H2）等 TCP 协议的外层丢包由内核 TCP 重传，FEC 帮不上。
  - tsubasa 的标题数字（TCP 11 → 105 Mbit/s）比的是隧道里的 TCP 开不开 FEC。hy2 + Brutal 本来就不因丢包降速，内层是 QUIC 流也没有 TCP 误判乱序的问题，所以对 hy2 的提升会小得多，主要在尾延迟和多路径选线。实测里 tsubasa 只赢 TCP 类节点、不赢 hy2，就说明收益来自"UDP + 不怕丢包的拥塞控制"，hy2 已经有了。
- **要做的话怎么做**：给 QUIC 下面垫一层 PacketConn（暂名 `ut_shim`），不动 quic-go 和 sing-quic：
  1. 客户端包住传给 hy2/TUIC 出站的 dialer，`ListenPacket` 返回 shim；服务端包住入站的 UDP 监听，按会话 ID 区分客户端。补丁只插入选项字段和两处包装调用，逻辑在 overlay。
  1. 第一期 FEC：分组或滑动窗口编码（可参考 queqiao 的 MIT 实现，或用 klauspost/reedsolomon，后者要动 go.mod），接收端报丢包率、发送端调冗余；修复包大小算进 hy2 的 `initial_packet_size` 和 gecko 的包长范围；shim 在 obfs 里面。
  1. 第二期多路径：客户端开 N 个源端口，包头带路径号和序号，两端按对端回报各选好路径；QUIC 自己处理乱序，不需要重排序缓冲。
  1. 第三期才考虑自动测包长区间：gecko 已能手动避开，先用 qbreak 测线路有没有这种区间。
  1. 测试：CI 里用进程内的丢包、多路由 UDP 中继（像 `delayedUDPRelay`），不依赖 netem。
  - 量级：第一期约 1500–2500 行 Go 加测试，几轮 CI；新线格式，两端都要升级，不开选项时行为不变。
- **前提**：先看 tsubasa 对 hy2 的晚高峰实测，再看多端口测量（portprobe）；都说值得才开工。queqiao 也可以同样做一次二进制实测。

## 2026-12-16：hysteria2 的 `ut_reroute`（借鉴 tsubasa 的多路径选线）
- **起因**：yamabiko 面板上同一台服务器的 4 条股道 RTT 是 95、119、208、338 ms；用户在 A（丢包线路）上觉得 paths=4 闲时也明显更好。路由器按五元组哈希分链路，换源端口就是换路由。hy2 所有连接共用一条 QUIC 连接，socket 抽到哪条路由就一直用到连接关闭。
- **tsubasa 实际怎么做**（读 rc.2.5 的 `link/paths.go`、`relay/multiwire.go`，只借鉴思路）：会话开始时开 N 个 socket，整个会话不换、不重开。每包在"活跃集"里轮流发：丢包最低的那条，加上丢包差在 2 个百分点或其 25% 内、最小 RTT 差在 15 ms 内的；已在集里的放宽到两倍余量和 25 ms（防抖）。每 250 ms 重选。不在集里的路径有流量时每 100 ms、空闲时每 5 s 发保活来测；20 个包 1 s 没回报算死。丢包按"可能的最好值"（减 1.5 个标准误）比较，至少 60 个样本。开了 streams 的 TCP 流只走一条"稳定路径"，它掉出活跃集才换。测量靠对端按路径回报，是它自己协议的一部分。所以用户的设想（新连接走新通路、旧通路闲时关掉）不是 tsubasa 的做法，tsubasa 是逐包分发、路径固定。
- **ut 能做的**：不改服务端，就只能在连接这一层做。每次检查新开 `candidates`（默认 2）个 hysteria2 客户端，各用一个新 socket；和当前客户端同时、同样地测（先一次不计入的请求，把握手排除在外；当前客户端测量期间保持空闲连接），按 ut_quality 的分数（p90 + 失败率 × 1000）比。新的低 `margin`（默认 30 ms）且低于当前分数 15%，或当前全失败，就让新连接走它；旧客户端交给上游的空闲关闭（`SetKeepIdleConnections(false)`，最后一个流结束就关），最晚 10 分钟；没选中的立即关。不迁移、不打断进行中的连接。
- **什么时候查**：每 `interval`（默认 10m）一次，只在上次检查后有真实流量（拨号的 ctx 里有入站，URL 测试没有）时；面板对节点的质量测试立即查，换了就把新通路的测量记成节点的质量；`ut_quality` 组的定时检查也走这条路，但受同样的条件约束（不然组里 9 个 hy2 节点每轮都要握手）。结果经 `GroupItem` 的未知字段 9002 到面板，悬停提示显示当前通路、新试通路和是否切换。
- **没选的路**：quic-go（sagernet 版）有客户端连接迁移 API（`Conn.AddPath`、`Path.Probe`、`Path.Switch`），服务端也没关迁移，能做到不换连接只换 socket，探测 PATH_CHALLENGE 还能逐 socket 测 RTT。但要拿到 `*quic.Conn` 得自己实现 sing-quic 的 `qtls.Config` 接口（复制它的 `CreateTransport`）；gecko 的编解码器有不加锁的 map，每个新 socket 要自己的实例；切换会重置 RTT 和拥塞控制；客户端最多存 4 个服务端连接 ID，探测得排队。用户决定这一步（和 XHTTP 的 xmux 按 RTT 选连接）暂缓。
- **限制**：不能和 `realm` 一起用（它的路由是打洞找到的那条）。只做了 hysteria2（客户端配置里没有 tuic）。本机只查了 gofmt、新补丁 `0008` 在干净的 beta.1 上不用 3-way、README 示例块；编译、vet、单测（替身客户端）、面板测试等 CI；真实效果要在 A 上晚高峰看日志里的 `ut_reroute` 和面板提示。

## 2026-12-17：`ut_reroute` 改用 UDP 探测测丢包
- **实测**：ut.6 上 KR `<H>` 约 2.5 小时换了 6 次通路（面板 ⇄6）。最低延迟稳定在 184–231 ms，没出现 12-15 那种整段抬到 335 的情况；但晚高峰 hy2 有 55–66% 的请求要多等一个来回，TSU 只有 19–41%。同一时刻 yamabiko 面板上，A 的 8 条股道丢包从 0% 到 19.1% 都有：丢包跟着路由走，可以靠换路避开。
- **原来为什么测不出**：每条路只有 6 个 URL 测试，打分是 p90 + 整请求失败率。QUIC 会重传丢掉的包，19% 丢包的路上请求照样完成，只是慢一个来回，几乎不会整个失败；6 个样本的 p90 约等于最慢的那一个。实际上是在按延迟加运气选路，频繁切换多半是在追噪声。
- **现在**：每条路发 `probes`（默认 60）个 DNS 查询到 `probe`（默认 `1.1.1.1:53`），间隔 20 ms，走客户端的 UDP。hy2 的 UDP 是 QUIC 数据报，丢了不重传，所以没回的比例就是往返丢包率，回包时间就是干净的 RTT。思路同 tsubasa 的逐路探测（它由对端回报，这里由服务端背后的 DNS 服务器回答，服务端不用改）。分数 = p90 + 每 1% 丢包 10 ms；60 个里丢 1 个约 +17 ms，低于 margin，单个包不会引起切换。所有通路都没回包（服务端关了 UDP，或到不了 53 端口）才退回 URL 测试。换通路后在新通路上重跑一次节点的质量测试，探测结果不当作节点质量。
- **没做的**：tsubasa 还会在丢包比较里先扣掉 1.5 个标准误、并且持续测量；这里每次检查测一轮。等 rc3 再看它的 FEC。

## 2026-12-17：macOS 安装在「下载」里失败
- **现象**：用户在 `~/Downloads/sing-box-ut` 里运行安装（beta.1-ut.7），配置下载、检查都通过，服务却起不来：`getcwd: … Operation not permitted`、`/bin/bash: …/.ut/run.sh: Operation not permitted`。
- **原因**：TCC 保护「下载」「桌面」「文稿」、iCloud 云盘和外接卷。终端被授权过，所以安装脚本读得到；launchd 以 root 启动的 `/bin/bash` 没有授权，连脚本都读不了。CI 的冒烟测试解压在 `mktemp -d`（不受保护），所以没发现。使用说明里还建议了「文稿」，也改了。
- **做法**：`install.sh` 发现自己在这些位置（个人文件夹下的 Downloads、Desktop、Documents、Library、Movies、Music、Pictures、Public，或 `/Volumes`）时，把整个文件夹 `mv` 到 `~/sing-box-ut`，在那里重新运行自己；目标已存在就停下并说明。没选择给 `/bin/bash` 授予完全磁盘访问权限：要用户手动去系统设置里操作，而且等于把这个权限给了所有 bash 脚本。冒烟测试现在解压到假的 `Downloads`，用 `UT_HOME` 指定个人文件夹，检查文件夹被移走后服务照常运行。

## 2026-12-18：macOS 上 DNS 被污染，dashboard 是 zashboard
- **现象**：Mac 装好后服务在跑但没网；服务端日志里 Mac 的 hy2 连接全是 `104.244.42.197:443`、`185.45.5.35:443` 这类 IP（GFW 的假地址），直连超时。
- **原因**：sing-tun 在 darwin 上不改系统 DNS，也没有 strict route（SFM 靠 network extension 设 DNS）。Mac 的 DNS 是路由器 192.168.x.x（配置的 `route_exclude_address` 排除了它）或 IPv6 路由器地址，查询不进 TUN，被污染；sniff 只取域名分流，不改目标，服务端收到的就是假 IP。Windows 有 `DNS-IN` + strict_route，Android 走 VPN 的 DNS，所以只有 Mac 有这个问题。
- **做法**：`run.sh` 启动前 `dns_take`：配置有 TUN 时用 `networksetup` 把所有网络服务的 DNS 设为 `SYSTEM_DNS`（默认 `223.5.5.5 119.29.29.29`：公网地址，进 TUN 被 hijack-dns 截获；服务停了也能直接解析，不会断网）；原设置第一次保存到 `state/dns-original`，卸载时恢复。没有选「服务停止就恢复」：KeepAlive 重启、被 kill 时都恢复不了，而公网地址本来就能用。
- **dashboard**：Mac 用的是 `sbs.json`，它只有 zashboard（clash_api 9011），没有 api 服务（9010）。`sync-configs.py` 的 services 按客户端各自保留，后加到 win/android/sbx 的 api 服务从没进过 sbs。在 MesDonnees 里补上。

## 2026-12-18：sing-box v1.15.0-beta.2（issue #10）+ 原生 Windows 客户端

- **失败原因**：只有 `0004` 的 HTTP/3 拨号那一行冲突。上游把"可回退时只给一半超时"从 `dialConn` 挪到了 `openStream`，拨号又改回用 `ctx`；我们那行跟着改成 `c.dialQUICUT(ctx, rawConn)`，其余不变。
- **按"上游 / lx 已有就用它们的"检查**：beta.2 新增 SSTP、VPN 服务端按用户分配地址、`disorder` TLS 分片、绑定地址支持 CIDR，都和我们的补丁不重叠；lx 没动。没有可以换掉的 ut 功能。
- **libbox 构建方式变了**：beta.2 删掉了 `cmd/internal/build_libbox`，改用 `go tool sing-ffi build experimental/libbox/ffi.json`。原来靠 overlay 的 `ut_tags.go` 给 libbox 加 `with_xhttp`，现在这个文件没地方挂了，不处理的话 APK 和 SFW 的内核会悄悄丢掉 XHTTP。改成 `prepare.sh` 往 `ffi.json` 的 `build.tags` 里追加 `with_xhttp`（改 JSON，不用补丁：这个列表上游每加一个功能就变）。Android 作业改用 `make lib_android`，并照上游装 kotlinc；补编旧 release 时仍走旧路径。
- **SFW 换成原生客户端（用户要求）**：beta.2 起上游的 Windows 客户端是新仓库 sing-box-for-windows（WinUI 界面 + Windows 服务 + Libbox.dll，.NET AOT），Electron 版 sing-box-for-desktop 只剩 Linux（SFL）在用，dev 上也没有 beta.2 的 Bump 提交。照上游的 `build_windows_library` + `build_windows_client` 重写两个作业：Linux 上准备源码、`windows-client.sh` 选客户端提交（beta.2 → `bb59d06`）、`set-version.sh` 写 `Directory.Build.props`、`make -C clients/windows libbox` 从我们的树编 Libbox.dll；Windows（`windows-2025-vs2026`）上 `Build.ps1` + `make setup` 出 NSIS 安装包，签名照旧（仓库证书或一次性自签名）。产物名不变：`SFW_<版本>_windows_<arch>.exe`。
- **代价**：原生 SFW 没有网页面板，我们面板上的功能（质量徽标、右键测速、测试 URL、背景图）在 SFW 里看不到，只能用浏览器开 `api` 服务的面板；内核功能照常。`desktop-csp.sh` 删除。面板仍取自桌面客户端的 dashboard 子模块：beta.2 用 dev 头 `22da085`（上游 SFL beta.2 也是从它编的）。
- 补编规则：只给提交里有 `scripts/windows-client.sh` 的 release 补 SFW（旧 release 是 Electron 版，作业已经没了）。
- **本机检查**：新的 beta.2 树上八个补丁全部直接应用（不走 3-way）、gofmt、`ffi.json` 追加逻辑在 beta.2 的文件上跑通、YAML 解析、脚本 `bash -n`。没编译。`[skip ci]` 推送：补丁只适配 beta.2。下一次 `update` 构建 beta.2 候选，验证 sing-ffi 的 Android 构建、Linux 上编 Windows 库、原生安装包。

## 2026-12-19：beta.3 候选通过（run 50445815586），仪表盘与 APK 失败

- 手动跑的 update 直接拿到了已发布的 beta.3：内核补丁全部无 3-way 应用，二进制、互操作、原生 SFW、macOS 全过，beta.3 被晋升，`v1.15.0-beta.3-ut` 发布时缺 APK 和仪表盘。
- **仪表盘**：beta.3 的桌面客户端指向仪表盘 `3cc290c`（VPN 状态重构、52 种语言、分组页性能改写：节点卡片 `memo` 化、只收基本类型的 props；标题栏和收起时的圆点可点击展开）。补丁冲突，而 `dashboard.sh` 打印冲突时 `| head` 触发 SIGPIPE（退出码 141），什么也没留下；所有脚本里的 `| head -n N` 改为 `| sed -n 1,Np`。
  - 按“上游有就用上游”：删掉我们的“左键空白处展开 / 收起”，用上游的标题栏 / 圆点切换；右键空白处、标题栏、圆点仍测整组（`isInsideClass`）。
  - 节点卡片：不把 `GroupItem` 对象传进去（每次流更新都是新对象，memo 失效），而是 `qualityProps(item)` 给出三个字符串 `utTime`、`utQuality`、`utRoute`；`QualityBadge` 改为吃这些值。
  - 我们的字符串：上游新增 `zh-HK`，归到繁体。
- **APK**：安卓客户端改用 sing-ffi 绑定（`newHTTPClient()`、`use { }`、`getContent()`、`goClose()`），我们替换的 `GitHubUpdateChecker.kt` 仍调用 gomobile 的 `Libbox.*`，Kotlin 编译失败。照上游写法移植；`android-update.sh` 检查上游文件仍有这些 import，下次 API 再变会在脚本里报出来。
- beta.3 的三个客户端提交记入 `.ref`（安卓 `2c9cb24`、桌面 `b160a35`、Windows `e4c41fa`）。
- 未验证：tsc / eslint / vitest、Kotlin 编译（推送后的构建，`-ut.2`），然后在浏览器里看分组页。

## 2026-12-19：sing-box v1.15.0-beta.4（issue #11）

- `0004` 四个文件全部冲突，原因相同：上游给 HTTP/2、HTTP/3 客户端加了 `connection_rotation_interval`（masque 选项改为嵌入 `HTTPClientTransportOptions`，`HTTP2Options`/`HTTP3Options` 搬进去），gofmt 重新对齐了我们插入块前面的字段；`newHTTP3Client` 在我们记录 `quicConn` 的同一处设置 `rotateAt`。处理：保留上游的行，我们的块接在后面。
- “上游有就用上游”检查：beta.4 新增连接轮换、WireGuard/Tailscale 嗅探、`resolve` 的 `route_only`、naive 接收窗口统一，都不与 ut 功能重叠。naive 出站的 `connection_rotation_interval` 默认 30m（安卓 10m），配置里如需关闭再说。
- `patches/BASE` 移到 beta.4；客户端提交记入 `.ref`（安卓 `b8e2901`、桌面 `7d53b8a`，仪表盘仍是 `3cc290c`，Windows `ed7b52c`）。
- 已查：八个补丁在全新 beta.4 树上全部应用、gofmt、overlay 用到的签名与字段仍在、`android-update.sh`。`[skip ci]` 推送，候选由下一次 update 构建。


## 2026-12-19：hachimi 第一期（新入站 / 出站，自己的拥塞控制）

- **起因**：用户在 A 上用 Waveform 测 bufferbloat（晚高峰，下载 / 上传满载时延迟增加）：tsubasa rc3 +54 / +20 ms，anytls +99 / +0，hy2 Brutal +159 / +64，hy2 BBR standard +375 / +0，hy2 BBR conservative +326 / +0（活动中位 376、p95 1152 ms）。结论：下载方向（服务端拥塞控制）把瓶颈队列塞满；sing-quic 的 BBR 因 ACK 聚合和限速器后面的突发高估带宽，换 profile 不够，要延迟刹车。
- **为什么新造类型而不改 hysteria2**（用户决定）：第二期的补尾包要改两端协议；hy2 保持上游原样，`ut_reroute` 不动。名字 hachimi：猫，懒（带宽够了就不再狂发）、精明（第二期靠 FEC 少丢包，而不是多发）。
- **结构**：sing-quic `5d931954bd65` 的 `hysteria2`（去掉 realm、Brutal、单独的 salamander）拷到 `overlay/transport/hachimi/`，`congestion_meta2` 拷到 `overlay/transport/hachimi/congestion/`，改动在 `hachimi.go`，拷贝文件里只有 `// hachimi:` 钩子；sing-box 的 hy2 入站 / 出站改写成 `overlay/protocol/hachimi/`。上游只动两个文件（`0009`，纯插入）：`include/registry.go` 注册，`constant/proxy.go` 显示名。sing-quic 是 GPL-3.0-or-later，可拷。
- **拥塞控制（BBR conservative 基础上）**：ProbeBW cwnd 增益 1.5，ACK 聚合补偿封顶 0.25 BDP；延迟刹车（不在探测的一轮里最小 RTT > minRTT × 1.25 + 10 ms，12-20 改为 minRTT + clamp(minRTT / 10, 10, 30 ms) → 带宽估计重置为该轮送达速率、进排空、探测退避至多 8 个周期）；丢包补偿 pacing = 增益 × bw / (1 − p)；膝点识别（探测包丢包率比巡航包高 max(5 %, 2 SE) → 封顶在巡航送达速率 bw × (1 − 巡航丢包)，探测退避 1…64 个周期，一次干净的探测解除）；`max_mbps` 全局令牌桶（按线上字节 +28，桶深 5 ms）。
- **偏离原计划的一处**：丢包补偿的 p 原计划"只用低排队轮次估、上限 0.5"。推演发现浅缓冲下会自我强化：补偿 → 超过瓶颈 → 巡航丢包 → p 变大 → 再补偿，p 在任意值都自洽（极限就是 Brutal）。改为只用排空阶段（0.75 × bw）发出的包估 p，上限 0.25：这样连排空阶段补偿后也不超过估计值（0.75 / 0.75 = 1），测到的总是线路丢包。
- **salamander 去掉**（用户要求评估）：gecko = salamander（8 字节盐 + BLAKE2b 异或）+ 把长头部（握手）包拆成 2–8 片、填充到随机长度。只有 salamander 时首批 Initial 包固定约 1200 字节，是长度特征。gecko 包含 salamander 的全部作用，所以 hachimi 只提供 gecko，填 salamander 报错；salamander 编码仍在（gecko 用它）。
- **多端口**：hy2 已有 `server_ports` + 跳跃间隔，是随机跳；rc3 是按流实测、分方向选。第一期保留 hy2 的跳跃；按实测选端口放到第三期，和取代 `ut_reroute` 一起做。
- **线上格式**：第一期与 hy2 相同。hy2 客户端连 hachimi 服务端可用（客户端的 Rx 被忽略，下载由 hachimi 控制），hachimi 客户端连 hy2 服务端也可用（Rx 发 0，服务端用 BBR）。
- **测试**：`congestion/hachimi_sim_test.go` 是离散事件模拟（随机丢包、限速器、FIFO 队列、ACK 聚合），每个场景同时打印原版 BBR 作对照：深缓冲 + 20 ms ACK 聚合（排队 p90 < 60 ms，吞吐 > 85 %）、10 % 随机丢包（> 80 %）、100 Mbps 线路上 20 Mbps 限速器（最后三分之一丢包 < 3 %，吞吐 > 75 %）、两条连接共享 10 Mbps `max_mbps`；`hachimi_test.go` 是本机回环（hachimi 两端 TCP / UDP 回显，有无 gecko；sing-quic 原版 hy2 客户端连 hachimi 服务端）。
- 本机检查：gofmt，全新 `prepare.sh` 无 3-way 应用 0001–0009 且与编辑后的树一致。未验证：一切编译和测试（CI），模拟的阈值是设计目标，第一次 CI 可能需要调；然后上 A 对比 hy2 / rc3。

## 2026-12-20：hachimi 上 A 实测，延迟刹车门限收紧

- A 换 `v1.15.0-beta.4-ut.2`，入站 `HACHIMI-IN`（UDP 27046，`max_mbps` 50）；win 配置加「🇰🇷 <HCM>」。
- 第一轮 Waveform（各一次）：空载中位 hy2 344 / hachimi 251 / rc3 137 ms；下载多一跳 +218 / +19 / +36；上传多一跳 +0 / +66 / +19；速度 24.6/1.6、34.4/40.7、35.7/42.3 Mbps。下载达标；空载差距是路由（同一台 A，端口不同），属于第三期多端口实测选路。
- 上传 +66 ms 的原因：门限 min_rtt × 1.25 + 10 ms 在 240 ms 的路径上允许排队 70 ms。改为 min_rtt + clamp(min_rtt / 10, 10 ms, 30 ms)（用户同意）：短路径仍有 10 ms 容忍 ACK 计时噪声，长路径最多 30 ms。看的是一轮里的最小 RTT，空载抖动不会误触发。新增模拟 `TestHachimiSimLongPath`（40 Mbps、单程 120 ms、1 秒深缓冲、20 ms ACK 聚合：排队 p90 ≤ 45 ms，吞吐 ≥ 80 %；12-20 一次运行测到 45.04 ms，门限放宽到 50 ms = 30 ms 上限 + 20 ms ACK 间隔，旧门限的 70 ms 仍会失败）。
- 第一次走 test 分支（`test/hachimi-brake`）验证。
- 用户追问参数要不要开放：决定分三层（用户同意）。一、能测的就自动推算（下一步：刹车容忍度跟每轮最小 RTT 的波动走）；二、只开放一个取舍旋钮 `queue_target`（默认 30 ms，1ms–1s，两端各管自己发出的方向）；三、`experimental_congestion` 实验块（刹车比例 / 下限 / 退避、cwnd 增益、ACK 聚合上限、补偿上限、膝点阈值 / 退避，以及三个关闭开关），在 A 上改配置重启就能对比，不用每次 CI + 换内核；不是稳定接口，默认值定下来后可以删。为什么不全部开放：参数互相牵连，固定值跟不上线路随时段变化，开放后难收回。
- 模拟器的坑：首个 RTT 样本之前丢包超时只有 100 ms，单程 120 ms 的路径上所有包在 ACK 回来前就被判丢，丢掉的包的 ACK 不产生样本，于是永远卡住（BBR 和 hachimi 都只有 6.7 %）。改为没有样本时等 1 秒，同 quic-go 的初始 PTO。
- CI 的单元测试步骤现在把失败的测试和模拟的数字写进 annotations（API 读日志要管理员权限，annotations 公开）。
- `max_mbps` 多连接分配（用户提出，建议优质连接多分）：原来只有一个共享令牌桶，先到先得，一条连接按全速 pacing，另一条总遇到空桶、测得送达率低、就停在那里（模拟 9.10 对 0.56 Mbit/s）。改为每条连接一份配额，pacer 不超过配额：每 50 ms 按实际发出量重算加权 max-min，需求 = 1.25 × 发送速率 + 上限 / 32（被配额压住的连接一直要更多，新连接能起步），权重 1 − 丢包率（线上字节按上限计，丢得少的浪费少），没人要的余量按需求分掉，所以配额总和恒等于上限，单条连接拿全部；1 秒没发包的连接退出。"优质连接多分"由 max-min 本身体现：路径慢或应用用不满的连接只拿它用得了的，其余给快的；没有按 RTT 加权，因为 RTT 长不代表线路差（同一用户的连接终点相同）。

## 2026-12-20：hachimi 第二期设计：实测选路

用户同意把实测选路提前到第二期，FEC 改为第三期。依据：同一台 A、同一端口，空载延迟稳定分成约 110 ms 和约 230 ms 两档，每次新连接落到哪档像抛硬币；落到慢档，每个请求多花约 120 ms，比拥塞控制能省的多。

- 机制（已读 sagernet/quic-go `65dfae75` 源码确认）
  1. 客户端：`Conn.AddPath(transport)` 加一条新路径（新本地 socket = 新源端口），`Path.Probe` 发 PATH_CHALLENGE 等 PATH_RESPONSE，`Path.Switch` 切过去；已有的流和 UDP 会话都在同一条 QUIC 连接上，不断。切回旧路径不用重新探测，直到它被关掉
  2. 服务端：hachimi 服务端（和 sing-quic 的 hy2 一样）设了 `DisablePathManager`。这个分支在这种模式下对任何新地址来的 PATH_CHALLENGE 都回 PATH_RESPONSE，并在收到更高包号的非探测包时直接改对端地址（hy2 端口跳跃靠的就是它），不重置拥塞控制。服务端也不发 `disable_active_migration`。所以现有的 A（ut.5），甚至 hy2 服务端，都不用改
  3. 连接 ID 预算：每条路径要用服务端给的一个空闲连接 ID。客户端平时声明上限 4（3 个空闲）；开着 Chrome 伪装时声明 2，只有 1 个空闲，候选只能一条一条测。关掉的路径退还 ID，服务端再补发
- 测量
  1. 一次 Probe 只得到一个 RTT 样本（PATH_CHALLENGE 包会被填充到 1200 字节）。每个候选 socket 上反复建、测、关路径，取 `samples` 个样本，用中位数；超过 2 倍中位数的样本或重发过的算丢包
  2. 当前路径的 RTT 用连接自己的 RTT 统计，不另外探测
  3. 第一版只比 RTT 和探测丢包；切过去之后若拥塞控制测到的丢包明显更高，再切回（切回不用重测，细节留到实现）
- 决策：候选中位 RTT 比当前好 max(15 %, `margin`) 才切，和 `ut_reroute` 的规则一致。切换后旧路径留 3 个 PTO 收尾再关；落选的候选立刻关
- 何时测：连接建好后马上测一轮（首批请求先走初始路径）；之后每 `interval` 一轮，只在这条连接最近被用过时测；当前路径的平滑 RTT 持续高出自己的最小 RTT 很多时提前测。间隔放长，只在收益明确时切，避免频繁换源端口变成特征
- 切换后的拥塞控制：quic-go 迁移时只把内置控制器换成 Reno，注入的 hachimi 控制器原样保留，带着旧路径的最小 RTT 和带宽。客户端切换后重新装一个 `congestion.NewSender`（max_mbps 的配额随之换成新的一份，旧的 1 秒后自动退出）。服务端的控制器没有钩子，继续用旧状态：切到更快的路径时最小 RTT 会自然下降；切回更慢的路径（只在失败时）可能误刹车，直到 BBR 的 ProbeRTT（10 秒）刷新
- 实现要点
  1. 每个候选 socket 都走出站自己的 dialer（绑定网卡、路由标记），和主连接一样，避免 Windows 上掉进 TUN 绕圈；外面套同样的 gecko 混淆
  2. 配了 `server_ports`（端口跳跃）时，候选也可以换目标端口，路由差异更多；第一版先只换源端口，端口跳跃和选路二选一
  3. 选项（出站，第一版默认关）：`path_selection: { enabled, candidates (4), samples (3), interval (5m), margin (20ms) }`；验证通过后再考虑默认开
  4. 日志：每轮在 info 级别记各候选的中位 RTT / 丢包和是否切换；仪表盘显示放到以后
- 测试：本机回环 + 一个按客户端源端口奇偶加不同延迟的 UDP 中继，模拟两条路由；断言客户端切到快的那条、切换前后 TCP 流和 UDP 会话不断、切换后装上了新控制器
- 以后：同样的机制对 hy2 服务端也有效，可以拿来取代 `ut_reroute`（它是新建整个客户端，已有连接要等空闲才走）
- 待验证的前提：路由差异来自源端口。用户在 SFW 里断开重连（新源端口、同一目标端口 27046）时，空载延迟若在两档之间跳，就成立；不跳的话，候选必须换目标端口，A 要开端口范围
- 前提已验证（用户，12-20）：每次重启 SFW（新源端口、同一目标端口）空载延迟随机落到不同档，和 tsubasa 面板上同一服务器各股道 RTT 不同的现象一致。只换源端口就够，A 不用开端口范围
- 修订（参考 tsubasa，只借鉴思路）：原稿"每 5 分钟测一轮"太慢，改成持续测量
  1. tsubasa 的做法：会话里的路径一直开着；有流量时不承载流量的路径每 100 ms 发一个保活来测，空闲时间隔放长（`-keepalive` 15 s，随机 ±30 %）；rc.2.5 每 250 ms 重选活跃集，丢包至少 60 个样本、先扣 1.5 个标准误再比，已在用的路径余量放宽（防抖）；rc3 另外多留一条"试用"流到随机端口，明显更好才把流量挪过去，没被选中的试用流重新抽，在用的从不动，试用之间的等待随次数变长；它按方向分别测单程（对端回报），换会话（`-hop`）默认关
  2. 我们的对应：QUIC 同一时刻只有一条活动路径（不是 tsubasa 那样逐包多路分发，所以也没有乱序问题），其余是候选。`candidates` 对应 tsubasa 的试用流，不是 `-paths`；上限受服务端给的空闲连接 ID 约束（3 个；开 Chrome 伪装时 1 个）
  3. 一个已验证的路径不能再 Probe，所以每个样本 = 在同一个候选 socket 上新建一条路径、Probe、关掉（换一个连接 ID，服务端补发）。不改 quic-go、不加私有包，线上和普通 QUIC 迁移一样
  4. 节奏：连接有流量时每个候选每 `probe_interval`（默认 1 s）一个样本；空闲 30 s 后停测，有流量再恢复。当前路径用连接自己的 RTT 统计和 hachimi 控制器的丢包，不另外探测
  5. 统计：每条路径保留最近 20 个样本的滑动窗口；RTT 用中位数；超时（2 倍中位数，至少 300 ms）记为丢包，丢包率先扣 1.5 个标准误再比（同 tsubasa）
  6. 切换：每秒评估；候选中位 RTT 比当前好 max(15 %, `margin`)，丢包不比当前高 2 个百分点以上，且连续 3 次评估都成立，才切；切走的旧路径留作候选，切回免探测。12-20 实测后改：A 上两次切到探测丢包 16.7 %、9.1 % 的路径（12 个样本里丢 2 个，扣掉 1.5 个标准误就过了）。现在候选按"中位 RTT + 比当前多出的丢包每 1 % 记 10 ms"来比，当前路径的丢包只能拦住候选、不能帮候选（跑满上传时它含拥塞丢包，空闲探测看不到）
  7. 重抽：一个候选攒满 20 个样本后仍明显不如最好的那条，就关掉换一个新源端口；重抽之间的等待从 10 s 起每次翻倍，最多 5 分钟，切换成功后归零
  8. 不做：按方向测单程（PATH_CHALLENGE 只有往返）；定时整体换会话
- 选项改为：`path_selection: { enabled, candidates (3), probe_interval (1s), margin (20ms) }`；去掉 `samples`、`interval`（窗口和重抽节奏内部定）。第一版默认关
- 开销估算：3 个候选 × 每秒 1 次 × 约 1.2 KB 的探测包 ≈ 3.6 KB/s 上行，加上同样多的 NEW_CONNECTION_ID 小帧；空闲时为零
- 实现时读源码改了两处设计（12-20）
  1. 已验证、没关掉的路径可以再次 Probe，而且沿用同一个连接 ID（`addPath` 对已有路径只重置验证状态）。所以每个样本不必新建再关掉路径：每个候选一直占一个连接 ID，样本就是对同一条路径再 Probe 一次，不换 ID、没有 NEW_CONNECTION_ID 往返，开销只剩探测包本身
  2. quic-go 关闭一个 Transport（或它的 socket 读出错）时会销毁注册在上面的所有连接，而连接探测过的 Transport 永远不会注销。所以候选不能直接关：重抽时把它"停放"（关掉真实 socket，读阻塞到连接结束，写丢弃），非活动路径的 socket 读出错也停放，不让它拖垮连接；Transport 等连接结束后再关。重抽每条连接最多 64 次
  3. 握手用的初始路径没有 `quic.Path` 句柄，切走后就不能再探测或切回；之后切走的路径照设计留作候选
  4. 当前路径的 RTT：每轮取一次连接的 latest RTT，20 个的中位数；丢包用连接自己的发包、丢包计数（不只是 hachimi 控制器的丢包率）。路径探测包不进拥塞控制和 RTT 统计（quic-go 自己排除），所以探测不会干扰当前路径
  5. 测试：本机中继按客户端源端口给不同延迟（握手的端口单程 60 ms，其余 5 ms），断言切换、切换前开的 TCP 流和 UDP 会话继续可用、之后回显走快路由
  6. 第一轮 CI 两个坑：sing-quic 用单次 Transport 拨号，quic-go 给它空的源连接 ID，候选 Transport 默认 4 字节，解析不了 PATH_RESPONSE，全部丢掉；改成候选也用空 ID。之后切换成功，但 quic-go 迁移后沿用握手 socket 定下的 ECN，在候选的普通 socket 上写 ECN 直接 panic；开启选路时握手 socket 也包成普通 socket（不用 ECN），同时关掉 PMTUD（普通 socket 设不了 DF），包长停在 `initial_packet_size`

## TODO：开发定型后收敛默认值（用户，2026-12-20）

- 目标：所有选项都有合乎设计目的的默认值，最终体验是不写配置也能用好，只在有特殊需求时才改
- 范围：hachimi（`queue_target`、`experimental_congestion` 里的常量、`path_selection` 是否默认开、`candidates` / `probe_interval` / `margin`），以及 `ut_quality`、`ut_balance`、`ut_reroute` 的各项参数
- 时机：各功能的实测结束、数值不再变动之后；默认值依据实测记录，改动写进各 `docs/<feature>.md` 和示例
- `experimental_congestion` 届时要么删掉，要么把选定的值变成默认值后只留作调试入口
