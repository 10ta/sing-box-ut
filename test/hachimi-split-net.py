"""The layouts of hachimi-split-lab.py on separate hosts: each in a network
namespace of its own, with a router between them.

usage: python3 -I test/hachimi-split-net.py --self-test
(root) python3 -I test/hachimi-split-net.py --binary SING_BOX
              [--exit A B C] [--modes HH HM MH MM] [--family 4 6] [--part base up down options forget]
              [--jobs N] [--mimic PATH] [--json FILE] [--complete] [--old-binary]

Each part of a layout is a lab of its own and takes up to a minute; --jobs of
them run at once. Everything happens in private network, mount and process namespaces. They have
no route to the host or the Internet and end with this process, however it
ends. Modes with M need the original Mimic (--mimic); without it they are
NOT RUN. Each line is one check of one layout: PASS, FAIL or NOT RUN, and the
layer it is evidence for. With --complete a check that is NOT RUN for another
reason than those in expected_skips() is a failure too. Nothing here says
anything about a public network.
"""
import argparse
import collections
import concurrent.futures
import contextlib
import hashlib
import importlib.util
import itertools
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import struct
import subprocess as sp
import sys
import tempfile
import threading
import time
import traceback

HERE = Path(__file__).resolve().parent
sys.dont_write_bytecode = True
sys.path.insert(0, str(HERE / 'mambo'))
from e2e import Session, percentile  # noqa: E402
from lab import SO_RCVBUFFORCE, Failure, Process, check, enter, run, wait  # noqa: E402


def load(name):
    spec = importlib.util.spec_from_file_location(name.replace('-', '_'), HERE / f'{name}.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


split_lab = load('hachimi-split-lab')

NODES = ('client', 'A', 'B', 'C', 'target')
NAME, BASE, SOCKS, TARGET = 'split.test', 27031, 10808, 8000
LEGS = {'up': ('A', BASE), 'down': ('B', BASE + 1)}
NORMAL, SLOW, CUT, LOSSY = 1, 2, 3, 4  # the bands of each queue in the router
DELAY, SLOWER = 5, 80  # ms, once per link and direction
QUEUE = 50  # ms that a link with a rate holds back, before it drops
BLOCK = hashlib.shake_128(b'split').digest(1 << 18)


def address(node, family=4, last=2):
    net = NODES.index(node) + 1  # fd77:0::2 has a shorter form
    return f'10.77.{net}.{last}' if family == 4 else f'fd77:{net}::{last}'


class Net:
    """The router is the namespace this runs in; r-<node> leads to <node>."""

    def __init__(self, loss=0, rate=0, lossy=0):
        """loss in percent and rate in Mbit/s (0: no limit) hold for every
        link and direction, lossy for what put() sends to that band."""
        run('mount', '-t', 'tmpfs', 'tmpfs', '/run')
        for node in NODES:
            far = f'r-{node}'
            run('ip', 'netns', 'add', node)
            # Made here and then moved, so that no two have the same index:
            # Mimic names its lock file by it.
            run('ip', 'link', 'add', f'n-{node}', 'type', 'veth', 'peer', 'name', far)
            run('ip', 'link', 'set', f'n-{node}', 'netns', node, 'name', 'eth0')
            # Else IPv6 has to wait until nobody objects to its addresses.
            for at in (node, None):
                run('sysctl', '-qw', 'net.ipv6.conf.all.accept_dad=0', 'net.ipv6.conf.default.accept_dad=0',
                    f'net.ipv6.conf.{"eth0" if at else far}.accept_dad=0', ns=at)
            for family, bits in ((4, 24), (6, 64)):
                extra = ['nodad'] if family == 6 else []
                run('ip', 'addr', 'add', f'{address(node, family)}/{bits}', 'dev', 'eth0', *extra, ns=node)
                run('ip', 'addr', 'add', f'{address(node, family, 1)}/{bits}', 'dev', far, *extra)
            run('ip', 'link', 'set', 'lo', 'up', ns=node)
            run('ip', 'link', 'set', 'eth0', 'up', ns=node)
            run('ip', 'link', 'set', far, 'up')
            # Captures then see packets as they are on a wire. Once they are
            # up: some kernels turn GRO on with the link.
            for name, at in (('eth0', node), (far, None)):
                run('ethtool', '-K', name, 'tx', 'off', 'tso', 'off', 'gso', 'off', 'gro', 'off', ns=at)
            for family in (4, 6):
                run('ip', f'-{family}', 'route', 'add', 'default', 'via', address(node, family, 1), ns=node)
            run('tc', 'qdisc', 'add', 'dev', far, 'root', 'handle', '1:', 'prio', 'bands', 4, 'priomap', *[NORMAL - 1] * 16)
            for band, delay, lost in ((NORMAL, DELAY, loss), (SLOW, SLOWER, loss or lossy), (CUT, DELAY, 100), (LOSSY, DELAY, lossy)):
                speed = ['rate', f'{rate}mbit'] if rate else []
                run('tc', 'qdisc', 'add', 'dev', far, 'parent', f'1:{band}', 'handle', f'1{band}:', 'netem',
                    'limit', int(rate * (delay + QUEUE) / 12) if rate else 20000, 'delay', f'{delay}ms', 'loss', f'{lost}%', *speed)
        run('sysctl', '-qw', 'net.ipv4.ip_forward=1', 'net.ipv6.conf.all.forwarding=1')
        self.filters = []

    def put(self, band, leg, family, port=None):
        """Packets of a leg, or of one client port of it, both ways, to a band."""
        edge, entrance = LEGS[leg]
        name, protocol = ('ip', 'ip') if family == 4 else ('ip6', 'ipv6')
        for device, near, far in ((f'r-{edge}', 'sport', 'dport'), ('r-client', 'dport', 'sport')):
            match = ['match', name, far, entrance, '0xffff']
            if port:
                match += ['match', name, near, port, '0xffff']
            run('tc', 'filter', 'add', 'dev', device, 'parent', '1:', 'protocol', protocol, 'prio', 1 if family == 4 else 2,
                'u32', *match, 'flowid', f'1:{band}')
            self.filters.append(device)

    def clear(self):
        for device in set(self.filters):
            run('tc', 'filter', 'del', 'dev', device, 'parent', '1:')
        self.filters = []


class Wire:
    """UDP and TCP packets at the router's side of some nodes. Of the content
    only a hash stays, to recognize a packet that a relay sends on."""

    def __init__(self, *nodes):
        self.packets, self.sockets, self.fragments = {node: [] for node in nodes}, [], 0
        for node in nodes:
            s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
            s.setsockopt(socket.SOL_SOCKET, SO_RCVBUFFORCE, 32 << 20)
            s.bind((f'r-{node}', 0))
            s.settimeout(0.2)
            self.sockets.append(s)
        self.running = True
        self.threads = [threading.Thread(target=self.loop, args=pair, daemon=True) for pair in zip(nodes, self.sockets)]
        for thread in self.threads:
            thread.start()

    def loop(self, node, s):
        while self.running:
            try:
                frame = s.recv(65535)
            except TimeoutError:
                continue
            packet = parse(frame[14:])
            if packet == 'fragment':
                self.fragments += 1
            elif packet:
                self.packets[node].append(packet)

    def stop(self):
        time.sleep(0.3)
        self.running = False
        for thread in self.threads:
            thread.join()
        for s in self.sockets:
            s.close()
        return self.packets


def parse(packet):
    """(protocol, (address, port), (address, port), hash of the payload), or 'fragment'"""
    if packet[0] >> 4 == 4:
        family, protocol, start, ends = socket.AF_INET, packet[9], (packet[0] & 15) * 4, (packet[12:16], packet[16:20])
    elif packet[0] >> 4 == 6:
        family, protocol, start, ends = socket.AF_INET6, packet[6], 40, (packet[8:24], packet[24:40])
    else:
        return None
    if family == socket.AF_INET and int.from_bytes(packet[6:8], 'big') & 0x3fff or family == socket.AF_INET6 and protocol == 44:
        return 'fragment'
    if protocol not in (6, 17):
        return None
    ports = struct.unpack_from('!HH', packet, start)
    body = packet[start + 8:] if protocol == 17 else b''
    return (protocol, *((socket.inet_ntop(family, a), p) for a, p in zip(ends, ports)), hash(bytes(body)))


class Target:
    """TCP: "D<n>\\n" sends n bytes, "U<n>\\n" answers with the hash of n bytes,
    "W\\n" answers once the client has ended its side, "E\\n" echoes. UDP is
    echoed. Keeps who asked: the address of the exit."""

    def __init__(self):
        self.sources = collections.defaultdict(set)
        with enter('target'):
            self.tcp = socket.create_server(('', TARGET), family=socket.AF_INET6, dualstack_ipv6=True)
            self.udp = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM)
            self.udp.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
            self.udp.bind(('', TARGET))
        for loop in (self.accept, self.echo):
            threading.Thread(target=loop, daemon=True).start()

    def saw(self, network, source):
        self.sources[network].add((source[0].removeprefix('::ffff:'), source[1]))

    def accept(self):
        while True:
            s, source = self.tcp.accept()
            self.saw('tcp', source)
            threading.Thread(target=self.serve, args=(s,), daemon=True).start()

    def serve(self, s):
        try:
            with s, s.makefile('rb') as f:
                line = f.readline()
                if line.startswith(b'D'):
                    for block in blocks(int(line[1:])):
                        s.sendall(block)
                elif line.startswith(b'U'):
                    digest, left = hashlib.sha256(), int(line[1:])
                    while left > 0 and (data := f.read1(min(left, 65536))):
                        digest.update(data)
                        left -= len(data)
                    s.sendall(digest.digest())
                elif line.startswith(b'W'):
                    f.read()
                    s.sendall(b'end')
                else:
                    while data := f.read1(65536):
                        s.sendall(data)
        except OSError:
            pass

    def echo(self):
        while True:
            data, source = self.udp.recvfrom(65535)
            self.saw('udp', source)
            self.udp.sendto(data, source)


