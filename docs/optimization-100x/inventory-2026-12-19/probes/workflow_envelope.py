#!/usr/bin/env python3
"""Offline consistency check for the HTTP measurement output.

Use report.py separately to validate completeness, variant, order and samples.
This script only checks already available rows. It never measures a process.
"""
import argparse
from collections import defaultdict
from functools import lru_cache
import gzip
import json
from pathlib import Path
from http_semantics import (CONNECTION, DETAIL_KEYS, canonical, check, item, page,
                            parse, preview, seed_run, target)

def encoded(doc):
    # These fixtures only use printable ASCII. All routes use Encoder.Encode,
    # which adds a newline. The measured client counts decoded body bytes.
    return len(canonical(doc).encode('ascii'))+1

@lru_cache(None)
def base(n):
    seeds=[seed_run(i) for i in range(n-1,n-16,-1)]
    return (encoded(page(n)),encoded(page(n,True))+encoded(item(n//2,True)),
            encoded(dict(items=seeds,total=n)),encoded(target(seeds[0])),seeds)

@lru_cache(None)
def recheck(k,after):
    details=[item(i,True) for i in range(k)]
    if not after:
        return sum(encoded(doc) for doc in details)
    states=[{key:row[key] for key in DETAIL_KEYS if key in row} for row in details]
    return sum(encoded(dict(items=states[i:i+100])) for i in range(0,k,100))

@lru_cache(None)
def fixed(n,case,after):
    first,lookup,history,status,_=base(n)
    if case=='http.recheck':
        return recheck(min(2000,n),after)
    manual=encoded(dict(policy=dict(revision=0),connection=CONNECTION,running=False))
    return {'http.first':first,'http.lookup':lookup,'http.history':history,
            'http.target':status,'http.manual':manual if after else status,
            'http.read':first+lookup+history+status}[case]

@lru_cache(None)
def workflow(n,count,ns):
    # RFC3339Nano uses 0..9 non-trailing-zero digits. This model bounds
    # response volume only. It cannot detect a same-length substitution.
    timestamp='2026-01-01T00:00:00'+('.123456789' if ns else '')+'Z'
    first,lookup,_,_,latest=base(n)
    size=0
    for i in range(count):
        size+=first+lookup+encoded(target(latest[0]))
        row=preview(n,f'preview-{n+i:09d}',timestamp,timestamp,timestamp)
        size+=encoded(row)+encoded(dict(items=[row],total=1))
        latest=[row]+latest[:14]
        size+=encoded(dict(items=latest,total=n+i+1))
    return size

def source(path):
    if path.is_dir():
        files=sorted(p for glob in ['flow-*.jsonl','beyond-*.jsonl','api-*.jsonl'] for p in path.glob(glob))
    else:
        files=[path]
    for file in files:
        with (gzip.open if file.suffix=='.gz' else open)(file,'rt',encoding='utf8') as f:
            for line in f:
                row=parse(line)
                if row['group'] in ('flow','beyond','api'):
                    yield row

def validate(path):
    summary=defaultdict(list)
    seen=set()
    flags=[]
    for row in source(path):
        group,case,n,side,turn=[row[k] for k in ['group','case','size','variant','round']]
        label=(group,case,n,side,turn)
        check(label not in seen,'duplicate measurement '+str(label))
        seen.add(label)
        samples=row['ns']
        count=len(samples)
        check(count>0 and side in ('before','after'),'invalid measurement '+str(label))
        pair_bound=None
        if case=='http.workflow':
            lo,hi=workflow(n,count,False),workflow(n,count,True)
            # Conservatively charge *all* non-sample measurement overhead to
            # the slowest adjacent pair. This bounds the gap between an
            # observation and the next GET on an uninterrupted monotonic clock.
            gap=row['elapsed_ns']-sum(samples)
            check(gap>=0,'invalid process span')
            if count>1:
                pair_bound=max(a+b for a,b in zip(samples,samples[1:]))+gap
                if pair_bound>=600*10**9:
                    flags.append(dict(measurement=label,adjacentUpperBoundNs=pair_bound))
        else:
            lo=hi=count*fixed(n,case,side=='after')
        actual=row['body_bytes']
        check(lo<=actual<=hi,f'{label} expected body_bytes in [{lo},{hi}], got {actual}')
        summary[group,case,n,side].append((lo,actual,hi,pair_bound,count,turn))
    check(seen,'no HTTP measurements found')
    rows=[]
    for (group,case,n,side),values in sorted(summary.items()):
        lo,actual,hi,bound,count,turn=zip(*values)
        rows.append(dict(group=group,case=case,size=n,side=side,rounds=sorted(turn),
                         samples=sum(count),expectedLowerBytes=sum(lo),observedBytes=sum(actual),
                         expectedUpperBytes=sum(hi),maxAdjacentUpperBoundNs=max(bound) if bound[0] else None))
    return dict(type='HTTP body volume and adjacent observation age bounds, no timing comparison',
                checkedMeasurements=len(seen),ageBoundInconclusive=flags,rows=rows)

if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('path',type=Path,help='runs/ directory or raw.jsonl[.gz]')
    print(json.dumps(validate(parser.parse_args().path),ensure_ascii=False,indent=2,sort_keys=True))
