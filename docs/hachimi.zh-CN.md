# hachimi

[English](hachimi.md) · **简体中文**

`hachimi` 是基于 QUIC 的代理入站和出站。客户端控制上传，服务端控制下载。两端使用改进的 BBR：

- 延迟刹车：不在探测时，连续两轮里最小的 RTT 样本都高于最小 RTT 加它的十分之一（至少 10 ms，最多 `queue_target`，默认 30 ms），且送达速率低于估计值，说明带宽估高了：估计值降到实际送达的速率，每次最多降 15%，排空队列，并减少探测（最多跳过 4 个周期）。两端都开 `fec` 时改看单程排队，下载不会被同时进行的上传拖慢。
- 小流量不拉低带宽估计：发送时在途数据不到半个带宽时延积的包，按应用受限处理。
- 丢包补偿：发送速率 = 增益 × 带宽 / (1 − p)。p 只用排空阶段发出的包测（低于容量，丢的是线路的包，不是自己挤掉的），上限 25 %。
- 限速器识别：探测阶段的包明显比巡航阶段丢得多（多 5 个百分点且超过 2 个标准误）时，估计值封顶在巡航阶段实际送达的速率，并减少探测（最少每 64 个周期一次）；某次探测没有多丢，就解除封顶。成串的丢包按较少的观测次数计；连续丢 16 个以上是线路中断，不计入。
- 稳态在途数据最多 1.5 BDP（BBR 是 2），ACK 聚合的补偿最多再加 0.25 BDP。
- 每 10 秒重新测量最小 RTT 时，在途数据保留半个 BDP（BBR 只留 4 个包，传输会停两个往返）。往返时间连续两轮达到原来的 1.75 倍，说明路径变长，立即重测，最多每 5 秒一次。
- 新连接的速率和窗口每个往返放大到 2.885 倍，直到占满线路，与 BBR 相同。
- 重新连接后，若往返时间在上次的一半到两倍之间，服务端从上次速度的一半开始发，上次速度按同一用户、同一地址（IPv6 按 /64）记录。速度和丢包率保留 10 分钟，只存在内存里。无需配置，客户端不用升级。
- `max_mbps`：可选的速率上限，单位 Mbit/s，按线上字节计，同一个入站（服务端发出的）或出站（客户端发出的）的所有连接共用。都想多要的连接平分，按 1 − 各自丢包率加权；用不满一份的连接（路径更慢、应用空闲或流量小）只拿它要的，余下的归其它连接；只有一条连接时它拿全部。每 50 ms 按各连接实际发出的量重算一次。
- 两端都开 `fec` 时，发送端会自己找上限：线路满了丢的包会被修复包掩盖，修复包又让线路更挤。丢包明显多于线路自身的丢包时，速率降到略低于实际送达的值；没有改善就撤回，有改善再逐步放开。无需配置，`max_mbps` 照常生效。快线路上的下载要求客户端也升级到这个版本：旧版回报丢包太慢，此时不设这个上限。

和 hysteria2 选项的区别：没有 `up_mbps`、`down_mbps`、`ignore_client_bandwidth`、`bbr_profile`、`brutal_debug`、`realm`。`obfs` 只支持 `meow`，不支持 `gecko` 和 `salamander`。两端都不混淆时，hachimi 和 hysteria2 可以互连（hachimi 服务端负责下载方向的拥塞控制，不用 Brutal）。`ut_reroute` 暂不适用于 hachimi。

**Meow v1** 是 Hachimi 独立的变长 UDP 封装。两端升级后，在下面的入站和出站同时设置 `"obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" }`。两端使用相同的高熵随机密钥，例如 32 个随机字节的 Base64 文本；不要复用用户密码。不接受旧类型别名，不自动回退。若需分批升级，先在另一个端口部署新入站，再切换客户端。

每个 QUIC 数据报使用 AES-256-GCM 独立认证加密，两个方向分别派生密钥。UDP 负载比内层多 36 字节，最多 1392 字节，不填充短包、不攒包。包长和时序仍可见。Meow 将内层包长限制在 1356 字节以内，默认关闭路径 MTU 探测；启用 Chrome 模式时，QUIC 可能选择更小的初始包长。传送最大包时，普通 IPv4 / IPv6 路径的 MTU 至少需要 1420 / 1440 字节。非 Chrome 模式下，若路径静默丢弃 1392 字节的 UDP 负载，默认握手就可能超时，不只是大流变慢。

**小 MTU 路径（可选）**：在入站和出站的 `obfs` 对象里都加 `"adaptive_mtu": true`，出站顶层加 `"disable_chrome_parrot": true`（否则 Chrome 会覆盖初始大小）。不能同时设置非零的 `initial_packet_size`。只适用于 Meow，默认关闭。两端分别从内层 1200 字节起步，由 QUIC 在确认探测成功后增大包长，UDP 负载不超过 1392 字节。路径至少要容纳 **1236 字节 UDP 负载**，即普通 IPv4 / IPv6 的 IP MTU 至少 1264 / 1284 字节，额外隧道开销另算。此选项不能解决所有传输中途 MTU 突降的问题。

