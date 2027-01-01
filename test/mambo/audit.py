"""Checks the output of one run of ledger.py --samples: is every planned download
there, and does every mambo connection account for each datagram it was given?

usage: python3 test/mambo/audit.py LOG --rounds 3 --loss 0|13 [--one-port] [--no-meter] [--json FILE]

Exit status 0 says that the counters agree with themselves and nothing is
missing. It does not say that nothing was lost: read the totals. The counters
end at the system call, so the kernel, the network card and the network are
outside. --no-meter is for a sing-box without SING_BOX_MAMBO_METER.
"""
import argparse
import json
import math
import re
from collections import defaultdict
from itertools import product


TERMS = 'submit pending mtu full window backoff expired abandoned senderr'.split()
RX = 'ctrl_ok ctrl_err rx_enq rx_full rx_merge rx_bad'.split()
SIZES = (102400, 1048576)


def rank(rows, field, q):
    if not rows:
        return None
    xs = sorted(x[field] for x in rows)
    return round(1000 * xs[math.ceil(len(xs) * q) - 1], 3)


def audit(lines, rounds, loss, ports, meter=True):
    cells = list(product(('udp', 'mambo'), ('cold', 'warm'), SIZES))
    wanted = {(c, k, n, i) for c, k, n in cells for i in range(rounds)}
    seen, errors, finals, meters, groups = set(), [], {}, set(), defaultdict(list)
    router, rx = [], defaultdict(int)
    passed = False
    for lineno, line in enumerate(lines, 1):
        line = line.strip()
        try:
            if line == 'PASS':
                passed = True
                continue
            if line == 'FAIL':
                errors.append(f'{lineno}: lab failure')
                continue
            if line.startswith(('qdisc ', 'capture ')):
                router.append(line)
                if line.startswith('capture ') and not line.endswith(' missed=0'):
                    errors.append(f'{lineno}: the capture missed packets')
                continue
            if line.startswith('client_meter '):
                _, carrier, proc, tag, text = line.split(maxsplit=4)
                kv = dict(item.split('=', 1) for item in text.split())
                if tag != 'mambo_meter' or kv['v'] != '1' or carrier != 'mambo':
                    raise ValueError('format')
                if not re.fullmatch(r'warm|cold-(102400|1048576)-[0-9]+', proc):
                    raise ValueError('process')
                key = (proc, int(kv['id']))
                if kv['final'] not in ('true', 'false'):
                    raise ValueError('final')
                counts = {name: tuple(map(int, kv[name].split('/'))) for name in ['req'] + TERMS}
                if any(len(x) != 2 or min(x) < 0 for x in counts.values()):
                    raise ValueError('counts')
                meters.add(key)
                delta = [counts['req'][j] - sum(counts[x][j] for x in TERMS) for j in (0, 1)]
                if delta != [0, 0]:
                    errors.append(f'{lineno}: tx residual packets/bytes {delta}')
                if kv['final'] == 'true':
                    if key in finals or counts['pending'] != (0, 0):
                        errors.append(f'{lineno}: duplicate final or unflushed queue')
                    finals[key] = counts
                    for name in RX:
                        rx[name] += int(kv[name])
                continue
            if line.startswith('failed_sample '):
                _, c, k, n, i = line.split()
                key = (c, k, int(n), int(i))
                errors.append(f'{lineno}: request failed')
                row = None
            elif line.startswith('sample '):
                row = json.loads(line[7:])
                key = tuple(row[x] for x in ('carrier', 'kind', 'size_B', 'trial'))
                if row['v'] != 1 or row['down_loss_pct'] != loss or row['handshake_ports'] != ports:
                    raise ValueError('profile')
                if not all(math.isfinite(row[x]) for x in ('first_s', 'done_s', 'start_s', 'end_s')):
                    raise ValueError('time')
                if not (0 <= row['first_s'] <= row['done_s'] <= row['end_s'] - row['start_s'] + 1e-6):
                    raise ValueError('time order')
                if not all(type(row[x]) is int and row[x] > 0 for x in ('ip_up_B', 'ip_down_B')):
                    raise ValueError('wire')
            else:
                continue
            if key not in wanted or key in seen:
                raise ValueError('duplicate or unexpected')
            seen.add(key)
            if row is not None:
                groups[key[:3]].append(row)
        except (KeyError, ValueError, TypeError, OverflowError):
            errors.append(f'{lineno}: malformed, duplicate, or wrong-profile record')
    if not passed:
        errors.append('missing lab PASS; check original exit status')
    if len(router) != 6:
        errors.append('no statistics of the router or the capture')
    if wanted - seen:
        errors.append(f'{len(wanted - seen)} missing request records')
    if meters - finals.keys():
        errors.append(f'{len(meters - finals.keys())} observed connections lack final snapshot')
    processes = {'warm'} | {f'cold-{n}-{i}' for n in SIZES for i in range(rounds)}
    missing_proc = processes - {proc for proc, _ in meters} if meter else set()
    if missing_proc:
        errors.append(f'{len(missing_proc)} expected Mambo processes with no meter records')
    summary = []
    for c, k, n in cells:
        rows = groups[c, k, n]
        wire = sum(x['ip_up_B'] + x['ip_down_B'] for x in rows)
        stats = {f'{name}_p{q}_ms': rank(rows, name + '_s', q / 100)
                 for name in ('first', 'done') for q in (50, 95)}
        summary.append(dict(carrier=c, kind=k, size_B=n, ok=len(rows), planned=rounds,
                            mbrs_success_extra_pct=round(100 * (wire / (len(rows) * n) - 1), 3)
                            if rows else None, **stats))
    totals = {name: [sum(r[name][i] for r in finals.values()) for i in (0, 1)]
              for name in ['req'] + TERMS} if finals else None
    return dict(schema=1, status='incomplete' if errors else 'internal_checks_only',
                scope='one run; mbrs successful intervals; observed Mambo finals include warmup',
                requested_loss_pct=loss, handshake_ports=ports, issues=errors,
                missing_trials=sorted(wanted - seen), missing_processes=sorted(missing_proc),
                observed_without_final=sorted(meters - finals.keys()), final_connections=len(finals),
                final_tx_packets_bytes=totals, final_other=dict(rx), router=router, cells=summary)


