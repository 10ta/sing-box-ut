"""Measures hachimi with two entrances in the lab of hachimi-split-net.py.

usage: python3 -I test/hachimi-split-eval.py --self-test
       python3 -I test/hachimi-split-eval.py --summarize DIRECTORY
(root) python3 -I test/hachimi-split-eval.py --binary SING_BOX --output NEW_DIRECTORY
              [--exit A B C] [--modes HH HM MH MM] [--family 4 6] [--scenario NAME ...]
              [--variant full no-fec no-path neither] [--loss PERCENT] [--udp-loss 3 10]
              [--rate MBIT] [--repeat N] [--jobs N] [--seed N] [--mimic PATH]

Every run is a lab of its own, in namespaces without a route to the host or
the Internet, and ends with this process. The order of the runs is random, by
--seed. Each has a directory named after its run ID with

  run.json     what was measured, see hachimi-split-eval.schema.json
  packets.csv  length and time of the packets on the client's link, as
               hachimi-split-metrics.py reads it
  trace.log    the client's trace lines without addresses

No content, address, key or target is kept. "full" has FEC at both ends and
path selection; the others are controls. Results are PASS, FAIL, NOT RUN or
INCONCLUSIVE, never a score, and count for this lab only: they do not tell
how a public network or a device there treats the packets.
"""
import argparse
import array
import collections
import concurrent.futures
import contextlib
import csv
import hashlib
import importlib.util
import io
import itertools
import json
import math
import multiprocessing
import os
from pathlib import Path
import platform
import random
import re
import secrets
import shutil
import socket
import struct
import subprocess as sp
import sys
import threading
import time
import traceback

HERE = Path(__file__).resolve().parent
sys.dont_write_bytecode = True


