#!/usr/bin/env python3
"""Check folded names and typed map behavior in each supported JSON implementation."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

home = Path(__file__).resolve().parent
out = Path(sys.argv[1]).resolve()
trees = [Path(name).resolve() for name in sys.argv[2:]]
if not trees or len({p.name for p in trees}) != len(trees):
    raise SystemExit("provide source roots with distinct names")
os.umask(0o077)
out.mkdir(exist_ok=False, parents=True)
env = {k: v for k, v in os.environ.items() if not k.startswith("TOSUB2_")}
env.update(GOMAXPROCS="4", GOGC="100", GOFLAGS="-p=3", GOPROXY="off", GOWORK="off", TZ="UTC")
tests = ("^(TestAuditInspectionAliases|TestAuditUnicodeJournals|TestMetadata.*|"
         "TestInspection.*|TestObservation.*|TestSavedObservation.*|Test.*Packed.*|FuzzMetadataDecoders)$")
digests = {}
with tempfile.TemporaryDirectory(prefix="index-compat-") as tmp:
    overlay = Path(tmp).resolve() / "overlay.json"
    for root in trees:
        pkg = root / "internal/authmaterial"
        overlay.write_text(json.dumps({"Replace": {
            str(pkg / "zz_audit_unicode_test.go"): str(home / "unicode.gotxt"),
            str(pkg / "zz_audit_aliases_test.go"): str(home / "alias.gotxt"),
        }}))
        for mode, experiment in [("default", ""), ("portable", "nojsonv2")]:
            env["GOEXPERIMENT"] = experiment
            path = out / (root.name + "-" + mode + ".log")
            cmd = ["go", "test", "-v", "-count=1", "-parallel=2", "-overlay=" + str(overlay),
                   "-run", tests, "./internal/authmaterial", "./internal/replenish"]
            with path.open("w", encoding="utf8") as f:
                proc = subprocess.run(cmd, env=env, cwd=root, stdout=f, stderr=subprocess.STDOUT)
            lines = path.read_text(encoding="utf8").splitlines()
            rows = [s for s in lines if s.startswith("ALIAS ")]
            if proc.returncode or len(rows) != 1:
                raise SystemExit(str(path) + " test failure")
            digests.setdefault(mode, set()).update(rows)
            print(root.name, mode, rows[0], flush=True)
if any(len(values) != 1 for values in digests.values()):
    raise SystemExit("changed results within the same build mode")
