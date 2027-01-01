"""Downloads of 100 KiB and 1 MiB: what they take, and whether the logs agree with the wire.

usage: sudo python3 test/mambo/ledger.py SING_BOX [--mimic mimic] [--rounds 20]

Hachimi with Meow, FEC on both ends and path selection with its defaults, once
over plain UDP and once with "mambo" to the original Mimic. The router delays
by 30 ms each way and loses nothing, or with --loss13 a share of what goes to
the client. Its capture, on the server's side and so before that loss, gives
the IP packets; the trace lines of both ends are held against it. With
SING_BOX_MAMBO_METER=1 and --samples the output is what audit.py reads. The
two carriers are two baselines: this lab says nothing about how a real network
treats either.
"""
import argparse
import json
import os
import re
import struct
import sys
import time
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from e2e import Target, configure, pattern, socks  # noqa: E402
from lab import C, PORT, R, S, Capture, Lab, check, run, transport  # noqa: E402

DELAY = 30
SIZES = (100 << 10, 1 << 20)
SOL_PACKET, PACKET_STATISTICS = 263, 6  # not in the socket module
SETTLE = 0.25  # after the last byte: repairs, acknowledgments


class Timed(Capture):
    """Capture with the time of each packet, read while it runs."""

    def loop(self):
        while True:
            try:
                packet = self.socket.recv(65535)[14:]
                self.packets.append((time.monotonic(), packet))
            except TimeoutError:
                if not self.running:
                    return
            if time.monotonic() > self.until:
                return

    def stop(self):
        self.running, self.until = False, time.monotonic() + 1
        self.thread.join()
        _, self.dropped = struct.unpack('II', self.socket.getsockopt(SOL_PACKET, PACKET_STATISTICS, 8))
        self.socket.close()
        out = []
        for at, packet in self.packets:
            parsed = transport(packet)
            if not parsed:
                continue
            protocol, source, destination, body = parsed
            if PORT not in (source[1], destination[1]):
                continue
            down = source[1] == PORT
            header = 8 if protocol == 17 else (body[12] >> 4) * 4
            out.append((at, down, (destination if down else source)[1], int.from_bytes(packet[2:4], 'big'), len(body) - header))
        return out


