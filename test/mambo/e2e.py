"""Hachimi with the dial option "mambo": Meow, FEC and path selection together.

usage: sudo python3 test/mambo/e2e.py SING_BOX [--mimic mimic] [--carrier mambo|mimic|udp] [--split]

A sing-box client and server in the namespaces of lab.py. The router delays
the first connection it sees by 60 ms each way and later ones by 5 ms, so the
path of the handshake is slow and every other one fast. A TCP stream and a UDP
session opened before the switch must go on over it, whole. --carrier mimic
runs the original on the client instead, udp nothing at all: the same numbers
to compare with. --split gives the download a connection of its own over the
other carrier; then both have a slow first path and both must leave it.
"""
import argparse
import hashlib
import json
import os
import re
import socket
import struct
import sys
import threading
import time
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from lab import C, PORT, R, S, SERVER, Capture, Lab, check, enter, run, wait  # noqa: E402

SOCKS = 1080
TARGET = 8000
SLOW, FAST = 60, 5
LOSS = 2


def delays():
    """Mark connections in the router: 1 for the first, 2 for the others."""
    rules = '\n'.join(
        f'ct state new ct mark 0 meta l4proto {{ tcp, udp }} th dport {port} ct mark set numgen inc mod 1000000 offset 1'
        for port in (PORT, PORT + 1))
    run('nft', '-f', '-', ns=R, input=f'''
        table inet lab {{
            chain forward {{
                type filter hook forward priority 0;
                {rules}
                ct state invalid counter
                ct mark 1 meta mark set 1
                ct mark > 1 meta mark set 2
            }}
        }}''')
    # What conntrack calls invalid has no mark, and would pass undelayed.
    run('sysctl', '-qw', 'net.netfilter.nf_conntrack_tcp_be_liberal=1', ns=R)
    for device in ('mbrc', 'mbrs'):
        run('tc', 'qdisc', 'add', 'dev', device, 'root', 'handle', '1:', 'prio', 'bands', '3',
            'priomap', *['2'] * 16, ns=R)
        for mark, delay in ((1, SLOW), (2, FAST)):
            run('tc', 'qdisc', 'add', 'dev', device, 'parent', f'1:{mark}', 'handle', f'1{mark}:', 'netem',
                'limit', '20000', 'delay', f'{delay}ms', 'loss', f'{LOSS}%', ns=R)
            for i, protocol in enumerate(('ip', 'ipv6')):
                run('tc', 'filter', 'add', 'dev', device, 'parent', '1:', 'protocol', protocol, 'prio', 1 + i,
                    'handle', mark, 'fw', 'flowid', f'1:{mark}', ns=R)


def configure(directory, carrier, split=False):
    key, cert = os.path.join(directory, 'key.pem'), os.path.join(directory, 'cert.pem')
    run('openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '2',
        '-subj', '/CN=mambo.test', '-addext', 'subjectAltName=DNS:mambo.test', '-keyout', key, '-out', cert)
    obfs = {'type': 'meow', 'password': os.urandom(24).hex(), 'fec': True}
    password = os.urandom(16).hex()
    server = {
        'log': {'level': 'info', 'timestamp': True},
        'inbounds': [{
            'type': 'hachimi', 'tag': f'hachimi-in-{port}', 'hachimi_trace': True, 'listen': SERVER[4], 'listen_port': port,
            'users': [{'name': 'test', 'password': password}], 'obfs': obfs,
            'tls': {'enabled': True, 'certificate_path': cert, 'key_path': key},
        } for port in (PORT, PORT + 1)],
        'outbounds': [{'type': 'direct', 'tag': 'direct'}],
    }
    client = {
        'log': {'level': 'debug', 'timestamp': True},
        'inbounds': [{'type': 'socks', 'tag': 'socks', 'listen': '127.0.0.1', 'listen_port': SOCKS}],
        'outbounds': [{
            'type': 'hachimi', 'tag': 'hachimi-out', 'hachimi_trace': True,
            'server': SERVER[4], 'server_port': PORT, **({'mambo': True} if carrier == 'mambo' else {}),
            **({'download': {'server_port': PORT + 1, 'mambo': carrier == 'udp'}} if split else {}),
            'password': password, 'obfs': obfs, 'disable_chrome_parrot': True,
            # One port: the slow path must be that of the handshake.
            'handshake_ports': 1,
            'path_selection': {'enabled': True, 'candidates': 3},
            'tls': {'enabled': True, 'server_name': 'mambo.test', 'certificate_path': cert},
        }],
    }
    paths = []
    for name, content in (('server', server), ('client', client)):
        paths.append(os.path.join(directory, f'{name}.json'))
        with open(paths[-1], 'w') as f:
            json.dump(content, f, indent=1)
    return paths


