"""Isolated Linux tunnel lab. Run with python3 -I and a compiled Go test binary.

Each namespace has two nested TUN-over-UDP links. The only physical link
is a private veth pair; there is no route to the host or Internet. Capture
only lengths, timestamps and test ports at the two outer veth egresses.
"""
import argparse
import fcntl
import heapq
import os
from pathlib import Path
import re
import select
import socket
import struct
import subprocess as sp
import sys
import tempfile
import time


def ip(*args):
    sp.run(['ip', *args], check=True)


def tunnels(side, mtu):
    edge = f'edge{side}'
    if side not in (1, 2) or {n for _, n in socket.if_nameindex()} != {'lo', edge}:
        raise RuntimeError('relay requires a private lab namespace')
    ip('link', 'set', 'lo', 'up')
    ip('link', 'set', edge, 'up', 'mtu', str(mtu))
    ip('addr', 'add', f'198.18.0.{side}/30', 'dev', edge)
    links = {}
    for level in (0, 1):
        name = f'lab{level}'
        fd = os.open('/dev/net/tun', os.O_RDWR | os.O_NONBLOCK)
        # TUNSETIFF, IFF_TUN | IFF_NO_PI
        fcntl.ioctl(fd, 0x400454ca, struct.pack('16sH', name.encode(), 0x1001))
        ip('link', 'set', name, 'up', 'mtu', str(mtu - 28 * (1 + level)))
        prefix = '192.0.2' if level else '198.18.1'
        ip('addr', 'add', f'{prefix}.{side}/30', 'dev', name)
        if level:
            ip('-6', 'addr', 'add', f'2001:db8:1::{side}/64', 'dev', name, 'nodad')
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        sock.bind((f'198.18.{level}.{side}', 24000 + level))
        sock.connect((f'198.18.{level}.{3-side}', 24000 + level))
        sock.setblocking(False)
        links[fd], links[sock] = sock, fd
    return links


def capture(cap, side, log):
    frame, addr = cap.recvfrom(65535)
    # Only this lab's unfragmented, nested IPv4/UDP packets, no IP options.
    if addr[2] != socket.PACKET_OUTGOING or len(frame) < 98:
        return
    for offset, port in ((14, 24000), (42, 24001)):
        if (frame[offset] != 0x45 or frame[offset+9] != 17 or
                int.from_bytes(frame[offset+6:offset+8], 'big') & 0x3fff or
                int.from_bytes(frame[offset+22:offset+24], 'big') != port):
            return
    data = frame[70:]
    header = 20 if data[0] == 0x45 else 40
    if len(data) < header + 8 or data[9 if header == 20 else 6] != 17:
        return
    ports = struct.unpack_from('!HH', data, header)
    port = ports[1 if side == 1 else 0]
    print(time.time_ns(), port, len(data)-header-8, len(data), len(frame)-14, file=log)


def relay(side, mtu, rate, directory):
    links = tunnels(side, mtu)
    cap = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
    cap.bind((f'edge{side}', 0))
    log = open(directory / f'edge{side}', 'x', buffering=1)
    pending = []
    next_free = 0
    print('ready', flush=True)
    while True:
        now = time.monotonic()
        while pending and pending[0][0] <= now:
            _, out, packet = heapq.heappop(pending)
            out.send(packet)
        delay = max(0, pending[0][0]-now) if pending else None
        for src in select.select([cap, *links], [], [], delay)[0]:
            if src is cap:
                capture(cap, side, log)
                continue
            out = links[src]
            if isinstance(out, int):
                os.write(out, src.recv(65535))
                continue
            packet = os.read(src, 65535)
            if out.getsockname()[1] != 24000:
                out.send(packet)
                continue
            # User-space FIFO, 8 ms each way, drop at 65 ms of queued data.
            now = time.monotonic()
            duration = (len(packet)+28)*8 / ((rate if side == 1 else 60)*1e6)
            finish = max(now, next_free) + duration
            if finish - now < .065:
                next_free = finish
                heapq.heappush(pending, (finish + .008, out, packet))


