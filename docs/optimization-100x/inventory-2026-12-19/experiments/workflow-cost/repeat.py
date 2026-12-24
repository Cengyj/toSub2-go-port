#!/usr/bin/env python3
"""Rotate three pre-validated builds of the same local seven-request workflow."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

STAGES = ("stage19", "stage47", "after")
SIZES = (100, 1000, 10000, 100000)


def order():
    # Each stage occupies each position once within each workload size.
    for cycle in range(3):
        for size in SIZES:
            for stage in STAGES[cycle:] + STAGES[:cycle]:
                yield stage, size, cycle + 1


def summarize(records, report, envelope):
    plan = list(order())
    report.check(len(records) == len(plan), "incomplete repeat")
    builds, groups = {}, {}
    end = 0
    for (stage, size, cycle), block in zip(plan, records):
        report.check(set(block) == {"stage", "measurement"} and block["stage"] == stage, "wrong build order")
        sample = block["measurement"]
        report.check_run([sample], report.PLAN[f"flow-{size}-{cycle:02}-after.jsonl"])
        lower, upper = (envelope.workflow(size, 10, nanos) for nanos in (False, True))
        report.check(lower <= sample["body_bytes"] <= upper, "workflow response volume")
        digest = sample["binary_sha256"]
        report.check(builds.setdefault(stage, digest) == digest, "changed binary")
        report.check(sample["start"] > end, "overlap or clock change")
        end = sample["start"] + sample["elapsed_ns"] / 1e9
        groups.setdefault((size, stage), []).append(sample)
    report.check(len(set(builds.values())) == len(STAGES), "reused binary")
    result = [
        "# 同一时段轮换三个版本",
        "",
        "每档各版本 3 个进程，每进程 10 轮。同一行的 P99 为 30 次观察的最大值，吞吐按总计时长度计算。"
        "三组按软件版本 19、47、48，再 47、48、19，最后 48、19、47 顺序运行。各组都从小到大逐档比较。"
        "各版本都按同一套七步工作负载运行。这里没有开工版，结果不并入正式验收。",
        "",
        "| 每类条数 | 版本 | 三组每轮墙钟 ms | P50 / P95 / P99 ms | 轮/秒 | 用户态 / 内核态 CPU ms | 分配 KiB | GC 次 | 正文 B |",
        "|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for (size, stage), rows in sorted(groups.items(), key=lambda e: (e[0][0], STAGES.index(e[0][1]))):
        value = report.calculate(rows)
        times = " / ".join(f"{row['elapsed_ns'] / 1e7:,.2f}" for row in rows)
        q = " / ".join(f"{value[k + '_ms']:,.2f}" for k in ("p50", "p95", "p99"))
        version = "48" if stage == "after" else stage[5:]
        result.append(f"| {size:,} | {version} | {times} | {q} | {value['ops_s']:.6f} | "
                      f"{value['user_ms']:,.3f} / {value['system_ms']:,.3f} | "
                      f"{value['alloc_B'] / 1024:,.3f} | {value['gc_per_op']:.3f} | {value['body_B']:,.2f} |")
    result.extend([
        "",
        "每组墙钟时间包含计时循环开销。CPU、分配、GC 和正文均为每次完整流程的均值。"
        "轮换只能减少总由一版先测带来的偏差，无法隔离文件系统缓存、写回和其他进程。"
        "三组波动不能证明两版等效，也不用于推算其他负载的时延。",
        "",
        "[逐进程原始记录](raw.jsonl)包含设备读写端点、RSS、分配次数和上下文切换等计数。",
        "",
    ])
    for stage, digest in builds.items():
        result.append(f"- `{stage}` 测试程序 SHA-256 为 `{digest}`。")
    return "\n".join(result) + "\n"


def measure(args, report):
    pair, folder = args.pair.resolve(strict=True), args.out
    roots = {s: (pair / s).resolve(strict=True) for s in STAGES}
    report.check(len(set(roots.values())) == len(STAGES), "three independent copies required")
    folder.mkdir(exist_ok=False)
    env = dict(os.environ, TOSUB2_AUDIT_HISTORY_SPLIT="0", GOWORK="off", GOPROXY="off")
    with args.lock.open("a") as lock, tempfile.TemporaryDirectory() as scratch:
        fcntl.flock(lock.fileno(), fcntl.LOCK_EX)
        builds = {}
        def command(stage, size, cycle):
            return [sys.executable, "-B", args.probes / "measure.py", "--src", roots[stage],
                    "--build", Path(scratch) / stage, "--test", "HTTP", "--variant", "after",
                    "--size", str(size), "--round", str(cycle), "--samples", "10",
                    "--cases", "http.workflow", "--batch-read", "--large-observation"]
        for stage in STAGES:
            subprocess.run(command(stage, SIZES[0], 1) + ["--compile"], check=True, env=env)
            binary = Path(scratch) / stage / "console.test"
            builds[stage] = hashlib.sha256(binary.read_bytes()).hexdigest()
        with (folder / "raw.jsonl").open("x") as raw:
            for stage, size, cycle in order():
                path = Path(scratch) / f"{stage}-{size}-{cycle}.jsonl"
                print(stage, size, cycle, flush=True)
                subprocess.run(command(stage, size, cycle) + ["--output", path], check=True, env=env)
                row = json.loads(path.read_text(), object_pairs_hook=report.unique_keys)
                row.update(group="flow", binary_sha256=builds[stage])
                print(json.dumps(dict(stage=stage, measurement=row), separators=(",", ":")), file=raw, flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--probes", type=Path, required=True)
    parser.add_argument("--lock", type=Path)
    parser.add_argument("--out", type=Path)
    modes = parser.add_mutually_exclusive_group(required=True)
    modes.add_argument("--pair", type=Path)
    modes.add_argument("--replay", type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    sys.path.insert(0, str(args.probes.resolve(strict=True)))
    import report
    import workflow_envelope
    if args.pair:
        if not args.lock or not args.out:
            parser.error("measurement requires a new --out and a shared --lock")
        measure(args, report)
    elif args.lock or args.out:
        parser.error("replay only accepts a source folder and --probes")
    root = args.out or args.replay
    rows = [json.loads(line, object_pairs_hook=report.unique_keys) for line in (root / "raw.jsonl").read_text().splitlines()]
    summary = summarize(rows, report, workflow_envelope)
    if args.replay:
        report.check(summary.encode() == (root / "summary.md").read_bytes(), "summary differs")
        print("verified", len(rows), "processes")
    else:
        with (root / "summary.md").open("x") as stream:
            stream.write(summary)


if __name__ == "__main__":
    main()
