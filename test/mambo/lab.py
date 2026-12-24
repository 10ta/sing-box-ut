"""Three network namespaces for the tests: client -- router -- server.

Nothing leaves them: they have no route to the host or the Internet. The
router can capture and delay. The server runs the original Mimic.
"""
import os
import random
import shutil
import signal
import socket
import struct
import subprocess as sp
import tempfile
import threading
import time

C, R, S = (f'mambo{os.getpid()}{side}' for side in 'crs')
CLIENT = {4: '10.77.1.2', 6: 'fd77:1::2'}
SERVER = {4: '10.77.2.2', 6: 'fd77:2::2'}
PORT = 27029
SO_RCVBUFFORCE = 33  # not in the socket module


class Failure(Exception):
    pass


def check(condition, message):
    if not condition:
        raise Failure(message)


def run(*args, ns=None, **options):
    prefix = ['ip', 'netns', 'exec', ns] if ns else []
    options.setdefault('check', True)
    return sp.run([*prefix, *map(str, args)], text=True, stdout=sp.PIPE, stderr=sp.STDOUT, **options).stdout


def wait(what, condition, timeout=10):
    deadline = time.monotonic() + timeout
    while True:
        value = condition()
        if value:
            return value
        if time.monotonic() > deadline:
            raise Failure(f'not within {timeout} s: {what}')
        time.sleep(0.05)


def host(family, addr, port):
    return f'{addr}:{port}' if family == 4 else f'[{addr}]:{port}'


class enter:
    """Run a block of this thread inside a namespace: sockets opened there stay there."""

    def __init__(self, ns):
        self.ns = ns

    def __enter__(self):
        self.old = os.open('/proc/thread-self/ns/net', os.O_RDONLY)
        fd = os.open(f'/run/netns/{self.ns}', os.O_RDONLY)
        os.setns(fd, os.CLONE_NEWNET)
        os.close(fd)

    def __exit__(self, *_):
        os.setns(self.old, os.CLONE_NEWNET)
        os.close(self.old)


class Process:
    def __init__(self, name, args, ns, directory, env=None):
        self.path = os.path.join(directory, f'{name}.log')
        self.name = name
        with open(self.path, 'ab') as log:
            self.offset = log.tell()
            self.process = sp.Popen(['ip', 'netns', 'exec', ns, *map(str, args)],
                                    stdout=log, stderr=sp.STDOUT, env={**os.environ, **(env or {})})

    def log(self):
        with open(self.path, errors='replace') as f:
            f.seek(self.offset)
            return f.read()

    def ready(self, text, timeout=15):
        def seen():
            check(self.process.poll() is None or text in self.log(), f'{self.name} ended:\n{self.log()}')
            return text in self.log()
        wait(f'{self.name}: "{text}"', seen, timeout)
        return self

    def stop(self, how=signal.SIGINT, timeout=15):
        if self.process.poll() is None:
            self.process.send_signal(how)
        try:
            self.process.wait(timeout)
        except sp.TimeoutExpired:
            self.process.kill()
            self.process.wait()
            raise Failure(f'{self.name} did not stop')
        return self.process.returncode


