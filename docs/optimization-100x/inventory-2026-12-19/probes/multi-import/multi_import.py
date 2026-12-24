#!/usr/bin/env python3
"""Measure real sequential imports into one new temporary inventory."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
MIB = 1 << 20


def build(src, work, overlay, procs):
    """Create a fixed, test-only workspace. Never add files to the source tree."""
    if not (src / "internal/inventory/repository_test.go").is_file():
        raise SystemExit("missing inventory test fixtures")
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("AUDIT_", "SUB2API_", "TOSUB2_", "MULTI_IMPORT_", "WRITE_NEXT_"))}
    env.update(GOPROXY="off", GOWORK="off", GOMAXPROCS=str(procs), GOGC="100", TZ="UTC")
    for key in ("GOPATH", "GOMODCACHE", "GOCACHE"):
        env[key] = subprocess.check_output(["go", "env", key], cwd=src, env=env, text=True).strip()
    env.update(HOME=str(work), XDG_CACHE_HOME=str(work / "cache"), TMPDIR=str(work) + "/")
    pairs = {}
    for name, value in overlay.items():
        dst = src / "internal" / name
        if not dst.parent.is_dir() or dst.exists() or dst.is_symlink() or not value.is_file():
            raise SystemExit("missing overlay input or already occupied test path")
        pairs[str(dst)] = str(value)
    mapping = work / "overlay.json"
    mapping.write_text(json.dumps({"Replace": pairs}))
    binary = work / "fixture.test"
    subprocess.run(["go", "test", "-c", "-overlay=" + str(mapping), "-o", str(binary),
                    "./internal/inventory"], cwd=src, env=env, check=True)
    return binary, env


def rss(pid):
    if sys.platform == "linux":
        pages = int((Path("/proc") / str(pid) / "statm").read_text().split()[1])
        return pages * os.sysconf("SC_PAGE_SIZE")
    # macOS ps reports resident KiB. The Go process waits outside the timed region.
    value = subprocess.check_output(["ps", "-o", "rss=", "-p", str(pid)], text=True)
    return int(value.strip()) * 1024


def stop_reason(args, elapsed, free, initial):
    # Soft budgets checked before each new transaction. Reserve room for another
    # full batch including the private cache and filesystem metadata.
    headroom = args.batch * (128 << 10)
    if args.seconds and elapsed >= args.seconds:
        return "seconds"
    if free < args.reserve_mib * MIB + headroom:
        return "free_space"
    if args.max_growth_mib and initial - free + headroom > args.max_growth_mib * MIB:
        return "volume_growth"
    return ""


def run(args, work, output):
    shared = work / "shared.go"
    shared.write_text((args.probes / "shared.gotxt").read_text().replace("package audit", "package inventory", 1))
    files = {"inventory/zz_cumulative_common_test.go": shared,
             "inventory/zz_cumulative_input_test.go": args.probes / "inventory_write.gotxt",
             "inventory/zz_cumulative_test.go": HERE / "inventory_multi_import.gotxt"}
    binary, env = build(args.src, work, files, args.procs)
    env.update(MULTI_IMPORT_SANDBOX="yes", AUDIT_SIZE=str(args.target), AUDIT_WIDTH=str(args.batch),
               AUDIT_MARKS=",".join(map(str, args.marks)))
    command = [str(binary), "-test.run=^TestCumulativeInventoryImport$", "-test.v", "-test.parallel=1", "-test.timeout=0"]
    initial = shutil.disk_usage(work).free
    start = time.monotonic()
    metadata = dict(schema=1, variant=args.variant, target=args.target, batch_size=args.batch,
                    platform=sys.platform, procs=args.procs, gogc=100)
    def record(row):
        item = dict(metadata, **row)
        item["wall_seconds"] = round(time.monotonic() - start, 6)
        item["free_bytes"] = shutil.disk_usage(work).free
        output.write(json.dumps(item, separators=(",", ":")) + "\n")
        output.flush()
    record(dict(stage="start", marks=args.marks, start_epoch=time.time(),
                binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
                seconds=args.seconds, reserve_mib=args.reserve_mib, max_growth_mib=args.max_growth_mib,
                volume_free_start=initial))
    count, controls, reason, done = 0, 0, "", None
    checks, times = [], []
    with subprocess.Popen(command, cwd=work, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT, text=True, bufsize=1) as proc:
        try:
            for line in proc.stdout:
                if not line.startswith("CUMULATIVE "):
                    print(line.rstrip(), file=sys.stderr, flush=True)
                    continue
                row = json.loads(line.split(" ", 1)[1])
                stage = row["stage"]
                if stage == "ready":
                    if done is not None or row["total"] != count or reason:
                        raise ValueError("unexpected batch boundary")
                    reason = stop_reason(args, time.monotonic() - start, shutil.disk_usage(work).free, initial)
                    proc.stdin.write("." if reason else "!")
                    proc.stdin.flush()
                    continue
                row["rss_bytes"] = rss(proc.pid)
                if stage == "batch":
                    count += args.batch
                    if row["total"] != count or row["rows"] != args.batch or row["seals_total"] != count:
                        raise ValueError("unexpected batch or seal count")
                    times.append(row["elapsed_ns"])
                elif stage == "controls":
                    controls += 1
                elif stage == "checkpoint":
                    if row["total"] != count or row["public_verified"] != count or row["journals_verified"] != count:
                        raise ValueError("unexpected restart verification")
                    checks.append(count)
                elif stage == "done" and done is None:
                    done = row
                else:
                    raise ValueError("unexpected result stage")
                if stage != "done":
                    record(row)
                    print(args.variant, stage, count, "import_ms", round(row.get("elapsed_ns", 0) / 1e6, 3),
                          "rss", row["rss_bytes"], flush=True)
                proc.stdin.write("!")
                proc.stdin.flush()
        except BaseException:
            proc.terminate()
            raise
        if proc.wait():
            raise SystemExit("test failed, previous samples have no completion marker")
    expected = sorted({k for k in args.marks if k <= count} | ({count} if count else set()))
    if (controls != 1 or checks != expected or not done or count != done["total"] or done["verified_total"] != count
            or done["complete"] != (count == args.target) or bool(reason) != (count < args.target)
            or done["elapsed_ns_total"] != sum(times)):
        raise SystemExit("missing or inconsistent results")
    done.update(stop_reason=reason or "target", identity_checks=checks)
    if times:
        times.sort()
        done.update(batch_percentiles_ns={str(p): times[(p * len(times) + 99) // 100 - 1] for p in (50, 95, 99)},
                    rows_per_import_second=round(count * 1e9 / sum(times), 6))
    record(done)
    print(args.variant, "done", count, done["stop_reason"], "import_seconds", round(sum(times) / 1e9, 3), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--src", type=Path, required=True)
    parser.add_argument("--probes", type=Path, default=HERE if (HERE / "shared.gotxt").exists() else HERE.parent)
    parser.add_argument("--variant", required=True)
    parser.add_argument("--target", type=int, required=True)
    parser.add_argument("--batch", type=int, default=1000)
    parser.add_argument("--marks", help="comma-separated additional multiples of the batch size")
    parser.add_argument("--seconds", type=int, default=0)
    parser.add_argument("--reserve-mib", type=int, default=4096)
    parser.add_argument("--max-growth-mib", type=int, default=0)
    parser.add_argument("--procs", type=int, default=int(os.environ.get("GOMAXPROCS", "4")))
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if (sys.platform not in ("darwin", "linux") or not 1 <= args.procs <= 64
            or not 1 <= args.batch <= 2000 or not args.batch <= args.target <= 1000000
            or args.target % args.batch or min(args.seconds, args.reserve_mib, args.max_growth_mib) < 0
            or not re.fullmatch(r"[A-Za-z0-9_.-]{1,48}", args.variant)):
        parser.error("require macOS/Linux, positive equal legal batches, bounded counts, nonnegative budgets and a short label")
    try:
        marks = {int(x) for x in args.marks.split(",")} if args.marks else set()
    except ValueError:
        parser.error("invalid checkpoint")
    if any(x < args.batch or x > args.target or x % args.batch for x in marks):
        parser.error("each checkpoint must be a complete batch")
    args.marks = sorted(marks | {x for x in (100, 1000, 10000, 100000, args.target)
                                 if x <= args.target and x % args.batch == 0})
    args.src, args.probes = args.src.resolve(), args.probes.resolve()
    os.umask(0o077)
    parent = args.output.parent.resolve()
    if parent == args.src or args.src in parent.parents:
        parser.error("put results and the temporary directory outside the tested tree")
    parent.mkdir(parents=True, exist_ok=True)
    with (parent / args.output.name).open("x", encoding="utf-8") as output:
        with tempfile.TemporaryDirectory(prefix="isolated-multi-", dir=parent) as name:
            run(args, Path(name), output)


if __name__ == "__main__":
    main()
