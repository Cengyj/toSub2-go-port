#!/usr/bin/env python3
"""Check every recovery case, binary and execution order before writing tables."""
import argparse
from collections import defaultdict
import json
import math
from pathlib import Path
import re

from restart import PHASES
import report

check = report.check
LABELS = ("受理批次", "预留条目", "第一份别名", "第二份别名", "第三份别名", "保护材料写入",
          "条目发布", "回执落盘", "删除意图", "本地材料清除", "墓碑发布")


def read(records, rounds):
    check(type(rounds) is int and 1 <= rounds <= 100, "round range")
    groups = defaultdict(list)
    binaries = {}
    previous = 0
    check(len(records) == rounds * len(PHASES) * 2, "missing recovery samples")
    offset = 0
    for turn in range(1, rounds + 1):
        for side in report.SIDES[::1 if turn % 2 else -1]:
            started = records[offset]["start"]
            check(math.isfinite(started) and started > previous, "incorrect pair order")
            previous = started
            for phase in PHASES:
                r = records[offset]
                offset += 1
                check((r["test"], r["variant"], r["round"], r["case"], r["rounds"], r["start"]) ==
                      ("ProcessRestart", side, turn, phase, rounds, started), "unexpected case, turn or process")
                digest = r["binary_sha256"]
                check(re.fullmatch("[0-9a-f]{64}", digest) and digest == binaries.setdefault(side, digest),
                      "mixed test binaries")
                check(r["size"] == 1 and r["procs"] == "3" and r["split"] is False and r["body_bytes"] == 0
                      and report.series(r["ns"], 1) and 0 < r["ns"][0] <= r["elapsed_ns"]
                      and report.integers(r[k] for k in report.COUNTERS), "sample length or counters")
                for k in ("begin", "end"):
                    check(set(r[k]) in (report.IO, report.MEM | report.IO) and report.integers(r[k].values()),
                          "unknown resource counters")
                check(set(r["begin"]) == set(r["end"]) and all(r["end"][k] >= r["begin"][k] for k in report.IO),
                      "counter reset")
                groups[phase, side].append(r)
    check(len(set(binaries.values())) == 2, "expected separate programs")
    return {k: report.calculate(v) for k, v in groups.items()}


def lines(data, rounds):
    yield "# 本地进程中断后的恢复"
    yield ""
    yield (f"每个退出点每版 {rounds} 次，交替执行，两版均未启用竞态插桩。子进程在指定边界直接退出。"
           "父进程从重建仓库开始计时，核对原回执及待定状态，必要时完成删除并重放旧选择，再按原编号导入两次。"
           "随后的列表、下载、重新导入、代际、事件及过期选择检查在计时外，任一失败都不接受这次测量。"
           "这段时间不含启动操作系统、服务或子进程，也没有模拟硬件断电。")
    yield ""
    yield ("每行按开工 → 改后列示。吞吐只计恢复段。CPU 为每次的进程用户态与系统态之和，分配为每次累计。"
           "磁盘为进程计数差，RSS 是进程到该点的最大高水位。P99 在少于 100 个样本时即本次最大值。"
           "详见[原始记录](raw.jsonl)和[逐版资源](metrics.csv)。")
    yield ""
    yield "| 退出点 | P50 / P95 / P99 ms | 次/秒 | CPU ms | 分配 kB | RSS MB | 读 / 写 B |"
    yield "|---|---:|---:|---:|---:|---:|---:|"
    for phase, label in zip(PHASES, LABELS):
        def pair(fn):
            return " → ".join(fn(data[phase, side]) for side in report.SIDES)
        cells = [label, pair(lambda d: " / ".join(f"{d[k]:.3f}" for k in ("p50_ms", "p95_ms", "p99_ms")))]
        for col, unit in (("ops_s", 1), ("cpu_ms", 1), ("alloc_B", 1000), ("maxrss_B", 1e6)):
            cells.append(pair(lambda d: f"{d[col] / unit:.3f}"))
        cells.append(pair(lambda d: f"{d['disk_read_B']:,.1f} / {d['disk_write_B']:,.1f}"))
        yield "| " + " | ".join(cells) + " |"


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("source", type=Path)
    p.add_argument("out", type=Path)
    p.add_argument("--rounds", type=int, default=20)
    args = p.parse_args()
    totals = read([json.loads(row) for row in args.source.read_text().splitlines()], args.rounds)
    args.out.mkdir(exist_ok=True, parents=True)
    table = [dict(phase=phase, variant=side, **totals[phase, side]) for phase in PHASES for side in report.SIDES]
    report.csv_file(args.out / "metrics.csv", table)
    (args.out / "summary.md").write_text("\n".join(lines(totals, args.rounds)) + "\n")
