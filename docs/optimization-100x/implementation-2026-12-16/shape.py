#!/usr/bin/env python3
"""Measure numeric stream compressibility, never names or raw records."""
from pathlib import Path
import json, subprocess, tempfile
src=Path.cwd()/"internal/replenish/shape_experiment_test.go"
fixture=Path(__file__).resolve().with_name("shape.gotxt")
with tempfile.TemporaryDirectory() as work:
    manifest=Path(work)/"shape.json"
    manifest.write_text(json.dumps({"Replace":{str(src):str(fixture)}}))
    result=subprocess.run(["go","test","-count=1","-v","-buildvcs=false","-overlay="+str(manifest),"-run","^TestSyntheticIndexShape$","./internal/replenish"],stdout=subprocess.PIPE,text=True)
    if result.returncode or "PASS\n" not in result.stdout:raise SystemExit("fixture failed: "+result.stdout[-500:])
    rows=[s.split("SHAPE ")[1] for s in result.stdout.splitlines() if "SHAPE " in s]
    assert len(rows)==16
    print(*rows,sep="\n")
