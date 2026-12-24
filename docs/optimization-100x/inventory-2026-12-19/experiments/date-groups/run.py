"""Run the date-group and neighboring-row fixtures with the long-detail harness."""
import argparse, json, os, shutil, subprocess, sys, tempfile
from pathlib import Path

here = Path(__file__).resolve().parent
p = argparse.ArgumentParser()
p.add_argument("--harness", type=Path, required=True)
p.add_argument("--before", type=Path, required=True)
p.add_argument("--after", type=Path, required=True)
p.add_argument("--output", type=Path, required=True)
p.add_argument("--chrome", type=Path)
p.add_argument("--adjacent", action="store_true")
p.add_argument("--width", type=int, choices=(320,1280), default=1280)
args = p.parse_args()
os.umask(0o077)
with tempfile.TemporaryDirectory(prefix="run-groups-") as scratch:
    shutil.copyfile(args.harness/"run.py", Path(scratch)/"run.py")
    fixture=(args.harness/"long.gotxt").read_text()
    if fixture.count('width="1280"')!=1:
        raise SystemExit("unexpected long-detail viewport")
    (Path(scratch)/"long.gotxt").write_text(fixture.replace('width="1280"',f'width="{args.width}"'))
    driver=(here/"group.jsx").read_text().replace("ADJACENT",json.dumps(args.adjacent))
    (Path(scratch)/"driver.jsx").write_text(driver)
    cmd=[sys.executable, "-B", Path(scratch)/"run.py", "--before", args.before, "--after", args.after,
         "--sizes", "4", "--samples", "1", "--output", args.output]
    if args.adjacent:
        cmd+=["--kinds","history,receipt,claim"]
    if args.chrome:
        cmd += ["--chrome", args.chrome]
    subprocess.run(cmd, check=True)
records=[json.loads(line) for line in args.output.read_text().splitlines()]
scenarios={"split","merge","existing"}
if not args.adjacent:
    scenarios.add("direct")
expected={(s,v) for s in scenarios for v in ("before","after")}
if len(records)!=len(expected) or {(r["steps"][0]["scenario"],r["side"]) for r in records}!=expected:
    raise SystemExit("missing or duplicate probe result")
for record in records:
    data=record["steps"][0]
    if data["width"]!=args.width:
        raise SystemExit("wrong viewport")
    if record["side"]!="after":
        continue
    keys=("copyFeedback","focus","visible")
    if args.adjacent:
        keys+=("diagnostics","activate")
    else:
        keys+=("article","header","diagnostics","button","disclosure","tab","nextCopy")
    failures=[(stage["zone"],key) for stage in data["stages"] for key in keys if not stage[key]]
    if not args.adjacent:
        failures += [("final", key) for key in ("closed","reopened","movedClosed","movedReopened","otherTarget") if not data[key]]
    print(data["scenario"], failures or "ok")
    if failures:
        raise SystemExit("candidate did not preserve the active run or adjacent focus")
