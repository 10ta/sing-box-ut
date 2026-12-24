# manbo

**English** · [简体中文](README.zh-CN.md)

Carries Hachimi's UDP to a server that runs the original [Mimic](https://github.com/hack3ric/mimic), from Linux, Windows or rooted Android.

```text
Hachimi client → 127.0.0.1:27129 → manbo ═ TCP-shaped segments ═ Mimic → Hachimi server
```

> [!IMPORTANT]
> Experimental. Tested on Linux in network namespaces only, on no public network and no other platform yet: see [the status table](#-limitations--roadmap).

## 💡 Why

Some networks slow UDP down and leave TCP alone. Mimic disguises UDP as TCP, but needs Linux with eBPF at both ends. manbo is a small client for devices without it. The server stays the original Mimic. sing-box, Hachimi, Meow, FEC and path selection stay as they are: only the address the client dials changes.

Every local source port gets a TCP port of its own, so the candidates of `path_selection` remain separate paths. manbo sees only the outer UDP datagrams. It knows no password, key or certificate, repeats nothing and encrypts nothing.

On a Linux client that can run Mimic, prefer Mimic itself: it works in the kernel and needs no local address.

## 🚀 Quick Start

The examples use the server `203.0.113.10`, its interface `eth0`, the port 27031 and the certificate name `example.com`. Commands are for fish, as root.

1. **Server.** Install [Mimic 0.7.2](https://github.com/hack3ric/mimic/releases/tag/v0.7.2) and put one line into `/etc/mimic/eth0.conf`. Use a port of its own: with this filter, plain UDP and real TCP no longer work on it.

   ```properties
   filter = local=203.0.113.10:27031
   ```

   ```fish
   systemctl enable --now mimic@eth0
   mimic show eth0
   ```

   `mimic show` lists the filter. Open TCP port 27031 in the provider's firewall.

2. **Server.** Add the inbound of [Configuration](#-configuration) to sing-box and restart it.

3. **Client.** Check, then run. `check` sends nothing.

   ```fish
   ./manbo check -remote 203.0.113.10:27031
   ./manbo run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031
   ```

   `check` prints only `ok` lines. `run` prints `ready: 127.0.0.1:27129 -> 203.0.113.10:27031 …`. This means that the local entry is open, not that the server answers.

4. **Client.** Point the outbound at `127.0.0.1:27129` as in [Configuration](#-configuration), keep `tls.server_name`, and start sing-box. With `-v`, manbo reports `established in …` for each path.

## 📦 Installation

Build with the Go version of [go.mod](go.mod), or take the `manbo` artifact of a run of the `manbo` workflow. In this directory:

```fish
env CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o manbo ./cmd/manbo
env CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o manbo.exe ./cmd/manbo
env CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o manbo-android ./cmd/manbo
```

**Linux.** Needs `CAP_NET_ADMIN` and `CAP_NET_RAW`. Changes no firewall rule or route. As a service, `/etc/systemd/system/manbo.service`:

```ini
[Unit]
Description=manbo: Hachimi over Mimic
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/manbo run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031
DynamicUser=yes
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW
NoNewPrivileges=yes
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

**Windows (AMD64).** Needs an administrator. Take `x64\WinDivert.dll` and `x64\WinDivert64.sys` from [WinDivert-2.2.2-A.zip](https://github.com/basil00/WinDivert/releases/download/v2.2.2/WinDivert-2.2.2-A.zip) and put them next to `manbo.exe`, in a folder only administrators can write to. manbo checks their hashes. `check` loads nothing. `run` installs the signed WinDivert driver when the first path opens.

```powershell
.\manbo.exe check -remote 203.0.113.10:27031
.\manbo.exe run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031
```

**Android (ARM64, rooted).** Uses the same sockets as Linux. SELinux stays enforcing; if `check` fails, the device is not supported.

```fish
adb push manbo-android /data/local/tmp/manbo
adb shell su -c "chmod 755 /data/local/tmp/manbo"
adb shell su -c "/data/local/tmp/manbo check -remote 203.0.113.10:27031"
adb shell su -c "/data/local/tmp/manbo run -listen 127.0.0.1:27129 -remote 203.0.113.10:27031"
```

## 🔧 Configuration

Server, also in [examples/server.json](examples/server.json). Certificate and passwords are those of any Hachimi server. Without Meow, start sing-box with the environment variable `QUIC_GO_DISABLE_GSO=true`: Mimic cannot take batches of datagrams.

```json
{
  "log": { "level": "info", "timestamp": true },
  "inbounds": [
    {
      "type": "hachimi",
      "tag": "hachimi-mimic",
      "hachimi_trace": true,
      "listen": "203.0.113.10",
      "listen_port": 27031,
      "users": [{ "name": "me", "password": "<PASSWORD>" }],
      "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
      "tls": {
        "enabled": true,
        "certificate_path": "/etc/hachimi/cert.pem",
        "key_path": "/etc/hachimi/key.pem"
      }
    }
  ],
  "outbounds": [{ "type": "direct", "tag": "direct" }]
}
```

Client, also in [examples/client.json](examples/client.json). `route_exclude_address` keeps manbo's own packets out of the TUN; it also keeps other traffic to the server out of the proxy. Without a TUN inbound it is not needed.

```json
{
  "log": { "level": "info", "timestamp": true },
  "inbounds": [
    {
      "type": "tun",
      "tag": "tun-in",
      "address": ["172.19.0.1/30"],
      "auto_route": true,
      "strict_route": true,
      "route_exclude_address": ["203.0.113.10/32"]
    }
  ],
  "outbounds": [
    {
      "type": "hachimi",
      "tag": "hachimi-manbo",
      "hachimi_trace": true,
      "server": "127.0.0.1",
      "server_port": 27129,
      "password": "<PASSWORD>",
      "obfs": { "type": "meow", "password": "<OBFS_PASSWORD>", "fec": true },
      "path_selection": { "enabled": true },
      "tls": { "enabled": true, "server_name": "example.com" }
    }
  ],
  "route": { "auto_detect_interface": true, "final": "hachimi-manbo" }
}
```

| Option of `manbo run` | Default | Meaning |
|---|---|---|
| `-listen` | required | local UDP entry; loopback only, same address family as `-remote` |
| `-remote` | required | IP address and port of the server; the only destination |
| `-interface` | as routed | use this network interface |
| `-mark` | none; Android `0x20000` | routing mark of outgoing packets. The default on Android bypasses the VPN |
| `-windivert` | folder of `manbo.exe` | where the two WinDivert files are |
| `-v` | off | log each path and, every 5 s, the counters |

`check` takes the same options except `-listen` and `-v`. One process serves one server; run another for a second one.

> [!WARNING]
> The entry has no authentication. Every program on the device can send datagrams through it, but only to `-remote`. The Hachimi server still authenticates its clients.

## 🧠 How It Works

Each datagram becomes one segment, 12 bytes longer than over UDP, with a plausible TCP header. There is no byte stream: a lost segment delays nothing, and QUIC repairs the loss. A full Meow packet of 1392 bytes makes 1432 bytes over IPv4 and 1452 over IPv6. Longer datagrams than the MTU allows are dropped and logged, never fragmented.

- **Linux and Android:** a TCP socket in repair mode holds the port and keeps the kernel from answering. A raw socket sends, a packet socket receives. All end with the process.
- **Windows:** a bound socket holds the port. WinDivert takes only the segments of that one connection.

A path without a connection closes after 60 s, one without data after 600 s. There are at most 256. After a change of network or after sleep, connections start over.

[COMPAT.md](COMPAT.md) lists each behaviour of Mimic, its source and its test, and where manbo differs.

## 📁 Project Structure

```text
cmd/manbo/                 commands, local entry, paths, counters
internal/mimic/            wire format and connection state, no I/O
internal/mimic/mimictest/  model of the peer, for tests
internal/backend/          Linux and Android, Windows
examples/                  the configurations above
test/                      tests against the original Mimic and sing-box
```

## 🔨 Development

```fish
go vet ./...
go test -count=1 -race ./...
python3 test/check-docs.py /usr/bin/sing-box
python3 test/interop.py ./manbo
python3 test/e2e.py ./manbo /usr/bin/sing-box
```

The last two need root, Linux, Mimic 0.7.2 with its kernel module, iproute2, ethtool and nftables. They use network namespaces of their own. `interop.py` runs manbo against the original Mimic. `e2e.py` runs Hachimi with Meow, FEC and path selection over it and makes the path change; `--carrier mimic` measures the original client the same way. Every script ends with `PASS`. The `manbo` workflow runs all of this and publishes nothing.

## ❓ FAQ & Troubleshooting

| Symptom | Cause and remedy |
|---|---|
| `refused (no Mimic on that port?)` | A TCP stack answered. Check Mimic's filter, interface and port on the server |
| `timed out` | Nothing answered: firewall, wrong address, or a network that drops it |
| The connection is up, sing-box is not | Compare passwords, `obfs`, `fec` and `tls.server_name`, as without manbo |
| `reset by the peer`, again and again, behind a gateway that runs Mimic itself | The gateway takes the segments for its own. Use a server port that is not in its filters |
| `reserve a TCP port`, `TCP_REPAIR` | Root or the two capabilities are missing |
| `the system merges incoming segments` | Windows: turn off receive segment coalescing on that adapter |
| `dropping a datagram of … bytes` | The path's MTU is too small |
| sing-box cannot bind, or `run` reports the address in use | Another program has the port of `-listen`; choose another in both places |

manbo never falls back to plain UDP. Keep the native outbound in your configuration to compare and to return to.

**Going back:** select the native outbound, stop sing-box or let its connections end, then stop manbo. Linux and Android keep nothing. On Windows the driver may stay loaded; if no other program uses WinDivert, `sc stop WinDivert` and `sc delete WinDivert` remove it. On the server, remove the filter line and restart `mimic@eth0`.

## 🚧 Limitations & Roadmap

| Platform | Status | Evidence or what is missing |
|---|---|---|
| Linux AMD64, in the lab | passed | `interop.py` and `e2e.py` in the `manbo` workflow |
| Linux, public network | not tested | a client and a server |
| Windows AMD64 | not tested | a machine: driver, TUN on and off, sleep |
| Windows ARM64 | blocked | WinDivert 2.2.2 has no signed ARM64 driver |
| Android ARM64, Wi-Fi | not tested | a rooted device |
| Android ARM64, cellular | not tested | a rooted device |

- Speaks Mimic's default options only: no padding, no `max-window`.
- A local source port that is closed and used again keeps its TCP port, as it would with plain UDP.
- No name resolution: `-remote` is an address.

## 📄 License

manbo is part of sing-box-ut and under its [license](../../LICENSE).

| Component | License | Use |
|---|---|---|
| [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) v0.50.0 | BSD-3-Clause | compiled in |
| [WinDivert](https://github.com/basil00/WinDivert) 2.2.2 | LGPL-3.0 or GPL-2.0 | separate files on Windows, not distributed here |
| [Mimic](https://github.com/hack3ric/mimic) 0.7.2 | GPL-2.0-only | the server; no code taken from it |
