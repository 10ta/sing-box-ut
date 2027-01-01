# 质量测试、分组与通路检查

[English](groups.md) · **简体中文**

一次 URL 测试只测一个请求。在丢包的线路上，延迟最低的节点可能恰好最不稳。**质量测试**经一个节点依次发多次请求，记录失败率、中位延迟、p90 延迟和抖动（p90 − 中位）。会多路复用的节点（hachimi、hysteria2、anytls 等）一次测试只用一条到服务器的连接。在它之上有两个组选项，只有本仓库的内核认识，官方内核会拒绝。

- `urltest` 组的 `ut_quality`：每轮检查改为质量测试，按分数 = p90 + 失败率 × `loss_penalty` 选节点，仍以 `tolerance` 防抖。成员劣化期间不被选用：连续两轮失败率超过 `degrade_loss`，或某一轮全部失败。不配 `ut_quality` 时，行为和上游完全一样。
- 新的组类型 `ut_balance`：每个网站（注册域名，如 `example.co.uk`；没有域名时用 IP 地址）总是走同一个成员，在质量测试达标的成员之间用 rendezvous 哈希选出。不同网站分散到不同成员上，用于同一台服务器的多个协议：每个协议只承载一部分流量，某个协议或端口被封时，它承载的网站会挪到其余成员上。只有掉出的成员上的网站会挪动，其他网站不动。没有成员达标时，用最好的那个。已经建立的连接从不中断，也不能手动选成员。对按 IP 地址的封锁和统计没有帮助：所有成员连的仍是同一台服务器。
- `hysteria2` 出站的 `ut_reroute`：检查它走的通路。路由器按地址和端口的哈希把流量分到并行的链路上，所以同一台服务器，换一个源端口可能从 95 ms 变成 340 ms；hysteria2 客户端把所有连接都放在一条 QUIC 连接里，它的 socket 抽到哪条路由，就一直用到这条连接关闭。每次检查新开 `candidates` 条连接，每条用一个新 socket，和当前这条同时测：每条路发 `probes` 个 UDP 探测包，即发往 `probe` 的 DNS 查询，走 QUIC 数据报，丢了不重传，所以没回的比例就是这条路的丢包率，每个回包就是一次干净的往返（URL 测试看不到丢包：QUIC 会重传，请求只是晚一个来回结束）。分数 = p90 往返 + 每 1 % 丢包 10 毫秒；所有通路都没有探测包回来时（服务端关了 UDP），改用 `samples` 次 URL 测试打分。某条明显更好时（分数低 `margin` 毫秒以上，且低于当前分数的 15 %；或者当前通路全部失败），新连接就改走它。进行中的连接留在原处；旧的 QUIC 连接在最后一个流结束后关闭，最晚 10 分钟。不做连接迁移，服务端不用改。定时检查每 `interval` 一次，只在上次检查后有真实流量时才做；在面板里对这个节点做质量测试会立即检查，并在徽章（⇄N）和悬停提示里显示测到的各条通路。每次检查都以 info 级写进日志（`ut_reroute: route kept` 或 `new connections take a new route`）。不能和 `realm` 一起用。思路（多个源端口就是多条路由；用探测包逐条测量，先看丢包；留在最好的那条上并留余量）来自 tsubasa，它在自己的协议里逐包做这件事。

下面的组和一个带 `ut_reroute` 的成员放进 `outbounds`，成员的 tag 换成自己的节点。文件：[`examples/sing-box-groups.jsonc`](../examples/sing-box-groups.jsonc)。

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
      // "url": "" // URL 测试用的地址；默认用 ut_urltest_url；面板的质量测试用那次测试的地址
    }
  }
]
```

## 测速地址

`experimental.ut_urltest_url` 是所有没有指定地址的测速所用的地址。Android 和 Windows 客户端、面板、Clash API 面板都由内核执行测速，所以配置里写一行就全部生效：

```json
{
  "experimental": {
    "ut_urltest_url": "https://cp.cloudflare.com",
    "cache_file": {
      "enabled": true
    }
  }
}
```

- 没写 `url` 的 `urltest`、`ut_balance` 组和 `ut_reroute` 也用它。组或出站里写的 `url`、面板里填写的地址、Clash API 面板发来的 `https://` 地址优先。
- 必须是 `http://` 或 `https://` 地址。不写这一项时，内核用 sing-box 的默认值 `https://www.gstatic.com/generate_204`。
