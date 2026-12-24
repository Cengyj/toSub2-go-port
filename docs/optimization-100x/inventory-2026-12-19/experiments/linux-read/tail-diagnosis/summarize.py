#!/usr/bin/env python3
"""Offline paired tail analysis. All pair-level conclusions keep the paired blocks."""
import argparse
import csv
import gzip
import hashlib
import itertools
import json
import math
import statistics
from pathlib import Path

PAIRS = [("control","candidate"), ("control","path"), ("path","candidate")]
LIMIT = 12_000_000
HIGH = 14_000_000


def read_blocks(source, long=False):
    raw = gzip.decompress((source/"blocks.jsonl.gz").read_bytes())
    if hashlib.sha256(raw).hexdigest() != (source/"blocks.jsonl.sha256").read_text().split()[0]:
        raise ValueError("raw digest differs")
    blocks = [json.loads(line) for line in raw.splitlines()]
    pairs = PAIRS[:1] if long else PAIRS
    if len(blocks) != (20 if long else 120):
        raise ValueError("unexpected number of blocks")
    for i,b in enumerate(blocks):
        turn, remainder = divmod(i,2*len(pairs))
        j,pos = divmod(remainder,2)
        pair = pairs[(turn+j)%len(pairs)]
        if (b["seq"],b["round"],b["pair"],b["position"],b["side"]) != (
                i+1,turn+1,"-".join(pair),pos+1,pair[(pos+turn)%2]):
            raise ValueError(f"bad pair ordering at {i+1}")
        if len(b["samples"]) != (200 if long else 32) or b["wall_ns"] < sum(x["wall_ns"] for x in b["samples"]):
            raise ValueError(f"bad count or duration at {i+1}")
        for x in b["samples"]:
            if x["wall_ns"] <= 0 or x["start_ns"] <= 0 or any(v<0 for v in x.values()):
                raise ValueError(f"bad counters at {i+1}")
    return blocks


def durations(ns):
    ns = sorted(ns)
    return {f"p{p}_ms":ns[math.ceil(len(ns)*p/100)-1]/1e6 for p in (50,95,99)}


def streaks(block):
    return [len(list(g)) for slow,g in itertools.groupby(
        block["samples"], key=lambda s:s["wall_ns"]>LIMIT) if slow]


def measurement(blocks):
    xs = [x for b in blocks for x in b["samples"]]
    n = len(xs)
    total = lambda name:sum(b[name] for b in blocks)
    ns = [x["wall_ns"] for x in xs]
    runs = [s for b in blocks for s in streaks(b)]
    values = dict(blocks=len(blocks), n=n, qps=n*1e9/total("wall_ns"),
                  mean_ms=statistics.mean(ns)/1e6, **durations(ns), max_ms=max(ns)/1e6,
                  cpu_ms=(total("user_ns")+total("system_ns"))/1e6/n,
                  user_ms=total("user_ns")/1e6/n, system_ms=total("system_ns")/1e6/n,
                  alloc_bytes=total("alloc_bytes")/n, allocs=total("allocs")/n,
                  voluntary=total("voluntary"), involuntary=total("involuntary"),
                  minor=sum(x["minor"] for x in xs), major=sum(x["major"] for x in xs),
                  gc=total("gc"), gc_pause_ms=total("pause_ns")/1e6,
                  maxrss_kib=max(b["maxrss_kib"] for b in blocks),
                  over12=sum(v>LIMIT for v in ns), over14=sum(v>HIGH for v in ns),
                  streaks=len(runs), streak_max=max(runs,default=0),
                  in_streak_3=sum(k for k in runs if k>=3),
                  streak_blocks=sum(any(k>=3 for k in streaks(b)) for b in blocks))
    for field in ("nr_periods", "nr_throttled", "throttled_usec"):
        values[field] = (sum(b["cgroup_delta"][field] for b in blocks)
                         if all(field in b.get("cgroup_delta",{}) for b in blocks) else None)
    return values


