"""How long the first connection takes on a path that loses packets.

usage: sudo python3 test/mambo/first.py SING_BOX [--old OTHER_SING_BOX] [--clean | --cost] [--mimic mimic]

Clients that have just started ask for one TCP echo through Hachimi with Meow
and FEC, with "mambo", over plain UDP and with one of them for each direction;
the time until the answer counts. The
router adds a round trip of 140 ms and loses 3% of what goes up and 25% of what
comes down; with --clean it loses nothing. --cost measures instead what a new
connection costs the server, without loss. "one port" shakes hands from a single
source port, the others from several at once. --old measures another build,
client and server, in the same run.
"""
import argparse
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
from e2e import TARGET, Target, percentile, receive  # noqa: E402
from lab import C, PORT, R, S, SERVER, Failure, Lab, check, enter, run  # noqa: E402

DELAY, UP, DOWN = 70, 3, 25
WORKERS, ROUNDS = 6, 30
# What a pair of connections may take longer than two on their own, on average.
SLOWER = 0.2
# What the other ports may cost the server for each new connection, its CPU in
# ms and the traffic both ways in kB.
COST_CPU, COST_KB = 6, 50
# As long as a small page: a shorter answer than 128 bytes has no repairs.
QUESTION = os.urandom(1000)


def configs(directory):
    key, cert = os.path.join(directory, 'key.pem'), os.path.join(directory, 'cert.pem')
    # As long as the chain of a public authority: 3.3 kB, several packets.
    names = ','.join(['DNS:mambo.test', *(f'DNS:{os.urandom(24).hex()}.mambo.test' for _ in range(48))])
    run('openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '2',
        '-subj', '/CN=mambo.test', '-addext', f'subjectAltName={names}', '-keyout', key, '-out', cert)
    obfs = {'type': 'meow', 'password': os.urandom(24).hex(), 'fec': True}
    password = os.urandom(16).hex()

    def server(ports):
        return {
            'log': {'level': 'info', 'timestamp': True},
            'inbounds': [{
                'type': 'hachimi', 'tag': f'in-{port}', 'listen': SERVER[4], 'listen_port': port,
                'users': [{'name': 'test', 'password': password}], 'obfs': obfs,
                'tls': {'enabled': True, 'certificate_path': cert, 'key_path': key},
            } for port in ports],
            'outbounds': [{'type': 'direct', 'tag': 'direct'}],
        }

    def client(port, mambo, socks, download=None, ports=None):
        return {
            'log': {'level': 'debug', 'timestamp': True},
            'inbounds': [{'type': 'socks', 'tag': 'socks', 'listen': '127.0.0.1', 'listen_port': socks}],
            'outbounds': [{
                'type': 'hachimi', 'tag': 'out', 'hachimi_trace': True, 'server': SERVER[4], 'server_port': port, **({'mambo': True} if mambo else {}),
                **({'download': download} if download else {}),
                'password': password, 'obfs': obfs, 'disable_chrome_parrot': True,
                **({'handshake_ports': ports} if ports else {}),
                'path_selection': {'enabled': True, 'candidates': 3},
                'tls': {'enabled': True, 'server_name': 'mambo.test', 'certificate_path': cert, 'handshake_timeout': '5s'},
            }],
        }
    return server, client


def first(socks, deadline=30):
    """Seconds until an echo has come back; asks again like any program when the outbound fails."""
    start = time.monotonic()
    while time.monotonic() - start < deadline:
        with enter(C):
            s = socket.create_connection(('127.0.0.1', socks), 10)
        with s:
            s.settimeout(deadline)
            try:
                s.sendall(b'\5\1\0')
                receive(s, 2)
                s.sendall(b'\5\1\0\1' + socket.inet_aton('127.0.0.1') + struct.pack('!H', TARGET))
                receive(s, 10)
                s.sendall(b'E\n' + QUESTION)
                if receive(s, len(QUESTION)) == QUESTION:
                    return time.monotonic() - start
            except (OSError, Failure):
                time.sleep(0.05)
    raise Failure(f'no answer within {deadline} s')


