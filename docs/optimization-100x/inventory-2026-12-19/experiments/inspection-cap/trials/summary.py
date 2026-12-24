#!/usr/bin/env python3
"""Make CSV tables from the warm/cold and adjacent-path JSONL files."""
import csv
import json
from pathlib import Path
from statistics import median
import sys

fields = ("elapsed_ns", "cpu_ns", "alloc_bytes", "allocs", "gc")
phases = ("cost", "write", "post", "hot", "cold")


def samples(directory):
    groups = {}
    for source in sorted(directory.glob("*.jsonl")):
        for line in source.read_text(encoding="utf8").splitlines():
            row = json.loads(line)
            if "n" not in row or not any(key in row for key in phases):
                continue
            loops = row.get("loops", 1)
            key = (source.stem, row["target"], row["n"], row.get("scheduled", "-"), row["case"], loops)
            data = {
                phase + "_" + field: row[phase][field] / loops
                for phase in phases if phase in row
                for field in fields
            }
            if "post" in row:
                for field in fields:
                    data["write_plus_post_" + field] = data["write_" + field] + data["post_" + field]
            groups.setdefault(key, []).append(data)
    return groups


def write_table(directory):
    rows = []
    labels = ("tree", "target", "n", "scheduled", "case", "loops_per_sample")
    for key, values in samples(directory).items():
        row = dict(zip(labels, key))
        row["samples"] = len(values)
        for name in values[0]:
            row[name] = median(value[name] for value in values)
        rows.append(row)
    if not rows:
        raise SystemExit("no timed samples in " + str(directory))
    out = directory / "summary.csv"
    names = list(dict.fromkeys(key for row in rows for key in row))
    with out.open("w", newline="", encoding="utf8") as f:
        writer = csv.DictWriter(f, fieldnames=names)
        writer.writeheader()
        writer.writerows(rows)
    print(out, len(rows), "rows")


for path in sys.argv[1:]:
    write_table(Path(path))
