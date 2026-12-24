"""Summarize raw sample groups without averaging per-process percentiles."""
from collections import defaultdict
import json
import math
from pathlib import Path
import sys


def describe(path):
    groups = defaultdict(list)
    for line in path.read_text().splitlines():
        row = json.loads(line)
        if "case" in row:
            groups[row["size"], row["case"], row["variant"]].append(row)
    if not groups:
        raise ValueError("no measurements in " + str(path))
    print("| 日志数 | 路径 | 版本 | n | P50 / P95 / P99 ms | 次/s | CPU ms | 分配 MB | 分配次数 | GC/次 | 进程峰值 RSS MB |")
    print("|---:|---|---|---:|---:|---:|---:|---:|---:|---:|---:|")
    for key, rows in sorted(groups.items()):
        times = sorted(ns for r in rows for ns in r["ns"])
        n = len(times)
        def total(field):
            return sum(row[field] for row in rows)
        values = (*key, n,
                  " / ".join(f"{times[math.ceil(n*p/100)-1]/1e6:.3f}" for p in (50, 95, 99)),
                  f"{n*1e9/total('elapsed_ns'):.2f}",
                  f"{(total('user_ns')+total('system_ns'))/1e6/n:.3f}",
                  f"{total('alloc_bytes')/n/1e6:.3f}", f"{total('allocs')/n:.1f}",
                  f"{total('gc')/n:.2f}", f"{max(r['maxrss'] for r in rows)/1e6:.2f}")
        print("| " + " | ".join(map(str, values)) + " |")
    print()


if __name__ == "__main__":
    for path in sys.argv[1:]:
        describe(Path(path))
