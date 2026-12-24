"""Simulate non-edge history pages over synthetic, distinct, nonzero-fraction times.

Run python3 -B simulate.py > simulation.csv. This counts additional journal
candidates at a warm, unchanged traversal, not total opens, CPU or latency.
The fixed page of 15 results is loaded separately by the service. Each
target has an independent 192 KiB time stream budget plus 64 KiB for labels.
Dense indexes (<= 16,384) do not use these labels. The data is high entropy,
so the optional compressed-block path is deliberately outside this model.
The upper bound is only for active range indexes on 64-bit Go, with full
owner and edge buffers. It is not allocator, resident or process memory.

Within a target, input times rise every 300*targets seconds. Traverse each
group in its own deterministic shuffled order. Missing streams and varint
sizes are computed with the Go budget order. With two targets, even and odd
times interleave. Skew restricts odd times to 8 of 128 groups. This stresses
one target from each pair. Each of 128 newer entries is inserted at a random
traversal position in its group. Times and quotas of old rows are preserved.

Modes: base uses 32 spans, bits6 uses 64 spans, share gives 128 bytes to all
groups with a time stream (and empty groups), stable protects denser groups
and gives extra budget only to missing groups that cannot fit six bits.
mean100 and peak100 use 100 spread-out pages plus a separate midpoint probe.
n_by_width lists the number of missing rows at each width from zero through
the mode maximum. A semicolon distinguishes targets. A group with no hints
requires a full replay of its missing rows. A peer lacking usable ranges
must be counted as potentially lying on either side of the requested page.
"""
from collections import Counter
from csv import DictWriter
from random import Random

GROUPS, BUDGET, STREAMS = 128, 64 * 1024, 192 * 1024
BASE, STEP = 1700000000, 300
CASES = [10000, 50000, 100000, 200000]
APPENDS = 128


def require(ok, message):
    if not ok:
        raise ValueError(message)


def encode_delta(current, previous):
    # Go appendRunTime, nonzero fractions. RFC3339 seconds in this model.
    value = ((current-previous) << 1) | 1
    zigzag = (value << 1) ^ (value >> 63)
    return (zigzag.bit_length()+6)//7 + 4