**前向纠错（实验）**：在入站和出站的 `obfs` 对象里都加 `"fec": true`。只适用于 Meow，不能与 `adaptive_mtu` 或 `server_ports` 同用，可以与 `path_selection` 同用，未开启的一端无法与开启的一端互通。修复包穿插在 QUIC 包之间发出，每个都覆盖最近 60 毫秒内发出的全部包（最多 240 个），接收端可直接重建丢失的包，不必等一次往返。两端各自统计收到方向的丢包并回报对端，对端据此决定修复包数量。有数据到达时，还会回报包的到达时间，最多每 20 毫秒一次，发送端由此得知自己这个方向的排队。修复包的数量：干净线路少发，丢包多时多发，按该丢包率加测量误差的余量，使 99.5% 的情况能补齐。一个包发出 6 毫秒后，它的修复包已经发出；小于 128 字节的包可能是确认包，给 10 毫秒。到时后面没有新包，就把成串的丢包也算进去。对端是旧版时，仍按最多 64 个包一组发修复包，小于 128 字节的包不加修复，无需设置。修复包计入 `max_mbps`：到时立即发出，后续数据等额度补足再发。启用 `hachimi_trace` 时服务端跟踪日志附带 `fec` 计数。待完善项见 [protocol/NOTES.md](../protocol/NOTES.md)。

若显式禁用路径 MTU 探测或平台不支持，发送端保持小包。启用选路或端口跳跃时，客户端也保持小包。线上格式仍为 Meow v1；新旧端可以互通，但只升级一端不能保证反向包通过窄路径。建议先升级服务端，回滚时移除新增字段并恢复原 Chrome 设置，再重连。

`max_mbps` 按连接对端地址族计入基本 IP/UDP 头（IPv4 为 28 字节，IPv6 为 48 字节），另计 Meow 的 36 字节。不含额外隧道头，也不是对握手填充、分片和全部控制包的逐包抓包计费。

`stream_receive_window`（默认 8 MB）限制一条流在途和未读的数据，`connection_receive_window` 限制所有流加起来的量；两端各自设置自己收的方向。连接窗口默认是流窗口的 6 倍：暂停的下载会占满自己的流窗口，未读数据一旦超过连接窗口的四分之三，所有流都不再前进。6 倍时，暂停 4 条下载，其余的仍有余量。手动设置连接窗口时也应保持这个比例。只有真正积压的数据才占内存。

服务端（`inbounds`）：

```json
{
  "type": "hachimi",
  "tag": "hachimi-in",
  "hachimi_trace": false,
  "accept_log_report": false,
  // "log_report_listen": "127.0.0.1:27048", // 客户端的 http_client 把日志发到这里；只能是本机地址
  "listen": "::",
  "listen_port": 443,
  "users": [{ "name": "me", "password": "<PASSWORD>" }],
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" },
  "max_mbps": 50,
  "tls": { "enabled": true, "certificate_path": "/etc/hachimi/cert.pem", "key_path": "/etc/hachimi/key.pem" }
}
```

客户端（`outbounds`）：

