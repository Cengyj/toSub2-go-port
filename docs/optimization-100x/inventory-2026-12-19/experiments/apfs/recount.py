#!/usr/bin/env python3
"""Summarize a Darwin attribute walk. Keep the first pass and all other samples."""
from collections import defaultdict
from pathlib import Path
import re
from statistics import median
import sys

rows = Path(sys.argv[1]).read_text().splitlines()
names = ['full','plain','name','change','base','full_1M','full_8K']
check = [re.search(r'recursive rc=0 errno=0 .* gen=(\d+) recursive=(\d+) (\d+)$',s) for s in rows[:5]]
if not all(check):
    raise ValueError('missing directory evidence')
states = [x.groups() for x in check]
print('Directory generations (create, overwrite, close, chmod, unlink):', *states)
measure = defaultdict(list)
sizes = set()
for text in rows[5:]:
    k, which, total, count, failures, calls, ms = text.split()
    if k not in names or which not in ('0','1') or total!=count or int(failures)!=0 or int(calls)<1 or float(ms)<=0:
        raise ValueError('unexpected walk')
    sizes.add(int(total))
    measure[k, int(which)].append((int(calls), float(ms)))
reps = {len(v) for v in measure.values()}
if len(sizes)!=1 or len(reps)!=1 or len(measure)!=2*len(names):
    raise ValueError('incomplete walk')
print('file count',sizes.pop(),'rounds',reps.pop())
print('attributes filename_hex_digits batches_min batches_max median_ms min_ms max_ms')
for k in names:
    for which in (0,1):
        counts,times=zip(*measure[k,which])
        print(k,(64,32)[which],min(counts),max(counts),round(median(times),4),min(times),max(times))
