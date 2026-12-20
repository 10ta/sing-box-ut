# hachimi

[English](hachimi.md) · **简体中文**

`hachimi` 是以 hysteria2 为蓝本的一对新入站和出站：线上格式、选项和端口跳跃都相同，两端各用自己的拥塞控制（下载方向由服务端的决定）。Hysteria 2 满载时要么按固定速率发（Brutal），要么让 sing-quic 的 BBR 把瓶颈队列塞满；晚高峰实测，下载时延迟增加 BBR（任何 profile）326–375 ms，Brutal 159 ms，tsubasa rc3 54 ms。hachimi 的拥塞控制是改过的 BBR：

- 延迟刹车：不在探测时，一轮里最小的 RTT 样本仍高于最小 RTT 加它的十分之一（至少 10 ms，最多 `queue_target`，默认 30 ms），说明带宽估高了：估计值重置为这一轮实际送达的速率，排空队列，并减少探测（最少每 8 个周期一次）。
- 丢包补偿：发送速率 = 增益 × 带宽 / (1 − p)。p 只用排空阶段发出的包测（低于容量，丢的是线路的包，不是自己挤掉的），上限 25 %。
- 限速器识别：探测阶段的包明显比巡航阶段丢得多（多 5 个百分点且超过 2 个标准误）时，估计值封顶在巡航阶段实际送达的速率，并减少探测（最少每 64 个周期一次）；某次探测没有多丢，就解除封顶。
- 稳态在途数据最多 1.5 BDP（BBR 是 2），ACK 聚合的补偿最多再加 0.25 BDP。
- `max_mbps`：可选的速率上限，单位 Mbit/s，按线上字节计，同一个入站（服务端发出的）或出站（客户端发出的）的所有连接共用。都想多要的连接平分，按 1 − 各自丢包率加权；用不满一份的连接（路径更慢、应用空闲或流量小）只拿它要的，余下的归其它连接；只有一条连接时它拿全部。每 50 ms 按各连接实际发出的量重算一次。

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

```jsonc
{
  "type": "hachimi",
  "tag": "hachimi-out",
  "server": "example.com",
  "server_port": 443,
  // "server_ports": ["20000:20100"], "hop_interval": "30s", // 端口跳跃，同 hysteria2
  "password": "<PASSWORD>",
  "obfs": { "type": "gecko", "password": "<OBFS_PASSWORD>" }, // 只有 gecko；不要混淆就省略
  // "max_mbps": 0, // 客户端发出的速率上限，Mbit/s，按线上字节；0 = 不限
  // "queue_target": "30ms", // 客户端发出方向上，延迟刹车最多容忍的排队；越小延迟越低，速度可能略降
  "tls": { "enabled": true, "server_name": "example.com" }
}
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

后续：用前向纠错补尾部丢包（会改线上格式），再按实测在多个服务端端口之间选择，取代 `ut_reroute`。
