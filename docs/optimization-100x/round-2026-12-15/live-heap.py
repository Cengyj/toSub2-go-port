#!/usr/bin/env python3
"""Sample the same lifecycle test after each hot read, before a forced GC."""
import json
import os
from pathlib import Path
import re
from statistics import median
import subprocess
import sys
import tempfile


def run(tree):
    source = tree / "internal/replenish/run_paths_benchmark_test.go"
    code = source.read_text()
    replacements = [
        ("var peak uint64", "var peak uint64\ncurve := make([]uint64, reads-1)"),
        ("peak = max(peak, mem.HeapAlloc)",
         "peak = max(peak, mem.HeapAlloc)\nif i>0 { curve[i-1]=mem.HeapAlloc }"),
        ('sample("stopped", cycle)',
         'sample("stopped", cycle)\nt.Logf("HEAP-CURVE %v",curve)'),
    ]
    with tempfile.TemporaryDirectory(prefix="history-heap-") as scratch:
        for old, new in replacements:
            if code.count(old) != 1:
                raise SystemExit("unexpected resource fixture")
            code = code.replace(old, new)
        patched = Path(scratch) / source.name
        patched.write_text(code)
        overlay = Path(scratch) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(source): str(patched)}}))
        output = subprocess.check_output(
            ["go", "test", "-v", "-count=1", "-buildvcs=false", "-overlay=" + str(overlay),
             "-run", "^TestRunHistoryResourceCycle$", "./internal/replenish"], cwd=tree,
            env=dict(os.environ, PWD=str(tree), GOPROXY="off", GOTELEMETRY="off",
                     TOSUB2_SYNTHETIC_HISTORY_RESOURCES="1"), text=True)
    series = [list(map(int, m.split())) for m in re.findall(r"HEAP-CURVE \[([0-9 ]+)\]", output)]
    assert "\nPASS\n" in output and len(series) == 5 and all(len(r) == 39 for r in series)
    medians = [median(s) for s in series]
    p95 = [sorted(s)[(len(s)-1)*95//100] for s in series]
    return {"heap_bytes": series, "per_cycle_median": medians, "per_cycle_p95": p95,
            "median": median(medians), "p95": median(p95)}


if __name__ == "__main__":
    if len(sys.argv) != 2 or Path(sys.argv[1]).resolve() == Path.cwd():
        raise SystemExit("usage: live-heap.py BASELINE_WITH_FIXTURES")
    print(json.dumps({"old": run(Path(sys.argv[1]).resolve()), "new": run(Path.cwd())}))
