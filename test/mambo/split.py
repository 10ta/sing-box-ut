"""Hachimi with upload and download on connections of their own ("download").

usage: sudo python3 test/mambo/split.py SING_BOX [--mimic mimic]

Every combination of mambo and plain UDP, next to the same carrier for both
directions on one connection. In the namespaces of lab.py; the round trip is
40 ms, 1% is lost each way, and both ends are capped, so that the numbers show
the protocol and not the machine. Checked for each: the content of transfers,
UDP, a refused target, many streams at once, which connection carries what,
the speed against one connection, a restart of the server, a server that does
not know the option, and the names of the connections in the logs.
"""
import argparse
import concurrent.futures
import json
import os
import re
import sys
import time
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import e2e  # noqa: E402
from lab import C, PORT, R, S, SERVER, Capture, Failure, Lab, check, run  # noqa: E402

DELAY, LOSS, CAP = 20, 1, 60
SIZE, ROUNDS = 8_000_000, 5
PORTS = {'mambo': PORT, 'udp': PORT + 1}
OLD = PORT + 2
SPLITS = [(up, down) for up in PORTS for down in PORTS]
VARIANTS = [*PORTS, *(f'{up}+{down}' for up, down in SPLITS)]


def configure(directory):
    key, cert = os.path.join(directory, 'key.pem'), os.path.join(directory, 'cert.pem')
    run('openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '2',
        '-subj', '/CN=mambo.test', '-addext', 'subjectAltName=DNS:mambo.test', '-keyout', key, '-out', cert)
    obfs = {'type': 'meow', 'password': os.urandom(24).hex(), 'fec': True}
    password = os.urandom(16).hex()
    common = {'listen': SERVER[4], 'users': [{'name': 'test', 'password': password}],
              'tls': {'enabled': True, 'certificate_path': cert, 'key_path': key}}
    server = {
        'log': {'level': 'info', 'timestamp': True},
        'inbounds': [
            *({'type': 'hachimi', 'tag': f'in-{name}', 'listen_port': port, 'obfs': obfs, 'max_mbps': CAP, 'hachimi_trace': True, **common}
              for name, port in PORTS.items()),
            # the same protocol, but nobody there knows of pairs
            {'type': 'hysteria2', 'tag': 'in-old', 'listen_port': OLD, **common},
        ],
        'outbounds': [{'type': 'direct', 'tag': 'direct'}],
    }

    def outbound(tag, up, down=None):
        return {
            'type': 'hachimi', 'tag': tag, 'server': SERVER[4], 'server_port': PORTS[up], 'mambo': up == 'mambo',
            'password': password, 'obfs': obfs, 'max_mbps': CAP, 'hachimi_trace': True,
            **({'download': {'server_port': PORTS[down], 'mambo': down == 'mambo'}} if down else {}),
            'tls': {'enabled': True, 'server_name': 'mambo.test', 'certificate_path': cert},
        }

    old = {**outbound('old', 'udp', 'udp'), 'server_port': OLD, 'download': {'server_port': OLD}}
    del old['obfs']
    # a port no Mimic guards
    shut = {**outbound('shut', 'mambo'), 'server_port': OLD}
    outbounds = [*(outbound(name, *name.split('+')) for name in VARIANTS), old, shut]
    client = {
        'log': {'level': 'debug', 'timestamp': True},
        'inbounds': [{'type': 'socks', 'tag': f'socks-{o["tag"]}', 'listen': '127.0.0.1', 'listen_port': socks(o['tag'])} for o in outbounds],
        'outbounds': outbounds,
        'route': {'rules': [{'inbound': [f'socks-{o["tag"]}'], 'action': 'route', 'outbound': o['tag']} for o in outbounds]},
    }
    paths = []
    for name, content in (('server', server), ('client', client)):
        paths.append(os.path.join(directory, f'{name}.json'))
        with open(paths[-1], 'w') as f:
            json.dump(content, f, indent=1)
    return paths


