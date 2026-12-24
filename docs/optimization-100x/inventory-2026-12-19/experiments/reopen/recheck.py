#!/usr/bin/env python3
"""Offline review of the six alternating reopen pairs. Never starts a benchmark."""
import argparse
import csv
import gzip
import hashlib
import json
from pathlib import Path
import statistics
import sys
import zlib

SIDES = ('before','after')
PAIRS = range(1,7)
LABELS = {'new_to_ready':'重建至完成首组读取','new_start':'创建仓库和服务并启动',
          'first_reads':'重建后的首组读取','idle_close':'空闲关闭','local_change':'暂停或启用并提交'}


def check(condition, message):
    if not condition:
        raise ValueError(message)


def collect(folder, ss):
    paths = {}
    for path in folder.iterdir():
        name = path.name.removesuffix('.gz')
        check(path.is_file() and name.endswith('.jsonl') and name not in paths, 'unexpected or duplicate capture')
        paths[name] = path
    pairs, runs = {},[]
    last = 0
    for turn in PAIRS:
        for side in (SIDES if turn%2 else SIDES[::-1]):
            tag = f'{turn:02}-{side}'
            path = paths.pop(tag+'.jsonl',None)
            check(path is not None,'missing '+tag)
            latency,stages = ss.summarize(path)
            c = stages[0]
            check((c['variant'],c['size'],c['race'],c['blocks'],c['cycles'],c['restarts'],c['stops'])==
                  (tag,1000,False,1,40,25,1),'invalid workload '+tag)
            # The published summaries have per-process ranks only. Recover the
            # 25 original observations for pooling and verify the bytes agree.
            with (gzip.open if path.suffix=='.gz' else open)(path,'rb') as f:
                raw = f.read()
            check(hashlib.sha256(raw).hexdigest()==c['jsonl_sha256'],'capture changed during review')
            records = [json.loads(line) for line in raw.splitlines()]
            check(c['start']>last,'out-of-order or overlapping capture '+tag)
            last = c['start']
            for row in records:
                check(row['process_sample_time']>=last,'reversed sample clock '+tag)
                last = row['process_sample_time']
            restart = [r['ns'] for r in records if r['stage']=='restart']
            check(len(restart)==25,'wrong restart count')
            pairs[turn,side] = (c,{k:[r[k][0] for r in restart] for k in LABELS})
            runs.append((latency,stages))
    check(not paths,'unexpected extra capture')
    return pairs,runs