def receive(s, n):
    data = b''
    while len(data) < n:
        part = s.recv(n - len(data))
        check(part, 'the connection was closed')
        data += part
    return data


def socks(command, port=TARGET):
    with enter(C):
        s = socket.create_connection(('127.0.0.1', SOCKS), 10)
    s.settimeout(30)
    s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    s.sendall(b'\5\1\0')
    check(receive(s, 2) == b'\5\0', 'SOCKS')
    s.sendall(bytes([5, command, 0, 1]) + socket.inet_aton('127.0.0.1') + struct.pack('!H', port))
    reply = receive(s, 10)
    check(reply[1] == 0, f'SOCKS: {reply}')
    return s, struct.unpack('!H', reply[8:])[0]


class Target:
    """On the server: "D<bytes>\\n" downloads, "U<bytes>\\n" returns the
    hash of that many bytes (Hachimi has no half-closed streams), "E\\n" echoes.
    UDP is echoed."""

    def __init__(self):
        with enter(S):
            self.tcp = socket.create_server(('127.0.0.1', TARGET))
            self.udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            self.udp.bind(('127.0.0.1', TARGET))
        self.udp_sources = set()
        threading.Thread(target=self.accept, daemon=True).start()
        threading.Thread(target=self.echo, daemon=True).start()

    def accept(self):
        while True:
            s, _ = self.tcp.accept()
            threading.Thread(target=self.serve, args=(s,), daemon=True).start()

    def serve(self, s):
        try:
            with s, s.makefile('rb') as f:
                line = f.readline()
                if line.startswith(b'D'):
                    block, left = pattern(), int(line[1:])
                    while left > 0:
                        s.sendall(block[:left])
                        left -= len(block)
                elif line.startswith(b'U'):
                    digest, left = hashlib.sha256(), int(line[1:])
                    while left > 0 and (data := f.read1(min(left, 65536))):
                        digest.update(data)
                        left -= len(data)
                    s.sendall(digest.digest())
                else:
                    while data := f.read1(65536):
                        s.sendall(data)
        except OSError:
            pass

    def echo(self):
        while True:
            data, source = self.udp.recvfrom(65535)
            self.udp_sources.add(source)
            self.udp.sendto(data, source)


def pattern():
    return hashlib.shake_128(b'mambo').digest(1 << 18)


class Session(threading.Thread):
    """Exchanges small numbered messages on one connection, until stopped."""

    def __init__(self, exchange, interval=0.05):
        super().__init__(daemon=True)
        self.exchange, self.interval = exchange, interval
        self.running, self.error = True, None
        self.times, self.lost, self.gap, self.last = [], 0, 0, time.monotonic()
        self.start()

    def run(self):
        n = 0
        while self.running:
            start = time.monotonic()
            try:
                if self.exchange(n):
                    self.times.append(time.monotonic() - start)
                    self.gap = max(self.gap, time.monotonic() - self.last)
                    self.last = time.monotonic()
                else:
                    self.lost += 1
            except Exception as error:
                self.error = error
                return
            n += 1
            time.sleep(self.interval)

    def finish(self, what):
        self.running = False
        self.join(40)
        check(self.error is None, f'{what}: {self.error!r}')
        self.gap = max(self.gap, time.monotonic() - self.last - self.interval)
        return self


