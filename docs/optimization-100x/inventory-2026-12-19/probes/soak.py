#!/usr/bin/env python3
"""Repeat the same lifecycle and steady read workload on one local source tree."""
import argparse
from contextlib import contextmanager
import ctypes
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent


def footprint(pid):
    if sys.platform == "darwin":
        # rusage_info_v2 begins with a 16-byte UUID and 18 uint64 fields.
        buf = (ctypes.c_uint64 * 20)()
        lib = ctypes.CDLL("/usr/lib/libproc.dylib", use_errno=True)
        if lib.proc_pid_rusage(pid, 2, ctypes.byref(buf)):
            raise OSError(ctypes.get_errno(), "proc_pid_rusage")
        return dict(rss=buf[8], footprint=buf[9], disk_read=buf[18], disk_write=buf[19])
    folder = Path("/proc") / str(pid)
    io = dict(line.split(": ", 1) for line in (folder / "io").read_text().splitlines())
    rss = int((folder / "statm").read_text().split()[1]) * os.sysconf("SC_PAGE_SIZE")
    return dict(rss=rss, disk_read=int(io["read_bytes"]), disk_write=int(io["write_bytes"]))


def metrics(rows):
    timings = {}
    for line in rows:
        for key, ns in (line.get("ns") or {}).items():
            timings.setdefault(line["stage"] + "." + key, []).extend(ns)
    for key, ns in timings.items():
        ns.sort()
        values = [ns[(len(ns) * rank + 99) // 100 - 1] / 1e6 for rank in [50, 95, 99]]
        print("%s n=%s P50/P95/P99 ms %.6f %.6f %.6f" % (key, len(ns), *values))
    steady = [r for r in rows if r["stage"] == "steady"]
    for key in ["fd", "goroutines", "heap_after_gc", "rss", "maxrss"]:
        print(key, "baseline / steady first..last (range) / closed",
              rows[0][key], steady[0][key], steady[-1][key],
              (min(r[key] for r in steady), max(r[key] for r in steady)), rows[-1][key])
    print("steady wall s", round(sum(r["elapsed_ns"] for r in steady) / 1e9, 3),
          "cpu s", round(sum(r["system_ns"] + r["user_ns"] for r in steady) / 1e9, 3))
    if any(rows[-1][key] > rows[0][key] for key in ("fd", "goroutines")):
        raise SystemExit("post-close FD or goroutine count exceeds warmed fixture baseline")


@contextmanager
def capture(output):
    """Keep interrupted samples and never replace a prior measurement."""
    partial = output.with_name(output.name + ".partial")
    if os.path.lexists(output):
        raise FileExistsError(output)
    with partial.open("x") as stream:
        yield stream
    # Publish only after the Go check and all sample assertions have passed.
    # A different writer may have acquired the final name in the meantime.
    os.link(partial, output)
    partial.unlink()


def run(args, directory, f):
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("TOSUB2_", "AUDIT_", "SOAK_"))}
    env.update(GOPROXY="off", GOWORK="off")
    # Fix build cache paths before replacing HOME. No native protector is used.
    for key in ("GOPATH", "GOMODCACHE", "GOCACHE"):
        env[key] = subprocess.check_output(["go", "env", key], cwd=args.src, text=True, env=env).strip()
    env.update(HOME=str(directory), TMPDIR=str(directory) + "/", XDG_CACHE_HOME=str(directory / "cache"),
               GOMAXPROCS="4", GOGC="100", TZ="UTC", GOFLAGS="-p=3",
               INVENTORY_SOAK_SANDBOX="yes", SOAK_N=str(args.size), SOAK_BLOCKS=str(args.blocks),
               SOAK_CYCLES=str(args.cycles), SOAK_RESTARTS=str(args.restarts), SOAK_STOPS=str(args.stops))
    pkg = args.src / "internal/replenish"
    binary = directory / "soak.test"
    overlay = directory / "overlay.json"
    target = pkg / "zz_inventory_soak_audit_test.go"
    if target.exists() or not pkg.is_dir():
        raise SystemExit("unexpected source tree")
    overlay.write_text(json.dumps({"Replace": {str(target): str(HERE / "soak.gotxt")}}))
    build = ["go", "test", "-c", "-overlay=" + str(overlay), "-o", str(binary)]
    if args.race:
        build.append("-race")
    subprocess.run(build + ["./internal/replenish"], cwd=args.src, env=env, check=True)
    meta = dict(variant=args.variant, size=args.size, blocks=args.blocks, cycles=args.cycles,
                restarts=args.restarts, stops=args.stops, race=args.race, procs=4, gogc=100,
                start=time.time(), load=os.getloadavg(), binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest())
    cmd = [str(binary), "-test.run=^TestInventoryAuditSoak$", "-test.v", "-test.timeout=8h"]
    rows = []
    with subprocess.Popen(cmd, cwd=pkg, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT, text=True, bufsize=1) as proc:
        for line in proc.stdout:
            if not line.startswith("SOAK "):
                print(line.rstrip(), file=sys.stderr, flush=True)
                continue
            row = json.loads(line[5:])
            row.update(meta, process_sample_time=time.time(), **footprint(proc.pid))
            rows.append(row)
            f.write(json.dumps(row, separators=(",", ":")) + "\n")
            f.flush()
            proc.stdin.write("!")
            proc.stdin.flush()
            print(args.variant, row["stage"], row["block"], "fd", row["fd"], "goroutines",
                  row["goroutines"], "heap", row["heap_after_gc"], "rss", row["rss"], flush=True)
        if proc.wait() != 0:
            raise SystemExit("Go lifecycle check failed")
    expected = (["baseline", "warm"] + ["steady"] * args.blocks +
                ["restart"] * args.restarts + ["blocked"] * args.stops + ["closed"])
    if ([r["stage"] for r in rows] != expected or
            any(len(r["ns"]["five_reads"]) != args.cycles for r in rows if r["stage"] == "steady")):
        raise SystemExit("incomplete sampling")
    metrics(rows)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--src", type=Path, default=Path.cwd())
    p.add_argument("--variant", default="trial")
    p.add_argument("--size", type=int, default=1000)
    p.add_argument("--blocks", type=int, default=20)
    p.add_argument("--cycles", type=int, default=100)
    p.add_argument("--restarts", type=int, default=20)
    p.add_argument("--stops", type=int, default=10)
    p.add_argument("--race", action="store_true")
    p.add_argument("--output", type=Path, required=True)
    args = p.parse_args()
    if (sys.platform not in ("darwin", "linux") or not 100 <= args.size <= 200000 or
            not 1 <= args.blocks <= 2000 or not 1 <= args.cycles <= 10000 or
            not 1 <= args.restarts <= 1000 or not 1 <= args.stops <= 1000):
        p.error("require macOS/Linux, 100..200000 rows and positive, bounded iteration counts")
    args.src = args.src.resolve()
    os.umask(0o077)
    args.output = args.output.absolute()
    args.output.parent.mkdir(parents=True, exist_ok=True)
    # A fresh Go test binary and sandbox per side. Keep only the counters.
    with capture(args.output) as stream:
        with tempfile.TemporaryDirectory(prefix="inventory-soak-", dir=args.output.parent) as name:
            run(args, Path(name), stream)


if __name__ == "__main__":
    main()
