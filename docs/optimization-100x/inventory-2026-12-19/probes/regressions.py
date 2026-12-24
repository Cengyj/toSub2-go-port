#!/usr/bin/env python3
"""Offline review of a report.py directory. No benchmark or raw data access."""
import argparse
import csv
import json
import math
import re
import statistics
from collections import Counter, defaultdict
from decimal import Decimal as D
from fractions import Fraction
from pathlib import Path

from report import RANK_NS, SIDES, TOTALS, TURNS, csv_digests
from tables import load_groups

LATENCY = ('p50_ms', 'p95_ms', 'p99_ms')
FIELDS = (*LATENCY, 'ops_s', 'cpu_ms', 'alloc_B', 'allocations')
SCOPES = ('paired', 'incomplete', 'unpaired', 'capacity_only')


def read(path):
    if path.is_file():
        with path.open(encoding='utf-8-sig', newline='') as f:
            reader = csv.DictReader(f)
            if not reader.fieldnames or len(reader.fieldnames) != len(set(reader.fieldnames)):
                raise ValueError('missing or duplicate CSV header')
            for row in reader:
                if None in row or None in row.values():
                    raise ValueError('inconsistent CSV row width')
                yield row


def display(value):
    if isinstance(value, Fraction):
        value = D(value.numerator) / value.denominator
    return format(value.normalize(), '.21g') if isinstance(value, D) else value


def write(path, rows):
    with path.open('w', encoding='utf-8-sig', newline='') as f:
        writer = csv.DictWriter(f, fieldnames=list(dict.fromkeys(k for row in rows for k in row)) or ['group','case','size','metric'])
        writer.writeheader()
        for row in rows:
            writer.writerow({k:display(v) for k,v in row.items()})


def key(row):
    return row['group'], row['case'], int(row['size'])


def integer(row, field):
    text = row.get(field, '')
    if not text.isascii() or not text.isdecimal():
        raise ValueError('missing or invalid '+field+'; regenerate CSV with report.py')
    return int(text)


def check_display(row, field, exact):
    # The report prints 15 significant figures. This tolerance checks that
    # display only. Neither the threshold nor the direction uses a float.
    text = row.get(field)
    if not text or not math.isclose(float(text), float(exact), rel_tol=1e-14):
        raise ValueError('missing or inconsistent '+field)


def endpoint(row, count, timed, prefix=''):
    if count < 1:
        raise ValueError('empty sample')
    ns = [integer(row, prefix+k) for k in RANK_NS]
    if ns != sorted(ns):
        raise ValueError('unordered percentiles')
    result = {k:Fraction(v, 10**6) for k,v in zip(LATENCY, ns)}
    if timed:
        elapsed = integer(row, prefix+'elapsed_ns_total')
        if elapsed == 0:
            raise ValueError('zero elapsed time')
        result.update(ops_s=Fraction(count*10**9, elapsed),
                      cpu_ms=Fraction(integer(row, prefix+'cpu_ns_total'), count*10**6),
                      alloc_B=Fraction(integer(row, prefix+'alloc_B_total'), count),
                      allocations=Fraction(integer(row, prefix+'allocations_total'), count))
    elif any(row.get(prefix+k) for k in (*FIELDS[3:], *TOTALS)):
        raise ValueError('unexpected resources for latency-only measurement')
    for name, value in result.items():
        # Per-round CSV reports a single throughput ratio for both endpoints.
        if not prefix or name != 'ops_s':
            check_display(row, prefix+name, value)
    return result


def change(metric, old, new):
    """Positive means worse. A zero baseline has no percentage."""
    loss = old-new if metric=='ops_s' else new-old
    return loss>0, 100*loss/old if old else None


def magnitude(metric, old, new):
    # Bands aid inspection without imposing a universal materiality threshold.
    if metric=='alloc_B':
        return 'B/op', new-old, '<1KiB' if new-old<1024 else '>=1KiB'
    if metric=='allocations':
        return 'allocations/op', new-old, '<1' if new-old<1 else '>=1'
    if metric=='ops_s':
        value, unit = 1000/new-1000/old, 'loop_ms/op'
    else:
        value, unit = new-old, 'CPU_ms/op' if metric=='cpu_ms' else 'ms'
    return unit, value, '<1us' if value<Fraction(1,1000) else '<1ms' if value<1 else '>=1ms'


def max_rank(metric, n):
    return (n*int(metric[1:3])+99)//100==n if metric.startswith('p') else None


def rounds(metric, rows, values):
    result = {}
    out = {side+'_first_rounds':sum(r['actual_first']==side for r in rows) for side in SIDES}
    for row, (a,b) in zip(rows,values):
        result[int(row['round'])] = change(metric,a[metric],b[metric])
    pct = [p for _,p in result.values() if p is not None]
    out.update(worse_rounds=sum(w for w,_ in result.values()),
               over_5pct_rounds=sum(p>5 for p in pct),rounds_with_pct=len(pct),
               median_loss_pct=statistics.median(pct) if pct else None,
               round_loss_pct=' '.join(f"{i}="+(display(p) if p is not None else 'NA') for i,(_,p) in sorted(result.items())))
    for side in SIDES:
        subset = [result[int(r['round'])][0] for r in rows if r['actual_first']==side]
        out[side+'_first_worse'] = sum(subset)
    return out


