#!/usr/bin/env python3
"""One-pass, offline summaries of independent soak.py JSONL or JSONL.GZ captures."""
import argparse
from array import array
from collections import defaultdict
import csv
import gzip
import hashlib
import heapq
import json
import math
from pathlib import Path
import re
import zlib

STAGES = {'baseline':(), 'warm':('first_reads',), 'steady':('five_reads','cancel_wait'),
          'restart':('local_change','idle_close','new_start','first_reads','new_to_ready'),
          'blocked':('start_to_observe','cancel_read','drain_and_commit','reopen_and_verify'), 'closed':()}
CONFIG = ('variant','race','size','blocks','cycles','restarts','stops','procs','gogc','start','binary_sha256','load')
DELTA = ('elapsed_ns','user_ns','system_ns','alloc_bytes','allocs','gc','gc_pause_ns')
CUMULATIVE = ('process_cpu_ns','disk_read','disk_write','maxrss')
LEVEL = ('fd','goroutines','heap_after_gc','heap_objects_after_gc','rss','maxrss','footprint')


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def unique(pairs):
    row = dict(pairs)
    require(len(row)==len(pairs), 'duplicate JSON field')
    return row


def integer(n):
    return type(n) is int and 0<=n<2**63


def number(n):
    return integer(n) or type(n) is float and math.isfinite(n) and n>=0


def configuration(r):
    fields = {k:r[k] for k in CONFIG}
    require(re.fullmatch('[A-Za-z0-9][A-Za-z0-9_.-]*',r['variant']) and type(r['race']) is bool and
            re.fullmatch('[a-f0-9]{64}',r['binary_sha256']), 'run identity')
    require(all(integer(r[k]) for k in CONFIG[2:9]) and (r['procs'],r['gogc'])==(4,100) and
            100<=r['size']<=200000 and 1<=r['blocks']<=2000 and 1<=r['cycles']<=10000 and
            all(1<=r[k]<=1000 for k in ('restarts','stops')), 'run dimensions')
    require(number(r['start']) and isinstance(r['load'],list) and len(r['load'])==3 and all(map(number,r['load'])), 'run timing')
    return fields


def validate(r,stage,block,cfg,previous):
    require(configuration(r)==cfg, 'run metadata changed')
    require(r['stage']==stage and integer(r['block']) and r['block']==block, 'stage or block out of order')
    required = DELTA+CUMULATIVE+LEVEL[:-1]+('heap_sys','heap_released','heap_before_gc')
    require(all(integer(r[k]) for k in required) and integer(r.get('footprint',0)) and number(r['process_sample_time']) and
            r['fd']>=3 and r['goroutines']>=1, 'invalid resource counter or timestamp')
    if previous:
        require(('footprint' in previous)==('footprint' in r) and all(r[k]>=previous[k] for k in CUMULATIVE),
                'inconsistent process counters')
    ns = r['ns']
    if not STAGES[stage]:
        require(ns is None, 'unexpected timing data')
        return
    require(isinstance(ns,dict) and set(ns)==set(STAGES[stage]), 'missing or extra timing')
    for key,values in ns.items():
        count = cfg['cycles'] if key=='five_reads' else 1
        require(isinstance(values,list) and len(values)==count and all(map(integer,values)), 'invalid duration or sample count')
    # new_to_ready contains both new_start and first_reads. Do not add them twice.
    total = sum(map(sum,ns.values()))
    if stage=='restart':
        nested = ns['new_start'][0]+ns['first_reads'][0]
        require(nested<=ns['new_to_ready'][0], 'inconsistent restart interval')
        total -= nested
    require(total<=r['elapsed_ns'], 'timings exceed block interval')