def mean(values):
    """The mean wait. One of 30 s must not decide alone."""
    return sum(min(v, 3) for v in values) / max(len(values), 1)


def spent(process):
    """What the server has used: CPU in ms, bytes to and from it."""
    tasks = f'/proc/{process.process.pid}/task'
    cpu = 0
    for task in os.listdir(tasks):
        with open(f'{tasks}/{task}/schedstat') as f:
            cpu += int(f.read().split()[0])
    link = json.loads(run('ip', '-s', '-j', 'link', 'show', 'dev', 'mbrs', ns=R))[0]['stats64']
    return cpu / 1e6, link['tx']['bytes'], link['rx']['bytes']


def cost(server, variants, work):
    """One variant at a time, so that all the server does is for it."""
    lines, used, dear = ['for each new connection, with its one request:'], {}, False
    for variant in variants:
        time.sleep(1)
        before = spent(server)
        count = work(variant)
        time.sleep(1)  # the last ports complete and close
        used[variant[0]] = cpu, up, down = [(b - a) / count for a, b in zip(before, spent(server))]
        lines.append(f'  {variant[0]:14} server CPU {cpu:.2f} ms, up {up / 1000:.1f} kB, down {down / 1000:.1f} kB ({count} times)')
    for carrier in ('mambo', 'udp'):
        cpu, up, down = (a - b for a, b in zip(used[f'new {carrier}'], used[f'{carrier} one port']))
        lines.append(f'  {carrier}: the other ports cost {cpu:.2f} ms, {up / 1000:.1f} kB up, {down / 1000:.1f} kB down')
        dear |= cpu > COST_CPU or up + down > COST_KB * 1000
    print(*lines, sep='\n')
    if dear:
        print(f'FAIL: more than {COST_CPU} ms or {COST_KB} kB')
    return 1 if dear else 0


