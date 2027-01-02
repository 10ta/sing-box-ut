# hachimi

**English** · [简体中文](hachimi.zh-CN.md)

`hachimi` provides a QUIC proxy inbound and outbound. The client controls uploads and the server controls downloads. Both use BBR with these changes:

- Delay brake: when the smallest RTT sample of two rounds in a row stays above min RTT + a tenth of it (at least 10 ms, at most `queue_target`, 30 ms by default) while not probing, and less arrives than estimated, the bandwidth estimate was too high: it is lowered to the delivered rate, by at most 15 % at a time, the queue is drained, and probing backs off (skipping up to 4 cycles). With `fec` on both ends the queue is measured one way instead, so that an upload beside a download does not slow it down.
- Short transfers do not lower the bandwidth estimate: packets sent with less than half a bandwidth-delay product in flight count as application-limited.
- Loss compensation: pacing = gain × bandwidth / (1 − p), with p measured on packets sent in the drain phase (below capacity, so their loss is the path's), capped at 25 %.
- Policer detection: when probe packets lose clearly more than cruise packets (by 5 points and 2 standard errors), the estimate is capped at what the cruise phase delivered and probing backs off (up to every 64th cycle); a probe without extra loss lifts the cap. Losses that come in runs count as fewer observations, and more than 16 packets in a row are an interruption and do not count.
- At most 1.5 BDP in flight in steady state (BBR: 2), and at most 0.25 BDP more for ACK aggregation.
- Every 10 s, when min RTT is measured anew, half a BDP stays in flight (BBR: four packets, which stops the transfer for two round trips). It is measured at once, at most every 5 s, when the round trip stays 1.75 times as long for two rounds: the path became longer.
- A new connection raises its rate and window 2.885 times per round trip until the path is full, as BBR does.
- After a reconnect the server starts a download at half of the last speed to the same user and address (an IPv6 /64), if the round trip is between half and twice what it was. It keeps the speed and the loss rate for 10 minutes, in memory only. Nothing to configure; clients need no update.
- `max_mbps`: an optional cap in Mbit/s on the wire, shared by all connections of the inbound (what the server sends) or outbound (what the client sends). Connections that want more than an equal part split the cap evenly, weighted by 1 − their loss rate; one that needs less (a slower path, an idle or light application) keeps what it needs and leaves the rest to the others; a single connection gets all of it. Recomputed every 50 ms from what each one sent.
- With `fec` on both ends, a cap that each sender finds by itself: repairs hide what a full path drops, and crowd it further. When clearly more is lost than the path loses by itself, the sender goes slightly below the rate that arrived, keeps the cut only if it helps, and then rises step by step. Nothing to configure; `max_mbps` still applies. For downloads on fast paths the client has to be of this version too: older ones report their loss too seldom, and then there is no such cap.

Differences from hysteria2's options: no `up_mbps`, `down_mbps`, `ignore_client_bandwidth`, `bbr_profile`, `brutal_debug` or `realm`. `obfs` supports `meow` only, neither `gecko` nor `salamander`. Without obfuscation, hachimi and hysteria2 clients and servers interoperate (a hachimi server controls downloads without Brutal). `ut_reroute` does not apply to hachimi yet.

**Meow v1** is Hachimi's variable-length UDP framing. Upgrade both peers and set `"obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" }` on both the inbound and outbound below. Use the same high-entropy random secret, e.g. 32 random bytes encoded as Base64. Do not reuse the user password. No legacy alias or automatic fallback. For a staged rollout, deploy a new inbound on a separate port before moving clients.

Each QUIC datagram is authenticated and encrypted independently with AES-256-GCM using direction-specific keys. The UDP payload adds 36 bytes, up to 1392 bytes total. No batching or padding: length and timing are visible. Meow disables path MTU discovery by default and caps the inner packet at 1356 bytes; the Chrome parrot may choose a smaller initial size. Full-size packets require an ordinary IPv4 / IPv6 path MTU of at least 1420 / 1440 bytes. Without the Chrome parrot, silently dropping 1392-byte UDP payloads can time out the default handshake, not just slow down bulk transfers.

**Small MTUs (opt-in):** set `"adaptive_mtu": true` inside `obfs` on both peers and `"disable_chrome_parrot": true` at the outbound top level (Chrome overrides the Initial size). Do not set a nonzero `initial_packet_size`. Meow only, off by default. Each sender starts at 1200 inner bytes and QUIC grows the size after successful probes, never exceeding 1392 bytes of UDP payload. A path must carry at least **1236 UDP payload bytes**, or a base IPv4 / IPv6 MTU of 1264 / 1284 bytes before extra tunnel headers. This does not handle every mid-connection MTU decrease.

**Forward error correction (experimental):** set `"fec": true` inside `obfs` on both peers. Meow only; it cannot be combined with `adaptive_mtu` or `server_ports`, and works with `path_selection`, and a peer without it cannot talk to one with it. Repair packets go between the QUIC packets, each covering everything sent in the last 60 ms (at most 240 packets), and let the receiver rebuild lost packets without waiting a round trip. Each end measures the loss of what it receives and reports it to the other, which sizes its repairs by it. While data comes in, it also reports when packets arrived, at most every 20 ms, which shows the sender the queue in its own direction. Repairs are few on a clean path, more on a lossy one, enough to make up for that loss, plus a margin for its measurement, in 99.5 % of cases. Six milliseconds after a packet its repairs have gone out; a packet under 128 bytes, which may be an acknowledgment, gets ten. When nothing followed by then, losses that come together are allowed for. With a peer from before this scheme, repairs follow groups of at most 64 packets and packets under 128 bytes get none; no setting is needed. Repairs count towards `max_mbps`: they go at once, and data then waits until the cap has room again. With `hachimi_trace` enabled the server trace adds the `fec` counters. The open work is listed in [protocol/NOTES.md](../protocol/NOTES.md).

A sender with discovery disabled or unsupported stays at the small size. Path selection or port hopping also keeps the client at that size. The wire format remains Meow v1. Mixed peers interoperate, but upgrading just one direction cannot guarantee that return traffic fits. Upgrade the server first. To roll back, remove the added fields, restore the previous Chrome setting and reconnect.

`max_mbps` accounts for base IP/UDP headers by peer address family (28 bytes for IPv4, 48 for IPv6), plus 36 bytes for Meow. This excludes extra tunnel headers and is not a packet capture of handshake padding, fragmentation or all control traffic.

`stream_receive_window` (default 8 MB) limits what one stream may have on its way or unread, `connection_receive_window` the same for all streams together; each end sets them for what it receives. The connection window defaults to six stream windows: a paused download fills its stream window, and once more than three quarters of the connection window are unread no stream gets any further. With six, four paused downloads leave room for the others. A connection window set by hand should keep that ratio. Memory is used only for data that actually waits.

Server (`inbounds`):

```json
{
  "type": "hachimi",
  "tag": "hachimi-in",
  "hachimi_trace": false,
  "accept_log_report": false,
  // "log_report_listen": "127.0.0.1:27048", // where clients send it by http_client; loopback only
  "listen": "::",
  "listen_port": 443,
  "users": [{ "name": "me", "password": "<PASSWORD>" }],
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" },
  "max_mbps": 50,
  "tls": { "enabled": true, "certificate_path": "/etc/hachimi/cert.pem", "key_path": "/etc/hachimi/key.pem" }
}
```

Client (`outbounds`):

```jsonc
{
  "type": "hachimi",
  "tag": "hachimi-out",
  // "hachimi_trace": true, // trace only this outbound
  "server": "example.com",
  "server_port": 443,
  // "server_ports": ["20000:20100"], "hop_interval": "30s", // port hopping, as hysteria2
  "password": "<PASSWORD>",
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>" }, // omit for none
  // "max_mbps": 0, // cap on what the client sends, Mbit/s on the wire; 0 = none
  // "queue_target": "30ms", // most queue the delay brake tolerates on what the client sends; lower = less delay, maybe less speed
  // "handshake_ports": 2, // source ports a new connection shakes hands from at once, 1-4; 1 = off
  // "log_report": { "name": "phone", "all": false }, // send log lines to the server, which needs accept_log_report
  // "path_selection": { "enabled": true }, // measure other source ports, move to a clearly faster route; not with server_ports
  // "download": { "server_port": 8443, "mambo": false }, // a connection of its own for the download
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## How TCP streams end

- **Interrupted downloads**: when the target's connection breaks off, the data received so far is delivered first, and then the application sees a connection reset instead of a proper end, so half a file is not taken for a complete one. This needs `meow` and a version with this behavior on both ends, and `disable_chrome_parrot: true` on the client; otherwise the stream ends as if complete, as in hysteria2. The application's connection has to be a TCP connection of the system; the gVisor stack of TUN does not support it.
- **Half-close**: an application that has sent its request and closed its sending direction still gets the whole response. Both ends need a version with this behavior; `obfs` and Chrome mode do not matter.

## Upload and download apart

With `download` the client uses two connections, as the XHTTP transport does with its `download` object: the outbound's own server and dial options are those of the upload, `download` says where the other one goes. Either may run over plain UDP or over [`mambo`](mambo.md), in any combination, also the same for both.

| Field | Default | Meaning |
|---|---|---|
| `server` | that of the outbound | address of the server for the download |
| `server_port` | required | its port |
| `mambo` | `false` | not taken over from the outbound |

Everything else (password, `obfs`, `tls`, `max_mbps`, `path_selection`, the other dial options) is set on the outbound and used for both; where the download needs other values, see [Settings of the download](#settings-of-the-download). The server needs no setting, only an inbound for each port with the same user and `obfs`, in one process. A port that Mimic guards is for `mambo` alone, so a combination of the two takes two inbounds.

- Each is a complete connection with its own handshake, congestion control, FEC and path selection. The acknowledgments of a download travel on the download connection: with plain UDP there, a little UDP still goes up.
- Both open at the same time, and a random ID known only inside the encryption joins them on the server. If either cannot open, or ends, so does the other. Nothing falls back to one connection.
- Both ends need a version with this option. An older server is reported as `the server does not support download on a connection of its own`; the outbound then fails.
- Not together with `server_ports`.

### Settings of the download

When the two inbounds differ in obfuscation key, certificate or limits, `download` can carry its own. All are optional. An object set here replaces that of the outbound as a whole, without merging, and leaves the upload alone.

| Field | Omitted | Set |
|---|---|---|
| `obfs` | as the outbound | that of the download's inbound, `fec` included. Cannot turn obfuscation off |
| `tls` | as the outbound | checks the certificate of the download's inbound; without `server_name`, against the server address of the download |
| `path_selection` | as the outbound | `{}` turns it off |
| `handshake_ports` | as the outbound | 1–4 |
| `queue_target`, `experimental_congestion` | as the outbound | only for the little that the client sends on the download connection |
| `max_mbps` | one cap for both connections | a cap of its own, `0` for none. Still on what the client sends; the download itself is capped by `max_mbps` of the server's inbound |
| `dialer` | as the outbound | dial options such as `detour`, `bind_interface`, `domain_resolver`. `mambo` belongs in `download` itself and is refused here |

The password, `network`, Chrome mode and the QUIC windows have no setting of their own. Older versions do not know these fields and refuse the whole configuration: before going back to one, remove them and give both inbounds the same settings again.

### Two entrances, one exit

The two connections can enter on different machines: A takes the upload, B gives the download, and one of them, or a third one C, runs both hachimi inbounds. Pairs are kept in the memory of a process, so both inbounds have to be in the same one; the other machines only forward UDP, which sing-box's own `direct` inbound does.

| Exit | Upload | Download | Forwards only |
|---|---|---|---|
| A | client → A → target | target → A → B → client | B |
| B | client → A → B → target | target → B → client | A |
| C | client → A → C → target | target → C → B → client | A, B |

Mostly downloads: let B be the exit, and the bulk takes no detour. Mostly uploads: A. With B as the exit, the whole configuration of A (use your own addresses):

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

B has two ordinary hachimi inbounds: 27033 for the upload that A forwards, 27032 for the client's download. In the client, `server` and `server_port` are A and 27031, `download` is B and 27032, and `tls.server_name` is the name on B's certificate. `test/hachimi-split-lab.py generate` writes the whole set.

- A forwarding machine has neither password nor certificate and cannot read the content. Its port asks nobody who they are: let only your clients through the firewall, and only the forwarding machine to the ports behind it.
- The exit sees the address of the forwarding machine. Rules, logs and limits by source IP take all clients for one; the "last speed" a reconnect starts from is kept by user and address, so several devices of one user share it.
- Each source port has a socket of its own on the forwarding machine, so path selection works as usual. What `udp_timeout` (5 minutes by default) has ended is freed when the next new source appears; at most 1024 are kept. A client whose mapping was freed need not reconnect, the exit follows the new port.
- When one way is cut, both connections end after about 30 seconds, and the next request makes a new pair once it is back. Nothing moves to the other machine.
- For a connection over `mambo`, Mimic runs on its **entrance**; what goes on to the exit is plain UDP already. If that machine forwards, start its sing-box with the environment variable `QUIC_GO_DISABLE_GSO=true`: Mimic cannot take batches of datagrams, and with them the download gets slow and large UDP packets do not arrive. A TCP reverse proxy will not do.
- Another exit means generating and replacing the configuration of every machine together. Before removing a forwarding machine, point the client at two ports of one process again and check that new connections work.

## Handshake from several ports

A new connection shakes hands from `handshake_ports` source ports, 10 ms apart, and uses the one that completes first (as Happy Eyeballs, RFC 8305, does with addresses). A lost handshake packet then means waiting for a timeout only if every port loses one, and where the route depends on the source port the first to answer is usually a fast one. Only that one authenticates; the others complete and close.

| Field | Default | Meaning |
|---|---|---|
| `handshake_ports` | `2` | 1–4, on the outbound; `1` turns it off. Without `obfs` and with the Chrome parrot the default is `1`: the handshakes are visible there, and a browser does not open several. |

The rule is the same for plain UDP and [`mambo`](mambo.md), for each connection of a `download` pair, and with `path_selection` or `server_ports`. Client only: any hachimi or hysteria2 server will do. Each extra port costs the server a TLS handshake (1–2 ms of CPU) and, with `fec`, 25–40 KB in both directions together, once per connection. More ports help on routes with heavy loss or where the source port matters much.

## After sleep, and when the server falls silent

The client has no option for this; both limits follow from `idle_timeout` (30 s by default) and `keep_alive_period` (10 s).

- The idle timeout includes the time the device was asleep. The server has closed the connection by then. The client closes it as soon as it is awake, so applications connect again at once instead of waiting for another idle timeout.
- When nothing has arrived for one and a half keep-alive periods (15 s), the connection must answer before it takes a new request. That costs one round trip. If there is no answer within three round trips (0.1–1 s), a new connection is opened beside it, and the first to answer is used. If neither does, the old one stays until the idle timeout.

The server needs nothing new: the question is the authentication request again, which Hysteria 2 servers answer as well.

## Path selection

The route from a client to the same server port can depend on the client's source port alone. With `path_selection` the client keeps a few candidate sockets (new source ports) next to the connection, measures each with QUIC path probes and migrates the connection to one that is clearly faster. Streams and UDP sessions stay open: it is the same QUIC connection on another path. The server must support the selected framing; Meow needs Hachimi at both ends.

- Measuring: while the connection carries traffic, one probe per candidate every `probe_interval` (about 1.2 KB each way); each round checks for TCP or UDP application I/O, including one-way uploads and small messages. A new candidate is probed every 100 ms until it has the samples it needs, so that a slow handshake route is left within a few seconds. Probing pauses after 30 s without application traffic and resumes the round after I/O returns. Probes, ACKs and keepalives do not count. The last 20 probes of each candidate count: median RTT, and an unanswered probe (within twice the median, at least 300 ms) as loss. The current path is measured from the connection's own traffic: the lower quartile of the last 12 RTT readings, and its loss. With `fec` on both ends the connection's own queue on the way to the server is left out of the RTT, and the loss is what the path drops in both directions, including what FEC rebuilds.
- Switching: a candidate whose median RTT, plus 10 ms for each % of probe loss above the current path's loss, beats the current path by 15 % and at least `margin`, in 3 evaluations in a row (one per round). After a switch the client starts a fresh congestion controller; a previously probed path remains a candidate, except for the initial handshake path.
- Re-drawing: a candidate clearly worse than the best path after 20 probes is replaced by a new source port, at most every 10 s, doubling up to 5 min, reset by a switch. On the same schedule, once every candidate has 8 answers and none beats the current path, all but the best are replaced as well: otherwise a connection whose candidates are all as slow as itself would stay there. The server has room for a new port about 5 s after the old one falls silent.
- Logged at info: each switch, and a summary every minute while active; every round at debug.

| Field | Default | Meaning |
|---|---|---|
| `enabled` | `false` | turn it on |
| `candidates` | `1` / `3` | The default Chrome parrot allows just 1. With `disable_chrome_parrot: true`, the default is 3 and the range is 1–3. |
| `probe_interval` | `1s` | time between probes of each candidate (100ms–1m) |
| `margin` | `20ms` | least RTT gain before a switch (0–1s) |

Not with `server_ports` (port hopping), and client only. With it on, the connection runs without ECN and path MTU discovery (quic-go keeps a connection's ECN choice across migration, and candidate sockets cannot mark ECN or set DF), so packets stay at the initial size for that mode (1200 inner bytes on an adaptive Meow client).

```json
{
  "type": "hachimi",
  "password": "<PASSWORD>",
  "path_selection": { "enabled": true, "candidates": 1, "probe_interval": "1s", "margin": "20ms" },
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

## Stall log

With `hachimi_trace` on, the client logs, at info, every TCP stream that waited 3 s or more after its last write: for the server's reply (the server has dialled the target) or for data. The line comes when the wait ends (data arrives or the stream closes) and says what the whole connection did meanwhile, plus the congestion controller's state:

```text
stall: stream to example.com:443: data 8.2s after its last write (the request; server reply after 0.3s); connection over the last 8.5s: received 2104 packets (2650 KiB), sent 380, lost 2; rtt latest 96ms smoothed 98ms; sender probe_bw bw 41.0 …
```

Traffic on other streams shows activity, not the cause of a delay. Long polls may trigger the same report. Search for `stall:`.

If a TCP `Write` is still pending after 3 s, the next 500 ms sample logs `stall: TCP write pending` (grouped per sample). On return `stall: TCP write finished` reports the byte count and error. This is separate from waiting for a reply. Large writes may take time even with continuous progress; compare the connection's `QUIC tx/rx`. Each `after switch` line also reports bytes from completed TCP writes in that round, not peer acknowledgements. QUIC counters exclude outer framing.

The server logs its half of the same stream. `stall: target example.com:443: answered 8.20s after the last data for it; connected in 0.10s` (or `closed …, no answer`) means that the target was slow; if the client logs a wait and the server does not, look at the tunnel. With `download`, `stall: pair: …` reports that the two streams of one TCP connection arrived 1 s or more apart: the server connects to the target, and logs the connection, only with both.

**Connection trace.** Set `"hachimi_trace": true` next to `tag` on the Hachimi inbound or outbound to diagnose, reload and reconnect. Each side is independent. Allow info logs. Off by default. It is the only switch for diagnostics: `trace:`, `event:`, `stall:` and the `after switch` lines. Path switches and the per-minute path summary are always logged.

Every line names its connection: `c=1a2b3c4d role=up`. With `download`, the two connections share `c`, which is the same on both ends, and `role` is `up` or `down`. Otherwise `c` belongs to this end alone and `role` is `both`. `tx` and `rx` are seen from the end that logs.

```text
event: open c=1a2b3c4d role=up local=192.0.2.7:50123 peer=203.0.113.5:27031 outer=0.16s quic=0.32s auth=0.15s
trace: c=1a2b3c4d role=up win=5.0 tx=24.1 rx=0.3 sent=11900 recv=2100 tx_net=13800/410/395 … rtt=151 rtt_min=148 mode=probe_bw bw=25.0 pacing=25.0 … limit=window:12,pacing:88 worst=14:07:43.5,tx,9%,120/1330
trace: detail c=1a2b3c4d role=up why=tx_loss at=14:07:43.5 from=14:07:38.0 step=0.5 tx=24.0,24.2,… tx_lost=… rtt=… limit=p,p,w,…
event: close c=1a2b3c4d role=up by=timeout life=93.1s sent=61203344 received=1822101 reason="timeout: no recent network activity"
```

`trace:` covers 5 s, aligned to the clock so that both ends and other records line up. An interval with less than 32 KiB in either direction gives no line, except for three after one with 256 KiB or more. All values are what the interval added:

| Field | Meaning |
|---|---|
| `win` | length in seconds |
| `tx`, `rx` | QUIC traffic in Mbit/s, without outer framing |
| `sent`, `recv`, `lost` | QUIC packets; `lost` is what FEC did not repair |
| `late` | packets the sender took for lost that arrived after all |
| `tx_net`, `rx_net` | with FEC: datagrams arrived/lost/rebuilt, counted by the receiving end. The peer reports `tx_net` every 2 s, during a download every 0.2 s |
| `tx_runs`, `rx_runs` | consecutive losses by length: 1, 2–3, 4–7, 8–15, 16–31, 32+ |
| `tx_miss`, `rx_miss` | sources missing for good: no repair arrived / too few did |
| `tx_kib`, `rx_kib` | UDP payload: sources/repairs/rest |
| `rtt`, `rtt_min` | smoothed and minimum RTT in ms |
| `mode` … `backoff` | the congestion controller at the end of the interval; rates in Mbit/s, `cwnd` and `inflight` in KiB |
| `loss`, `queue` | the loss that pacing makes up for, in percent; with `fec` on both ends, the queue in this end's direction in ms |
| `limit` | what this end's sending waited for, in percent of the time: `data` (nothing to send), `flow` (data waits for the peer's receive window), `window`, `pacing`, `cap` (`max_mbps` or `selfcap`) |
| `selfcap` | with FEC: the cap the sender found by itself, Mbit/s; absent without one |
| `worst` | the second with the highest loss: start, direction, share, lost/total |

`trace: detail` gives one value per 0.5 s for the 10 s around a second with 10% loss or more (of 100 packets), a smoothed RTT above twice the minimum, or a `stall:`. At most one per connection in 30 s.

`event: fail` names the stage: `dial` (no socket), `outer` (the TCP handshake of `mambo`), `quic` (no complete QUIC handshake) or `auth`. `rx` is what came back. On Android another process runs the outer handshake, so it counts as `quic`. With several `handshake_ports`, `port=2/3` in `event: open` is the one in use, times count from the first, and a failure is logged once, when all have failed. In `event: close`, `by` is `local`, `peer`, `timeout` or `network`.

A client TCP stream closing after at least 64 KiB read logs `trace: fec_close` at most once per second per active path. `read` and `open` describe the stream and its lifetime, not request completion time. `path_udp_bytes` and `rebuilt` are whole-path deltas including concurrent traffic. A switch reports `path_changed` instead of subtracting unrelated counters.

### Client log on the server

A phone keeps a few minutes of its log. With `log_report` the client sends the lines through the tunnel, and the server writes them into its own log. Off by default, on both sides:

- Server: `"accept_log_report": true` next to `tag` on the Hachimi inbound.
- Client: `"log_report": { "name": "phone", "all": false }` next to `tag` on the Hachimi outbound. `name` tells devices apart: 1–32 letters, digits, `-`, `_` and `.`.

```text
client: phone/3f2a connected, there c=5c6d7e8f role=both, here c=1a2b3c4d role=both; its clock is 2.9s behind
client: phone/3f2a #17 2026-01-31T06:59:47.123+08:00 INFO[0042] outbound/hachimi[hachimi-out]: event: open c=5c6d7e8f …
```

The first line comes once per connection. It joins the two names of the connection and compares the clocks; half a round trip is part of the difference. The others carry the client's own time and a number. `3f2a` stands for one run of the program, in which the numbers count up: a gap means lines lost, a number that comes twice is the same line again.

| `all` | What is sent, up to level `debug` |
|---|---|
| `false` | lines about this outbound, its dialer (`mambo`, on Android also from the root process) and changes of the network |
| `true` | the log of the whole process, including the destinations of all other outbounds. For a short investigation |

A node that does not work cannot send its own log. Give `log_report` an `http_client` and a `url` for that case. While the outbound cannot connect, or after its connection has gone silent, lines that have waited 15 seconds go to `url` that way; once it connects again they take their own connection as before.

- Server: `"log_report_listen": "127.0.0.1:27048"` next to `accept_log_report`, on one Hachimi inbound. Only a loopback address is accepted: it does not ask who is there, so only what comes through a proxy of this server reaches it. The server's route must let its proxy users connect to 127.0.0.1.
- Client, top level: `"http_clients": [{ "tag": "log", "detour": "another-node" }]`. The detour is another outbound, or a group of them, to the same server, over another protocol.
- Client, on the Hachimi outbound: `"log_report": { "name": "phone", "all": false, "http_client": "log", "url": "http://127.0.0.1:27048/" }`.

Such lines read `client: phone/3f2a over http #18 …`. Nothing is sent if the detour does not work either; the lines stay in memory.

The client's `log.level` does not matter, but `log.disabled` leaves nothing to send. Add `hachimi_trace` to have `trace:`, `event:` and `stall:` lines among them.

Nothing is written to the client's disk. Up to 1 MiB waits in memory, the oldest lines go first, and what happened without a connection follows on the next one. Lines survive a restart of the service, not of the process. The client opens no connection for them. It sends nothing to a server that has not said it accepts them, so older servers and Hysteria 2 are not affected. The lines name the destinations of the outbound: use it with a server of your own. The server takes them from authenticated clients only, at most 32 KiB/s in total.

### Evidence of both ends

To find out what went wrong, the log of one end is not enough, and two logs have clocks and names of their own. With `evidence` the client sends records with fixed fields instead of lines of its log, and the server puts them next to its own into one file. Off by default, on both sides, and only with `hachimi_trace`.

Server: `evidence_file`. The two inbounds of a download on a connection of its own name the same file. A machine that only forwards needs nothing.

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

Client: `log_report` with `evidence`. `name` is not used, `all`, `http_client` and `url` are refused: there is one way only, the authenticated connection.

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

Reproduce the fault, leave the connection alone for about ten seconds so that the client can send the end of the phase, then on the server:

```sh
hachimi-evidence export /var/lib/sing-box/evidence.jsonl --output hachimi-evidence-field.json
```

It prints five things: what ran, whether the business was right, which limits were missed, what cannot be told, and what to supply next. The file has the records behind each statement ([format](../test/hachimi-evidence.schema.json)). The Debian package installs the command; elsewhere it is [`scripts/hachimi-evidence.py`](../scripts/hachimi-evidence.py), which needs nothing but Python 3.9.

| Record | Answers |
|---|---|
| `open`, `fail`, `close` | which connection came up, how long each stage took, who ended it and why, and for how long nothing had arrived on it: of two legs, which one went first |
| `link`, `pair` | which of the client's connections is which of the server's, and whether both legs were there |
| `stream` | bytes of the application at either end of a TCP connection, when they came, and how the download ended |
| `sum`, `path`, `seal` | totals of the application, QUIC and FEC for each leg; where a path switch falls; the end of a phase |
| `batch`, `received` | how far the client's records go, what it had to drop, and what the reports cost |

- **Not in it:** contents, destinations, addresses, ports, server names, passwords, names of users or devices, texts of errors. A record with anything else is not written.
- **Missing is not zero:** a gap, a lost end or a client that sent nothing makes the evidence `INCONCLUSIVE`, never the business a failure.
- **What it cannot tell:** whether the content was right (nobody checks it outside the lab), IP bytes, delays of one direction, bytes of UDP sessions, and failures of a client that never connected again.
- **Limits:** records use the queue, the connection and the limits of `log_report`; nothing is sent while the connection is idle. Single streams beyond a burst of 40 and 4 a second are only counted. The file becomes `.1` at 32 MiB, and the one before goes.
- **An older server** gives its usual answer, or none, and gets no record. The offer is a word more in the encrypted authentication request.
- **Stop and clean up:** remove the two options and reload, then `rm -f /var/lib/sing-box/evidence.jsonl /var/lib/sing-box/evidence.jsonl.1`. Removing the files while the server runs is fine too: it starts new ones.

### Local measurements

Run these local tests in the prepared source tree. They are not WAN benchmarks. Repeat without `-race` for performance comparisons.

- `TestWireMeter`: 8 MiB downloads, uploads and duplex transfers per mode. Counts UDP payload bytes and packets in both directions, including the handshake but excluding IP/UDP headers.
- `TestUploadAcrossSwitch`: slow to fast, fast to slow, loss, a return switch and a failed candidate. Reports the longest gap between server reads (fails at 3 s), throughput per leg and p99 echo RTT on a second stream. Checks the original TCP streams and server-side UDP session.
- `TestPathActivity`: about 36 s of one-way uploads, one-byte echoes every 7 s, idle probes stopping and UDP resuming. Counts actual candidate socket writes.
- `TestPathLimits`: compares plain, fixed and adaptive Meow without the Chrome parrot on IPv4 and, where available, IPv6 loopback. After warmup it measures UDP payloads in both directions, estimated IP uplink rate, goodput and concurrent echo p99 during an 8 MiB upload capped at 12 Mbit/s. Tests UDP payload ceilings of 1392 and 1391 bytes with three independent authentication attempts each (1.2 s per attempt), silently dropping oversize datagrams in both directions.
- `TestMeowAdaptiveMTU`: drops oversized UDP packets both ways. Checks failure below the floor at 1235 bytes, then TCP echo and a fragmented 4096-byte UDP echo at ceilings from 1236 to 1392 bytes.
- `TestLoadedFirstByte`: four 2 MiB streams share one authenticated connection, upload and download separately, both senders capped at 12 Mbit/s. Start a short stream every 25 ms, compare `stream_startup` on and off, and report p95/p99 from stream dial to first application byte alongside aggregate bulk goodput. Exclude samples after the first bulk completion.

```sh
HACHIMI_METER=1 go test -race -count=1 -v -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/ -run '^Test(WireMeter|UploadAcrossSwitch|PathActivity|PathLimits|MeowAdaptiveMTU|LoadedFirstByte)$'
```

### Lab with two entrances

- `python3 -I test/hachimi-split-lab.py smoke --binary ./sing-box`: all three exits over loopback in a few seconds. Shows that the configurations work, no more.
- `python3 -I test/hachimi-split-net.py --binary ./sing-box` (root): A, B, C, client and target in a network namespace each, over links with delay and loss. Checks the content, the source the target sees, a path switch of each connection, the port mapping of the forwarding machines, outages and restarts. `--family 6` for IPv6. Combinations with M need Mimic (`--mimic`), else they are `NOT RUN`. With `--complete`, whatever was asked for and could not run is a failure too, except what cannot be checked by design (`mambo` draws its own ports, so its path switch is left out). A binary from before the download had settings of its own needs `--old-binary`. `--self-test` checks the tool itself, without root.
- `python3 -I test/hachimi-evidence-lab.py --binary ./sing-box --output results` (root): a download, one connection cut and back, and a client killed before its last report. Only the files of the server are kept, and the report made of them has to tell the three apart. `--self-test` needs no root.
- `python3 -I test/hachimi-split-eval.py --binary ./sing-box --output results` (root): measures in the same lab. Without `--scenario`: the first request, 100 KiB, 1 MiB, both directions at once, and 50 UDP packets of 160 bytes a second. `--help` lists the longer ones: 32 MiB, idle, 32 streams, one connection cut, a path switch, a new client address. `--self-test` checks the tool itself, without root.

They run in isolation and say nothing about public networks.

#### What the measurement gives

Each run has a lab and a directory of its own, named after a random run ID. `run.json` has the numbers ([schema](../test/hachimi-split-eval.schema.json), [example](../test/hachimi-split-eval.example.json)), `packets.csv` time and length of the packets on the client's link, `trace.log` the client's trace without addresses. `summary.json` puts runs of the same kind together and names their IDs; `--summarize results` prints it again. Content, addresses, keys and targets are not kept.

| Result | Meaning |
|---|---|
| `PASS` | The content is right and the capture complete; after an outage or a path switch new packets arrive both ways, up to the last second |
| `FAIL` | `stage` and `reason` tell where it broke |
| `INCONCLUSIVE` | It worked, but packets were dropped, merged or of unknown origin, the machine itself stood still for more than 2 % of the time, there are too few runs for a verdict, or packets went on for less than 3 seconds after an outage or a path switch |
| `NOT RUN` | Something is missing, Mimic for instance |

- `full` has FEC at both ends and path selection. `--variant full no-fec` adds the control without FEC, which the limits for UDP in [NOTES](../protocol/NOTES.md) need; a verdict takes three runs of each (`--repeat 3`). A missed limit is printed and makes the command fail with `--accept` only; with `--complete` so does any run that is not `PASS`, and whatever was asked for and could not run.
- The loss (`--loss`, `--udp-loss`) is on the client's link, once each way. Every link has `--rate` Mbit/s each way and 5 ms. Runs come in a random order, by `--seed`. Use `--jobs 1` for numbers to compare: runs at the same time share the CPU.
- Business, QUIC, Meow and IP bytes are counted each by itself, all at the client. The QUIC total is that of the connection in use; ports that lost the handshake race and candidates show in the IP bytes only. Meow comes from the trace, rounded, without quiet intervals. `other_way_ip_bytes` is everything the same connection carries the other way, not acknowledgements alone.
- UDP delays are one-way: everything runs on one machine with one clock. p99 covers the packets that arrived.
- The role of a packet comes from the address of the entrance, not from its looks. How well anybody could recognize the traffic is not measured and stays unknown.

### Two-layer tunnel lab

Run in `work/` on Linux with Python 3, iproute2, util-linux, IPv6, `/dev/net/tun` and user/network namespaces available. The script captures on private veth endpoints only, retaining temporary timestamps, ports and lengths. It contacts no external servers. Two TUN interfaces each add an IPv4/UDP wrapper (56 bytes total). A user-space queue adds 8 ms each way, at most 65 ms of queueing, 60 Mbit/s downstream and `--up` Mbit/s upstream.

Compare plain, fixed and adaptive Meow for each address family without the Chrome parrot. Each case makes three authentication attempts and, on success, uploads 2 MiB capped at 6 Mbit/s. Reports goodput, loaded echo p99, UDP bytes both ways and captured inner and outer IP rates. Compare the inner rate to `max_mbps`; the outer rate includes both tunnels. An outer MTU of 1410 leaves 1354 bytes for the inner IP packet, too small for full-size fixed Meow. This is not a WAN benchmark.

Lab subprocesses default to `QUIC_GO_DISABLE_GSO=1` so plain QUIC sends individual datagrams like both framed modes. Production settings are unchanged. To reproduce the pinned quic-go plain GSO fallback race, add `-race` to `go test -c` and prefix the second Python command with `QUIC_GO_DISABLE_GSO=0`.

```sh
go test -c -o ./hachimi-lab.test -tags "$(cat release/DEFAULT_BUILD_TAGS_OTHERS),with_xhttp" -ldflags "$(cat release/LDFLAGS)" ./transport/hachimi/
python3 -I ../test/hachimi-lab.py ./hachimi-lab.test --mtu 1410 --up 8
python3 -I ../test/hachimi-lab.py ./hachimi-lab.test --mtu 1500 --up 4
```

## Tuning

`queue_target` (both ends, a duration, `30ms` by default, 1ms–1s) is the most queue the delay brake tolerates on what that end sends: the server's setting governs downloads, the client's uploads. Lower keeps latency under load down at some cost in speed on lossy or jittery paths; higher lets it fill more of a deep buffer.

`experimental_congestion` (both ends) overrides the controller's other constants, for field comparisons without a new build. It is not a stable interface: fields may change or go away once the defaults are settled. Unset fields keep the defaults.

| Field | Default | Meaning |
|---|---|---|
| `brake_queue_share` | `0.1` | tolerated queue as a share of min RTT (0–1) |
| `brake_queue_min` | `10ms` | tolerated queue at least (capped at `queue_target`) |
| `brake_max_backoff` | `4` | probe backoff after a brake, gain cycles |
| `cwnd_gain` | `1.5` | steady-state cwnd gain, BDP (1–3) |
| `ack_height_max_bdp` | `0.25` | ACK aggregation allowance, BDP (0–1) |
| `loss_max_rate` | `0.25` | cap of the compensated loss rate (0–0.5) |
| `knee_min_extra_loss` | `0.05` | probe loss over cruise loss that marks a policer (0–0.5) |
| `knee_max_backoff` | `64` | probe backoff after a policer, gain cycles |
| `stream_startup` | `false` | alternate new and established TCP streams at equal urgency; established streams retain round robin |
| `disable_brake` | `false` | turn the delay brake off |
| `disable_loss_compensation` | `false` | turn loss compensation off |
| `disable_knee` | `false` | turn policer detection off |

`stream_startup` affects local sends only: outbound for uploads, inbound for downloads. The first 32 KiB of each stream direction, request or response headers included, go through the queue of new streams, which is enough for a small page; a write beyond them is split there. The rest gets regular service, permanently. No packet length, destination or port classification; UDP is unchanged. Alternation gives scheduling opportunities, not a guaranteed bitrate, and QUIC still controls retransmissions.

```json
{
  "type": "hachimi",
  "queue_target": "20ms",
  "experimental_congestion": { "brake_queue_share": 0.05, "disable_knee": true }
}
```

## Meow v1 datagram format

A UDP payload contains a 16-byte random salt, a 4-byte big-endian sequence, 1–1356 bytes of ciphertext and a 16-byte GCM tag. Each sender starts at zero with its own salt, consumes a sequence even on failed writes, and rotates the salt and resets the sequence every 2²⁴ packets. A listener shares one send sequence; each candidate path has its own instance.

HKDF-SHA256 derives a 32-byte key from the raw UTF-8 bytes of `obfs.password` (no Base64 decoding), the current salt and the sender's info string `hachimi/meow/v1/client` or `hachimi/meow/v1/server`. The nonce is the last eight salt bytes followed by the four sequence bytes. The 20-byte header is additional authenticated data. Packets authenticate independently, can arrive out of order and only populate the key cache on success. The outer layer has no separate replay window or forward secrecy. Keep TLS certificate verification and user authentication. See `TestMeowVector` for interoperability.

[Hachimi backlog](../protocol/NOTES.md)
