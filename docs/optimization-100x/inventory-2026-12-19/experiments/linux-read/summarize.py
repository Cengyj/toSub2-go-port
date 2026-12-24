#!/usr/bin/env python3
"""Summarize every sample in a complete Linux trial, including negative results."""
import argparse
from collections import defaultdict
import csv
import gzip
import hashlib
import json
import math
from pathlib import Path
import re

from linux_trial import PROBES, SAMPLES


def read_logs(directory):
    for tag in ("formal", "short", "tail"):
        for path in sorted(directory.glob(tag+"-*.log")):
            _, size, turn, side, pkg = path.stem.split("-")
            text = path.read_text()
            warm = re.search(r"WARM (?:items|runs)=(\d+) size=(\d+)", text)
            if not warm or int(warm[2]) != int(size) or f"--- PASS: {PROBES[pkg][0]} " not in text:
                raise ValueError(f"Incomplete probe in {path.name}")
            for row in text.splitlines():
                if row.startswith("AUDIT "):
                    rec = json.loads(row[6:])
                    if int(size) != rec["size"]:
                        raise ValueError(f"Wrong size in {path.name}")
                    yield dict(tag=tag, side=side, turn=int(turn), warm=int(warm[1]), **rec)


def metrics(rows):
    ns = sorted(v for row in rows for v in row["ns"])
    n = len(ns)
    def total(key):
        return sum(row[key] for row in rows)
    def ms(q):
        return ns[math.ceil(q*n)-1]/1e6
    return dict(n=n, qps=n*1e9/total("elapsed_ns"), p50_ms=ms(.50), p95_ms=ms(.95), p99_ms=ms(.99),
                cpu_ms=(total("user_ns")+total("system_ns"))/1e6/n,
                user_ms=total("user_ns")/1e6/n, system_ms=total("system_ns")/1e6/n,
                alloc_bytes=total("alloc_bytes")/n, allocs=total("allocs")/n,
                gc_100=total("gc")*100/n, pause_ns=total("gc_pause_ns")/n,
                peak_kib=max(row["maxrss"] for row in rows), heap_end=total("heap_after")/len(rows))


def summarize(records, output):
    seen = defaultdict(dict)
    for row in records:
        key = row["tag"], row["size"], row["case"]
        group = seen[key]
        idx = row["side"], row["turn"]
        if idx in group:
            raise ValueError(f"Repeated sample group {key} {idx}")
        group[idx] = row
    expected = {("formal",size,case) for size in SAMPLES for _,cases in PROBES.values() for case in cases}
    expected.add(("short",100,"history.first"))
    expected.update({("tail",10000,key) for key in ["read.first","read.exact"]})
    if set(seen) != expected:
        raise ValueError(f"Unexpected or missing series: {set(seen)^expected}")
    rows, headline = [], []
    order = lambda item: (item[0], item[1], item[2].startswith("history."), item[2])
    for tag, size, name in sorted(seen, key=order):
        series = seen[tag,size,name]
        turns = list(range(1,7 if tag=="short" else 5))
        count, cold, changed = SAMPLES[size]
        if name.endswith(".cold"):
            count = cold
        elif name.endswith(("changed", "after-write")):
            count = changed
        if tag=="short":
            count = 1000
        if tag=="tail":
            count = 200
        want = {(side,k) for side in ("control","candidate") for k in turns}
        if set(series) != want or any(len(r["ns"]) != count or r["warm"]*100 < 95*size for r in series.values()):
            raise ValueError(f"Incomplete paired series {tag, size, name}")
        vals = {}
        for side in ("control","candidate"):
            allrows = [series[side,k] for k in turns]
            for key, data in [("all",allrows)]+[(i,[series[side,i]]) for i in turns]:
                m = metrics(data)
                vals[side,key] = m
                rows.append(dict(tag=tag,size=size,case=name,side=side,round=key,**m))
        a,b = (vals[side,"all"] for side in ("control","candidate"))
        ratios = [vals["candidate",i]["qps"]/vals["control",i]["qps"] for i in turns]
        ms = lambda key: f"{a[key]:.3f}→{b[key]:.3f}"
        alloc = 100*(b["alloc_bytes"]/a["alloc_bytes"]-1)
        headline.append(f"| {tag} | {size:,} | {name} | {a['n']} | {b['qps']/a['qps']:.3f}× "
                        f"| {sum(x>1 for x in ratios)}/{len(ratios)} | {ms('p50_ms')} | {ms('p95_ms')} "
                        f"| {ms('p99_ms')} | {ms('cpu_ms')} | {alloc:+.1f}% |")
    with (output/"metrics.csv").open("w") as fp:
        writer = csv.DictWriter(fp,fieldnames=rows[0])
        writer.writeheader()
        writer.writerows(rows)
    (output/"scenarios.md").write_text(
        "# Linux arm64 本地读取对照\n\n"
        "按轮次汇总全部原始样本。每版样本数为该场景全部轮次合计。吞吐比大于 1 表示候选更快。"
        "胜出轮次按吞吐统计。箭头从对照指向候选，延迟和 CPU 的单位均为毫秒。"
        "冷读和部分写后场景不足 100 个样本，P99 只是样本最大值，不作稳定尾延迟推断。"
        "short 为独立的 100 条历史首页复测，tail 为 10,000 条库存复测，均未计入 formal。\n\n"
        "| 对照组 | 规模 | 场景 | 每版样本 | 吞吐比 | 胜出轮次 | P50 | P95 | P99 | CPU | 分配字节变化 |\n"
        "|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|\n" + "\n".join(headline)+"\n")


if __name__=="__main__":
    parser = argparse.ArgumentParser()
    src = parser.add_mutually_exclusive_group(required=True)
    src.add_argument("--logs",type=Path)
    src.add_argument("--raw",type=Path)
    parser.add_argument("--out",type=Path,required=True)
    args = parser.parse_args()
    args.out.mkdir(exist_ok=True,parents=True)
    if args.logs:
        records = list(read_logs(args.logs))
    else:
        data = args.raw.read_bytes()
        if args.raw.suffix==".gz":
            data = gzip.decompress(data)
        records = [json.loads(row) for row in data.splitlines()]
    summarize(records,args.out)
    if args.logs:
        raw = "".join(json.dumps(record,separators=(",",":"))+"\n" for record in records).encode()
        (args.out/"raw.jsonl.gz").write_bytes(gzip.compress(raw, mtime=0))
        (args.out/"raw.jsonl.sha256").write_text(hashlib.sha256(raw).hexdigest()+"  raw.jsonl\n")