```jsonc
{
  "type": "hachimi",
  "tag": "hachimi-out",
  // "hachimi_trace": true, // 仅跟踪此出站
  "server": "example.com",
  "server_port": 443,
  // "server_ports": ["20000:20100"], "hop_interval": "30s", // 端口跳跃，同 hysteria2
  "password": "<PASSWORD>",
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" }, // 不要混淆就省略
  // "max_mbps": 0, // 客户端发出的速率上限，Mbit/s，按线上字节；0 = 不限
  // "queue_target": "30ms", // 客户端发出方向上，延迟刹车最多容忍的排队；越小延迟越低，速度可能略降
  // "handshake_ports": 2, // 新连接同时从几个源端口握手，1-4；1 为关闭
  // "log_report": { "name": "phone", "all": false }, // 把日志发给服务端，服务端要开 accept_log_report
  // "path_selection": { "enabled": true }, // 测量其它源端口，换到明显更快的路由；不能和 server_ports 同用
  // "download": { "server_port": 8443, "mambo": false }, // 下载单独用一条连接
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## TCP 流怎样结束

- **下载中断**：目标连接出错断开时，已收到的数据先送完，应用随后收到连接重置，而不是正常结束，不会把半个文件当成完整下载。需要两端都用 `meow`、都是支持此行为的版本，并在客户端设 `disable_chrome_parrot: true`；条件不满足时仍按正常结束处理，和 hysteria2 一样。应用的连接须是系统的 TCP 连接；TUN 的 gVisor 协议栈不支持。
- **半关闭**：应用发完请求、关闭自己的发送方向后，仍能收到完整响应。需要两端都是支持此行为的版本，与 `obfs` 和 Chrome 模式无关。

## 上下行分离

设置 `download` 后，客户端用两条连接，和 XHTTP 的 `download` 一样：出站自己的服务器和拨号选项用于上传，`download` 指定下载走哪里。两条都可以走普通 UDP 或 [`mambo`](mambo.zh-CN.md)，任意组合，也可以相同。

| 字段 | 默认 | 含义 |
|---|---|---|
| `server` | 与出站相同 | 下载用的服务器地址 |
| `server_port` | 必填 | 下载用的端口 |
| `mambo` | `false` | 不沿用出站的设置 |

其余设置（密码、`obfs`、`tls`、`max_mbps`、`path_selection` 和其他拨号选项）都写在出站上，两条共用；下载要用不同的值时，见[下载单独设置](#下载单独设置)。服务端不用加设置，只要两个端口各有一个入站，用户和 `obfs` 相同，并在同一个进程里。Mimic 接管的端口只能给 `mambo` 用，所以两种混搭需要两个入站。

- 每条都是完整的连接，各自握手，各有拥塞控制、FEC 和选路。下载的确认包走下载那条连接：下载用普通 UDP 时，仍有少量 UDP 上行。
- 两条同时建立，服务端按一个只在加密层内出现的随机 ID 配对。任何一条建不起来或断开，另一条也随之结束，不会退回单条连接。
- 两端都要用支持此选项的版本。服务端太旧时报 `the server does not support download on a connection of its own`，出站不可用。
- 不能与 `server_ports` 同用。

### 下载单独设置

两个入站的混淆密码、证书或限速不同时，在 `download` 里再写一份。都可省略；写了的对象整个替换出站上的同名对象，不逐项合并，也不影响上传。

| 字段 | 省略时 | 写上时 |
|---|---|---|
| `obfs` | 同出站 | 与下载入站一致，包括 `fec`。不能用它关掉混淆 |
| `tls` | 同出站 | 验证下载入站的证书；没写 `server_name` 时用下载的服务器地址 |
| `path_selection` | 同出站 | `{}` 为关闭 |
| `handshake_ports` | 同出站 | 1–4 |
| `queue_target`、`experimental_congestion` | 同出站 | 只管客户端在下载连接上发出的那一点 |
| `max_mbps` | 和上传合用一个限额 | 自己的限额，`0` 为不限。仍是客户端发出的；下载本身由服务端入站的 `max_mbps` 限制 |
| `dialer` | 同出站 | 拨号选项，如 `detour`、`bind_interface`、`domain_resolver`。`mambo` 只写在 `download` 里，写进 `dialer` 会报错 |

密码、`network`、Chrome 模式和 QUIC 窗口没有单独设置。旧版本不认这些字段，会拒绝整份配置：退回旧版前，先删掉它们，并把两个入站改回相同的设置。

### 两台入口，一处出口

两条连接可以从不同的机器进来：A 收上传，B 出下载，再由其中一台（或第三台 C）运行两个 hachimi 入站。配对表在进程内存里，所以两个入站必须在同一个进程；别的机器只转发 UDP，用 sing-box 自带的 `direct` 入站即可。

| 出口 | 上传 | 下载 | 只转发的机器 |
|---|---|---|---|
| A | 客户端 → A → 目标 | 目标 → A → B → 客户端 | B |
| B | 客户端 → A → B → 目标 | 目标 → B → 客户端 | A |
| C | 客户端 → A → C → 目标 | 目标 → C → B → 客户端 | A、B |

主要是下载就让 B 出口，大流量不绕路；主要是上传就让 A 出口。B 出口时，A 上的完整配置（地址换成自己的）：

```json
{
  "log": { "level": "info" },
  "inbounds": [
    {
      "type": "direct",
      "tag": "relay-up",
      "listen": "10.30.0.11",
      "listen_port": 27031,
      "network": "udp",
      "udp_timeout": "5m",
      "override_address": "10.30.0.12",
      "override_port": 27033
    }
  ],
  "outbounds": [{ "type": "direct", "tag": "out" }],
  "route": { "final": "out" }
}
```

B 上是两个普通的 hachimi 入站：27033 收 A 转来的上传，27032 直接给客户端下载。客户端的 `server`、`server_port` 填 A 的 27031，`download` 填 B 的 27032，`tls.server_name` 对应 B 的证书。`test/hachimi-split-lab.py generate` 能一次生成全套配置。

- 转发机没有密码和证书，也解不开内容。它的端口不验证来源，用防火墙只放行自己的客户端；出口的后端端口只放行转发机。
- 出口看到的来源是转发机的地址。按来源 IP 写的规则、日志和限速会把所有客户端当成一个；重新连接时参考的“上次速度”也按用户加地址记，同一用户的几台设备会共用。
- 每个源端口在转发机上各占一个套接字，所以选路照常有效。`udp_timeout`（默认 5 分钟）到期的，要等下一个新来源出现才回收，最多保留 1024 个。映射被回收后客户端不用重连，出口会跟随新端口。
- 某一段不通时，两条连接约 30 秒后一起结束，恢复后下一个请求重新配对。不会改走另一台。
- 走 `mambo` 的那条，它的**入口机**要运行 Mimic；转给出口的已经是普通 UDP。这台机器如果只做转发，启动它的 sing-box 时要设环境变量 `QUIC_GO_DISABLE_GSO=true`：Mimic 不能处理批量数据报，不设的话下载变慢，大的 UDP 包到不了。不能用 TCP 反向代理代替。
- 换出口要重新生成并同时替换所有机器的配置。撤掉转发机前，先把客户端改回直连同一进程的两个端口，确认新连接正常。

## 多端口握手

新连接从 `handshake_ports` 个源端口各发起一次握手，彼此错开 10 ms，用最先完成的那个（和 Happy Eyeballs，RFC 8305，对地址的做法一样）。这样只有每个端口都丢包时才要等超时；路由随源端口变化时，最先回应的通常也是快的线路。只有这一条去认证，其余完成握手后关闭。

| 字段 | 默认 | 含义 |
|---|---|---|
| `handshake_ports` | `2` | 1–4，写在出站上；`1` 为关闭。没设 `obfs` 又开着 Chrome 模式时默认 `1`：握手在外面看得见，而浏览器不会同时开几条 |

普通 UDP 和 [`mambo`](mambo.zh-CN.md) 用同一套规则，`download` 的两条连接各自适用，也可以和 `path_selection` 或 `server_ports` 同用。只用于客户端，服务端用任何 hachimi 或 hysteria2 都行。每多一个端口，每条新连接多一次服务端 TLS 握手（CPU 1–2 ms），开 `fec` 时来回合计多 25–40 KB。丢包很重，或线路快慢随源端口差很多时，可以调大。

## 睡眠之后，和服务器没有声音时

客户端没有单独的选项，两个时限都由 `idle_timeout`（默认 30 秒）和 `keep_alive_period`（默认 10 秒）推出：

- 空闲超时把设备睡眠的时间也算进去。那时服务器早已关闭连接，客户端一醒来就关掉它，应用马上重连，不用再等一次空闲超时。
- 一个半保活周期（15 秒）没有收到任何包时，连接要先回应一次才接新请求，代价是一个来回。三个来回（0.1–1 秒）内没有回应，就在旁边另开一条，谁先通用谁。两条都不通时，旧连接保留到空闲超时。

服务器不用改：客户端问的是再认证一次，Hysteria 2 服务器同样会回答。

## 实测选路

同一个服务端端口，路由可能只因客户端源端口不同而不同。开了 `path_selection`，客户端在连接旁边多开几个候选 socket（新源端口），用 QUIC 路径探测逐个测量，把连接迁到明显更快的那条上。流和 UDP 会话不断：还是同一条 QUIC 连接，只是换了路径。服务端须与所选封装兼容；Meow 要求两端都用 Hachimi。

- 测量：连接有流量时，每个候选每 `probe_interval` 探测一次（来回各约 1.2 KB）；按轮检查 TCP 和 UDP 的业务收发，单向上传和小包也算；新候选每 100 ms 探测一次，直到样本够用，好让落在慢线路上的握手几秒内换走；连续 30 s 无业务后暂停，恢复收发后下一轮再测。探测、ACK 和保活不算业务。每个候选只算最近 20 次探测：RTT 取中位数，没回应的（超过 2 倍中位数，至少 300 ms）算丢包。当前路径用连接自己的流量测：RTT 取最近 12 次读数的下四分位，丢包取连接自己的。两端都开 `fec` 时，RTT 扣除连接自己在去往服务端方向上的排队，丢包按线路两个方向实际丢的算，包括 FEC 修回来的。
- 切换：候选的中位 RTT，加上探测丢包比当前路径每高 1 % 记 10 ms，比当前路径好 15 % 且至少 `margin`，并且连续 3 次评估（每轮一次）都成立。切换后客户端换一个新的拥塞控制器；已探测的旧路径留作候选，初始握手路径除外。
- 重抽：一个候选测满 20 次后仍明显不如最好的路径，就换一个新源端口；重抽最多每 10 s 一次，每次翻倍到 5 min，切换后归零。所有候选都有 8 次回应、却没有一个比当前路径好时，也按同样的间隔重抽，只留最好的一个；否则候选和当前路径一样慢的连接会一直停在那里。旧端口静默约 5 s 后，服务端才有位置给新端口。
- 日志：每次切换和有流量时每分钟一次摘要记在 info 级别；每轮记在 debug。

| 字段 | 默认 | 含义 |
|---|---|---|
| `enabled` | `false` | 打开 |
| `candidates` | `1` / `3` | 默认开启 Chrome 模式，只能用 1 个候选。设置 `disable_chrome_parrot: true` 后默认 3 个，可选 1–3 个 |
| `probe_interval` | `1s` | 每个候选两次探测的间隔（100ms–1m） |
| `margin` | `20ms` | 切换至少要省的 RTT（0–1s） |

不能和 `server_ports`（端口跳跃）同用，只用于客户端。开启后连接不用 ECN 和路径 MTU 探测（quic-go 迁移后沿用连接最初的 ECN 设定，而候选 socket 不能打 ECN 标记、不能设 DF），包长保持该模式的初始值；Meow 自适应模式下客户端固定为内层 1200 字节。

```json
{
  "type": "hachimi",
  "password": "<PASSWORD>",
  "path_selection": { "enabled": true, "candidates": 1, "probe_interval": "1s", "margin": "20ms" },
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## 卡顿日志

打开 `hachimi_trace` 后，客户端把每个"最后一次写出后等了 3 秒以上"的 TCP 流记在 info 级别：等的可能是服务端回复（服务端已连上目标），也可能是数据。等待结束时（数据到了或流关了）才记，并写出这段时间整条连接的收发，以及拥塞控制器的状态：

```text
stall: stream to example.com:443: data 8.2s after its last write (the request; server reply after 0.3s); connection over the last 8.5s: received 2104 packets (2650 KiB), sent 380, lost 2; rtt latest 96ms smoothed 98ms; sender probe_bw bw 41.0 …
```

收到其他流的数据只能说明连接仍有活动，不能单凭这条日志断定目标或隧道故障。长轮询也可能触发记录。用 `grep stall:` 查找。

一次 TCP `Write` 超过 3 秒还没返回，客户端在下一次 500 ms 采样时记 `stall: TCP write pending`，同一轮合并多条；返回时记 `stall: TCP write finished` 和写入字节数、错误。它和等目标回复是两种计时。大块写入即使一直在传也可能耗时很长；结合 `QUIC tx/rx` 看整条连接是否仍在收发。切路后的 `after switch` 还会报告每轮已返回的 TCP 写入字节数（不等于远端确认量）。QUIC 计数不含外壳。

服务端记同一条流的另一半。`stall: target example.com:443: answered 8.20s after the last data for it; connected in 0.10s`（或 `closed …, no answer`）表示目标网站慢；客户端记了等待而服务端没有记，就查隧道。使用 `download` 时，同一条 TCP 连接的两条流先后到达相差 1 秒以上会记 `stall: pair: …`：服务端要等两条都到齐才连接目标，也才记下这条连接。

**连接跟踪**：在要排查的 Hachimi 入站或出站顶层（与 `tag` 同级）设 `"hachimi_trace": true`，重载配置后重连。两端独立，日志级别需允许 `info`。默认关闭。它是所有诊断日志的唯一开关：`trace:`、`event:`、`stall:` 和切路后的 `after switch`。路径切换和每分钟的选路摘要始终记录。

每行都写明是哪条连接：`c=1a2b3c4d role=up`。使用 `download` 时，两条连接共用一个 `c`，两端相同，`role` 为 `up` 或 `down`；不使用时 `c` 只在本端有效，`role` 为 `both`。`tx`、`rx` 都从记录的这一端看。

```text
event: open c=1a2b3c4d role=up local=192.0.2.7:50123 peer=203.0.113.5:27031 outer=0.16s quic=0.32s auth=0.15s
trace: c=1a2b3c4d role=up win=5.0 tx=24.1 rx=0.3 sent=11900 recv=2100 tx_net=13800/410/395 … rtt=151 rtt_min=148 mode=probe_bw bw=25.0 pacing=25.0 … limit=window:12,pacing:88 worst=14:07:43.5,tx,9%,120/1330
trace: detail c=1a2b3c4d role=up why=tx_loss at=14:07:43.5 from=14:07:38.0 step=0.5 tx=24.0,24.2,… tx_lost=… rtt=… limit=p,p,w,…
event: close c=1a2b3c4d role=up by=timeout life=93.1s sent=61203344 received=1822101 reason="timeout: no recent network activity"
```

`trace:` 每行覆盖 5 秒，对齐到整 5 秒，方便和另一端及其他记录对时间。两个方向都不足 32 KiB 的窗口不记；但在一个达到 256 KiB 的窗口之后，仍会记 3 个安静窗口。所有数值都是该窗口内的增量：

| 字段 | 含义 |
|---|---|
| `win` | 窗口长度，秒 |
| `tx`、`rx` | QUIC 流量，Mbit/s，不含外层封装 |
| `sent`、`recv`、`lost` | QUIC 包数；`lost` 是 FEC 没修回来的 |
| `late` | 发送端判为丢失、后来又到达的包 |
| `tx_net`、`rx_net` | 开启 FEC 时：到达/丢失/重建的数据报，由接收端统计。`tx_net` 由对端每 2 秒回报，下载时每 0.2 秒 |
| `tx_runs`、`rx_runs` | 连续丢包按长度分档：1、2–3、4–7、8–15、16–31、32 及以上 |
| `tx_miss`、`rx_miss` | 最终缺失的源包：没收到修复包 / 修复包不够 |
| `tx_kib`、`rx_kib` | UDP 负载：源包/修复包/其余 |
| `rtt`、`rtt_min` | 平滑 RTT 和最小 RTT，毫秒 |
| `mode` 至 `backoff` | 窗口结束时拥塞控制器的状态；速率单位 Mbit/s，`cwnd`、`inflight` 单位 KiB |
| `loss`、`queue` | 发送时补偿的丢包率（%）；两端都开 `fec` 时，本端发送方向的排队（ms） |
| `limit` | 本端发送在等什么，按时间占比（%）：`data`（没有数据可发）、`flow`（有数据，但对端的接收窗口满了）、`window`（窗口）、`pacing`（配速）、`cap`（`max_mbps` 或 `selfcap`） |
| `selfcap` | 开启 FEC 时：发送端自己找到的上限，Mbit/s；没有上限时不显示 |
| `worst` | 丢包最多的一秒：开始时刻、方向、比例、丢失/总数 |

某一秒丢包达到 10%（至少 100 个包）、平滑 RTT 超过最小值两倍或出现 `stall:` 时，`trace: detail` 按每 0.5 秒一个值列出前后共 10 秒。每条连接 30 秒内最多一次。

`event: fail` 写明停在哪一步：`dial`（没有套接字）、`outer`（`mambo` 的 TCP 握手）、`quic`（QUIC 握手没完成）、`auth`（认证）。`rx` 是收到的字节数。Android 的外层握手在另一个进程里，因此计入 `quic`。`handshake_ports` 多于 1 时，`event: open` 里的 `port=2/3` 是用上的那个端口，时间从第一个端口发起时算；全部失败才记一次失败。`event: close` 的 `by` 为 `local`（本端）、`peer`（对端）、`timeout`（超时）或 `network`（网络）。

客户端 TCP 流关闭且已读至少 64 KiB 时记 `trace: fec_close`，每条在用路径每秒最多一次。`read` 和 `open` 是该流读取量和打开时长，不代表请求完成时间。`path_udp_bytes`、`rebuilt` 是该时段整条路径的增量，含并发流；切路时只标 `path_changed`，不跨路径相减。

### 在服务端看客户端日志

手机上的日志只留几分钟。打开 `log_report` 后，客户端把日志行经隧道发给服务端，由服务端写进自己的日志。两端默认都关闭：

- 服务端：在 Hachimi 入站顶层（与 `tag` 同级）设 `"accept_log_report": true`。
- 客户端：在 Hachimi 出站顶层（与 `tag` 同级）设 `"log_report": { "name": "phone", "all": false }`。`name` 用来区分设备，1–32 个字母、数字、`-`、`_`、`.`。

```text
client: phone/3f2a connected, there c=5c6d7e8f role=both, here c=1a2b3c4d role=both; its clock is 2.9s behind
client: phone/3f2a #17 2026-01-31T06:59:47.123+08:00 INFO[0042] outbound/hachimi[hachimi-out]: event: open c=5c6d7e8f …
```

第一行每条连接记一次，把两端对这条连接的叫法对上，并比较两端的时钟（差值里含半个来回）。其余各行带客户端自己的时间和编号。`3f2a` 代表程序的一次运行，编号在其中递增：断号是丢了日志，重号是同一行又发了一次。

| `all` | 发送的内容，到 `debug` 级为止 |
|---|---|
| `false` | 和这个出站、它的拨号器（`mambo`，Android 上含 root 进程）、网络变化有关的行 |
| `true` | 整个进程的日志，包含其他所有出站访问的目标。只在短时间排查时用 |

节点不通时，它自己的日志也发不出去。为此可以给 `log_report` 加上 `http_client` 和 `url`：出站连不上，或者连接因没有声音被放弃之后，等了 15 秒的日志改走这条路发到 `url`；重新连上后，仍走自己的连接。

- 服务端：在一个 Hachimi 入站里，与 `accept_log_report` 同级设 `"log_report_listen": "127.0.0.1:27048"`。只接受本机地址：它不验证来者身份，只有经这台服务器的代理过来的请求才到得了。服务端的路由要允许代理用户访问 127.0.0.1。
- 客户端顶层：`"http_clients": [{ "tag": "log", "detour": "another-node" }]`。`detour` 是到同一台服务器、走别的协议的另一个出站，或一组这样的出站。
- 客户端的 Hachimi 出站：`"log_report": { "name": "phone", "all": false, "http_client": "log", "url": "http://127.0.0.1:27048/" }`。

这样送到的行写作 `client: phone/3f2a over http #18 …`。`detour` 也不通时什么都发不出，日志留在内存里。

不受客户端 `log.level` 影响；但 `log.disabled` 打开时没有日志可发。同时打开 `hachimi_trace`，其中才有 `trace:`、`event:`、`stall:`。

客户端不写磁盘。内存里最多攒 1 MiB，满了先丢最旧的；没有连接时发生的事，等下一条连接补发。服务重启后还在，进程退出就没了。客户端不会为了发日志去建连接。服务端没有表示接收就什么都不发，所以旧服务端和 Hysteria 2 不受影响。日志里有这个出站访问的目标，只对自己的服务端使用。服务端只收已认证的客户端，合计每秒最多 32 KiB。

### 两端合一的证据

查问题时，只看一端的日志不够；两端的日志各有各的时钟和叫法。打开 `evidence` 后，客户端不再发日志行，只发固定字段的记录，服务端把它们和自己的记录写进同一个文件。两端默认都关闭，并且要先开 `hachimi_trace`。

服务端：`evidence_file`。下载走独立连接时，两个入站写同一个文件。只做转发的机器什么都不用配。

```json
{
  "inbounds": [
    {
      "type": "hachimi",
      "tag": "hachimi-in",
      "hachimi_trace": true,
      "evidence_file": "/var/lib/sing-box/evidence.jsonl",
      "listen": "::",
      "listen_port": 443,
      "users": [{ "name": "me", "password": "<PASSWORD>" }],
      "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
      "tls": { "enabled": true, "certificate_path": "/etc/hachimi/cert.pem", "key_path": "/etc/hachimi/key.pem" }
    }
  ]
}
```

客户端：在 `log_report` 里设 `evidence`。不使用 `name`，也不接受 `all`、`http_client`、`url`：只走已认证的连接这一条路。

```json
{
  "outbounds": [
    {
      "type": "hachimi",
      "tag": "hachimi-out",
      "hachimi_trace": true,
      "log_report": { "evidence": true },
      "server": "example.com",
      "server_port": 443,
      "password": "<PASSWORD>",
      "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
      "path_selection": { "enabled": true },
      "tls": { "enabled": true, "server_name": "example.com" }
    }
  ]
}
```

复现问题，再让连接空闲约十秒，等客户端发来这一阶段的结尾，然后在服务端执行：

```sh
hachimi-evidence export /var/lib/sing-box/evidence.jsonl --output hachimi-evidence-field.json
```

它先打印五件事：跑了什么、业务对不对、哪项没达标、什么还不能判断、下一步补什么。文件里有每条结论引用的记录（[格式](../test/hachimi-evidence.schema.json)）。Debian 包自带这个命令；其他环境用 [`scripts/hachimi-evidence.py`](../scripts/hachimi-evidence.py)，只需要 Python 3.9。

| 记录 | 回答什么 |
|---|---|
| `open`、`fail`、`close` | 哪条连接建成了，各阶段用了多久，谁断的、为什么，断开时已多久没收到包：两条腿里哪条先断由此看出 |
| `link`、`pair` | 客户端的哪条连接对应服务端的哪条，两条腿是否都在 |
| `stream` | 一条 TCP 连接两端各自的业务字节、到达时间，下载怎么结束的 |
| `sum`、`path`、`seal` | 每条腿的业务、QUIC、FEC 累计值；切路发生在哪里；一个阶段的结尾 |
| `batch`、`received` | 客户端的记录编到几号，丢了多少，上报本身花了多少 |

- **不含：** 内容、访问目标、地址、端口、服务器名、密码、用户名和设备名、错误原文。带有别的东西的记录不会写进文件。
- **缺失不等于零：** 中间有缺口、没收到结尾、客户端什么都没发，结果都是证据 `INCONCLUSIVE`，不会算成业务失败。
- **回答不了：** 内容是否正确（实验网以外没人核对）、IP 层字节、单向延迟、UDP 会话的字节数，以及再也没连上的客户端遇到的失败。
- **限度：** 记录沿用 `log_report` 的队列、连接和限速，连接空闲时不发送。单条流的记录一次最多 40 条，之后每秒 4 条，超出的只计数。文件到 32 MiB 改名为 `.1`，更早的那份删除。
- **旧服务端**照常应答或不应答，收不到任何记录。协商只是在加密的认证请求里多一个词。
- **停用和清理：** 去掉这两个选项并重载，再执行 `rm -f /var/lib/sing-box/evidence.jsonl /var/lib/sing-box/evidence.jsonl.1`。服务端运行时也可以删，它会另建新文件。

### 本机测量

在组装好的源码树中运行下方本机测试。它们不是公网测速；对比性能时另跑一轮不带 `-race` 的测试。

- `TestWireMeter`：每种封装各做 8 MiB 下载、上传和双向传送。统计双向 UDP 负载和包数，含握手，不含 IP/UDP 头。
- `TestUploadAcrossSwitch`：慢转快、快转慢、丢包、回切和候选失效。按服务端实际读取计算最长停顿（达到 3 s 判失败）及各段吞吐，另报同连接小流回显 p99。检查原 TCP 流及服务端 UDP 会话。
- `TestPathActivity`：持续约 36 s 的单向上传、每 7 s 一次的单字节交互、纯探测暂停及 UDP 恢复。直接数候选 socket 发包。
- `TestPathLimits`：在 IPv4 和可用的 IPv6 回环上，对照无混淆、固定和自适应 Meow（关闭 Chrome 模式）。按 12 Mbit/s 限制 8 MiB 上传，预热后统计双向 UDP 负载、估算 IP 层上行、有效吞吐及同步回显 p99。分别对 1392 和 1391 字节的 UDP 负载上限做 3 次独立认证（每次 1.2 s），双向静默丢弃超长包。
- `TestMeowAdaptiveMTU`：双向静默丢弃超长 UDP 包，验证 1235 字节下限以下的失败、1236–1392 字节范围的 TCP 回显与 4096 字节 UDP 分片回显。
- `TestLoadedFirstByte`：在已认证的同一条连接上，四条大流各传 2 MiB，分别测上传、下载。两端都限 12 Mbit/s，每 25 ms 新建一条短流，统计从拨流到收到首个业务字节的 p95/p99 及大流总吞吐。对照 `stream_startup` 开关，剔除第一条大流完成后的样本。

```sh
HACHIMI_METER=1 go test -race -count=1 -v -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/ -run '^Test(WireMeter|UploadAcrossSwitch|PathActivity|PathLimits|MeowAdaptiveMTU|LoadedFirstByte)$'
```

### 两台入口的实验网

- `python3 -I test/hachimi-split-lab.py smoke --binary ./sing-box`：三种出口各在本机回环跑一遍，几秒钟，只说明配置能通。
- `python3 -I test/hachimi-split-net.py --binary ./sing-box`（root）：A、B、C、客户端、目标各在一个网络命名空间，链路有延迟和丢包。逐项检查内容、目标看到的来源、两条腿各自切路、转发机的端口映射、断线和重启。`--family 6` 为 IPv6；带 M 的组合要用 `--mimic` 指定 Mimic，否则记为 `NOT RUN`。加 `--complete` 时，点名要测却没测成的也算失败；按设计测不了的（`mambo` 自己选端口，所以不测它的换路）不算。测不支持 `download` 独立设置的旧程序要加 `--old-binary`。`--self-test` 只检查工具本身，不需要 root。
- `python3 -I test/hachimi-evidence-lab.py --binary ./sing-box --output results`（root）：一次下载、一次单腿中断后恢复、一次客户端在最后一批上报前被结束。只留服务端的文件，由它生成的报告必须分得清这三种情况。`--self-test` 不需要 root。
- `python3 -I test/hachimi-split-eval.py --binary ./sing-box --output results`（root）：在同一套实验网里测量。不写 `--scenario` 时测首次请求、100 KiB、1 MiB、双向同传，以及每秒 50 个 160 字节的 UDP 包。更长的场景见 `--help`：32 MiB、空闲、32 条流、单腿中断、切路、客户端换地址。`--self-test` 只检查工具本身，不需要 root。

它们只在隔离环境里运行，不能说明公网上的表现。

#### 测量结果怎么看

每次运行都有单独的实验网和目录，目录名是随机的 run ID。`run.json` 是数字（[格式](../test/hachimi-split-eval.schema.json)、[示例](../test/hachimi-split-eval.example.json)），`packets.csv` 是客户端链路上每个包的时间和长度，`trace.log` 是去掉地址的客户端 trace。`summary.json` 汇总同类运行并列出 run ID，`--summarize results` 可以重新打印。不保存内容、地址、密钥和目标。

| 结果 | 含义 |
|---|---|
| `PASS` | 内容正确，抓包完整；单腿中断或切路之后新发的包两个方向都能到，直到最后一秒 |
| `FAIL` | 看 `stage` 和 `reason`，知道断在哪一步 |
| `INCONCLUSIVE` | 能用，但抓包有丢失、合并或来源不明的包，机器自身停顿超过 2% 的时间，或者次数太少，不能下结论；单腿中断或切路之后，继续发包不足 3 秒也算 |
| `NOT RUN` | 缺条件，例如没有 Mimic |

- `full` 是两端都开 FEC 并开选路。`--variant full no-fec` 加上不开 FEC 的对照，[NOTES](../protocol/NOTES.md) 的 UDP 验收需要它；两边各跑满 3 次（`--repeat 3`）才下结论。没达标只打印，加 `--accept` 才算命令失败；加 `--complete` 时，任何一次运行不是 `PASS`，或者点名要测却缺条件没跑，也算失败。
- 丢包（`--loss`、`--udp-loss`）只加在客户端链路上，每个方向一次。每条链路双向各限 `--rate` Mbit/s，延迟 5 ms。运行顺序按 `--seed` 随机。要比较数字就用 `--jobs 1`，同时跑会互相抢 CPU。
- 业务、QUIC、Meow、IP 四层字节分开计，都在客户端统计。QUIC 只算正在用的那条连接；握手竞速落选的端口和候选端口只出现在 IP 字节里。Meow 取自 trace，有取整，不含安静的时段。`other_way_ip_bytes` 是同一条连接反方向的全部流量，不只是确认包。
- UDP 延迟是单程的：所有进程在同一台机器上，共用一个时钟。p99 只算到达的包。
- 包属于哪条腿由入口地址决定，不看外观。别人能不能识别这些流量没有测，结论未知。

### 双层隧道实验

在 Linux 的 `work/` 内运行。需要 Python 3、iproute2、util-linux、IPv6、`/dev/net/tun` 和可用的用户/网络命名空间。脚本只在隔离的 veth 上抓包，临时记录时间、端口和长度；不连接外部服务器。两个 TUN 各套一层 IPv4/UDP，合计增加 56 字节。用户态队列单程延迟 8 ms、排队上限 65 ms，下行 60 Mbit/s，上行由 `--up` 指定。

每种地址族分别对照无混淆、固定和自适应 Meow，关闭 Chrome 模式。每组认证 3 次，成功后上传 2 MiB，客户端限 6 Mbit/s。输出有效吞吐、满载回显 p99、双向 UDP 字节，以及抓包测得的内层 IP 和最外层 IP 速率。与 `max_mbps` 对照时看内层；外层含隧道额外开销。外层 MTU 1410 时内层只有 1354，固定 Meow 的最大包放不下。实验不代表公网表现。

实验子进程默认设 `QUIC_GO_DISABLE_GSO=1`，让无混淆对照组和两种封装都按单包发送。不影响正常运行的程序。要复现固定版 quic-go 的 Plain 回退竞态，在 `go test -c` 后加 `-race`，并在第二条 Python 命令前加 `QUIC_GO_DISABLE_GSO=0`。

```sh
go test -c -o ./hachimi-lab.test -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/
python3 -I ../test/hachimi-lab.py ./hachimi-lab.test --mtu 1410 --up 8
python3 -I ../test/hachimi-lab.py ./hachimi-lab.test --mtu 1500 --up 4
```

## 调参

`queue_target`（两端都有，时长，默认 `30ms`，1ms–1s）：这一端发出方向上，延迟刹车最多容忍的排队。服务端的管下载，客户端的管上传。调小，满载时延迟更低，丢包或抖动大的线路上速度可能略降；调大，能多用一些深缓冲。

`experimental_congestion`（两端都有）：覆盖拥塞控制的其余常量，用于实测对比，不用重新编译。不是稳定接口：默认值定下来后字段可能改名或删除。没写的字段用默认值。

| 字段 | 默认 | 含义 |
|---|---|---|
| `brake_queue_share` | `0.1` | 容忍的排队占最小 RTT 的比例（0–1） |
| `brake_queue_min` | `10ms` | 容忍的排队下限（不超过 `queue_target`） |
| `brake_max_backoff` | `4` | 刹车后探测退避，增益周期数 |
| `cwnd_gain` | `1.5` | 稳态 cwnd 增益，BDP（1–3） |
| `ack_height_max_bdp` | `0.25` | ACK 聚合补偿上限，BDP（0–1） |
| `loss_max_rate` | `0.25` | 丢包补偿的丢包率上限（0–0.5） |
| `knee_min_extra_loss` | `0.05` | 探测包比巡航包多丢多少算限速器（0–0.5） |
| `knee_max_backoff` | `64` | 识别出限速器后探测退避，增益周期数 |
| `stream_startup` | `false` | 将新 TCP 流与常规流放在同一紧急度的两个队列，交替发送；常规流之间继续轮转 |
| `disable_brake` | `false` | 关闭延迟刹车 |
| `disable_loss_compensation` | `false` | 关闭丢包补偿 |
| `disable_knee` | `false` | 关闭限速器识别 |

`stream_startup` 只影响本端发送：出站管上传，入站管下载。每条 TCP 流各方向的前 32 KiB（含请求或响应头）走新流队列，够放下一个小页面；跨过的那次写入在此处拆开，其余转入常规队列，之后不再重置。不按端口、目标或包长识别业务，不改变 UDP。交替提供的是发送机会，不是固定带宽保证，重传仍由 QUIC 控制。

```json
{
  "type": "hachimi",
  "queue_target": "20ms",
  "experimental_congestion": { "brake_queue_share": 0.05, "disable_knee": true }
}
```

## Meow v1 数据报格式

UDP 负载依次为 16 字节随机盐、4 字节大端序号、1–1356 字节密文和 16 字节 GCM 标签。每个发送实例独立生成盐，序号从 0 开始，写入失败也不回收，发送 2²⁴ 包后换盐并归零。服务端同一监听器共享一个发送序列；每条候选路径使用独立实例。

使用 HKDF-SHA256 派生 32 字节密钥。输入是 `obfs.password` 的 UTF-8 原始字节，不解码 Base64；salt 是本轮盐，info 按发送端选择 `hachimi/meow/v1/client` 或 `hachimi/meow/v1/server`。nonce 为盐的末 8 字节拼接 4 字节序号；附加认证数据为头部 20 字节。接收端按包验证，允许乱序，仅缓存认证成功的密钥。外层没有独立的重放窗口或前向保密，仍须验证 TLS 证书和用户身份。互操作向量见 `TestMeowVector`。

[Hachimi 待做清单](../protocol/NOTES.md)
