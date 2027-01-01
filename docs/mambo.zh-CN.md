# mambo（曼波）

[English](mambo.md) · **简体中文**

`"mambo": true` 是出站的拨号选项。它把出站的 UDP 发往运行原版 [Mimic](https://github.com/hack3ric/mimic) 的服务器，每个数据报看起来像 TCP 连接里的一个报文段。适用于限速或丢弃 UDP、但不限制 TCP 的网络。Mimic 本身要求两端都是支持 eBPF 的 Linux；有了 mambo，客户端可以是 Windows 电脑、已 root 的 Android 手机或任意 Linux。

```text
hachimi outbound ─ mambo ═ TCP-shaped segments ═ Mimic ─ hachimi inbound
```

上层协议不变：密码、TLS、Meow、FEC 和 `path_selection` 照旧。每个 UDP 套接字有自己的 TCP 端口，所以 `path_selection` 的候选仍是互相独立的路径。丢失的报文段不会挡住后面的数据，mambo 也不加密、不重传。

> [!NOTE]
> 实验功能。默认关闭，不开启时不运行任何相关代码。

## 服务端

1. 安装 [Mimic 0.7.2](https://github.com/hack3ric/mimic/releases/tag/v0.7.2)，在 `/etc/mimic/eth0.conf` 中写一行，地址是网卡自己的地址，不能写 `0.0.0.0`。

   ```properties
   filter = local=203.0.113.10:27031
   ```

   ```fish
   systemctl enable --now mimic@eth0
   mimic show eth0
   ```

   请用单独的端口：普通 UDP 和真正的 TCP 在该端口上都不再可用。在服务商防火墙中放行该端口的 **TCP**。

2. 在该端口上加一个普通入站：

```json
{
  "type": "hachimi",
  "tag": "hachimi-mimic",
  "listen": "203.0.113.10",
  "listen_port": 27031,
  "users": [{ "name": "me", "password": "<PASSWORD>" }],
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
  "tls": { "enabled": true, "certificate_path": "/etc/hachimi/cert.pem", "key_path": "/etc/hachimi/key.pem" }
}
```

不用 Meow 时，启动 sing-box 要设置环境变量 `QUIC_GO_DISABLE_GSO=true`：Mimic 不能处理批量数据报。

## 客户端

```jsonc
{
  "type": "hachimi",
  "tag": "hachimi-mambo",
  "server": "example.com",
  "server_port": 27031, // 服务器上由 Mimic 接管的端口
  "mambo": true, // UDP 以 TCP 报文段的样子发出
  "password": "<PASSWORD>",
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
  "path_selection": { "enabled": true },
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

| | |
|---|---|
| 适用 | 使用 UDP 的出站：`hachimi`、`hysteria2`、`hysteria`、`tuic`、`masque-client`、没有 `listen_port` 的 `wireguard` 端点、只发往一台服务器的 `direct` |
| 每个端口 | `server_ports` 的所有端口都要在 Mimic 的过滤规则里 |
| 同一出站的 TCP | 不受影响 |
| 拒绝 | 与 `detour` 同用；Tailscale |
| 出口 | `auto_detect_interface`、`bind_interface`、`routing_mark` 和绑定地址都生效。使用 TUN 时不需要 `route_exclude_address` |
| 长度 | 比 UDP 多 12 字节。MTU 为 1500 时，IPv4 上最长 1460 字节，IPv6 上最长 1440 字节，更长的会被丢弃 |

## 平台

| 系统 | | 要求 |
|---|---|---|
| Windows x64、x86 | ✅ | 管理员权限，SFW 的服务已具备。WinDivert 驱动随 sing-box 提供 |
| Linux | ✅ | root，或 `CAP_NET_RAW` 加 `CAP_NET_ADMIN` |
| Windows ARM64 | ❌ | WinDivert 没有已签名的驱动 |
| Android 应用 | ✅ | 已授予应用 root 权限。连接由应用的 root 进程持有，`auto_redirect` 用的也是这个进程 |
| macOS、iOS | ❌ | 应用不能自己发送 TCP 报文段 |

在不支持的平台上配置仍能加载，使用该出站时才报错。它不会退回普通 UDP，所以请在旁边保留一个不带 `mambo` 的出站。

## 日志

`info` 级别下，每条连接会输出 `mambo: … established in …`。

| 日志 | 原因 |
|---|---|
| `refused the connection: no Mimic guards that port` | 应答的是 TCP 协议栈。检查服务端的过滤规则、网卡和端口 |
| `no answer from …` | 防火墙、地址错误，或网络丢弃了它 |
| `needs administrator rights`、`needs root`、`root process: …` | 见[平台](#平台) |
| `the network adapter merges incoming segments` | Windows：关闭该网卡的接收段合并，在管理员 PowerShell 中运行 `Disable-NetAdapterRsc -Name "Ethernet"` |
| `dropping a datagram of … bytes` | MTU 太小 |
| 连接已建立，但出站不通 | 与不用 mambo 时一样，核对密码、`obfs`、`fec` 和 `tls.server_name` |

如果所在网关也对同一端口运行 Mimic，连接会反复被重置：换一个不在网关过滤规则中的端口。

和 UDP 套接字一样，mambo 自己丢弃的数据报也会报告发送成功，上层协议只会当成线路丢包。要区分两者，启动 sing-box 时设置环境变量 `SING_BOX_MAMBO_METER=1`：`info` 级别下，每条连接每 5 秒和关闭时各输出一行 `mambo_meter …`，是建立以来的累计值，格式为 `数据报数/字节数`：

| 字段 | 数据报 |
|---|---|
| `req` | 交给 mambo 的。始终等于下面各项之和，到 `senderr` 为止 |
| `submit` | 系统已接收，之后仍可能被系统丢弃 |
| `pending` | 正在等连接建立 |
| `mtu` | 太长 |
| `full`、`expired`、`abandoned` | 等连接建立时：排队太多、等得太久、连接关闭 |
| `window`、`backoff` | 服务端窗口用完；上一条连接刚断开不久 |
| `senderr` | 系统拒绝发送，例如队列已满 |

`ctrl_ok` 和 `ctrl_err` 是不带数据的段。`rx_enq` 和 `rx_full` 是收到后已排队、队列已满的数据报，`rx_merge` 和 `rx_bad` 是无法使用的段。Android 上连接在 root 进程里，变量要对它生效。

## 工作原理

在 Windows 上，sing-box 自带的 WinDivert 在 TCP 协议栈之前截取这一条连接的报文段，一个已绑定的套接字占住端口。在 Linux 和 Android 上，由处于 repair 模式的套接字占住端口，发送用 raw 套接字，接收用 packet 套接字。不改防火墙规则和路由，sing-box 结束后不留任何东西，只是 Windows 可能仍保持驱动加载。

[mambo-compat.md](mambo-compat.md) 列出 Mimic 的每项行为及其来源和测试。
