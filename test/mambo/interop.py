"""The dial option "mambo" against the original Mimic, in network namespaces.

usage: sudo python3 test/mambo/interop.py SING_BOX [--mimic mimic] [--vectors FILE] [--libbox FILE] [CASE...]

Needs root, Mimic 0.7.2 with its kernel module, iproute2 and ethtool. Prints a
line for each case and PASS at the end. sing-box runs as a plain relay here: a
direct inbound in front of a direct outbound with "mambo". --vectors keeps the segments recorded
between two originals, for TestOriginalVectors. --libbox is the test program of experimental/libbox:
what the Android app does; without it that case is left out.
"""
import argparse
import json
import os
import random
import re
import signal
import socket
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from lab import C, CLIENT, PORT, R, S, SERVER, SO_RCVBUFFORCE, Capture, Echo, Failure, Lab, check, enter, host, numbered, run, wait  # noqa: E402

ENTRY = 27129
LOOPBACK = {4: '127.0.0.1', 6: '::1'}
LIMIT = {4: 1460, 6: 1440}
SIZES = [0, 1, 2, 3, 5, 8, 11, 12, 13, 14, 15, 20, 23, 24, 25, 26, 47, 100, 101, 255, 256, 512, 777,
         1200, 1236, 1250, 1391, 1392]


def content(size, seed=0):
    return random.Random(size * 1009 + seed).randbytes(size)


def client_socket(target, family):
    with enter(C):
        s = socket.socket(socket.AF_INET if family == 4 else socket.AF_INET6, socket.SOCK_DGRAM)
        s.setsockopt(socket.SOL_SOCKET, SO_RCVBUFFORCE, 16 << 20)
        s.connect(target)
    s.settimeout(5)
    return s


def echo(s, data, attempts=1):
    for _ in range(attempts):
        try:
            s.send(data)
            while True:
                if s.recv(65535) == data[::-1]:
                    return True
        except (TimeoutError, ConnectionRefusedError):
            pass
    return False


def mambo(lab, options, family=4, port=PORT, prefix=()):
    config = os.path.join(lab.dir, 'relay.json')
    with open(config, 'w') as f:
        json.dump({
            'log': {'level': 'trace', 'timestamp': True},
            'inbounds': [{'type': 'direct', 'tag': 'in', 'network': 'udp', 'listen': LOOPBACK[family], 'listen_port': ENTRY,
                          'override_address': SERVER[family], 'override_port': port}],
            'outbounds': [{'type': 'direct', 'tag': 'out', 'mambo': True}],
        }, f)
    return lab.start('mambo', [*prefix, options.sing_box, '--disable-color', 'run', '-c', config], C, 'sing-box started')


def case_vectors(lab, options):
    """two originals; what they send is recorded"""
    vectors = []
    original = lab.original('client')
    for family in (4, 6):
        server = Echo(family)
        s = client_socket((SERVER[family], PORT), family)
        capture = Capture()
        check(echo(s, content(600), 3), 'the originals do not talk to each other')
        for size in SIZES:
            check(echo(s, content(size), 2), f'IPv{family}: {size} bytes between two originals')
        time.sleep(0.2)
        packets = capture.stop()
        s.close()
        server.close()
        check(not [p for p in packets if p[0] == 17], 'plain UDP between two originals')
        seen = set()
        for _, source, destination, segment in packets:
            up = destination[1] == PORT
            payload, flags = segment[(segment[12] >> 4) * 4:], segment[13]
            if flags & 7 or (len(payload) < 2 and not flags & 8) or (up, len(payload)) in seen:
                continue  # a control segment, or one of that size we have
            seen.add((up, len(payload)))
            data = content(len(payload))
            vectors.append({
                'source': f'{options.version}, {"client" if up else "server"}',
                'src': host(family, *source), 'dst': host(family, *destination),
                'datagram': (data if up else data[::-1]).hex(), 'segment': segment.hex(),
            })
        missing = {(up, n) for up in (True, False) for n in SIZES} - seen
        check(not missing, f'not recorded: {sorted(missing)}')
    original.stop()
    if options.vectors:
        with open(options.vectors, 'w') as f:
            json.dump(vectors, f, indent=0)
    return f'{len(vectors)} vectors'


