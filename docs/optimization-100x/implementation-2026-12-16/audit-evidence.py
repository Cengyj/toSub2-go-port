#!/usr/bin/env python3
"""Read-only consistency check for exported observations. No Go, browser or live data required."""
from collections import Counter, defaultdict
import csv
import gzip
import json
from pathlib import Path
import re
from statistics import median
import sys

if not __debug__ or len(sys.argv) not in (2,3) or (len(sys.argv)==3 and sys.argv[2]!="--earlier"):
    raise SystemExit("python3 -B audit-evidence.py MEASUREMENT_FOLDER [--earlier] (without -O)")
directory = Path(sys.argv[1])
earlier = len(sys.argv)==3
if earlier:
    assert directory.name == "earlier"


def rows(name):
    with (directory / (name + ".csv")).open(newline="") as stream:
        yield from csv.DictReader(stream)


def process(record):
    return record["suite"], record["tag"], int(record["round"]), record["side"]


def percentiles(values, waiting=False):
    a = sorted(values)
    assert a and a[0] >= 0
    n = len(a)
    return a[n // 2], a[(95*n+99)//100-1 if waiting else 95*(n-1)//100]


order = defaultdict(list)
runs = set()
for row in rows("order"):
    key = process(row)
    assert key not in runs and row["exit"] == "0" and float(row["wall_s"]) > 0
    runs.add(key)
    order[key[:2]].append(key[2:])
for key, actual in order.items():
    assert actual == [(i, s) for i in range(1, len(actual)//2+1)
                      for s in (("old","new") if i%2 else ("new","old"))], key

rounds = {}
series = defaultdict(lambda: defaultdict(dict))
for row in rows("rounds"):
    run = process(row)
    suffix = row["case"], row["metric"]
    key = run + suffix
    value = int(row["n"]), float(row["value"])
    assert run in runs and key not in rounds and value[0] > 0 and value[1] >= 0
    rounds[key] = value
    series[run[:2]+suffix][run[3]][run[2]] = value
for row in rows("summary"):
    key = tuple(row[k] for k in ("suite", "tag", "case", "metric"))
    values = series.pop(key)
    sides = []
    for side in ("old", "new"):
        pairs = [values[side][i] for i in range(1, int(row["rounds"])+1)]
        a = [v for n,v in pairs]
        assert sum(n for n,v in pairs) == int(row[side+"_n"]), key
        assert [min(a), median(a), max(a)] == [float(row[side+"_"+k]) for k in ("min","median","max")], key
        sides.append(a)
    x, y = map(median,sides)
    assert (float(row["ratio"]) == x/y if x and y else not row["ratio"]), key
    assert sum(b > a*1.05 for a,b in zip(*sides)) == int(row["worse_5pct"]), key
assert not series

seen = set()
raw_quantiles = set()
def check(run, case, metric, count, value):
    key = run + (case, metric)
    assert rounds[key] == (count, value), key


def samples(run, case, keys, values, wait=False):
    for metric, value in zip(keys, percentiles(values, wait)):
        check(run, case, metric, len(values), value)
        key = run + (case, metric)
        assert key not in raw_quantiles
        raw_quantiles.add(key)


with (directory / "benchmarks.txt").open() as stream:
    for line in stream:
        suite, tag, rnd, side, test, n, rest = line.split(maxsplit=6)
        run = suite, tag, int(rnd), side
        assert run in runs
        seen.add(run)
        case = "Navigation/compact-to-summary" if tag == "navigation" else re.sub(r"-[0-9]+$", "", test)
        fields = rest.split()
        assert len(fields) % 2 == 0
        for value, metric in zip(fields[::2], fields[1::2]):
            assert rounds[run+(case,metric)][1] == float(value)
        assert rounds[run+(case,"ns/op")][0] == int(n)

windows = defaultdict(list)
changes = Counter()
counts = Counter()
with gzip.open(directory / "samples.jsonl.gz","rt") as stream:
    for line in stream:
        r = json.loads(line)
        run = process(r)
        assert run in runs
        seen.add(run)
        unit, data = r["unit"], r["data"]
        counts[unit] += 1
        if unit == "ns":
            case = "Navigation/compact-to-summary" if r["tag"] == "navigation" else data["case"]
            prefix = data["prefix"]
            samples(run,case,(prefix+"p50-ns",prefix+"p95-ns"),data["values"],prefix=="lock-wait-")
        elif unit == "chrome":
            assert data["Failed"] == 0
            for phase in ("History","Parse","Accounts","AccountParse","Render","Select"):
                assert len(data[phase]) == 40
                samples(run,"Chrome/"+phase,("p50-us","p95-us"),data[phase])
        elif unit == "app":
            windows[run].append(data)
        elif unit == "visibility":
            assert len(data["visibilityUS"]) in (3,120)
            changes[run] += 1
            for i, name in enumerate(("discover","move","restore")):
                group = data["visibilityUS"][i::3]
                if len(group) == 1:
                    check(run,"App/changes",name+"-us",1,group[0])
                else:
                    samples(run,"App/changes",(name+"-us-p50",name+"-us-p95"),group)
        else:
            assert unit == "resource-cycle" and any("cycles=5 reads=200" in line for line in data)
assert runs == seen
assert set(changes) == set(windows) and all(n==1 for n in changes.values())
for run, observations in windows.items():
    by_page = defaultdict(lambda: defaultdict(list))
    for i, data in enumerate(observations):
        obs = data["window"]
        case = "App/"+obs["Page"]
        series = by_page[case]
        assert obs["VerifiedUS"] >= obs["FrameUS"] > 0 and obs["WindowUS"] >= 9999000
        if i == 0:
            check(run,case,"cold-us",1,obs["StartupUS"])
        else:
            series["enter-us"].append(obs["StartupUS"])
        for name in ("Window","Frame","Verified"):
            series[name.lower()+"-us"].append(obs[name+"US"])
        for phase in ("start","idle","return"):
            group = "cold" if phase == "start" and i==0 else phase
            for category,predicate in (("account",lambda path:path.startswith(("/api/jobs","/api/account-"))),
                                       ("list",lambda path:path in ("/api/jobs","/api/jobs/query","/api/account-summary")),
                                       ("all",lambda path:True)):
                for field,unit in (("Requests","requests"),("Bytes","B")):
                    key = group+"-"+category+"-"+unit
                    value = sum(v[field] for path,v in data[phase].items() if predicate(path))
                    if group == "cold":
                        check(run,case,key,1,value)
                    else:
                        series[key].append(value)
    for case, series in by_page.items():
        for key, values in series.items():
            samples(run,case,(key+"-p50",key+"-p95"),values)
missing = [k for k in rounds if k[-1].endswith(("p95-ns","p95-us","-p95"))
           and k[:-1]+("cpu-ns/op",) not in rounds and k not in raw_quantiles]
if earlier:
    # The very first capacity pilot wrote benchmark lines only. Require
    # this exact exception, never permit it in any production comparison.
    assert {k[0] for k in missing} == {"main"} and len(missing)==90
    assert len([k for k in runs if k[0]=="main"]) == 40
    print("first pilot main: checked 90 reported P95 values against Go output only")
    missing=[]
assert not missing, missing[:3]
print("consistent", len(runs), "processes,", len(rounds), "round metrics,", len(raw_quantiles),
      "quantiles checked against samples,", dict(sorted(counts.items())))