def percentile(values, p):
    values = sorted(values)
    return values[min(len(values) - 1, int(len(values) * p))] if values else float('nan')


def tcp_session():
    s, _ = socks(1)
    s.sendall(b'E\n')

    def exchange(n):
        message = b'%015d\n' % n
        s.sendall(message)
        check(receive(s, len(message)) == message, 'the echo is wrong')
        return True
    return exchange


def udp_session():
    control, port = socks(3, 0)
    with enter(C):
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.connect(('127.0.0.1', port))
    s.settimeout(1)
    header = b'\0\0\0\1' + socket.inet_aton('127.0.0.1') + struct.pack('!H', TARGET)

    def exchange(n, _keep=control):
        message = b'%015d\n' % n
        s.send(header + message)
        try:
            while s.recv(65535)[10:] != message:
                pass
            return True
        except TimeoutError:
            return False
    return exchange


def bulk(download, size):
    """Mbit/s of one stream, its content checked."""
    s, _ = socks(1)
    block, start = pattern(), time.monotonic()
    want = hashlib.sha256()
    left = size
    while left > 0:
        want.update(block[:left])
        left -= len(block)
    if download:
        s.sendall(b'D%d\n' % size)
        got, count = hashlib.sha256(), 0
        while data := s.recv(1 << 18):
            got.update(data)
            count += len(data)
        check(count == size and got.digest() == want.digest(), f'the download is wrong ({count} of {size} bytes)')
    else:
        s.sendall(b'U%d\n' % size)
        left = size
        while left > 0:
            s.sendall(block[:left])
            left -= len(block)
        check(receive(s, 32) == want.digest(), 'the upload is wrong')
    s.close()
    return size * 8 / 1e6 / (time.monotonic() - start)