def ranks(values):
    ordered = sorted(values)
    return {f'p{p}_ns':ordered[(len(ordered)*p+99)//100-1] for p in (50,95,99)}


def comparison(metric, a, b):
    check(len(a)==len(b) and a,'unpaired metric')
    left,right = ranks(a),ranks(b)
    delta = right['p95_ns']-left['p95_ns']
    return dict(metric=metric,n_per_side=len(a),p99_rank_is_max=len(a)<100,
                **{'before_'+k:v for k,v in left.items()},**{'after_'+k:v for k,v in right.items()},
                p95_delta_ns=delta,p95_change_pct=100*delta/left['p95_ns'] if left['p95_ns'] else None)


def analyze(pairs):
    totals,rounds = [],[]
    for metric in LABELS:
        details = []
        for i in PAIRS:
            a,b = (pairs[i,side] for side in SIDES)
            row = comparison(metric,a[1][metric],b[1][metric])
            details.append(dict(pair=i,first=SIDES[(i+1)%2],**row,
                                start_gap_s=abs(a[0]['start']-b[0]['start']),
                                load_before=a[0]['initial_load'],load_after=b[0]['initial_load']))
        rounds.extend(details)
        pooled = comparison(metric,*([v for i in PAIRS for v in pairs[i,s][1][metric]] for s in SIDES))
        diff = [r['p95_delta_ns'] for r in details]
        totals.append(dict(pooled,slower_pairs=sum(d>0 for d in diff),
                           over_5pct_pairs=sum(r['before_p95_ns']>0 and r['p95_delta_ns']*20>r['before_p95_ns'] for r in details),
                           from_zero_pairs=sum(not r['before_p95_ns'] and r['after_p95_ns']>0 for r in details),
                           slower_before_first=sum(d>0 for d in diff[::2]),slower_after_first=sum(d>0 for d in diff[1::2]),
                           delta_min_ns=min(diff),delta_median_ns=statistics.median(diff),delta_max_ns=max(diff)))
    return totals,rounds


def render(totals,rounds):
    yield '# 服务重建复测'
    yield ''
    yield ('两版各 6 个独立进程，每次重新构建。每个进程在同一数据目录重建服务 25 次，'
           '库存和运行记录各 1,000 条。下表按每侧 150 个原始耗时合并取最近秩。差值按改后减开工计算，正值表示更慢。')
    yield ''
    yield '| 阶段 | 开工 P50 / P95 / P99 ms | 改后 P50 / P95 / P99 ms | P95 差 µs | 变慢对数 / 6 | 先旧、先新各 3 对中变慢数 |'
    yield '|---|---:|---:|---:|---:|---:|'
    for r in totals:
        def triple(side):
            return ' / '.join(f"{r[f'{side}_p{q}_ns']/1e6:.6f}" for q in (50,95,99))
        yield (f"| {LABELS[r['metric']]} | {triple('before')} | {triple('after')} | {r['p95_delta_ns']/1000:+.3f} | "
               f"{r['slower_pairs']} | {r['slower_before_first']}、{r['slower_after_first']} |")
    yield ''
    yield '各对均按开工 → 改后列出 P95（毫秒）。A 表示开工，B 表示改后。每侧每对 25 次，P95 取第 24 项，P99 取最大值。'
    yield ''
    yield '| 阶段 | 1 AB | 2 BA | 3 AB | 4 BA | 5 AB | 6 BA |'
    yield '|---|---:|---:|---:|---:|---:|---:|'
    for key,label in LABELS.items():
        cells = [f"{r['before_p95_ns']/1e6:.6f} → {r['after_p95_ns']/1e6:.6f}" for r in rounds if r['metric']==key]
        yield '| '+label+' | '+' | '.join(cells)+' |'
    yield ''
    yield ('重建至可用的计时从创建新仓库前开始，到启动并完成首组五项读取为止。'
           '空闲关闭、变更提交和随后解密下载的核验均在这一段之外。重建发生在同一进程内，未测操作系统重启。'
           '各阶段分位数不能相加，6 对结果只描述本次波动。')
    yield ''
    yield '[合并结果与逐对差值范围](comparison.csv) · [逐对时延、负载和顺序](pairs.csv) · [进程资源与完整阶段](details/summary.md)'


def write(path,rows):
    with path.open('w',encoding='utf-8-sig',newline='') as f:
        writer = csv.DictWriter(f,fieldnames=list(dict.fromkeys(k for r in rows for k in r)))
        writer.writeheader()
        writer.writerows(rows)


def run(a):
    sys.path.insert(0,str(a.probes.resolve(strict=True)))
    import soak_summary as ss
    pairs,runs = collect(a.raw,ss)
    totals,rounds = analyze(pairs)
    details = a.out/'details'
    a.out.mkdir(mode=0o700,parents=True,exist_ok=False)
    details.mkdir()
    write(a.out/'comparison.csv',totals)
    write(a.out/'pairs.csv',rounds)
    for i,name in enumerate(('soak-latency.csv','soak-stages.csv')):
        write(details/name,[row for item in runs for row in item[i]])
    (details/'summary.md').write_text('\n'.join(ss.summary(runs))+'\n',encoding='utf-8')
    (a.out/'summary.md').write_text('\n'.join(render(totals,rounds))+'\n',encoding='utf-8')


if __name__=='__main__':
    p = argparse.ArgumentParser(description=__doc__)
    for k in ('probes','raw','out'):
        p.add_argument('--'+k,type=Path,required=True)
    try:
        run(p.parse_args())
    except (OSError,EOFError,ValueError,zlib.error) as exc:
        p.error(str(exc) if isinstance(exc,ValueError) else 'unreadable input or output directory')
