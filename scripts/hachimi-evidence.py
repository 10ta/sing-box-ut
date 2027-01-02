#!/usr/bin/python3 -I
"""One report from the evidence_file of a hachimi server.

usage: hachimi-evidence export FILE --output REPORT.json
       hachimi-evidence export --lab LAB.json --output REPORT.json
       hachimi-evidence self-test

FILE is what evidence_file names; FILE.1, if it is there, is its beginning.
Both ends of every connection are in it: the client has sent its records to the
server. Nothing else is read, no log and nothing of the client. --lab names the
file of an experiment: which runs there were, the evidence_file of each, and
what the experiment itself saw of the application.

The report says for every run what happened, by which records (facts, e1, e2,
...), and what is missing. functional is whether the application got what it
should have, evidence whether the records are enough to tell, acceptance
whether the limits of protocol/NOTES.md hold. A missing record is never a
failure, and never a success. Names of connections and clients are the
report's own and mean nothing outside of it.
"""
import argparse
import collections
import json
import os
import re
import sys
import tempfile

SCHEMA = 'hachimi.evidence/1'
STATES = ('FAIL', 'INCONCLUSIVE', 'NOT RUN', 'PASS')  # the worst first
SERVER, CLIENT = 'server_local', 'client_authenticated'
LAB = ('lab_driver', 'lab_target')
MOST_FACTS = 2000
MISSING = {
    'client_end_watermark': '客户端的阶段封账没有送达，最后还有没有记录不知道',
    'client_records': '没有客户端的记录',
    'client_gaps': '客户端的记录中间有缺口',
    'client_stream': '有的流只有服务端的记录',
    'server_stream': '有的流只有客户端的记录',
    'server_gaps': '服务端文件有缺口',
    'server_leg': '服务端缺一条腿的记录',
    'conflict': '同一编号有两种内容',
    'ambiguous': '分不清属于哪条连接',
    'application_check': '没有人核对过应用收到的内容',
    'client_ip_observer': '没有客户端链路上的 IP 计数',
}
NEXT = {
    'client_end_watermark': '保持连接约 10 秒，等客户端封账后再导出',
    'client_records': '确认客户端开了 log_report.evidence，且连的是开了 evidence_file 的入站',
    'client_gaps': '等下一次连接补发后再导出；仍缺就看 dropped',
    'client_stream': '等客户端下一批记录送达后再导出',
    'server_stream': '确认两个入站写的是同一个 evidence_file',
    'server_gaps': '连同 .1 一起导出，期间不要清理文件',
    'server_leg': '确认两个入站写的是同一个 evidence_file',
    'conflict': '保留原文件，查是不是两个客户端用了同一个编号',
    'ambiguous': '保留原文件，减少同时连接的客户端后重测',
    'application_check': '在实验网里重跑，由实验核对内容',
    'client_ip_observer': '在受控的客户端链路上补采 IP 计数',
}


class Refused(Exception):
    pass


# ---- reading ----

def read(path):
    """The lines of a file in order, and how many make no sense. What follows
    the last line feed is still being written."""
    lines, bad = [], 0
    for name in (path + '.1', path):
        if name != path and not os.path.exists(name):
            continue
        with open(name, encoding='utf-8', errors='replace') as f:
            text = f.read()
        for line in text.split('\n')[:-1]:
            try:
                value = json.loads(line)
                record = value['rec']
                good = (isinstance(value['i'], int) and isinstance(value['t_us'], int) and value['source'] in (SERVER, CLIENT)
                        and isinstance(value['epoch'], str) and isinstance(record['kind'], str) and isinstance(record['t_us'], int)
                        and (value['source'] == SERVER or isinstance(value['client'], str)))
            except (ValueError, KeyError, TypeError):
                good = False
            if good:
                lines.append(value)
            else:
                bad += 1
    return lines, bad


def ranges(numbers):
    """[1, 2, 3, 7] -> [[1, 3], [7, 7]]"""
    result = []
    for n in sorted(numbers):
        if result and n == result[-1][1] + 1:
            result[-1][1] = n
        else:
            result.append([n, n])
    return result


class Epoch:
    """The records of one process, each once."""

    def __init__(self, name):
        self.name, self.records, self.facts = name, {}, {}
        self.duplicates, self.conflicts, self.expected, self.heads = 0, [], 0, []
        self.index = None

    def add(self, line):
        record = line['rec']
        seq = record.get('seq', 0)
        if not seq:
            self.heads.append(line)
            self.expected = max(self.expected, record.get('n', {}).get('last', 0))
            return
        known = self.records.get(seq)
        if known is None:
            self.records[seq], self.index = line, None
        elif known['rec'] == record:
            self.duplicates += 1
        elif seq not in self.conflicts:
            self.conflicts.append(seq)
        self.expected = max(self.expected, seq)

    def gaps(self):
        return ranges(set(range(1, self.expected + 1)) - set(self.records))

    def of(self, kind, c=None):
        if self.index is None:
            self.index = collections.defaultdict(list)
            for _, line in sorted(self.records.items()):
                record = line['rec']
                self.index[record['kind'], None].append(line)
                if 'c' in record:
                    self.index[record['kind'], record['c']].append(line)
        return self.index.get((kind, c), [])