def width(n, quota, bits):
    return min(bits, (quota-1)*8//n) if n else 0


def amount(n, w):
    return (n*w+7)//8+1 if w else 0


class Fixture:
    def __init__(self, total, targets, target, skew):
        rng = Random(20261219 + target*101)
        # Unique times. Positions are newest first. IDs are modeled by their hash bucket.
        self.names = [rng.randrange(8 if skew and i%2 else GROUPS) for i in range(total+APPENDS)]
        self.gids = self.names[target:total:targets][::-1]
        self.times = list(range(target,total,targets))[::-1]
        self.n = n = len(self.gids)
        by = [[] for _ in range(GROUPS)]
        for time,g in zip(self.times,self.gids):
            by[g].append(BASE + time*STEP)
        self.counts = list(map(len,by))
        self.encoded = []
        for row in by:
            rng.shuffle(row)
            last = length = 0
            for sec in row:
                length += encode_delta(sec,last)
                last = sec
            self.encoded.append(length)
        self.streams = [0]*GROUPS
        budget = STREAMS
        if n > 16384:
            for i,size in enumerate(self.encoded):
                if size <= budget:
                    self.streams[i] = size
                    budget -= size
        self.added = list(range(total+target,total+APPENDS,targets))
        self.insertions = []
        # Insert new leaders at arbitrary traversal offsets, preserving other positions.
        for t in self.added:
            i,sec = self.names[t], BASE + t*STEP
            group = by[i]
            pos = rng.randrange(len(group)+1)
            last = group[pos-1] if pos else 0
            delta = encode_delta(sec,last)
            if pos < len(group):
                delta += encode_delta(group[pos],sec) - encode_delta(group[pos],last)
            group.insert(pos,sec)
            self.insertions.append((i,delta))


class Index:
    def __init__(self, fixture, mode, inserted):
        f = fixture
        self.bits = bits = 5 if mode == 'base' else 6
        k = self.k = 1 << bits
        counts, encoded, streams = f.counts.copy(), f.encoded.copy(), f.streams.copy()
        active = [n > 0 and stream == 0 for n,stream in zip(counts,streams)]
        self.covered = f.n <= 16384
        self.offset = f.times[-1]
        self.rows = f.n + (len(f.added) if inserted else 0)
        self.evictions = 0
        self.full = self.labels = self.peak = self.missing = 0
        self.spans = []
        self.weights = Counter()
        self.widths = '-'
        if self.covered:
            return
        # Preserve a small quota for any later loss of a stream. Never reassign on prepend.
        kept = {'base': 512, 'bits6': 512, 'share': 128, 'stable': 128}[mode]
        bonus = (GROUPS-sum(active)) * (512-kept) // max(1,sum(active))
        quota = [512+bonus if m else kept for m in active]
        if mode == 'stable':
            quota = [128 if stream and n <= 1016 else 512 for stream,n in zip(streams,counts)]
            to = [i for i,n in enumerate(counts) if active[i] and width(n,512,6)<6]
            if to:
                bonus = (BUDGET-sum(quota))//len(to)
                for i in to:
                    quota[i] += bonus
        require(sum(quota) <= BUDGET, "quota")
        widths = [width(n,q,bits) for n,q in zip(counts,quota)]
        useful = any(a and w for a,w in zip(active,widths))
        used = sum(amount(n,w) for n,w in zip(counts,widths))
        self.peak = used
        lengths = sum(streams)
        if inserted:
            for g,delta in f.insertions:
                encoded[g] += delta
                lengths -= streams[g]
                lost = streams[g] and lengths+encoded[g]>STREAMS
                self.evictions += int(bool(lost))
                streams[g] = encoded[g] if lengths+encoded[g] <= STREAMS else 0
                lengths += streams[g]
                old = widths[g]
                used -= amount(counts[g],old)
                counts[g] += 1
                widths[g] = width(counts[g],quota[g],bits)
                require(old >= widths[g] or counts[g] == 1, "widening after prepend")
                used += amount(counts[g],widths[g])
                self.peak = max(self.peak,used)
                require(used <= BUDGET and lengths <= STREAMS, "append budget")
        self.labels = used
        self.full = 13408+1688+3072+3072+4096+64*k+2828+65536+lengths+used+(256 if mode in ('share','stable') else 0)
        require(self.full <= 352*1024, "retained footprint")
        self.widths = '/'.join(str(sum(n for n,w,s in zip(counts,widths,streams) if w==i and not s)) for i in range(bits+1))
        self.missing = sum(n for n,s in zip(counts,streams) if not s)
        if not useful:
            self.labels = self.peak = self.full = 0
            return
        starts = [(i*f.n+k-1)//k for i in range(k+1)]
        for i in range(k):
            head = f.added[-1] if inserted and not i else f.times[starts[i]]
            n = starts[i+1]-starts[i]+(len(f.added) if inserted and i==0 else 0)
            self.spans.append((head,f.times[starts[i+1]-1],n))
        for pos,g in enumerate(f.gids):
            if not streams[g]:
                span, step = pos*k//f.n, k >> widths[g]
                self.weights[(span//step*step,step)] += 1
        if inserted:
            for g,_ in f.insertions:
                if not streams[g]:
                    self.weights[(0,k >> widths[g])] += 1
        require(sum(self.weights.values())==self.missing, "missing")
        self.before_after = []

    def window(self,peer):
        for first,last,n in self.spans:
            before = after = 0
            if peer:
                before = sum(m for _,b,m in peer.spans if b>first)
                after = sum(m for a,_,m in peer.spans if last>a)
            self.before_after.append((before,after,n))

    def candidates(self,peer_rows,start,end):
        if not self.spans:
            return self.missing
        lo,hi,preceding=0,self.k,0
        for i,(before,after,n) in enumerate(self.before_after):
            if preceding+before>=end:
                hi=i
                break
            preceding+=n
            if preceding+peer_rows-after<=start:
                lo=i+1
        total = self.rows + peer_rows
        for time in range(total-end,total-start):
            if not peer_rows or time%2 == self.offset:
                require(lo<hi and self.spans[hi-1][1] <= time <= self.spans[lo][0], "missing page row")
        if lo>=hi:
            return 0
        return sum(count for (span,step),count in self.weights.items() if span+step>lo and span<hi)


def rows():
    for n in CASES:
        for targets in (1,2):
            for skew in (False,True):
                fixtures = [Fixture(n,targets,i,skew) for i in range(targets)]
                for inserted in (False,True):
                    total=n+int(inserted)*APPENDS
                    starts = [15*(total//2//15)] + [15*((total*i//103)//15) for i in range(2,102)]
                    for mode in ('base','bits6','share','stable'):
                        views = [Index(f,mode,inserted) for f in fixtures]
                        for i,v in enumerate(views):
                            v.window(views[1-i] if targets==2 else None)
                        cost = [sum(v.candidates(total-v.rows,start,start+15) for v in views) for start in starts]
                        yield dict(rows=n,targets=targets,skew=int(skew),append=APPENDS*int(inserted),mode=mode,
                                   midpoint=cost[0],mean100=sum(cost[1:])/100,peak100=max(cost[1:]),
                                   missing=sum(v.missing for v in views),lost_streams=sum(v.evictions for v in views),
                                   labels_max=max(v.peak for v in views),range_index_upper_max=max(v.full for v in views) or "",
                                   n_by_width=';'.join(v.widths for v in views))


if __name__=='__main__':
    import sys
    it = rows()
    first = next(it)
    out = DictWriter(sys.stdout, fieldnames=first, lineterminator='\n')
    out.writeheader()
    out.writerow(first)
    out.writerows(it)
