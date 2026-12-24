"""Recompute either recent-receipt comparison from its complete JSONL file."""
from collections import defaultdict
from itertools import chain
import json
import math
from pathlib import Path
import sys


def load(path):
    # Collect one process per size, version and round. A partial process must
    # not silently disappear from the comparison or shift samples between runs.
    runs = defaultdict(dict)
    for line in path.read_text().splitlines():
        record = json.loads(line)
        key = record["size"], record["variant"], record["round"]
        case = record["case"] if "case" in record else record["kind"]
        if case in runs[key]:
            raise ValueError(f"duplicate {case} in {key}")
        runs[key][case] = record

    rounds = {key[2] for key in runs}
    cases = {"plain.open", "plain.stable", "plain.changed"}
    if rounds == {1, 2}:
        samples = {100: 50, 1000: 24, 10000: 9, 100000: 4}
        cases.update({"observed.open", "observed.stable", "observed.triple", "observed.changed"})
    elif rounds == {3, 4}:
        samples = {100: 350, 100000: 16}
    else:
        raise ValueError("expected either both main rounds or both plain rounds")
    if {key[0] for key in runs} == {100}:
        samples = {100: 2}  # run.py --smoke
    if set(runs) != {(n, side, r) for n in samples for side in ("base", "candidate") for r in rounds}:
        raise ValueError("missing or unexpected size, side or round")

    for key, batch in runs.items():
        if set(batch) != cases | {"AUDITHTTP"}:
            raise ValueError(f"incomplete cases or missing HTTP receipt in {key}")
        size, _, number = key
        receipt = batch["AUDITHTTP"]
        if receipt["values"] != runs[size, "base", number]["AUDITHTTP"]["values"]:
            raise ValueError(f"inconsistent HTTP receipts in {key}")
        for case in cases:
            item = batch[case]
            if len(item["ns"]) != samples[size] or item["start"] != receipt["start"]:
                raise ValueError(f"wrong sample count or mismatched run in {key} {case}")
    return runs, samples, cases, rounds


def metrics(items):
    ns = sorted(chain.from_iterable(r["ns"] for r in items))
    n = len(ns)

    def total(field):
        return sum(r[field] for r in items)

    percentiles = [ns[math.ceil(n * p / 100) - 1] / 1e6 for p in (50, 95, 99)]
    cpu = (total("user_ns") + total("system_ns")) / n / 1e6
    return [*percentiles, cpu, total("alloc_bytes") / n / 1e6, 1e9 * n / total("elapsed_ns"), total("body_bytes") / n]


def report(path):
    runs, samples, cases, rounds = load(path)
    output = ["| 明细数 | HTTP 场景 | 每版 n | P50 ms | P95 ms | P99 ms | 平均 CPU ms | 分配 MB | 吞吐量每秒 | 响应字节 | P50 加速 |",
              "| " + " | ".join(["---"] * 11) + " |"]
    for size in sorted(samples):
        for case in sorted(cases):
            a, b = [metrics([runs[size, side, r][case] for r in rounds]) for side in ("base", "candidate")]
            if a[-1] != b[-1]:
                raise ValueError(f"body size mismatch at {size} {case}")
            cells = [f"{x:.{digits}f} → {y:.{digits}f}" for x, y, digits in zip(a, b, (3, 3, 3, 3, 3, 1))]
            row = [size, case, samples[size] * len(rounds), *cells, round(a[-1]), f"{a[0] / b[0]:.2f}×"]
            output.append("| " + " | ".join(map(str, row)) + " |")
    print("\n".join(output))


if __name__ == "__main__":
    report(Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).with_name("results") / "results.jsonl")