def fetch(size):
    """Seconds to the first and to the last byte of a download, from the SOCKS request on."""
    start = time.monotonic()
    s, _ = socks(1)
    with s:
        s.sendall(b'D%d\n' % size)
        got, first = bytearray(), 0
        while len(got) < size and (data := s.recv(1 << 18)):
            first = first or time.monotonic()
            got += data
        done = time.monotonic()
    block = pattern()
    check(bytes(got) == (block * (size // len(block) + 1))[:size], f'the download is wrong ({len(got)} of {size} bytes)')
    return start, first - start, done - start


def rank(values, percent):
    """The nearest-rank percentile, in ms."""
    return sorted(values)[(percent * len(values) + 99) // 100 - 1] * 1000


def logged(log, name):
    """The sum of a field a/b/c over all trace lines."""
    sums = [0, 0, 0]
    for line in log.splitlines():
        if 'trace: c=' in line and (found := re.search(rf' {name}=(\d+)/(\d+)/(\d+)', line)):
            sums = [a + int(b) for a, b in zip(sums, found.groups())]
    return sums


def by_connection(name, log, address, field, wire):
    """Holds each connection's trace lines against its port in the capture. A
    connection whose end is not in the log may lack its last lines there."""
    ports = {c: int(port) for c, port in re.findall(rf'event: open (c=\w+) .*?{address}=\S+:(\d+) ', log)}
    closed = set(re.findall(r'event: close (c=\w+) ', log))
    groups = {True: [], False: []}
    for c, port in ports.items():
        lines = '\n'.join(line for line in log.splitlines() if f'trace: {c} ' in line)
        groups[c in closed].append((sum(logged(lines, field)), wire.get(port, 0) / 1024, c, lines.count('\n') + bool(lines)))
    for ended, rows in groups.items():
        if rows:
            print(f'{name} {field}, {len(rows)} connections {"with" if ended else "WITHOUT"} their end in the log: '
                  f'{sum(r[0] for r in rows)} of {sum(r[1] for r in rows):.0f} KiB on the wire; the least complete: '
                  + ', '.join(f'{r[0]}/{r[1]:.0f} in {r[3]} lines' for r in sorted(rows, key=lambda r: r[0] / max(r[1], 1))[:6]))


def scenario(lab, options, carrier):
    if carrier == 'mambo':
        lab.original('server')
    for device in ('mbrc', 'mbrs'):
        loss = ['loss', '13%'] if options.loss13 and device == 'mbrc' else []
        run('tc', 'qdisc', 'add', 'dev', device, 'root', 'netem', 'limit', '20000', 'delay', f'{DELAY}ms', *loss, ns=R)
    server_config, client_config = configure(lab.dir, carrier)
    with open(client_config) as f:
        config = json.load(f)
    config['log']['level'] = 'info'
    outbound = config['outbounds'][0]
    del outbound['disable_chrome_parrot']
    outbound['path_selection'] = {'enabled': True}
    if options.default_ports:
        outbound.pop('handshake_ports', None)
    print(f'profile {carrier} down_loss_pct={13 if options.loss13 else 0} '
          f'handshake_ports={outbound.get("handshake_ports", "default")}')
    with open(client_config, 'w') as f:
        json.dump(config, f)
    server = lab.start('server', [options.sing_box, '--disable-color', 'run', '-c', server_config], S, 'sing-box started')
    Target()

    capture, rows, failed, logs = Timed(), {}, [], ''

    def client():
        return lab.start('client', [options.sing_box, '--disable-color', 'run', '-c', client_config], C, 'sing-box started')

    def collect(process, label):
        text = process.log()
        if options.samples:
            for line in text.splitlines():
                if 'mambo_meter v=1 ' in line:
                    print('client_meter', carrier, label, line[line.index('mambo_meter v=1 '):])
        return text

    trials = {}

    def one(kind, size, trial):
        try:
            start, first, done = fetch(size)
        except Exception as error:
            failed.append(f'{kind} {size} {trial}: {error!r}')
            return
        trials[start] = trial
        time.sleep(SETTLE)
        rows.setdefault((kind, size), []).append((start, time.monotonic(), first, done))

    for trial in range(options.rounds):
        for size in SIZES:
            process = client()
            one('cold', size, trial)
            process.stop()
            logs += collect(process, f'cold-{size}-{trial}')
    process = client()
    fetch(SIZES[-1])
    time.sleep(3)
    for trial in range(options.rounds):
        for size in SIZES:
            time.sleep(1)
            one('warm', size, trial)
    process.stop()
    logs += collect(process, 'warm')
    time.sleep(1)
    packets = capture.stop()

    # The handshake's port of every connection, as the client names it.
    mains = [int(p) for p in re.findall(r'event: open c=\w+ role=both local=\S+:(\d+) ', logs)]
    if options.samples:
        for (kind, size), group in rows.items():
            for i, (start, end, first, done) in enumerate(group):
                wire = [0, 0]
                for at, down, _, length, _ in packets:
                    if start <= at < end:
                        wire[int(down)] += length
                print('sample ' + json.dumps(dict(v=1, carrier=carrier, kind=kind, size_B=size,
                      trial=trials[start], success_index=i, start_s=start, end_s=end, first_s=first, done_s=done,
                      ip_up_B=wire[0], ip_down_B=wire[1], down_loss_pct=13 if options.loss13 else 0,
                      handshake_ports=outbound.get('handshake_ports', 'default'))))
        for message in failed:
            print('failed_sample', carrier, message.split(':', 1)[0])
    # What the router really dropped, warm-up included, and what the capture missed.
    for device in ('mbrc', 'mbrs'):
        sent, dropped = re.search(r'Sent \d+ bytes (\d+) pkt \(dropped (\d+)', run('tc', '-s', 'qdisc', 'show', 'dev', device, ns=R)).groups()
        print(f'qdisc {carrier} {device} passed={sent} dropped={dropped}')
    print(f'capture {carrier} packets={len(packets)} missed={capture.dropped}')
    print('candidates: ports that are not a handshake\'s: other attempts, probes, paths switched to')
    print(f'carrier {carrier}, round trip {2 * DELAY} ms, down loss {13 if options.loss13 else 0}%; {len(mains)} connections, '
          f'{len(re.findall("switched to", logs))} path switches, {len(failed)} downloads failed')
    for (kind, size), samples in rows.items():
        firsts, dones = [s[2] for s in samples], [s[3] for s in samples]
        total = {(down, main): [0, 0, 0] for down in (True, False) for main in (True, False)}
        for start, end, _, _ in samples:
            for at, down, port, length, payload in packets:
                if start <= at <= end:
                    entry = total[down, port in mains]
                    entry[0] += 1
                    entry[1] += length
                    entry[2] += payload
        n = len(samples)
        conn = sum(total[d, True][1] for d in (True, False))
        other = sum(total[d, False][1] for d in (True, False))
        print(f'{kind} {size}: ok {n}/{options.rounds}, first p50 {rank(firsts, 50):.0f} p95 {rank(firsts, 95):.0f} ms, '
              f'done p50 {rank(dones, 50):.0f} p95 {rank(dones, 95):.0f} ms, '
              f'goodput {size * 8e-3 / rank(dones, 50):.1f} Mbit/s; IP KiB down {total[True, True][1] / n / 1024:.1f} up {total[False, True][1] / n / 1024:.1f}, '
              f'candidates down {total[True, False][1] / n / 1024:.1f} up {total[False, False][1] / n / 1024:.1f}; '
              f'extra {100 * (conn / n / size - 1):.1f}%, with candidates {100 * ((conn + other) / n / size - 1):.1f}%')
    payload = {down: sum(p[4] for p in packets if p[1] == down and p[2] in mains) for down in (True, False)}
    frames = sum(1 for p in packets if p[1] and p[2] in mains and p[4] > 0)
    bare = sum(1 for p in packets if p[4] == 0)
    server_log = server.log()
    print(f'KiB on the handshake paths: captured down {payload[True] >> 10} up {payload[False] >> 10}; in the trace lines (src/rep/rest) '
          f'server tx {logged(server_log, "tx_kib")} rx {logged(server_log, "rx_kib")}, client tx {logged(logs, "tx_kib")} rx {logged(logs, "rx_kib")}')
    print(f'datagrams down {frames}; server tx_net {logged(server_log, "tx_net")} client rx_net {logged(logs, "rx_net")} (arrived/lost/rebuilt); '
          f'{bare} packets without payload')
    wire = {}
    for _, down, port, _, length in packets:
        if down and port in mains:
            wire[port] = wire.get(port, 0) + length
    by_connection('client', logs, 'local', 'rx_kib', wire)
    by_connection('server', server_log, 'peer', 'tx_kib', wire)
    for name, log in (('client', logs), ('server', server_log)):
        # Is it only the end of a connection? Then the next line is its close.
        lines = [line for line in log.splitlines() if 'trace: c=' in line or 'event: close' in line]
        found = [i for i, line in enumerate(lines) if 'write_errors' in line]
        last = sum(any('event: close' in line and re.search(r'c=\w+', lines[i])[0] in line for line in lines[i + 1:i + 2]) for i in found)
        print(f'{name}: {len(found)} trace lines with write errors, {last} of them the last of their connection'
              + (': ' + lines[found[0]][-300:] if found else ''))
    closes = [sum(map(int, f)) for f in re.findall(r'fec_close .* rx=(\d+)/(\d+)/(\d+)/(\d+) ', logs)]
    print(f'fec_close: {len(closes)} lines, {sum(closes) >> 10} KiB received')
    check(not failed, failed)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('sing_box', type=os.path.abspath)
    parser.add_argument('--mimic', default='mimic')
    parser.add_argument('--rounds', type=int, default=20)
    parser.add_argument('--default-ports', action='store_true', help='inherit outbound handshake_ports instead of forcing 1')
    parser.add_argument('--loss13', action='store_true', help='apply 13 percent random loss to the client-facing egress only')
    parser.add_argument('--samples', action='store_true', help='emit per-success JSON and separate failure markers')
    options = parser.parse_args()
    failed = 0
    for carrier in ('udp', 'mambo'):
        with Lab(options.mimic) as lab:
            try:
                scenario(lab, options, carrier)
            except BaseException:
                lab.dump()
                print('FAIL')
                traceback.print_exc(file=sys.stdout)
                failed = 1
    if not failed:
        print('PASS')
    return failed


if __name__ == '__main__':
    sys.exit(main())
