#!/usr/bin/env python3
"""One synthetic publication and two isolated read-only observers, in alternating order."""
import json
import os
from pathlib import Path
import runpy
from statistics import median
import subprocess
import tempfile
import sys

streaming = sys.argv[1:] == ["--stream"]
if sys.argv[1:] and not streaming:
    raise SystemExit("supported option: --stream")
rounds, limit = (13, 160) if streaming else (9, 120)
here = Path(__file__).resolve().parent
root = Path.cwd()
pkg = "replenish"
tools = runpy.run_path(str(here/"instrument.py"))
env = dict(os.environ, GOWORK="off", GOPROXY="off", GOTELEMETRY="off", GOMAXPROCS="12")


def number(proc, prefix):
    text = proc.stdout.readline().strip()
    if not text.startswith(prefix+" "):
        raise SystemExit("incomplete shared publication at "+prefix+" "+text[:160])
    return int(text.split()[1])


def query(proc, i, prefix):
    proc.stdin.write(str(i)+"\n")
    proc.stdin.flush()
    return number(proc, prefix)


def run(case, rnd, work):
    with tempfile.TemporaryDirectory(dir=work) as scratch:
        first = ("old", "new") if rnd%2 else ("new", "old")
        processes = {}
        warm = {}
        samples = {name: [] for name in ("writer", "old", "new")}
        try:
            for role in ("writer", *first):
                executable = str(work/("old" if role == "writer" else role))
                p = subprocess.Popen([executable, "-test.timeout=5m", "-test.count=1", "-test.run=^TestSharedPublication$"],
                                     stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, cwd=work,
                                     env=dict(env, PWD=str(work), PAIR_ROOT=scratch, PAIR_MODE=case, PAIR_ROLE=role, PAIR_LIMIT=str(limit)))
                processes[role] = p
                warm[role] = number(p, "ready")
            for i in range(1, limit+1):
                samples["writer"].append(query(processes["writer"], i, "published"))
                for role in (first if i%2 else reversed(first)):
                    samples[role].append(query(processes[role], i, "page"))
            for p in processes.values():
                p.stdin.close()
                assert "PASS" in p.stdout.read() and p.wait(timeout=20) == 0
        finally:
            for p in processes.values():
                if p.poll() is None:
                    p.terminate()
                    p.wait()
        for role, values in samples.items():
            a = sorted(values)
            assert len(a) == limit and min(a) > 0
            print(json.dumps(dict(case=case, round=rnd, side=role, cold_ns=warm[role], first=first[0],
                                  p50_ns=a[limit//2], p95_ns=a[(limit-1)*95//100], ns=values), separators=(",", ":")), flush=True)
        return {role: sorted(values)[(limit-1)*95//100] for role, values in samples.items()}


with tempfile.TemporaryDirectory(prefix="same-publication-") as tmp:
    work = Path(tmp).resolve()
    base = tools["trial_base"](pkg, root, work)
    alt = tools["prototype"]("edges", pkg, root, work, base)
    if streaming:
        for name in ("interior", "stream"):
            sub = work/name
            sub.mkdir()
            alt.update(tools["prototype"](name, pkg, root, sub, {**base, **alt}))
    for side in ("old", "new"):
        mapping = {**base, **(alt if side == "new" else {})}
        mapping[str(root/"internal/replenish/paired_write_test.go")] = str(here/"paired-write.gotxt")
        manifest = work/(side+".json")
        manifest.write_text(json.dumps({"Replace": mapping}))
        subprocess.run(["go", "test", "-overlay="+str(manifest), "-buildvcs=false", "-mod=readonly", "-c", "-o",
                        str(work/side), "./internal/replenish"], check=True, env=env)
    for case in ("off-page", "reorder", "append"):
        rows = [run(case, rnd, work) for rnd in range(1, rounds+1)]
        print(json.dumps({"case": case, "medians_ns": {s: median(row[s] for row in rows) for s in rows[0]},
                          "publications": rounds*limit, "reads": 2*rounds*limit}), flush=True)
