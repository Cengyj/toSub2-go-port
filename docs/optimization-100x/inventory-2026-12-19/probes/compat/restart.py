#!/usr/bin/env python3
"""Alternate uninstrumented (non-race) builds at 11 real process-exit boundaries."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from types import SimpleNamespace

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
import measure

PHASES = ("admission", "reservation", "alias-1", "alias-2", "alias-3", "sealed", "projection",
          "receipt", "remove-intent", "remove-purge", "remove-tombstone")


def time_recovery():
    # Keep the original child, the assertions inside recovery, and the
    # follow-on reimport and stale-selection tests. Widen only local scopes.
    source = (HERE / "interrupt.gotxt").read_text()
    edits = [
        ('\n\t"time"', ''),
        ('start := time.Now()', '''var protector *fixtureProtector
            var r *Repository
            var id string
            auditMeasure(t, phase, 1, func(_ int) int64 {'''),
        ('protector := new(fixtureProtector)', 'protector = new(fixtureProtector)'),
        ('r := New(root, protector)', 'r = New(root, protector)'),
        ('id := b.Results[0].ID', 'id = b.Results[0].ID'),
        ('elapsed := time.Since(start)', 'return 0\n            })'),
        ('t.Logf("phase=%s recovery_us=%d", phase, elapsed.Microseconds())', ''),
    ]
    for old, new in edits:
        if source.count(old) != 1:
            raise ValueError("changed interruption fixture: " + old)
        source = source.replace(old, new)
    return source


def build(src, folder, env):
    folder.mkdir()
    code = folder / "restart.go"
    code.write_text(time_recovery())
    shared = folder / "shared.go"
    shared.write_text((HERE.parent / "shared.gotxt").read_text().replace("package audit", "package inventory", 1))
    root = src / "internal/inventory"
    files = {str(root / ("zz_recovery_" + name + "_test.go")): str(path)
             for name, path in (("restart", code), ("shared", shared), ("legacy", HERE / "legacy.gotxt"))}
    if any(Path(path).exists() for path in files):
        raise ValueError("overlay collision")
    spec = folder / "overlay.json"
    spec.write_text(json.dumps({"Replace": files}))
    executable = folder / "inventory.test"
    subprocess.run(["go", "test", "-mod=readonly", "-c", "-overlay=" + str(spec),
                    "-o", str(executable), "./internal/inventory"], cwd=src, env=env, check=True)
    return hashlib.sha256(executable.read_bytes()).hexdigest()


def collect(args):
    os.umask(0o077)
    output = args.output.resolve()
    sources = {name: getattr(args, name).resolve() for name in ("before", "after")}
    if (output.exists() or any(src in output.parents for src in sources.values())
            or len(set(sources.values())) != 2 or args.lock.resolve() == output):
        raise ValueError("use two snapshots and a new external result path")
    env = {k: v for k, v in os.environ.items() if k in
           ("LANG", "LC_ALL", "PATH", "GOCACHE", "GOMODCACHE", "GOPATH", "GOTOOLCHAIN", "GOEXPERIMENT")}
    for k in ("GOPATH", "GOMODCACHE", "GOCACHE"):
        if not env.get(k):
            env[k] = subprocess.check_output(["go", "env", k], cwd=sources["after"], env=env, text=True).strip()
    with tempfile.TemporaryDirectory(dir=output.parent, prefix="restart-") as td, args.lock.open("a") as lock:
        root = Path(td)
        env.update(GOPROXY="off", GOWORK="off", GOMAXPROCS="3", GOGC="100", GOFLAGS="-p=2", TZ="UTC",
                   HOME=td, TMPDIR=td + os.sep, XDG_CACHE_HOME=td + "/cache")
        fcntl.flock(lock, fcntl.LOCK_EX)
        hashes = {s: build(src, root / s, env) for s, src in sources.items()}
        fcntl.flock(lock, fcntl.LOCK_UN)
        pending = root / "paired.jsonl"
        with pending.open("x") as result:
            for turn in range(1, args.rounds + 1):
                order = ("before", "after") if turn % 2 else ("after", "before")
                fcntl.flock(lock, fcntl.LOCK_EX)
                for side in order:
                    out = root / (side + str(turn) + ".jsonl")
                    test = SimpleNamespace(output=out, test="ProcessRestart", variant=side, round=turn,
                                           profile=None, focus=None, size=1, samples=1, cases="",
                                           batch_read=False, large_observation=False)
                    measure.run(test, env.copy(), root / side, "inventory", sources[side])
                    rows = [json.loads(s) for s in out.read_text().splitlines()]
                    if tuple(r["case"] for r in rows) != PHASES:
                        raise ValueError("missing restart boundary")
                    for row in rows:
                        row.update(binary_sha256=hashes[side], rounds=args.rounds)
                        result.write(json.dumps(row, separators=(",", ":")) + "\n")
                    result.flush()
                fcntl.flock(lock, fcntl.LOCK_UN)
                print("verified recovery pair", turn, flush=True)
        # Same private volume, no partially verified output on failure.
        os.link(pending, output)


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    for k in ("before", "after", "output", "lock"):
        p.add_argument("--" + k, required=True, type=Path)
    p.add_argument("--rounds", type=int, choices=range(1, 101), default=20)
    collect(p.parse_args())
