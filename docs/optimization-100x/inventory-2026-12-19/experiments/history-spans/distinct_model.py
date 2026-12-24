"""Use the sibling simulate.py fixture to compare warm-page candidate counts.
No file system timings. This module requires the published simulate.py on its
import path. It does not read fixture directories or write measured results.
"""
import csv
import sys
from simulate import APPENDS, CASES, STREAMS, GROUPS, BUDGET, Fixture, Index, require, amount, width


def distinct_widths(counts, streams, wide):
    eligible = [not stream and 0<n<=4088 for n,stream in zip(counts, streams)]
    wide = wide and sum(amount(n,6) for n,keep in zip(counts,eligible) if keep)<=BUDGET
    result = [(6 if wide else width(n,512,6)) if keep else 0 for n,keep in zip(counts,eligible)]
    size = sum(amount(n,w) for n,w in zip(counts,result))
    require(size<=BUDGET, 'range bytes exceeded')
    for n,s,w in zip(counts,streams,result):
        if s:
            require(not w,'redundant labels')
        else:
            require(w>=width(n,512,6),'lost precision')
    return result, wide, size


def distinct(f, new):
    # Share the original per-target time/stream fixture and span windows.
    v = Index(f,'bits6',new)
    v.falls = 0
    if not v.spans:
        return v
    streams, counts, encoded = f.streams.copy(), f.counts.copy(), f.encoded.copy()
    widths, wide, peak = distinct_widths(counts,streams,True)
    used = peak
    if new:
        for group, delta in f.insertions:
            encoded[group] += delta
            streams[group] = 0
            if sum(streams)+encoded[group] <= STREAMS:
                streams[group] = encoded[group]
            counts[group] += 1
            previous = widths
            was_wide = wide
            widths, wide, used = distinct_widths(counts,streams,wide)
            v.falls += int(was_wide and not wide)
            require(v.falls<=1,'repeated budget transitions')
            for i in range(GROUPS):
                require(i==group or previous[i]>=widths[i], 'widened unchanged group')
            peak = max(peak,used)
    v.full += used-v.labels+8
    v.peak, v.labels = peak, used
    require(v.full<=352*1024, 'index too large')
    v.weights.clear()
    for pos,g in enumerate(f.gids):
        if not streams[g]:
            span,step=pos*v.k//f.n,v.k>>widths[g]
            v.weights[(span//step*step,step)] += 1
    if new:
        for g,_ in f.insertions:
            if not streams[g]:
                v.weights[(0,v.k>>widths[g])] += 1
    require(sum(v.weights.values())==v.missing, 'lost rows')
    return v


def rows():
    for n in CASES:
        for targets in (1,2):
            for skew in (False,True):
                fixtures = [Fixture(n,targets,i,skew) for i in range(targets)]
                for inserted in (False,True):
                    total=n+int(inserted)*APPENDS
                    starts = [15*(total//2//15)] + [15*((total*i//103)//15) for i in range(2,102)]
                    old = None
                    for mode in ('base','bits6','distinct'):
                        views = [distinct(f,inserted) if mode=='distinct' else Index(f,mode,inserted) for f in fixtures]
                        for i,v in enumerate(views):
                            v.window(views[1-i] if targets==2 else None)
                        cost = [sum(v.candidates(total-v.rows,start,start+15) for v in views) for start in starts]
                        if old:
                            require(all(x<=y for x,y in zip(cost,old)), 'more candidate rows')
                        old = cost
                        yield dict(rows=n,targets=targets,skew=int(skew),append=APPENDS*int(inserted),mode=mode,
                                   midpoint=cost[0],mean100=sum(cost[1:])/100,peak100=max(cost[1:]),
                                   missing=sum(v.missing for v in views),lost_streams=sum(v.evictions for v in views),
                                   labels_max=max(v.peak for v in views),range_index_upper_max=max(v.full for v in views) or '',
                                   narrowing=sum(v.falls for v in views) if mode=='distinct' else '')


if __name__=='__main__':
    it = rows()
    row = next(it)
    out = csv.DictWriter(sys.stdout, fieldnames=row, lineterminator='\n')
    out.writeheader()
    out.writerow(row)
    out.writerows(it)
