#!/usr/bin/env python3
"""Validate the single-publisher experiment and report each observation layer separately."""
from collections import defaultdict
import csv
import json
from pathlib import Path
from statistics import median
import sys

input_rows = list(map(json.loads, Path(sys.argv[1]).read_text().splitlines()))
assert len(input_rows) in (84, 120)
rounds, limit = (9, 120) if len(input_rows) == 84 else (13, 160)
group = rounds * 3 + 1
writer = csv.writer(sys.stdout, lineterminator="\n")
writer.writerow("change role metric rounds n minimum median maximum old_div_new pairs_worse_5pct".split())
for index, mode in enumerate(("off-page", "reorder", "append")):
    data = input_rows[index*group:(index+1)*group]
    summary = data[-1]
    assert summary["case"] == mode and summary["publications"] == rounds*limit and summary["reads"] == 2*rounds*limit
    measures = defaultdict(list)
    for i, raw in enumerate(data[:-1]):
        role = ("writer", "old", "new")[i % 3]
        rnd = i//3 + 1
        assert raw["case"] == mode and raw["side"] == role and raw["round"] == rnd
        assert raw["first"] == ("old" if rnd % 2 else "new")
        values = sorted(raw["ns"])
        assert len(values) == limit and min(values) > 0
        for key, slot in (("p50_ns", limit//2), ("p95_ns", (limit-1)*95//100)):
            assert raw[key] == values[slot]
            measures[role, key].append(raw[key])
        if role != "writer":
            measures[role, "cold_ns"].append(raw["cold_ns"])
    for (role, key), seq in measures.items():
        assert len(seq) == rounds and min(seq) > 0
        if key == "p95_ns":
            assert median(seq) == summary["medians_ns"][role]
        pair = ["", ""]
        if role == "new":
            old = measures["old", key]
            pair = [median(old)/median(seq), sum(b > a*1.05 for a, b in zip(old, seq))]
        writer.writerow([mode, role, key, rounds, rounds if key == "cold_ns" else rounds*limit, min(seq), median(seq), max(seq), *pair])
