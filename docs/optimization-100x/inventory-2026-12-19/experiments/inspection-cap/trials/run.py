#!/usr/bin/env python3
"""Run local inspection probes in serial, with optional CPU and heap diagnostics."""
import argparse
import json
import os
from pathlib import Path
import platform
import subprocess
import tempfile

counts = {"cross": 2, "parts": 180, "profile": 180, "flow": 24, "safety": 2, "adjacent": 50,
          "warm": 100, "retention": 36, "coarse": 20, "verify": 8}
cli = argparse.ArgumentParser(description=__doc__)
cli.add_argument("kind", choices=counts)
cli.add_argument("out", type=Path, help="new result directory")
cli.add_argument("trees", nargs="+", type=Path, help="isolated source roots with different names")
args = cli.parse_args()
kind = args.kind
test = {"profile": "parts", "verify": "flow", "coarse": "retention", "warm": "adjacent"}.get(kind, kind)
home = Path(__file__).resolve().parent
fixture = home.parent / "repro" / "capacity.gotxt"
if not fixture.is_file():
    raise SystemExit("missing sibling repro/capacity.gotxt")
if len({tree.name for tree in args.trees}) != len(args.trees):
    raise SystemExit("use source directories with distinct names")
os.umask(0o077)
out = args.out.resolve()
out.mkdir(exist_ok=False, parents=True)
env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "AUDIT_CROSS_"))}
env.update(GOMAXPROCS="4", GOGC="100", GOFLAGS="-p=3", GOPROXY="off", GOWORK="off",
           TZ="UTC", AUDIT_INDEX_MODE=kind)

with tempfile.TemporaryDirectory(prefix="audit-index-") as td:
    tmp = Path(td).resolve()
    env.update(TMPDIR=str(tmp), TEMP=str(tmp), TMP=str(tmp))
    cpu = tmp / "cpu.go"
    if platform.system() in ("Darwin", "Linux"):
        cpu.write_text("""package replenish
import "syscall"
func auditIndexCPU() int64 {
    var u syscall.Rusage
    if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil { panic("getrusage") }
    return u.Utime.Nano()+u.Stime.Nano()
}
""")
    else:
        cpu.write_text("package replenish\nfunc auditIndexCPU() int64 { return 0 }\n")
    for source in args.trees:
        root = source.resolve()
        name = root.name
        pkg = root / "internal/replenish"
        replacements = {
            str(pkg / "zz_audit_fixture_test.go"): str(fixture),
            str(pkg / "zz_audit_cpu_test.go"): str(cpu),
            str(pkg / "zz_audit_test.go"): str(home / (test + ".gotxt")),
        }
        if kind == "coarse":
            suffix = {"Darwin": "darwin", "Linux": "linux"}.get(platform.system())
            if suffix:
                src = root / "internal/privatefile" / ("version_" + suffix + ".go")
                forced = tmp / "coarse.go"
                forced.write_text('package privatefile\nimport "os"\nfunc VersionOf(os.FileInfo) Version{return Version{}}\n')
                replacements[str(src)] = str(forced)
        overlay = tmp / "overlay.json"
        overlay.write_text(json.dumps({"Replace": replacements}))
        run = "^TestAuditInspection" + test.title() + "$"
        cmd = ["go", "test", "-count=1", "-timeout=15m", "-overlay=" + str(overlay), "-v", "-run=" + run]
        if kind == "profile":
            cmd.extend(["-o", str(tmp / "prof.test"), "-memprofile=" + str(out / (name + ".mem"))])
        if kind in ("verify", "safety"):
            cmd.append("-race")
        cmd.append("./internal/replenish")
        log = out / (name + ".log")
        with log.open("w", encoding="utf8") as f:
            proc = subprocess.run(cmd, cwd=root, env=env, stdout=f, stderr=subprocess.STDOUT)
        lines = log.read_text(encoding="utf8").splitlines()
        rows = [line[6:] for line in lines if line.startswith("INDEX ")]
        if proc.returncode or len(rows) != counts[kind]:
            raise SystemExit(name + " failed\n" + "\n".join(lines[-10:]))
        (out / (name + ".jsonl")).write_text("\n".join(rows) + "\n", encoding="utf8")
        print(name, len(rows), lines[-1], flush=True)
        if kind == "profile":
            profile = ["go", "tool", "pprof", "-top", "-alloc_space", "-nodecount=35",
                       str(tmp / "prof.test"), str(out / (name + ".mem"))]
            with (out / (name + ".pprof.txt")).open("w", encoding="utf8") as f:
                subprocess.run(profile, cwd=root, env=env, stdout=f, stderr=subprocess.STDOUT, check=True)
