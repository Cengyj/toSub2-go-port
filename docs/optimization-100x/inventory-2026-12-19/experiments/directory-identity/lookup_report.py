#!/usr/bin/env python3
"""Read one completed trial.py run. No builds, tests or system probes."""
import argparse
import csv
import gzip
import hashlib
import json
import math
from pathlib import Path
import re
import zlib

PLAN = ((1,30),(100,30),(1000,30),(10000,12))
POS = ('first','last')
SIDES = ('original','lstat')
COUNTERS = set('elapsed_ns body_bytes alloc_bytes allocs gc gc_pause_ns heap_before heap_after user_ns system_ns maxrss voluntary_switches involuntary_switches'.split())
PROOF = 'static alias cases agree; captured entry versus a fresh Lstat differs after replacement'


def check(ok,why):
    if not ok:
        raise ValueError(why)


def unique(pairs):
    d = dict(pairs)
    check(len(d)==len(pairs),'duplicate JSON field')
    return d


def read(root):
    alias = (root/'check.log').read_text(encoding='utf-8')
    check(alias.count(PROOF)==1 and alias.count('--- PASS: TestDirectoryTrialAlias ')==1 and
          alias.strip().endswith('PASS') and '--- FAIL:' not in alias,'missing alias check or replacement counterexample')
    paths = [p for p in (root/'raw.jsonl',root/'raw.jsonl.gz') if p.is_file()]
    check(len(paths)==1 and not any(root.glob('*.partial')),'expected one complete capture')
    path = paths[0]
    digest = hashlib.sha256()
    rows = {}
    binary = None
    started = 0
    with (gzip.open if path.suffix=='.gz' else open)(path,'rb') as f:
        for size,count in PLAN:
            peak,stamp = 0,None
            for pos in POS:
                for turn in range(1,5):
                    for side in (SIDES if turn%2 else SIDES[::-1]):
                        name = f'directory.{pos}.{turn}.{side}'
                        raw = f.readline()
                        check(raw,'missing '+name)
                        digest.update(raw)
                        r = json.loads(raw,object_pairs_hook=unique)
                        check(isinstance(r,dict) and set(r)==COUNTERS|{'case','size','ns','started','binary_sha256'},
                              'invalid fields '+name)
                        check(r['case']==name and type(r['size']) is int and r['size']==size,'unexpected order '+name)
                        ns = r['ns']
                        check(isinstance(ns,list) and len(ns)==count and all(type(x) is int and 0<x<2**63 for x in ns),
                              'invalid latency or sample count '+name)
                        check(all(type(r[k]) is int and 0<=r[k]<2**64 for k in COUNTERS) and
                              sum(ns)<=r['elapsed_ns'] and r['body_bytes']==0 and r['maxrss']>=peak and r['maxrss']>0,
                              'inconsistent counters '+name)
                        peak = r['maxrss']
                        check(type(r['started']) in (int,float) and math.isfinite(r['started']) and
                              (r['started']>started if stamp is None else r['started']==stamp),'process order or identity')
                        stamp = r['started']
                        if binary is None:
                            binary = r['binary_sha256']
                            check(isinstance(binary,str) and re.fullmatch('[a-f0-9]{64}',binary),'invalid binary hash')
                        check(binary==r['binary_sha256'],'mixed test binaries')
                        rows[size,pos,turn,side] = r
            started = stamp
        check(not f.readline(),'extra or duplicate run')
    return rows,digest.hexdigest()