def blocks(size):
    while size > 0:
        yield BLOCK[:size]
        size -= len(BLOCK)


def receive(s, n):
    data = b''
    while len(data) < n:
        part = s.recv(n - len(data))
        check(part, 'the connection was closed')
        data += part
    return data


def packed(family, port):
    return (bytes([1 if family == 4 else 4]) + socket.inet_pton(socket.AF_INET if family == 4 else socket.AF_INET6, address('target', family))
            + struct.pack('!H', port))


class App:
    """What uses the client: one SOCKS port of it."""

    def __init__(self, family, port=SOCKS, node='client'):
        self.family, self.port, self.node = family, port, node

    def socks(self, command, port=TARGET, timeout=30):
        with enter(self.node):
            s = socket.create_connection(('127.0.0.1', self.port), 10)
        s.settimeout(timeout)
        s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        s.sendall(b'\5\1\0')
        check(receive(s, 2) == b'\5\0', 'SOCKS')
        s.sendall(bytes([5, command, 0]) + packed(self.family, port))
        reply = receive(s, 4)
        check(reply[1] == 0, f'SOCKS: {reply}')
        rest = receive(s, {1: 6, 4: 18}[reply[3]])
        return s, struct.unpack('!H', rest[-2:])[0]

    def bulk(self, down, size, timeout=30):
        """Seconds to the first byte and to the end of one transfer, its content checked."""
        want = hashlib.sha256()
        for block in blocks(size):
            want.update(block)
        start = time.monotonic()
        s, _ = self.socks(1, timeout=timeout)
        with s:
            if down:
                s.sendall(b'D%d\n' % size)
                got, count, first = hashlib.sha256(), 0, None
                while data := s.recv(1 << 18):
                    first = first or time.monotonic() - start
                    got.update(data)
                    count += len(data)
                check(count == size and got.digest() == want.digest(), f'the download is wrong ({count} of {size} bytes)')
            else:
                s.sendall(b'U%d\n' % size)
                for block in blocks(size):
                    s.sendall(block)
                answer = receive(s, 32)
                first = time.monotonic() - start
                check(answer == want.digest(), 'the upload is wrong')
        return first, time.monotonic() - start

    def tcp(self):
        s, _ = self.socks(1)
        s.sendall(b'E\n')

        def exchange(n):
            message = b'%015d\n' % n
            s.sendall(message)
            check(receive(s, len(message)) == message, 'the echo is wrong')
            return True
        return exchange

    def udp(self, size=16, timeout=1):
        control, port = self.socks(3, 0)
        with enter(self.node):
            s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
            s.connect(('127.0.0.1', port))
        s.settimeout(timeout)
        header = b'\0\0\0' + packed(self.family, TARGET)

        def exchange(n, _keep=control, size=size):
            message = (b'%015d\n' % n).ljust(size, b'.')
            s.send(header + message)
            try:
                while s.recv(65535)[len(header):] != message:
                    pass
                return True
            except TimeoutError:
                return False
        return exchange


