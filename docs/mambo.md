# mambo

**English** · [简体中文](mambo.zh-CN.md)

`"mambo": true` is a dial option for outbounds. It sends their UDP to a server that runs the original [Mimic](https://github.com/hack3ric/mimic), which makes each datagram look like a segment of a TCP connection. It helps where a network slows down or drops UDP but not TCP. Mimic itself needs Linux with eBPF at both ends; with mambo the client can be a Windows computer, a rooted Android phone or any Linux.

```text
hachimi outbound ─ mambo ═ TCP-shaped segments ═ Mimic ─ hachimi inbound
```

The protocol above does not change: password, TLS, Meow, FEC and `path_selection` stay as they are. Each UDP socket has a TCP port of its own, so the candidates of `path_selection` remain separate routes. A lost segment does not hold up those behind it, and mambo neither encrypts nor repeats anything.

> [!NOTE]
> Experimental. Off by default, and without it nothing of it runs.

## Server

1. Install [Mimic 0.7.2](https://github.com/hack3ric/mimic/releases/tag/v0.7.2) and put one line into `/etc/mimic/eth0.conf`, with the address of the network card. `0.0.0.0` does not work there.

   ```properties
   filter = local=203.0.113.10:27031
   ```

   ```fish
   systemctl enable --now mimic@eth0
   mimic show eth0
   ```

   Take a port of its own: neither plain UDP nor real TCP works on it any more. Allow it for **TCP** in the provider's firewall.

2. Add an inbound on that port. It is an ordinary one:

```json
{
  "type": "hachimi",
  "tag": "hachimi-mimic",
  "listen": "203.0.113.10",
  "listen_port": 27031,
  "users": [{ "name": "me", "password": "<PASSWORD>" }],
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
  "tls": { "enabled": true, "certificate_path": "/etc/hachimi/cert.pem", "key_path": "/etc/hachimi/key.pem" }
}
```

Without Meow, start sing-box with the environment variable `QUIC_GO_DISABLE_GSO=true`: Mimic cannot take batches of datagrams.

## Client

```jsonc
{
  "type": "hachimi",
  "tag": "hachimi-mambo",
  "server": "example.com",
  "server_port": 27031, // the port Mimic guards on the server
  "mambo": true, // UDP leaves as segments of a TCP connection
  "password": "<PASSWORD>",
  "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
  "path_selection": { "enabled": true },
  "tls": { "enabled": true, "server_name": "example.com" }
}
```

| | |
|---|---|
| Works with | outbounds that use UDP: `hachimi`, `hysteria2`, `hysteria`, `tuic`, `masque-client`, a `wireguard` endpoint without `listen_port`, `direct` to one server |
| Every port | all of `server_ports` must be in Mimic's filter |
| TCP of the same outbound | is left alone |
| Refused | together with `detour`, and in Tailscale |
| Way out | `auto_detect_interface`, `bind_interface`, `routing_mark` and the bind addresses apply. A TUN needs no `route_exclude_address` |
| Size | 12 bytes more than UDP. On an MTU of 1500, datagrams up to 1460 bytes over IPv4 and 1440 over IPv6; longer ones are dropped |

## Platforms

| System | | Needs |
|---|---|---|
| Windows x64, x86 | ✅ | administrator rights: SFW's service has them. The WinDivert driver is part of sing-box |
| Linux | ✅ | root, or `CAP_NET_RAW` and `CAP_NET_ADMIN` |
| Windows on ARM64 | ❌ | WinDivert has no signed driver |
| Android app | ✅ | root, granted to the app. Its root process, the one `auto_redirect` uses, holds the connections |
| macOS, iOS | ❌ | an app may not send TCP segments of its own |

Where it is not supported the config still loads; the outbound fails when it is used. It never falls back to plain UDP, so keep an outbound without `mambo` beside it.

## Messages

At level `info` each connection says `mambo: … established in …`.

| Message | Cause |
|---|---|
| `refused the connection: no Mimic guards that port` | a TCP stack answered. Check the filter, the network card and the port on the server |
| `no answer from …` | a firewall, a wrong address, or the network drops it |
| `needs administrator rights`, `needs root`, `root process: …` | see [Platforms](#platforms) |
| `the network adapter merges incoming segments` | Windows: turn off receive segment coalescing for the card, `Disable-NetAdapterRsc -Name "Ethernet"` in an elevated PowerShell |
| `dropping a datagram of … bytes` | the MTU is too small for it |
| established, but the outbound does not work | as without mambo: password, `obfs`, `fec`, `tls.server_name` |

Behind a gateway that runs Mimic for the same port, connections are reset again and again: use a port that is not in its filter.

Like a UDP socket, mambo reports success for datagrams it drops, and the protocol above takes them for losses on the way. To tell the two apart, start sing-box with the environment variable `SING_BOX_MAMBO_METER=1`: at level `info`, each connection then logs its counts since it was made every 5 seconds and when it is closed, as `mambo_meter …`, in `datagrams/bytes`:

| Field | Datagrams |
|---|---|
| `req` | given to mambo. Always the sum of the fields below, up to `senderr` |
| `submit` | taken by the system, which may still drop them |
| `pending` | waiting for the connection to come up |
| `mtu` | too long |
| `full`, `expired`, `abandoned` | waited for the connection: too many, too long, or until it was closed |
| `window`, `backoff` | the server's window was used up; the last connection was lost a moment ago |
| `senderr` | refused by the system, for example because a queue was full |

`ctrl_ok` and `ctrl_err` count segments without data. `rx_enq` and `rx_full` count incoming datagrams that were queued or found the queue full, `rx_merge` and `rx_bad` segments that could not be used. On Android the connections live in the root process, so the variable counts there.

## How it works

On Windows sing-box's own WinDivert takes the segments of this one connection before the TCP stack sees them; a bound socket reserves the port. On Linux and Android a socket in repair mode does that, segments leave through a raw socket and are read from a packet socket. No firewall rule and no route is changed, and nothing remains when sing-box ends, but Windows may keep the driver loaded.

[mambo-compat.md](mambo-compat.md) lists each behaviour of Mimic with its source and test.
