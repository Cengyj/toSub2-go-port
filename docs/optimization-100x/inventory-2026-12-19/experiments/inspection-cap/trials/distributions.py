#!/usr/bin/env python3
"""Summarize observed serial update costs. Sparse tail estimates equal the sample maximum."""
import csv
import json
import math
from pathlib import Path
from statistics import median
import sys

root = Path(sys.argv[1])
groups = {}
for f in sorted(root.glob("*.jsonl")):
    for line in f.read_text(encoding="utf8").splitlines():
        record = json.loads(line)
        if record["case"] == "update":
            key = f.stem, record["target"], record["n"]
            groups.setdefault(key, []).append(record)
if not groups:
    raise SystemExit("no update samples found")

with (root / "distributions.csv").open("w", encoding="utf8", newline="") as out:
    writer = csv.writer(out)
    writer.writerow(["tree", "target", "n", "phase", "samples", "p50_ns", "p95_nearest_rank_ns",
                     "p99_nearest_rank_ns", "max_ns", "operations_per_timed_second", "cpu_p50_ns",
                     "alloc_p50_bytes", "allocs_p50", "gcs_p50", "stored_p50_bytes"])
    for key, samples in groups.items():
        for name in ["write", "post", "write_plus_post", "hot", "cold"]:
            phases = ("write", "post") if name == "write_plus_post" else (name,)
            def costs(field):
                return [sum(v[p][field] for p in phases) for v in samples]
            times = sorted(costs("elapsed_ns"))
            n = len(times)
            writer.writerow([*key, name, n, median(times), times[math.ceil(n * .95) - 1],
                             times[math.ceil(n * .99) - 1], times[-1], n * 1e9 / sum(times),
                             *[median(costs(k)) for k in ("cpu_ns", "alloc_bytes", "allocs", "gc")],
                             median(v["disk_bytes"] for v in samples)])
