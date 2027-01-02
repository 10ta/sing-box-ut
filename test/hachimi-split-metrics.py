"""Offline UT lab summary. One observation point per file, no packet contents."""
import argparse
import collections
import csv
import json
import math
from pathlib import Path
import re


def stats(hist):
    total = sum(hist.values())
    def rank(p):
        target = math.ceil(total * p)
        for v in sorted(hist):
            target -= hist[v]
            if target <= 0:
                return v
        return None
    return dict(n=total, p50=rank(.50), p95=rank(.95), p99=rank(.99))


def packets(rows, expected):
    fields = {'t_us', 'leg', 'direction', 'transport', 'ip_bytes'}
    if set(rows.fieldnames or []) != fields or len(rows.fieldnames) != len(fields):
        raise ValueError('expected exactly t_us,leg,direction,transport,ip_bytes')
    groups = {}
    for i, row in enumerate(rows, 2):
        key = row['leg'], row['direction']
        if None in row or key[0] not in ('up', 'down') or key[1] not in ('tx', 'rx'):
            raise ValueError(f'bad metadata row {i}')
        if row['transport'] not in ('udp', 'tcp'):
            raise ValueError(f'bad transport row {i}')
        t, size = int(row['t_us']), int(row['ip_bytes'])
        if t < 0 or not 20 <= size <= 65575:
            raise ValueError(f'bad timestamp or IP length row {i}')
        g = groups.setdefault(key, dict(first=t, last=t, sizes=collections.Counter(),
                                        gaps=collections.Counter(), total=0, mismatch=0))
        if t < g['last']:
            raise ValueError(f'out of order row {i}')
        if g['total']:
            g['gaps'][min(t - g['last'], 1000000)] += 1
        g['last'] = t
        g['total'] += size
        g['sizes'][size] += 1
        g['mismatch'] += row['transport'] != expected[key[0]]
    result = {}
    for leg in ('up', 'down'):
        for direction in ('tx', 'rx'):
            name = f'{leg}.{direction}'
            g = groups.get((leg, direction))
            result[name] = None if not g else dict(
                ip_bytes=g['total'], span_us=g['last'] - g['first'],
                length=stats(g['sizes']), gap_us_clipped_1s=stats(g['gaps']),
                transport_mismatch=g['mismatch'])
    return result


def logs(lines):
    # A trace omits quiet windows, rounds down KiB and may skip path changes.
    # Never equate these counters with total wire bytes or application bytes.
    groups = collections.defaultdict(collections.Counter)
    ansi = re.compile(r'\x1b\[[0-9;]*m')
    for raw in lines:
        line = ansi.sub('', raw)
        hit = re.search(r'(event: (?:open|fail|close)|trace:) c=[0-9a-f]{8} role=(up|down|both)\b(.*)', line)
        if not hit:
            continue
        kind, role, tail = hit.groups()
        g = groups[role]
        if kind != 'trace:':
            g[kind.split()[-1]] += 1
            continue
        if not tail.startswith(' win='):
            continue
        g['windows'] += 1
        for k, v in re.findall(r'\b(sent|recv|lost|write_errors)=(\d+)\b', tail):
            g[k] += int(v)
        for way, data, repair, other in re.findall(r'\b(tx|rx)_kib=(\d+)/(\d+)/(\d+)\b', tail):
            for key, value in zip(('source', 'repair', 'other'), (data, repair, other)):
                g[f'{way}_{key}_kib'] += int(value)
    return dict(groups)


def check():
    header = 't_us,leg,direction,transport,ip_bytes'
    data = [header, '0,up,tx,udp,90', '20,up,tx,udp,1300', '40,down,rx,tcp,200']
    exp = dict(up='udp', down='tcp')
    out = packets(csv.DictReader(data), exp)
    assert out['up.tx']['ip_bytes'] == 1390 and out['up.rx'] is None
    assert out['up.tx']['length']['p95'] == 1300
    assert out['up.tx']['gap_us_clipped_1s']['p50'] == 20
    assert out['down.rx']['transport_mismatch'] == 0
    assert packets(csv.DictReader(data), dict(up='tcp', down='udp'))['up.tx']['transport_mismatch'] == 2
    for extra in ('5,up,tx,udp,500', '6,other,tx,tcp,60', '7,down,rx,tcp,12'):
        try:
            packets(csv.DictReader(data + [extra]), exp)
        except ValueError:
            continue
        raise AssertionError('accepted invalid row')
    trace = logs(['event: open c=ab123456 role=up local=example',
                  'trace: c=ab123456 role=up win=5.0 sent=4 recv=3 tx_kib=8/2/0',
                  'trace: detail c=ab123456 role=up why=stall',
                  'event: close c=ab123456 role=up sent=5000'])
    assert trace['up']['sent'] == 4 and trace['up']['tx_repair_kib'] == 2
    assert trace['up']['open'] == trace['up']['close'] == trace['up']['windows'] == 1
    assert 'example' not in json.dumps(trace) and 'ab123456' not in json.dumps(trace)
    print('PASS')


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--self-test', action='store_true')
    p.add_argument('--mode', choices=('HH', 'HM', 'MH', 'MM'))
    p.add_argument('--packets', type=Path)
    p.add_argument('--client-log', type=Path)
    a = p.parse_args()
    if a.self_test:
        return check()
    if not a.mode or not (a.packets or a.client_log):
        p.error('supply --mode and --packets and/or --client-log')
    result = dict(mode=a.mode, missing=[])
    if a.packets:
        expected = {leg: ('tcp' if m == 'M' else 'udp') for leg, m in zip(('up', 'down'), a.mode)}
        with a.packets.open(encoding='utf-8-sig', newline='') as f:
            result['client_ip'] = packets(csv.DictReader(f), expected)
        result['missing'].extend(k for k, g in result['client_ip'].items() if not g)
    else:
        result['missing'].append('client_ip')
    if a.client_log:
        with a.client_log.open(encoding='utf-8', errors='replace') as f:
            result['client_trace'] = trace = logs(f)
        result['missing'].extend('trace.' + leg for leg in ('up', 'down') if not trace.get(leg, {}).get('windows'))
    else:
        result['missing'].append('client_trace')
    print(json.dumps(result, indent=2, sort_keys=True))


if __name__ == '__main__':
    main()