def report(text, directory, mtu):
    counts = re.findall(r':(23\d+) mode=(\w+) auth=(\d+)/3', text)
    if len(counts) != 8:
        raise RuntimeError('missing authentication results')
    for port, mode, count in counts:
        # The fixed-size non-parrot control is expected to fail below its floor.
        need = 1392 + 56 + (48 if int(port) >= 23010 else 28)
        if count != '3' and not (mode == 'meow' and mtu < need):
            raise RuntimeError(f'authentication failed on {port}')
    intervals = re.findall(r':(23\d+) mode=\w+ goodput=.*? interval=(\d+)/(\d+)', text)
    if len(intervals) != sum(n != '0' for _, _, n in counts):
        raise RuntimeError('missing transfer measurements')
    for side in (1, 2):
        with open(directory / f'edge{side}') as f:
            rows = [list(map(int, line.split())) for line in f]
        for port, start, end in intervals:
            packets = [p for p in rows if int(start) <= p[0] <= int(end) and p[1] == int(port)]
            if not packets:
                raise RuntimeError(f'no capture for {port}')
            udp, inner, outer = [sum(p[i] for p in packets) for i in (2, 3, 4)]
            if outer-inner != 56*len(packets) or max(p[4] for p in packets) > mtu:
                raise RuntimeError('unexpected encapsulation or size')
            scale = 8000 / (int(end)-int(start))
            print(port, 'up' if side == 1 else 'down', f'UDP={udp} B packets={len(packets)}',
                  f'inner={inner*scale:.3f} outer={outer*scale:.3f} Mbit/s')


def run(binary, mtu, rate, directory):
    if {name for _, name in socket.if_nameindex()} != {'lo'}:
        raise RuntimeError('expected an empty network namespace')
    children = []
    try:
        ns = sp.Popen(['unshare', '-n', 'sh', '-c', 'echo ready; exec sleep 160'],
                      stdout=sp.PIPE, text=True)
        children.append(ns)
        if ns.stdout.readline().strip() != 'ready':
            raise RuntimeError('could not isolate server namespace')
        ip('link', 'add', 'name', 'edge1', 'type', 'veth', 'peer', 'name', 'edge2', 'netns', str(ns.pid))
        enter = ['nsenter', '-t', str(ns.pid), '-n']
        for side, prefix in ((1, []), (2, enter)):
            proc = sp.Popen(prefix + [sys.executable, '-I', __file__, '_relay', str(side),
                                      str(mtu), str(rate), str(directory)], stdout=sp.PIPE, text=True)
            children.append(proc)
            if proc.stdout.readline().strip() != 'ready':
                raise RuntimeError('tunnel setup failed')
        # Compare like for like. PacketCodec already disables GSO in the two
        # framed modes. TUN can reject UDP_SEGMENT for plain QUIC, triggering
        # a race in the pinned library's GSO error path. Keep a reproducer.
        env = dict(os.environ)
        env.setdefault('QUIC_GO_DISABLE_GSO', '1')
        print('lab QUIC_GO_DISABLE_GSO=' + env['QUIC_GO_DISABLE_GSO'], flush=True)
        cmd = [binary, '-test.run=^TestTunnelLab$', '-test.v', '-test.timeout=130s']
        server = sp.Popen(enter+cmd, env=dict(env, HACHIMI_ISOLATED_LAB='server'),
                          stdin=sp.PIPE, stdout=sp.PIPE, text=True)
        children.append(server)
        for line in server.stdout:
            if 'lab ready' in line:
                break
        else:
            raise RuntimeError('test server did not start')
        client = sp.run(cmd, env=dict(env, HACHIMI_ISOLATED_LAB='client'), timeout=132,
                        text=True, stdout=sp.PIPE, stderr=sp.STDOUT)
        print(client.stdout, flush=True)
        client.check_returncode()
        server.communicate(input='x', timeout=5)
        if server.returncode or any(p.poll() is not None for p in children[:-1]):
            raise RuntimeError('lab process failed')
        report(client.stdout, directory, mtu)
    finally:
        for p in reversed(children):
            p.terminate()
            p.wait()


if __name__ == '__main__':
    if sys.argv[1:2] == ['_relay']:
        relay(int(sys.argv[2]), int(sys.argv[3]), float(sys.argv[4]), Path(sys.argv[5]))
    elif sys.argv[1:2] == ['_lab']:
        with tempfile.TemporaryDirectory() as tmp:
            run(sys.argv[2], int(sys.argv[3]), float(sys.argv[4]), Path(tmp))
    else:
        parser = argparse.ArgumentParser(description=__doc__)
        parser.add_argument('binary', type=Path)
        parser.add_argument('--mtu', type=int, choices=(1410, 1500), default=1410)
        parser.add_argument('--up', type=int, choices=(4, 8), default=8)
        args = parser.parse_args()
        os.execvp('unshare', ['unshare', '-Urn', sys.executable, '-I', __file__, '_lab',
                              str(args.binary.resolve(strict=True)), str(args.mtu), str(args.up)])
