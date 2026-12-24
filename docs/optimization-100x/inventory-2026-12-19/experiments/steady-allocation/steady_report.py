#!/usr/bin/env python3
"""Offline paired review of one complete driver.py experiment. No builds or services."""
import argparse
from array import array
import csv
from fractions import Fraction
import gzip
import hashlib
import json
from pathlib import Path
import re
import sys
import zlib

LEVELS = ('heap_after_gc','rss','footprint')
COSTS = ('alloc_B','allocations','cpu_us','read_us','p50_us','p95_us','p99_us','gc_per_1000','gc_pause_us')


def check(ok, message):
    if not ok:
        raise ValueError(message)


def capture(s, path, a, tag, turn, position):
    # Reuse the official block validation. Retain only the sorted five-read
    # samples for one variant, so the pooled quantile is not a mean of p95s.
    plan = [('baseline',0),('warm',0)]+[('steady',i+1) for i in range(a.blocks)]+[
        ('restart',1),('blocked',1),('closed',0)]
    digest = hashlib.sha256()
    totals = dict.fromkeys(s.DELTA,0)
    marks,chunks = {},[]
    previous = None
    with (gzip.open if path.suffix=='.gz' else open)(path,'rb') as f:
        for stage,block in plan:
            raw = f.readline()
            check(raw,'truncated run')
            digest.update(raw)
            row = json.loads(raw,object_pairs_hook=s.unique)
            if previous is None:
                cfg = s.configuration(row)
                check((cfg['variant'],cfg['size'],cfg['blocks'],cfg['cycles'],cfg['restarts'],cfg['stops'],cfg['race'])==
                      (tag.replace('+','-'),a.size,a.blocks,a.cycles,1,1,False),'wrong variant or workload')
            s.validate(row,stage,block,cfg,previous)
            check(row['process_sample_time']>=(previous['process_sample_time'] if previous else cfg['start']) and
                  'footprint' in row,'clock reversal or missing macOS counters')
            if stage=='steady':
                times = row['ns']['five_reads']
                check(min(times)>0,'empty read timing')
                chunks.append(array('Q',sorted(times)))
                for k in totals:
                    totals[k] += row[k]
            marks[stage] = previous = row
        check(not f.readline(),'extra record')
    check(all(marks['closed'][k]<=marks['baseline'][k] for k in ('fd','goroutines')),'retained FD or goroutine')
    run = dict(variant=tag,round=turn,position=position,size=a.size,blocks=a.blocks,cycles=a.cycles,
               start=cfg['start'],last_sample=previous['process_sample_time'],load=cfg['load'][0],
               binary_sha256=cfg['binary_sha256'],jsonl_sha256=digest.hexdigest(),**totals,**s.quantiles(chunks))
    for name in LEVELS:
        for stage in ('baseline','warm','steady','closed'):
            run[name+'_'+stage+'_B'] = marks[stage][name]
    return run,chunks


def costs(rows, q):
    n = q['samples']
    def total(k):
        return sum(r[k] for r in rows)
    result = dict(alloc_B=Fraction(total('alloc_bytes'),n),allocations=Fraction(total('allocs'),n),
                  cpu_us=Fraction(total('user_ns')+total('system_ns'),n*1000),
                  read_us=Fraction(q['work_ns'],n*1000),gc_per_1000=Fraction(total('gc')*1000,n),
                  gc_pause_us=Fraction(total('gc_pause_ns'),n*1000))
    for p in ('p50','p95','p99'):
        result[p+'_us'] = Fraction(q[p+'_ns'],1000)
    for name in LEVELS:
        def mean(stage):
            return Fraction(total(name+'_'+stage+'_B'),len(rows))
        result[name+'_end_B'] = mean('steady')
        result[name+'_net_B'] = mean('steady')-mean('warm')
        result[name+'_closed_net_B'] = mean('closed')-mean('baseline')
    return result


def read_plan(a,s):
    tags = a.variants
    check(len(tags)>=2 and len(set(tags))==len(tags) and a.reference in tags and
          all(re.fullmatch(r'[A-Za-z0-9_]+(?:\+[A-Za-z0-9_]+)*',t) for t in tags),'invalid variants or reference')
    check(a.size in (100,1000,10000,100000) and 1<=a.rounds<=10 and 1<=a.blocks<=100 and 1<=a.cycles<=10000,
          'invalid run dimensions')
    paths = {}
    for f in a.source.iterdir():
        check(f.suffix!='.partial','unfinished run')
        name = f.name.removesuffix('.gz')
        if name.endswith('.jsonl'):
            check(name not in paths and f.is_file(),'duplicate run file')
            paths[name] = f
    runs,values,pooled = [],{},{}
    for tag in tags:
        rows,chunks = [],[]
        for turn in range(1,a.rounds+1):
            position = (tags if turn%2 else tags[::-1]).index(tag)+1
            name = f'{turn:02}-{position:02}-{tag}.jsonl'
            check(name in paths,'missing or misordered '+name)
            r,blocks = capture(s,paths.pop(name),a,tag,turn,position)
            check(not rows or r['binary_sha256']==rows[0]['binary_sha256'],'binary changed across rounds')
            rows.append(r)
            chunks.extend(blocks)
        runs.extend(rows)
        values[tag] = [costs([r],r) for r in rows]
        pooled[tag] = costs(rows,s.quantiles(chunks))
    check(not paths,'unexpected run files')
    check(len({r['binary_sha256'] for r in runs})==len(tags),'same binary assigned to different variants')
    runs.sort(key=lambda r:(r['round'],r['position']))
    check(all(x['last_sample']<y['start'] for x,y in zip(runs,runs[1:])),'overlapping or reordered runs')
    return runs,values,pooled


