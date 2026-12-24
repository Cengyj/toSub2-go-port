#!/usr/bin/env python3
"""Read the unsummarized compare.sh output. Write long-form CSV to stdout."""
import csv
import json
from pathlib import Path
import re
from statistics import median
import sys


def benchmarks(text):
    for line in text.splitlines():
        if line.startswith("Benchmark"):
            name, n, *pairs = line.split()
            assert len(pairs) % 2 == 0 and pairs
            metrics = {key: float(value) for value, key in zip(pairs[::2], pairs[1::2])}
            metrics["ops/s"] = 1e9 / metrics["ns/op"]
            yield re.sub(r"-\d+$", "", name), int(n), metrics


def chrome(text):
    marker, = [line for line in text.splitlines() if "real-clock-us " in line]
    values = json.loads(marker.split("real-clock-us ")[1])
    assert values["Failed"] == 0
    yield "Chrome/History/cold", 1, {"elapsed-us": values["Cold"]}
    for key in ("History", "Parse", "Accounts", "AccountParse", "Render", "Select"):
        timings = sorted(values[key])
        n = len(timings)
        assert n == 40
        metrics = {"p50-us": timings[n // 2], "p95-us": timings[(n - 1) * 95 // 100]}
        if key in ("History", "Accounts"):
            metrics["response-B"] = values["HistoryBytes" if key == "History" else "AccountBytes"]
        yield "Chrome/" + key, n, metrics


def resources(text):
    """Keep the five real lifecycle samples separate from timing rounds."""
    measurements = [line.split("resource ")[1] for line in text.splitlines()
                    if ": resource " in line]
    assert len(measurements) == 22
    for line in measurements:
        values = dict(entry.split("=") for entry in line.split())
        if "peak_sampled_heap" in values:
            assert values["cycles"] == "5" and values["reads"] == "200"
            yield "History/lifetime", 1, {"sampled-peak-B": int(values["peak_sampled_heap"])}
        elif "closed_ns" in values:
            yield "History/close-three", 1, {"elapsed-ns": int(values["closed_ns"])}
        else:
            yield "History/" + values["stage"], 1, {
                key: int(values[key]) for key in ("heap", "heap_inuse", "goroutines", "fd")
            }


def samples(tag, name, n, key):
    if key in ("cold-ns", "retained-B", "document-B", "response-B", "wire-B"):
        return 1
    if key.startswith("lock-wait-"):
        return 20 * n
    if tag == "paths" and name.endswith("/concurrent") and key in ("p50-ns", "p95-ns"):
        return 4 * n
    return n


def collect(directory, initial):
    table = {}
    archive = json.loads(directory.read_text()) if directory.is_file() else None

    def read(name):
        return archive[name] if archive is not None else (directory / name).read_text()

    def append(tag, side, rows, lock=False):
        for name, n, metrics in rows:
            for key, value in metrics.items():
                row = table.setdefault((tag, name, key), {"old": [], "new": []})
                row[side].append((value, samples(tag, name, n, key)))
            if lock:
                append("locked", side, [(name, n, metrics)])

    if initial:
        append("locked", "old", benchmarks(initial.read_text()))
    files = set()
    order = read("order.txt").splitlines()
    for i, line in enumerate(order):
        tag, round_no, side = line.split()
        assert side == ("old" if (int(round_no) + i) % 2 else "new"), line
        assert order[i ^ 1].split()[:2] == [tag, round_no], line
        raw = f"{tag}-{round_no}-{side}.txt"
        assert raw not in files
        files.add(raw)
        text = read(raw)
        assert "\nPASS\n" in text and "SKIP" not in text, raw
        if tag == "resources":
            append(tag, side, resources(text))
            continue
        rows = list(chrome(text) if tag == "chrome" else benchmarks(text))
        assert rows, raw
        append(tag, side, rows, initial and side == "new" and tag == "main")
    return table


def write_table(table):
    out = csv.writer(sys.stdout, lineterminator="\n")
    out.writerow(["suite", "scenario", "metric", "old_rounds", "new_rounds",
                  "old_samples", "new_samples", "old_min", "old_median", "old_max",
                  "new_min", "new_median", "new_max", "ratio", "pairs_worse_5pct"])
    for (tag, name, key), row in sorted(table.items()):
        old, new = [[v for v, _ in row[side]] for side in ("old", "new")]
        assert old and new and (tag == "locked" or len(old) == len(new)), (tag, name, key)
        if key in ("response-B", "wire-B"):
            assert len(set(old + new)) == 1, (tag, name, old, new)
        costs = key != "ops/s"
        a, b = (median(old), median(new)) if costs else (median(new), median(old))
        ratio = f"{a/b:.9g}" if a and b else ""
        regressions = ""
        if tag not in ("locked", "resources") and all(old) and all(new):
            regressions = sum(y > x * 1.05 if costs else y < x * .95
                              for x, y in zip(old, new))
        out.writerow([tag, name, key, len(old), len(new),
                      *[sum(n for _, n in row[side]) for side in ("old", "new")],
                      *[f"{fn(values):.12g}" for values in (old, new) for fn in (min, median, max)],
                      ratio, regressions])


if __name__ == "__main__":
    if len(sys.argv) not in (2, 3):
        raise SystemExit("usage: summary.py MEASUREMENT_DIRECTORY_OR_JSON [INITIAL_HISTORY_TXT]")
    write_table(collect(Path(sys.argv[1]), Path(sys.argv[2]) if len(sys.argv) == 3 else None))
