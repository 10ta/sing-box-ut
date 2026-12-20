# hachimi

[English](hachimi.md) · **简体中文**

`hachimi` 是以 hysteria2 为蓝本的一对新入站和出站：线上格式、选项和端口跳跃都相同，两端各用自己的拥塞控制（下载方向由服务端的决定）。Hysteria 2 满载时要么按固定速率发（Brutal），要么让 sing-quic 的 BBR 把瓶颈队列塞满；晚高峰实测，下载时延迟增加 BBR（任何 profile）326–375 ms，Brutal 159 ms，tsubasa rc3 54 ms。hachimi 的拥塞控制是改过的 BBR：

- 延迟刹车：不在探测时，一轮里最小的 RTT 样本仍高于最小 RTT 加它的十分之一（至少 10 ms，最多 30 ms），说明带宽估高了：估计值重置为这一轮实际送达的速率，排空队列，并减少探测（最少每 8 个周期一次）。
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
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

后续：用前向纠错补尾部丢包（会改线上格式），再按实测在多个服务端端口之间选择，取代 `ut_reroute`。