def comparisons(a,values,pooled):
    ref = a.reference
    for tag in a.variants:
        if tag==ref:
            continue
        for k,left in pooled[ref].items():
            right = pooled[tag][k]
            delta = [y[k]-x[k] for x,y in zip(values[ref],values[tag])]
            yield dict(reference=ref,variant=tag,metric=k,rounds=a.rounds,groups_per_side=a.rounds*a.blocks*a.cycles,
                       reference_value=left,variant_value=right,delta=right-left,
                       change_pct=100*(right-left)/left if left>0 and k in COSTS else None,
                       lower_rounds=sum(x<0 for x in delta),higher_rounds=sum(x>0 for x in delta),
                       **{'delta_round_'+str(i+1):x for i,x in enumerate(delta)})


def write(path,rows):
    with path.open('w',newline='',encoding='utf-8-sig') as f:
        writer = csv.DictWriter(f,fieldnames=list(rows[0]))
        writer.writeheader()
        for r in rows:
            writer.writerow({k:format(float(v),'.15g') if isinstance(v,Fraction) else v for k,v in r.items()})


def run(a,s):
    runs,values,pooled = read_plan(a,s)
    pairs = list(comparisons(a,values,pooled))
    n = a.rounds*a.blocks*a.cycles
    lines = ['# 稳态并发读取方案对照','',
             f'{a.size:,} 条库存和同量历史。每个方案 {a.rounds} 轮，每轮 {a.blocks} 块，每块 {a.cycles:,} 组，共 {n:,} 组。对照为 `{a.reference}`。',
             '每组并发完成五项读取。分位数合并同一方案的全部组，CPU、分配和 GC 另含每块一次取消检查。数值越低表示该项开销越小。','']
    if a.rounds%2:
        lines.extend(['轮数为奇数，正反执行顺序不平衡。',''])
    if n<100:
        lines.extend(['P99 取本次最大值。'+('P95 也取最大值。' if n<20 else ''),''])
    lines.extend(['| 方案 | 分配 B/组 | 分配次数/组 | CPU µs/组 | 读取 P95 µs | GC 次数/千组 | 暂停 µs/组 | 末块回收后堆 KiB | 堆净差 KiB | RSS 净差 KiB |',
                  '|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|'])
    for tag,v in pooled.items():
        cells = [v[k] for k in ('alloc_B','allocations','cpu_us','p95_us','gc_per_1000','gc_pause_us')]
        cells += [v[k]/1024 for k in ('heap_after_gc_end_B','heap_after_gc_net_B','rss_net_B')]
        lines.append(f'| `{tag}` | '+' | '.join(f'{float(x):,.3f}' for x in cells)+' |')
    lines.extend(['','净差为各轮稳态末块减预热末块，再对各轮求平均。详见[逐轮原值](trials.csv)和[逐方案变化](paired.csv)。'])
    a.out.mkdir(parents=True,exist_ok=True)
    write(a.out/'trials.csv',runs)
    write(a.out/'paired.csv',pairs)
    (a.out/'summary.md').write_bytes(('\n'.join(lines)+'\n').encode('utf-8'))
    return pooled


if __name__=='__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('source',type=Path)
    p.add_argument('--out',type=Path,required=True)
    p.add_argument('--probes',type=Path,default=Path(__file__).resolve().parent)
    p.add_argument('--variants',nargs='+',required=True)
    p.add_argument('--reference',default='base')
    p.add_argument('--rounds',type=int,required=True)
    p.add_argument('--size',type=int,choices=(100,1000,10000,100000),default=1000)
    p.add_argument('--cycles',type=int,default=400)
    p.add_argument('--blocks',type=int,default=2)
    args = p.parse_args()
    sys.path.insert(0,str(args.probes.resolve()))
    import soak_summary
    try:
        run(args,soak_summary)
    except (ValueError,TypeError,KeyError,EOFError,OSError,zlib.error) as e:
        p.error(str(e) if isinstance(e,ValueError) else 'invalid capture, archive or file')
