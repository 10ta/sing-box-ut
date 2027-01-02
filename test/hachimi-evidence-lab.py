"""Does the evidence of a hachimi server tell what happened at both ends?

usage: python3 -I test/hachimi-evidence-lab.py --self-test
(root) python3 -I test/hachimi-evidence-lab.py --binary SING_BOX --output NEW_DIRECTORY

Three runs in the networks of hachimi-split-net.py: two entrances, A relays and
B ends both connections, plain UDP, IPv4, Meow FEC and path selection on both.

  download  1 MiB and a few UDP packets
  cut       the download connection is cut off; the same again once it is back
  early     the client is killed right after a download, before its last report

Only evidence_file of B stays of each, and what the application and the target
have seen. Everything of the client is deleted before hachimi-evidence.py makes
OUTPUT/hachimi-evidence-<batch>.json of it, in a process of its own. Then the
report has to tell the three apart, and neither it nor the files of the server
may have an address, a name, a destination or a password.
"""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import platform
import re
import secrets
import shutil
import struct
import subprocess as sp
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
TOOL = HERE.parent / 'scripts' / 'hachimi-evidence.py'
SCHEMA = HERE / 'hachimi-evidence.schema.json'
sys.dont_write_bytecode = True


def load(path):
    spec = importlib.util.spec_from_file_location(path.stem.replace('-', '_'), path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


bench = load(HERE / 'hachimi-split-eval.py')
tool = load(TOOL)
net_lab = bench.net_lab
check, run, wait, Failure = net_lab.check, net_lab.run, net_lab.wait, net_lab.Failure

MIB = 1 << 20
MARKER = 'marker-7d1f'  # in every place that must not be reported
FILE = 'evidence.jsonl'
# What each run has to find out by asking the application and the target.
CHECKS = {
    'download': ('content', 'udp', 'exit'),
    'cut': ('before', 'outage', 'content', 'exit'),
    'early': ('small', 'content', 'exit'),
}


class Lab:
    def __init__(self, options, scenario, root):
        self.scenario, self.start, self.seen = scenario, time.monotonic(), []
        cert, key = str(root / 'lab.crt'), str(root / 'lab.key')
        run('openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', 2,
            '-subj', f'/CN={net_lab.NAME}', '-addext', f'subjectAltName=DNS:{net_lab.NAME}', '-keyout', key, '-out', cert)
        self.net, self.target = net_lab.Net(1), net_lab.Target()
        self.file = root / FILE
        self.layout = net_lab.Layout(options, root / 'lab', 'B', 'HH', 4, (cert, key), self.edit)
        self.layout.check()
        self.layout.up()
        self.app = net_lab.App(4)

    def edit(self, _, config):
        for entry in config['inbounds']:
            if entry['type'] == 'hachimi':
                entry['evidence_file'] = str(self.file)
                entry['users'][0]['name'] = MARKER
        for entry in config['outbounds']:
            if entry['type'] == 'hachimi':
                entry['log_report'] = {'name': MARKER, 'evidence': True}

    def note(self, name, what, source='lab_driver', kind='app_verified', ok=True, **numbers):
        self.seen.append(dict(name=name, source=source, kind=kind, ok=ok, what=what, lab_ms=round((time.monotonic() - self.start) * 1000), **numbers))

    def asked(self, name, action, what, **numbers):
        """An assertion about the application. That it does not hold is a result too."""
        try:
            action()
        except (OSError, Failure) as error:
            self.note(name, f'{what}：{type(error).__name__}', ok=False, **numbers)
        else:
            self.note(name, what, **numbers)

    def download(self, name, size, what):
        self.asked(name, lambda: self.app.bulk(True, size), what, bytes=size)

    def sealed(self):
        """Waits for what the client sends at the end of a phase. Whether it
        came is for the report to say."""
        def tail():
            clients = tool.Run(str(self.file)).report('wait')['coverage']['clients']
            return clients and clients[-1]['tail'] == 'sealed'
        try:
            wait('the end of the phase', tail, 25)
        except Failure as error:
            print(f'{self.scenario}: {error}', flush=True)

    def run(self):
        getattr(self, f'run_{self.scenario}')()
        seen = {source[0] for source in self.target.sources['tcp']}
        self.note('exit', '目标看到的来源只有出口 B', 'lab_target', 'exit_verified', seen == {net_lab.address('B')})
        self.layout.down()

    def run_download(self):
        self.download('content', MIB, '1 MiB 下载，长度和内容一致')

        def echoed():
            exchange = self.app.udp(160)
            check(sum(exchange(n) for n in range(20)) >= 15, 'the echo')
        self.asked('udp', echoed, '20 个 UDP 包至少回来 15 个')
        self.sealed()

    def run_cut(self):
        self.download('before', MIB, '中断前 1 MiB 下载，长度和内容一致')
        used = net_lab.in_use(self.layout.log)
        check(len(used) == 1, f'{len(used)} pairs in use')
        self.net.put(net_lab.CUT, 'down', 4)
        self.note('cut', '下载腿断开', 'lab_link', 'link_cut')

        def nothing():
            try:
                self.app.bulk(True, 1000, timeout=8)
            except (OSError, Failure):
                return
            raise Failure('a transfer went through')
        self.asked('outage', nothing, '断开期间新的下载没有成功')
        wait('the end of the pair', lambda: net_lab.ended(self.layout.log, used[0]), 60)
        self.net.clear()
        self.note('repaired', '下载腿恢复', 'lab_link', 'link_repaired')
        net_lab.reconnect(self.app)
        self.download('content', MIB, '恢复后新的 1 MiB 下载，长度和内容一致')
        self.sealed()

    def run_early(self):
        # Nobody can resolve it: the server has an error with the name in it.
        try:
            with net_lab.enter('client'):
                s = net_lab.socket.create_connection(('127.0.0.1', net_lab.SOCKS), 10)
            with s:
                s.settimeout(3)
                name = f'{MARKER}.test'.encode()
                s.sendall(b'\5\1\0\5\1\0\3' + bytes([len(name)]) + name + struct.pack('!H', 443))
                while s.recv(100):
                    s.sendall(MARKER.encode())
        except OSError:
            pass
        self.download('small', 1000, '1000 字节下载，长度和内容一致')
        self.sealed()
        self.download('content', MIB, '客户端被结束前的 1 MiB 下载，长度和内容一致')
        time.sleep(1)  # less than any report waits
        self.layout.processes.pop('client').stop(net_lab.signal.SIGKILL)
        self.note('killed', '客户端在最后一批上报前被结束', kind='client_killed')
        time.sleep(1)


def inside(options):
    """One run. What is in options.output afterwards is all that stays."""
    root, scenario = Path(options.work), options.scenario
    plan = dict(run_id=f'r{list(CHECKS).index(scenario) + 1}', scenario=scenario, exit='B', mode='HH', family=4, checks=list(CHECKS[scenario]), file=f'{scenario}.jsonl')
    lab, error, hidden = None, None, set()
    try:
        lab = Lab(options, scenario, root)
        lab.run()
    except Exception as e:
        error = f'{scenario}: {str(getattr(e, "output", None) or e)[-1500:]}'
    for path in (root / 'lab').glob('*.json'):
        config = json.loads(path.read_text())
        for entry in config['inbounds'] + config['outbounds']:
            if entry['type'] == 'hachimi':
                hidden |= {entry['obfs']['password'], entry.get('password') or entry['users'][0]['password']}
    for end in ('', '.1'):
        if (root / (FILE + end)).exists():
            shutil.copyfile(root / (FILE + end), Path(options.output) / (plan['file'] + end))
    (root / 'done.json').write_text(json.dumps(dict(plan=plan | dict(observations=lab.seen if lab else []), error=error, hidden=sorted(hidden))))
    return 0


def problems(report):
    """What the report of the three runs does not tell, or tells wrongly."""
    bad = [f'schema: {error}' for error in bench.invalid(report, json.loads(SCHEMA.read_text()))][:5]
    runs = {run['scenario']: run for run in report['runs']}
    if set(runs) != set(CHECKS):
        return bad + [f'the runs are {sorted(runs)}']

    def claims(run):
        return '\n'.join(finding['claim'] for finding in run['findings'])
    for scenario, run in runs.items():
        want = ('PASS', 'INCONCLUSIVE' if scenario == 'early' else 'PASS', 'NOT RUN')
        got = run['functional'], run['evidence'], run['acceptance']
        if got != want:
            bad.append(f'{scenario}: {got}, not {want}: {run["missing"]}; {claims(run)}')
        pairs = [pair for pair in run['pairs'] if pair['complete']]
        if not pairs or any(not pair['client'] for pair in pairs):
            bad.append(f'{scenario}: no pair, or one without its client: {run["pairs"]}')
        for pair in pairs:
            if set(pair['legs']) != {'up', 'down'} or any(f'{side}_open' not in leg for leg in pair['legs'].values() for side in ('client', 'server')):
                bad.append(f'{scenario}: {pair["pair"]} lacks an end of a leg')
        delivered = sum(pair['streams']['down_delivered_bytes'] or 0 for pair in pairs)
        # Of the killed client nobody can know that it got the last one.
        if delivered >= MIB if scenario == 'early' else delivered < MIB:
            bad.append(f'{scenario}: {delivered} bytes delivered, seen by both ends')
        clients = run['coverage']['clients']
        if len(clients) != 1 or clients[0]['tail'] != ('unknown' if scenario == 'early' else 'sealed') or clients[0]['gaps'] or clients[0]['dropped']:
            bad.append(f'{scenario}: {clients}')
    if 'client_end_watermark' not in runs['early']['missing'] or not any(pair['streams']['server_only'] for pair in runs['early']['pairs']):
        bad.append(f'early: nothing said of the tail: {runs["early"]["missing"]}')
    cut = runs['cut']
    if '两条腿都重新建立' not in claims(cut):
        bad.append(f'cut: no recovery: {claims(cut)}')
    quiet = {leg: ends.get('client_close', {}).get('quiet_us') or 0 for leg, ends in (cut['pairs'][0]['legs'] if cut['pairs'] else {}).items()}
    if not quiet.get('down', 0) > 20e6 > quiet.get('up', 20e6):
        bad.append(f'cut: which leg went first: {quiet}')
    first = cut['pairs'][0]['pair'] if cut['pairs'] else None
    late = [fact for fact in cut['facts'] if fact['source'] == tool.CLIENT and fact['kind'] == 'close' and fact['pair'] == first]
    if {fact['leg'] for fact in late} != {'up', 'down'} or any(fact['brought_by'] in (None, first) for fact in late):
        bad.append(f'cut: the end of the first pair was not filed under it, or not brought by another: {late}')
    return bad


def environment(binary):
    version = run(binary, 'version')
    revision = re.search(r'Revision: (\w+)', version)
    return dict(binary=version.split('\n')[0].split()[-1], binary_sha256=bench.hashlib.sha256(Path(binary).read_bytes()).hexdigest(),
                revision=revision[1] if revision else None, **{f'{name}_ref': (HERE.parent / f'{name}.ref').read_text().strip() for name in ('upstream', 'lx')},
                system=f'{platform.system()} {".".join(platform.release().split(".")[:2])} {platform.machine()}', cpus=os.cpu_count(),
                link=dict(delay_ms=net_lab.DELAY, loss_percent=1, rate_mbit=None))


def measure(options):
    output = Path(options.output)
    output.mkdir(0o700)
    server = output / 'server'
    server.mkdir(0o700)
    work = Path(tempfile.mkdtemp(prefix='hachimi-evidence-', dir='/var/tmp'))

    def one(scenario):
        root = work / scenario
        root.mkdir(0o700)
        code = net_lab.isolated(__file__, root, '--binary', options.binary, '--output', server, '--scenario', scenario)
        try:
            return json.loads((root / 'done.json').read_text())
        except OSError:
            return dict(plan=None, error=f'{scenario}: the lab ended with {code}', hidden=[])
    try:
        with net_lab.labs(len(CHECKS)) as pool:
            done = list(pool.map(one, CHECKS))
    finally:
        shutil.rmtree(work)  # nothing of the client is left from here on
    bad = [result['error'] for result in done if result['error']]
    batch = secrets.token_hex(4)
    (server / 'lab.json').write_text(json.dumps(dict(batch_id=batch, environment=environment(options.binary), runs=[result['plan'] for result in done if result['plan']]), ensure_ascii=False))
    path = output / f'hachimi-evidence-{batch}.json'
    said = [run(sys.executable, '-I', TOOL, 'export', '--lab', server / 'lab.json', '--output', path, cwd='/').strip()]
    report = json.loads(path.read_text())
    bad += problems(report)
    hidden = {MARKER, net_lab.NAME, '10.77.', *(word for result in done for word in result['hidden'])}
    for file in (path, *server.glob('*.jsonl*')):
        found = [word for word in hidden if word in file.read_text()]
        if found:
            bad.append(f'{file.name} has what must not be reported: {len(found)} of {len(hidden)}')
    for one in report['runs']:
        cost = one['coverage']['reports']
        took = max((fact['lab_ms'] for fact in one['facts'] if 'lab_ms' in fact), default=0) / 1000
        said.append(f'{one["scenario"]}: {cost["bytes"]} bytes of records in {cost["batches"]} batches and {took:.0f} s, {len(one["facts"])} facts')
        said += [f'  {finding["scope"]} ({finding["level"]}, {",".join(finding["evidence"][:6]) or "-"}): {finding["claim"]}' for finding in one['findings']]
    print('\n'.join(said))
    if os.environ.get('GITHUB_ACTIONS'):  # can be read without a login
        print('::notice title=evidence::' + '\n'.join(said)[:60000].replace('%', '%25').replace('\r', '').replace('\n', '%0A'))
    for line in bad:
        print('FAIL', line)
        if os.environ.get('GITHUB_ACTIONS'):
            text = line[:3500].replace('%', '%25').replace('\r', '').replace('\n', '%0A')
            print(f'::error title=evidence::{text}')
    net_lab.note(f'evidence: {report["summary"]["headline"]}', *report['summary']['ran'])
    print('FAIL' if bad else 'PASS')
    return bool(bad)


def self_test():
    """Reports that are wrong have to be found out; the tool tests itself."""
    check(problems(dict(tool.build('test', [tool.Run(None, dict(run_id='r1', scenario='cut')).report('r1')]))), 'a report of one run passed')
    return tool.self_test()


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--self-test', action='store_true')
    parser.add_argument('--binary', type=os.path.abspath)
    parser.add_argument('--output', type=os.path.abspath, help='a new directory')
    parser.add_argument('--scenario', choices=list(CHECKS), help=argparse.SUPPRESS)
    parser.add_argument('--work', help=argparse.SUPPRESS)
    options = parser.parse_args()
    if options.self_test:
        return self_test()
    if not options.binary or not options.output:
        parser.error('needs --binary and --output')
    options.mimic = None
    if options.work:
        return inside(options)
    if os.geteuid():
        raise SystemExit('needs root: it makes network namespaces')
    return measure(options)


if __name__ == '__main__':
    os.umask(0o077)
    sys.exit(main())
