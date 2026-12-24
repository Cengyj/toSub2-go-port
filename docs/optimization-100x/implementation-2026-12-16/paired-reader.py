#!/usr/bin/env python3
"""Read identical inode sets in strictly serial blocks, with balanced order. JSON lines to stdout."""
from hashlib import sha256
import json
import os
import runpy
from pathlib import Path
import subprocess
import sys
import tempfile

here=Path(__file__).resolve().parent
root=Path.cwd()
lookup=len(sys.argv)==3 and sys.argv[2]=="--owners"
interior=sys.argv[2:]==["--interior"]
assert len(sys.argv)==2 or lookup or interior
old=Path(sys.argv[1]).resolve()
assert old!=root and (old/"internal/replenish/run_history.go").is_file()
env=dict(os.environ,GOWORK="off",GOPROXY="off",GOTELEMETRY="off",GOMAXPROCS="12")
trees={"old":root if lookup or interior else old,"new":root}
rounds=11
blocks=20

def row(proc,key):
    line=proc.stdout.readline().strip()
    if not line.startswith(key+" "):
        raise SystemExit("reader failed before "+key)
    return [int(x) for x in line.split(" ",1)[1].strip("[]").split()]

def state(fixture):
    h=sha256()
    for target in ("cpa", "sub2api"):
        directory=fixture/"inventory-control-v1"/target
        if not (directory/"runs").is_dir():continue
        for entry in sorted((directory/"runs").iterdir())+[directory/"last.json"]:
            if not entry.is_file():continue
            s=entry.stat()
            h.update(repr([target,entry.name,s.st_ino,s.st_size,s.st_mtime_ns,s.st_ctime_ns,s.st_mode]).encode())
            h.update(entry.read_bytes())
    return h.digest()

with tempfile.TemporaryDirectory(prefix="paired-read-") as work:
    d=Path(work).resolve()
    if lookup or interior:
        build=runpy.run_path(str(here/"instrument.py"))
        base=build["trial_base"]("replenish",root,d)
    if interior:
        base.update(build["prototype"]("edges","replenish",root,d,base))
        promoted=base.copy()
        for feature in ("interior","stream"):
            work=d/feature
            work.mkdir()
            promoted.update(build["prototype"](feature,"replenish",root,work,promoted))
    for side,tree in trees.items():
        directory=tree/"internal/replenish"
        overlay=d/(side+".json")
        mapping={str(directory/"paired_measure_test.go"):str(here/"paired-reader.gotxt")}
        if interior:
            mapping.update(base if side=="old" else promoted)
        if lookup:
            mapping.update(base)
            if side=="old":
                mapping.update(build["prototype"]("owners","replenish",root,d,base))
        overlay.write_text(json.dumps({"Replace":mapping}))
        subprocess.run(["go","test","-overlay="+str(overlay),"-buildvcs=false","-mod=readonly","-c","-o",str(d/side),"./internal/replenish"],
                       cwd=tree,env=dict(env,PWD=str(tree)),check=True)
    cases=[(10000,"child"),(10000,"miss")] if lookup else [(10000,"page"),(16383,"page"),(16384,"page"),(10000,"deep")]
    if interior:
        cases=[(10000,"middle-status"),(16385,"middle-split")]
    for idx,(n,mode) in enumerate(cases):
        label=str(n)+"-"+mode
        fixture=d/label
        fixture.mkdir(mode=0o700)
        args=["-test.count=1","-test.timeout=30m","-test.run=^TestSyntheticReadPair$"]
        obs=dict(env,PAIR_FIXTURE=str(fixture),PAIR_ROWS=str(n),PAIR_MODE=mode,PWD=str(d))
        setup=subprocess.run([str(d/"old"),*args],cwd=d,env=dict(obs,PAIR_SEED="yes"),stdout=subprocess.PIPE,text=True,check=True)
        assert "PASS" in setup.stdout
        before=state(fixture)
        procs={}
        try:
            for side in (("old","new") if idx%2==0 else ("new","old")):
                p=subprocess.Popen([str(d/side),*args],cwd=d,env=dict(obs,PAIR_SEED="no"),stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True)
                procs[side]=p
                cold,=row(p,"seeded")
                print(json.dumps(dict(case=label,side=side,cold_ns=cold)),flush=True)
            for i in range(1,rounds+1):
                samples={"old":[],"new":[]}
                for block in range(blocks):
                    for side in (("old","new") if (i+block)%2 else ("new","old")):
                        p=procs[side]
                        p.stdin.write("measure\n")
                        p.stdin.flush()
                        data=row(p,"times")
                        assert len(data)==8 and min(data)>0
                        samples[side].extend(data)
                for side,data in samples.items():
                    assert len(data)==blocks*8
                    order=sorted(data)
                    print(json.dumps(dict(case=label,round=i,side=side,p50_ns=order[len(data)//2],p95_ns=order[(len(data)-1)*95//100],ns=data),separators=(",",":")),flush=True)
            for p in procs.values():
                p.stdin.close()
                assert "PASS" in p.stdout.read() and p.wait(timeout=20)==0
            assert before==state(fixture)
            print(json.dumps(dict(case=label,files=n,rechecked=True,reads=rounds*blocks*8*2)),flush=True)
        finally:
            for p in procs.values():
                if p.poll() is None:
                    p.terminate()
                    p.wait()
