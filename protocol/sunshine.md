# Sunshine 串流协议：给 hachimi 混淆用的研究

> [!IMPORTANT]
> 公网下 Sunshine 的视频包默认加密：每包 32 字节明文前缀，后面全是密文。hachimi 的 QUIC 包装进去，下行外形几乎没有代价；对不上的是上行。

决定和取舍见 [NOTES.md](NOTES.md) 2026-12-21，人格总纲见 [persona-protocol.md](persona-protocol.md)。事实都来自源码和官方文档（文末列出）；标“未确认”的没在源码里看到，不要当成事实用。

## 📍 端口和会话

- 端口（基准端口 `port` 默认 47989，改它其余端口跟着偏移）
  1. TCP：HTTPS 47984、HTTP 47989、RTSP 48010（Moonlight `Limelight.h` 的端口索引，`RtspConnection.c` 回退值）
  1. UDP：视频 47998、控制 47999（ENet）、音频 48000（Sunshine `stream.h`：偏移 9 / 10 / 11）
  1. Web 管理界面 47990（TCP），不该对公网
- 会话顺序（`RtspConnection.c` `performRtspHandshake`）
  1. HTTPS `/launch`：客户端带 `rikey`（AES 密钥）、`rikeyid`、`corever=1`；返回 `sessionUrl0`，`rtspenc://` 表示 RTSP 加密
  1. RTSP 走 TCP，每个请求一条新连接：OPTIONS → DESCRIBE → SETUP 音频 → SETUP 视频 → SETUP 控制 → ANNOUNCE → PLAY
  1. 客户端在 SETUP 音频后就开始发音频 ping，主机收到 ping 才知道往哪发 UDP
  1. 明文 RTSP 里有固定字符串：`X-GS-ClientVersion: 14`、`X-SS-Ping-Payload`、`a=x-ss-general.*`
- 被探测时（`rtsp.cpp`、`nvhttp.cpp`）
  1. RTSP：没有待开始的会话就接受连接后直接关闭，一个字节不回
  1. HTTP / HTTPS 未知路径：XML 体的 404；HTTPS 要客户端证书，配对前回配对挑战
  1. ENet 控制：对不上会话的 peer 立刻断开

## 🎞️ 视频（主机 → 客户端）

- 加密（Sunshine `stream.cpp`、文档 `wan_encryption_mode`）
  1. `wan_encryption_mode` 默认 1：客户端支持就加密；局域网 `lan_encryption_mode` 默认 0
  1. AES-GCM，密钥是 rikey；每包明文前缀 32 字节：IV 12 字节、frameNumber u32（小端）、tag 16 字节
  1. IV 是计数器，每包加一，`iv[11] = 'V'`
  1. RTP 头（12 字节）和 NV 视频头都在密文里；FEC 校验包同样加密
- 包长（`RtpVideoQueue.c`、moonlight-qt `session.cpp`、`Connection.c`）
  1. 同一 FEC 块的分片在线上等长，只有一帧最后一个数据包可以短
  1. packetSize 默认 1392；公网 IPv4 自动限到 1024，IPv6 1184；用户可手动改，按 16 字节取整
  1. FEC 默认 20%（Reed-Solomon，`fec_percentage`），码率里含 FEC
- 节奏和码率
  1. 包按帧成簇，帧率常见 60 / 120
  1. moonlight-qt 默认码率：720p60 10 Mbps、1080p60 20、1440p60 40、4K60 80
  1. 单帧 VBV：每帧大小约等于码率 ÷ 帧率

## 🎛️ 控制、音频、上行

- 控制流（UDP 47999，ENet，Moonlight 的 ENet fork）
  1. ENet 头明文：peerID u16（含标志位）、sentTime u16，命令头 4 字节
  1. 应用层加密：类型 0x0001（小端）、长度、序号 u32、tag 16 字节、密文；IV 末尾 `'C','C'`（客户端发）/ `'H','C'`（主机发）
  1. 客户端每 100 ms 发一次周期 ping（0x0200，可靠包）；输入（0x0206）每个事件一个包，立刻 flush
- 音频（UDP 48000）
  1. RTP 头明文，payload type 97；Opus 48 kHz，默认每包 5 ms（200 包/秒）
  1. AES-CBC，IV = rikeyid + RTP 序号；包长上限 1400
- 客户端发往视频、音频端口的只有 ping
  1. 每 500 ms 一个，20 字节：16 字节 payload（8 个随机字节的十六进制）+ 序号 u32 大端
  1. 旧版是 4 字节 ASCII `PING`
  1. 所以真实客户端的上行只有：两路 ping 约 4 包/秒、控制 ping 10 包/秒，加输入

## ❔ 未确认

