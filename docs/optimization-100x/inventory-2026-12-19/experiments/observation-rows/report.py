#!/usr/bin/env python3
"""Check request parity and print per-case metrics. Never pool different test runs."""
import argparse
import json
import math
import random
from pathlib import Path
from statistics import mean, median


def read(file):
    return [json.loads(line) for line in file.read_text().splitlines()]


def compare(name, a, b):
    if len(a["ns"]) != len(b["ns"]) or (a["gets"], a["body"]) != (b["gets"], b["body"]):
        raise ValueError("sample or HTTP mismatch")
    n = len(a["ns"])
    print(f"{name}   n={n}/side   GET/obs={a['gets']:.0f}   response B/obs={a['body']:.0f}   changes=0")
    print("  metric                 A             B           delta")
    for key in ("p50ms", "p95ms", "p99ms", "meanms", "obs/s", "cpu_ms", "B/obs", "allocs/obs", "GC"):
        x, y = a[key], b[key]
        delta = f"{(y / x - 1) * 100:+.2f}%" if x else "-"
        print(f"  {key:<12} {x:>13.3f} {y:>13.3f} {delta:>13}")
    print(f"  allocated bytes saved per row = {(a['B/obs'] - b['B/obs']) / a['size']:.2f}")


def metrics(size, ns, cpu, allocated, count, gc, gets, body):
    n = len(ns)
    ordered = sorted(ns)
    result = {f"p{p}ms": ordered[math.ceil(n * p / 100) - 1] / 1e6 for p in (50, 95, 99)}
    result.update({"size": size, "ns": ns, "meanms": mean(ns) / 1e6, "obs/s": 1e9 / mean(ns),
                   "cpu_ms": cpu / n / 1e6, "B/obs": allocated / n, "allocs/obs": count / n,
                   "GC": gc, "gets": gets / n, "body": body / n})
    return result


def batch(rows):
    ns = [ns for r in rows for ns in r["ns"]]
    if any(r["writes"] or r["gets"] * 100 != r["size"] * r["samples"] or
           r["body_bytes"] != r["bytes"] or len(r["ns"]) != r["samples"] for r in rows):
        raise ValueError("batch sample or HTTP accounting")
    def total(k):
        return sum(r[k] for r in rows)
    return metrics(rows[0]["size"], ns, total("user_ns") + total("system_ns"), total("alloc_bytes"),
                   total("allocs"), total("gc"), total("gets"), total("bytes"))


def paced(r):
    rows = r["rows"]
    turns = [i for i, side in enumerate(r["order"], 1) if side == r["side"]]
    if r["mutations"] or r["gets"] != len(rows) + r["warm"] or [x["turn"] for x in rows] != turns:
        raise ValueError("interleaved sample or HTTP accounting")
    def total(k):
        return sum(x[k] for x in rows)
    return metrics(100, [x["ns"] for x in rows], total("cpu"), total("allocated"), total("objects"),
                   total("gc"), len(rows), r["bytes"] * len(rows) / r["gets"])


def blocks(a, b):
    for key in ("ns", "cpu", "allocated"):
        changes = []
        for start in range(0, len(a["rows"]), 4):
            x, y = [mean(r[key] for r in row["rows"][start:start + 4]) for row in (a, b)]
            changes.append(100 * (y / x - 1))
        print(f"  {key} blocks B<A {sum(d < 0 for d in changes)}/{len(changes)}, median {median(changes):+.2f}%")


def tail_sensitivity(a, b):
    # Resample whole paired eight-turn blocks to preserve execution order within each block.
    rng = random.Random(20261219)
    groups = len(a["rows"]) // 4
    pools = []
    for record in (a, b):
        rows = record["rows"]
        pools.append([[r["ns"] for r in rows[i:i + 4]] for i in range(0, len(rows), 4)])
    delta = []
    for _ in range(4000):
        indexes = [rng.randrange(groups) for _ in range(groups)]
        x, y = [sorted(v for i in indexes for v in p[i])[math.ceil(4 * groups * .95) - 1] for p in pools]
        delta.append(100 * (y / x - 1))
    delta.sort()
    print(f"  paired block bootstrap P95 delta p2.5..p97.5 = {delta[99]:+.2f}% .. {delta[3899]:+.2f}%")


