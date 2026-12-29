# mambo: compatibility with Mimic

For work on `overlay/common/mambo/`. The guide is [mambo.md](mambo.md).

Target: [Mimic](https://github.com/hack3ric/mimic) v0.7.2 (`a29aa92b`) with its default options: no padding, no `max-window`. The wire format of v0.7.1 is the same; the tests run against 0.7.2 only. After v0.7.2, up to `3c7f8057` (2026-12-22), Mimic changes how its BPF programs are built and chained, not the wire format. mambo is the connecting side. The peer is always the original.

mambo is written from the behaviour below. It contains no source code of Mimic, which is GPL-2.0-only.

| Source in Mimic | Behaviour | Test |
|---|---|---|
| `bpf/egress.c` `mangle_data`, `bpf/ingress.c` `restore_data` | The first 12 bytes of a datagram travel at its end: a data segment is a 20-byte TCP header, bytes 12…, bytes 0–11. 12 bytes longer than UDP | `TestDataSegments`, `TestOriginalVectors`, `case_echo` |
| `bpf/egress.c` `update_tcp_header` | Data carries ACK, and PSH only for 0 or 1 byte. Its window field is the window divided by 4096 | `TestDataSegments`, `TestLayout` |
| `bpf/egress.c`, `bpf/ingress.c` (checksums) | A full TCP checksum over the rearranged payload, for even and odd lengths | `TestDataSegments`, `TestOriginalVectors` |
| `src/run.c` `handle_send_ctrl_packet` | SYN: window 65535, MSS, window scale 12, SACK permitted. A window probe is one byte without PSH | `TestControlSegments`, `TestHandshake` |
| `bpf/ingress.c` `read_tcp_options` | Unknown options are skipped, malformed ones rejected | `TestParseRejects`, `FuzzReceive` |
| `bpf/ingress.c` `CONN_SYN_SENT`, `CONN_SYN_RECV` | Three-way handshake and simultaneous open. The segment that completes the handshake is not delivered | `TestHandshake`, `TestSimultaneousOpen` |
| `bpf/ingress.c` `CONN_ESTABLISHED` | Order of tests: keepalive (`seq == ack − 1`, under 2 bytes), its answer, window probe, window update, data | `TestPeerProbeAndKeepalive`, `TestKeepalive`, `TestWindow` |
| `bpf/ingress.c`, `common/defs.h` `DEFAULT_WINDOW` | The receiver advertises the full window again at a random point between a quarter and a half of it | `TestWindow` |
| `bpf/egress.c` (window) | Below half of the peer's window: one probe per 10 ms. Used up: datagrams are dropped | `TestWindowUsedUp` |
| `common/defs.h`, `src/run.c` `do_routine` | SYN every 2 s, given up after 8 s. Keepalive after 180 s, every 10 s, given up after 40 s. Closed after 600 s without data | `TestHandshakeTimeout`, `TestKeepalive`, `TestIdleSessionExpires` |
| `common/defs.h` `conn_cooldown`, `conn_reset` | Pauses of 5, 10, 20, 40 s after a failure | `TestHandshakeTimeout`, `TestResetAndReconnect` |
| `bpf/ingress.c` (RST, FIN) | RST ends a connection, FIN is answered with RST. A reset of Mimic has no ACK flag | `TestResetAndReconnect`, `TestStrayResetWhileConnecting`, `case_restart` |
| `src/queue.c` `packet_buf_push`, `packet_buf_consume` | Datagrams of the handshake wait and leave once, in order | `TestHandshake`, `TestHeldIsBounded` |

## Deliberate differences

| Case | Original | mambo | Reason |
|---|---|---|---|
| Late duplicate SYN-ACK | resets the connection | acknowledges it | a delayed control segment must not end a working path |
| Connection lost after 5 s or more | pauses | opens again with the next datagram | a restarted server should cost one round trip |
| Reset during the handshake, without ACK | resets and pauses | repeats the SYN once | the peer may still have held the connection before |
| Reset during the handshake, with a matching ACK | the same | closes the socket with an error | it comes from a TCP stack: no Mimic there. The protocol above need not wait for its own timeout |
| SYN of the peer while idle | accepts it | answers with a reset | only the client opens connections |
| SYN of the peer on an open connection | resets with sequence number 0 | resets with the current one | firewalls that track connections drop a reset out of sequence |
| Late segment | moves the acknowledgment back | never moves it back | firewalls that track connections see a plausible one |
| Unanswered SYN | repeated after 2 s | repeated after 0.3 s, 0.6 s, then every 1 s | a lost packet holds up a new path for less long. The original answers a repeated SYN until the handshake is complete, and resets the connection for one that comes later; mambo sends none after its ACK |
| Waiting datagrams | 256 packets, 256 KiB | 64 packets, 96 KiB, 3 s | QUIC has repeated older ones |

## Merged segments

The acknowledgment number stays the same while only one side sends, so network cards and kernels merge a burst into one long segment (GRO, LRO, RSC), and the bounds of the datagrams are lost. [Mimic #45](https://github.com/hack3ric/mimic/pull/45) proposed random acknowledgment numbers against it; it was closed because firewalls that track connections drop such segments. mambo keeps the numbers plausible. On Linux the kernel tells the size of the merged segments and mambo cuts them there (`case_merged`, `TestConnMergedSegments`). WinDivert does not tell it: mambo drops the segment and warns once.
