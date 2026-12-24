#!/usr/bin/env python3
from pathlib import Path
import json
import subprocess
import tempfile
folder=Path(__file__).resolve().parent
path=Path.cwd()/"internal/replenish/trial_streams_test.go"
with tempfile.TemporaryDirectory() as t:
    overlay=Path(t)/"m.json"
    overlay.write_text(json.dumps({"Replace":{str(path):str(folder/"streams.gotxt")}}))
    p=subprocess.run(["go","test","-v","-count=1","-buildvcs=false","-overlay="+str(overlay),"-run","^TestSyntheticTimeStreams$","./internal/replenish"],stdout=subprocess.PIPE,text=True)
    rows=[s.split("STREAM ")[1] for s in p.stdout.splitlines() if "STREAM " in s]
    assert not p.returncode and len(rows)==150 and "PASS\n" in p.stdout
    print("shape,rows,order,uncompressed,s2,flate")
    for row in rows: print(row.replace(" ",","))