def segments(file):
    data = json.loads(file.read_text())
    order = "ABBABAAB" * 64 + "BAABABBA" * 64
    if data["gets"] != 1030 or data["warm"] != 6 or data["mutations"] or "".join(
            r["Side"] for r in data["rows"]) != order:
        raise ValueError("unexpected single-process trace")
    print(f"\n[{file.parent.name}/segments] single-process diagnostic, all times in ms")
    for i, r in enumerate(data["rows"], 1):
        r["turn"] = i
        r["Sync"] = r["FileSync"] + r["DirectorySync"]
        r["OutsideSync"] = r["Elapsed"] - r["Sync"]
        r["OutsideCommit"] = r["Elapsed"] - r["Commit"]
        r["BeforeWrite"] = r["Commit"] - r["Write"]
        r["WriteOther"] = r["Write"] - r["Sync"]
        if r["WriteOther"] < 0 or r["BeforeWrite"] < 0 or r["Clone"] > r["Scope"]:
            raise ValueError("trace components inconsistent")
    for side in "AB":
        rows = sorted((r for r in data["rows"] if r["Side"] == side), key=lambda r: r["Elapsed"])
        print(side, "n", len(rows), "sum GC", sum(r["GC"] for r in rows),
              "directory flushes per observation", sorted({r["DirectoryCalls"] for r in rows}))
        print("  component       mean        p50        p95        p99        max")
        for field in ("Elapsed", "CPU", "Remote", "Stock", "Scope", "Clone", "Evaluate", "Commit", "BeforeWrite",
                      "Write", "WriteOther", "FileSync", "DirectorySync", "Sync", "OutsideSync", "OutsideCommit"):
            values = sorted(r[field] / 1e6 for r in rows)
            stats = [mean(values)] + [values[math.ceil(len(values) * p) - 1] for p in (.5, .95, .99, 1)]
            print(f"  {field:<15}" + " ".join(f"{v:10.4f}" for v in stats))
        top = rows[-math.ceil(len(rows) * .01):]
        print("  slowest 1%: turn elapsed cpu GC file_sync dir_sync outside_sync scope clone evaluate")
        for r in reversed(top):
            print("   ", r["turn"], *(round(r[k] / 1e6, 4) if k != "GC" else r[k] for k in (
                "Elapsed", "CPU", "GC", "FileSync", "DirectorySync", "OutsideSync", "Scope", "Clone", "Evaluate")))
        print("  sync share of slowest 1% =", round(100 * sum(r["Sync"] for r in top) /
                                                       sum(r["Elapsed"] for r in top), 2), "%")


def show(folder):
    for name, order, count in (("timings", "ABBA", 8), ("small", "BAABABBABAABABBA", 4),
                               ("interleave", "ABBABAAB" * 16, 4), ("tail", "BAABABBA" * 64, 1)):
        rows = read(folder / (name + ".jsonl"))
        grouped = {}
        for row in rows:
            grouped.setdefault((row.get("size", 100), row["case"]), []).append(row)
        if len(grouped) != count:
            raise ValueError("incomplete result set")
        print(f"\n[{folder.name}/{name}]")
        for (size, case), items in sorted(grouped.items()):
            label = f"{size} {case}"
            if name in ("interleave", "tail"):
                a, b = items
                if a["side"] != "A" or b["side"] != "B" or a["order"] != order or b["order"] != order:
                    raise ValueError("unexpected interleaved order")
                compare(label, paced(a), paced(b))
                blocks(a, b)
                if case == "owned.project.missing":
                    tail_sensitivity(a, b)
            else:
                items.sort(key=lambda r: r["turn"])
                if "".join(r["side"] for r in items) != order:
                    raise ValueError("unexpected batch order")
                compare(label, *[batch([r for r in items if r["side"] == s]) for s in "AB"])
        for row in rows:
            if row.get("size") == 10000 and row["case"] == "owned.project.created":
                print("  sampled large arrays", row["turn"], row["side"], row["sampled_stacks_cumulative"])


    if (folder / "segments.json").exists():
        segments(folder / "segments.json")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", nargs="+", type=Path)
    for directory in parser.parse_args().results:
        show(directory)