# ---- what the client's log says of its connections ----

def opened(log):
    """Every label, those of half a pair too."""
    return set(re.findall(r'event: open c=(\w+) ', log))


def in_use(log):
    """The pairs that are complete: both roles opened under one label, neither
    closed. A label tells the connections of one client and one run apart, no
    more: the protocol knows nothing of it."""
    events = collections.defaultdict(set)
    for what, c, role in re.findall(r'event: (open|close) c=(\w+) role=(\w+)', log):
        events[c].add((what, role))
    return [c for c, seen in events.items() if seen == {('open', leg) for leg in LEGS}]


def ended(log, c):
    return {role for role in re.findall(rf'event: close c={c} role=(\w+)', log)} >= set(LEGS)


def replaced(log, old, known):
    """The pair that took the place of old; None: there is none. Of those known
    before, and of two halves with labels of their own, none counts."""
    new = [c for c in in_use(log) if c not in known]
    return new[-1] if new and ended(log, old) else None


class Layout:
    """The processes of one combination."""

    def __init__(self, options, root, origin, modes, family, certificate, edit=None):
        self.options, self.origin, self.modes, self.family = options, origin, modes, family
        self.root, self.processes, self.edit = root, {}, edit
        hosts = {n: address(n, family) for n in 'ABC' if n in ('A', 'B', origin)}
        cert, key = certificate
        if family == 4:
            # What a user runs.
            arguments = [sys.executable, '-I', HERE / 'hachimi-split-lab.py', 'generate', '--exit', origin, '--modes', modes,
                         '--a', hosts['A'], '--b', hosts['B'], *(['--c', hosts['C']] if origin == 'C' else []),
                         '--name', NAME, '--cert', cert, '--key', key, '--ca', cert, '--base', BASE, '--output', root]
            run(*arguments)
        else:
            split_lab.save(root, split_lab.build(origin, hosts, modes, NAME, list(range(BASE, BASE + 4)), cert, key, cert))
        self.nodes = [n for n in 'ABC' if (root / f'{n}.json').exists()]
        self.relayed = [leg for leg, (edge, _) in LEGS.items() if edge != origin]
        # Besides the traces nothing changes, so that the files are tried as they are.
        for name in (*self.nodes, 'client'):
            config = self.config(name)
            for entry in config['inbounds'] + config['outbounds']:
                if entry['type'] == 'hachimi':
                    entry['hachimi_trace'] = True
            config['log'] = {'level': 'debug', 'timestamp': True}
            if edit:
                edit(name, config)
            self.write(name, config)

    def config(self, name):
        return json.loads((self.root / f'{name}.json').read_text())

    def write(self, name, config):
        (self.root / f'{name}.json').write_text(json.dumps(config, indent=1))

    def check(self):
        for name in (*self.nodes, 'client'):
            run(self.options.binary, 'check', '-c', self.root / f'{name}.json')

    def start(self, name, config=None, node=None):
        node = node or name
        # A relay behind Mimic must not send several datagrams as one.
        relayed = {LEGS[leg][0]: self.modes['AB'.index(LEGS[leg][0])] for leg in self.relayed}
        env = {'QUIC_GO_DISABLE_GSO': 'true'} if relayed.get(name) == 'M' else None
        process = Process(f'{name}-{len(self.processes)}', [self.options.binary, '--disable-color', 'run', '-c', self.root / f'{config or name}.json'],
                          node, self.root, env)
        self.processes[name] = process
        return process.ready('sing-box started')

    def up(self):
        for edge, mode in zip('AB', self.modes):
            if mode == 'M':
                leg = 'up' if edge == 'A' else 'down'
                at = address(edge, self.family)
                at = f'[{at}]' if self.family == 6 else at
                Path('/run/mimic').mkdir(exist_ok=True)
                self.processes[f'mimic-{edge}'] = Process(
                    f'mimic-{edge}', [self.options.mimic, 'run', '-x', 'skb', f'-flocal={at}:{LEGS[leg][1]}', 'eth0'], edge, self.root,
                ).ready('successfully deployed')
        for name in (self.origin, *(n for n in self.nodes if n != self.origin), 'client'):
            self.start(name)
        return self

    def down(self):
        errors = []
        for name, process in reversed(list(self.processes.items())):
            try:
                code = process.stop()
                if code and not name.startswith('mimic'):
                    errors.append(f'{name} ended with {code}')
            except Failure as error:
                errors.append(str(error))
        self.processes = {}
        check(not errors, errors)

    @property
    def log(self):
        return self.processes['client'].log()

    def pairs(self):
        """{c: {role: first local port}} of the connections opened so far."""
        pairs = collections.defaultdict(dict)
        for c, role, port in re.findall(r'event: open c=(\w+) role=(\w+) local=\S+?:(\d+) ', self.log):
            pairs[c][role] = int(port)
        return dict(pairs)

    def port(self, leg):
        """The client port a leg uses now."""
        return int(re.findall(r'(?:event: open .* local=|switched to #\d+ )\S+:(\d+):? ', self.of(leg))[-1])

    def trouble(self):
        """What the clients say about it: addresses of the lab, no secrets."""
        return [f'{name}: {line[-400:]}' for name, process in self.processes.items() if name.startswith(('client', 'wrong'))
                for line in process.log().splitlines() if re.search(r'event: (fail|close)|ERROR|FATAL|mambo:', line)][-6:]

    def of(self, leg):
        return '\n'.join(line for line in self.log.splitlines() if f'role={leg}' in line)

    def switches(self, leg):
        return len(re.findall('path selection: switched to', self.of(leg)))

    def left(self, leg):
        """The RTT in ms of the path that a leg left last, as it measured it."""
        return int(re.findall(r'switched to #\d+ \S+ (\d+)ms', self.of(leg))[-1])


