# hachimi

**English** · [简体中文](hachimi.zh-CN.md)

`hachimi` is a new inbound and outbound pair built from hysteria2: the same wire format, options and port hopping, with its own congestion control at both ends (the server's governs downloads). Hysteria 2 under load either sends at a fixed rate (Brutal) or lets sing-quic's BBR fill the bottleneck queue; measured at peak hours, a download added 326–375 ms of latency with BBR (any profile), 159 ms with Brutal and 54 ms with tsubasa rc3. hachimi's controller is BBR with these changes:

- Delay brake: when a round's smallest RTT sample stays above min RTT + a tenth of it (at least 10 ms, at most 30 ms) while not probing, the bandwidth estimate was too high: it is reset to the rate the round delivered, the queue is drained, and probing backs off (up to every 8th cycle).
- Loss compensation: pacing = gain × bandwidth / (1 − p), with p measured on packets sent in the drain phase (below capacity, so their loss is the path's), capped at 25 %.
- Policer detection: when probe packets lose clearly more than cruise packets (by 5 points and 2 standard errors), the estimate is capped at what the cruise phase delivered and probing backs off (up to every 64th cycle); a probe without extra loss lifts the cap.
- At most 1.5 BDP in flight in steady state (BBR: 2), and at most 0.25 BDP more for ACK aggregation.
- `max_mbps`: an optional cap in Mbit/s on the wire, shared by all connections of the inbound (what the server sends) or outbound (what the client sends).

Differences from hysteria2's options: no `up_mbps`, `down_mbps`, `ignore_client_bandwidth`, `bbr_profile`, `brutal_debug` or `realm`; `obfs` is `gecko` only (salamander is refused: gecko is salamander plus a split, padded handshake, so its first packets have no fixed size). A hysteria2 client can use a hachimi server (it gets hachimi's control for downloads, never Brutal), and a hachimi client can use a hysteria2 server. `ut_reroute` does not apply to hachimi yet.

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
  "obfs": { "type": "gecko", "password": "<OBFS_PASSWORD>" }, // gecko only; omit for none
  // "max_mbps": 0, // cap on what the client sends, Mbit/s on the wire; 0 = none
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

Next: repairing tail losses with forward error correction (changes the wire format), then choosing among several server ports by measurement, in place of `ut_reroute`.
