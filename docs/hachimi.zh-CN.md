# hachimi

[English](hachimi.md) · **简体中文**

`hachimi` 是以 hysteria2 为蓝本的一对新入站和出站：默认沿用其线上格式和端口跳跃，两端各用自己的拥塞控制（下载方向由服务端的决定）。Hysteria 2 满载时要么按固定速率发（Brutal），要么让 sing-quic 的 BBR 把瓶颈队列塞满；晚高峰实测，下载时延迟增加 BBR（任何 profile）326–375 ms，Brutal 159 ms，tsubasa rc3 54 ms。hachimi 的拥塞控制是改过的 BBR：

- 延迟刹车：不在探测时，一轮里最小的 RTT 样本仍高于最小 RTT 加它的十分之一（至少 10 ms，最多 `queue_target`，默认 30 ms），说明带宽估高了：估计值重置为这一轮实际送达的速率，排空队列，并减少探测（最少每 8 个周期一次）。
- 丢包补偿：发送速率 = 增益 × 带宽 / (1 − p)。p 只用排空阶段发出的包测（低于容量，丢的是线路的包，不是自己挤掉的），上限 25 %。
- 限速器识别：探测阶段的包明显比巡航阶段丢得多（多 5 个百分点且超过 2 个标准误）时，估计值封顶在巡航阶段实际送达的速率，并减少探测（最少每 64 个周期一次）；某次探测没有多丢，就解除封顶。
- 稳态在途数据最多 1.5 BDP（BBR 是 2），ACK 聚合的补偿最多再加 0.25 BDP。
- `max_mbps`：可选的速率上限，单位 Mbit/s，按线上字节计，同一个入站（服务端发出的）或出站（客户端发出的）的所有连接共用。都想多要的连接平分，按 1 − 各自丢包率加权；用不满一份的连接（路径更慢、应用空闲或流量小）只拿它要的，余下的归其它连接；只有一条连接时它拿全部。每 50 ms 按各连接实际发出的量重算一次。

和 hysteria2 选项的区别：没有 `up_mbps`、`down_mbps`、`ignore_client_bandwidth`、`bbr_profile`、`brutal_debug`、`realm`。`obfs` 支持 `gecko` 和 `meow`，仍不支持单独的 `salamander`。两端都不混淆或都用相同的 Gecko 设置时，hachimi 和 hysteria2 可以互连（hachimi 服务端负责下载方向的拥塞控制，不用 Brutal）。`ut_reroute` 暂不适用于 hachimi。

**[Meow v1](../protocol/meow.md)** 是 Hachimi 独立的变长 UDP 封装。两端升级后，在下面的入站和出站同时设置 `"obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" }`。两端使用相同的高熵随机密钥，例如 32 个随机字节的 Base64 文本；不要复用用户密码。不要设置 Gecko 专用的 `min_packet_size` 或 `max_packet_size`。不接受旧类型别名，不自动回退。若需分批升级，先在另一个端口部署新入站，再切换客户端。

每个 QUIC 数据报使用 AES-256-GCM 独立认证加密，两个方向分别派生密钥。UDP 负载比内层多 36 字节，最多 1392 字节，不填充短包、不攒包。包长和时序仍可见。仅在此模式下将内层包长限制在 1356 字节以内并关闭路径 MTU 探测；启用 Chrome 模式时，QUIC 可能选择更小的初始包长。传送最大包时，普通 IPv4 / IPv6 路径的 MTU 至少需要 1420 / 1440 字节。`max_mbps` 的计量包含封装开销。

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