class Report:
    def __init__(self, layout):
        self.layout, self.rows = layout, []

    def add(self, layer, name, status, detail=''):
        self.rows.append(dict(layout=self.layout, layer=layer, check=name, result=status, detail=detail))
        print(f'{status:8} {self.layout:9} {layer:9} {name}{": " if detail else ""}{detail}', flush=True)

    def step(self, layer, name, action):
        try:
            self.add(layer, name, 'PASS', action() or '')
            return True
        except Exception as error:
            where = traceback.extract_tb(error.__traceback__)[-1].lineno
            detail = str(error.output or error) if isinstance(error, sp.CalledProcessError) else f'{error!r}'
            self.add(layer, name, 'FAIL', f'{detail[:600]} (line {where})')
            return False


def relay_ports(packets, layout, leg):
    """{client port: ports of the relay's packets with the same content}"""
    edge, entrance = LEGS[leg]
    here, origin = address(edge, layout.family), address(layout.origin, layout.family)
    came = {h: source[1] for protocol, source, to, h in packets if protocol == 17 and to == (here, entrance)}
    ports = collections.defaultdict(set)
    for protocol, source, to, h in packets:
        if protocol == 17 and source[0] == here and to == (origin, entrance + 2) and h in came:
            ports[came[h]].add(source[1])
    return dict(ports)


def traffic(layout, app, target):
    target.sources.clear()
    wire = Wire('client')
    times = [app.bulk(down, 1 << 20)[1] for down in (False, True)]
    for size in (160, 1200, 4096):
        exchange = app.udp(size)
        check(any(exchange(n) for n in range(3)), f'no UDP echo of {size} bytes')
    packets = wire.stop()['client']
    peers = {(end, protocol) for protocol, *ends, _ in packets for end in ends if end[0] != address('client', layout.family)}
    want = {((address(edge, layout.family), port), 6 if mode == 'M' else 17) for (edge, port), mode in zip(LEGS.values(), layout.modes)}
    check(peers == want, f'the client talks to {peers}, not to {want}')
    check(not wire.fragments, f'{wire.fragments} IP fragments')
    return f'1 MiB up {times[0]:.2f} s, down {times[1]:.2f} s; UDP 160, 1200, 4096; the client reaches the two entrances only'


def exit_place(layout, target):
    want = {address(layout.origin, layout.family)}
    for network in ('tcp', 'udp'):
        seen = {source[0] for source in target.sources[network]}
        check(seen == want, f'{network} comes to the target from {seen}, not from {want}')
    return f'the target sees {layout.origin} only, TCP and UDP'


def refused(app):
    start = time.monotonic()
    s, _ = app.socks(1, 1)
    with s:
        s.sendall(b'hello')
        try:
            check(not s.recv(1), 'a target that does not listen answered')
        except ConnectionError:
            pass
    took = time.monotonic() - start
    check(took < 3, f'only after {took:.1f} s')
    return f'ends after {took:.2f} s'