def load(name):
    spec = importlib.util.spec_from_file_location(name.replace('-', '_'), HERE / f'{name}.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


metrics = load('hachimi-split-metrics')
net_lab = load('hachimi-split-net')
LEGS, check, run = net_lab.LEGS, net_lab.check, net_lab.run

FIELDS = ('t_us', 'leg', 'direction', 'transport', 'ip_bytes')
LANES = [(leg, direction) for leg in LEGS for direction in ('tx', 'rx')]
CARRIES = {'up': ('up', 'tx'), 'down': ('down', 'rx')}  # which packets hold the data of a direction
MTU = 1500
MOST_PACKETS, MOST_SECONDS = 2_000_000, 150  # of one run
VARIANTS = {'full': (True, True), 'no-fec': (False, True), 'no-path': (True, False), 'neither': (False, False)}
PACKET = (160, 0.02)  # bytes and interval of the UDP test: 50 a second
WATCHED = 3  # s of packets that have to follow an event, to tell what came after it
LONGER = 30  # s at most that the packets go on, for an event that takes its time
Failure = net_lab.Failure


# ---- packets on the client's link ----

class Tally:
    """Packets of one link, by length, time and role. The role comes from the
    declared entrances {(address, port): leg} and from nothing else."""

    COUNTS = ('not_ip', 'other_protocol', 'unknown_role', 'fragments', 'truncated', 'oversize', 'duplicates', 'out_of_order', 'over_limit')

    def __init__(self, roles, most=MOST_PACKETS):
        self.roles = {(socket.inet_pton(socket.AF_INET6 if ':' in a else socket.AF_INET, a), port): leg for (a, port), leg in roles.items()}
        self.times, self.kinds, self.sizes = array.array('q'), array.array('B'), array.array('H')
        self.counts, self.most = dict.fromkeys(self.COUNTS, 0), most
        self.recent, self.order = set(), collections.deque()

    def add(self, t_us, packet, length=None):
        """packet starts with the IP header; length is that on the link."""
        count = self.counts
        version = packet[0] >> 4 if packet else 0
        if version == 4 and len(packet) >= 20:
            start, protocol, size = (packet[0] & 15) * 4, packet[9], int.from_bytes(packet[2:4], 'big')
            source, to = packet[12:16], packet[16:20]
            fragment = int.from_bytes(packet[6:8], 'big') & 0x3fff
        elif version == 6 and len(packet) >= 40:
            start, protocol, size = 40, packet[6], 40 + int.from_bytes(packet[4:6], 'big')
            source, to = packet[8:24], packet[24:40]
            fragment = protocol == 44
        else:
            count['truncated' if version in (4, 6) else 'not_ip'] += 1
            return
        if fragment:
            count['fragments'] += 1  # only the first one has ports: no role
            return
        if protocol not in (6, 17):
            count['other_protocol'] += 1
            return
        if len(packet) < start + 8 or (length or size) < size:
            count['truncated'] += 1
            return
        ports = struct.unpack_from('!HH', packet, start)
        leg, way = self.roles.get((to, ports[1])), 0
        if leg is None:
            leg, way = self.roles.get((source, ports[0])), 1
        if leg is None:
            count['unknown_role'] += 1
            return
        if size > MTU:
            count['oversize'] += 1  # several packets in one, by GSO or GRO
        # Packets of UDP are never the same twice: each is encrypted anew.
        if protocol == 17:
            mark = hash(bytes(packet[:size]))
            if mark in self.recent:
                count['duplicates'] += 1
            else:
                self.recent.add(mark)
                self.order.append(mark)
                if len(self.order) > 4096:
                    self.recent.discard(self.order.popleft())
        if len(self.times) >= self.most:
            count['over_limit'] += 1
            return
        self.times.append(t_us)
        self.kinds.append(LANES.index((leg, ('tx', 'rx')[way])) * 2 + (protocol == 6))
        self.sizes.append(size)

    def rows(self):
        last = {}
        for t, kind in zip(self.times, self.kinds):
            self.counts['out_of_order'] += t < last.get(kind, t)
            last[kind] = max(t, last.get(kind, t))
        for i in sorted(range(len(self.times)), key=self.times.__getitem__):
            kind = self.kinds[i]
            yield (self.times[i], *LANES[kind // 2], ('udp', 'tcp')[kind % 2], self.sizes[i])

    def save(self, path):
        with open(path, 'x', newline='') as f:
            out = csv.writer(f, lineterminator='\n')
            out.writerow(FIELDS)
            out.writerows(self.rows())


SOL_PACKET, PACKET_STATISTICS, PACKET_AUXDATA, SO_TIMESTAMPNS = 263, 6, 8, 35  # not in the socket module


def capture(pipe, device, roles, path):
    """A process of its own, so that the load of the test delays no packet."""
    tally, origin, errors = Tally(roles), time.time_ns(), None
    with socket.socket(socket.AF_PACKET, socket.SOCK_RAW, 0) as s:
        s.setsockopt(socket.SOL_SOCKET, net_lab.SO_RCVBUFFORCE, 64 << 20)
        s.setsockopt(SOL_PACKET, PACKET_AUXDATA, 1)
        s.setsockopt(socket.SOL_SOCKET, SO_TIMESTAMPNS, 1)
        s.settimeout(0.1)
        s.bind((device, 3))
        pipe.send(origin)
        unstamped, stopping = 0, False
        while True:
            try:
                frame, extra, _, _ = s.recvmsg(65535, 256)
            except TimeoutError:
                if stopping:
                    break
                stopping = pipe.poll()
                continue
            stamp, length = None, None
            for level, kind, data in extra:
                if level == socket.SOL_SOCKET and kind == SO_TIMESTAMPNS:
                    seconds, rest = struct.unpack('qq', data[:16])
                    stamp = seconds * 10**9 + rest
                elif level == SOL_PACKET and kind == PACKET_AUXDATA:
                    length = struct.unpack_from('I', data, 4)[0] - 14
            if stamp is None:
                unstamped += 1
                stamp = time.time_ns()
            tally.add((stamp - origin) // 1000, frame[14:], length)
        seen, dropped = struct.unpack('II', s.getsockopt(SOL_PACKET, PACKET_STATISTICS, 8))
    try:
        tally.save(path)
    except OSError as error:
        errors = str(error)
    pipe.send(dict(tally.counts, packets=len(tally.times), dropped=dropped, unstamped=unstamped, error=errors))


def stalls(pipe):
    """How long the machine itself stands still: a process that only sleeps
    wakes up late. The control of congestion takes that for a queue."""
    start, late, longest = time.monotonic(), 0, 0
    while not pipe.poll():
        before = time.monotonic()
        time.sleep(0.005)
        over = time.monotonic() - before - 0.005
        longest = max(longest, over)
        late += over if over > STALL else 0
    pipe.send(dict(machine_stalled_percent=round(100 * late / (time.monotonic() - start), 2), machine_longest_stall_ms=round(longest * 1000, 1)))


STALL, MOST_STALLED = 0.02, 2  # s, and percent of the time


def clocks():
    """Wall clock, which stamps the packets, minus the one the test uses, in us."""
    return min((time.monotonic_ns() - a, (b - a) // 1000) for a, b in ((time.monotonic_ns(), time.time_ns()) for _ in range(5)))[1]


class Watch:
    """The capture, and a second one by tcpdump as a parser that is not ours.
    That file is in memory (the lab's own /run) and ends with the lab."""

    def __init__(self, roles, path):
        self.roles, self.path, self.device = roles, path, 'r-client'
        context = multiprocessing.get_context('fork')
        self.pipe, far = context.Pipe()
        self.process = context.Process(target=capture, args=(far, self.device, roles, path), daemon=True)
        self.process.start()
        check(self.pipe.poll(10), 'no capture')
        self.origin, self.clock = self.pipe.recv(), clocks()
        self.idle, far = context.Pipe()
        self.sleeper = context.Process(target=stalls, args=(far,), daemon=True)
        self.sleeper.start()
        self.dump = None
        if shutil.which('tcpdump'):
            self.dump = sp.Popen(['tcpdump', '-i', self.device, '-nn', '-s', '80', '-B', '32768', '--immediate-mode', '-Z', 'root', '-w', '/run/headers.pcap',
                                  'tcp or udp'], stdout=sp.DEVNULL, stderr=sp.PIPE, text=True)
            said, line = '', ''
            while 'listening on' not in line:  # newer ones say more before
                line = self.dump.stderr.readline()
                said += line
                check(line, f'tcpdump does not listen: {said}')

    def now(self):
        return (time.time_ns() - self.origin) // 1000

    def stop(self):
        time.sleep(0.3)
        quality = dict(clock='kernel receive time, wall clock of one machine', clock_step_us=clocks() - self.clock)
        self.pipe.send(None)
        check(self.pipe.poll(60), 'the capture does not end')
        quality |= self.pipe.recv()
        self.process.join(5)
        self.idle.send(None)
        check(self.idle.poll(10), 'the watch of the machine does not end')
        quality |= self.idle.recv()
        self.sleeper.join(5)
        features = run('ethtool', '-k', self.device)
        quality['offload'] = sorted(re.findall(r'^((?:tcp-segmentation|generic-segmentation|generic-receive)-offload): on', features, re.M))
        quality['parser_packets'], outer = None, None
        if self.dump:
            self.dump.send_signal(2)
            self.dump.communicate(timeout=10)
            text = sp.run(['tcpdump', '-nn', '-tt', '-r', '/run/headers.pcap'], text=True, capture_output=True, check=True).stdout
            os.unlink('/run/headers.pcap')
            quality['parser_packets'], outer = parsed(text, self.roles)
        return quality, outer


def parsed(text, roles):
    """What tcpdump makes of the outside of each leg."""
    result = {leg: dict(udp=0, tcp=0, syn=0, syn_ack=0, reset=0, fin=0, repeated_segments=0, handshake=None) for leg in LEGS}
    seen, total, sides = collections.defaultdict(set), 0, {(a, str(port)): leg for (a, port), leg in roles.items()}
    for line in text.splitlines():
        hit = re.match(r'\S+ IP6? (\S+)\.(\d+) > (\S+)\.(\d+): (.*)', line)
        if not hit:
            continue
        total += 1
        source, port, to, entrance, rest = hit.groups()
        leg = sides.get((to, entrance)) or sides.get((source, port))
        if not leg:
            continue
        out, tcp = result[leg], re.match(r'Flags \[([^]]*)\](?:.*? seq (\d+)(:\d+)?)?', rest)
        if not tcp:
            out['udp'] += 1
            continue
        flags, start, data = tcp.groups()
        out['tcp'] += 1
        kind = {'S': 'syn', 'S.': 'syn_ack'}.get(flags) or ('reset' if 'R' in flags else 'fin' if 'F' in flags else None)
        if kind:
            out[kind] += 1
        if flags == 'S' or flags == 'S.':
            seen[leg, 'flags'].add(flags)
        elif seen[leg, 'flags'] == {'S', 'S.'} and '.' in flags:
            out['handshake'] = True
        if data:
            key = leg, source, port, entrance
            out['repeated_segments'] += start in seen[key]
            seen[key].add(start)
    for out in result.values():
        if out['tcp'] and not out['handshake']:
            out['handshake'] = False
    return total, result


def problems(quality):
    """Why the packets of a run cannot be counted on."""
    found = [f'{quality[name]} {name}' for name in ('dropped', 'truncated', 'fragments', 'oversize', 'duplicates', 'unknown_role', 'over_limit', 'unstamped')
             if quality[name]]
    if quality['error']:
        found.append('not written: ' + quality['error'])
    if quality['offload']:
        found.append('on: ' + ', '.join(quality['offload']))
    if quality['machine_stalled_percent'] > MOST_STALLED:
        found.append(f'the machine stood still for {quality["machine_stalled_percent"]} % of the time, up to {quality["machine_longest_stall_ms"]} ms')
    if abs(quality['clock_step_us']) > 2000:
        found.append(f'the clock moved by {quality["clock_step_us"]} us')
    # Both captures run a moment longer than the test, at other times.
    if quality['parser_packets'] is not None and abs(quality['parser_packets'] - quality['packets']) > 20 + quality['packets'] // 500:
        found.append(f'tcpdump has {quality["parser_packets"]} packets, not {quality["packets"]}')
    return found


# ---- the load ----

class Target(net_lab.Target):
    """Also notes when what arrives. One process, one monotonic clock: the
    time of each way can be told apart."""

    def __init__(self):
        self.arrived, self.twice, self.uploads = collections.defaultdict(dict), 0, {}
        super().__init__()

    def serve(self, s):
        line = b''
        while not line.endswith(b'\n') and len(line) < 64:
            line += s.recv(1) or b'\n'
        if not line.startswith(b'V'):
            with s:
                left = int(line[1:]) if line.startswith(b'D') else 0
                with contextlib.suppress(OSError):
                    for block in net_lab.blocks(left):
                        s.sendall(block)
                    while line.startswith(b'E') and (data := s.recv(65536)):
                        s.sendall(data)
            return
        size, token = line[1:].split()
        pace, digest = Pace(), hashlib.sha256()
        with s, contextlib.suppress(OSError):
            while pace.count < int(size) and (data := s.recv(1 << 18)):
                pace.add(len(data))
                digest.update(data)
            self.uploads[token.decode()] = pace
            s.sendall(digest.digest())

    def echo(self):
        while True:
            data, source = self.udp.recvfrom(65535)
            now = time.monotonic()
            name, n = data[:4], int.from_bytes(data[4:8], 'big')
            self.twice += n in self.arrived[name]
            self.arrived[name].setdefault(n, now)
            self.udp.sendto(data, source)


class Pace:
    """When data came, and the longest time without."""

    def __init__(self):
        self.count, self.first, self.last, self.stall = 0, None, None, 0

    def add(self, n):
        now = time.monotonic()
        if self.first is None:
            self.first = now
        else:
            self.stall = max(self.stall, now - self.last)
        self.last, self.count = now, self.count + n


def ms(seconds):
    return round(seconds * 1000, 2)


def transfer(app, target, direction, size, timeout=60):
    """One transfer over a stream of its own. The stall of an upload is that
    at the target, its first byte the first one there."""
    want = hashlib.sha256()
    for block in net_lab.blocks(size):
        want.update(block)
    start = time.monotonic()
    s, _ = app.socks(1, timeout=timeout)
    accepted = time.monotonic()
    with s:
        if direction == 'down':
            s.sendall(b'D%d\n' % size)
            pace, digest = Pace(), hashlib.sha256()
            while data := s.recv(1 << 18):
                pace.add(len(data))
                digest.update(data)
            check(pace.count == size and digest.digest() == want.digest(), f'the download is wrong: {pace.count} of {size} bytes')
            end = pace.last
        else:
            token = secrets.token_hex(4)
            s.sendall(b'V%d %s\n' % (size, token.encode()))
            for block in net_lab.blocks(size):
                s.sendall(block)
            check(net_lab.receive(s, 32) == want.digest(), 'the upload is wrong')
            end, pace = time.monotonic(), target.uploads.pop(token)
    return dict(direction=direction, bytes=size, socks_ms=ms(accepted - start), first_byte_ms=ms(pace.first - start), complete_ms=ms(end - start),
                goodput_mbit=round(size * 8 / (pace.last - start) / 1e6, 3), stall_ms=ms(pace.stall))


def paced(app, target, seconds, during=None):
    """160 bytes 50 times a second, echoed. Times of both ways, each from the
    packets that arrived; a lost one counts where it was lost. during gets
    the time of the first packet and runs next to it: then the packets go on
    until WATCHED after its end."""
    size, interval = PACKET
    control, port = app.socks(3, 0)
    with net_lab.enter(app.node):
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.connect(('127.0.0.1', port))
    s.settimeout(0.5)
    header, name = b'\0\0\0' + net_lab.packed(app.family, net_lab.TARGET), secrets.token_bytes(4)
    sent, back, running = {}, {}, True

    def receive():
        while running:
            with contextlib.suppress(OSError):
                data = s.recv(65535)[len(header):]
                if data[:4] == name:
                    back.setdefault(int.from_bytes(data[4:8], 'big'), time.monotonic())

    reader = threading.Thread(target=receive, daemon=True)
    reader.start()
    start, late, side, found = time.monotonic() + 0.1, 0, None, []
    if during:
        side = threading.Thread(target=lambda: found.append(during(start)), daemon=True)
        side.start()
    with control, s:
        least, most, rest = (round(t / interval) for t in (seconds, seconds + LONGER, WATCHED + 0.5))
        n, end = 0, least
        while n < end:
            time.sleep(max(0, start + n * interval - time.monotonic()))
            sent[n] = time.monotonic()
            late = max(late, sent[n] - start - n * interval)
            try:
                s.send(header + (name + n.to_bytes(4, 'big')).ljust(size, b'.'))
            except ConnectionRefusedError:
                raise Failure('the client ended the UDP session') from None
            n += 1
            if side and side.is_alive():
                end = max(least, min(most, n + rest))
        if side:
            side.join(60)
            check(found, 'what should happen meanwhile did not')
        time.sleep(1)
        running = False
        reader.join()
    arrived = target.arrived.pop(name, {})
    result = {}
    for direction, begin, end in (('up', sent, arrived), ('down', arrived, back)):
        check(end, f'no UDP packet came {direction}')
        times = sorted(end.values())
        result[direction] = dict(sent=len(begin), lost=len(begin) - len(end), delay_us=sorted(round((end[n] - begin[n]) * 1e6) for n in end),
                                 longest_gap_ms=ms(max((b - a for a, b in itertools.pairwise(times)), default=0)))
    return dict(result, sender_late_ms=ms(late), **({'event': found[0](sent, arrived, back)} if side and callable(found[0]) else {}))


class Bench:
    """One run: a lab, a client and what is measured of them."""

    def __init__(self, options, job, directory, work):
        self.options, self.job, self.directory, self.work = options, job, directory, work
        self.family, self.loss = job['family'], job['loss']
        self.stage, self.phases, self.result = 'network', [], dict(transfers=[], udp=None, extra={})
        self.doubts = []  # why what was seen is not enough for a PASS
        self.business = dict.fromkeys(LEGS, 0)

    def build(self):
        self.net = net_lab.Net(rate=self.options.rate, lossy=self.loss)
        self.links()
        self.target = Target()
        self.stage = 'configuration'
        cert, key = str(self.work / 'lab.crt'), str(self.work / 'lab.key')
        run('openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', 2, '-subj', f'/CN={net_lab.NAME}',
            '-addext', f'subjectAltName=DNS:{net_lab.NAME}', '-keyout', key, '-out', cert)
        self.layout = net_lab.Layout(self.options, self.work / 'configs', self.job['exit'], self.job['modes'], self.family, (cert, key), self.edit)
        self.layout.check()
        self.app = net_lab.App(self.family)
        self.roles = {(net_lab.address(edge, self.family), port): leg for leg, (edge, port) in LEGS.items()}

    def links(self, band=net_lab.LOSSY):
        """The loss is on the client's own link only, so that it is the same for every exit."""
        for leg in LEGS:
            self.net.put(band, leg, self.family)

    def edit(self, _, config):
        fec, path = VARIANTS[self.job['variant']]
        for entry in config['inbounds'] + config['outbounds']:
            if entry['type'] == 'hachimi':
                entry['obfs']['fec'] = fec
                if 'path_selection' in entry:
                    entry['path_selection']['enabled'] = path

    @contextlib.contextmanager
    def phase(self, name, direction):
        start = self.watch.now()
        yield
        time.sleep(0.1)
        self.phases.append(dict(name=name, direction=direction, from_us=start, to_us=self.watch.now()))

    def transfers(self, name, size, count):
        for direction in LEGS:
            with self.phase(name, direction):
                for _ in range(count):
                    self.moved(transfer(self.app, self.target, direction, size))
                    time.sleep(0.05)

    def moved(self, *transfers):
        for one in transfers:
            self.business[one['direction']] += one['bytes']
            self.result['transfers'].append(one)

    def packets(self, name, seconds, during=None):
        with self.phase(name, 'both'):
            self.result['udp'] = udp = paced(self.app, self.target, seconds, during)
        for direction in LEGS:
            self.business[direction] += udp[direction]['sent'] * PACKET[0]

    def undisturbed(self, name, seconds, during):
        """Packets while something happens to one leg: the pair stays, and after
        it packets pass both ways."""
        before = net_lab.in_use(self.layout.log)
        check(len(before) == 1, f'{len(before)} pairs in use before it')
        self.packets(name, seconds, during)
        check(net_lab.in_use(self.layout.log) == before and len(self.layout.pairs()) == 1, 'a new connection')
        result, reason = judged(self.result['udp']['event']['after'])
        check(result != 'FAIL', reason)
        if reason:
            self.doubts.append(reason)

    def resources(self):
        result = {}
        for name, process in self.layout.processes.items():
            if name.startswith('mimic'):
                continue
            with contextlib.suppress(OSError):
                root = Path(f'/proc/{process.process.pid}')
                ticks = (root / 'stat').read_text().rsplit(')', 1)[1].split()
                peak = re.search(r'VmHWM:\s+(\d+)', (root / 'status').read_text())
                result[name] = (int(ticks[11]) + int(ticks[12])) * 1000 // os.sysconf('SC_CLK_TCK'), int(peak[1])
        return result

    def measure(self):
        cold = self.job['scenario'] == 'cold'
        self.stage = 'start'
        try:
            self.watch = Watch(self.roles, self.directory / 'packets.csv')
            self.layout.up()
            if not cold:
                self.stage = 'first connection'
                for direction in LEGS:
                    transfer(self.app, self.target, direction, 1000)
                    self.business[direction] += 1000
                time.sleep(1)
            self.stage = 'measurement'
            before = self.resources()
            SCENARIOS[self.job['scenario']][0](self)
            after = self.resources()
            self.result['processes'] = {name: dict(cpu_ms=cpu - before.get(name, (0, 0))[0], peak_rss_kib=peak) for name, (cpu, peak) in after.items()}
            self.stage = 'end'
            log = self.layout.processes['client']
            self.layout.down()  # the trace ends with the connections
            self.log = log.log()
            self.quality, self.outer = self.watch.stop()
        finally:
            for process in self.layout.processes.values():
                if process.process.poll() is None:
                    process.process.kill()
            if client := self.layout.processes.get('client'):
                (self.directory / 'trace.log').write_text(redacted(client.log()))  # of a run that failed
        self.stage = 'evaluation'
        (self.directory / 'trace.log').write_text(redacted(self.log))
        self.evaluate()
        self.stage = None

    def evaluate(self):
        result, expected = self.result, {leg: 'tcp' if mode == 'M' else 'udp' for leg, mode in zip(LEGS, self.job['modes'])}
        with open(self.directory / 'packets.csv', newline='') as f:
            rows = list(csv.DictReader(f))
        result['client_ip'] = metrics.packets(Rows(rows), expected)
        for phase in self.phases:
            phase['client_ip'] = metrics.packets(Rows([row for row in rows if phase['from_us'] <= int(row['t_us']) <= phase['to_us']]), expected)
        result['phases'], result['client_trace'] = self.phases, metrics.logs(self.log.splitlines())
        result['connect'] = connections(self.log)
        firsts = {leg: next((int(row['t_us']) for row in rows if row['leg'] == leg and row['direction'] == 'tx'), None) for leg in LEGS}
        # The client tells which two belong together; the link shows only how close they start.
        result['pair'] = dict(pairs=sum(set(roles) >= set(LEGS) for roles in result['connect'].values()),
                              first_packet_down_after_up_us=firsts['down'] - firsts['up'] if None not in firsts.values() else None)
        result['layers'] = layers(self.business, self.log, result['client_trace'], result['client_ip'])
        result['quality'], result['outer'] = self.quality, self.outer
        missing = [f'{leg}: no event: open' for leg in LEGS if not any(leg in roles for roles in result['connect'].values())]
        check(not missing, ', '.join(missing))
        mismatch = {lane: g['transport_mismatch'] for lane, g in result['client_ip'].items() if g and g['transport_mismatch']}
        check(not mismatch, f'packets of another transport than the mode says: {mismatch}')
        for leg, kind in expected.items():
            if self.outer and kind == 'tcp':
                check(self.outer[leg]['handshake'], f'{leg}: tcpdump sees no complete TCP handshake')


class Rows(list):
    fieldnames = FIELDS


def redacted(log):
    """The trace without addresses. Other lines name targets: they stay out.
    Reasons can name anything too."""
    lines = []
    for line in log.splitlines():
        hit = re.search(r'(event: (?:open|fail|close)|trace:|path selection: switched) .*', line)
        if hit and ' c=' in line:
            label = re.search(r'c=[0-9a-f]{8} role=\w+', line)
            text = re.sub(r' ?reason=".*', '', hit[0])
            text = re.sub(r'\b(local|peer)=\S+', '', text)
            text = re.sub(r'\[?[0-9a-fA-F:.]*[.:][0-9a-fA-F:.]*\]?:\d+', '<address>', text)
            lines.append(text if label and label[0] in text else f'{text} {label[0] if label else ""}')
    return ''.join(re.sub(' +', ' ', line).strip() + '\n' for line in lines)


def connections(log):
    """{number of the pair: {role: times in s}}, as the client logs them."""
    result, names = {}, {}
    for c, role, rest in re.findall(r'event: open c=(\w+) role=(\w+)(.*)', log):
        times = {key: float(value) for key, value in re.findall(r'\b(outer|quic|auth)=([\d.]+)s', rest)}
        result.setdefault(names.setdefault(c, str(len(names) + 1)), {})[role] = times
    return result


def layers(business, log, trace, packets):
    """The bytes of the data at each layer, over the whole run and all seen from
    the client. quic: as its close lines say. meow_kib: windows of the trace,
    rounded down, quiet ones missing; so it takes part in no difference."""
    result = {}
    for direction, (leg, way) in CARRIES.items():
        closed = re.findall(rf'event: close c=\w+ role={leg} .*?sent=(\d+) received=(\d+)', log)
        opened = len(re.findall(rf'event: open c=\w+ role={leg}\b', log))
        quic = sum(int(pair[way == 'rx']) for pair in closed) if closed and len(closed) == opened else None
        outer = packets[f'{leg}.{way}'] or {}
        windows = trace.get(leg, {})
        result[direction] = dict(
            business_bytes=business[direction], quic_bytes=quic, outer_ip_bytes=outer.get('ip_bytes'),
            quic_packets=windows.get({'tx': 'sent', 'rx': 'recv'}[way]), outer_ip_packets=outer.get('length', {}).get('n'),
            meow_kib={kind: windows.get(f'{way}_{kind}_kib') for kind in ('source', 'repair', 'other')},
            quic_minus_business=None if quic is None else quic - business[direction],
            outer_ip_minus_quic=None if quic is None or not outer else outer['ip_bytes'] - quic,
            # Of the same leg, whatever it is for: acknowledgements, reports, candidates and keep-alives.
            other_way_ip_bytes=(packets[f'{leg}.{"rx" if way == "tx" else "tx"}'] or {}).get('ip_bytes'))
    return result


# ---- scenarios ----

def both_ways(bench):
    with bench.phase('bidirectional', 'both'), concurrent.futures.ThreadPoolExecutor(2) as pool:
        bench.moved(*pool.map(lambda direction: transfer(bench.app, bench.target, direction, 4 << 20), LEGS))


def many(bench):
    with bench.phase('32 streams', 'both'), concurrent.futures.ThreadPoolExecutor(32) as pool:
        bench.moved(*pool.map(lambda i: transfer(bench.app, bench.target, list(LEGS)[i % 2], 200_000), range(32)))


def idle(bench):
    exchange, times = bench.app.tcp(), []
    with bench.phase('idle', 'both'):
        for n in range(12):
            time.sleep(5)
            start = time.monotonic()
            exchange(n)
            times.append(ms(time.monotonic() - start))
    for direction in LEGS:
        bench.business[direction] += 12 * 16
    bench.result['extra'] = dict(echo_ms=times)


def after(at, sent, arrived, back):
    """What became of the packets sent from at on. Of those sent before, one that
    came late tells nothing."""
    fresh = {n for n, t in sent.items() if t >= at}
    last = max((sent[n] for n in fresh), default=at)
    result = dict(sent=len(fresh), watched_ms=ms(last - at))
    for direction, times in (('up', arrived), ('down', back)):
        came = {n for n in fresh if n in times}
        result[direction] = dict(arrived=len(came), of_the_last_second=sum(sent[n] >= last - 1 for n in came),
                                 first_ms=ms(min(times[n] for n in came) - at) if came else None)
    return result


def judged(after):
    """(result, reason): whether packets pass both ways after an event, and still
    at the end of what was watched."""
    if after['watched_ms'] < WATCHED * 1000:
        return 'INCONCLUSIVE', f'only {after["sent"]} packets were sent after it, for {after["watched_ms"] / 1000:.1f} s'
    for direction in LEGS:
        if not after[direction]['of_the_last_second']:
            return 'FAIL', f'{direction}: {after[direction]["arrived"]} of {after["sent"]} packets sent after it arrived, none of the last second'
    return 'PASS', None


def disturb(leg):
    def scenario(bench):
        def during(start):
            time.sleep(max(0, start + 4 - time.monotonic()))
            bench.net.clear()
            bench.net.put(net_lab.CUT, leg, bench.family)
            bench.links()
            time.sleep(1)
            bench.net.clear()
            bench.links()
            end = time.monotonic()
            return lambda *times: dict(what=f'nothing passes on {leg} for 1 s', after=after(end, *times))
        bench.undisturbed(f'{leg} cut for 1 s', 12, during)
    return scenario


def migrate(leg):
    def scenario(bench):
        time.sleep(3)  # a new connection may leave the port of its handshake at once

        def during(start):
            time.sleep(max(0, start + 2 - time.monotonic()))
            before, port = bench.layout.switches(leg), bench.layout.port(leg)
            bench.net.clear()
            bench.net.put(net_lab.SLOW, leg, bench.family, port)
            bench.links()
            slow = time.monotonic()
            net_lab.wait(f'a switch of {leg}', lambda: bench.layout.switches(leg) > before, 50)
            switched = time.monotonic()
            left = bench.layout.left(leg)
            check(left > 8 * net_lab.DELAY, f'left a path of {left} ms, not the slow one')
            return lambda *times: dict(what=f'the path of {leg} gets {net_lab.SLOWER} ms instead of {net_lab.DELAY}',
                                       switched_after_ms=ms(switched - slow), after=after(switched, *times))
        bench.undisturbed(f'{leg} leaves a slow path', 30, during)
    return scenario


def move(bench):
    """The client gets another address, as after a change of network."""
    bits, client = (24, '10.77.1.3') if bench.family == 4 else (64, 'fd77:1::3')
    exchange = bench.app.tcp()
    exchange(0)

    def old_stream():
        try:
            exchange(1)
            return 'continues'
        except TimeoutError:
            return 'silent for 30 s'
        except (OSError, Failure):
            return 'ended'

    with bench.phase('another address', 'both'), concurrent.futures.ThreadPoolExecutor(1) as pool:
        run('ip', 'addr', 'del', f'{net_lab.address("client", bench.family)}/{bits}', 'dev', 'eth0', ns='client')
        run('ip', 'addr', 'add', f'{client}/{bits}', 'dev', 'eth0', *(['nodad'] if bench.family == 6 else []), ns='client')
        run('ip', f'-{bench.family}', 'route', 'replace', 'default', 'via', net_lab.address('client', bench.family, 1), ns='client')
        start = time.monotonic()
        old = pool.submit(lambda: (old_stream(), ms(time.monotonic() - start)))
        fresh = ms(net_lab.reconnect(bench.app, 60))
        what, took = old.result()
    bench.result['extra'] = dict(old_stream=what, old_stream_ms=took, new_stream_ms=fresh, pairs=len(bench.layout.pairs()))
    bench.transfers('after it', 100 << 10, 1)


def cold(bench):
    with bench.phase('first request', 'down'):
        bench.moved(transfer(bench.app, bench.target, 'down', 1000))


# name: (what it does, what it is, legs that must not be M, needs path selection)
SCENARIOS = {
    'cold': (cold, 'the first request of a new client, 1 kB', (), False),
    '100k': (lambda bench: bench.transfers('100 KiB', 100 << 10, 5), '5 transfers of 100 KiB each way', (), False),
    '1m': (lambda bench: bench.transfers('1 MiB', 1 << 20, 3), '3 transfers of 1 MiB each way', (), False),
    'both': (both_ways, '4 MiB up and down at once', (), False),
    'udp': (lambda bench: bench.packets('UDP', bench.options.udp_seconds), '50 UDP packets of 160 bytes a second, echoed', (), False),
    'long': (lambda bench: bench.transfers('32 MiB', 32 << 20, 1), '32 MiB each way', (), False),
    'idle': (idle, '16 bytes every 5 s, echoed, for a minute', (), False),
    'many': (many, '32 streams of 200 kB at once', (), False),
    'disturb-up': (disturb('up'), 'the upload carries nothing for 1 s', (), False),
    'disturb-down': (disturb('down'), 'the download carries nothing for 1 s', (), False),
    'migrate-up': (migrate('up'), 'the upload leaves a slow path', ('up',), True),
    'migrate-down': (migrate('down'), 'the download leaves a slow path', ('down',), True),
    'move': (move, 'the client gets another address', (), False),
}
SMALL = ('cold', '100k', '1m', 'both', 'udp')


MISSING, NEVER, OUTSIDE = 'missing', 'not applicable', 'outside'  # why something is not run


def excluded(job, mimic):
    """(kind, reason) or None"""
    _, _, legs, selection = SCENARIOS[job['scenario']]
    if 'M' in job['modes'] and not mimic:
        return MISSING, 'needs the original Mimic (--mimic)'
    if any(job['modes'][list(LEGS).index(leg)] == 'M' for leg in legs):
        return NEVER, 'the path is made slow by its port, which mambo draws itself'
    if selection and not VARIANTS[job['variant']][1]:
        return NEVER, 'needs path selection'
    return None


# ---- one run ----

def environment(options):
    version = run(options.binary, 'version').split('\n')[0].split()[-1]
    digest = hashlib.sha256()
    with open(options.binary, 'rb') as f:
        while data := f.read(1 << 20):
            digest.update(data)
    release = '.'.join(platform.release().split('.')[:2])  # no more: it can name a machine's build
    return dict(binary=version, binary_sha256=digest.hexdigest(), system=f'{platform.system()} {release} {platform.machine()}', cpus=os.cpu_count(),
                jobs=options.jobs, mimic=bool(options.mimic), tcpdump=bool(shutil.which('tcpdump')))


def header(options, job):
    return dict(schema=1, **{key: job[key] for key in ('run', 'set', 'seed', 'order', 'exit', 'modes', 'family', 'variant', 'scenario')},
                link=dict(delay_ms=net_lab.DELAY, rate_mbit=options.rate, queue_ms=net_lab.QUEUE, mtu=MTU, client_link_loss_percent=job['loss']))


def inside(options):
    job = json.loads(options.job)
    bench = Bench(options, job, Path(options.output), Path(options.work))
    record = header(options, job) | dict(environment=options.environment)
    # Whatever hangs: the namespaces, with all in them, end with this process.
    alarm = threading.Timer(MOST_SECONDS, lambda: os._exit(3))
    alarm.daemon = True
    alarm.start()
    try:
        bench.build()
        bench.measure()
        reasons = problems(bench.quality) + bench.doubts
        record |= dict(result='INCONCLUSIVE' if reasons else 'PASS', stage=None, reason='; '.join(reasons) or None)
    except Exception as error:
        where = traceback.extract_tb(error.__traceback__)[-1]
        text = str(error.output or error) if isinstance(error, sp.CalledProcessError) else repr(error)
        text = re.sub(r'/\S+/', '', re.sub(r'\[?(?:\d+\.){3}\d+(?::\d+)?|\bfd77:[0-9a-f:]+', '<address>', text))
        record |= dict(result='FAIL', stage=bench.stage, reason=f'{text[:300]} (line {where.lineno})')
    record |= {key: value for key, value in bench.result.items() if value not in (None, [], {})}
    save(Path(options.output) / 'run.json', record, SCHEMA)
    return 0


SCHEMA = HERE / 'hachimi-split-eval.schema.json'


def save(path, value, schema=None):
    if schema:
        errors = list(invalid(value, json.loads(schema.read_text())))
        check(not errors, f'{path.name} does not fit the schema: {errors[:3]}')
    path.write_text(json.dumps(value, indent=1) + '\n')


KINDS = dict(object=dict, array=list, string=str, boolean=bool, null=type(None), integer=int, number=(int, float))


def invalid(value, schema, root=None, at='$'):
    """The part of JSON Schema that the file here uses."""
    root = root or schema
    if '$ref' in schema:
        schema = root['$defs'][schema['$ref'].rsplit('/', 1)[1]]
    kinds = schema.get('type', [])
    kinds = [kinds] if isinstance(kinds, str) else kinds
    if kinds and not any(isinstance(value, KINDS[kind]) and (not isinstance(value, bool) or kind == 'boolean') for kind in kinds):
        yield f'{at} is not {" or ".join(kinds)}'
        return
    if 'enum' in schema and value not in schema['enum']:
        yield f'{at} is {value!r}'
    if 'pattern' in schema and isinstance(value, str) and not re.search(schema['pattern'], value):
        yield f'{at} has another form'
    if 'minimum' in schema and isinstance(value, (int, float)) and value < schema['minimum']:
        yield f'{at} is too small'
    if isinstance(value, dict):
        for key in schema.get('required', []):
            if key not in value:
                yield f'{at}.{key} is missing'
        for key, inner in value.items():
            known = schema.get('properties', {}).get(key, schema.get('additionalProperties', True))
            if known is False:
                yield f'{at}.{key} is unknown'
            elif known is not True:
                yield from invalid(inner, known, root, f'{at}.{key}')
    if isinstance(value, list) and 'items' in schema:
        for i, inner in enumerate(value):
            yield from invalid(inner, schema['items'], root, f'{at}[{i}]')


# ---- all runs ----

def rank(values, p):
    """Nearest rank, as in hachimi-split-metrics.py."""
    values = sorted(values)
    return values[math.ceil(len(values) * p) - 1] if values else None


def spread(values):
    values = [value for value in values if value is not None]
    return dict(n=len(values), p50=rank(values, .5), p95=rank(values, .95), p99=rank(values, .99), max=max(values, default=None))


def interval(lost, total, z=1.96):
    """Wilson, 95 %."""
    if not total:
        return 0, 1
    share, d = lost / total, 1 + z * z / total
    middle, half = share + z * z / (2 * total), z * math.sqrt(share * (1 - share) / total + z * z / (4 * total * total))
    return max(0, (middle - half) / d), min(1, (middle + half) / d)


def verdict(low, high, limit):
    return 'PASS' if high <= limit else 'FAIL' if low > limit else 'INCONCLUSIVE'


def resampled(groups, statistic, seed=1, times=400):
    """A 95 % interval of a statistic of several groups of runs: whole runs are
    drawn again, since what is in one run is not independent."""
    rng, found = random.Random(seed), []
    for _ in range(times):
        found.append(statistic(*[[rng.choice(group) for _ in group] for group in groups]))
    return rank(found, .025), rank(found, .975)


def pooled(runs, direction):
    return [delay for one in runs for delay in one['udp'][direction]['delay_us']]


FEWEST = 3  # runs on each side, for a verdict


def acceptance(groups):
    """What protocol/NOTES.md asks for, where the runs at hand can tell."""
    rows = []

    def add(where, name, result, detail, *runs):
        rows.append(dict(where=where, name=name, result=result, detail=detail, runs=[one['run'] for group in runs for one in group]))

    for (layout, scenario, loss, variant), runs in groups.items():
        if variant != 'full':
            continue
        runs = [one for one in runs if one['result'] == 'PASS']
        other = [one for one in groups.get((layout, scenario, loss, 'no-fec'), []) if one['result'] == 'PASS']
        enough = min(len(runs), len(other)) >= FEWEST
        for direction in LEGS:
            where = f'{layout} {scenario} loss={loss:g}% {direction}'
            if scenario == 'udp' and loss == 3:
                lost, total = (sum(one['udp'][direction][key] for one in runs) for key in ('lost', 'sent'))
                low, high = interval(lost, total)
                result = verdict(low, high, .005) if len(runs) >= FEWEST else 'INCONCLUSIVE'
                add(where, 'final UDP loss below 0.5 %', result, f'{lost} of {total}; 95 % interval {100 * low:.2f} to {100 * high:.2f} %', runs)
                if not other:
                    add(where, 'UDP p99 at most 10 ms above no FEC', 'NOT RUN', 'no runs of no-fec', runs)
                    continue

                def worse(a, b):
                    return (rank(pooled(a, direction), .99) - rank(pooled(b, direction), .99)) / 1000
                low, high = resampled((runs, other), worse) if runs else (-math.inf, math.inf)
                add(where, 'UDP p99 at most 10 ms above no FEC', verdict(low, high, 10) if enough else 'INCONCLUSIVE',
                    f'{worse(runs, other):+.1f} ms; 95 % interval {low:+.1f} to {high:+.1f}' if runs else 'no good run', runs, other)
            if scenario == '1m' and loss == 0 and runs and other:
                def more(a, b):
                    used = [sum(carried(one, direction) for one in group) / len(group) for group in (a, b)]
                    return 100 * (used[0] / used[1] - 1)
                low, high = resampled((runs, other), more)
                add(where, 'at most 10 % more traffic on a clean link', verdict(low, high, 10) if enough else 'INCONCLUSIVE',
                    f'{more(runs, other):+.1f} %; 95 % interval {low:+.1f} to {high:+.1f}', runs, other)
    return rows


def carried(one, direction):
    leg, way = CARRIES[direction]
    return sum(phase['client_ip'][f'{leg}.{way}']['ip_bytes'] for phase in one['phases'] if phase['direction'] == direction)


def grouped(runs):
    groups = collections.defaultdict(list)
    for one in runs:
        groups[f'{one["exit"]}-{one["modes"]}-v{one["family"]}', one['scenario'], one['link']['client_link_loss_percent'], one['variant']].append(one)
    return dict(sorted(groups.items()))


def summary(runs):
    """Numbers of the runs that passed; how many did not stands next to them."""
    groups, rows = grouped(runs), []
    for (layout, scenario, loss, variant), members in groups.items():
        good = [one for one in members if one['result'] == 'PASS']
        row = dict(layout=layout, scenario=scenario, loss_percent=loss, variant=variant,
                   results=dict(collections.Counter(one['result'] for one in members)), runs=[one['run'] for one in members])
        if good:
            row['connect_ms'] = {leg: spread(ms(sum(times[leg].get(part, 0) for part in ('quic', 'auth')))
                                             for one in good for times in one['connect'].values() if leg in times) for leg in LEGS}
            row['peak_rss_kib'] = {name: max(one['processes'][name]['peak_rss_kib'] for one in good if name in one['processes'])
                                   for name in sorted({name for one in good for name in one['processes']})}
            row['cpu_ms'] = {name: round(sum(one['processes'][name]['cpu_ms'] for one in good if name in one['processes']) / len(good))
                             for name in row['peak_rss_kib']}
            for direction, (leg, way) in CARRIES.items():
                out = row[direction] = {}
                moved = [one for run_ in good for one in run_.get('transfers', []) if one['direction'] == direction]
                if moved:
                    out |= {key: spread(one[key] for one in moved) for key in ('first_byte_ms', 'complete_ms', 'goodput_mbit', 'stall_ms')}
                if all(one.get('udp') for one in good):
                    lost, total = (sum(one['udp'][direction][key] for one in good) for key in ('lost', 'sent'))
                    out |= dict(udp_lost=lost, udp_sent=total, udp_delay_us=spread(pooled(good, direction)),
                                udp_longest_gap_ms=max(one['udp'][direction]['longest_gap_ms'] for one in good))
                per = [one['layers'][direction] for one in good]
                out['layers'] = {key: sum(layer[key] for layer in per) if all(layer[key] is not None for layer in per) else None
                                 for key in ('business_bytes', 'quic_bytes', 'outer_ip_bytes', 'other_way_ip_bytes')}
                repairs = [layer['meow_kib']['repair'] for layer in per]
                out['layers']['meow_repair_kib'] = sum(repairs) if None not in repairs else None
        rows.append(row)
    return dict(schema=1, groups=rows, acceptance=acceptance(groups))


def show(result):
    def number(value, form='.0f'):
        return '-' if value is None else format(value, form)
    print(f'\n{"layout":9} {"scenario":13} {"loss":>4} {"variant":8} {"ok":>5}  way   first p50/p95  complete p50/p95  Mbit/s  stall   UDP lost      p50/p99 ms  IP/data')
    for row in result['groups']:
        head = f'{row["layout"]:9} {row["scenario"]:13} {row["loss_percent"]:>4g} {row["variant"]:8} {row["results"].get("PASS", 0):>2}/{len(row["runs"]):<2}'
        for direction in LEGS:
            out = row.get(direction)
            if not out:
                print(head, '', row['results'])
                break
            line = f'{head}  {direction:4}'
            first, complete = out.get('first_byte_ms') or {}, out.get('complete_ms') or {}
            line += f'  {number(first.get("p50")):>6}/{number(first.get("p95")):<6}  {number(complete.get("p50")):>7}/{number(complete.get("p95")):<8}'
            line += f'  {number((out.get("goodput_mbit") or {}).get("p50"), ".1f"):>6}  {number((out.get("stall_ms") or {}).get("max")):>5}'
            delay = out.get('udp_delay_us') or {}
            lost = f'{out["udp_lost"]}/{out["udp_sent"]}' if 'udp_sent' in out else '-'
            line += f'  {lost:>9}  {number(delay.get("p50") and delay["p50"] / 1000, ".1f"):>7}/{number(delay.get("p99") and delay["p99"] / 1000, ".1f"):<6}'
            layer = out['layers']
            line += f'  {number(layer["outer_ip_bytes"] / layer["business_bytes"] if layer["outer_ip_bytes"] and layer["business_bytes"] else None, ".2f"):>6}'
            print(line)
    controls = collections.Counter((row['name'], row['detail']) for row in result['acceptance'] if row['result'] == 'NOT RUN')
    for (name, detail), count in controls.items():
        print(f'{"NOT RUN":12} {name}: {detail} ({count} cases)')
    for row in result['acceptance']:
        if row['result'] == 'NOT RUN':
            continue
        print(f'{row["result"]:12} {row["where"]}: {row["name"]}: {row["detail"]}')
    for row in result.get('not_run', []):
        print(f'{"NOT RUN":12} {row["what"]}: {row["reason"]}')


def collected(directory):
    runs = []
    for path in sorted(Path(directory).glob('*/run.json')):
        one = json.loads(path.read_text())
        errors = list(invalid(one, json.loads(SCHEMA.read_text())))
        if errors:
            raise SystemExit(f'{path} does not fit the schema: {errors[:3]}')
        runs.append(one)
    return sorted(runs, key=lambda one: (one['set'], one['order']))


def plan(options):
    """The runs in their random order, and what is left out."""
    jobs, out = [], collections.Counter()
    for family, origin, modes, scenario, variant in itertools.product(options.family, options.exit, options.modes, options.scenario, options.variant):
        for loss in options.udp_loss if scenario == 'udp' else options.loss:
            job = dict(family=family, exit=origin, modes=modes, scenario=scenario, variant=variant, loss=loss)
            reason = excluded(job, options.mimic)
            if reason:
                out[f'{origin}-{modes}-v{family} {scenario} {variant}', *reason] += 1
            else:
                jobs += [dict(job) for _ in range(options.repeat)]
    random.Random(options.seed).shuffle(jobs)
    return jobs, [dict(what=what, kind=kind, reason=reason) for what, kind, reason in out]


def outcome(results, limits, left_out, complete, accept):
    """(exit code, what was asked for and could not run)"""
    missing = [row for row in left_out if row['kind'] == MISSING]
    bad = {'FAIL', 'INCONCLUSIVE', 'NOT RUN'} if complete else {'FAIL'}
    return int(bool(bad & set(results)) or complete and bool(missing or not results) or accept and 'FAIL' in limits), missing


def measure_all(options):
    jobs, left_out = plan(options)
    left_out.append(dict(what='other protocols and their clients', kind=OUTSIDE, reason='no client is given; this tool measures hachimi only'))
    output = Path(options.output)
    output.mkdir(0o700)
    options.environment, batch = environment(options), secrets.token_hex(4)
    passed = ['--binary', options.binary, '--rate', options.rate, '--jobs', options.jobs, '--udp-seconds', options.udp_seconds,
              *(['--mimic', options.mimic] if options.mimic else []), '--environment', json.dumps(options.environment)]
    print(f'set {batch}, seed {options.seed}: {len(jobs)} runs, {options.jobs} at once', flush=True)

    def one(pair):
        order, job = pair
        job |= dict(run=secrets.token_hex(4), set=batch, seed=options.seed, order=order)
        directory, work = output / job['run'], output / f'.{job["run"]}'
        directory.mkdir(0o700)
        work.mkdir(0o700)
        code = None
        try:
            with contextlib.suppress(sp.TimeoutExpired):
                code = net_lab.isolated(__file__, work, *passed, '--job', json.dumps(job), '--output', directory, timeout=MOST_SECONDS + 15)
        finally:
            shutil.rmtree(work, ignore_errors=True)  # configurations, keys and whole logs
        path = directory / 'run.json'
        if not path.exists():
            (directory / 'packets.csv').unlink(missing_ok=True)
            result, reason = 'FAIL', 'the lab did not end in time' if code is None else f'the lab ended with {code}'
            if code in (130, -2, -9):  # by a signal: see labs()
                result, reason = 'NOT RUN', 'interrupted'
            save(path, header(options, job) | dict(environment=options.environment, result=result, stage='lab', reason=reason), SCHEMA)
        record = json.loads(path.read_text())
        reason = f': {record["stage"] or ""} {record["reason"]}' if record['reason'] else ''
        print(f'{record["result"]:12} {record["run"]} {job["exit"]}-{job["modes"]}-v{job["family"]} {job["scenario"]} '
              f'loss={job["loss"]:g}% {job["variant"]}{reason}', flush=True)
        return record

    with net_lab.labs(options.jobs) as pool:
        runs = list(pool.map(one, enumerate(jobs)))
    result = summary(runs) | dict(set=batch, seed=options.seed, environment=options.environment, not_run=left_out)
    save(output / 'summary.json', result)
    show(result)
    if os.environ.get('GITHUB_ACTIONS'):  # can be read without a login
        for one in runs:
            if one['result'] != 'PASS':
                text = f'{one["run"]} {one["exit"]}-{one["modes"]}-v{one["family"]} {one["scenario"]}: {one["stage"]}: {one["reason"]}'
                print('::error title=split::' + text.replace('%', '%25').replace('\n', '%0A'))
    results, limits = ([row['result'] for row in rows] for rows in (runs, result['acceptance']))
    code, missing = outcome(results, limits, left_out, options.complete, options.accept)
    for row in missing if options.complete else ():
        print(f'asked for, but not run: {row["what"]}: {row["reason"]}')
        if os.environ.get('GITHUB_ACTIONS'):
            print(f'::error title=split not run::{row["what"]}: {row["reason"]}')

    def total(values):
        return ', '.join(f'{n} {value}' for value, n in collections.Counter(values).items()) or 'none'
    lines = [f'runs: {total(results)}', f'limits of protocol/NOTES.md, which {"count" if options.accept else "do not count"} for the exit code: {total(limits)}',
             f'not run: {total(row["kind"] for row in left_out)}']
    print('\n'.join(lines))
    net_lab.note('split-eval', *lines, *(f'missed: {row["where"]}: {row["name"]}: {row["detail"]}' for row in result['acceptance'] if row['result'] == 'FAIL'))
    return code


# ---- fixtures ----

def frame(source, to, ports, size=100, protocol=17, content=b'', fragment=0):
    body = struct.pack('!HH', *ports) + content
    if ':' in source:
        head = struct.pack('!IHBB', 6 << 28, size - 40, protocol, 64) + socket.inet_pton(socket.AF_INET6, source) + socket.inet_pton(socket.AF_INET6, to)
    else:
        head = struct.pack('!BBHHHBBH', 0x45, 0, size, 0, fragment, 64, protocol, 0) + socket.inet_aton(source) + socket.inet_aton(to)
    return (head + body).ljust(size, b'\0')


def refuses(what, action):
    try:
        action()
    except (ValueError, Failure):
        return
    raise AssertionError(f'accepted: {what}')


def self_test():
    a, b, me = ('192.0.2.1', 1001), ('2001:db8::2', 1002), '192.0.2.9'
    roles = {a: 'up', b: 'down'}
    tally = Tally(roles)
    tally.add(5, frame(me, a[0], (7, a[1]), 120, content=b'1'))
    tally.add(3, frame(me, a[0], (7, a[1]), 130, content=b'2'))  # late
    tally.add(9, frame(me, a[0], (7, a[1]), 120, content=b'1'))  # the same again
    tally.add(10, frame(b[0], '2001:db8::9', (b[1], 7), 90, protocol=6))
    tally.add(11, frame(me, a[0], (7, 99)))
    tally.add(12, frame(me, a[0], (7, a[1]), fragment=0x2000))
    tally.add(13, frame(me, a[0], (7, a[1]), 3000, content=b'3'))
    tally.add(14, frame(me, a[0], (7, a[1]), protocol=1))
    tally.add(15, frame(me, a[0], (7, a[1]))[:22])
    tally.add(16, b'\0\1')
    tally.add(17, b'')
    rows = list(tally.rows())
    assert rows == [(3, 'up', 'tx', 'udp', 130), (5, 'up', 'tx', 'udp', 120), (9, 'up', 'tx', 'udp', 120), (10, 'down', 'rx', 'tcp', 90),
                    (13, 'up', 'tx', 'udp', 3000)], rows
    assert tally.counts == dict(not_ip=2, other_protocol=1, unknown_role=1, fragments=1, truncated=1, oversize=1, duplicates=1, out_of_order=1,
                                over_limit=0), tally.counts
    small = Tally(roles, most=1)
    for n in range(3):
        small.add(n, frame(me, a[0], (7, a[1]), content=bytes([n])))
    assert small.counts['over_limit'] == 2 and len(small.times) == 1
    # What is written is what the offline tool reads.
    read = metrics.packets(Rows([dict(zip(FIELDS, map(str, row))) for row in rows]), dict(up='udp', down='tcp'))
    assert read['up.tx']['ip_bytes'] == 3370 and read['up.rx'] is None and read['down.rx']['transport_mismatch'] == 0

    good = dict.fromkeys(Tally.COUNTS, 0) | dict(packets=1000, dropped=0, unstamped=0, error=None, offload=[], clock_step_us=3, parser_packets=1004,
                                                    machine_stalled_percent=0.4, machine_longest_stall_ms=31.0)
    assert problems(good) == [] and problems(good | dict(out_of_order=3, other_protocol=2, not_ip=1)) == []
    for bad in (dict(dropped=1), dict(oversize=1), dict(unknown_role=2), dict(clock_step_us=-9000), dict(parser_packets=900), dict(offload=['gro']),
                dict(machine_stalled_percent=30)):
        assert len(problems(good | bad)) == 1, bad

    total, outer = parsed('''1.0 IP 192.0.2.9.7 > 192.0.2.1.1001: UDP, length 90
1.1 IP6 2001:db8::9.7 > 2001:db8::2.1002: Flags [S], seq 9, win 1, length 0
1.2 IP6 2001:db8::2.1002 > 2001:db8::9.7: Flags [S.], seq 5, ack 10, win 1, length 0
1.3 IP6 2001:db8::9.7 > 2001:db8::2.1002: Flags [.], ack 1, win 1, length 0
1.4 IP6 2001:db8::9.7 > 2001:db8::2.1002: Flags [P.], seq 1:91, ack 1, win 1, length 90
1.5 IP6 2001:db8::9.7 > 2001:db8::2.1002: Flags [P.], seq 1:91, ack 1, win 1, length 90
1.6 IP6 2001:db8::2.1002 > 2001:db8::9.7: Flags [R], seq 6, win 0, length 0''', roles)
    assert total == 7 and outer['up'] == dict(udp=1, tcp=0, syn=0, syn_ack=0, reset=0, fin=0, repeated_segments=0, handshake=None), outer
    assert outer['down'] == dict(udp=0, tcp=6, syn=1, syn_ack=1, reset=1, fin=0, repeated_segments=1, handshake=True), outer
    assert parsed('1 IP 192.0.2.9.7 > 192.0.2.1.1001: Flags [S], seq 9, win 1, length 0', roles)[1]['up']['handshake'] is False

    log = '''INFO outbound/hachimi[pair]: event: open c=ab123456 role=up local=192.0.2.9:7 peer=192.0.2.1:1001 quic=0.03s auth=0.01s port=1/2
INFO outbound/hachimi[pair]: event: open c=ab123456 role=down local=[2001:db8::9]:8 peer=[2001:db8::2]:1002 outer=0.01s quic=0.04s auth=0.01s
INFO outbound/hachimi[pair]: outbound connection to secret.example:443
INFO outbound/hachimi[pair]: trace: c=ab123456 role=up win=5.0 sent=40 recv=30 tx_kib=100/20/0 rtt=3
WARN outbound/hachimi[pair]: path selection: switched to #2 192.0.2.9:77: 20ms c=ab123456 role=up
INFO outbound/hachimi[pair]: event: close c=ab123456 role=up by=local life=1.0s sent=130000 received=9000 reason="to secret.example"
INFO outbound/hachimi[pair]: event: close c=ab123456 role=down by=local life=1.0s sent=700 received=120000 reason="x"'''
    clean = redacted(log)
    assert clean.count('\n') == 6 and not re.search(r'192\.0|2001:|example', clean), clean
    assert metrics.logs(clean.splitlines()) == metrics.logs(log.splitlines())
    assert connections(log) == {'1': dict(up=dict(quic=.03, auth=.01), down=dict(outer=.01, quic=.04, auth=.01))}
    packets = metrics.packets(Rows([dict(zip(FIELDS, row)) for row in (('0', 'up', 'tx', 'udp', '1400'), ('1', 'up', 'rx', 'udp', '60'))]), dict(up='udp', down='udp'))
    layer = layers(dict(up=1000, down=2000), log, metrics.logs(log.splitlines()), packets)
    assert layer['up']['quic_minus_business'] == 129000 and layer['up']['outer_ip_minus_quic'] == 1400 - 130000 and layer['up']['other_way_ip_bytes'] == 60
    assert layer['up']['meow_kib'] == dict(source=100, repair=20, other=0)
    assert layer['down']['outer_ip_bytes'] is None and layer['down']['outer_ip_minus_quic'] is None and layer['down']['meow_kib']['repair'] is None
    # A connection that did not end in the log: no total, rather than a part of it.
    assert layers(dict(up=1, down=1), log.replace('role=up by', 'role=x by'), {}, packets)['up']['quic_bytes'] is None

    assert rank([3, 1, 2], .5) == 2 and rank([], .5) is None and spread([None, 4])['n'] == 1
    # Something happens at 5 s. Packet 1 was sent before and comes after it.
    late = after(5, {1: 4, 2: 6}, {1: 7, 2: 8}, {1: 9})
    assert late == dict(sent=1, watched_ms=1000, up=dict(arrived=1, of_the_last_second=1, first_ms=3000), down=dict(arrived=0, of_the_last_second=0, first_ms=None))
    sent = {n: n / 50 for n in range(12 * 50)}

    def came(until, since=5, seconds=12):
        """Echoed: what was sent before 4 s, or from since until until."""
        load = {n: t for n, t in sent.items() if t < seconds}
        times = {n: t + .01 for n, t in load.items() if t < 4 or since <= t < until}
        return load, times
    for what, (load, up), down, want in (
            ('all passes again', came(12), came(12)[1], 'PASS'),
            ('only the first half came', came(0), came(0)[1], 'FAIL'),
            ('nothing comes back', came(12), came(0)[1], 'FAIL'),
            ('it stops again', came(7), came(7)[1], 'FAIL'),
            ('the load ends with the event', came(5, seconds=5), came(5, seconds=5)[1], 'INCONCLUSIVE'),
            ('the load ends before one can tell', came(12, seconds=7), came(12, seconds=7)[1], 'INCONCLUSIVE')):
        assert judged(after(5, load, up, down))[0] == want, what
    assert [verdict(*interval(lost, 10000), .005) for lost in (10, 50, 100)] == ['PASS', 'INCONCLUSIVE', 'FAIL']
    assert verdict(*interval(0, 0), .005) == 'INCONCLUSIVE'

    example = json.loads((HERE / 'hachimi-split-eval.example.json').read_text())
    schema = json.loads(SCHEMA.read_text())
    assert not list(invalid(example, schema)), list(invalid(example, schema))[:5]
    for key, value in (('result', 'GOOD'), ('run', 'me@example'), ('password', 'x'), ('seed', True), ('stage', 5)):
        assert list(invalid(example | {key: value}, schema)), key
    assert list(invalid({key: value for key, value in example.items() if key != 'link'}, schema))
    assert not re.search(r'10\.77\.|fd77|/root|/home|password|\.test', json.dumps(example))

    def udp(number, variant, lost, slower=0, result='PASS'):
        way = dict(sent=2000, lost=lost, delay_us=[10000 + slower + i for i in range(100)], longest_gap_ms=20.0)
        return example | dict(run=f'{number:08x}', scenario='udp', variant=variant, result=result, link=example['link'] | dict(client_link_loss_percent=3),
                              udp=dict(up=way, down=way, sender_late_ms=1.0), transfers=[])
    plain = [udp(n, 'no-fec', 60) for n in range(4)]
    for full, want in (([udp(10 + n, 'full', 2) for n in range(4)], ['PASS', 'PASS']),
                       ([udp(10 + n, 'full', 40, 50000) for n in range(4)], ['FAIL', 'FAIL']),
                       ([udp(10 + n, 'full', 2) for n in range(2)], ['INCONCLUSIVE', 'INCONCLUSIVE'])):
        rows = [row for row in summary(full + plain)['acceptance'] if row['where'].endswith(' up')]
        assert [row['result'] for row in rows] == want, rows
        assert set(rows[1]['runs']) == {one['run'] for one in full + plain}
    alone = summary([udp(n, 'full', 2) for n in range(4)])
    assert [row['result'] for row in alone['acceptance'] if row['where'].endswith(' up')] == ['PASS', 'NOT RUN']
    flawed = summary([udp(1, 'full', 2), udp(2, 'full', 900, result='INCONCLUSIVE'), udp(3, 'full', 900, result='FAIL')])['groups'][0]
    assert flawed['results'] == dict(PASS=1, INCONCLUSIVE=1, FAIL=1) and flawed['up']['udp_lost'] == 2 and len(flawed['runs']) == 3

    parser = arguments()
    options = parser.parse_args(['--modes', 'HH', 'HM', '--repeat', '2', '--seed', '7'])
    jobs, left_out = plan(options)
    assert jobs == plan(options)[0] and len(jobs) == 3 * (4 + 2) * 2 and all(job['modes'] == 'HH' for job in jobs) and len(left_out) == 3 * 5
    assert jobs != plan(parser.parse_args(['--modes', 'HH', 'HM', '--repeat', '2', '--seed', '8']))[0]
    for result in (['--modes', 'MM'], ['--modes', 'HH', 'MM']):  # without Mimic
        jobs, left_out = plan(parser.parse_args(result))
        fine = ['PASS'] * len(jobs)
        assert outcome(fine, [], left_out, False, False)[0] == 0 and outcome(fine, [], left_out, True, False)[0] == 1
        assert len(outcome(fine, [], left_out, True, False)[1]) == 3 * 5
    other = [dict(what='other', kind=OUTSIDE, reason=''), dict(what='M', kind=NEVER, reason='')]
    for results, limits, complete, accept, want in (
            (['PASS'], [], True, False, 0), ([], [], True, False, 1), (['PASS', 'INCONCLUSIVE'], [], True, False, 1), (['PASS', 'INCONCLUSIVE'], [], False, False, 0),
            (['FAIL'], [], False, False, 1), (['PASS'], ['FAIL'], True, False, 0), (['PASS'], ['FAIL'], False, True, 1)):
        assert outcome(results, limits, other, complete, accept)[0] == want, (results, limits, complete, accept)
    for wrong in (['--repeat', '0'], ['--jobs', '0'], ['--jobs', '-1'], ['--udp-seconds', '0'], ['--udp-seconds', '61'], ['--rate', '0'], ['--rate', 'nan'],
                  ['--loss', '100'], ['--loss', '-1'], ['--udp-loss', '3', 'nan']):
        with contextlib.redirect_stderr(io.StringIO()):
            try:
                parser.parse_args(wrong)
            except SystemExit:
                continue
        raise AssertionError(f'accepted: {wrong}')
    job = dict(modes='MH', scenario='migrate-up', variant='full')
    assert excluded(job, 'mimic') and not excluded(job | dict(scenario='migrate-down'), 'mimic') and excluded(job | dict(modes='HH', variant='neither'), None)
    refuses('another header', lambda: metrics.packets(csv.DictReader(['t_us,leg']), dict(up='udp', down='udp')))
    print('PASS')
    return 0


def udp_seconds(text):
    value = net_lab.at_least_one(text)
    if value > 60:
        raise argparse.ArgumentTypeError('at most 60')
    return value


def above_zero(text):
    value = float(text)
    if not 0 < value < math.inf:
        raise argparse.ArgumentTypeError(f'{text} is not above 0')
    return value


def arguments():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     epilog='scenarios:\n' + '\n'.join(f'  {name:13} {what[1]}' for name, what in SCENARIOS.items()))
    parser.add_argument('--self-test', action='store_true')
    parser.add_argument('--summarize', metavar='DIRECTORY')
    parser.add_argument('--binary', type=os.path.abspath)
    parser.add_argument('--output', type=os.path.abspath, help='a new directory')
    parser.add_argument('--exit', nargs='+', choices=list('ABC'), default=list('ABC'))
    parser.add_argument('--modes', nargs='+', choices=('HH', 'HM', 'MH', 'MM'), default=['HH', 'HM', 'MH', 'MM'])
    parser.add_argument('--family', nargs='+', type=int, choices=(4, 6), default=[4])
    parser.add_argument('--scenario', nargs='+', choices=list(SCENARIOS), default=list(SMALL))
    parser.add_argument('--variant', nargs='+', choices=list(VARIANTS), default=['full'])
    parser.add_argument('--loss', nargs='+', type=net_lab.percent_lost, default=[1], help='percent on the client\'s link, each way')
    parser.add_argument('--udp-loss', nargs='+', type=net_lab.percent_lost, default=[3, 10], help='the same, for the scenario udp')
    parser.add_argument('--udp-seconds', type=udp_seconds, default=20)
    parser.add_argument('--rate', type=above_zero, default=50, help='Mbit/s of each link, each way')
    parser.add_argument('--repeat', type=net_lab.at_least_one, default=1)
    parser.add_argument('--jobs', type=net_lab.at_least_one, default=1, help='runs at once; they slow each other down')
    parser.add_argument('--seed', type=int, default=1)
    parser.add_argument('--mimic', help='path of the original Mimic, for the modes with M')
    parser.add_argument('--accept', action='store_true', help='a missed limit of protocol/NOTES.md is a failure too')
    parser.add_argument('--complete', action='store_true', help='a run that is not PASS is a failure too, and so is what was asked for and could not run')
    for hidden in ('--work', '--job', '--environment'):
        parser.add_argument(hidden, help=argparse.SUPPRESS)
    return parser


def main():
    parser = arguments()
    options = parser.parse_args()
    if options.self_test:
        return self_test()
    if options.summarize:
        show(summary(collected(options.summarize)))
        return 0
    if not options.binary or not options.output:
        parser.error('needs --binary and --output')
    if options.work:
        options.environment = json.loads(options.environment)
        return inside(options)
    if os.geteuid():
        raise SystemExit('needs root: it makes network namespaces')
    return measure_all(options)


if __name__ == '__main__':
    os.umask(0o077)
    sys.exit(main())
