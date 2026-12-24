#!/usr/bin/env python3
"""Export only measured numbers and viewport labels. Test logs stay private."""
import csv
import json
from pathlib import Path
import re
from statistics import median
import sys

source, out = map(Path, sys.argv[1:])
views = []
for group in ("chrome", "pages"):
    for raw in (source/(group+".json")).read_text().splitlines():
        event = json.loads(raw)
        match = re.fullmatch(r"TestFrontend([A-Za-z]+)InBrowser/(320|390|1280|1440)/(light|dark)", event.get("Test", ""))
        if match and event["Action"] in ("pass", "fail", "skip"):
            views.append([*match.groups(), event["Action"], event.get("Elapsed", "")])
assert all(row[3] == "pass" for row in views)
assert len(views) == len(set(tuple(row[:3]) for row in views))
for suite in ("AccountVisibility", "AccountReturn"):
    assert {(v[1],v[2]) for v in views if v[0] == suite} == {
        (width, theme) for width in ("320","390","1280","1440") for theme in ("light","dark")
    }

# go test -json can split one long record into several output events.
text = "".join(json.loads(line).get("Output", "") for line in (source/"timing.json").read_text().splitlines())
records = [json.loads(line.split("real-clock-us ",1)[1]) for line in text.splitlines() if "real-clock-us " in line]
assert len(records) == 5
phases = ("History", "Parse", "Accounts", "AccountParse", "Render", "Select")
keys = {"Failed", "Cold", "HistoryBytes", "AccountBytes", *phases}
times = []
for rnd, entry in enumerate(records, start=1):
    assert set(entry) == keys and entry["Failed"] == 0
    for field, value in entry.items():
        if field in phases:
            assert isinstance(value, list) and len(value) == 40 and all(isinstance(t, int) and t >= 0 for t in value)
            values = sorted(value)
            times.append((rnd, field, 40, values[20], values[37], ""))
        else:
            assert isinstance(value, int) and value >= 0
            times.append((rnd, field, 1, "", "", value))
out.mkdir(parents=True, exist_ok=True)
with (out/"browser-views.csv").open("x", newline="") as f:
    writer = csv.writer(f, lineterminator="\n")
    writer.writerow(["suite", "css_width", "theme", "result", "wall_s"])
    writer.writerows(sorted(views))
with (out/"browser-readings.csv").open("x", newline="") as f:
    writer = csv.writer(f, lineterminator="\n")
    writer.writerow(["round", "field", "n", "p50_us", "p95_us", "one_value"])
    writer.writerows(times)
with (out/"browser-readings.jsonl").open("x") as dest:
    for entry in records:
        print(json.dumps(entry, separators=(",",":")), file=dest)
print("viewport cases", len(views), "failed 0 skipped 0")
for phase in phases:
    samples = [row[4] for row in times if row[1] == phase]
    print(phase, "P95 us", min(samples), median(samples), max(samples))