class Lab:
    def __init__(self, mimic, mtu=1500):
        self.mimic = mimic
        self.mtu = mtu
        self.dir = tempfile.mkdtemp(prefix='mambo-lab-')
        self.processes = []

    def __enter__(self):
        try:
            self.setup()
        except BaseException:
            self.__exit__()
            raise
        return self

    def setup(self):
        for ns in (C, R, S):
            run('ip', 'netns', 'add', ns)
            run('ip', 'link', 'set', 'lo', 'up', ns=ns)
        # Made here and then moved, so that no two have the same index: Mimic
        # names its lock file by it.
        for ns, near, far, net in ((C, 'mbc', 'mbrc', 1), (S, 'mbs', 'mbrs', 2)):
            run('ip', 'link', 'add', near, 'mtu', self.mtu, 'type', 'veth', 'peer', 'name', far, 'mtu', self.mtu)
            run('ip', 'link', 'set', near, 'netns', ns)
            run('ip', 'link', 'set', far, 'netns', R)
            for where, device, last in ((ns, near, 2), (R, far, 1)):
                run('ip', 'addr', 'add', f'10.77.{net}.{last}/24', 'dev', device, ns=where)
                run('ip', '-6', 'addr', 'add', f'fd77:{net}::{last}/64', 'dev', device, 'nodad', ns=where)
                run('ip', 'link', 'set', device, 'up', ns=where)
            # as in Mimic's own tests: without it captures show unfinished checksums
            run('ethtool', '-K', near, 'tx', 'off', ns=ns)
            run('ip', 'route', 'add', 'default', 'via', f'10.77.{net}.1', ns=ns)
            run('ip', '-6', 'route', 'add', 'default', 'via', f'fd77:{net}::1', ns=ns)
        run('sysctl', '-qw', 'net.ipv4.ip_forward=1', 'net.ipv6.conf.all.forwarding=1', ns=R)
        wait('the network', lambda: all(
            sp.run(['ip', 'netns', 'exec', C, 'ping', '-c1', '-W1', SERVER[f]], stdout=sp.DEVNULL).returncode == 0
            for f in (4, 6)))

    def __exit__(self, *_):
        for process in reversed(self.processes):
            try:
                process.stop()
            except Failure as error:
                print(error)
        for ns in (C, R, S):
            sp.run(['ip', 'netns', 'del', ns], stderr=sp.DEVNULL)
        shutil.rmtree(self.dir, ignore_errors=True)

    def start(self, name, args, ns, ready, env=None):
        process = Process(name, args, ns, self.dir, env)
        self.processes.append(process)
        return process.ready(ready)

    def original(self, side, *ports):
        """The original Mimic, on the server or, for comparison, on the client."""
        ns, device, origin = (S, 'mbs', 'local') if side == 'server' else (C, 'mbc', 'remote')
        filters = [f'-f{origin}={host(f, SERVER[f], port)}' for port in ports or (PORT,) for f in (4, 6)]
        return self.start(f'mimic-{side}', [self.mimic, 'run', '-v', '-x', 'skb', *filters, device], ns, 'successfully deployed')

    def dump(self):
        for name in sorted(os.listdir(self.dir)):
            if name.endswith('.log'):
                with open(os.path.join(self.dir, name), errors='replace') as f:
                    print(f'--- {name}', *f.read().splitlines()[-40:], sep='\n')


def numbered(n, size):
    return random.Random(n).randbytes(size)


class Echo:
    """A UDP server that returns each datagram reversed and notes its source.
    To "burst <n> <size>" it returns n numbered datagrams instead."""

    running = []

    def __init__(self, family, port=PORT):
        with enter(S):
            self.socket = socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6, socket.SOCK_DGRAM)
            self.socket.setsockopt(socket.SOL_SOCKET, SO_RCVBUFFORCE, 16 << 20)
            self.socket.bind((SERVER[family], port))
        self.running.append(self)
        self.sources = {}
        self.thread = threading.Thread(target=self.loop, daemon=True)
        self.thread.start()

    def loop(self):
        while True:
            try:
                data, source = self.socket.recvfrom(65535)
            except OSError:
                return
            if data == b'stop':
                return
            self.sources[source[:2]] = self.sources.get(source[:2], 0) + 1
            if data.startswith(b'burst '):
                count, size = map(int, data.split()[1:])
                for n in range(count):
                    self.socket.sendto(numbered(n, size), source)
            else:
                self.socket.sendto(data[::-1], source)

    def close(self):
        self.running.remove(self)
        with enter(S):
            s = socket.socket(self.socket.family, socket.SOCK_DGRAM)
            s.sendto(b'stop', self.socket.getsockname())
            s.close()
        self.thread.join(5)
        self.socket.close()


class Capture:
    """IP packets on the server's side of the router, both ways."""

    def __init__(self):
        with enter(R):
            self.socket = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(3))
            self.socket.setsockopt(socket.SOL_SOCKET, SO_RCVBUFFORCE, 64 << 20)
            self.socket.bind(('mbrs', 0))
        self.socket.settimeout(0.2)
        self.packets, self.running, self.until = [], True, float('inf')
        self.thread = threading.Thread(target=self.loop, daemon=True)
        self.thread.start()

    def loop(self):
        while True:
            try:
                self.packets.append(self.socket.recv(65535)[14:])
            except TimeoutError:
                if not self.running:
                    return
            if time.monotonic() > self.until:
                return  # there is traffic without end

    def stop(self):
        self.running, self.until = False, time.monotonic() + 1
        self.thread.join()
        self.socket.close()
        return list(filter(None, map(transport, self.packets)))


def transport(packet):
    """(protocol, source, destination, segment) of a TCP or UDP packet."""
    if packet[0] >> 4 == 4:
        family, protocol, ends = socket.AF_INET, packet[9], (packet[12:16], packet[16:20])
        body = packet[(packet[0] & 15) * 4:struct.unpack_from('!H', packet, 2)[0]]
    elif packet[0] >> 4 == 6:
        family, protocol, ends = socket.AF_INET6, packet[6], (packet[8:24], packet[24:40])
        body = packet[40:40 + struct.unpack_from('!H', packet, 4)[0]]
    else:
        return None
    if protocol not in (6, 17):
        return None
    ports = struct.unpack_from('!HH', body)
    return (protocol, *((socket.inet_ntop(family, a), p) for a, p in zip(ends, ports)), body)