def validate_pair(summary, both, rows):
    group, _, size = key(summary)
    timed = both[0]['timing']=='timed_loop'
    n = integer(summary,'samples_before')
    turns = {integer(r,'round') for r in rows}
    if not rows or len(rows)!=len(turns) or turns!=TURNS[group,size,'before']:
        raise ValueError('missing or duplicate paired round')
    per_round = integer(rows[0],'samples_per_side')
    if n!=per_round*len(rows) or any(integer(r,'samples_per_side')!=per_round for r in rows):
        raise ValueError('inconsistent round sample counts')
    for side,metric in zip(SIDES,both):
        if timed and any(integer(metric,k)!=sum(integer(r,side+'_'+k) for r in rows) for k in TOTALS):
            raise ValueError('inconsistent resource totals')
    endpoints = [endpoint(m,n,timed) for m in both]
    values = [[endpoint(r,per_round,timed,s+'_') for s in SIDES] for r in rows]
    for row,(a,b) in zip(rows,values):
        if timed:
            check_display(row,'throughput_speedup',b['ops_s']/a['ops_s'])
        elif row.get('throughput_speedup'):
            raise ValueError('unexpected throughput for latency-only round')
    return endpoints,values


def analyze(root):
    # Use the publication checks for all three aggregate tables, even if
    # both sides of an entire scenario were dropped from the CSV files.
    try:
        grouped, coverage, metrics = load_groups(root,allow_subset=True)
    except (KeyError, FileNotFoundError) as exc:
        raise ValueError('missing input; regenerate CSV with report.py') from exc
    if any(r['state']=='missing' for r in coverage):
        raise ValueError('missing selected processes')
    comparison = {key(r):r for items in grouped.values() for r in items}
    order = {(r['group'],int(r['size']),int(r['round'])):r for r in coverage if r.get('actual_first')}
    pairs = defaultdict(list)
    for row in read(root/'paired-rounds.csv'):
        group,case,size = k = key(row)
        meta = order.get((group,size,integer(row,'round')))
        if not meta or k not in comparison or row['scope']!=comparison[k]['scope']:
            raise ValueError('unknown round or inconsistent scope')
        for field in ('actual_first','planned_first','order_matches','start_gap_s','load_before','load_after'):
            if row.get(field)!=meta[field]:
                raise ValueError('round metadata disagrees with coverage')
        pairs[k].append(row)
    flagged, groups = [], {}
    for k,summary in comparison.items():
        group,case,size = k
        rows = pairs[k]
        counts = groups.setdefault((group,size),Counter())
        counts[summary['scope']] += 1
        if summary['scope']!='paired':
            continue
        both = [metrics[k+(side,)] for side in SIDES]
        (left,right),values = validate_pair(summary,both,rows)
        n,expected = int(summary['samples_before']),len(rows)
        loads = [D(r['load_after'])-D(r['load_before']) for r in rows]
        for field,old in left.items():
            new = right[field]
            worse,pct = change(field,old,new)
            counts['checked'] += 1
            if not worse or (pct is not None and pct<=5):
                continue
            flag = 'over_5pct' if pct is not None else 'from_zero'
            unit,impact,band = magnitude(field,old,new)
            detail = rounds(field,rows,values)
            counts[flag] += 1
            counts[field] += 1
            counts['all_rounds_worse'] += detail['worse_rounds']==len(rows)
            counts['pooled_max_rank'] += bool(max_rank(field,n))
            flagged.append(dict(group=group,case=case,size=size,metric=field,reason=flag,
                before=old,after=new,after_minus_before=new-old,loss_pct=pct,
                cost_unit=unit,cost_delta=impact,delta_band=band,
                samples_per_side=n,rounds=expected,samples_per_round=int(rows[0]['samples_per_side']),
                pooled_rank_is_max=max_rank(field,n),round_rank_is_max=max_rank(field,n//expected),
                binary_count_before=both[0].get('binary_count'),binary_count_after=both[1].get('binary_count'),
                order_mismatches=sum(r['order_matches']!='True' for r in rows),
                start_gap_max_s=max(D(r['start_gap_s']) for r in rows),
                load_after_minus_before_median=statistics.median(loads),load_delta_abs_max=max(map(abs,loads)),
                **detail))
    retest = []
    for (group,size),counts in sorted(groups.items()):
        row = dict(group=group,size=size,selection=f'--groups {group} --sizes {size}')
        for k in (*SCOPES,'checked','over_5pct','from_zero','all_rounds_worse','pooled_max_rank',*FIELDS):
            row[k] = counts[k]
        retest.append(row)
    return flagged,retest


def write_identity(root, out):
    # Keep both screens tied to the same process list and archive, even
    # when different builds produced exactly the same number of rows.
    fields = (root/'raw.jsonl.sha256').read_text().split()
    if len(fields) != 2 or fields[1] != 'raw.jsonl' or not re.fullmatch('[a-f0-9]{64}', fields[0]):
        raise ValueError('invalid raw digest')
    identity = dict(raw_sha256=fields[0], coverage_sha256=csv_digests(root,['coverage.csv'])['coverage.csv'],
                    csv_sha256=csv_digests(out,['regressions.csv','retest.csv']))
    (out/'performance-summary.json').write_text(json.dumps(identity,indent=2,sort_keys=True)+'\n')


def main():
    p = argparse.ArgumentParser()
    p.add_argument('report',type=Path)
    p.add_argument('out',type=Path)
    args = p.parse_args()
    try:
        flagged,groups = analyze(args.report)
    except (ValueError, KeyError, ArithmeticError) as exc:
        raise SystemExit('invalid report, regenerate CSV with report.py: '+str(exc)) from None
    args.out.mkdir(mode=0o700,parents=True,exist_ok=True)
    write(args.out/'regressions.csv',flagged)
    write(args.out/'retest.csv',groups)
    write_identity(args.report,args.out)
    print(sum(r['checked'] for r in groups),'paired metric comparisons,',sum(r['over_5pct'] for r in groups),
          'over 5%,',sum(r['from_zero'] for r in groups),'from zero')


if __name__=='__main__':
    main()
