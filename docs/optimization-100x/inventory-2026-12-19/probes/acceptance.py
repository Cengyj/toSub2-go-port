#!/usr/bin/env python3
"""Validate the published matrix and evaluate the four predeclared workflow goals."""
import argparse
from decimal import Decimal, ROUND_DOWN, localcontext
import gzip
import hashlib
import json
from pathlib import Path

import report
from report import check_processes


def ratio(before, after):
    # Truncation ensures a value below the goal never prints as a pass.
    with localcontext() as c:
        c.prec = 60
        c.rounding = ROUND_DOWN
        return format(Decimal(before) / Decimal(after), '.6f')


def summarize(rows):
    samples = sorted(v for r in rows for v in r['ns'])
    report.check(len(rows) == 10 and len(samples) == 100 and all(len(r['ns']) == 10 for r in rows),
                 'workflow requires 10 rounds of 10 samples per side')
    return dict(samples=len(samples), elapsed_ns=sum(r['elapsed_ns'] for r in rows),
                p50_ns=samples[49], p95_ns=samples[94], p99_ns=samples[98])


def workflow(rows, size):
    groups = {v: {} for v in report.SIDES}
    for r in rows:
        report.check(r['group'] == 'flow' and r['case'] == 'http.workflow' and r['size'] == size,
                     'unexpected case or scale')
        by_round = groups[r['variant']]
        report.check(r['round'] not in by_round, 'duplicate workflow round')
        by_round[r['round']] = r
    for rounds in groups.values():
        report.check(set(rounds) == set(range(1, 11)), 'incomplete workflow')
    old, new = (summarize(list(groups[v].values())) for v in report.SIDES)
    throughput = old['elapsed_ns'] >= 100 * new['elapsed_ns']
    p95 = old['p95_ns'] >= 100 * new['p95_ns']
    pair_hits = sum(groups['before'][i]['elapsed_ns'] >= 100 * groups['after'][i]['elapsed_ns']
                    for i in range(1, 11))
    return dict(size=size, before=old, after=new,
                throughput_ratio=ratio(old['elapsed_ns'], new['elapsed_ns']),
                p95_ratio=ratio(old['p95_ns'], new['p95_ns']),
                pairs_at_least_100x_throughput=pair_hits, throughput_pass=throughput,
                p95_pass=p95, both_pass=throughput and p95)


def check_sequence(*series):
    # Only add successive outer auditMeasure loops. Nested timings and
    # request counts in AUDITHTTP describe work already inside these loops.
    windows = {}
    for index, rows in enumerate(series):
        for row in rows:
            key = (index, row['group'], row['size'], row['round'], row['variant'])
            start, elapsed = windows.get(key, (row['start'], 0))
            report.check(start == row['start'], 'inconsistent process start')
            elapsed += row.get('elapsed_ns', 0)
            if row.get('kind') == 'AUDITBROWSER':
                elapsed += row['values']['browser_wall_ms'] * 1_000_000
            windows[key] = start, elapsed
    prior_start = prior_end = pending = None
    for key, (start, elapsed) in sorted(windows.items(), key=lambda entry: entry[1][0]):
        report.check(prior_end is None or start > prior_start and start >= prior_end, 'overlapping timed processes')
        prior_start, prior_end = start, start + elapsed / 1e9
        if pending is not None:
            report.check(pending == key[:-1], 'interleaved pair')
            pending = None
        elif key[1] != 'poll-large':
            pending = key[:-1]
    report.check(pending is None, 'unfinished pair')
    return dict(processes=len(windows), timed_processes=sum(elapsed > 0 for _, elapsed in windows.values()),
                measured_lower_bound_ns=sum(elapsed for _, elapsed in windows.values()))


def load(folder, *, core_only=False):
    raw = folder / 'raw.jsonl.gz'
    digest = hashlib.sha256(gzip.decompress(raw.read_bytes())).hexdigest()
    report.check((folder / 'raw.jsonl.sha256').read_text().split() == [digest, 'raw.jsonl'],
                 'uncompressed archive checksum')
    plan = report.PLAN
    if core_only:
        plan = {name: task for name, task in plan.items() if task[0] == 'flow'}
    rows = report.read_rows(raw, plan=plan)
    checks = check_processes(report.coverage(rows, plan), allow_subset=core_only)
    if core_only:
        # read_rows can filter a larger archive. This mode accepts only the
        # separately measured workflow, with every round on both sides.
        with gzip.open(raw) as stream:
            report.check(sum(1 for _ in stream) == len(rows), 'data outside the workflow')
        report.check((checks['processes'], checks['ordered_pairs'], checks['after_only']) == (80, 40, 0),
                     'workflow process coverage')
        checks['scope'] = 'workflow_only'
    check_sequence(rows)
    selected = [r for r in rows if r['group'] == 'flow']
    scales = (100, 1000, 10000, 100000)
    report.check({r['size'] for r in selected} == set(scales), 'core scales')
    goals = [workflow([r for r in selected if r['size'] == size], size) for size in scales]
    return dict(raw_sha256=digest, **checks, goals=goals, all_four_pass=all(r['both_pass'] for r in goals)), rows


def verify(folder, peer=None):
    result, rows = load(folder)
    if peer is None:
        return result
    other, second = load(peer)
    report.check(result['raw_sha256'] != other['raw_sha256'], 'same archive')
    return dict(raw_sha256=[result['raw_sha256'], other['raw_sha256']], **check_sequence(rows, second))


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('paired', type=Path)
    mode = p.add_mutually_exclusive_group()
    mode.add_argument('--core-only', action='store_true', help='Require a separate archive of all 80 workflow processes')
    mode.add_argument('--peer', type=Path, help='Check consecutive pair starts across two complete archives')
    args = p.parse_args()
    try:
        result = load(args.paired, core_only=True)[0] if args.core_only else verify(args.paired, args.peer)
    except (ValueError, OSError, EOFError) as e:
        raise SystemExit('acceptance check failed: ' + str(e))
    print(json.dumps(result, indent=2, sort_keys=True))