def many(*apps):
    """32 streams at once, half of them each way, on every app."""
    def one(i):
        app = apps[i % len(apps)]
        app.bulk(i // len(apps) % 2, 200_000 + i)
    count = 32 * len(apps)
    with concurrent.futures.ThreadPoolExecutor(count) as pool:
        list(pool.map(one, range(count)))
    return f'{count} streams'


def half_closed(app):
    s, _ = app.socks(1, timeout=5)
    with s:
        s.sendall(b'W\nall of it')
        s.shutdown(socket.SHUT_WR)
        answer = b''
        while data := s.recv(16):
            answer += data
    check(answer == b'end', f'answer after the end of the request: {answer}')


def switching(net, layout, app, leg):
    """Make the path of one leg slow: it has to leave it, and nothing else may change."""
    other = 'down' if leg == 'up' else 'up'
    app.bulk(True, 1000)
    time.sleep(4)  # a new connection may leave the port of its handshake at once
    pairs, before, rest = layout.pairs(), layout.switches(leg), layout.switches(other)
    old = layout.port(leg)
    wire = Wire(LEGS[leg][0])
    tcp, udp = Session(app.tcp()), Session(app.udp())
    try:
        wait('the sessions', lambda: len(tcp.times) > 3 and len(udp.times) > 3)
        net.put(SLOW, leg, layout.family, old)
        start = time.monotonic()
        wait(f'a path switch of {leg}', lambda: layout.switches(leg) > before, 80)  # down has few samples of its RTT
        took = time.monotonic() - start
        left = layout.left(leg)
        # The median of before and after; a relayed path takes 4 links there and back.
        check(left > 8 * DELAY, f'left a path of {left} ms, not the slow one')
        echoed = len(udp.times)
        app.bulk(False, 1 << 20), app.bulk(True, 1 << 20)
        time.sleep(1)
        wait('UDP after the switch', lambda: len(udp.times) > echoed + 3)
    finally:
        packets = wire.stop()[LEGS[leg][0]]
        net.clear()
    tcp.finish('the TCP session'), udp.finish('the UDP session')
    check(layout.pairs() == pairs, f'a new connection: {layout.pairs()}')
    check('event: close' not in layout.log, 'a connection was closed')
    # It may move by what it measures itself, more so on a busy machine. That
    # it is not dragged along is for TestSplitCarrierSwitch to show.
    moved = re.findall(r'switched to #\d+ \S+ (.*?),', layout.of(other))[rest:]
    check(layout.port(leg) != old, 'the port is the same')
    check(tcp.gap < 3, f'the TCP session stood still for {tcp.gap:.1f} s')
    detail = f'after {took:.1f} s, {other} {"moves by itself: " + ", ".join(moved) if moved else "stays"}; TCP gap {tcp.gap * 1000:.0f} ms; UDP {udp.lost} of {udp.lost + len(udp.times)} lost'
    if leg in layout.relayed:
        ports = relay_ports(packets, layout, leg)
        taken = [port for outside in ports.values() for port in outside]
        check(len(ports) >= 2 and all(len(outside) == 1 for outside in ports.values()) and len(set(taken)) == len(ports),
              f'client ports and those of the relay: {ports}')
        detail += f'; {len(ports)} client ports, as many at the relay'
    return detail


def repaired(layout):
    """FEC counts at both ends of each leg, from the traces; both ends have to know of each other."""
    def counted():
        result = {}
        for leg, way in (('up', 'tx'), ('down', 'rx')):
            kib = [tuple(map(int, match)) for match in re.findall(rf' {way}_kib=(\d+)/(\d+)/(\d+)', layout.of(leg))]
            result[leg] = sum(k[0] for k in kib), sum(k[1] for k in kib)
        return result
    # A window of the trace takes 5 s: what came last is logged later.
    try:
        wait('the traces', lambda: all(source > 1024 for source, _ in counted().values()), 12)
    except Failure:
        raise Failure(f'too little in FEC packets, KiB of data and repairs: {counted()}') from None
    return ', '.join(f'{leg} {source} KiB and {repair} KiB of repairs' for leg, (source, repair) in counted().items())


def second_client(layout, app, target):
    config = layout.config('client')
    config['inbounds'][0]['listen_port'] = SOCKS + 1
    layout.write('client2', config)
    first, log = layout.processes['client'], layout.pairs()
    layout.start('client2', node='client')
    detail = many(app, App(layout.family, SOCKS + 1))
    layout.processes.pop('client2').stop()
    check(layout.processes['client'] is first and layout.pairs() == log, 'the first client had to connect again')
    return detail + ' of two clients with one user, each content its own'


def cut(net, layout, app, leg):
    """Nothing passes on one leg: the pair ends, and the next request makes a new one."""
    app.bulk(True, 1000)
    used, known = in_use(layout.log), opened(layout.log)
    check(len(used) == 1, f'{len(used)} pairs in use before the outage')
    net.put(CUT, leg, layout.family)
    start = time.monotonic()
    try:
        try:
            app.bulk(True, 1000, timeout=8)
            raise Failure('a transfer went through')
        except (OSError, Failure) as error:
            check('went through' not in str(error), error)
        wait('the end of the pair', lambda: ended(layout.log, used[0]), 60)
        after = time.monotonic() - start
    finally:
        net.clear()
    back = reconnect(app)
    # Meanwhile the leg that still works may have opened without the other.
    check(replaced(layout.log, used[0], known), f'no new pair: {layout.pairs()}, before the outage {known}')
    app.bulk(False, 1000)
    return f'both ended after {after:.0f} s, a new pair {back:.1f} s after the repair'


def reconnect(app, timeout=40):
    start = time.monotonic()
    while True:
        try:
            app.bulk(True, 1000, timeout=5)
            return time.monotonic() - start
        except (OSError, Failure):
            check(time.monotonic() - start < timeout, f'no connection after {timeout} s')
            time.sleep(0.2)


def restart(layout, app, name):
    layout.processes.pop(name).stop()
    layout.start(name)
    return f'{name} again: {reconnect(app):.1f} s'


def forgetful(name, config):
    for entry in config['inbounds']:
        if entry['type'] == 'direct':
            entry['udp_timeout'] = '3s'


def forgotten(layout, app, target):
    """udp_timeout of a relay, here 3 s, counts once a packet from a new
    address comes: until then a client keeps its port there. After that its
    next packet leaves the relay from another port, which the exit has to
    follow. A stranger sends such packets while the client is quiet."""
    tcp, udp = app.tcp(), app.udp()
    check(tcp(1) and any(udp(n) for n in range(3)), 'no session')
    legs = [leg for leg, mode in zip(LEGS, layout.modes) if leg in layout.relayed and mode == 'H']
    pairs, edges = layout.pairs(), {LEGS[leg][0] for leg in legs}
    wire = Wire(*edges)
    for _ in range(4):
        time.sleep(4)
        for leg in legs:
            with enter('target'), socket.socket(socket.AF_INET if layout.family == 4 else socket.AF_INET6, socket.SOCK_DGRAM) as s:
                s.sendto(b'?', (address(LEGS[leg][0], layout.family), LEGS[leg][1]))
    start = time.monotonic()
    check(tcp(2), 'the TCP session')
    took = time.monotonic() - start
    check(any(udp(10 + n) for n in range(5)), 'the UDP session')
    app.bulk(True, 1 << 20), app.bulk(False, 1 << 20)
    packets = wire.stop()
    check(layout.pairs() == pairs, 'a new connection')
    ports = {leg: max(map(len, relay_ports(packets[LEGS[leg][0]], layout, leg).values())) for leg in legs}
    check(all(n > 1 for n in ports.values()), f'the relay forgot nothing: {ports}')
    return f'after 16 s TCP answers in {took:.2f} s, same connections and sessions; ports at the relay for one of the client {ports}'


# What sing-box has to refuse, all in "download", and what it has to say: any
# other trouble ends it with an error as well.
REFUSED = {
    'an unknown field': ({'password': 'x'}, r'download\.password: .*unknown field "password"'),
    # {} alone is dropped, as everywhere.
    'a second download': ({'download': {'server_port': 1}}, r'download\.download: .*unknown field "download"'),
    'mambo in two places': ({'dialer': {'mambo': True}}, r'use download\.mambo, not download\.dialer\.mambo'),
    'no handshake port': ({'handshake_ports': 0}, 'download: handshake_ports must be between'),
    'too many handshake ports': ({'handshake_ports': 5}, 'download: handshake_ports must be between'),
    'a negative cap': ({'max_mbps': -1}, 'download: max_mbps: must not be negative'),
    'TLS that is off': ({'tls': {'enabled': False}}, r'download: tls\.enabled required'),
    'FEC with adaptive_mtu': ({'obfs': {'type': 'meow', 'password': 'x', 'fec': True, 'adaptive_mtu': True}}, 'fec cannot be combined with adaptive_mtu'),
    'two candidates for Chrome': ({'path_selection': {'enabled': True, 'candidates': 2}}, 'path_selection: candidates must be 1 with the Chrome parrot'),
    # Without mambo, which refuses every detour first.
    'an unknown detour': ({'mambo': False, 'dialer': {'detour': 'nobody'}}, r'dependency\[nobody\] not found'),
    'itself as detour': ({'mambo': False, 'dialer': {'detour': 'pair'}}, 'circular outbound dependency'),
}


def refused_for(code, output, reason):
    """Why this is no refusal for that reason; None: it is one."""
    if not code:
        return 'accepted'
    return None if re.search(reason, output) else f'refused for another reason: {output.strip()[-300:]}'


def own_settings(name, config):
    """The download with a key, TLS and limits of its own."""
    obfs = {'type': 'meow', 'password': 'the key of the download', 'fec': True}
    for entry in config['inbounds']:
        if entry['tag'] == 'origin-down':
            entry['obfs'] = obfs
    for entry in config['outbounds']:
        if entry['type'] == 'hachimi':
            entry['download'] |= {'obfs': obfs, 'tls': dict(entry['tls']), 'handshake_ports': 3, 'max_mbps': 0, 'queue_target': '20ms',
                                  'path_selection': {'enabled': True, 'candidates': 1, 'probe_interval': '500ms'},
                                  'dialer': {'connect_timeout': '5s'}}


OWN = ('obfs', 'tls', 'handshake_ports', 'max_mbps', 'queue_target', 'path_selection', 'dialer')


def unknown_settings(output):
    """Whether a binary from before these settings refuses them, by name."""
    return bool(re.search(rf'outbounds\[\d+\]\.download\.({"|".join(OWN)}): .*unknown field "\1"', output))


def supported(layout):
    return not unknown_settings(sp.run([layout.options.binary, 'check', '-c', layout.root / 'client.json'], text=True, capture_output=True).stderr)


def refusals(layout):
    for what, (settings, reason) in REFUSED.items():
        config = layout.config('client')
        config['outbounds'][0]['download'] |= settings
        layout.write('bad', config)
        # A circle of outbounds shows at the start only.
        command = [layout.options.binary, 'run' if 'detour' in what else 'check', '-c', str(layout.root / 'bad.json')]
        try:
            result = sp.run(['ip', 'netns', 'exec', 'target', *command], text=True, capture_output=True, timeout=5)
            wrong = refused_for(result.returncode, result.stderr, reason)
        except sp.TimeoutExpired:
            wrong = 'accepted'
        check(not wrong, f'{what}: {wrong}')
    return ', '.join(REFUSED)


def wrong(layout, what, settings, reason):
    """One setting of the download is wrong: no connection, and it is named."""
    config = layout.config('client')
    config['inbounds'][0]['listen_port'] = SOCKS + 2
    for entry in config['outbounds']:
        if entry['type'] == 'hachimi':
            for key, value in settings.items():
                entry['download'][key] |= value
    layout.write('wrong', config)
    process = layout.start('wrong', node='client')
    try:
        App(layout.family, SOCKS + 2).bulk(True, 1000, timeout=20)
        raise AssertionError('connected')
    except (OSError, Failure):
        pass
    log = process.log()
    layout.processes.pop('wrong').stop()
    check(re.search(rf'download: event: fail .*{reason}', log), f'{what}: the log does not say {reason}')
    return 'no connection, the log names the download'


def relay_cost(layout):
    """What the relays hold once the client is gone."""
    counts = {}
    for name in layout.nodes:
        if name != layout.origin:
            counts[name] = len(run('ss', '-Hanu', ns=name).splitlines())
    return 'UDP sockets of the relays with the client gone, until udp_timeout: ' + (json.dumps(counts) if counts else 'no relay')


PARTS = (*LEGS, 'base', 'options', 'forget')  # the long ones first
BY_MAMBO = 'by port, which mambo draws itself; test/mambo/e2e.py --split has it'
NO_STRANGER = 'Mimic lets no stranger through'


def expected_skips(layouts, parts):
    """{(layout, check, reason)} of what cannot be checked here, whatever is
    installed. Kept apart from where a check decides to skip: one that skips
    more than this is noticed."""
    skips = set()
    for family, origin, modes in layouts:
        mode, name = dict(zip('AB', modes)), f'{origin}-{modes}-v{family}'
        skips |= {(name, f'switch of {leg}', BY_MAMBO) for leg, (edge, _) in LEGS.items() if leg in parts and mode[edge] == 'M'}
        if 'forget' in parts and all(mode[edge] == 'M' for edge in 'AB' if edge != origin):
            skips.add((name, 'relay forgets', NO_STRANGER))
    return skips


def outcome(rows, skips, complete):
    """(exit code, the rows that were not run and should have been)"""
    missing = [row for row in rows if row['result'] == 'NOT RUN' and (row['layout'], row['check'], row['detail']) not in skips]
    nothing = not any(row['result'] in ('PASS', 'FAIL') for row in rows)
    return int(any(row['result'] == 'FAIL' for row in rows) or complete and bool(missing or nothing)), missing


def scenario(net, options, root, origin, modes, family, part, certificate, target):
    report, layout, app = Report(f'{origin}-{modes}-v{family}'), None, App(family)

    def make():
        nonlocal layout
        layout = Layout(options, root / 'configs', origin, modes, family, certificate, {'forget': forgetful, 'options': own_settings}.get(part))
        return f'{", ".join(layout.nodes)} and the client' + (f'; relayed: {", ".join(layout.relayed)}' if layout.relayed else '')

    def step(layer, name, action, *arguments):
        if report.step(layer, name, lambda: action(*arguments)):
            return True
        for line in layout.trouble() if layout else ():
            print('         ', line, flush=True)
            report.rows[-1]['detail'] += '\n' + line
        return False

    ready = step('generated', 'configuration', make)
    if ready and part == 'options' and not supported(layout):
        report.add('accepted', 'settings of the download', 'NOT RUN' if options.old_binary else 'FAIL', 'this binary does not know them')
        return report.rows
    ready = (ready and step('accepted', 'sing-box check', lambda: layout.check())
             and step('traffic', f'start ({part})', lambda: layout.up() and None))
    if ready and part == 'base' and step('traffic', 'transfers', traffic, layout, app, target):
        step('traffic', 'place of the exit', exit_place, layout, target)
        step('traffic', 'refused target', refused, app)
        step('traffic', 'half-closed stream', half_closed, app)
        step('traffic', 'many streams', many, app)
        step('traffic', 'two clients', second_client, layout, app, target)
        step('paths', 'FEC', repaired, layout)
        for name in layout.nodes:
            step('recovery', f'restart of {name}', restart, layout, app, name)
        layout.processes.pop('client').stop()
        step('recovery', 'state of the relays', relay_cost, layout)
    elif ready and part in LEGS:
        if modes[list(LEGS).index(part)] == 'H':
            step('paths', f'switch of {part}', switching, net, layout, app, part)
        else:
            report.add('paths', f'switch of {part}', 'NOT RUN', BY_MAMBO)
        step('recovery', f'{part} unreachable', cut, net, layout, app, part)
    elif ready and part == 'options':
        step('traffic', 'download with settings of its own', traffic, layout, app, target)
        step('accepted', 'refusals', refusals, layout)
        step('recovery', 'wrong key', wrong, layout, 'key', {'obfs': {'password': 'another'}}, 'stage=quic')
        step('recovery', 'wrong name', wrong, layout, 'name', {'tls': {'server_name': 'other.test'}}, 'certificate')
    elif ready and part == 'forget' and all(modes['AB'.index(LEGS[leg][0])] == 'M' for leg in layout.relayed):
        report.add('recovery', 'relay forgets', 'NOT RUN', NO_STRANGER)
    elif ready and part == 'forget':
        step('recovery', 'relay forgets', forgotten, layout, app, target)
    if layout:
        step('recovery', f'end ({part})', layout.down)
    return report.rows


def inside(options):
    """One part of one layout."""
    root = Path(options.work)
    cert, key = str(root / 'lab.crt'), str(root / 'lab.key')
    run('openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', 2,
        '-subj', f'/CN={NAME}', '-addext', f'subjectAltName=DNS:{NAME}', '-keyout', key, '-out', cert)
    rows = scenario(Net(options.loss), options, root, options.exit[0], options.modes[0], options.family[0], options.part[0], (cert, key), Target())
    (root / 'rows.json').write_text(json.dumps(rows))
    return 0


def isolated(script, work, *arguments, **options):
    """Runs a script again with --work, in namespaces that end with it."""
    return sp.run(['unshare', '-n', '-m', '-p', '-f', '--kill-child', '--mount-proc', sys.executable, '-I', os.path.abspath(script),
                   *map(str, arguments), '--work', str(work)], **options).returncode


@contextlib.contextmanager
def labs(count):
    """A pool for isolated(). Told to stop, it starts no more and ends those
    that run, so that the caller can remove what they wrote."""
    def stop(*_):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, stop)
    pool = concurrent.futures.ThreadPoolExecutor(count)
    try:
        yield pool
    except BaseException:
        pool.shutdown(wait=False, cancel_futures=True)
        for children in Path('/proc/self/task').glob('*/children'):
            for child in children.read_text().split():
                os.kill(int(child), signal.SIGKILL)  # unshare, and with it all of its namespaces
        raise
    finally:
        pool.shutdown()