def scenario(lab, options):
    builds = {'new': options.sing_box, **({'old': options.old} if options.old else {})}
    variants, port = [], PORT
    server, client = configs(lab.dir)
    lab.original('server', *(PORT + 2 * i for i in range(len(builds))))
    for name, binary in builds.items():
        path = os.path.join(lab.dir, f'server-{name}.json')
        with open(path, 'w') as f:
            json.dump(server((port, port + 1)), f)
        process = lab.start(f'server-{name}', [binary, '--disable-color', 'run', '-c', path], S, 'sing-box started')
        variants += [(f'{name} mambo', binary, port, True), (f'{name} udp', binary, port + 1, False)]
        if name == 'new':
            new = process
            variants += [('mambo+udp', binary, port, True, {'server_port': port + 1}),
                         ('udp+mambo', binary, port + 1, False, {'server_port': port, 'mambo': True}),
                         ('mambo one port', binary, port, True, None, 1),
                         ('udp one port', binary, port + 1, False, None, 1)]
        port += 2
    Target()
    up, down = (0, 0) if options.clean or options.cost else (UP, DOWN)
    for device, loss in (('mbrs', up), ('mbrc', down)):
        run('tc', 'qdisc', 'add', 'dev', device, 'root', 'netem', 'limit', '20000', 'delay', f'{DELAY}ms', 'loss', f'{loss}%', ns=R)

    times, opened, stages, errors = {v[0]: [] for v in variants}, {v[0]: [] for v in variants}, {v[0]: [] for v in variants}, []

    def work(n, times, rounds, variant, binary, port, mambo, download=None, ports=None):
        socks = 1100 + n
        path = os.path.join(lab.dir, f'client-{n}.json')
        with open(path, 'w') as f:
            json.dump(client(port, mambo, socks, download, ports), f)
        for i in range(rounds):
            try:
                process = lab.start(f'client-{n}', [binary, '--disable-color', 'run', '-c', path], C, 'sing-box started')
                times[variant].append(first(socks))
                log = process.log()
                opened[variant] += re.findall(r'established in ([\d.]+m?s)', log)[:1]
                if found := re.findall(r'event: open .*? quic=([\d.]+)s auth=([\d.]+)s(?: port=(\d))?', log):
                    quic, auth = max(float(f[0]) for f in found), max(float(f[1]) for f in found)
                    stages[variant].append((quic, auth, times[variant][-1] - quic - auth, found[0][2]))
                process.stop()
            except Exception as error:
                errors.append(f'{variant}: {error!r}')

    def side_by_side(variants, times, rounds):
        threads = [threading.Thread(target=work, args=(k * WORKERS + w, times, rounds, *variant))
                   for k, variant in enumerate(variants) for w in range(WORKERS)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()

    if options.cost:
        def alone(variant):
            done = {variant[0]: []}
            side_by_side([variant], done, 5)
            check(not errors, errors)
            return len(done[variant[0]])
        more = [('mambo three', builds['new'], PORT, True, None, 3), ('udp three', builds['new'], PORT + 1, False, None, 3)]
        for v in more:
            opened[v[0]], stages[v[0]] = [], []
        return cost(new, [v for v in variants + more if '+' not in v[0]], alone)

    side_by_side(variants, times, ROUNDS)

    print(f'round trip {2 * DELAY} ms, loss {up}% up, {down}% down; seconds until the first answer')
    for variant, values in times.items():
        line = ' '.join(f'p{p} {percentile(values, p / 100):.2f}' for p in (25, 50, 75, 90, 95))
        slow = sum(v > 2 for v in values)
        print(f'  {variant:14} {len(values)} times: {line} max {max(values, default=0):.2f}; {slow} above 2 s')
        if opened[variant]:
            outer = [float(v[:-2]) / 1000 if v.endswith('ms') else float(v[:-1]) for v in opened[variant]]
            print(f'  {"":14} of that the outer connection: p50 {percentile(outer, .5):.2f} p90 {percentile(outer, .9):.2f} max {max(outer):.2f}')
        for i, stage in enumerate(('QUIC handshake', 'authentication', 'the rest')):
            part = [s[i] for s in stages[variant]]
            print(f'  {"":14} {stage}: p50 {percentile(part, .5):.2f} p90 {percentile(part, .9):.2f} p95 {percentile(part, .95):.2f}, '
                  f'mean {sum(part) / max(len(part), 1):.3f}')
        ports = [s[3] for s in stages[variant] if s[3]]
        if ports:
            print(f'  {"":14} port used: ' + ', '.join(f'{p}: {ports.count(p)}' for p in sorted(set(ports))))
    check(not errors, errors)
    for variant, bound in (('new mambo', 2), ('new udp', 1.2)):
        p90 = percentile(times[variant], .9)
        check(p90 < bound, f'{variant}: one in ten waits {p90:.2f} s or more, the bound is {bound} s')
    # Two connections are up when the slower one is. Compare with every pair of
    # single ones. The mean, as the waits come in steps, one per lost packet:
    # with so few of them a percentile jumps from one step to the next.
    apart = mean([max(a, b) for a in times['new mambo'] for b in times['new udp']])
    for variant in ('mambo+udp', 'udp+mambo'):
        both = mean(times[variant])
        print(f'  {variant:14} mean {both:.2f}, two connections on their own {apart:.2f}')
        check(both < apart + SLOWER, f'{variant}: {both:.2f} s on average, two connections on their own {apart:.2f} s')
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('sing_box', type=os.path.abspath)
    parser.add_argument('--old', type=os.path.abspath)
    parser.add_argument('--clean', action='store_true')
    parser.add_argument('--cost', action='store_true')
    parser.add_argument('--mimic', default='mimic')
    options = parser.parse_args()
    with Lab(options.mimic) as lab:
        try:
            if scenario(lab, options):
                return 1
        except BaseException:
            lab.dump()
            print('FAIL')
            traceback.print_exc(file=sys.stdout)
            return 1
    print('PASS')
    return 0


if __name__ == '__main__':
    sys.exit(main())
