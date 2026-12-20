# 走 MASQUE 连接 Cloudflare WARP

[English](warp.md) · **简体中文**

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

所有生效的字段，上行用 Brutal。文件：[`examples/sing-box-warp.jsonc`](../examples/sing-box-warp.jsonc)。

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
