#!/usr/bin/env python3
"""Count actual Go test events. Do not export raw console output or parameter values."""
from collections import Counter, defaultdict
import csv
import json
from pathlib import Path
import re
import sys


def parse(group, source):
    assert re.fullmatch("[a-z0-9-]+",group)
    result=defaultdict(Counter)
    totals=Counter()
    open_cases=Counter()
    for line in Path(source).read_text().splitlines():
        if not line.strip():
            continue
        obj=json.loads(line)
        status=obj["Action"]
        if status not in ("pass","fail","skip","run"):
            continue
        pkg=obj.get("Package","").removeprefix("tosub2-go-port/")
        assert re.fullmatch(r"[A-Za-z0-9_./-]+",pkg)
        name=obj.get("Test","")
        root=name.split("/")[0]
        if not name:
            totals["pkg_"+status]+=1
            continue
        assert root.isidentifier()
        if status=="run":
            open_cases[pkg,name]+=1
            continue
        open_cases[pkg,name]-=1
        metric=("top_" if name==root else "sub_")+status
        result[pkg,root][metric]+=1
        totals[metric]+=1
    assert not any(open_cases.values()),group
    assert result and totals["top_pass"] + totals["top_fail"] + totals["top_skip"] > 0, group
    return result,totals


if __name__=="__main__":
    if len(sys.argv)<2:
        raise SystemExit("test-counts.py GROUP=go-test-events.json ...")
    cols=[part+"_"+status for part in ("top","sub","pkg") for status in ("pass","fail","skip")]
    out=csv.writer(sys.stdout,lineterminator="\n")
    out.writerow(["suite","package","test",*cols])
    for pair in sys.argv[1:]:
        group,src=pair.split("=",1)
        cases,totals=parse(group,src)
        out.writerow([group,"*","*",*(totals[k] for k in cols)])
        for (pkg,root),n in sorted(cases.items()):
            out.writerow([group,pkg,root,*(n[k] for k in cols)])
