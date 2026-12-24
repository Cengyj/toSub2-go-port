#!/usr/bin/env python3
"""Inspect two independent controls from fully validated measurement archives."""
import argparse
from pathlib import Path

import acceptance
import report


def describe(rows):
    stats = report.calculate(rows)
    count = stats["samples"]
    means = [r["elapsed_ns"] / len(r["ns"]) / 1e6 for r in rows]

    def kib(key):
        return f"{stats[key] / 1024:,.3f}" if key in stats else "—"

    return (f"{count} / {len(rows)}", f"{stats['elapsed_ns_total'] / count / 1e6:,.3f}",
            f"{min(means):,.3f} – {max(means):,.3f}", f"{stats['p95_ms']:,.3f}",
            f"{stats['user_ms']:,.3f}", f"{stats['system_ms']:,.3f}", kib("alloc_B"),
            kib("disk_read_B"), kib("disk_write_B"))


def compare(first, second):
    a, rows_a = acceptance.load(first)
    b, rows_b = acceptance.load(second)
    report.check(a["raw_sha256"] != b["raw_sha256"], "same archive")
    acceptance.check_sequence(rows_a, rows_b)
    binary = a["binaries"]["before/console"]
    report.check(binary == b["binaries"]["before/console"], "different control binaries")

    lines = [
        "# 两轮开工版实测",
        "",
        "只取两套归档中开工版的七步 HTTP 流程。两轮各自检查完整性，并跨轮核对进程时序。"
        "相同程序在两段时间的读数可以不同。下表不推定原因，也不据此调整任何正式倍率。",
        "",
        "| 每类条数 | 开工侧 | 样本 / 进程 | 墙钟 ms | 进程均值范围 ms | P95 ms | 用户态 ms | 内核态 ms | 分配 KiB | 设备读 KiB | 设备写 KiB |",
        "|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for n in (100, 1000, 10000, 100000, 200000):
        group = "beyond" if n == 200000 else "flow"
        for label, archive in (("首轮", rows_a), ("复测", rows_b)):
            controls = [r for r in archive if r["variant"] == "before" and r["group"] == group
                        and r["size"] == n and r["case"] == "http.workflow"]
            fields = [f"{n:,}" + (" 压力" if group == "beyond" else ""), label, *describe(controls)]
            lines.append("| " + " | ".join(fields) + " |")
    lines.extend([
        "",
        "墙钟用全部计时循环时长除以样本数，含循环开销。范围取每个进程单独计算的墙钟均值的最小和最大值。"
        "P95 按原始单轮延迟取最近秩。20 万条为额外压力档，每侧仅 6 次，P95 为样本最大值。",
        "",
        "用户态和内核态 CPU 时间、累计分配和设备计数均按每次流程折算。设备读写用进程计数器的终值减初值。"
        "计数受缓存与写回影响，零值不代表没有访问文件，缺少计数端点时显示破折号。",
        "",
        f"- 共同的 `before/console.test` SHA-256 为 `{binary}`。",
        f"- 首轮归档解压后的 SHA-256 为 `{a['raw_sha256']}`。",
        f"- 复测归档解压后的 SHA-256 为 `{b['raw_sha256']}`。",
    ])
    return "\n".join(lines)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("first", type=Path, help="first complete paired archive directory")
    parser.add_argument("second", type=Path, help="second complete paired archive directory")
    args = parser.parse_args()
    try:
        print(compare(args.first, args.second))
    except (ValueError, OSError, EOFError) as error:
        raise SystemExit("control check failed: " + str(error))
