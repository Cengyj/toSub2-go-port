#!/usr/bin/env python3
"""Collect CPU hot spots for the authenticated local workflow outside timed A/B runs."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent


def capture(src, out, variant, size, iterations):
    out = out.resolve()
    src = src.resolve()
    if out == src or src in out.parents or not (src / "internal/console").is_dir():
        raise ValueError("choose a new output directory outside the tested tree")
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    with tempfile.TemporaryDirectory(prefix="cpu-", dir=out) as work:
        folder = Path(work)
        binary, data = folder / "console.test", folder / "workflow.pprof"
        result = folder / "counters.jsonl"
        cmd = [sys.executable, "-B", str(HERE / "measure.py"), "--src", str(src),
               "--build", work, "--test", "HTTP", "--variant", variant,
               "--size", str(size), "--samples", str(iterations), "--cases", "http.workflow"]
        env = dict(os.environ, GOPROXY="off", TZ="UTC", GOGC="100", GOMAXPROCS="4")
        subprocess.run(cmd + ["--compile"], check=True, env=env)
        subprocess.run(cmd + ["--focus", "http.workflow", "--profile", str(data),
                              "--output", str(result)], check=True, env=env)
        rows = [json.loads(x) for x in result.read_text().splitlines()]
        if (len(rows) != 1 or rows[0]["case"] != "http.workflow" or
                len(rows[0]["ns"]) != iterations or rows[0]["size"] != size):
            raise ValueError("incomplete workload")
        # Publish only function-level CPU tables and counters. Do not retain
        # binaries, source paths, temporary fixtures or raw pprof profiles.
        tables = {}
        for order in ("cum", "flat"):
            top = subprocess.check_output(["go", "tool", "pprof", "-top", "-" + order,
                                           "-nodecount=60", str(binary), str(data)], text=True, env=env)
            if "Total samples =" not in top or "flat%" not in top or work in top or str(src) in top:
                raise ValueError("unexpected pprof output or path in function table")
            tables[order] = top
        rows[0]["binary_sha256"] = hashlib.sha256(binary.read_bytes()).hexdigest()
        for name, value in tables.items():
            (out / (name + ".txt")).write_text(value)
        (out / "workload.json").write_text(json.dumps(rows[0], indent=2) + "\n")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--src", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True)
    p.add_argument("--variant", choices=("before", "after"), required=True)
    p.add_argument("--size", type=int, default=100000)
    p.add_argument("--samples", type=int, required=True)
    args = p.parse_args()
    if not 100 <= args.size <= 200000 or not 1 <= args.samples <= 100:
        p.error("expected 100..200000 rows and 1..100 workflow iterations")
    os.umask(0o077)
    capture(args.src, args.out, args.variant, args.size, args.samples)
