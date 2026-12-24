#!/usr/bin/env python3
"""Reproduce one paired prototype with an overlay. Production sources stay read-only."""
from pathlib import Path
import json
import os
import runpy
import subprocess
import sys
import tempfile
import time

here=Path(__file__).resolve().parent
root=Path.cwd()
mode=sys.argv[1]
out=Path(sys.argv[2]).resolve()
if root in out.parents or out==root:raise SystemExit("use a fresh folder outside this checkout")
inst=runpy.run_path(str(here/"instrument.py"))
env=dict(os.environ,GOMAXPROCS="12",GOWORK="off",GOPROXY="off",GOTELEMETRY="off")
pkg="jobs" if mode=="projection" else "replenish"
if mode=="projection":
    tags=[("batch","^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$",40,2,5)]
    changed="old"
elif mode=="pipeline":
    tags=[("page","^BenchmarkLocalRunHistoryPage$/^rows-10000$",120,1,7),
        ("paths","^BenchmarkRunHistoryPaths$/^rows-10000$/^(child|miss|concurrent)$",40,3,5)]
    changed="new"
elif mode=="owners":
    tags=[("dense","^BenchmarkSyntheticOwners$",40,4,5),("sparse","^BenchmarkRunHistoryPaths$/^rows-10000$/^(child|miss)$",120,2,7)]
    changed="old"
elif mode in ("edges-interior","promote-interior"):
    tags=[("interior","^BenchmarkRunHistoryInterior$",40,4,5)]
    changed="new"
elif mode=="edges-review":
    tags=[("head","^BenchmarkRunHistoryCapacity$/^rows-16385$/^(split|empty)$",160,2,9),
          ("publication","^BenchmarkRunHistoryCapacityWrite$",120,3,9),
          ("promotion","^BenchmarkRunHistoryTransition$",40,2,5)]
    changed="new"
elif mode in ("window","window-resources","packed","packed-resources","numeric","numeric-resources","edges","edges-resources"):
    tags=[("promotion","^BenchmarkRunHistoryTransition$",8,2,5),("head","^BenchmarkRunHistoryCapacity$/^rows-16385$/^(split|empty)$",40,2,5),
          ("publication","^BenchmarkRunHistoryCapacityWrite$",40,3,5)]
    if mode.endswith("-resources"):
        tags=[("head","^BenchmarkRunHistoryCapacity$/^rows-16385$/^(split|empty)$",40,2,5)]
    changed="new"
else:
    raise SystemExit("choose projection, owners, pipeline, window, packed, numeric, edges or their -resources variants")
out.mkdir(exist_ok=False)
with tempfile.TemporaryDirectory() as work:
    lab=Path(work).resolve()
    base=inst["trial_base"](pkg,root,lab)
    variant=mode.removesuffix("-resources").removesuffix("-review").removesuffix("-interior")
    if variant=="promote":
        earlier=lab/"before-promotion"
        earlier.mkdir()
        base.update(inst["prototype"]("edges",pkg,root,earlier,base))
        variant="interior"
    overlay=inst["prototype"](variant,pkg,root,lab,base)
    for side in ("old","new"):
        files={**base,**overlay} if side==changed else base.copy()
        if mode=="owners":inst["apply"]("dense",pkg,root,side,lab,files)
        if mode.endswith("-interior"):
            inst["apply"]("interior",pkg,root,side,lab,files)
        elif mode.startswith(("window","packed","numeric","edges")):
            inst["apply"]("transition",pkg,root,side,lab,files)
        if mode.endswith("-resources"):
            inst["apply"]("resources",pkg,root,side,lab,files)
        else:
            inst["save_samples"](pkg,root,side,lab,files)
        of=lab/(side+".json")
        of.write_text(json.dumps({"Replace":files}))
        subprocess.run(["go","test","-overlay="+str(of),"-buildvcs=false","-mod=readonly","-c","-o",str(lab/side),"./internal/"+pkg],check=True,env=env)
    if sys.argv[3:]==["--compile-only"]:
        print(mode,"two builds OK")
        raise SystemExit(0)
    if sys.argv[3:]:
        raise SystemExit("only --compile-only is supported")
    wd=root/"internal"/pkg
    with (out/"order.tsv").open("w") as order:
        for tag,case,n,lines,rounds in tags:
            for i in range(1,rounds+1):
                for side in (["old","new"] if i%2 else ["new","old"]):
                    dest=out/f"{tag}-{i}-{side}.txt"
                    start=time.monotonic()
                    with dest.open("w") as f:
                        test=subprocess.run([str(lab/side),"-test.run=^$","-test.bench="+case,"-test.count=1",
                            "-test.benchmem","-test.benchtime="+str(n)+"x"],env=dict(env,PWD=str(wd),
                            TOSUB2_SAMPLE_FILE=str(dest.with_suffix(".jsonl"))),cwd=wd,stdout=f,stderr=subprocess.STDOUT)
                    print(tag,i,side,test.returncode,round(time.monotonic()-start,3),file=order,sep="\t",flush=True)
                    text=dest.read_text()
                    cases=[s for s in text.splitlines() if s.startswith("Benchmark")]
                    assert not test.returncode and "\nPASS\n" in text and len(cases)==lines and (mode.endswith("-resources") or dest.with_suffix(".jsonl").exists())
                    assert all(int(s.split()[1])==n for s in cases)
                print(tag,i,flush=True)