def number(line, name):
    return line['rec'].get('n', {}).get(name)


def word(line, name):
    return line['rec'].get('s', {}).get(name)


# ---- one run ----

class Run:
    def __init__(self, path, plan=None):
        self.plan, self.facts, self.findings, self.missing = plan or {}, [], [], []
        self.lines, self.bad = read(path) if path else ([], 0)
        self.servers, self.clients = {}, {}
        scopes = collections.defaultdict(set)
        self.numbers = collections.defaultdict(set)
        for line in self.lines:
            self.numbers[line['epoch']].add(line['i'])
            server = self.servers.setdefault(line['epoch'], Epoch(f'se{len(self.servers) + 1}'))
            if line['source'] == SERVER:
                server.add(line)
            else:
                scopes[line['client']].add((line['epoch'], line['scope']))
                self.clients.setdefault(line['client'], Epoch(f'ce{len(self.clients) + 1}')).add(line)
        # One run of a client has one password: two at one server are two
        # clients that claim the same number.
        self.ambiguous = {client for client, seen in scopes.items() if len(seen) > len({epoch for epoch, _ in seen})}
        self.pair()

    def miss(self, *names):
        self.missing += [name for name in names if name not in self.missing]

    def pair(self):
        """The server's connections, each pair once, with the client's name for
        it. The order is that of the server."""
        self.pairs = []
        for epoch, server in self.servers.items():
            opened = collections.defaultdict(list)
            for line in server.of('open'):
                opened[line['rec']['c']].append(line)
            links = collections.defaultdict(list)
            for line in server.of('link'):
                links[line['rec']['c']].append(line)
            for c, lines in opened.items():
                who = {(line['client'], word(line, 'there')) for line in links[c]}
                legs = [line['rec']['leg'] for line in lines]
                pair = dict(name=f'p{len(self.pairs) + 1}', c=c, server=server, epoch=epoch, opened=lines, links=links[c], client=None, there=None,
                            clear=len(who) <= 1 and len(legs) == len(set(legs)))
                if len(who) == 1:
                    client, there = who.pop()
                    pair |= dict(client=self.clients.get(client), there=there, clear=pair['clear'] and client not in self.ambiguous)
                self.pairs.append(pair)
        self.by_name = {(pair['epoch'], pair['c']): pair for pair in self.pairs}
        taken = collections.Counter((id(pair['client']), pair['there']) for pair in self.pairs if pair['client'])
        for pair in self.pairs:
            if pair['client'] and taken[id(pair['client']), pair['there']] > 1:
                pair['clear'] = False  # one name, two connections

    # ---- facts ----

    def fact(self, line, pair=None):
        """Notes a record under a number of the report's and returns that."""
        epoch = self.servers[line['epoch']] if line['source'] == SERVER else self.clients[line['client']]
        record = line['rec']
        if record['seq'] in epoch.facts:
            return epoch.facts[record['seq']]
        entry = dict(id=f'e{len(self.facts) + 1}', source=line['source'], epoch=epoch.name, seq=record['seq'], t_us=record['t_us'], received_us=line['t_us'],
                     pair=pair['name'] if pair else None, leg=record.get('leg'), kind=record['kind'])
        if line['source'] == CLIENT:
            entry['brought_by'] = self.by_name.get((line['epoch'], line.get('via')), {}).get('name')
        entry |= dict(numbers=record.get('n', {}), words={name: value for name, value in record.get('s', {}).items() if name != 'there'})
        self.facts.append(entry)
        epoch.facts[record['seq']] = entry['id']
        return entry['id']

    def observed(self, observation):
        self.facts.append(dict(id=f'e{len(self.facts) + 1}', pair=None, leg=None, epoch='lab', seq=None, **observation))
        return self.facts[-1]['id']

    def finding(self, scope, claim, level, evidence, missing=()):
        self.findings.append(dict(scope=scope, claim=claim, level=level, evidence=evidence, missing=list(missing), next=[NEXT[name] for name in missing]))

    # ---- what a pair says ----

    def describe(self, pair):
        name, client, server = pair['name'], pair['client'], pair['server']
        legs, missing = {}, []
        theirs = [line for line in client.of('open', pair['there'])] if client and pair['clear'] else []
        ends = [line for line in client.of('close', pair['there'])] if client and pair['clear'] else []
        for side, lines in (('server', pair['opened']), ('client', theirs)):
            for line in lines:
                legs.setdefault(line['rec']['leg'], {})[f'{side}_open'] = self.fact(line, pair)
        for side, lines in (('server', server.of('close', pair['c'])), ('client', ends)):
            for line in lines:
                legs.setdefault(line['rec']['leg'], {})[f'{side}_close'] = dict(fact=self.fact(line, pair), by=word(line, 'by'), reason=word(line, 'reason'), quiet_us=number(line, 'quiet_us'))
        for line in [*pair['links'], *server.of('pair', pair['c']), *(line for kind in ('pair', 'path', 'seal') if theirs for line in client.of(kind, pair['there']))]:
            self.fact(line, pair)
        whole = set(legs) in ({'both'}, {'up', 'down'})
        if not whole:
            missing.append('server_leg')
            if set(legs) <= {'up', 'down'}:
                self.finding(name, f'只有一条腿：{"、".join(legs)}；配对没有完成，不算恢复', 'direct', [self.fact(line, pair) for line in pair['opened']])
        if not pair['clear']:
            missing.append('ambiguous')
        elif not client:
            missing.append('client_records')
        result = dict(pair=name, client=client.name if client and pair['clear'] else None, legs=legs, complete=whole,
                      switches={leg: len([line for line in client.of('path', pair['there']) if line['rec']['leg'] == leg]) for leg in legs} if theirs else None,
                      streams=self.streams(pair, missing), ledger=self.ledger(pair))
        self.miss(*missing)
        return result

    def streams(self, pair, missing):
        """TCP connections, as both ends saw them. Equal numbers mean one
        stream: the ID is that of the upload connection at both ends."""
        client = pair['client'] if pair['clear'] else None
        ours = {number(line, 'ref'): line for line in pair['server'].of('stream', pair['c'])}
        theirs = {number(line, 'ref'): line for line in client.of('stream', pair['there'])} if client else {}
        both, rows = sorted(ours.keys() & theirs.keys()), []
        delivered = collections.Counter()
        for ref in both:
            o, t = ours[ref], theirs[ref]
            row = dict(up=(number(t, 'up_bytes'), number(o, 'up_bytes')), down=(number(o, 'down_bytes'), number(t, 'down_bytes')))
            facts = [self.fact(t, pair), self.fact(o, pair)]
            delivered += collections.Counter(up=row['up'][1], down=row['down'][1])
            ends = word(t, 'end'), word(o, 'end')
            for leg, (sent, got) in row.items():
                if got > sent:
                    self.finding(pair['name'], f'流 {ref} {leg}：收到 {got} 字节，多于对端记录的 {sent}；两端记录矛盾', 'direct', facts, ['conflict'])
                    missing.append('conflict')
            lost = row['down'][0] - row['down'][1]
            if ends[0] == 'eof' and (lost > 0 or ends[1] in ('interrupted_as_eof', 'error')):
                claim = f'流 {ref} 的下载对应用像是正常结束，其实不完整：服务端写出 {row["down"][0]} 字节，客户端读到 {row["down"][1]} 字节，服务端结束方式 {ends[1]}'
                self.finding(f'{pair["name"]}/down', claim, 'corroborated', facts)
                self.broken = True
            elif ends[0] not in ('eof', 'open') or ends[1] not in ('complete',):
                self.finding(pair['name'], f'流 {ref} 没有正常结束：客户端 {ends[0]}，服务端 {ends[1]}；服务端写出 {row["down"][0]} 字节，客户端读到 {row["down"][1]} 字节',
                             'corroborated', facts)
            rows.append(facts)
        # A record that the limit has left out is counted, and not missing. A
        # stream that got no answer need never have been whole at the server.
        left_out = {who: max([number(line, 'streams_omitted') or 0 for (side, _), line in self.totals(pair).items() if side == who], default=0) for who in ('client', 'server')}
        alone = [theirs[ref] for ref in sorted(theirs.keys() - ours.keys())]
        silent = [line for line in alone if not number(line, 'down_bytes') and number(line, 'reply_us') is None]
        if client and len(ours.keys() - theirs.keys()) > left_out['client']:
            missing.append('client_stream')
        if len(alone) - len(silent) > left_out['server']:
            missing.append('server_stream')
        if silent:
            self.finding(pair['name'], f'{len(silent)} 条流在客户端没有得到任何回应，服务端也没有它们的记录', 'direct', [self.fact(line, pair) for line in silent[:20]])
        for line in [*(ours[ref] for ref in sorted(ours.keys() - theirs.keys())), *(theirs[ref] for ref in sorted(theirs.keys() - ours.keys()))]:
            self.fact(line, pair)
        if both and delivered:
            self.finding(pair['name'], f'{len(both)} 条流两端都有记录：上传送达 {delivered["up"]} 字节，下载送达 {delivered["down"]} 字节', 'corroborated',
                         [fact for facts in rows[:20] for fact in facts])
        return dict(both=len(both), server_only=len(ours.keys() - theirs.keys()), client_only=len(theirs.keys() - ours.keys()),
                    not_recorded=max([number(line, 'streams_omitted') or 0 for line in self.totals(pair).values()], default=0),
                    up_delivered_bytes=delivered['up'] if both else None, down_delivered_bytes=delivered['down'] if both else None)

    @staticmethod
    def totals(pair):
        """{(side, leg): the last totals}"""
        result = {}
        for side, epoch, c in (('server', pair['server'], pair['c']), ('client', pair['client'] if pair['clear'] else None, pair['there'])):
            for line in sorted((line for kind in ('sum', 'close') for line in epoch.of(kind, c)), key=lambda line: line['rec']['seq']) if epoch else ():
                result[side, line['rec']['leg']] = line
        return result

    def ledger(self, pair):
        """What each end has counted, side by side. They are not taken at the
        same moment: the difference of two columns is not a loss."""
        rows = []
        for (side, leg), line in sorted(self.totals(pair).items()):
            rows.append(dict(side=side, leg=leg, fact=self.fact(line, pair), counter_kind='total',
                             **{name: value for name, value in line['rec']['n'].items() if name not in ('life_us', 'quiet_us')}))
        return rows

    # ---- the run ----

    def coverage(self):
        clients, clocks = [], []
        for key, epoch in self.clients.items():
            pairs = [pair for pair in self.pairs if pair['client'] is epoch]
            gaps, last = epoch.gaps(), epoch.heads[-1]['rec']['n'] if epoch.heads else {}
            seals = epoch.of('seal')
            # Business after the last seal: whatever it was, its end is not known.
            later = [line for kind in ('stream', 'sum', 'pair') for line in epoch.of(kind) if seals and line['rec']['seq'] > seals[-1]['rec']['seq']]
            used = [pair for pair in pairs if pair['server'].of('stream', pair['c'])]
            sealed = bool(seals) and not later and not gaps and (not used or used[-1]['there'] == seals[-1]['rec']['c'] and not self.beyond(used[-1], seals[-1]))
            if epoch.heads:
                # A batch arrives after it was sent: this much is the most that
                # the two clocks are apart. The least is not known.
                offset = min(line['t_us'] - line['rec']['t_us'] for line in epoch.heads)
                walls = [line['rec']['n']['wall_ms'] * 1000 - line['rec']['t_us'] for line in epoch.heads if 'wall_ms' in line['rec']['n']]
                clocks.append(dict(epoch=epoch.name, ahead_of_server_at_most_us=offset, error_us=None, wall_clock_moved_ms=(max(walls) - min(walls)) // 1000 if walls else None))
            clients.append(dict(epoch=epoch.name, records=len(epoch.records), last_expected=epoch.expected, last_seen=max(epoch.records, default=0), gaps=gaps,
                                dropped=last.get('dropped'), retries=last.get('retries'), duplicates=epoch.duplicates, conflicts=len(epoch.conflicts),
                                tail='sealed' if sealed else 'unknown'))
            if not sealed:
                self.miss('client_end_watermark')
            if gaps:
                self.miss('client_gaps')
            if epoch.conflicts:
                self.miss('conflict')
            if key in self.ambiguous:
                self.miss('ambiguous')
        gaps = {self.servers[epoch].name: ranges(set(range(1, max(seen) + 1)) - seen) for epoch, seen in self.numbers.items()}
        if any(gaps.values()) or self.bad:
            self.miss('server_gaps')
        received = [line for epoch in self.servers.values() for line in epoch.of('received')]
        cost = dict(batches=len(received), bytes=sum(number(line, 'bytes') for line in received), refused_records=sum(number(line, 'bad') for line in received))
        if cost['refused_records']:
            self.miss('client_gaps')
        return dict(clients=clients, server_gaps={name: gap for name, gap in gaps.items() if gap}, unreadable_lines=self.bad, clocks=clocks, reports=cost,
                    wire_observed=False)

    def beyond(self, pair, seal):
        """Whether the server knows of business that the client's last seal
        does not count: the client has gone on after it."""
        totals = [line for (side, _), line in self.totals(pair).items() if side == 'server']
        for name, recorded in (('streams', len(pair['server'].of('stream', pair['c']))), ('udp_sessions', 0)):
            if max([recorded, *(number(line, name) or 0 for line in totals)]) > number(seal, name):
                return True
        return False

    def application(self):
        """functional, from what the experiment saw. Records alone do not say
        what an application should have got."""
        planned, seen = self.plan.get('checks', []), {one['name']: one for one in self.plan.get('observations', [])}
        facts = {name: self.observed(one) for name, one in seen.items()}
        wrong = [name for name, one in seen.items() if not one['ok']]
        absent = [name for name in planned if name not in seen]
        for name in wrong:
            self.finding('application', f'应用校验没通过：{seen[name]["what"]}', 'direct', [facts[name]])
        if wrong or self.broken:
            return 'FAIL'
        if not planned:
            self.miss('application_check')
            return 'INCONCLUSIVE'
        if absent:
            return 'NOT RUN' if len(absent) == len(planned) else 'INCONCLUSIVE'
        self.finding('application', '应用校验通过：' + '；'.join(one['what'] for one in seen.values()), 'direct', list(facts.values()))
        return 'PASS'

    def recovery(self, pairs):
        """A pair that broke off, and one of the same client after it that is
        complete and has carried business both ends know of."""
        for i, pair in enumerate(pairs):
            closes = [leg[key] for leg in pair['legs'].values() for key in ('server_close', 'client_close') if key in leg]
            lost = [close for close in closes if close['by'] in ('timeout', 'network') or close['reason'] in ('idle_timeout', 'silent')]
            if not lost:
                continue
            good = next((other for other in pairs[i + 1:] if other['client'] and other['client'] == pair['client'] and other['complete'] and other['streams']['both']
                         and (other['streams']['down_delivered_bytes'] or other['streams']['up_delivered_bytes'])), None)
            facts = [close['fact'] for close in lost]
            quiet = [f'{leg} {ends["client_close"]["quiet_us"] / 1e6:.0f} 秒' for leg, ends in sorted(pair['legs'].items()) if ends.get('client_close', {}).get('quiet_us') is not None]
            reasons = '、'.join(sorted({f'{close["by"]}/{close["reason"]}' for close in lost})) + (f'；断开时客户端已多久没收到包：{"，".join(quiet)}' if quiet else '')
            if good:
                opened = [leg[key] for leg in good['legs'].values() for key in ('client_open', 'server_open') if key in leg]
                self.finding(good['pair'], f'{pair["pair"]} 中断（{reasons}）后，{good["pair"]} 两条腿都重新建立，并有两端都记下的新业务', 'corroborated', facts + opened)
            else:
                self.finding(pair['pair'], f'{pair["pair"]} 中断（{reasons}），之后没有证据证明业务恢复', 'unknown', facts, ['client_records'] if not pair['client'] else [])

    def report(self, name):
        self.broken = False
        pairs = [self.describe(pair) for pair in self.pairs]
        theirs = {(id(pair['client']), pair['there']): pair for pair in self.pairs if pair['client']}
        for epoch in (*self.servers.values(), *self.clients.values()):
            for kind in ('start', 'config', 'fail'):
                for line in epoch.of(kind):
                    self.fact(line, theirs.get((id(epoch), line['rec'].get('c'))))
        failed = [fact for fact in self.facts if fact['kind'] == 'fail']
        if failed:
            self.finding('connect', f'{len(failed)} 次连接尝试失败：' + '、'.join(sorted({f'{fact["leg"]} {fact["words"]["stage"]}/{fact["words"]["reason"]}' for fact in failed})), 'direct',
                         [fact['id'] for fact in failed[:20]])
        self.recovery(pairs)
        coverage, functional = self.coverage(), self.application()
        if not self.pairs:
            self.miss('client_records')
        if self.plan and not self.lines:
            functional = 'NOT RUN' if functional != 'FAIL' else functional
        blocking = [name for name in self.missing if name != 'application_check']
        evidence = 'NOT RUN' if not self.lines else 'INCONCLUSIVE' if blocking else 'PASS'
        if blocking:
            self.finding('records', '记录不完整：' + '；'.join(MISSING[name] for name in blocking) + '。这不代表业务失败', 'direct', [], blocking)
        # Never a part of what is asked of the records: nobody observes it here.
        self.finding('overhead', '没有 IP 层的计数，不能给出总开销', 'unknown', [], ['client_ip_observer'])
        keep = {one for finding in self.findings for one in finding['evidence']}
        spare = [fact for fact in self.facts if fact['id'] not in keep]
        cut = max(0, min(len(spare), len(self.facts) - MOST_FACTS))
        gone = {fact['id'] for fact in spare[:cut]}
        return dict(run_id=name, **{key: self.plan.get(key) for key in ('scenario', 'exit', 'mode', 'family')}, functional=functional, evidence=evidence, acceptance='NOT RUN',
                    coverage=coverage, pairs=pairs, findings=self.findings, missing=self.missing,
                    facts=[fact for fact in self.facts if fact['id'] not in gone], facts_omitted=len(gone))


# ---- the report ----

def worst(states):
    states = list(states)
    return next((state for state in STATES if state in states), 'NOT RUN')


def build(batch, runs, environment=None):
    states = {key: worst(run[key] for run in runs) for key in ('functional', 'evidence', 'acceptance')}
    undecided = [f'{run["run_id"]}：{MISSING[name]}' for run in runs for name in run['missing']]
    failed = [f'{run["run_id"]}：{finding["claim"]}' for run in runs if run['functional'] == 'FAIL' for finding in run['findings']
              if finding['scope'] == 'application' or '其实不完整' in finding['claim']]
    passed = {'PASS': '业务校验通过', 'FAIL': '业务校验没通过', 'INCONCLUSIVE': '业务是否正确没有核对', 'NOT RUN': '没有业务校验'}[states['functional']]
    complete = {'PASS': '两端记录完整，可以对账', 'FAIL': '记录有错', 'INCONCLUSIVE': '记录不完整，缺的部分不能下结论', 'NOT RUN': '没有记录'}[states['evidence']]
    following = next((NEXT[name] for run in runs for name in run['missing']), '补采客户端链路的 IP 计数，才能算总开销')
    report = dict(schema=SCHEMA, batch_id=batch, environment=environment or {}, summary=dict(
        **states, headline=f'{passed}；{complete}。', counts=dict(
            planned=len(runs), executed=len([run for run in runs if run['functional'] != 'NOT RUN']), valid=len([run for run in runs if run['evidence'] == 'PASS']),
            failed=len([run for run in runs if run['functional'] == 'FAIL']), not_run=len([run for run in runs if run['functional'] == 'NOT RUN'])),
        ran=[f'{run["run_id"]}：{run["scenario"] or "现场"}，{len(run["pairs"])} 对连接，业务 {run["functional"]}，记录 {run["evidence"]}' for run in runs],
        not_met=failed, undecided=undecided, next=following), runs=runs)
    verify(report)
    return report


def verify(report):
    """The report agrees with itself and has nothing that tells who or where."""
    for key in ('functional', 'evidence', 'acceptance'):
        if report['summary'][key] != worst(run[key] for run in report['runs']):
            raise Refused(f'the summary says something else than the runs: {key}')
    names = [run['run_id'] for run in report['runs']]
    if len(names) != len(set(names)) or not names:
        raise Refused(f'run IDs: {names}')
    for run in report['runs']:
        known = {fact['id'] for fact in run['facts']}
        if len(known) != len(run['facts']):
            raise Refused(f'{run["run_id"]}: a number of a fact twice')
        for finding in run['findings']:
            if set(finding['evidence']) - known or finding['level'] in ('direct', 'corroborated') and not finding['evidence'] and not finding['missing']:
                raise Refused(f'{run["run_id"]}: evidence that is not there: {finding}')
    if hit := re.search(r'\b(?:\d{1,3}\.){3}\d{1,3}\b|\[?[0-9a-f]{1,4}::|\b[0-9a-f]{16,}\b', json.dumps(report | dict(environment=None), ensure_ascii=False)):
        raise Refused(f'an address or an ID: {hit[0]}')


def export(options):
    if bool(options.file) == bool(options.lab):
        raise Refused('needs either FILE or --lab')
    if options.file:
        if not os.path.exists(options.file) and not os.path.exists(options.file + '.1'):
            raise Refused(f'no such file: {options.file}')
        report = build('field', [Run(options.file).report('r1')])
    else:
        with open(options.lab, encoding='utf-8') as f:
            lab = json.load(f)
        base, runs = os.path.dirname(os.path.abspath(options.lab)), []
        for plan in lab['runs']:
            path = os.path.join(base, plan['file'])
            runs.append(Run(path if os.path.exists(path) else None, plan).report(plan['run_id']))
        report = build(lab['batch_id'], runs, lab.get('environment'))
    with open(os.open(options.output, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), 'w', encoding='utf-8') as f:
        json.dump(report, f, ensure_ascii=False, indent=1)
        f.write('\n')
    summary = report['summary']
    print(f'{summary["headline"]}\n业务 {summary["functional"]}，记录 {summary["evidence"]}，性能验收 {summary["acceptance"]}')
    for title, lines in (('运行', summary['ran']), ('未达标', summary['not_met']), ('不能判断', summary['undecided'])):
        for line in lines:
            print(f'{title}：{line}')
    print(f'下一步：{summary["next"]}')
    return 0


# ---- self-test ----

class Story:
    """Writes what a server would, with a client that reports."""

    def __init__(self):
        self.lines, self.seq = [], collections.Counter()
        self.epoch, self.clock = 'a' * 16, 0

    def line(self, source, record, **more):
        self.clock += 1000
        self.lines.append(dict(i=len(self.lines) + 1, t_us=self.clock, source=source, epoch=self.epoch, **more, rec=record))

    def record(self, who, kind, c=None, leg=None, n=None, s=None):
        self.seq[who] += 1
        record = dict(seq=self.seq[who], t_us=self.clock, kind=kind)
        return record | {key: value for key, value in dict(c=c, leg=leg, n=n, s=s).items() if value is not None}

    def server(self, kind, *rest, **more):
        self.line(SERVER, self.record(self.epoch, kind, *rest), **more)

    def client(self, *records, who='b' * 16, scope='u1', via='5' * 8, last=None):
        """One batch."""
        head = dict(t_us=self.clock, kind='batch', n=dict(last=self.seq[who] if last is None else last, dropped=0, retries=0, wall_ms=self.clock // 1000))
        for record in (head, *records):
            self.line(CLIENT, record, scope=scope, client=who, via=via)
        self.server('received', None, None, dict(records=len(records), bytes=100, bad=0, waited_us=0), scope=scope, client=who)

    def pair(self, c, there, who='b' * 16, scope='u1', size=1 << 20, close=None, seal=True, up='complete', down='eof', got=None):
        """A pair with one download; returns the client's records."""
        for leg in ('up', 'down'):
            self.server('open', c, leg, dict(auth_us=5))
        self.server('link', c, 'up', None, dict(there=there), scope=scope, client=who)
        self.server('pair', c, 'down')
        stream = dict(ref=0, up_bytes=9, down_bytes=size, open_us=5)
        self.server('stream', c, 'both', stream, dict(end=up))
        one = lambda *record: self.record(who, *record)  # noqa: E731
        records = [one('open', there, 'up', dict(quic_us=5, auth_us=5)), one('open', there, 'down', dict(quic_us=5, auth_us=5)), one('pair', there, 'up'),
                   one('stream', there, 'both', stream | dict(down_bytes=size if got is None else got), dict(end=down))]
        if close:
            for leg in ('down', 'up'):
                self.server('close', c, leg, dict(app_tx=size), dict(by=close[0], reason=close[1]))
                records.append(one('close', there, leg, dict(app_rx=size), dict(by=close[0], reason=close[1])))
        elif seal:
            records += [one('sum', there, 'up', dict(app_tx=9, streams_omitted=0)), one('sum', there, 'down', dict(app_rx=size)), one('seal', there, 'both', dict(streams=1, udp_sessions=0))]
        return records


def self_test():
    c1, c2, t1, t2 = (digit * 8 for digit in '5678')
    checks = dict(scenario='download', exit='B', mode='HH', family=4, checks=['content'],
                  observations=[dict(name='content', source='lab_driver', kind='app_verified', ok=True, what='1 MiB 下载内容一致', bytes=1 << 20)])

    def told(story, plan=checks):
        with tempfile.TemporaryDirectory() as directory:
            path = os.path.join(directory, 'evidence.jsonl')
            with open(path, 'w') as f:
                f.writelines(json.dumps(line) + '\n' for line in story.lines)
            report = build('test', [Run(path, plan).report('r1')])
        return report, report['runs'][0]

    def claims(run):
        return '\n'.join(finding['claim'] for finding in run['findings'])

    good = Story()
    records = good.pair(c1, t1)
    good.client(*records)
    report, run = told(good)
    assert (run['functional'], run['evidence'], run['acceptance']) == ('PASS', 'PASS', 'NOT RUN'), run['missing']
    assert run['pairs'][0]['streams']['down_delivered_bytes'] == 1 << 20 and set(run['pairs'][0]['legs']) == {'up', 'down'}
    assert run['coverage']['clients'][0]['tail'] == 'sealed' and run['coverage']['clocks'][0]['error_us'] is None
    assert not any(value in json.dumps(report) for value in (c1, t1, 'a' * 16, 'b' * 16, 'u1'))

    _, run = told(good, None)  # in the field nobody has checked the content
    assert (run['functional'], run['evidence']) == ('INCONCLUSIVE', 'PASS') and run['missing'] == ['application_check']

    # The confirmation got lost: the same batch twice, and the two out of order.
    for batches in ((records, records), (records[4:], records), (records[3:], records[:3])):
        story = Story()
        story.pair(c1, t1)
        for batch in batches:
            story.client(*batch, last=len(records))
        _, run = told(story)
        assert (run['functional'], run['evidence']) == ('PASS', 'PASS') and run['pairs'][0]['streams']['both'] == 1, run['missing']
        assert run['coverage']['clients'][0]['duplicates'] == sum(map(len, batches)) - len(records)

    def unsure(name, *batches, last=None, **pair):
        story = Story()
        made = story.pair(c1, t1, **pair)
        for batch in batches:
            story.client(*(made[i] for i in batch), last=last or len(made))
        _, run = told(story)
        assert (run['functional'], run['evidence']) == ('PASS', 'INCONCLUSIVE') and name in run['missing'], (name, run['evidence'], run['missing'])
        assert '不代表业务失败' in claims(run)
        return run
    run = unsure('client_end_watermark', range(4), seal=False)  # no gap, and yet no end
    assert run['coverage']['clients'][0]['gaps'] == [] and run['pairs'][0]['streams']['both'] == 1
    unsure('client_gaps', [0, 1, 3, 4, 5, 6])
    unsure('client_gaps', range(7), last=9)  # announced, never seen
    run = unsure('client_stream', range(3))
    assert run['pairs'][0]['streams']['server_only'] == 1
    story = Story()  # sealed, and then one more that only the server knows of
    story.client(*story.pair(c1, t1))
    story.server('stream', c1, 'both', dict(ref=4, up_bytes=9, down_bytes=5, open_us=5), dict(end='complete'))
    _, run = told(story)
    assert run['coverage']['clients'][0]['tail'] == 'unknown' and {'client_stream', 'client_end_watermark'} <= set(run['missing']), run['missing']
    # One that nobody answered is no gap, one that was answered is; one that
    # the limit left out on either side is none.
    for more, missing in ((dict(), False), (dict(down_bytes=7, reply_us=3), True)):
        story = Story()
        made = story.pair(c1, t1, seal=False)
        made.append(story.record('b' * 16, 'stream', t1, 'both', dict(ref=8, up_bytes=9, down_bytes=0, open_us=5) | more, dict(end='error')))
        made.append(story.record('b' * 16, 'seal', t1, 'both', dict(streams=2, udp_sessions=0)))
        story.client(*made)
        _, run = told(story)
        assert ('server_stream' in run['missing']) == missing == (run['evidence'] != 'PASS') and ('没有得到任何回应' in claims(run)) != missing, run['missing']
    story = Story()
    made = story.pair(c1, t1, seal=False)
    story.server('stream', c1, 'both', dict(ref=4, up_bytes=9, down_bytes=5, open_us=5), dict(end='complete'))
    made.append(story.record('b' * 16, 'sum', t1, 'up', dict(app_tx=18, streams=2, streams_omitted=1)))
    made.append(story.record('b' * 16, 'seal', t1, 'both', dict(streams=2, udp_sessions=0)))
    story.client(*made)
    _, run = told(story)
    assert run['evidence'] == 'PASS' and run['pairs'][0]['streams']['not_recorded'] == 1, run['missing']
    story = Story()
    story.pair(c1, t1)
    _, run = told(story)
    assert run['evidence'] == 'INCONCLUSIVE' and 'client_records' in run['missing'] and run['pairs'][0]['legs']['down']['server_open']

    # The same number, something else: the first stays.
    story = Story()
    made = story.pair(c1, t1)
    story.client(*made)
    story.client(made[3] | dict(n=made[3]['n'] | dict(down_bytes=1)))
    _, run = told(story)
    assert run['evidence'] == 'INCONCLUSIVE' and 'conflict' in run['missing'] and run['pairs'][0]['streams']['down_delivered_bytes'] == 1 << 20

    # The next pair brings what the first could not send: it stays the first's.
    story = Story()
    first = story.pair(c1, t1, close=('timeout', 'idle_timeout'), up='error', down='error', got=1000)
    second = story.pair(c2, t2)
    story.client(*first, *second, via=c2)
    _, run = told(story)
    assert run['evidence'] == 'PASS' and len(run['pairs']) == 2, run['missing']
    assert run['pairs'][0]['legs']['down']['client_close']['by'] == 'timeout' and 'client_close' not in run['pairs'][1]['legs']['down']
    late = [fact for fact in run['facts'] if fact['kind'] == 'close' and fact['source'] == CLIENT]
    assert len(late) == 2 and all(fact['pair'] == 'p1' and fact['brought_by'] == 'p2' for fact in late)
    assert 'p2 两条腿都重新建立' in claims(run) and '没有正常结束' in claims(run)

    # Half a pair is no recovery, and neither is a pair nobody has used.
    for half in (True, False):
        story = Story()
        first = story.pair(c1, t1, close=('timeout', 'idle_timeout'))
        story.server('open', c2, 'up', dict(auth_us=5))
        story.server('link', c2, 'up', None, dict(there=t2), scope='u1', client='b' * 16)
        if not half:
            story.server('open', c2, 'down', dict(auth_us=5))
        story.client(*first, via=c2)
        _, run = told(story)
        assert '没有证据证明业务恢复' in claims(run) and '重新建立' not in claims(run), claims(run)
        assert run['evidence'] == 'INCONCLUSIVE' and ('server_leg' in run['missing']) == half

    # Two clients with one password, each its own; and two that claim one number.
    story = Story()
    for c, there, who in ((c1, t1, 'b' * 16), (c2, t1, 'c' * 16)):
        story.client(*story.pair(c, there, who=who), who=who, via=c)
    _, run = told(story)
    assert run['evidence'] == 'PASS' and [pair['client'] for pair in run['pairs']] == ['ce1', 'ce2'], run['missing']
    story = Story()
    story.client(*story.pair(c1, t1))
    story.seq['b' * 16] = 0
    story.client(*story.pair(c2, t2, scope='u2'), scope='u2', via=c2)
    _, run = told(story)
    assert run['evidence'] == 'INCONCLUSIVE' and 'ambiguous' in run['missing'] and not any(pair['client'] for pair in run['pairs'])

    # A download that looks complete and is not fails, whatever else passed.
    for what in (dict(up='interrupted_as_eof'), dict(got=1000)):
        story = Story()
        story.client(*story.pair(c1, t1, **what))
        report, run = told(story)
        assert run['functional'] == 'FAIL' and '其实不完整' in report['summary']['not_met'][0]
    wrong = checks | dict(observations=[checks['observations'][0] | dict(ok=False)])
    assert told(good, wrong)[1]['functional'] == 'FAIL'
    assert told(good, checks | dict(observations=[]))[1]['functional'] == 'NOT RUN'
    assert told(Story())[1]['evidence'] == 'NOT RUN'

    # A file that somebody emptied, and a line that is being written.
    story = Story()
    story.client(*story.pair(c1, t1))
    story.lines = story.lines[2:]
    _, run = told(story)
    assert 'server_gaps' in run['missing'] and run['coverage']['server_gaps'] == {'se1': [[1, 2]]}
    with tempfile.TemporaryDirectory() as directory:
        path = os.path.join(directory, 'evidence.jsonl')
        lines = [json.dumps(line) + '\n' for line in good.lines]
        with open(path + '.1', 'w') as f:
            f.writelines(lines[:5])
        with open(path, 'w') as f:
            f.write(''.join(lines[5:]) + '{"i":')
        run = Run(path, checks)
        assert len(run.lines) == len(lines) and not run.bad
        with open(path, 'a') as f:
            f.write('\n')
        assert Run(path).bad == 1

    for broken in (lambda r: r['summary'].update(functional='FAIL'), lambda r: r['runs'][0]['findings'][0].update(evidence=['e999']),
                   lambda r: r['summary'].update(headline='192.0.2.1'), lambda r: r['runs'].append(r['runs'][0])):
        report, _ = told(good)
        broken(report)
        try:
            verify(report)
        except Refused:
            continue
        raise AssertionError('a broken report passed')
    print('PASS')
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest='command', required=True)
    command = commands.add_parser('export')
    command.add_argument('file', nargs='?')
    command.add_argument('--lab')
    command.add_argument('--output', required=True)
    commands.add_parser('self-test')
    options = parser.parse_args()
    try:
        return self_test() if options.command == 'self-test' else export(options)
    except Refused as error:
        print(f'hachimi-evidence: {error}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
