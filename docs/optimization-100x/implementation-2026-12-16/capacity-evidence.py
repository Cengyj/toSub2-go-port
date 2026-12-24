#!/usr/bin/env python3
"""Export the checked page, ownership and cache-size counters, without temporary paths."""
import csv
import json
from pathlib import Path
import re
import sys

if not __debug__ or len(sys.argv) != 4:
    raise SystemExit("capacity-evidence.py MATRIX_EVENTS BOUNDARY_EVENTS OUTPUT_DIRECTORY")


def events(path, expected):
    passes, output = [], []
    with Path(path).open() as source:
        for raw in source:
            item = json.loads(raw)
            assert item["Action"] not in ("skip","fail","build-fail")
            name = item.get("Test","")
            if item["Action"] == "pass" and name and "/" not in name:
                passes.append(name.removeprefix("TestRunHistory"))
            if "Output" in item:
                output.append(item["Output"])
    assert sorted(passes)==sorted(expected)
    return "".join(output)


matrix = events(sys.argv[1], ["CapacityMatrix"])
boundary = events(sys.argv[2], ["OversizePageTransitions","WorkingSet","InteriorOrder"])
rows = {}
for scope, files, key, pages, count in re.findall(
        r"matrix scope=(\w+) files=(\d+) key=(\w+) pages=(\d+) rows=(\d+)",matrix):
    index = scope, int(files), key
    assert index not in rows
    rows[index] = int(pages),int(count)
sizes = {}
for split, cold, changed in re.findall(
        r"working-set split=(true|false) cold_bytes=(\d+) updated_bytes=(\d+)",boundary):
    assert split not in sizes
    sizes[split] = int(cold),int(changed)
    assert min(sizes[split])>0 and max(sizes[split])<=44*1024
assert sorted(sizes)==["false","true"]

# Count distinct owning rows from the fixture, independently of either Go reader.
# Both forms own a child, an overlap is counted once. Mentions do not own it.
def divisible(n,d):
    return (n-1)//d + 1


expected = {}
for scope in ("one","empty","split","skew"):
    for n in (16383,16384,16385,32768,65537):
        owners = divisible(n,401)+divisible(n,373)-divisible(n,401*373)
        for kind, size in (("all",n),("owner",owners),("mention",0)):
            pages = min(4,(size+14)//15+1)+(size+99)//100+1
            expected[scope,n,kind] = pages,size
assert expected == rows and len(rows) == 60
dest = Path(sys.argv[3])
dest.mkdir(exist_ok=True,parents=True)
with (dest/"capacity.csv").open("x",newline="") as output:
    writer = csv.writer(output,lineterminator="\n")
    writer.writerow(["scope","files","filter","pages_checked","rows_at_size_100","failures"])
    for key,value in sorted(rows.items()):
        writer.writerow([*key,*value,0])
with (dest/"working-set.csv").open("x",newline="") as output:
    writer = csv.writer(output,lineterminator="\n")
    writer.writerow(["split","cold_bytes","updated_bytes","max_bytes"])
    for split,values in sorted(sizes.items()):
        writer.writerow([split,*values,44*1024])
print("verified 60 comparisons,",sum(v[0] for v in rows.values()),"pages,",sum(v[1] for v in rows.values()),
      "rows at size 100, failures 0, retained bytes",sizes)
