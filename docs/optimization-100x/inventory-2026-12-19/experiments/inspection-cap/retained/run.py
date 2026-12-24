#!/usr/bin/env python3
"""Serial synthetic inspection capacity and downgrade probe. No source rewrites."""
import argparse
import json
import os
from pathlib import Path
import platform
import subprocess
import tempfile

cli = argparse.ArgumentParser(description=__doc__)
cli.add_argument("before", type=Path, help="original source tree")
cli.add_argument("after", type=Path, help="candidate source tree")
cli.add_argument("output", type=Path, help="new directory for non-sensitive result logs")
args = cli.parse_args()
os.umask(0o077)
home = Path(__file__).resolve().parent
out = args.output.resolve()
out.mkdir(mode=0o700, parents=True, exist_ok=False)
env = {k: v for k, v in os.environ.items() if not k.startswith("TOSUB2_")}
env.update(GOMAXPROCS="4", GOGC="100", GOFLAGS="-p=3", GOPROXY="off", GOWORK="off", TZ="UTC")
with tempfile.TemporaryDirectory(prefix="inspection-cap-") as tmp:
    scratch = Path(tmp).resolve()
    cpu = scratch / "cpu.go"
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
    overlay = scratch / "overlay.json"
    env.update(AUDIT_INSPECTION_EXCHANGE=str(scratch), TMPDIR=str(scratch), TEMP=str(scratch), TMP=str(scratch))
    for stage, root, expected in (("before", args.before, 2), ("after", args.after, 2)):
        root = root.resolve()
        pkg = root / "internal" / "replenish"
        assert (pkg / "inspection.go").is_file(), root
        overlay.write_text(json.dumps({"Replace": {
            str(pkg / "zz_audit_inspection_capacity_test.go"): str(home / ".." / "repro" / "capacity.gotxt"),
            str(pkg / "zz_audit_retained_test.go"): str(home / "retained.gotxt"),
            str(pkg / "zz_audit_inspection_cpu_test.go"): str(cpu),
        }}))
        env["AUDIT_INSPECTION_STAGE"] = stage
        log = out / (stage + ".log")
        cmd = ["go", "test", "-count=1", "-timeout=15m", "-overlay=" + str(overlay), "-v",
               "-run=^TestAuditInspectionRetained$", "./internal/replenish"]
        with log.open("w", encoding="utf8") as f:
            proc = subprocess.run(cmd, cwd=root, env=env, stdout=f, stderr=subprocess.STDOUT)
        lines = log.read_text(encoding="utf8").splitlines()
        rows = [line[6:] for line in lines if line.startswith("INDEX ")]
        if proc.returncode or len(rows) != expected or any(json.loads(row)["stage"] != stage for row in rows):
            raise SystemExit(stage + " failed\n" + "\n".join(lines[-16:]))
        (out / (stage + ".jsonl")).write_text("\n".join(rows) + "\n", encoding="utf8")
        print(stage, len(rows), "verified samples", lines[-1], flush=True)
