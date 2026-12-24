# manbo（曼波）

[English](README.md) · **简体中文**

把 Hachimi 的 UDP 送到运行原版 [Mimic](https://github.com/hack3ric/mimic) 的服务器，支持 Linux、Windows 和已 root 的 Android。

```text
Hachimi client → 127.0.0.1:27129 → manbo ═ TCP-shaped segments ═ Mimic → Hachimi server
```

> [!IMPORTANT]
> 实验性工具。目前只在 Linux 的网络命名空间中测过，公网和其他平台都还没有测，见[状态表](#-局限与路线)。

## 💡 为什么

有些网络限制 UDP 而不限制 TCP。Mimic 把 UDP 伪装成 TCP，但两端都要有支持 eBPF 的 Linux。manbo 是给其他设备用的小客户端，服务端仍是原版 Mimic。sing-box、Hachimi、Meow、FEC 和选路都不变，只改客户端拨往的地址。

每个本机源端口对应一个独立的 TCP 端口，所以 `path_selection` 的候选仍是互相独立的路径。manbo 只看到外层 UDP 数据报，不接触密码、密钥和证书，不重传，也不加密。

如果 Linux 客户端能运行 Mimic，优先直接用 Mimic：它在内核里工作，也不需要本机转发地址。

## 🚀 快速开始

示例中服务器为 `203.0.113.10`，网卡为 `eth0`，端口为 27031，证书域名为 `example.com`。命令在 fish 中以 root 运行。

1. **服务端。** 安装 [Mimic 0.7.2](https://github.com/hack3ric/mimic/releases/tag/v0.7.2)，在 `/etc/mimic/eth0.conf` 中写一行。请用单独的端口：加了这条过滤规则后，普通 UDP 和真正的 TCP 在该端口上都不再可用。

   ```properties
   filter = local=203.0.113.10:27031
   ```

   ```fish
   systemctl enable --now mimic@eth0
   mimic show eth0
   ```

   `mimic show` 会列出这条规则。在服务商防火墙中放行 TCP 27031。

2. **服务端。** 把[配置](#-配置)中的入站加入 sing-box 并重启。

3. **客户端。** 先检查，再运行。`check` 不发送任何数据。

   ```fish
   ./manbo check -remote 203.0.113.10:27031
   ./manbo run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031
   ```

   `check` 应只输出 `ok` 行。`run` 会输出 `ready: 127.0.0.1:27129 -> 203.0.113.10:27031 …`，表示本机入口已打开，不表示服务器已响应。

4. **客户端。** 按[配置](#-配置)把出站指向 `127.0.0.1:27129`，保留 `tls.server_name`，然后启动 sing-box。加 `-v` 时，manbo 会为每条路径输出 `established in …`。

## 📦 安装

用 [go.mod](go.mod) 指定的 Go 版本构建，或下载 `manbo` 工作流运行后的 `manbo` 产物。在本目录执行：

```fish
env CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o manbo ./cmd/manbo
env CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o manbo.exe ./cmd/manbo
env CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o manbo-android ./cmd/manbo
```

**Linux。** 需要 `CAP_NET_ADMIN` 和 `CAP_NET_RAW`，不改防火墙规则和路由。作为服务运行时，写入 `/etc/systemd/system/manbo.service`：

```ini
[Unit]
Description=manbo: Hachimi over Mimic
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/manbo run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031
DynamicUser=yes
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW
NoNewPrivileges=yes
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

**Windows（AMD64）。** 需要管理员权限。从 [WinDivert-2.2.2-A.zip](https://github.com/basil00/WinDivert/releases/download/v2.2.2/WinDivert-2.2.2-A.zip) 取出 `x64\WinDivert.dll` 和 `x64\WinDivert64.sys`，放在 `manbo.exe` 旁边，目录应只有管理员可写。manbo 会核对它们的哈希。`check` 不加载它们；`run` 在打开第一条路径时安装已签名的 WinDivert 驱动。

```powershell
.\manbo.exe check -remote 203.0.113.10:27031
.\manbo.exe run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031
```

**Android（ARM64，已 root）。** 使用与 Linux 相同的套接字。SELinux 保持 enforcing；如果 `check` 失败，说明不支持该设备。

```fish
adb push manbo-android /data/local/tmp/manbo
adb shell su -c "chmod 755 /data/local/tmp/manbo"
adb shell su -c "/data/local/tmp/manbo check -remote 203.0.113.10:27031"
adb shell su -c "/data/local/tmp/manbo run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031"
```

## 🔧 配置

服务端配置，同 [examples/server.json](examples/server.json)。证书和密码与普通 Hachimi 服务端相同。不用 Meow 时，启动 sing-box 要设置环境变量 `QUIC_GO_DISABLE_GSO=true`，因为 Mimic 不能处理批量数据报。

```json
{
  "log": { "level": "info", "timestamp": true },
  "inbounds": [
    {
      "type": "hachimi",
      "tag": "hachimi-mimic",
      "hachimi_trace": true,
      "listen": "203.0.113.10",
      "listen_port": 27031,
      "users": [{ "name": "me", "password": "<PASSWORD>" }],
      "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
      "tls": {
        "enabled": true,
        "certificate_path": "/etc/hachimi/cert.pem",
        "key_path": "/etc/hachimi/key.pem"
      }
    }
  ],
  "outbounds": [{ "type": "direct", "tag": "direct" }]
}
```

客户端配置，同 [examples/client.json](examples/client.json)。`route_exclude_address` 使 manbo 自己的包不进入 TUN；发往该服务器的其他流量也因此不走代理。没有 TUN 入站时不需要它。

```json
{
  "log": { "level": "info", "timestamp": true },
  "inbounds": [
    {
      "type": "tun",
      "tag": "tun-in",
      "address": ["172.19.0.1/30"],
      "auto_route": true,
      "strict_route": true,
      "route_exclude_address": ["203.0.113.10/32"]
    }
  ],
  "outbounds": [
    {
      "type": "hachimi",
      "tag": "hachimi-manbo",
      "hachimi_trace": true,
      "server": "127.0.0.1",
      "server_port": 27129,
      "password": "<PASSWORD>",
      "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
      "path_selection": { "enabled": true },
      "tls": { "enabled": true, "server_name": "example.com" }
    }
  ],
  "route": { "auto_detect_interface": true, "final": "hachimi-manbo" }
}
```

| `manbo run` 的选项 | 默认值 | 含义 |
|---|---|---|
| `-listen` | 必填 | 本机 UDP 入口；只能是回环地址，地址族与 `-remote` 相同 |
| `-remote` | 必填 | 服务器的 IP 地址和端口，也是唯一的目的地 |
| `-interface` | 按路由 | 使用指定网卡 |
| `-mark` | 无；Android 为 `0x20000` | 发出的包的路由标记。Android 的默认值绕过 VPN |
| `-windivert` | `manbo.exe` 所在目录 | 两个 WinDivert 文件的位置 |
| `-v` | 关 | 记录每条路径，每 5 秒输出一次计数 |

`check` 接受除 `-listen` 和 `-v` 以外的相同选项。一个进程只对应一台服务器；要连第二台，再运行一个。

> [!WARNING]
> 本机入口没有认证。设备上的任何程序都能通过它发送数据报，但只能发往 `-remote`。Hachimi 服务端仍会认证客户端。

## 🧠 工作原理

每个数据报变成一个报文段，比 UDP 多 12 字节，带有合理的 TCP 头。它不是字节流：丢失的报文段不会阻塞后面的数据，由 QUIC 修复丢失。1392 字节的 Meow 满包在 IPv4 上是 1432 字节，在 IPv6 上是 1452 字节。超过 MTU 的数据报会被丢弃并记录，不会分片。

- **Linux 和 Android：** 处于 repair 模式的 TCP 套接字占住端口，使内核不会应答。发送用 raw 套接字，接收用 packet 套接字。进程结束后全部消失。
- **Windows：** 一个已绑定的套接字占住端口。WinDivert 只截取这一条连接的报文段。

没有连接的路径在 60 秒后关闭，没有数据的连接在 600 秒后关闭，最多 256 条路径。换网或睡眠恢复后，连接会重新建立。

[COMPAT.md](COMPAT.md) 列出 Mimic 的每项行为、来源和测试，以及 manbo 的不同之处。

## 📁 项目结构

```text
cmd/manbo/                 commands, local entry, paths, counters
internal/mimic/            wire format and connection state, no I/O
internal/mimic/mimictest/  model of the peer, for tests
internal/backend/          Linux and Android, Windows
examples/                  the configurations above
test/                      tests against the original Mimic and sing-box
```

## 🔨 开发

```fish
go vet ./...
go test -count=1 -race ./...
python3 test/check-docs.py /usr/bin/sing-box
python3 test/interop.py ./manbo
python3 test/e2e.py ./manbo /usr/bin/sing-box
```

最后两条需要 root、Linux、带内核模块的 Mimic 0.7.2、iproute2、ethtool 和 nftables，并在自己的网络命名空间中运行。`interop.py` 让 manbo 与原版 Mimic 互通。`e2e.py` 在其上运行开启 Meow、FEC 和选路的 Hachimi，并触发切路；`--carrier mimic` 用同样方法测量原版客户端。每个脚本成功时以 `PASS` 结尾。`manbo` 工作流会运行以上全部检查，不发布任何内容。

## ❓ 常见问题

| 现象 | 原因与处理 |
|---|---|
| `refused (no Mimic on that port?)` | 应答的是 TCP 协议栈。检查服务端 Mimic 的过滤规则、网卡和端口 |
| `timed out` | 没有应答：防火墙、地址错误，或网络丢弃了它 |
| 连接已建立，但 sing-box 不通 | 与不用 manbo 时一样，核对密码、`obfs`、`fec` 和 `tls.server_name` |
| 位于自身运行 Mimic 的网关之后，反复出现 `reset by the peer` | 网关把这些报文段当成了自己的。换一个不在网关过滤规则中的服务器端口 |
| `reserve a TCP port`、`TCP_REPAIR` | 缺少 root 或上述两项权限 |
| `the system merges incoming segments` | Windows：关闭该网卡的接收段合并（RSC） |
| `dropping a datagram of … bytes` | 路径的 MTU 太小 |
| sing-box 无法绑定，或 `run` 提示地址已被占用 | `-listen` 的端口被其他程序占用，两处一起换成别的端口 |

manbo 不会退回普通 UDP。请在配置中保留原生出站，用于对照和回退。

**回退：** 先切到原生出站，停止 sing-box 或等待其连接结束，再停止 manbo。Linux 和 Android 上不留任何东西。Windows 上驱动可能仍处于加载状态；如果没有其他程序使用 WinDivert，可用 `sc stop WinDivert` 和 `sc delete WinDivert` 移除。在服务端删除那条过滤规则，并重启 `mimic@eth0`。

## 🚧 局限与路线

| 平台 | 状态 | 证据或还缺什么 |
|---|---|---|
| Linux AMD64，隔离环境 | 通过 | `manbo` 工作流中的 `interop.py` 和 `e2e.py` |
| Linux，公网 | 未测 | 一台客户端和一台服务器 |
| Windows AMD64 | 未测 | 真机：驱动、TUN 开与关、睡眠 |
| Windows ARM64 | 受阻 | WinDivert 2.2.2 没有已签名的 ARM64 驱动 |
| Android ARM64，Wi-Fi | 未测 | 已 root 的设备 |
| Android ARM64，蜂窝网络 | 未测 | 已 root 的设备 |

- 只支持 Mimic 的默认选项：无填充，无 `max-window`。
- 本机源端口关闭后再次使用时，对应的 TCP 端口不变，与普通 UDP 的表现相同。
- 不解析域名：`-remote` 必须是 IP 地址。

## 📄 许可

manbo 属于 sing-box-ut，使用其[许可证](../../LICENSE)。

| 组件 | 许可证 | 用途 |
|---|---|---|
| [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) v0.50.0 | BSD-3-Clause | 编译进程序 |
| [WinDivert](https://github.com/basil00/WinDivert) 2.2.2 | LGPL-3.0 或 GPL-2.0 | Windows 上的独立文件，本仓库不分发 |
| [Mimic](https://github.com/hack3ric/mimic) 0.7.2 | GPL-2.0-only | 服务端；没有使用其代码 |
