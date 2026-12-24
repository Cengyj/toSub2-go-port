"""Recompute the median of six independent trials with Python 3."""
import csv
import json
import sys
from pathlib import Path
from statistics import median


def trials(rows, version):
    selected = [r for r in rows if r["version"] == version]
    if sorted(int(r["trial"]) for r in selected) != list(range(1, 7)):
        raise ValueError(f"{version} requires exactly one sample from trials 1–6")
    return selected


def summarize_local(folder):
    with (folder / "local.tsv").open(encoding="utf-8") as file:
        rows = list(csv.DictReader(file, delimiter="\t"))
    cases = list(dict.fromkeys(r["case"] for r in rows))
    if len(rows) != 144 or len(cases) != 12:
        raise ValueError("incomplete local results")
    keys = ["p50-ns", "p95-ns", "cpu-ns/op", "B/op", "allocs/op", "body-B", "cs/1k", "peak-MiB"]
    print("case", "version", *keys, sep="\t")
    for case in cases:
        subset = [r for r in rows if r["case"] == case]
        for version in ("old", "new"):
            group = trials(subset, version)
            numbers = []
            for key in keys:
                if key in keys[-3:] and case.startswith("idle-"):
                    numbers.append("")
                else:
                    numbers.append(median(float(r[key]) for r in group))
            print(case, version, *numbers, sep="\t")


def summarize_browser(folder):
    with (folder / "browser.jsonl").open(encoding="utf-8") as file:
        rows = [json.loads(line) for line in file]
    if len(rows) != 12:
        raise ValueError("incomplete browser results")
    for version in ("old", "new"):
        group = [r["metrics"] for r in trials(rows, version)]
        for row in group:
            if row["samples"]["Failed"] or row["initial"] != group[0]["initial"] or row["total"] != group[0]["total"]:
                raise ValueError("failed trial or inconsistent request counts")
            for key in ("DOM", "Frame"):
                samples = sorted(row["samples"][key + "US"])
                if len(samples) != 20 or row[key.lower() + "P50P95US"] != [samples[9], samples[18]]:
                    raise ValueError("browser percentile mismatch")
        print(version, "initial", group[0]["initial"], "total", group[0]["total"])
        for key in ("domP50P95US", "frameP50P95US", "heapBytes"):
            print(key, [median(r[key][i] for r in group) for i in (0, 1)])
        for key in ("ThreadTime", "ProcessTime", "ScriptDuration", "LayoutCount", "RecalcStyleCount"):
            if all(key in r for r in group):
                print(key, median(r[key] for r in group))


if __name__ == "__main__":
    source = Path(sys.argv[1]) if len(sys.argv) > 1 else Path(__file__).parent / "results"
    summarize_local(source)
    summarize_browser(source)