def scenario(lab, options):
    if options.carrier != 'udp' or options.split:
        lab.original('server', PORT if options.carrier != 'udp' else PORT + 1)
    if options.carrier == 'mimic':
        lab.original('client')
    delays()
    server_config, client_config = configure(lab.dir, options.carrier, options.split)
    environment = {'QUIC_GO_DISABLE_GSO': '1'} if options.carrier == 'mimic' else {}
    server = lab.start('server', [options.sing_box, '--disable-color', 'run', '-c', server_config], S, 'sing-box started',
                       {'QUIC_GO_DISABLE_GSO': '1'})
    client = lab.start('client', [options.sing_box, '--disable-color', 'run', '-c', client_config], C, 'sing-box started', environment)
    target = Target()

    capture = Capture()
    tcp, udp = Session(tcp_session()), Session(udp_session())
    # Both directions under load, over and over, until the path has changed.
    errors, switched = [], threading.Event()

    def load(down):
        try:
            while not switched.is_set():
                bulk(down, 4_000_000)
        except Exception as error:
            errors.append(f'{"down" if down else "up"}load across the switch: {error!r}')

    loads = [threading.Thread(target=load, args=(down,), daemon=True) for down in (False, True)]
    for thread in loads:
        thread.start()
    try:
        switches = [r'\]: path selection: switched to'] + [r'download: path selection: switched to'] * options.split
        wait('a path switch', lambda: errors or all(re.search(s, client.log()) for s in switches), 60)
    finally:
        switched.set()
    for thread in loads:
        thread.join(120)
        check(not thread.is_alive(), 'a load across the switch does not end')
    check(not errors, errors)
    packets = capture.stop()

    before_quiet = len(tcp.times)
    after = {'up': [], 'down': []}
    for _ in range(options.rounds):
        for name, down in (('up', False), ('down', True)):
            after[name].append(bulk(down, 16_000_000))
    small = [timed(100 << 10) for _ in range(20)]

    # Quiet for longer than the pause of the probes (30 s), then again.
    time.sleep(1)
    tcp.finish('the TCP session')
    udp.finish('the UDP session')
    quiet_tcp, quiet_udp = tcp.exchange, udp.exchange
    time.sleep(40)
    check(quiet_tcp(10**9), 'the TCP session after a pause')
    check(any(quiet_udp(10**9 + i) for i in range(5)), 'the UDP session after a pause')

    log, server_log = client.log(), server.log()
    outer = set()
    for port, protocol in ((PORT, 17 if options.carrier == 'udp' else 6), (PORT + 1, 6 if options.carrier == 'udp' else 17))[:1 + options.split]:
        ends = {p[1] for p in packets if p[2][1] == port and p[1][1] != port}
        protocols = {p[0] for p in packets if port in (p[1][1], p[2][1])}
        check(protocols == {protocol}, f'protocols on the wire: {protocols}')
        check(len(ends) >= 4, f'the handshake and 3 candidates need 4 outer endpoints: {ends}')
        outer |= ends
    # A new QUIC connection would mean a new socket there, and the end of the TCP session.
    check(len(target.udp_sources) == 1, f'the target saw the UDP session from {target.udp_sources}')
    check(tcp.gap < 3, f'the TCP session stood still for {tcp.gap:.1f} s')
    fec = [line for line in server_log.splitlines() if 'trace: c=' in line and ' rx_net=' in line]
    check(fec, 'the server logged no FEC counters')
    settled = percentile(tcp.times[before_quiet:], 0.5)
    check(settled < (SLOW * 2) / 1000, f'after the switch the median echo still takes {settled * 1000:.0f} ms')

    print(f'carrier {options.carrier}{" up, the other down" if options.split else ""}, {LOSS}% loss each way, paths of {2 * SLOW} and {2 * FAST} ms')
    for line in re.findall(r'.*switched to.*', log):
        print('  ' + line.strip())
    print(f'  outer endpoints {len(outer)}; TCP echo {len(tcp.times)}, longest gap {tcp.gap * 1000:.0f} ms; '
          f'UDP echo {len(udp.times)}, {udp.lost} lost, longest gap {udp.gap * 1000:.0f} ms')
    print(f'  echo before {percentile(tcp.times[:10], .5) * 1000:.0f} ms, after p50 {settled * 1000:.0f} '
          f'p95 {percentile(tcp.times[before_quiet:], .95) * 1000:.0f} ms')
    for name, values in after.items():
        print(f'  Mbit/s after, {name}: ' + ' '.join(f'{v:.1f}' for v in values))
    print(f'  100 KiB: p50 {percentile(small, .5) * 1000:.0f} p95 {percentile(small, .95) * 1000:.0f} ms')
    print('  ' + run('nft', 'list', 'table', 'inet', 'lab', ns=R).split('invalid')[1].splitlines()[0].strip() + ' (invalid for conntrack)')
    print('  last FEC line: ' + fec[-1].strip()[-400:])
    client.stop()
    # With SING_BOX_MAMBO_METER=1: what mambo did with the datagrams, uploads included.
    for line in re.findall(r'mambo_meter .*final=true.*', client.log()):
        print('  ' + line)
    leftover = run('ss', '-Hanw', ns=C) + run('ss', '-Han0', ns=C)
    check(not leftover.strip(), f'sockets remain:\n{leftover}')


def timed(size):
    start = time.monotonic()
    bulk(True, size)
    return time.monotonic() - start


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('sing_box', type=os.path.abspath)
    parser.add_argument('--mimic', default='mimic')
    parser.add_argument('--carrier', choices=('mambo', 'mimic', 'udp'), default='mambo')
    parser.add_argument('--split', action='store_true')
    parser.add_argument('--rounds', type=int, default=3)
    options = parser.parse_args()
    with Lab(options.mimic) as lab:
        try:
            scenario(lab, options)
        except BaseException:
            lab.dump()
            print('FAIL')
            traceback.print_exc(file=sys.stdout)
            return 1
    print('PASS')
    return 0


if __name__ == '__main__':
    sys.exit(main())
