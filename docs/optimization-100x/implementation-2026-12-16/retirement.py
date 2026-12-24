#!/usr/bin/env python3
"""Instrument existing tickers only in a disposable test build. The schedule stays paused."""
from pathlib import Path
import csv
import json
import os
import subprocess
import sys
import tempfile

here = Path(__file__).resolve().parent
old, new = Path(sys.argv[1]).resolve(), Path.cwd()
assert old != new and (old/"internal/replenish/service.go").is_file()
writer = csv.writer(sys.stdout, lineterminator="\n")
writer.writerow("side cycle stage heap_bytes goroutines open_fds schedule_tickers indexes index_bytes occupied_gates close_ns".split())
for label, tree in (("old", old), ("new", new)):
    with tempfile.TemporaryDirectory() as folder:
        temp = Path(folder).resolve()
        base = tree/"internal/replenish"
        service = (base/"service.go").read_text()
        mark = "timer := time.NewTicker(5 * time.Second)\n\tdefer timer.Stop()"
        assert service.count(mark) == 1
        service = service.replace(mark, """timer := time.NewTicker(5 * time.Second)
    traceRunTimers.Add(1)
    defer func() { timer.Stop(); traceRunTimers.Add(-1) }()""")
        case = (here/"retirement.gotxt").read_text()
        # The opening oversized combined scope has no index. Fail if this
        # premise changes instead of reporting an unmeasured capacity.
        size = "int(historyFootprint(t, idx))" if label == "new" else 'func() int { if idx != nil { t.Fatal("unexpected opening index") }; return 0 }()'
        files = {"service.go": service,
                 "test_timer_accounting.go": 'package replenish\nimport "sync/atomic"\nvar traceRunTimers atomic.Int64\n',
                 "test_resource_release_test.go": case.replace("INDEX_BYTES",size)}
        replace = {}
        for name, body in files.items():
            (temp/name).write_text(body)
            replace[str(base/name)] = str(temp/name)
        overlay = temp/"overlay.json"
        overlay.write_text(json.dumps({"Replace": replace}))
        completed = subprocess.run(["go", "test", "-count=1", "-buildvcs=false", "-mod=readonly", "-v",
                                    "-timeout=25m", "-overlay="+str(overlay),
                                    "-run", "^TestHistoryResourceRelease$", "./internal/replenish"],
                                   cwd=tree, env=dict(os.environ, PWD=str(tree)), stdout=subprocess.PIPE, text=True)
        if completed.returncode or "PASS\n" not in completed.stdout or "SKIP" in completed.stdout:
            raise SystemExit(completed.stdout[-700:])
        rows = [s.split("HELD ")[1].split() for s in completed.stdout.splitlines() if "HELD " in s]
        assert [(int(r[0]), r[1]) for r in rows] == [(0, "before")] + [
            (i, stage) for i in range(1, 6) for stage in ("warm", "steady", "stopped", "released")]
        for r in rows:
            assert len(r) == 10 and int(r[8]) == 0
            if r[1] in ("stopped", "released"):
                assert not any(map(int, r[5:9]))
            elif label == "new" and r[1] in ("warm", "steady"):
                assert int(r[6]) == 2 and 0 < int(r[7]) <= 704*1024
            writer.writerow([label, *r])
