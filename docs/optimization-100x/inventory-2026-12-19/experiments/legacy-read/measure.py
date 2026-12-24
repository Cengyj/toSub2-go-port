#!/usr/bin/env python3
"""Count local GETs in the same JS fixture, without starting a server."""
from pathlib import Path
import argparse
import csv
import json
import os
import re
import subprocess
import tempfile

CASES = [
    # mode, rows, old/new GET count, old/new read errors
    ("ok", 2000, (20, 20), (0, 0)),
    ("denied", 2000, (1, 1), (2000, 2000)),
    ("legacy", 201, (202, 202), (0, 0)),
    ("expired", 2000, (2001, 9), (2000, 2000)),
    ("origin", 201, (202, 17), (1, 186)),
    ("individual", 25, (26, 26), (1, 1)),
]
TEST = "frontend_inventory_item_states_test.go"


def overlay(source):
    # Retain the production test's fetch stub and its request boundary checks.
    prefix, marker, _ = source.partition('read("ok",ids);')
    if not marker or 'func TestFrontendInventoryItemStates' not in prefix:
        raise ValueError("fixture setup changed")
    for name, count, _, _ in CASES:
        prefix += f'''read("{name}",ids.slice(0,{count}));
`)
    frontendPollingRun(t, vm, `verify({count},requests.length);
assert(settled.every((row,i) => row.id===ids[i]),"selection order changed");`)
    {{
        v, err := vm.RunString(`[requests.length,settled.filter(row=>row.readError).length].join(" ")`)
        if err != nil {{ t.Fatal(err) }}
        t.Log("COUNT {name}", v.String())
    }}
    frontendPollingRun(t, vm, `
'''
    return prefix + chr(96) + ")\n}\n"


def measure(root, fixture, work, side):
    package = root / "internal/console"
    spec = work / "overlay.json"
    spec.write_text(json.dumps({"Replace": {str(package/TEST): str(fixture)}}))
    env = dict(os.environ, GOMAXPROCS="3", GOFLAGS="-p=2", GOPROXY="off", GOWORK="off")
    run = subprocess.run(["go","test","-count=1","-mod=readonly","-overlay="+str(spec),
                          "-run","^TestFrontendInventoryItemStates$","-v","./internal/console"],
                         cwd=root, env=env, check=True, stdout=subprocess.PIPE, text=True)
    counts = re.findall(r" COUNT (\w+) (\d+) (\d+)$", run.stdout, re.M)
    expected = [(name, str(reads[side]), str(errors[side])) for name, _, reads, errors in CASES]
    if counts != expected or "SKIP" in run.stdout or "--- PASS: TestFrontendInventoryItemStates " not in run.stdout:
        raise ValueError(("unexpected counts", counts))
    return counts


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", type=Path, required=True)
    parser.add_argument("--after", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    roots = [x.resolve() for x in (args.before, args.after)]
    if roots[0] == roots[1] or args.output.exists():
        raise ValueError("two distinct stages and new CSV required")
    with tempfile.TemporaryDirectory() as folder:
        work = Path(folder).resolve()
        f = work / TEST
        f.write_text(overlay((roots[1]/"internal/console"/TEST).read_text()))
        results = [measure(root, f, work, i) for i, root in enumerate(roots)]
    with args.output.open("x", encoding="utf-8-sig", newline="") as fp:
        out = csv.writer(fp)
        out.writerow(["mode","items","before_GET","after_GET","before_unverified","after_unverified"])
        for case, a, b in zip(CASES, *results):
            out.writerow([case[0], case[1], a[1], b[1], a[2], b[2]])


if __name__ == "__main__":
    main()
