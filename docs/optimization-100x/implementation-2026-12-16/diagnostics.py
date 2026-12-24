#!/usr/bin/env python3
"""Summarize captured numbers from the renderer and interleaved file-read probes."""
from collections import defaultdict
from pathlib import Path
import csv
import json
from statistics import median
import sys

if len(sys.argv)<3:
    raise SystemExit("diagnostics.py OUTPUT.csv NAME=record.jsonl ...")

def records(path):
    with path.open() as source:
        return list(map(json.loads,source))

with Path(sys.argv[1]).open('x',newline='') as out:
    table=csv.writer(out,lineterminator='\n')
    table.writerow("suite case metric rounds n_per_side old_min old_median old_max new_min new_median new_max ratio worse_5pct".split())
    for param in sys.argv[2:]:
        label,name=param.split("=",1)
        data=records(Path(name))
        files="ns" in next((r for r in data if "round" in r),{})
        totals=defaultdict(lambda:defaultdict(dict))
        if files:
            checks=[r for r in data if r.get("rechecked")]
            assert len(checks)*25==len(data)
            for check in checks:
                rows=[r for r in data if r["case"]==check["case"] and "round" in r]
                assert len(rows)==22 and check["reads"]==3520
                for row in rows:
                    a=sorted(row["ns"])
                    assert len(a)==160 and a[80]==row["p50_ns"] and a[151]==row["p95_ns"]
                    for key in ("p50_ns","p95_ns"):
                        totals[row["case"],key,160][row["side"]][row["round"]]=row[key]
                for row in data:
                    if row["case"]==check["case"] and "cold_ns" in row:
                        totals[row["case"],"cold_ns",1][row["side"]][1]=row["cold_ns"]
        else:
            rounds=9 if "settled_heap_B" in data[0] else 5
            assert len(data)==4*rounds
            assert [(r["case"],r["round"],r["side"]) for r in data]==[
                (case,i,side) for case in ("component","app") for i in range(1,rounds+1)
                for side in (("old","new") if i%2 else ("new","old"))]
            for row in data:
                assert row["samples"]>0
                for field,value in row.items():
                    if field in ("case","side","round"):continue
                    assert isinstance(value,(float,int)) and value>=0
                    totals[row["case"],field,1][row["side"]][row["round"]]=round(value)
        for (case,key,count),sides in sorted(totals.items()):
            assert sorted(sides)==["new","old"] and sides["old"].keys()==sides["new"].keys()
            n=len(sides["old"])
            old,new=[[sides[s][i] for i in range(1,n+1)] for s in ("old","new")]
            def stats(a):
                return [min(a),median(a),max(a)]
            ratio=median(old)/median(new) if median(old)>0 and median(new)>0 else ""
            table.writerow([label,case,key,n,n*count,*stats(old),*stats(new),ratio,sum(b>a*1.05 for a,b in zip(old,new))])
