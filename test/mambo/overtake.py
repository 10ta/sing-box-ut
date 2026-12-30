"""Packets given up although none was lost: do path probes overtake the queue?

usage: sudo python3 test/mambo/overtake.py SING_BOX --arm ARM

The server's port is that of a real one: htb at 50 Mbit/s with fq below it,
which has a queue for each pair of addresses and ports. One connection
downloads for some seconds, then a second one fetches 10 MB. Both have had the
port to themselves just before and send at its whole rate, so the queues grow
fast. Nothing in the lab drops a packet, so every packet that QUIC
gives up (lost= in the trace) and the receiver has counted (tx_net) was given
up wrongly.

A probe of path selection comes from another source port, so its answer has a
queue of its own and arrives before packets sent earlier. The arms tell whether
that is the cause:

  default  path selection as it is
  stay     the same, but it may not switch: margin 1s
  off      no path selection, so no probes
  fifo     as "stay", with one queue for all: a probe waits like the rest

Plain UDP: no Mimic.
"""
import argparse
import datetime
import json
import os
import re
import sys
import threading
import time
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import e2e  # noqa: E402
from lab import C, R, S, Lab, check, run  # noqa: E402

DELAY = 143  # ms each way
RATE = 50
LEARN, BURST, BURSTS, WARM = 25_000_000, 10_000_000, 4, 8
ARMS = {
    'default': ({'enabled': True}, 'fq'),
    'stay': ({'enabled': True, 'margin': '1s'}, 'fq'),
    'off': (None, 'fq'),
    'fifo': ({'enabled': True, 'margin': '1s'}, 'fifo'),
}


def port(queue):
    run('modprobe', '-a', 'sch_htb', 'sch_fq', 'sch_netem')
    run('tc', 'qdisc', 'add', 'dev', 'mbs', 'root', 'handle', '1:', 'htb', 'default', '10', ns=S)
    run('tc', 'class', 'add', 'dev', 'mbs', 'parent', '1:', 'classid', '1:10', 'htb',
        'rate', f'{RATE}mbit', 'ceil', f'{RATE}mbit', 'burst', '32k', 'cburst', '32k', ns=S)
    kind = ['fq', 'limit', '40960', 'flow_limit', '8192', 'maxrate', f'{RATE}mbit'] if queue == 'fq' else ['pfifo', 'limit', '40960']
    run('tc', 'qdisc', 'add', 'dev', 'mbs', 'parent', '1:10', 'handle', '10:', *kind, ns=S)
    for device in ('mbrc', 'mbrs'):
        run('tc', 'qdisc', 'add', 'dev', device, 'root', 'netem', 'limit', '100000', 'delay', f'{DELAY}ms', ns=R)


def configure(lab, selection):
    server_path, client_path = e2e.configure(lab.dir, 'udp')
    with open(server_path) as f:
        server = json.load(f)
    for inbound in server['inbounds']:
        inbound['max_mbps'] = RATE
    with open(client_path) as f:
        client = json.load(f)
    client['log']['level'] = 'info'
    outbound = client['outbounds'][0]
    del outbound['disable_chrome_parrot'], outbound['path_selection']
    outbound['max_mbps'] = RATE
    if selection:
        outbound['path_selection'] = selection
    # two connections, each with a SOCKS port of its own
    client['outbounds'] = [{**outbound, 'tag': tag} for tag in ('long', 'burst')]
    client['inbounds'] = [{**client['inbounds'][0], 'tag': f'in-{tag}', 'listen_port': e2e.SOCKS + i} for i, tag in enumerate(('long', 'burst'))]
    client['route'] = {'rules': [{'inbound': f'in-{tag}', 'outbound': tag} for tag in ('long', 'burst')], 'final': 'long'}
    for path, content in ((server_path, server), (client_path, client)):
        with open(path, 'w') as f:
            json.dump(content, f)
    return server_path, client_path


def download(socks_port, size, until=None, progress=None):
    """Mbit/s from the first byte on."""
    old, e2e.SOCKS = e2e.SOCKS, socks_port
    try:
        s, _ = e2e.socks(1)
    finally:
        e2e.SOCKS = old
    with s:
        s.sendall(b'D%d\n' % size)
        got, first = 0, None
        while got < size and (until is None or not until.is_set()) and (data := s.recv(1 << 18)):
            first = first or time.monotonic()
            got += len(data)
            if progress is not None:
                progress[0] += len(data)
    return got * 8e-6 / max(time.monotonic() - first, 1e-3)


def drops(ns, device):
    """Of the innermost qdiscs; the outer ones count the same packets again."""
    found = json.loads(run('tc', '-s', '-j', 'qdisc', 'show', 'dev', device, ns=ns))
    return max(q.get('drops', 0) for q in found)


def number(line, name, default=0.0):
    found = re.search(rf'[ :]{name}=([\d.]+)', line)
    return float(found[1]) if found else default


