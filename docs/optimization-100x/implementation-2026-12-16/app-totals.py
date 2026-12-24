#!/usr/bin/env python3
"""Whole-window totals and endpoint accounting. This complements, not replaces, the per-round P95."""
from collections import Counter, defaultdict
import csv
import gzip
import json
from pathlib import Path
from statistics import median
import sys

if len(sys.argv) not in (2,3) or len(sys.argv)==3 and sys.argv[2]!="--inventory-only":
    raise SystemExit("app-totals.py RESULTS [--inventory-only]")
directory = Path(sys.argv[1])
summary = defaultdict(lambda: defaultdict(list))
calls = defaultdict(Counter)
windows = Counter()
changes = Counter()
pages = {"app": "inventory", "app-settings": "settings", "app-monitor": "monitor",
         "app-trash": "trash", "app-changes": "inventory"}


if len(sys.argv)==3:
    pages = {"app": "inventory"}


def include(path, category):
    if category == "list":
        return path in ("/api/account-summary", "/api/jobs", "/api/jobs/query")
    if category == "account":
        return path.startswith(("/api/account-", "/api/jobs"))
    return True


def account(phase, observations):
    for path, stats in observations.items():
        assert path.startswith("/api/") and "?" not in path
        assert set(stats) == {"Requests", "Bytes"} and stats["Requests"] > 0 and stats["Bytes"] >= 0
        calls[suite, rnd, side, phase, path].update(stats)
    for category in ("list", "account", "all"):
        for metric in ("Requests", "Bytes"):
            n = sum(v[metric] for p, v in observations.items() if include(p, category))
            summary[suite, phase, category, metric][side, rnd].append(n)


with gzip.open(directory/"samples.jsonl.gz", "rt") as stream:
    for raw in stream:
        row = json.loads(raw)
        suite = row["suite"]
        if suite not in pages:
            continue
        rnd, side, data = row["round"], row["side"], row["data"]
        key = suite, side, rnd
        if row["unit"] == "visibility":
            changes[key] += 1
            assert changes[key] == 1 and len(data["visibilityUS"]) == (120 if suite == "app-changes" else 3)
            account("changes", data["traffic"])
            continue
        assert row["unit"] == "app" and data["window"]["Page"] == pages[suite]
        assert data["window"]["WindowUS"] >= 9999000
        windows[key] += 1
        assert data["return"]["/api/jobs"]["Requests"] == 1
        assert data["idle"].get("/api/jobs" if side == "new" else "/api/account-summary") is None
        whole = defaultdict(Counter)
        for phase in ("start", "idle", "return"):
            account("cold" if phase == "start" and windows[key] == 1 else phase, data[phase])
            for endpoint, observation in data[phase].items():
                whole[endpoint].update(observation)
        # Sum within one window before taking any quantile. The first
        # cycle includes cold start, the remaining 39 include re-entry.
        account("whole", whole)
for suite in pages:
    for rnd in range(1,6):
        for side in ("old", "new"):
            key = suite, side, rnd
            assert changes[key] == 1 and windows[key] == (1 if suite == "app-changes" else 40), key
assert len(windows) == len(changes) == 10*len(pages)
with (directory/"app-routes.csv").open("x", newline="") as f:
    writer = csv.writer(f, lineterminator="\n")
    writer.writerow(["suite", "round", "side", "phase", "path", "requests", "body_B"])
    for key, metric in sorted(calls.items()):
        writer.writerow([*key, metric["Requests"], metric["Bytes"]])
with (directory/"app-totals.csv").open("x", newline="") as f:
    writer = csv.writer(f, lineterminator="\n")
    writer.writerow(["suite", "phase", "category", "unit", "side", "n", "sum", "min", "median_round_p50",
                     "median_round_p95", "max", "sum_old_div_new"])
    for key, series in sorted(summary.items()):
        assert len(series) == 10
        totals = {}
        emit = []
        for side in ("old","new"):
            sets = [sorted(series[side, rnd]) for rnd in range(1, 6)]
            values = [v for items in sets for v in items]
            p50 = median(a[len(a)//2] for a in sets)
            p95 = median(a[(len(a)-1)*95//100] for a in sets)
            totals[side] = sum(values)
            emit.append([*key,side,len(values),sum(values),min(values),p50,p95,max(values)])
        ratio = totals["old"]/totals["new"] if min(totals.values()) > 0 else ""
        for row in emit:
            writer.writerow([*row, ratio])
print("checked",sum(windows.values()),"windows,",len(changes),"change sequences, no missing phases")