```jsonc
{
  "type": "hachimi",
  "tag": "hachimi-out",
  "server": "example.com",
  "server_port": 443,
  // "server_ports": ["20000:20100"], "hop_interval": "30s", // 端口跳跃，同 hysteria2
  "password": "<PASSWORD>",
  "obfs": { "type": "gecko", "password": "<OBFS_PASSWORD>" }, // gecko 或 meow；不要混淆就省略
  // "max_mbps": 0, // 客户端发出的速率上限，Mbit/s，按线上字节；0 = 不限
  // "queue_target": "30ms", // 客户端发出方向上，延迟刹车最多容忍的排队；越小延迟越低，速度可能略降
  // "path_selection": { "enabled": true }, // 测量其它源端口，换到明显更快的路由；不能和 server_ports 同用
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## 实测选路

同一个服务端端口，路由可能只因客户端源端口不同而不同：在一处部署上，每条新连接随机落到约 110 ms 或约 230 ms。开了 `path_selection`，客户端在连接旁边多开几个候选 socket（新源端口），用 QUIC 路径探测逐个测量，把连接迁到明显更快的那条上。流和 UDP 会话不断：还是同一条 QUIC 连接，只是换了路径。服务端不用改，hachimi 和 hysteria2 服务端都会回应探测并跟着客户端走。

- 测量：连接有流量时，每个候选每 `probe_interval` 探测一次（来回各约 1.2 KB）；30 s 没有流量就停，有流量再恢复。每个候选只算最近 20 次探测：RTT 取中位数，没回应的（超过 2 倍中位数，至少 300 ms）算丢包。当前路径用连接自己的 RTT 和丢包。
- 切换：候选的中位 RTT，加上探测丢包比当前路径每高 1 % 记 10 ms，比当前路径好 15 % 且至少 `margin`，并且连续 3 次评估（每轮一次）都成立。切换后客户端换一个新的拥塞控制器；旧路径留作候选。
- 重抽：一个候选测满 20 次后仍明显不如最好的路径，就换一个新源端口；重抽最多每 10 s 一次，每次翻倍到 5 min，切换后归零。
- 日志：每次切换和有流量时每分钟一次摘要记在 info 级别；每轮记在 debug。

| 字段 | 默认 | 含义 |
|---|---|---|
| `enabled` | `false` | 打开 |
| `candidates` | `3` | 候选 socket 数，1–3；开着 Chrome 伪装时（没设 `disable_chrome_parrot`）只能 1，因为它只给服务端留一个空闲连接 ID |
| `probe_interval` | `1s` | 每个候选两次探测的间隔（100ms–1m） |
| `margin` | `20ms` | 切换至少要省的 RTT（0–1s） |

不能和 `server_ports`（端口跳跃）同用，只用于客户端。开启后连接不用 ECN 和路径 MTU 探测（quic-go 迁移后沿用连接最初的 ECN 设定，而候选 socket 不能打 ECN 标记、不能设 DF），包长保持 `initial_packet_size`（默认 1252；多数线路 1350 可用）。

```json
{
  "type": "hachimi",
  "password": "<PASSWORD>",
  "path_selection": { "enabled": true, "candidates": 3, "probe_interval": "1s", "margin": "20ms" },
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## 卡顿日志

客户端把每个"最后一次写出后等了 3 秒以上"的 TCP 流记在 info 级别：等的可能是服务端回复（服务端已连上目标），也可能是数据。等待结束时（数据到了或流关了）才记，并写出这段时间整条连接的收发，以及拥塞控制器的状态：

```text
stall: stream to example.com:443: data 8.2s after its last write (the request; server reply after 0.3s); connection over the last 8.5s: received 2104 packets (2650 KiB), sent 380, lost 2; rtt latest 96ms smoothed 98ms; sender probe_bw bw 41.0 …
```

等待期间连接一直在收数据，说明是目标慢（网站回得晚）；什么也没收到或丢包很多，说明是隧道的问题。长轮询（服务端有消息才回的请求，比如聊天软件）也会记下它的等待。用 `grep stall:` 可以找出全部。

一次 TCP `Write` 超过 3 秒还没返回，客户端在下一次 500 ms 采样时记 `stall: TCP write pending`，同一轮合并多条；返回时记 `stall: TCP write finished` 和写入字节数、错误。它和等目标回复是两种计时。大块写入即使一直在传也可能耗时很长；结合 `QUIC tx/rx` 看整条连接是否仍在收发。切路后的 `after switch` 还会报告每轮已返回的 TCP 写入字节数（不等于远端确认量）。QUIC 计数不含外壳。

要测实际 UDP 负载，在组装好的源码树中运行下方命令。它在本机分别下载、上传和双向传送 8 MiB，统计双向 UDP 字节与包数（含握手，不含 IP/UDP 头），另测切路中持续上传与小流回显。它不是公网测速。

```sh
HACHIMI_METER=1 go test -count=3 -v -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/ -run '^Test(WireMeter|UploadAcrossSwitch)$'
```

## 调参

`queue_target`（两端都有，时长，默认 `30ms`，1ms–1s）：这一端发出方向上，延迟刹车最多容忍的排队。服务端的管下载，客户端的管上传。调小，满载时延迟更低，丢包或抖动大的线路上速度可能略降；调大，能多用一些深缓冲。

`experimental_congestion`（两端都有）：覆盖拥塞控制的其余常量，用于实测对比，不用重新编译。不是稳定接口：默认值定下来后字段可能改名或删除。没写的字段用默认值。

| 字段 | 默认 | 含义 |
|---|---|---|
| `brake_queue_share` | `0.1` | 容忍的排队占最小 RTT 的比例（0–1） |
| `brake_queue_min` | `10ms` | 容忍的排队下限（不超过 `queue_target`） |
| `brake_max_backoff` | `8` | 刹车后探测退避，增益周期数 |
| `cwnd_gain` | `1.5` | 稳态 cwnd 增益，BDP（1–3） |
| `ack_height_max_bdp` | `0.25` | ACK 聚合补偿上限，BDP（0–1） |
| `loss_max_rate` | `0.25` | 丢包补偿的丢包率上限（0–0.5） |
| `knee_min_extra_loss` | `0.05` | 探测包比巡航包多丢多少算限速器（0–0.5） |
| `knee_max_backoff` | `64` | 识别出限速器后探测退避，增益周期数 |
| `disable_brake` | `false` | 关闭延迟刹车 |
| `disable_loss_compensation` | `false` | 关闭丢包补偿 |
| `disable_knee` | `false` | 关闭限速器识别 |

```json
{
  "type": "hachimi",
  "queue_target": "20ms",
  "experimental_congestion": { "brake_queue_share": 0.05, "disable_knee": true }
}
```

后续：把同样的实测选路用到 hysteria2 出站，取代 `ut_reroute`；再用前向纠错补尾部丢包（会改线上格式）。