- 视频 datagram 的准确长度：RTP 头上限、32 字节前缀是否算在 blocksize 内
- IV 第 8–10 字节的内容
- 音频 FEC 比例；`AudioPacketDuration` 什么时候不是 5 ms（低码率时可能是 20 ms）
- 输入包的实际频率（鼠标 1000 Hz 时）；静止画面时码率怎么变（重复帧）
- 这些最好拿一次真实的公网串流抓包核对：主机装 Sunshine，手机用流量跑 Moonlight，Wireshark 抓 47998–48000

## 🔗 对 hachimi 的结论

- 下行对得上
  1. 服务端发的 QUIC 包装成加密视频包：前缀 32 字节 + 密文，每包多约 2–3%
  1. 包长固定，短包只允许是一“帧”的最后一个；满载时包本来就是满的，填充只落在少数短包上
  1. 不按帧率攒包：等帧会加延迟，违背性能前提；只在包长和成簇统计上靠拢
- 上行对不上
  1. 真实客户端的上行约每秒十几个包；hachimi 下载时 ACK 每秒上千，上传时更是满速
  1. 小包（ACK）可以装成 ENet 控制包；但量和真实客户端差一个数量级
- 加密照真的做
  1. QUIC 的 Initial 包谁都能解（密钥从连接 ID 派生），所以外壳必须自己整包加密，和 gecko 一样
  1. 用 AES-GCM（密钥从密码派生），tag 是真 tag：探测包和乱码在解密前就丢掉；有 AES 指令的 CPU 上开销和 gecko 的混淆相当
- 端口
  1. 真实会话分三个 UDP 端口；第一步只用 47998 一个，控制外形的小包也走它，这是已知的不一致
  1. `path_selection` 换源端口：真实客户端一个会话不换端口，开着它也是不一致
- 握手前奏
  1. 真实会话先有 HTTPS 和 RTSP 两条 TCP，没有就直接来 UDP 是不一致；放第二步

## 第一步的实现：双向视频外形

以 1392 字节为整个 UDP 负载，不是对真实 Sunshine 包长的测量。每个 QUIC datagram 对应一个视频包，两个方向都如此；不区分 ACK、握手和大上传。保留 gecko，配置和限制见 [hachimi](../docs/hachimi.zh-CN.md)。

线格式（整数均小端）：`IV[12] | frameNumber[4] | tag[16] | ciphertext[1360]`。AES-256-GCM 用帧号的原始 4 字节做附加认证数据；明文为 `length[2] | QUIC[length] | 零填充`，`1 ≤ length ≤ 1358`。外壳不保存重放窗口，内层仍由 QUIC 处理重复包。

每个发送 codec（含候选路径）随机生成 11 字节起点。包计数从 1 开始，低 32 位作为帧号，完整计数加到起点前 8 字节（模 2⁶⁴），保留其余 3 字节，再追加 `V` 得到 IV。方向根密钥为 `HMAC-SHA256(密码原始字节, "hachimi/sunshine/v1/" + 发送方)`，发送方为 `client` 或 `server`。从 IV 前 8 字节减去帧号低 24 位（模 2⁶⁴），拼回原来的 3 字节，得到本轮 11 字节起点。用 `HMAC-SHA256(方向根密钥, 本轮起点)` 作为 AES 密钥，每 2²⁴ 包换一轮；接收端独立算出每包的密钥，不要求按序到达。

## 🪜 最初提案（短包 ENet 和删除 gecko 未采用）

- 新增 `obfs.type: "sunshine"`，实现 `quic.PacketCodec`，挂在 gecko 现在的位置
  1. 满长的包：视频外形（计数器 IV、递增的 frameNumber、AES-GCM tag、固定长度）
  1. 短包：ENet 控制外形（明文 ENet 头 + 0x0001 加密封装）
  1. QUIC 的包长上限设成视频 datagram 减去前缀，一个 QUIC 包对应一个 datagram，不分片
- 不做：TCP 前奏、三端口、按帧率攒包、上行限速
- 验收（用户）：A 上和 gecko 对比速度和负载下延迟，不能变差；Wireshark 看一段外形
- 通过后同一次提交删掉 gecko 和它的选项

## 📚 来源

- Sunshine：`src/stream.h`、`src/stream.cpp`、`src/rtsp.cpp`、`src/nvhttp.cpp`、`src/network.cpp`（github.com/LizardByte/Sunshine），配置文档 docs.lizardbyte.dev 的 configuration 页
- moonlight-common-c：`Limelight.h`、`Limelight-internal.h`、`Connection.c`、`RtspConnection.c`、`VideoStream.c`、`Video.h`、`AudioStream.c`、`ControlStream.c`、`RtpVideoQueue.c`
- moonlight-qt：`app/settings/streamingpreferences.cpp`、`app/streaming/session.cpp`
- ENet（cgutman/enet）：`include/enet/protocol.h`
- 2026-12-21 读的 master 分支，没有对应到具体版本号
