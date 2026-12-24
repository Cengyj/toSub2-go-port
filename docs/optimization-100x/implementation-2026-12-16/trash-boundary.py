#!/usr/bin/env python3
"""Fault a single temporary Store on the last move commit, without production hooks."""
import json
import os
from pathlib import Path
import runpy
import subprocess
import tempfile

here = Path(__file__).resolve().parent
prior = runpy.run_path(str(here.parent / "round-2026-12-15/commit-boundary.py"))
store = Path.cwd() / "internal/store/store.go"
text = prior["patched_store"](store)
for old, new in [
    ("Last error", "Last error\n    AfterAdmission func()"),
    ("observation.Writes++", """observation.Writes++
        fault := observation.Writes == 2
        if fault && observation.AfterAdmission != nil { observation.AfterAdmission() }"""),
    ('if observation.Fail == "short" || observation.Fail == "full" {',
     'if fault && (observation.Fail == "short" || observation.Fail == "full") {'),
    ('if observation.Fail == "rename"', 'if fault && observation.Fail == "rename"'),
    ('if observation.Fail == "directory"', 'if fault && observation.Fail == "directory"'),
    ('s.Observe.Fail=="file-sync"', 's.Observe.Writes==2 && s.Observe.Fail=="file-sync"'),
]:
    if text.count(old) != 1:
        raise SystemExit("unexpected Store code, update overlay")
    text = text.replace(old, new)

with tempfile.TemporaryDirectory() as work:
    scratch = Path(work)
    (scratch/"store.go").write_text(text)
    file = Path.cwd()/"internal/console/local_trash_boundary_test.go"
    overlay = scratch/"patch.json"
    overlay.write_text(json.dumps({"Replace": {str(store):str(scratch/"store.go"),
        str(file):str(here/"trash-boundary.gotxt")}}))
    cmd = ["go", "test", "-buildvcs=false", "-overlay="+str(overlay), "-p=1", "-shuffle=20261216",
           "-count=3", "-timeout=5m", "-v", "-run", "^TestSyntheticTrashBoundary$", "./internal/console"]
    if os.environ.get("TOSUB2_BOUNDARY_SMOKE") != "1":
        cmd.insert(2, "-race")
    else:
        cmd[cmd.index("-count=3")] = "-count=1"
    result = subprocess.run(cmd, stdout=subprocess.PIPE, text=True,
        env=dict(os.environ, PWD=str(Path.cwd()), GOPROXY="off", GOTELEMETRY="off"))
    if result.returncode:
        for line in result.stdout.splitlines():
            if "FAIL" in line or ".go:" in line or "race" in line.lower() or "panic" in line:
                print(line)
        raise SystemExit("trash boundary matrix failed")
    checks = [line.split("verified ",1)[1] for line in result.stdout.splitlines() if "verified fault=" in line]
    rounds = 3 if "-race" in cmd else 1
    assert len(set(checks))==8 and len(checks)==rounds*8 and all(checks.count(k)==rounds for k in checks)
    print(*sorted(set(checks)), sep="\n")
    print(f"checks={len(checks)} failed=0 restarts={len(checks)} duplicate_publications=0 race={'-race' in cmd}")