def quantiles(chunks):
    # Each sorted block is packed once. Merge without copying all samples into a Python list.
    n = sum(map(len,chunks))
    ranks = {p:(n*p+99)//100 for p in (50,95,99)}
    values = {}
    wanted = set(ranks.values())
    for i,x in enumerate(heapq.merge(*chunks),1):
        if i in wanted:
            values[i] = x
        if i==ranks[99]:
            break
    return dict(samples=n, work_ns=sum(map(sum,chunks)), **{'p%d_ns'%p:values[r] for p,r in ranks.items()},
                min_ns=min(x[0] for x in chunks),max_ns=max(x[-1] for x in chunks),
                p95_rank_is_max=n<20,p99_rank_is_max=n<100)


def summarize(path):
    digest = hashlib.sha256()
    timings,stages = [],[]
    previous = None
    line = 0
    with (gzip.open if path.suffix=='.gz' else open)(path,'rb') as f:
        try:
            first = f.readline()
            require(first, 'empty capture')
            baseline = json.loads(first,object_pairs_hook=unique)
            cfg = configuration(baseline)
            repeats = {'steady':cfg['blocks'],'restart':cfg['restarts'],'blocked':cfg['stops']}
            for stage,names in STAGES.items():
                count = repeats.get(stage,1)
                chunks = defaultdict(list)
                rows = []
                for i in range(count):
                    line += 1
                    raw = first if line==1 else f.readline()
                    require(raw, 'truncated capture')
                    digest.update(raw)
                    r = baseline if line==1 else json.loads(raw,object_pairs_hook=unique)
                    validate(r,stage,i+1 if stage in repeats else 0,cfg,previous)
                    ns = r.pop('ns')
                    for k in names:
                        ns[k].sort()
                        chunks[k].append(array('Q',ns[k]))
                    rows.append(r)
                    previous = r
                for k in names:
                    timings.append(dict(stage=stage,metric=k,**quantiles(chunks[k])))
                stats = dict(stage=stage,stage_blocks=count)
                for k in DELTA:
                    stats[k] = sum(r[k] for r in rows)
                stats['cpu_ns'] = stats['user_ns']+stats['system_ns']
                for k in LEVEL:
                    vals = [r[k] for r in rows] if k in rows[0] else [None]
                    stats.update({k+'_first':vals[0],k+'_last':vals[-1],k+'_min':min(vals),k+'_max':max(vals)})
                for k in CUMULATIVE[:-1]:
                    stats[k+'_end'] = rows[-1][k]
                stages.append(stats)
            require(not f.readline(), 'trailing block')
            require(all(previous[k]<=baseline[k] for k in ('fd','goroutines')), 'post-close FD or goroutine increase')
        except (KeyError,TypeError,UnicodeError,json.JSONDecodeError,OverflowError):
            raise ValueError(f'line {line or 1}: malformed row') from None
        except ValueError as e:
            raise ValueError(f'line {line or 1}: {e}') from None
    cfg['initial_load'] = cfg.pop('load')[0]
    cfg['jsonl_sha256'] = digest.hexdigest()
    return [dict(cfg,**r) for r in timings],[dict(cfg,**r) for r in stages]


def summary(runs):
    labels = dict(first_reads="首次完成五项读取", five_reads="并发完成五项读取", cancel_wait="取消等待并释放读锁",
                  local_change="提交暂停或启用", idle_close="空闲关闭", new_start="同进程重建并启动",
                  new_to_ready="重建至完成五项读取", start_to_observe="启动至进入模拟观察",
                  cancel_read="关闭至观察确认取消", drain_and_commit="排空并提交", reopen_and_verify="重开核对")
    names = dict(baseline="起点", warm="预热", steady="稳态", restart="重建", blocked="阻塞关闭", closed="收尾")
    yield "# 读取、取消、重建与关闭"
    yield ""
    yield ("各次运行独立列出。耗时分位采用最近秩，样本数少于 100 时 P99 取最大值，少于 20 时 P95 也取最大值。"
           "次/秒只计算相应动作的计时区间。五项并发读取算一组，重建到可用包含启动及首次读取。"
           "计时段之外还会验证结果、采集资源及强制回收。竞态插桩的运行只用于检查正确性。")
    yield ""
    yield ("[逐项纳秒](soak-latency.csv)和[逐阶段计数](soak-stages.csv)包含配置及原始记录摘要。"
           "下表的堆和驻留量在每块结束后采集，单位为十进制 MB。累计分配列含已回收的内存。")
    for latency, stages in runs:
        c = stages[0]
        yield ""
        yield (f"## {c['variant']} · {c['size']:,} 条 · " + ("开启" if c['race'] else "关闭") + "竞态检测")
        yield ""
        yield "| 阶段 | 动作 | 样本 | P50 / P95 / P99 ms | 次/秒 |"
        yield "|---|---|---:|---:|---:|"
        for row in latency:
            q = " / ".join(f"{row[k]/1e6:.5f}" for k in ("p50_ns","p95_ns","p99_ns"))
            rate = f"{row['samples']*1e9/row['work_ns']:,.2f}" if row["work_ns"] else "—"
            yield f"| {names[row['stage']]} | {labels[row['metric']]} | {row['samples']:,} | {q} | {rate} |"
        yield ""
        yield "| 阶段 | 实耗 / CPU 秒 | 累计分配 MB | GC 次数 | 回收后堆 MB | RSS MB | 文件描述符 | 协程 |"
        yield "|---|---:|---:|---:|---:|---:|---:|---:|"
        for row in stages:
            def span(key, scale=1):
                low, high = row[key+'_min'], row[key+'_max']
                def show(n):
                    return f"{n/scale:.3f}" if scale>1 else str(n)
                return show(low) if low==high else show(low)+"–"+show(high)
            cells = [names[row['stage']], f"{row['elapsed_ns']/1e9:.4f} / {row['cpu_ns']/1e9:.4f}",
                     f"{row['alloc_bytes']/1e6:,.3f}", str(row['gc']), span('heap_after_gc',1e6),
                     span('rss',1e6), span('fd'), span('goroutines')]
            yield "| " + " | ".join(cells) + " |"


def run(paths,out):
    tables = {'soak-latency.csv':[], 'soak-stages.csv':[]}
    seen, runs = set(), []
    for i,path in enumerate(paths,1):
        try:
            latency,stages = summarize(path)
        except (ValueError,OSError,EOFError,zlib.error) as e:
            reason = str(e) if isinstance(e,ValueError) else 'unreadable capture or gzip stream'
            raise ValueError(f'input {i}, {reason}') from None
        digest = stages[0]['jsonl_sha256']
        require(digest not in seen, 'duplicate capture')
        seen.add(digest)
        runs.append((latency,stages))
        tables['soak-latency.csv'].extend(latency)
        tables['soak-stages.csv'].extend(stages)
    out.mkdir(mode=0o700,parents=True,exist_ok=True)
    for name,rows in tables.items():
        with (out/name).open('w',encoding='utf-8-sig',newline='') as f:
            writer = csv.DictWriter(f,fieldnames=list(dict.fromkeys(k for r in rows for k in r)))
            writer.writeheader()
            writer.writerows(rows)
    (out/'summary.md').write_text('\n'.join(summary(runs))+'\n',encoding='utf-8')


if __name__=='__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('inputs',type=Path,nargs='+')
    p.add_argument('--out',type=Path,required=True)
    args = p.parse_args()
    try:
        run(args.inputs,args.out)
    except ValueError as e:
        p.error(str(e))
