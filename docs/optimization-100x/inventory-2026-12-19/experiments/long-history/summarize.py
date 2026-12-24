#!/usr/bin/env python3
"""All nearest-rank percentiles retain slow and startup samples."""
import argparse,json,math,collections
from pathlib import Path
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument("--by-round", action="store_true", help="keep separate browser rounds separate")
parser.add_argument("files", nargs="+", type=Path)
args=parser.parse_args()
groups=collections.defaultdict(list)
for file in args.files:
    for line in file.read_text().splitlines():
        trial=json.loads(line)
        groups[trial["kind"],trial["n"],trial["side"],trial["round"] if args.by_round else None].append(trial)
def stats(samples):
    values=sorted(samples)
    return {**{f"p{p}":values[math.ceil(len(values)*p/100)-1] for p in [50,95,99]},
            "mean":round(sum(values)/len(values),4),"range":[min(values),max(values)]}
for (kind,n,side,number), trials in sorted(groups.items()):
    rows=[x for trial in trials for x in trial["steps"]]
    timed=[k for k in rows[0] if k not in ["initial","expanded","folded","diagnostics","reads","tab"]]
    summary={"kind":kind,"n":n,"side":side,"samples":len(rows),"bytes":trials[0]["bytes"],
        "child_cpu_ms":stats([round(x["child_cpu_ns"]/1e6,3) for x in trials]),
        "child_max_rss":stats([x["child_max_rss"] for x in trials]),"wall_ms":stats([x["wall_ms"] for x in trials]),
        "ready_ms":{},"frame_ms":{}}
    if args.by_round:summary["round"]=number
    if "tab" in rows[0]:summary["tab"]=[r["tab"] for r in rows if "tab" in r]
    for name in ["initial","expanded","folded","diagnostics","reads"]:
        if name in rows[0]:
            if not all(r[name]==rows[0][name] for r in rows):
                raise ValueError(f"inconsistent {name} across samples")
            summary[name]=rows[0][name]
    for k,slot in [("ready_ms",0),("frame_ms",1)]:
        for step in timed:
            summary[k][step]=stats([r[step][slot]/1000 for r in rows])
        summary[k]["sum_open"]=stats([sum(r[step][slot] for step in ["detail","open","event"])/1000 for r in rows])
        summary[k]["sum_all"]=stats([sum(r[step][slot] for step in timed)/1000 for r in rows])
    print(json.dumps(summary,separators=(",",":")))