def case_echo(lab, options):
    """every size up to the MTU, byte for byte, both ways and both families"""
    total = 0
    for family in (4, 6):
        server = Echo(family)
        process = mambo(lab, options, family)
        s = client_socket((LOOPBACK[family], ENTRY), family)
        capture = Capture()
        start = time.monotonic()
        check(echo(s, b'the first datagram'), f'IPv{family}: the first datagram was lost')
        first = time.monotonic() - start
        check(first < 1, f'IPv{family}: the first answer took {first:.2f} s')
        sizes = sorted({*SIZES, *range(0, 64), *range(LIMIT[family] - 8, LIMIT[family] + 1), *range(64, 1400, 37)})
        for size in sizes:
            check(echo(s, content(size, 1)), f'IPv{family}: {size} bytes did not come back')
        s.settimeout(0.3)
        check(not echo(s, content(LIMIT[family] + 1)), 'a datagram beyond the MTU came through')
        packets = capture.stop()
        check(not [p for p in packets if p[0] == 17], 'plain UDP on the wire')
        check(len(packets) > 2 * len(sizes), 'the capture missed the traffic')
        check(not [p for p in packets if p[3][13] & 4], 'a reset on the wire')
        check(len(server.sources) == 1, f'the server saw {server.sources}')
        source, = server.sources
        check(source[0] == CLIENT[family] and source[1] != s.getsockname()[1], f'the server saw {source}')
        s.close()
        process.stop()
        check(f'dropping a datagram of {LIMIT[family] + 1} bytes' in process.log(), 'the datagram beyond the MTU was not reported')
        server.close()
        total += len(sizes)
    return f'{total} sizes'


def drops(process):
    """what the relay's inbound and the kernels say they dropped, by place"""
    names, values = (line.split() for line in run('cat', '/proc/net/snmp', ns=C).splitlines() if line.startswith('Udp:'))
    count = {"the relay's inbound": process.log().count(': dropped packet to '),
             'full UDP sockets': int(values[names.index('RcvbufErrors')]),
             "mambo's packet socket": sum(map(int, re.findall(r',d(\d+)\)', run('ss', '-Ha0m', ns=C))))}
    for ns in (C, R, S):
        for device in json.loads(run('ip', '-j', '-s', 'link', 'show', ns=ns)):
            count[device['ifname']] = device['stats64']['tx']['dropped']
    return count


