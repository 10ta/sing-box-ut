# Quality tests, groups and route checks

**English** · [简体中文](groups.zh-CN.md)

A single URL test measures one request. On a lossy route the fastest node can still be the least reliable. A **quality test** sends several requests through a node, one after another, and records the failure rate, the median and p90 delay, and the jitter (p90 − median). A node that multiplexes (hachimi, hysteria2, anytls and others) carries all requests of a test over one connection to its server. Two group options build on it. They live only in this repository's core; an official core refuses both.

- `ut_quality` in a `urltest` group: each check is a quality test. The group selects by score = p90 + failure rate × `loss_penalty`, and keeps `tolerance` as hysteresis. A member is left out while it is degraded: over `degrade_loss` percent failed in two checks in a row, or every sample failed once. Without `ut_quality` the group behaves exactly as upstream's.
- `ut_balance`, a new group type: each site (registrable domain, e.g. `example.co.uk`; an IP address when there is none) always goes through the same member, chosen by rendezvous hashing among the members that pass their quality test. Different sites spread over different members, which is meant for several protocols of one server: each protocol carries a share of the traffic, and if one protocol or port is blocked, the sites it carried move to the rest. Only the sites of a member that drops out move; the others stay where they are. When no member passes, the group uses the best one. Connections that are already open are never interrupted, and you cannot select a member by hand. It does not help against blocking or statistics by IP address: every member still reaches the same server.
- `ut_reroute` on a `hysteria2` outbound: a check of its route. Routers spread flows over parallel links by a hash of addresses and ports, so the same server can be 95 ms away through one source port and 340 ms through another; a hysteria2 client carries every connection over one QUIC connection and keeps the route its socket drew until that connection closes. A check opens `candidates` fresh connections, each on a new socket, and measures them and the one in use at the same time by `probes` UDP probes each: DNS queries to `probe`, carried as QUIC datagrams, which are never retransmitted, so the unanswered share is the route's packet loss and each answer one clean round trip (a URL test cannot see loss: QUIC retransmits it and the request merely ends a round trip later). Score = p90 round trip + 10 ms per percent of loss; when no probe comes back on any route (UDP off on the server), it scores by `samples` URL tests instead. When one is clearly better (by `margin` ms and by 15 % of the score in use, or the route in use failed every sample) new connections take it. Connections under way stay where they are; the old QUIC connection closes once its last stream ends, after 10 minutes at the latest. Nothing is migrated and the server needs no change. A timed check runs every `interval`, only if real traffic used the node since the last one; a quality test of the node from the dashboard checks at once, and then shows the measured routes on its badge (⇄N) and in its tooltip. Each check is logged at info level (`ut_reroute: route kept` or `new connections take a new route`). Not with `realm`. The idea (several source ports are several routes; measure each by probes, loss first; keep the best with a margin) is tsubasa's, which does it per packet inside its own protocol.

The groups below, and a member with `ut_reroute`, go into `outbounds`; the member tags are your own nodes. As a file: [`examples/sing-box-groups.jsonc`](../examples/sing-box-groups.jsonc).

```jsonc
[
  {
    "type": "urltest",
    "tag": "auto",
    "outbounds": ["us-hy2", "us-anytls", "kr-hy2"],
    "url": "https://cp.cloudflare.com",
    "interval": "3m", // default 3m; each check sends every member ut_quality.samples requests
    "tolerance": 50, // ms of score, default 50; keeps the current member unless another beats it by more
    // "idle_timeout": "30m",
    // "interrupt_exist_connections": false,
    "ut_quality": {
      "samples": 6, // requests per member and check, 1-50, default 6
      "loss_penalty": 1000, // ms, default 1000; score = p90 delay + failure rate × loss_penalty
      "degrade_loss": 20 // %, default 20; over it in two checks in a row (or all failed once): left out
    }
  },
  {
    "type": "ut_balance", // one member per site (registrable domain), only members that pass
    "tag": "spread-us",
    "outbounds": ["us-hy2", "us-anytls", "us-naive"], // meant for different protocols of one server
    "url": "https://cp.cloudflare.com",
    "interval": "3m"
    // "idle_timeout": "30m",
    // "ut_quality": { "samples": 6, "loss_penalty": 1000, "degrade_loss": 20 } // defaults, always on here
  },
  {
    "type": "hysteria2", // a member; ut_reroute is for hysteria2 outbounds only
    "tag": "us-hy2",
    "server": "203.0.113.10",
    "server_port": 443,
    "password": "<PASSWORD>",
    "tls": { "enabled": true, "server_name": "example.com" },
    "ut_reroute": {
      "candidates": 2, // fresh routes per check, 1-4, default 2; each is a new socket, so a new source port
      "probes": 60, // UDP probes per route, 20-200, default 60: DNS queries over QUIC datagrams, never retransmitted, so the unanswered share is the route's packet loss
      // "probe": "1.1.1.1:53", // default; where probes go, IP:port of a DNS resolver the server reaches
      "samples": 6, // URL tests per route, 1-50, default 6; only when no probe came back on any route (UDP off on the server)
      "interval": "10m", // default 10m, at least 1m; a timed check runs only if real traffic used the node
      "margin": 30 // ms, default 30; score = p90 round trip + 10 ms per % of loss; a fresh route must beat the one in use by this and by 15 % of its score
      // "url": "" // the URL tests' URL; default: ut_urltest_url; the dashboard's quality test uses the URL of that test
    }
  }
]
```

## Test URL

`experimental.ut_urltest_url` is the URL of every test that names none. The Android and Windows clients, the dashboard and Clash API panels all have the core run their tests, so one line in the configuration covers them:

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

- It also applies to `urltest` and `ut_balance` groups without a `url`, and to `ut_reroute` without one. A `url` in a group or outbound, a URL set in the dashboard, and an `https://` URL sent by a Clash API panel take precedence.
- It must be an `http://` or `https://` URL. Without the option the core uses sing-box's default, `https://www.gstatic.com/generate_204`.
