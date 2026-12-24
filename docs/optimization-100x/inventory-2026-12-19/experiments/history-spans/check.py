"""Deterministic arithmetic checks. No credentials, file operations or clock samples."""
from random import Random
from math import ceil

BITS = 511 * 8


def require(condition, label):
    if not condition:
        raise ValueError(label)


def shape(n):
    if not (0 < n <= BITS):
        return 0, 0
    return divmod(min(n*6, BITS), n)


def check_slots():
    slots = 0
    for n in range(1, BITS+1):
        width, extra = shape(n)
        next_width, next_extra = shape(n+1)
        require(width >= min(5, BITS//n), "narrower than 32 spans")
        require(next_width < width or next_width == width and next_extra <= extra,
                "widened on insertion")
        # The only step changes are at the two prefix ends.
        probes = {0,n-1,extra-1,extra,next_extra-2,next_extra-1,next_extra}
        for i in probes:
            if not 0 <= i < n:
                continue
            w = width + (i < extra)
            bit = i*width + min(i,extra)
            require(bit+w <= BITS and bit//8+1 < 512 and bit%8+w <= 16, 'outside budget')
            for j in [i,i+1]:
                require(next_width + (j < next_extra) <= w, 'missing source bits')
                slots += 1
    print('checked all 4,088 densities,',slots,'boundary positions and shifts')


def spans(times, k, append):
    # Newest comes first. Initial span membership never changes on prepend.
    b = [(i*len(times)+k-1)//k for i in range(k+1)]
    rows = [(times[b[i]],times[b[i+1]-1],b[i+1]-b[i]) for i in range(k)]
    if append:
        rows[0] = (append[0],rows[0][1],rows[0][2]+len(append))
    return rows


def bounds(rows, peer, peer_count):
    limits = []
    preceding = 0
    for first,last,n in rows:
        before = sum(k for _,end,k in peer if end>first)
        after = sum(k for start,_,k in peer if last>start)
        limits.append((preceding+before, preceding+n+peer_count-after))
        preceding += n
    return limits


def window(limits,start,end):
    return {j for j,(lower,upper) in enumerate(limits) if lower<end and upper>start}


def check_windows():
    rng = Random(296055)
    count = ties = 0
    for na,nb in [(96,96),(116,311),(291,205),(201,127),(775,1003)]:
        for aa,ab in [(0,0),(1,0),(0,128),(156,349)]:
            a = sorted(rng.sample(range(2*na),na),reverse=True)
            b = sorted(rng.sample(range(2*nb),nb),reverse=True)
            ia = list(range(5000+aa,5000,-1))
            ib = list(range(5000+ab,5000,-1))
            merged = sorted([(t,j) for j,ts in enumerate([ia+a,ib+b]) for t in ts],reverse=True)
            total = len(merged)
            for absent in [True,False]:
                def limits(k):
                    peer = [] if absent else spans(b,k,ib)
                    return bounds(spans(a,k,ia),peer,nb+ab)
                old, new = limits(32), limits(64)
                for start in range(0,total,13):
                    end = min(start + rng.choice([1,2,15,100]),total)
                    coarse = window(old,start,end)
                    fine = window(new,start,end)
                    require(all(i//2 in coarse for i in fine), 'fine window escaped old window')
                    rows = spans(a,64,ia)
                    for rank in [start,end-1]:
                        t = merged[rank][0]
                        if merged.count((t,0)) > 0:
                            # Both target orders must include a tie touching either boundary.
                            require(any(rows[i][1] <= t <= rows[i][0] for i in fine),
                                    'missing boundary or equal instant')
                            ties += int((t,1) in merged)
                    count += 1
    print('checked',count,'page windows with uneven targets, missing peer hints, appends,',ties,'boundary ties')


def encoded(secs):
    last = size = 0
    for t in secs:
        # Every test instant has a distinct non-zero fraction.
        value = ((t-last)<<1)|1
        code = (value<<1) ^ (value>>63)
        size += ceil(code.bit_length()/7) + 4
        last = t
    return size


def donor_counterexample():
    def times(i,n):
        return [1700000000-i*200000000-(n%2)*100000000 for n in range(n)]
    exact = [times(0,20829), times(1,1016)]
    new_leader = 1800000000
    budget = 192*1024
    stored = sum(encoded(ts) for ts in exact)
    require(budget-stored == 3, 'expected residual stream budget')
    for missing in (1,780):
        require(encoded(times(2,missing)) > budget-stored, 'last group should miss')
        require(encoded(exact[0])+encoded(exact[1]+[new_leader]) > budget,
                'second stream should drop')
        require(min(exact[0]) > max(exact[1]) > max(times(2,missing)), 'unexpected order')
        # g1 and g2 are entirely older than g0. The new leader belongs to the first span.
        total = sum(len(t) for t in exact)+missing
        start = total//30*15
        end = start+15
        coarse = {(i-1)*32//total for i in range(start,end)}
        old_donor = {i*32//total//2*2 for i in range(len(exact[0]),sum(len(t) for t in exact))}
        old_donor.add(0)
        require(not coarse & (old_donor | {i+1 for i in old_donor}), 'selected a donor')
        require(BITS//1017 == 4 and 8*(128-1)//1017 == 0, 'unexpected density')
        print('donor example: missing',missing,'stream bytes before append',stored,
              'group 1 additional opens after warm-up: fixed 0, shared budget 1017, remainder 0')


if __name__=='__main__':
    check_slots()
    check_windows()
    donor_counterexample()