def metrics(rows):
    ns = sorted(x for r in rows for x in r['ns'])
    count = len(ns)
    def total(k):
        return sum(r[k] for r in rows)
    values = dict(samples=count,p95_rank_is_max=count<20,p99_rank_is_max=count<100,
                  **{f'p{q}_ns':ns[(count*q+99)//100-1] for q in (50,95,99)})
    values.update(elapsed_ns=total('elapsed_ns'),ops_s=count*10**9/total('elapsed_ns'),
                  cpu_ns_op=(total('user_ns')+total('system_ns'))/count,alloc_B_op=total('alloc_bytes')/count,
                  allocations_op=total('allocs')/count,gc_op=total('gc')/count,gc_pause_ns_op=total('gc_pause_ns')/count,
                  process_maxrss_B=max(r['maxrss'] for r in rows),heap_after_gc_B=sum(r['heap_after'] for r in rows)/len(rows))
    return values


def pair(rows,n,pos,turns):
    # At the final directory level all entries are read and sorted, but only
    # directories up to the matching name call Info or the trial Lstat.
    files = (n+4)//5
    result = dict(middle_entries=n,position=pos,total_entries=n+2,regular_files=files,
                  directory_candidates=1 if pos=='first' else n-files+2,
                  started=rows[n,pos,turns[0],SIDES[0]]['started'])
    a,b = (metrics([rows[n,pos,t,side] for t in turns]) for side in SIDES)
    for side,data in zip(SIDES,(a,b)):
        result.update({side+'_'+k:v for k,v in data.items()})
    for k in ('p50_ns','p95_ns','p99_ns','cpu_ns_op','alloc_B_op','allocations_op','ops_s'):
        result[k+'_delta'] = b[k]-a[k]
        result[k+'_change_pct'] = 100*(b[k]-a[k])/a[k] if a[k] else None
    return result


def analyze(rows):
    pooled,rounds = [],[]
    for size,_ in PLAN:
        for pos in POS:
            batch = []
            for turn in range(1,5):
                r = pair(rows,size,pos,[turn])
                batch.append(dict(turn=turn,first_implementation=SIDES[(turn-1)%2],**r))
            rounds.extend(batch)
            item = pair(rows,size,pos,[1,2,3,4])
            item['lstat_p95_slower_rounds'] = sum(r['p95_ns_delta']>0 for r in batch)
            item['lstat_p95_over_5pct_rounds'] = sum(20*r['p95_ns_delta']>r['original_p95_ns'] for r in batch)
            pooled.append(item)
    return pooled,rounds


def markdown(rows):
    yield '# 目录标识读取实验'
    yield ''
    yield ('**仅作实验，未采用。** 静态别名样例一致。原目录改名且原名被替换后，已捕获的目录项仍可描述旧对象，'
           '重新按路径执行 Lstat 会看到替代对象。两种观察在这个边界上不等价。')
    yield ''
    yield ('箭头按现有实现 → Lstat 对照。N 只计中间条目，另有首末两个目标目录。'
           '每格按同位置四轮的全部样本计算，时延单位为微秒。')
    yield ''
    yield '| N | 命中 | 每侧样本 | P50 | P95 | P99 | CPU µs/次 | 分配 KiB/次 | P95 变慢轮数 / 4 |'
    yield '|---:|---|---:|---:|---:|---:|---:|---:|---:|'
    for r in rows:
        def both(k,unit):
            return ' → '.join(f'{r[s+"_"+k]/unit:,.3f}' for s in SIDES)
        fields = [both(k,1000) for k in ('p50_ns','p95_ns','p99_ns','cpu_ns_op')]+[both('alloc_B_op',1024)]
        label = '首名' if r['position']=='first' else '末名'
        yield f"| {r['middle_entries']:,} | {label} | {r['original_samples']} | "+' | '.join(fields)+f" | {r['lstat_p95_slower_rounds']} |"
    yield ''
    yield ('N 为 10,000 时每侧仅 48 次，合并 P99 为最大值。每个规模共用一个进程，先测首名再测末名。'
           'RSS 是进程截至该项结束时的累计高水位，不用于比较两种实现的独立峰值。')
    yield ''
    yield '[合并指标](comparison.csv) · [各轮和顺序](rounds.csv) · [进程高水位及摘要](processes.csv)'


def run(source,out):
    rows,digest = read(source)
    pooled,rounds = analyze(rows)
    processes = []
    for n,_ in PLAN:
        group = [r for key,r in rows.items() if key[0]==n]
        processes.append(dict(middle_entries=n,started=group[0]['started'],binary_sha256=group[0]['binary_sha256'],
                              maxrss_B=group[-1]['maxrss'],jsonl_sha256=digest))
    out.mkdir(mode=0o700,parents=True,exist_ok=False)
    for name,items in [('comparison',pooled),('rounds',rounds),('processes',processes)]:
        with (out/(name+'.csv')).open('w',encoding='utf-8-sig',newline='') as f:
            writer = csv.DictWriter(f,fieldnames=list(items[0]))
            writer.writeheader()
            writer.writerows(items)
    (out/'summary.md').write_text('\n'.join(markdown(pooled))+'\n',encoding='utf-8')


if __name__=='__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--raw',type=Path,required=True,help='trial.py output folder')
    p.add_argument('--out',type=Path,required=True,help='new report folder')
    args = p.parse_args()
    try:
        run(args.raw,args.out)
    except (OSError,EOFError,ValueError,OverflowError,zlib.error) as e:
        p.error(str(e) if isinstance(e,ValueError) else 'invalid input or unavailable output folder')