def socks(name):
    return 1100 + [*VARIANTS, 'old', 'shut'].index(name)


def flows(packets):
    """{(carrier, port of the client): [bytes up, bytes down]}"""
    result = {}
    for _, source, destination, body in packets:
        for direction, near, far in ((0, source, destination), (1, destination, source)):
            for name, port in PORTS.items():
                if far == (SERVER[4], port):
                    result.setdefault((name, near[1]), [0, 0])[direction] += len(body)
    return result


def directions(name):
    """Which connection carries the bytes of an upload and of a download."""
    carriers, shares = {}, []
    for direction, kind in enumerate(('up', 'down')):
        capture = Capture()
        e2e.bulk(bool(direction), SIZE)
        seen = flows(capture.stop())
        total = [sum(flow[d] for flow in seen.values()) for d in (0, 1)]
        flow = max(seen, key=lambda f: seen[f][direction])
        check(total[direction] > SIZE, f'{name}: {total} bytes on the wire {kind} for {SIZE}: {seen}')
        carriers[kind] = flow
        # What the other connection carries, both ways, of all there is.
        shares.append(1 - sum(seen[flow]) / sum(total))
    if '+' in name:
        check((carriers['up'][0], carriers['down'][0]) == tuple(name.split('+')), f'{name}: carried by {carriers}')
        check(carriers['up'] != carriers['down'], f'{name}: one connection for both: {carriers}')
        check(max(shares) < 0.05, f'{name}: the other connection carries {shares} of an upload and a download')
    else:
        check(carriers['up'] == carriers['down'], f'{name}: two connections: {carriers}')
    return shares


def refused(what, message=b'hello', port=e2e.TARGET):
    """The stream ends without an answer, and soon."""
    start = time.monotonic()
    try:
        s, _ = e2e.socks(1, port)
        with s:
            s.sendall(message)
            check(not s.recv(1), f'{what} answered')
    except ConnectionError:
        pass
    except Failure as error:
        check('SOCKS' in str(error), error)
    check(time.monotonic() - start < 5, f'{what}: the end took {time.monotonic() - start:.1f} s')


def many():
    with concurrent.futures.ThreadPoolExecutor(20) as pool:
        list(pool.map(lambda i: e2e.bulk(i % 2, 300_000), range(40)))


def events(client, server):
    """Both ends name the connections alike, and the client says where it failed."""
    here = re.findall(r'hachimi\[([\w+]+)\]: (?:download: )?event: open c=(\w+) role=(\w+) .*?peer=\S+?:(\d+)( outer=[\d.]+s)? quic=[\d.]+s auth=[\d.]+s', client)
    there = {match[1:]: match[0] for match in re.findall(r'hachimi\[in-(\w+)\]: event: open c=(\w+) role=(\w+)', server)}
    for name in VARIANTS:
        ends = {role: (c, port, outer) for tag, c, role, port, outer in here if tag == name}
        if '+' not in name:
            check(set(ends) == {'both'} and bool(ends['both'][2]) == (name == 'mambo'), f'{name}: opened as {ends}')
            continue
        check(set(ends) == {'up', 'down'}, f'{name}: opened as {ends}')
        check(ends['up'][0] == ends['down'][0], f'{name}: two names for a pair: {ends}')
        for role, carrier in zip(('up', 'down'), name.split('+')):
            c, port, outer = ends[role]
            check(int(port) == PORTS[carrier] and bool(outer) == (carrier == 'mambo'), f'{name}: {role} opened as {ends[role]}')
            check(there.get((c, role)) == carrier, f'{name}: {role} is {c} here, there {there}')
    for tag, stage in (('old', 'auth'), ('shut', 'outer')):
        stages = re.findall(rf'hachimi\[{tag}\]: (?:download: )?event: fail .* stage=(\w+)', client)
        check(stages and stage in stages, f'{tag}: failed at {stages}, not at {stage}')
    for name, log in (('client', client), ('server', server)):
        lines = re.findall(r'trace: c=.*', log)
        check(lines, f'no trace of the {name}')
        size = sum(map(len, lines)) / len(lines)
        print(f'  {name}: {len(lines)} trace lines, {size:.0f} bytes on average')
        check(size <= 500, f'{size:.0f} bytes a line')
    print('  e.g. ' + max(re.findall(r'trace: c=.*', server), key=len))