def check_losses(lost, sent, before, process):
    """A burst can overflow the short queues around mambo: the direct inbound
    of the relay holds 64 answers, a veth device with GRO 256 packets. Those
    are counted. mambo itself loses nothing."""
    if not lost:
        return
    now = drops(process)
    places = {name: now[name] - before[name] for name in now if now[name] != before[name]}
    print(f'     {lost} of {sent} datagrams lost; dropped elsewhere: {places}')
    elsewhere = sum(n for name, n in places.items() if name != "mambo's packet socket")
    check(lost <= elsewhere, f'{lost} of {sent} datagrams lost, dropped elsewhere: {places}\n{process.log()}')
    check(lost <= sent // 2, f'{lost} of {sent} datagrams lost: too many to tell anything')


def case_paths(lab, options):
    """four sources at the same time: four endpoints for the server, no mixing, none lost by mambo"""
    server = Echo(4)
    process = mambo(lab, options)
    sockets = [client_socket((LOOPBACK[4], ENTRY), 4) for _ in range(4)]
    for i, s in enumerate(sockets):
        check(echo(s, b'open %d' % i), f'path {i} does not open')
    check(len(server.sources) == 4, f'the server saw {len(server.sources)} sources')
    # together no more than the relay's inbound holds
    count, window = 5000, 16
    before = drops(process)
    received = [set() for _ in sockets]
    for s in sockets:
        s.settimeout(2)
    for base in range(0, count, window):
        for i, s in enumerate(sockets):
            for n in range(base, min(base + window, count)):
                s.send(b'%d:%d:' % (i, n) + bytes(1200 + n % 193))
        for i, s in enumerate(sockets):
            for _ in range(base, min(base + window, count)):
                try:
                    path, n, _ = s.recv(65535)[::-1].split(b':', 2)
                except TimeoutError:
                    break
                check(int(path) == i, f'path {i} received a datagram of path {int(path)}')
                check(int(n) not in received[i], f'path {i}: datagram {int(n)} twice')
                received[i].add(int(n))
    check_losses(sum(count - len(r) for r in received), 4 * count, before, process)
    check(len(server.sources) == 4, f'the server saw {len(server.sources)} sources')
    for s in sockets:
        s.close()
    process.stop()
    server.close()
    return f'4 x {count} datagrams'


def case_merged(lab, options):
    """the client's kernel merges segments (GRO); datagrams keep their bounds"""
    server = Echo(4)
    # One way only: segments merge if their acknowledgment is the same. The
    # timeout makes the kernel wait for more to merge. A veth device merges only
    # what comes from a peer without segmentation offload.
    delay = '/sys/class/net/mbc/gro_flush_timeout'
    run('ethtool', '-K', 'mbrc', 'tx', 'off', ns=R)
    run('ethtool', '-K', 'mbc', 'gro', 'on', ns=C)
    run('tee', delay, ns=C, input='2000000')
    try:
        process = mambo(lab, options)
        s = client_socket((LOOPBACK[4], ENTRY), 4)
        check(echo(s, b'open'), 'no answer')
        s.settimeout(1)
        total = 0
        for size in (1300, 777, 13, 12, 11) * 5:
            before = drops(process)
            s.send(b'burst 500 %d' % size)
            got = []
            try:
                while len(got) < 500:
                    got.append(s.recv(65535))
            except TimeoutError:
                pass
            want = {numbered(n, size) for n in range(500)}
            check(not set(got) - want, f'{len(set(got) - want)} datagrams of {size} bytes came back changed')
            check(len(got) == len(set(got)), f'{len(got) - len(set(got))} datagrams of {size} bytes came twice')
            check_losses(500 - len(got), 500, before, process)
            total += len(got)
        s.close()
        process.stop()
    finally:
        run('tee', delay, ns=C, input='0')
        run('ethtool', '-K', 'mbc', 'gro', 'off', ns=C)
        run('ethtool', '-K', 'mbrc', 'tx', 'on', ns=R)
        server.close()
    check('cutting them at their old bounds' in process.log(), 'the kernel merged none: not tested')
    return f'{total} datagrams'


def snapshot(ns):
    commands = (['ip', 'rule'], ['ip', '-6', 'rule'], ['ip', 'route', 'show', 'table', 'all'],
                ['nft', 'list', 'ruleset'], ['iptables-save'], ['tc', 'qdisc'], ['ss', '-Hanw'], ['ss', '-Han0'], ['ss', '-Hant'])
    return {' '.join(c): run(*c, ns=ns, check=False) for c in commands}


def case_neighbours(lab, options):
    """other TCP and UDP of the machine is left alone; nothing stays behind"""
    with enter(S):
        listener = socket.create_server((SERVER[4], 27031))
    other = Echo(4, 27032)
    server = Echo(4)
    before = snapshot(C)
    with enter(C):
        tcp = socket.create_connection((SERVER[4], 27031), 5)
    accepted, _ = listener.accept()
    process = mambo(lab, options)
    s = client_socket((LOOPBACK[4], ENTRY), 4)
    plain = client_socket((SERVER[4], 27032), 4)
    capture = Capture()
    for i in range(50):
        check(echo(s, b'through mambo %d' % i), 'mambo')
        check(echo(plain, b'plain %d' % i), 'plain UDP beside mambo')
        tcp.sendall(b'%04d' % i)
        check(accepted.recv(4, socket.MSG_WAITALL) == b'%04d' % i, 'TCP beside mambo')
    packets = capture.stop()
    check([p for p in packets if p[0] == 17 and PORT not in (p[1][1], p[2][1])], 'the capture missed plain UDP')
    check(not [p for p in packets if p[0] == 17 and PORT in (p[1][1], p[2][1])], 'plain UDP on the Mimic port')
    check(not [p for p in packets if p[0] == 6 and p[3][13] & 4], 'a reset on the wire')
    for x in (tcp, accepted, plain, s):
        x.close()
    process.stop()
    wait('nothing is left', lambda: not run('ss', '-Hanw', ns=C).strip() and not run('ss', '-Han0', ns=C).strip())
    after = snapshot(C)
    for name in before:
        if name != 'ss -Hant':
            check(before[name] == after[name], f'changed: {name}\n{before[name]}---\n{after[name]}')
    check(str(PORT) not in after['ss -Hant'], f'TCP sockets remain:\n{after["ss -Hant"]}')
    listener.close()
    other.close()
    server.close()
    return ''


def case_restart(lab, options):
    """either side ends, politely or not, and comes back"""
    server = Echo(4)
    process = mambo(lab, options)
    s = client_socket((LOOPBACK[4], ENTRY), 4)
    check(echo(s, b'before'), 'no answer')
    source, = server.sources
    time.sleep(5.5)  # a connection that short-lived would have to wait
    s.settimeout(0.5)

    lab.server.stop()
    lab.server = lab.original('server')
    start = time.monotonic()
    check(echo(s, b'the server is back', 20), f'no answer after the server restarted\n{process.log()}')
    recovered = time.monotonic() - start
    check(set(server.sources) == {source}, f'the source changed: {server.sources}')

    process.stop(signal.SIGKILL)
    check(not run('ss', '-Hanw', ns=C).strip(), 'raw sockets survive a kill')
    process = mambo(lab, options)
    check(echo(s, b'mambo is back', 20), f'no answer after mambo was killed\n{process.log()}')
    check(len(server.sources) == 2, f'the server saw {server.sources}')
    s.close()
    process.stop(signal.SIGTERM)
    server.close()
    return f'recovered {recovered:.1f} s after the server'


def case_refused(lab, options):
    """nothing answers for Mimic: said so, bounded, no fallback to UDP"""
    server = Echo(4, PORT + 1)
    process = mambo(lab, options, port=PORT + 1)
    s = client_socket((LOOPBACK[4], ENTRY), 4)
    s.settimeout(0.3)
    capture = Capture()
    check(not echo(s, b'hello', 5), 'an answer without Mimic')
    packets = capture.stop()
    check('no Mimic guards that port' in process.log(), process.log())
    check(not [p for p in packets if p[0] == 17], 'it fell back to plain UDP')
    check(len(packets) <= 20, f'{len(packets)} packets for 5 refused connections')
    s.close()
    process.stop()
    server.close()
    return ''


def case_rights(lab, options):
    """without the rights it needs: said so, no fallback to UDP"""
    server = Echo(4)
    process = mambo(lab, options, prefix=('setpriv', '--inh-caps=-all', '--bounding-set=-all'))
    s = client_socket((LOOPBACK[4], ENTRY), 4)
    s.settimeout(0.3)
    capture = Capture()
    check(not echo(s, b'hello', 3), 'an answer without the rights')
    packets = capture.stop()
    check('needs root' in process.log(), process.log())
    check(not packets, f'{len(packets)} packets without the rights')
    s.close()
    process.stop()
    server.close()
    return ''


def case_android(lab, options):
    """the way of the Android app: another process holds the connection"""
    if not options.libbox:
        return 'left out: no --libbox'
    server = Echo(4)
    capture = Capture()
    output = run('env', f'MAMBO_ECHO={SERVER[4]}:{PORT}', options.libbox, '-test.v', '-test.run', 'Mambo', ns=C, check=False)
    packets = capture.stop()
    check(output.rstrip().endswith('PASS') and '--- PASS: TestMamboThroughRoot' in output, output)
    check(not [p for p in packets if p[0] == 17], 'plain UDP on the wire')
    check(len(server.sources) == 3, f'the server saw {server.sources}')
    wait('nothing is left', lambda: not run('ss', '-Hanw', ns=C).strip() and not run('ss', '-Han0', ns=C).strip())
    server.close()
    return ''


CASES = {name[5:]: function for name, function in list(globals().items()) if name.startswith('case_')}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('sing_box', type=os.path.abspath)
    parser.add_argument('cases', nargs='*', metavar='CASE', help=', '.join(CASES))
    parser.add_argument('--mimic', default='mimic')
    parser.add_argument('--vectors', type=os.path.abspath)
    parser.add_argument('--libbox', type=os.path.abspath)
    options = parser.parse_args()
    options.version = 'Mimic ' + run(options.mimic, '--version').strip()
    print(options.version, run('uname', '-r').strip())
    failed = []
    with Lab(options.mimic) as lab:
        lab.server = lab.original('server')
        for name in options.cases or CASES:
            running = len(lab.processes)
            try:
                print(f'ok   {name}: {CASES[name].__doc__}. {CASES[name](lab, options)}', flush=True)
            except (Failure, OSError, ValueError) as error:
                failed.append(f'{name}: {type(error).__name__}: {str(error)[:600]}')
                print(f'FAIL {name}: {type(error).__name__}: {error}', flush=True)
                lab.dump()
            for server in list(Echo.running):
                server.close()
            for process in lab.processes[running:]:
                if process is not lab.server:
                    process.stop(signal.SIGKILL)
    print('FAILED:\n' + '\n'.join(failed) if failed else 'PASS')
    return bool(failed)


if __name__ == '__main__':
    sys.exit(main())
