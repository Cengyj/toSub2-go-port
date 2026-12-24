#!/usr/bin/env python3
"""Read two streams from go list -json ./... . Export paths only, without local build paths."""
import json
import sys
from pathlib import Path


def packages(filename):
    remaining = Path(filename).read_text().strip()
    decoder = json.JSONDecoder()
    found = {}
    while remaining:
        data, end = decoder.raw_decode(remaining)
        remaining = remaining[end:].lstrip()
        path = data["ImportPath"]
        assert path not in found and not data.get("Error") and not data.get("DepsErrors")
        found[path] = data
    return found


def analyze(old, new):
    assert old.keys() == new.keys() and old
    internal = "tosub2-go-port/internal/"
    for package in ("application","replenish","inventory","jobs","store","privatefile","maintenance"):
        assert internal + "console" not in new[internal+package]["Deps"], package
    result = {"packages":len(new)}
    for side, data in (("old",old),("new",new)):
        edges = {name:sorted(i for i in info.get("Imports",[]) if i in data)
                 for name,info in sorted(data.items())}
        result[side] = {"direct":edges, "internal_edges":sum(map(len,edges.values())),
                        "third_party":sorted({i for info in data.values() for i in info.get("Imports",[]) if "." in i.split("/")[0]})}
    def edges(data):
        return {(n,imp) for n, p in data.items() for imp in p.get("Imports",[])}
    result["added"] = sorted(edges(new)-edges(old))
    result["removed"] = sorted(edges(old)-edges(new))
    assert result["old"]["third_party"] == result["new"]["third_party"]
    assert not any(imp in old for name,imp in result["added"])
    return result


if __name__=="__main__":
    if len(sys.argv)!=3:
        raise SystemExit("dependencies.py OPENING_LIST CURRENT_LIST")
    print(json.dumps(analyze(*map(packages,sys.argv[1:])),indent=1,sort_keys=True))