def scenario(lab, options):
    lab.original('server', PORTS['mambo'])
    for device in ('mbrc', 'mbrs'):
        run('tc', 'qdisc', 'add', 'dev', device, 'root', 'netem', 'limit', '20000', 'delay', f'{DELAY}ms', 'loss', f'{LOSS}%', ns=R)
    server_config, client_config = configure(lab.dir)
    arguments = [options.sing_box, '--disable-color', 'run', '-c']

    def serve(name):
        return lab.start(name, [*arguments, server_config], S, 'sing-box started', {'QUIC_GO_DISABLE_GSO': '1'})

    server = serve('server')
    client = lab.start('client', [*arguments, client_config], C, 'sing-box started')
    e2e.Target()

    shares, speeds = {}, {name: {True: [], False: []} for name in VARIANTS}
    for name in VARIANTS:
        e2e.SOCKS = socks(name)
        e2e.bulk(True, 1_000_000)
        shares[name] = directions(name)
        udp = e2e.udp_session()
        answered = sum(udp(i) for i in range(30))
        check(answered >= 24, f'{name}: only {answered} of 30 UDP echoes')
        refused(f'{name}: a target that does not listen', port=1)
        many()
    # One round after the other, so that a slow moment of the machine hits all.
    for _ in range(ROUNDS):
        for name in VARIANTS:
            e2e.SOCKS = socks(name)
            for down in (False, True):
                speeds[name][down].append(e2e.bulk(down, SIZE))

    print(f'round trip {2 * DELAY} ms, loss {LOSS}% each way, cap {CAP} Mbit/s; medians of {ROUNDS}')
    medians = {name: {d: e2e.percentile(v, .5) for d, v in both.items()} for name, both in speeds.items()}
    slow = []
    for name in VARIANTS:
        up, down = medians[name][False], medians[name][True]
        line = f'  {name:12} up {up:5.1f} down {down:5.1f} Mbit/s'
        if '+' in name:
            single_up, single_down = (medians[carrier][d] for carrier, d in zip(name.split('+'), (False, True)))
            ratios = up / single_up, down / single_down
            line += f' ({ratios[0]:.0%}, {ratios[1]:.0%} of one connection); other connection {shares[name][0]:.1%}, {shares[name][1]:.1%}'
            slow += [f'{name}: {r:.0%}' for r in ratios if r < .9]
        print(line)
    check(not slow, f'slower than one connection: {slow}')

    e2e.SOCKS = socks('old')
    refused('a server without support', b'E\nhello')
    check('does not support download' in client.log(), 'the client does not say that the server lacks support')
    e2e.SOCKS = socks('shut')
    refused('a port without Mimic', b'E\nhello')
    events(client.log(), server.log())

    server.stop()
    serve('server-again')
    waits = []
    for up, down in SPLITS:
        e2e.SOCKS = socks(f'{up}+{down}')
        start = time.monotonic()
        while True:
            try:
                e2e.bulk(True, 100_000)
                break
            except Exception:
                check(time.monotonic() - start < 30, f'{up}+{down}: no connection after the restart of the server')
                time.sleep(.1)
        waits.append(time.monotonic() - start)
    print('  after a restart of the server: ' + ' '.join(f'{w:.1f}' for w in waits) + ' s')
    pairs = re.findall(r'split: upload to .*', client.log())
    check(len(pairs) >= 2 * len(SPLITS), f'pairs in the log: {pairs}')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('sing_box', type=os.path.abspath)
    parser.add_argument('--mimic', default='mimic')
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
