#!/usr/bin/env python3
"""Collect the isolated macOS experiments sequentially from an explicit stage19 tree."""
import argparse
import os
from pathlib import Path
import subprocess
import sys

from archive import HERE, PROBES, PROFILES, batches
from variants import isolated_env


def capture(args):
    import fcntl

    src = args.src.resolve(strict=True)
    out = args.out.resolve()
    probes = args.probes.resolve(strict=True)
    if out == src or src in out.parents:
        raise ValueError("use a new external output directory")
    primary, follow = out / "primary", out / "followup"
    out.mkdir(mode=0o700, parents=True)
    primary.mkdir()
    follow.mkdir()
    env = isolated_env()
    env.update(GOPROXY="off", GOWORK="off", GOMAXPROCS="4", GOGC="100", TZ="UTC")
    interpreter = [sys.executable, "-B", "-X", "utf8"]
    fixture = ["--src", src, "--probes", probes]

    def locked(*cmd):
        with args.lock.open("a") as lock:
            fcntl.flock(lock.fileno(), fcntl.LOCK_EX)
            subprocess.run([*interpreter, *cmd], env=env, check=True)

    profile = HERE.parent / "directory-identity" / "profiles" / "profile.py"
    for size, cycles in PROFILES.items():
        locked(profile, *fixture, "--size", str(size), "--cycles", str(cycles),
               "--out", primary / f"baseline-{size}")

    for root, flags in ((primary, []), (follow, ["--small"])):
        raw = root / "held.jsonl"
        locked(HERE / "held.py", *fixture, "--output", raw, *flags)
        with (root / "held.md").open("xb") as fp:
            subprocess.run([*interpreter, HERE / "held.py", "--report", raw, *flags],
                           env=env, stdout=fp, check=True)

    # driver.py acquires the same lock once for its builds and entire mirrored run.
    for group in batches(args.with_followup):
        raw, report = group.paths(primary, follow)
        plan = ["--size", str(group.size), "--cycles", str(group.cycles), "--blocks", "2",
                "--rounds", str(group.rounds), "--variants", *group.variants]
        subprocess.run([*interpreter, HERE / "driver.py", *fixture, "--out", raw, "--lock", args.lock, *plan],
                       env=env, check=True)
        subprocess.run([*interpreter, HERE / "steady_report.py", raw, "--out", report, "--probes", probes, *plan],
                       env=env, check=True)


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--src", type=Path, required=True, help="isolated stage19 source")
    p.add_argument("--probes", type=Path, default=PROBES)
    p.add_argument("--out", type=Path, required=True)
    p.add_argument("--lock", type=Path, required=True)
    p.add_argument("--with-followup", action="store_true", help="also collect the three small-stack service batches")
    opts = p.parse_args()
    if sys.platform != "darwin":
        p.error("the measurements require macOS")
    os.umask(0o077)
    capture(opts)