def bins(pair, side, blocks):
    xs = [x for b in blocks for x in b["samples"]]
    for label,items in (("le12ms",[x for x in xs if x["wall_ns"]<=LIMIT]),
                        ("gt12ms",[x for x in xs if x["wall_ns"]>LIMIT])):
        if not items:
            continue
        n = len(items)
        avg = lambda key:sum(x[key] for x in items)/n
        yield dict(pair=pair,side=side,group=label,n=n,mean_ms=avg("wall_ns")/1e6,
                   user_ms=avg("user_ns")/1e6,system_ms=avg("system_ns")/1e6,
                   voluntary=avg("voluntary"),involuntary=avg("involuntary"),minor=avg("minor"),
                   major=avg("major"),at_least_one_gc=sum(x["gc"]>0 for x in items),
                   preempted=sum(x["involuntary"]>0 for x in items))


def write(out, filename, rows):
    with (out/filename).open("w",newline="") as fp:
        csv_out=csv.DictWriter(fp,fieldnames=rows[0])
        csv_out.writeheader()
        csv_out.writerows(rows)


def summarize(blocks, out, long=False):
    singles = []
    for block in blocks:
        item={k:block[k] for k in ("seq","round","pair","position","side")}
        item["start_ns"]=block["samples"][0]["start_ns"]
        item["block_wall_ns"]=block["wall_ns"]
        singles.append(dict(**item,**measurement([block])))
    pairs,overall,slowbins,comparisons=[],[],[],[]
    for left,right in (PAIRS[:1] if long else PAIRS):
        pair=left+"-"+right
        matched=[b for b in blocks if b["pair"]==pair]
        summary={}
        for side in (left,right):
            selected = [b for b in matched if b["side"]==side]
            m=measurement(selected)
            summary[side]=m
            overall.append(dict(pair=pair,side=side,**m))
            slowbins.extend(bins(pair,side,selected))
        bypair=[]
        for turn in range(1,11 if long else 21):
            rows={b["side"]:b for b in singles if b["pair"]==pair and b["round"]==turn}
            a,b=rows[left],rows[right]
            p=dict(pair=pair,round=turn,first=left if a["position"]==1 else right,
                   qps_ratio=b["qps"]/a["qps"],p95_ratio=a["p95_ms"]/b["p95_ms"],
                   cpu_ratio=a["cpu_ms"]/b["cpu_ms"],system_ratio=a["system_ms"]/b["system_ms"])
            for key in ("mean_ms","p95_ms","p99_ms","over12","over14","streak_max"):
                p["left_"+key]=a[key]
                p["right_"+key]=b[key]
            pairs.append(p)
            bypair.append(p)
        median=statistics.median
        values=[p["qps_ratio"] for p in bypair]
        comparisons.append(dict(pair=pair,ratio=summary[right]["qps"]/summary[left]["qps"],
            median_pair=median(values),wins=sum(x>1 for x in values),
            wins_p95=sum(p["p95_ratio"]>1 for p in bypair),
            wins_cpu=sum(p["cpu_ratio"]>1 for p in bypair),
            median_left_first=median(p["qps_ratio"] for p in bypair if p["first"]==left),
            median_right_first=median(p["qps_ratio"] for p in bypair if p["first"]==right),
            both_over12=sum(p["left_over12"]>0 and p["right_over12"]>0 for p in bypair),
            left_only_over12=sum(p["left_over12"]>0 and p["right_over12"]==0 for p in bypair),
            right_only_over12=sum(p["left_over12"]==0 and p["right_over12"]>0 for p in bypair),
            both_streak=sum(p["left_streak_max"]>=3 and p["right_streak_max"]>=3 for p in bypair)))
    for name,rows in (("blocks",singles),("paired",pairs),("overall",overall),("threshold",slowbins),
                      ("comparison",comparisons)):
        write(out,name+".csv",rows)
    print("blocks",len(blocks),"queries",sum(x["n"] for x in singles))
    for c in comparisons:
        print(c)


if __name__=="__main__":
    parser=argparse.ArgumentParser()
    parser.add_argument("--raw-dir",type=Path,required=True)
    parser.add_argument("--out",type=Path,required=True)
    parser.add_argument("--long",action="store_true")
    args=parser.parse_args()
    args.out.mkdir(parents=True,exist_ok=True)
    summarize(read_blocks(args.raw_dir, args.long),args.out,args.long)