def diagnose(log, began):
    """What patches/deps/.../0002-diagnose-loss.patch wrote, for each connection of the server."""
    found = {}
    for kind, values in re.findall(r'UTDBG (\w+) (h=.*)', log):
        event = dict(item.split('=') for item in values.split())
        event = {'kind': kind, 'at': int(event.pop('t')) / 1000 - began.timestamp(), **event}
        found.setdefault(event['h'], []).append(event)
    for i, events in enumerate(found.values()):
        probes = [e for e in events if e['kind'] == 'probe']
        ahead = [e for e in probes if int(e['behind'])]
        lost = [e for e in events if e['kind'] == 'lost']
        back = sum(int(e['packets']) for e in events if e['kind'] == 'back')
        print(f'connection {i}: {len(probes)} probes acknowledged, {len(ahead)} ahead of others, at most {max([int(e["behind"]) for e in ahead], default=0)}; '
              f'given up by time {sum(int(e["time"]) for e in lost)}, by order {sum(int(e["order"]) for e in lost)}, taken back {back}; '
              f'srtt up to {max([int(e["srtt"]) for e in probes + lost], default=0)}')
        shown = lost[:5] + sorted(lost[5:], key=lambda e: -int(e['time']) - int(e['order']))[:4]
        for e in shown + sorted(ahead, key=lambda e: -int(e['behind']))[:4]:
            print(f'  {e["at"]:.2f}s {e["kind"]}', *(f'{k}={v}' for k, v in e.items() if k not in ('kind', 'at', 'h')))


def scenario(lab, options):
    selection, queue = ARMS[options.arm]
    port(queue)
    server_config, client_config = configure(lab, selection)
    server = lab.start('server', [options.sing_box, '--disable-color', 'run', '-c', server_config], S, 'sing-box started')
    e2e.Target()
    client = lab.start('client', [options.sing_box, '--disable-color', 'run', '-c', client_config], C, 'sing-box started')

    done, progress, failed = threading.Event(), [0], []

    def steady():
        try:
            download(e2e.SOCKS, 1 << 40, done, progress)
        except Exception as error:
            failed.append(repr(error))
    began = datetime.datetime.now()
    speeds, marks, rates = [], [], []
    stop_rates = threading.Event()

    def sample():
        last = 0
        while not stop_rates.wait(1):
            rates.append((progress[0] - last) * 8e-6)
            last = progress[0]
    threading.Thread(target=sample, daemon=True).start()
    alone = []
    for _ in range(BURSTS):
        # Each has the port to itself first, so both know its whole rate when they meet.
        alone.append(download(e2e.SOCKS + 1, LEARN))
        done.clear()
        thread = threading.Thread(target=steady, daemon=True)
        thread.start()
        time.sleep(WARM)
        marks.append((datetime.datetime.now() - began).total_seconds())
        speeds.append(download(e2e.SOCKS + 1, BURST))
        time.sleep(3)
        done.set()
        thread.join(10)
        time.sleep(1)
    dropped = {'server port': drops(S, 'mbs'), 'router down': drops(R, 'mbrc'), 'router up': drops(R, 'mbrs')}
    stop_rates.set()
    client.stop()
    time.sleep(1)
    server.stop()
    check(not failed, failed)

    log, client_log = server.log(), client.log()
    print(f'arm {options.arm}: {queue}, path selection {json.dumps(selection)}; bursts at {", ".join(f"{m:.0f}" for m in marks)} s, '
          f'{", ".join(f"{s:.0f}" for s in speeds)} Mbit/s; dropped {dropped}; alone before {", ".join(f"{a:.0f}" for a in alone)}')
    switches = re.findall(r'hachimi\[(\w+)\].*?(switched to .*?);', client_log)
    print(f'{len(switches)} switches', *[f'{a}: {b}' for a, b in switches[:4]], sep=' | ')
    print('steady download, Mbit/s each second:', ' '.join(f'{r:.0f}' for r in rates))
    verdict = {}
    # The connection of the bursts is the first to open.
    opened = re.findall(r'event: open (c=\w+) role=\w+', log)
    for name, connection in zip(('burst', 'steady'), dict.fromkeys(opened)):
        lost = net = arrived = 0
        shown = []
        for line in log.splitlines():
            if f'trace: {connection} ' not in line:
                continue
            given_up = int(number(line, 'lost'))
            found = re.search(r' tx_net=(\d+)/(\d+)/', line)
            missing = int(found[2]) if found else 0
            lost, net, arrived = lost + given_up, net + missing, arrived + (int(found[1]) if found else 0)
            if given_up or 'ceiling=' in line:
                clock = re.search(r'(\d\d):(\d\d):(\d\d)', line)
                at = began.replace(hour=int(clock[1]), minute=int(clock[2]), second=int(clock[3]))
                shown.append(f'{(at - began).total_seconds():.0f}s lost={given_up} net={missing} tx={number(line, "tx"):.0f} '
                             f'rtt={number(line, "rtt"):.0f} ceiling={number(line, "ceiling"):.0f}')
        verdict[name] = lost
        print(f'{name}: given up {lost}, really lost {net} of {arrived + net}; lines with either or a ceiling: {len(shown)}')
        print(*(f'  {text}' for text in shown[:14]), sep='\n')
    diagnose(log, began)
    # and what the receiver saw itself
    seen = [sum(int(m) for m in re.findall(r' rx_net=\d+/(\d+)/', '\n'.join(
        line for line in client_log.splitlines() if f'hachimi[{tag}]' in line and 'trace: c=' in line))) for tag in ('long', 'burst')]
    print(f'missing at the client: steady {seen[0]}, burst {seen[1]}')
    print(f'RESULT {options.arm}: wrongly given up {sum(verdict.values()) - sum(seen)}')
    check(arrived > 1000, 'the trace lines have no counts')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('sing_box', type=os.path.abspath)
    parser.add_argument('--arm', choices=ARMS, required=True)
    options = parser.parse_args()
    with Lab(None) as lab:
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
