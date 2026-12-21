# hachimi

**English** · [简体中文](hachimi.zh-CN.md)

`hachimi` is a new inbound and outbound pair built from hysteria2: the same default wire format and port hopping, with its own congestion control at both ends (the server's governs downloads). Hysteria 2 under load either sends at a fixed rate (Brutal) or lets sing-quic's BBR fill the bottleneck queue; measured at peak hours, a download added 326–375 ms of latency with BBR (any profile), 159 ms with Brutal and 54 ms with tsubasa rc3. hachimi's controller is BBR with these changes:

- Delay brake: when a round's smallest RTT sample stays above min RTT + a tenth of it (at least 10 ms, at most `queue_target`, 30 ms by default) while not probing, the bandwidth estimate was too high: it is reset to the rate the round delivered, the queue is drained, and probing backs off (up to every 8th cycle).
- Loss compensation: pacing = gain × bandwidth / (1 − p), with p measured on packets sent in the drain phase (below capacity, so their loss is the path's), capped at 25 %.
- Policer detection: when probe packets lose clearly more than cruise packets (by 5 points and 2 standard errors), the estimate is capped at what the cruise phase delivered and probing backs off (up to every 64th cycle); a probe without extra loss lifts the cap.
- At most 1.5 BDP in flight in steady state (BBR: 2), and at most 0.25 BDP more for ACK aggregation.
- `max_mbps`: an optional cap in Mbit/s on the wire, shared by all connections of the inbound (what the server sends) or outbound (what the client sends). Connections that want more than an equal part split the cap evenly, weighted by 1 − their loss rate; one that needs less (a slower path, an idle or light application) keeps what it needs and leaves the rest to the others; a single connection gets all of it. Recomputed every 50 ms from what each one sent.

Differences from hysteria2's options: no `up_mbps`, `down_mbps`, `ignore_client_bandwidth`, `bbr_profile`, `brutal_debug` or `realm`. `obfs` supports `gecko` and `meow`, not standalone `salamander`. With no obfuscation or matching Gecko settings, hachimi and hysteria2 clients and servers interoperate (a hachimi server controls downloads without Brutal). `ut_reroute` does not apply to hachimi yet.

**[Meow v1](../protocol/meow.md)** is Hachimi's variable-length UDP framing. Upgrade both peers and set `"obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" }` on both the inbound and outbound below. Use the same high-entropy random secret, e.g. 32 random bytes encoded as Base64. Do not reuse the user password or set Gecko's `min_packet_size` or `max_packet_size`. No legacy alias or automatic fallback. For a staged rollout, deploy a new inbound on a separate port before moving clients.

Each QUIC datagram is authenticated and encrypted independently with AES-256-GCM using direction-specific keys. The UDP payload adds 36 bytes, up to 1392 bytes total. No batching or padding: length and timing are visible. Meow disables path MTU discovery and caps the inner packet at 1356 bytes; the Chrome parrot may choose a smaller initial size. Full-size packets require an ordinary IPv4 / IPv6 path MTU of at least 1420 / 1440 bytes. The `max_mbps` accounting includes the framing overhead.

Server (`inbounds`):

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

Client (`outbounds`):

```jsonc
{
  "type": "hachimi",
  "tag": "hachimi-out",
  "server": "example.com",
  "server_port": 443,
  // "server_ports": ["20000:20100"], "hop_interval": "30s", // port hopping, as hysteria2
  "password": "<PASSWORD>",
  "obfs": { "type": "gecko", "password": "<OBFS_PASSWORD>" }, // gecko or meow; omit for none
  // "max_mbps": 0, // cap on what the client sends, Mbit/s on the wire; 0 = none
  // "queue_target": "30ms", // most queue the delay brake tolerates on what the client sends; lower = less delay, maybe less speed
  // "path_selection": { "enabled": true }, // measure other source ports, move to a clearly faster route; not with server_ports
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## Path selection

The route from a client to the same server port can depend on the client's source port alone: on one deployment a new connection landed on about 110 ms or about 230 ms at random. With `path_selection` the client keeps a few candidate sockets (new source ports) next to the connection, measures each with QUIC path probes and migrates the connection to one that is clearly faster. Streams and UDP sessions stay open: it is the same QUIC connection on another path. The server needs no change; hachimi and hysteria2 servers answer the probes and follow the client.

- Measuring: while the connection carries traffic, one probe per candidate every `probe_interval` (about 1.2 KB each way); after 30 s without traffic it stops until traffic returns. The last 20 probes of each candidate count: median RTT, and an unanswered probe (within twice the median, at least 300 ms) as loss. The current path is measured from the connection's own RTT and loss.
- Switching: a candidate whose median RTT, plus 10 ms for each % of probe loss above the current path's loss, beats the current path by 15 % and at least `margin`, in 3 evaluations in a row (one per round). After a switch the client starts a fresh congestion controller; the old path stays a candidate.
- Re-drawing: a candidate clearly worse than the best path after 20 probes is replaced by a new source port, at most every 10 s, doubling up to 5 min, reset by a switch.
- Logged at info: each switch, and a summary every minute while active; every round at debug.

| Field | Default | Meaning |
|---|---|---|
| `enabled` | `false` | turn it on |
| `candidates` | `3` | candidate sockets, 1–3; 1 with the Chrome parrot (unless `disable_chrome_parrot`), as it leaves the server one spare connection ID |
| `probe_interval` | `1s` | time between probes of each candidate (100ms–1m) |
| `margin` | `20ms` | least RTT gain before a switch (0–1s) |

Not with `server_ports` (port hopping), and client only. With it on, the connection runs without ECN and path MTU discovery (quic-go keeps a connection's ECN choice across migration, and candidate sockets cannot mark ECN or set DF), so packets stay at `initial_packet_size` (1252 by default; 1350 works on most paths).

```json
{
  "type": "hachimi",
  "password": "<PASSWORD>",
  "path_selection": { "enabled": true, "candidates": 3, "probe_interval": "1s", "margin": "20ms" },
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## Stall log

The client logs, at info, every TCP stream that waited 3 s or more after its last write: for the server's reply (the server has dialled the target) or for data. The line comes when the wait ends (data arrives or the stream closes) and says what the whole connection did meanwhile, plus the congestion controller's state:

```text
stall: stream to example.com:443: data 8.2s after its last write (the request; server reply after 0.3s); connection over the last 8.5s: received 2104 packets (2650 KiB), sent 380, lost 2; rtt latest 96ms smoothed 98ms; sender probe_bw bw 41.0 …
```

A connection that kept receiving during the wait points at the target (the website answered late); one that received nothing, or lost much, points at the tunnel. Long polls (requests a server holds until it has news, e.g. messengers) log their wait too. `grep stall:` finds them all.

If a TCP `Write` is still pending after 3 s, the next 500 ms sample logs `stall: TCP write pending` (grouped per sample). On return `stall: TCP write finished` reports the byte count and error. This is separate from waiting for a reply. Large writes may take time even with continuous progress; compare the connection's `QUIC tx/rx`. Each `after switch` line also reports bytes from completed TCP writes in that round, not peer acknowledgements. QUIC counters exclude outer framing.

To measure UDP payloads in the prepared source tree, run the following command. It counts UDP bytes and packets in both directions for 8 MiB downloads, uploads and duplex transfers (handshake included, IP/UDP headers excluded), and exercises a sustained upload with a second interactive stream during a path switch. This is a local measurement, not a WAN speed test.

```sh
HACHIMI_METER=1 go test -count=3 -v -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/ -run '^Test(WireMeter|UploadAcrossSwitch)$'
```

## Tuning

`queue_target` (both ends, a duration, `30ms` by default, 1ms–1s) is the most queue the delay brake tolerates on what that end sends: the server's setting governs downloads, the client's uploads. Lower keeps latency under load down at some cost in speed on lossy or jittery paths; higher lets it fill more of a deep buffer.

`experimental_congestion` (both ends) overrides the controller's other constants, for field comparisons without a new build. It is not a stable interface: fields may change or go away once the defaults are settled. Unset fields keep the defaults.

| Field | Default | Meaning |
|---|---|---|
| `brake_queue_share` | `0.1` | tolerated queue as a share of min RTT (0–1) |
| `brake_queue_min` | `10ms` | tolerated queue at least (capped at `queue_target`) |
| `brake_max_backoff` | `8` | probe backoff after a brake, gain cycles |
| `cwnd_gain` | `1.5` | steady-state cwnd gain, BDP (1–3) |
| `ack_height_max_bdp` | `0.25` | ACK aggregation allowance, BDP (0–1) |
| `loss_max_rate` | `0.25` | cap of the compensated loss rate (0–0.5) |
| `knee_min_extra_loss` | `0.05` | probe loss over cruise loss that marks a policer (0–0.5) |
| `knee_max_backoff` | `64` | probe backoff after a policer, gain cycles |
| `disable_brake` | `false` | turn the delay brake off |
| `disable_loss_compensation` | `false` | turn loss compensation off |
| `disable_knee` | `false` | turn policer detection off |

```json
{
  "type": "hachimi",
  "queue_target": "20ms",
  "experimental_congestion": { "brake_queue_share": 0.05, "disable_knee": true }
}
```

Next: the same path selection for hysteria2 outbounds, in place of `ut_reroute`; then repairing tail losses with forward error correction (changes the wire format).