def self_test():
    def log(*events):
        return ''.join(f'INFO outbound/hachimi[pair]: event: {what} c={c} role={role} local=10.77.1.2:7 peer=10.77.2.2:8 quic=0.1s\n' for what, c, role in events)

    def both(what, c):
        return [(what, c, 'up'), (what, c, 'down')]
    first, second = both('open', 'aa'), both('open', 'bb')
    assert in_use('') == [] and in_use(log(*first)) == ['aa'] and in_use(log(*first, ('close', 'aa', 'up'))) == []
    gone = both('close', 'aa')
    for what, events, want in (
            ('a new pair', [*first, *gone, *second], 'bb'),
            ('a new pair after a half that failed', [*first, *gone, ('open', 'cc', 'up'), ('close', 'cc', 'up'), *second], 'bb'),
            ('the first pair of all', first, None),
            ('the old pair is still there', [*first, *second], None),
            ('only one of its connections closed', [*first, gone[0], *second], None),
            ('closed: one connection each of two pairs', [*first, gone[0], ('close', 'zz', 'down'), *second], None),
            ('only half open', [*first, *gone, ('open', 'bb', 'up')], None),
            ('two halves of different pairs', [*first, *gone, ('open', 'bb', 'up'), ('open', 'cc', 'down')], None),
            ('a new pair that ended too', [*first, *gone, *second, ('close', 'bb', 'down')], None),
            ('one from before the outage', [*both('open', 'old'), *first, *gone], None)):
        assert replaced(log(*events), 'aa', {'aa', 'old'}) == want, what

    old = 'FATAL[0000] decode config at bad.json: outbounds[0].download.{0}: json: unknown field "{0}"'
    for what, (settings, reason) in REFUSED.items():
        assert refused_for(0, '', reason) == 'accepted'
        for other in (*map(old.format, OWN), 'FATAL[0000] start service: listen udp :1: bind: address already in use'):
            assert refused_for(1, other, reason), (what, other)
    assert refused_for(1, old.format('password'), REFUSED['an unknown field'][1]) is None
    assert all(unknown_settings(old.format(name)) for name in OWN)
    assert not unknown_settings(old.format('password')) and not unknown_settings('outbounds[0].tls: json: unknown field "tls"')

    every = [(4, origin, modes) for origin in 'ABC' for modes in ('HM', 'MH', 'MM')]
    skips = expected_skips(every, PARTS)
    assert {row[:2] for row in skips if row[0].startswith('C')} == {
        ('C-HM-v4', 'switch of down'), ('C-MH-v4', 'switch of up'), ('C-MM-v4', 'switch of up'), ('C-MM-v4', 'switch of down'), ('C-MM-v4', 'relay forgets')}
    assert {row[0] for row in skips if row[1] == 'relay forgets'} == {'A-HM-v4', 'A-MM-v4', 'B-MH-v4', 'B-MM-v4', 'C-MM-v4'}
    assert not expected_skips([(6, 'C', 'HH')], PARTS) and not expected_skips(every, ['base', 'options'])

    def row(result, layout='C-MM-v4', name='switch of up', detail=BY_MAMBO):
        return dict(layout=layout, layer='paths', check=name, result=result, detail=detail)
    good, skipped = row('PASS'), row('NOT RUN')
    for rows, lax, strict in (([good, skipped], 0, 0), ([good, row('FAIL')], 1, 1), ([], 0, 1), ([skipped], 0, 1),
                              ([good, row('NOT RUN', detail='needs the original Mimic (--mimic)')], 0, 1),
                              ([good, row('NOT RUN', layout='C-HM-v4')], 0, 1), ([good, row('NOT RUN', name='transfers')], 0, 1)):
        assert (outcome(rows, skips, False)[0], outcome(rows, skips, True)[0]) == (lax, strict), rows
    print('PASS')
    return 0