def show(result):
    print(f"{result['status']}: downlink loss {result['requested_loss_pct']}%, handshake_ports {result['handshake_ports']}")
    for issue in result['issues'][:20]:
        print('  issue', issue)
    for line in result['router']:
        print(' ', line)
    print('  carrier kind size: ok, first p50/p95 ms, done p50/p95 ms, IP bytes beyond the content')
    for c in result['cells']:
        print(f"  {c['carrier']} {c['kind']} {c['size_B'] >> 10}K: {c['ok']}/{c['planned']}, {c['first_p50_ms']}/{c['first_p95_ms']}, "
              f"{c['done_p50_ms']}/{c['done_p95_ms']}, {c['mbrs_success_extra_pct']}%")
    if result['final_connections']:
        print(f"  {result['final_connections']} mambo connections, datagrams/bytes: "
              + ' '.join(f'{name}={a}/{b}' for name, (a, b) in result['final_tx_packets_bytes'].items()))
        print('  ' + ' '.join(f'{name}={n}' for name, n in result['final_other'].items()))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('log', help='one ledger stdout file, not concatenated batches')
    parser.add_argument('--rounds', type=int, required=True)
    parser.add_argument('--loss', choices=(0, 13), required=True, type=int)
    parser.add_argument('--one-port', action='store_true')
    parser.add_argument('--no-meter', action='store_true')
    parser.add_argument('--json', help='write everything there')
    args = parser.parse_args()
    if not 1 <= args.rounds <= 10000:
        parser.error('invalid round count')
    with open(args.log, encoding='utf-8', errors='replace') as f:
        result = audit(f, args.rounds, args.loss, 1 if args.one_port else 'default', not args.no_meter)
    if args.json:
        with open(args.json, 'w', encoding='utf-8') as f:
            json.dump(result, f, indent=2, allow_nan=False)
    show(result)
    return int(bool(result['issues']))


if __name__ == '__main__':
    raise SystemExit(main())
