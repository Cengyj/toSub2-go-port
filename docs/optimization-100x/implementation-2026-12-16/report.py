#!/usr/bin/env python3
"""Audit pair.py outputs. Keep route totals, sample arrays and per-round measurements separate."""
from collections import defaultdict
import csv
import gzip
import json
from pathlib import Path
import re
from statistics import median
import sys


def quantiles(raw, lock_wait=False):
    values = sorted(raw)
    n = len(values)
    return values[n//2], values[(n*95+99)//100-1 if lock_wait else (n-1)*95//100]


def emit_go(path, tag, lines, add, capture):
    data = {}
    for line in lines:
        if not line.startswith("Benchmark"):
            continue
        parts = line.split()
        case = re.sub(r"-[0-9]+$", "", parts[0])
        metrics = {key:float(value) for value,key in zip(parts[2::2],parts[3::2])}
        assert len(parts) % 2 == 0 and len(metrics)*2+2 == len(parts) and case not in data
        data[case] = (int(parts[1]), metrics)
    assert data, path
    verified = set()
    samples = path.with_suffix(".jsonl")
    if samples.is_file():
        for row in map(json.loads,samples.read_text().splitlines()):
            case, prefix = row["case"], row["prefix"]
            n, metrics = data[case]
            assert n == row["n"] and (case,prefix) not in verified
            verified.add((case,prefix))
            a,b = quantiles(row["values"], prefix=="lock-wait-")
            for name, value in (("p50",a),("p95",b)):
                assert metrics[prefix+name+"-ns"]==value, (case,name,value,metrics)
            factor = 20 if prefix=="lock-wait-" and case.endswith("readers-20") else 4 if case.endswith("/concurrent") and not prefix else 1
            assert n*factor==len(row["values"]), (case,prefix)
            capture("ns",row)
    for case,(n,metrics) in data.items():
        label = "Navigation/compact-to-summary" if tag=="navigation" else case
        for key,value in metrics.items():
            count = n
            if key in ("cold-ns","retained-B","document-B","response-B","wire-B","gc-heap-B","warm-heap-B","sampled-peak-B","process-peak-B"):
                count = 1
            elif key.startswith("lock-wait-"):
                count = n*20 if case.endswith("readers-20") else n
            elif case.endswith("/concurrent") and key in ("p50-ns","p95-ns"):
                count = n*4
            add(label,key,count,value)
        if samples.is_file():
            for key in metrics:
                if key.endswith("p95-ns"):
                    assert (case,key.removesuffix("p95-ns")) in verified, (case,key)


def emit_browser(lines, add, capture):
    item, = (json.loads(s.split("real-clock-us ")[1]) for s in lines if "real-clock-us " in s)
    assert item["Failed"] == 0
    capture("chrome",item)
    add("Chrome/History","cold-us",1,item["Cold"])
    for case in ("History","Parse","Accounts","AccountParse","Render","Select"):
        raw = item[case]
        assert len(raw)==40
        p50,p95 = quantiles(raw)
        add("Chrome/"+case,"p50-us",len(raw),p50)
        add("Chrome/"+case,"p95-us",len(raw),p95)
        if case in ("History","Accounts"):
            add("Chrome/"+case,"response-B",1,item["HistoryBytes" if case=="History" else "AccountBytes"])


def emit_app(lines, add, capture):
    groups = defaultdict(lambda:defaultdict(list))
    changes = []
    for line in lines:
        if "app-changes " in line:
            row=json.loads(line.split("app-changes ")[1])
            changes.append(row)
            capture("visibility",row)
            continue
        if "app-window " not in line:
            continue
        row=json.loads(line.split("app-window ")[1])
        capture("app",row)
        window=row["window"]
        page=window["Page"]
        values=groups["App/"+page]
        assert window["WindowUS"]>=9999000 and window["VerifiedUS"]>=window["FrameUS"]>0
        first=not values["window-us"] and len(groups)==1
        values["window-us"].append(window["WindowUS"])
        values[("cold" if first else "enter")+"-us"].append(window["StartupUS"])
        values["frame-us"].append(window["FrameUS"])
        values["verified-us"].append(window["VerifiedUS"])
        for name in ("start","idle","return"):
            phase = "cold" if first and name=="start" else name
            paths=row[name]
            for key,include in (
                ("all",lambda p: True),
                ("account",lambda p: p.startswith("/api/account-") or p.startswith("/api/jobs")),
                ("list",lambda p: p in ("/api/jobs","/api/jobs/query","/api/account-summary")),
            ):
                for field,unit in (("Requests","requests"),("Bytes","B")):
                    values[f"{phase}-{key}-{unit}"].append(sum(v[field] for p,v in paths.items() if include(p)))
        assert 8<=values["idle-list-requests"][-1]<=12
        assert values["return-list-requests"][-1]==1
    assert len(changes)==1 and groups and len(changes[0]["visibilityUS"]) in (3,120)
    for offset,op in enumerate(("discover","move","restore")):
        series = changes[0]["visibilityUS"][offset::3]
        if len(series)==1:
            add("App/changes", op+"-us", 1, series[0])
        else:
            a,b=quantiles(series)
            for suffix,num in (("p50",a),("p95",b),("min",min(series)),("max",max(series))):
                add("App/changes",op+"-us-"+suffix,len(series),num)
    for case, series in groups.items():
        for key,samples in series.items():
            if len(samples)==1 and key.startswith("cold-"):
                add(case,key,1,samples[0])
                continue
            a,b=quantiles(samples)
            for suffix,num in (("p50",a),("p95",b),("min",min(samples)),("max",max(samples)),("mean",sum(samples)/len(samples))):
                add(case,key+"-"+suffix,len(samples),num)


def write_csv(path, header, rows):
    with path.open("w",encoding="utf-8",newline="") as f:
        table = csv.writer(f,lineterminator="\n")
        table.writerow(header)
        table.writerows(rows)


def collect(tree, label, totals, raw, orders, transcripts):
    records = [line.split("\t") for line in (tree/"order.tsv").read_text().splitlines()]
    assert records
    visits=defaultdict(list)
    for tag,idx,side,code,elapsed in records:
        idx=int(idx)
        assert code=="0" and side in ("new","old")
        path=tree/f"{tag}-{idx}-{side}.txt"
        lines=path.read_text().splitlines()
        assert "PASS" in lines and not any("SKIP" in s or "FAIL" in s for s in lines),path
        orders.append([label,tag,idx,side,code,elapsed])
        visits[tag].append((idx,side))
        def capture(unit, row):
            raw.append(dict(suite=label,tag=tag,round=idx,side=side,unit=unit,data=row))
        def add(case,key,count,value):
            results=totals[label,tag,case,key][side]
            assert idx not in results and count>0
            results[idx]=(count,value)
        if tag=="chrome":
            emit_browser(lines,add,capture)
        elif tag=="app":
            emit_app(lines,add,capture)
        elif tag=="resources":
            resource=[s.split("resource ",1)[1] for s in lines if "resource " in s]
            assert any("cycles=5 reads=200" in s for s in resource)
            capture("resource-cycle",resource)
        else:
            emit_go(path,tag,lines,add,capture)
            for line in lines:
                if line.startswith("Benchmark"):
                    transcripts.append([label,tag,str(idx),side,line])
    for tag,order in visits.items():
        assert order==[(i,side) for i in range(1,len(order)//2+1) for side in (("old","new") if i%2 else ("new","old"))], (tag,order)


def main(out, suites):
    totals=defaultdict(lambda: defaultdict(dict))
    raw,orders,transcripts=[],[],[]
    for item in suites:
        name,path=item.split("=",1)
        collect(Path(path),name,totals,raw,orders,transcripts)
    digest=[]
    rounds=[]
    for (suite,tag,case,key),values in sorted(totals.items()):
        assert set(values)=={"old","new"} and values["old"].keys()==values["new"].keys()
        stats=[]
        observations=[]
        for side in ("old","new"):
            samples=values[side]
            obs=[v for _,v in samples.values()]
            count=sum(c for c,_ in samples.values())
            observations.append(obs)
            stats.extend([count,min(obs),median(obs),max(obs)])
            for i,(n,value) in samples.items():
                rounds.append([suite,tag,case,key,side,i,n,value])
        old,new=observations
        assert len(old)==len(new)
        ratio=median(old)/median(new) if median(old)>0 and median(new)>0 else ""
        regressions=sum(y>x*1.05 for x,y in zip(old,new))
        digest.append([suite,tag,case,key,len(old),*stats,ratio,regressions])
    out.mkdir(parents=True,exist_ok=False)
    write_csv(out/"rounds.csv",["suite","tag","case","metric","side","round","n","value"],rounds)
    write_csv(out/"order.csv",["suite","tag","round","side","exit","wall_s"],orders)
    write_csv(out/"summary.csv",["suite","tag","case","metric","rounds","old_n","old_min","old_median","old_max","new_n","new_min","new_median","new_max","ratio","worse_5pct"],digest)
    with (out/"benchmarks.txt").open("w") as f:
        for row in transcripts:
            f.write(" ".join(row)+"\n")
    with (out/"samples.jsonl.gz").open("wb") as f:
        with gzip.GzipFile(fileobj=f,mode="wb",mtime=0) as stream:
            for row in raw:
                stream.write((json.dumps(row,sort_keys=True,separators=(",",":"))+"\n").encode())
    print(f"processes={len(orders)} failed=0 skipped=0 metrics={len(digest)} numerical_records={len(raw)}")

if __name__=="__main__":
    if len(sys.argv)<3:
        raise SystemExit("report.py OUTPUT_DIR <SUITE>=<RESULT_DIR> ...")
    main(Path(sys.argv[1]),sys.argv[2:])
