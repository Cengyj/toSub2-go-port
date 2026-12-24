#!/usr/bin/env python3
"""Summarize earlier exact-search runs without pooling them with the new pairs."""
import argparse
import gzip
import hashlib
import json
from pathlib import Path
from summarize import durations, LIMIT, HIGH, streaks, write


def original(source, out):
    data = gzip.decompress((source/"raw.jsonl.gz").read_bytes())
    if hashlib.sha256(data).hexdigest()!=(source/"raw.jsonl.sha256").read_text().split()[0]:
        raise ValueError("unexpected earlier experiment digest")
    rows = []
    for line in data.splitlines():
        r = json.loads(line)
        if r["size"]!=10000 or r["case"]!="read.exact" or r["tag"] not in ("formal","tail"):
            continue
        ns=r["ns"]
        n=len(ns)
        if n != (32 if r["tag"]=="formal" else 200):
            raise ValueError("unexpected earlier sample count")
        runs=streaks({"samples":[{"wall_ns":v} for v in ns]})
        rows.append(dict(tag=r["tag"],turn=r["turn"],side=r["side"],n=n,
                         qps=n*1e9/r["elapsed_ns"],**durations(ns),
                         mean_ms=sum(ns)/n/1e6,user_ms=r["user_ns"]/n/1e6,system_ms=r["system_ns"]/n/1e6,
                         voluntary=r["voluntary_switches"], involuntary=r["involuntary_switches"],
                         gc=r["gc"],gc_pause_ms=r["gc_pause_ns"]/1e6,
                         over12=sum(x>LIMIT for x in ns),over14=sum(x>HIGH for x in ns),
                         streaks=len(runs),streak_max=max(runs,default=0),in_streak_3=sum(k for k in runs if k>=3)))
    if len({(x["tag"],x["turn"],x["side"]) for x in rows}) != 16 or len(rows)!=16:
        raise ValueError("missing or duplicate earlier results")
    out.mkdir(parents=True,exist_ok=True)
    write(out,"prior.csv",rows)


if __name__=="__main__":
    p=argparse.ArgumentParser()
    p.add_argument("--raw-dir",type=Path,required=True)
    p.add_argument("--out",type=Path,required=True)
    args=p.parse_args()
    original(args.raw_dir,args.out)