def at_least_one(text):
    value = int(text)
    if value < 1:
        raise argparse.ArgumentTypeError(f'{text} is less than 1')
    return value


def percent_lost(text):
    value = float(text)
    if not 0 <= value < 100:
        raise argparse.ArgumentTypeError(f'{text} is not from 0 to below 100')
    return value


def note(*lines):
    """For the summary page of a workflow's run."""
    if path := os.environ.get('GITHUB_STEP_SUMMARY'):
        with open(path, 'a') as f:
            f.write(''.join(f'- {line}\n' for line in lines) + '\n')


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--self-test', action='store_true')
    parser.add_argument('--binary', type=os.path.abspath)
    parser.add_argument('--exit', nargs='+', choices=list('ABC'), default=list('ABC'))
    parser.add_argument('--modes', nargs='+', choices=('HH', 'HM', 'MH', 'MM'), default=['HH', 'HM', 'MH', 'MM'])
    parser.add_argument('--family', nargs='+', type=int, choices=(4, 6), default=[4])
    parser.add_argument('--part', nargs='+', choices=PARTS, default=list(PARTS))
    parser.add_argument('--jobs', type=at_least_one, default=2, help='parts at once; each is about 4 processes')
    parser.add_argument('--loss', type=percent_lost, default=1, help='percent, on each link and each way')
    parser.add_argument('--mimic', help='path of the original Mimic, for the modes with M')
    parser.add_argument('--complete', action='store_true', help='what is NOT RUN without need is a failure too')
    parser.add_argument('--old-binary', action='store_true', help='the binary may be from before the download had settings of its own')
    parser.add_argument('--json', type=os.path.abspath)
    parser.add_argument('--keep', type=os.path.abspath, help='a new directory for configurations and logs, keys included')
    parser.add_argument('--work', help=argparse.SUPPRESS)
    options = parser.parse_args()
    if options.self_test:
        return self_test()
    if not options.binary:
        parser.error('needs --binary')
    if options.work:
        return inside(options)
    if os.geteuid():
        raise SystemExit('needs root: it makes network namespaces')
    rows, jobs, layouts = [], [], list(itertools.product(options.family, options.exit, options.modes))
    for family, origin, modes in layouts:
        if 'M' in modes and not options.mimic:
            report = Report(f'{origin}-{modes}-v{family}')
            report.add('traffic', 'all', 'NOT RUN', 'needs the original Mimic (--mimic)')
            rows += report.rows
            continue
        jobs += [(family, origin, modes, part) for part in options.part]
    work = Path(options.keep or tempfile.mkdtemp(prefix='hachimi-split-', dir='/var/tmp'))
    work.mkdir(0o700, exist_ok=not options.keep)

    def one(job):
        family, origin, modes, part = job
        root = work / f'{origin}-{modes}-v{family}-{part}'
        root.mkdir(0o700)
        code = isolated(__file__, root, '--binary', options.binary, '--exit', origin, '--modes', modes, '--family', family, '--part', part,
                        '--loss', options.loss, *(['--mimic', options.mimic] if options.mimic else []), *(['--old-binary'] if options.old_binary else []))
        try:
            return json.loads((root / 'rows.json').read_text())
        except OSError:
            return [dict(layout=f'{origin}-{modes}-v{family}', layer='lab', check=part, result='FAIL', detail=f'the lab ended with {code}')]

    print(f'loss {options.loss}% and {DELAY} ms on each link, each way', flush=True)
    try:
        with labs(options.jobs) as pool:
            for result in pool.map(one, jobs):
                rows += result
    finally:
        if not options.keep:
            shutil.rmtree(work, ignore_errors=True)
    counts = collections.Counter(row['result'] for row in rows)
    if os.environ.get('GITHUB_ACTIONS'):  # can be read without a login
        for row in rows:
            if row['result'] == 'FAIL':
                text = f'{row["layout"]} {row["check"]}: {row["detail"]}'.replace('%', '%25').replace('\r', '').replace('\n', '%0A')
                print(f'::error title=split::{text[:3500]}')
    if options.json:
        version = run(options.binary, 'version').split('\n')[0]
        Path(options.json).write_text(json.dumps(dict(run=secrets.token_hex(4), binary=version, loss=options.loss, rows=rows), indent=1) + '\n')
    code, missing = outcome(rows, expected_skips(layouts, options.part), options.complete)
    for row in missing:
        print(f'not checked, though it could be: {row["layout"]} {row["check"]}: {row["detail"]}')
        if options.complete and os.environ.get('GITHUB_ACTIONS'):
            print(f'::error title=split not run::{row["layout"]} {row["check"]}: {row["detail"]}')
    total = ', '.join(f'{n} {result}' for result, n in counts.items()) or 'nothing was checked'
    print(total)
    note(f'split-net: {total} (checks, not layouts)', *(f'not run: {row["layout"]} {row["check"]}: {row["detail"]}' for row in rows if row['result'] == 'NOT RUN'))
    return code


if __name__ == '__main__':
    os.umask(0o077)
    sys.exit(main())
