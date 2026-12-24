#!/usr/bin/env python3
"""Describe order, inventory growth and single-pair sensitivity of a complete import run."""
import argparse
from fractions import Fraction
from pathlib import Path
import sys

import paired_report as pr

BLOCK_PAIRS = 10
ORDERS = ("AB", "BA")


def groups(pairs, width):
    def split(label, block):
        yield label, block
        for order in ORDERS:
            subset = [p for p in block if p[0]["order"] == order]
            if subset:
                yield label + " " + order, subset

    yield from split("全程", pairs)
    if len(pairs) > BLOCK_PAIRS:
        for start in range(0, len(pairs), BLOCK_PAIRS):
            block = pairs[start:start+BLOCK_PAIRS]
            label = f"{start*width+1:,}–{(start+len(block))*width:,}"
            if len(block) < BLOCK_PAIRS:
                label += " 尾段"
            yield from split(label, block)


def direction(a, b):
    # Sign of B throughput minus A throughput, using integer import times.
    return (a > b) - (a < b)


def times(pairs):
    a = b = 0
    for x, y in pairs:
        a += x["elapsed_ns"]
        b += y["elapsed_ns"]
    return a, b


def summary(label, block, width):
    a, b = times(block)
    signs = [direction(x["elapsed_ns"], y["elapsed_ns"]) for x, y in block]
    count = len(block)*width
    return [label, len(block), " / ".join(str(signs.count(s)) for s in (1, 0, -1)),
            f"{count*1e9/a:.3f}", f"{count*1e9/b:.3f}", f"{a/b:.6f}×"]


def change(a, b, unit=1):
    delta = f"{b-a:+,}" if unit == 1 else f"{(b-a)/unit:+.3f}"
    return delta + (f" ({(b-a)*100/a:+.2f}%)" if a else " (基线为零)")


def resources(label, block):
    def metric(*fields, unit=1):
        values = [sum(p[i][f] for p in block for f in fields) for i in (0, 1)]
        return change(*values, unit)
    return [label, metric("user_ns", "system_ns", unit=1e9), metric("alloc_bytes", unit=pr.MIB),
            metric("allocs"), metric("gc"), metric("gc_pause_ns", unit=1e6)]


def omissions(pairs):
    # Subtract whole pairs from integer totals, never average per-pair ratios.
    a, b = times(pairs)
    by_order = {o: times(p for p in pairs if p[0]["order"] == o) for o in ORDERS}
    for x, y in pairs:
        ta, tb = x["elapsed_ns"], y["elapsed_ns"]
        oa, ob = by_order[x["order"]]
        yield (x["pair"], x["order"], tb-ta, Fraction(a-ta, b-tb) if b > tb else None,
               Fraction(oa-ta, ob-tb) if ob > tb else None)


def display(ratio):
    return "无剩余对" if ratio is None else f"{float(ratio):.6f}×"


def table(title, heading, values):
    lines = ["## " + title, "", "| " + " | ".join(heading) + " |", "|" + "---|"*len(heading)]
    lines.extend("| " + " | ".join(map(str, row)) + " |" for row in values)
    return lines + [""]


def report(folder):
    data = pr.read(folder)
    batches, _ = pr.check(data)
    pairs = list(zip(batches["before"], batches["after"]))
    meta = data["pairs"][0]
    width = meta["batch_size"]
    lines = ["# 累计导入的次序、规模与单对敏感性", "",
             f"每版 {meta['target']:,} 条，共 {len(pairs)} 对，每批 {width:,} 条。A 为优化前，B 为优化后。"
             "每组吞吐用该版条数除以该版各批 Import 耗时之和。B/A 吞吐比等于 A 总耗时除以 B 总耗时。"
             "比值大于 1 表示该组 B 较快。方向以未舍入纳秒判断。", ""]
    if data["before"][0]["binary_sha256"] == data["after"][0]["binary_sha256"]:
        lines.extend(["两个二进制摘要相同，仅能检视重复测量的波动。", ""])
    if len(pairs) > BLOCK_PAIRS:
        lines.extend([f"从第一对起每 {BLOCK_PAIRS} 对连续分段。末尾不足一段时仍单列计入。"
                      "区间表示本段新增记录的累计序号，分段内同时按次序复核。", ""])
    partitions = list(groups(pairs, width))
    lines += table("吞吐与逐对方向", ["范围与次序", "对数", "B 快 / 相等 / B 慢", "A 条/秒", "B 条/秒", "B/A 吞吐比"],
                   (summary(label, block, width) for label, block in partitions))
    lines += table("资源总量变化", ["范围与次序", "CPU 秒", "分配 MiB", "分配次数", "GC 次数", "GC 暂停毫秒"],
                   (resources(label, block) for label, block in partitions))
    lines.extend(["资源列为同组 B 减 A，括号内为相对 A 的变化。CPU 含进程用户态与内核态。"
                  "每组只比较相同条数，尾段和整段的资源总量不能直接相互比较。", ""])
    for i, tag in enumerate(("A", "B")):
        slow = max(p[i]["elapsed_ns"] for p in pairs)
        which = "、".join(str(p[i]["pair"]) for p in pairs if p[i]["elapsed_ns"] == slow)
        lines.extend([f"{tag} 版最慢批次耗时 {slow/1e9:.6f} 秒，所在对号为 {which}。", ""])
    omitted = list(omissions(pairs))
    if len(pairs) > 1:
        a, b = times(pairs)
        ratios = [row[3] for row in omitted]
        changed = sum(direction(r, 1) != direction(a, b) for r in ratios)
        lo, hi = min(ratios), max(ratios)
        lines.extend([f"每次留出一整对后，全程吞吐比最低为 {display(lo)}，首次见于留出第 {ratios.index(lo)+1} 对。"
                      f"最高为 {display(hi)}，首次见于留出第 {ratios.index(hi)+1} 对。"
                      f"与全样本方向不同的情况有 {changed}/{len(pairs)} 次，相等单列为一种方向。", ""])
    lines += table("每次留出一对", ["对号", "次序", "本对方向", "本对 B−A 秒", "其余全部 B/A", "同序其余 B/A"],
                   ([k, order, "B 快" if dt < 0 else "B 慢" if dt > 0 else "相等",
                     f"{dt/1e9:+.6f}", display(r), display(s)] for k, order, dt, r, s in omitted))
    lines.extend(["全程保留所有慢批。逐对留出的范围仅描述样本敏感性，不能解释为统计置信区间。"
                  "AB 与 BA 分别对应奇偶批次，库存大小、运行时间与次序同时变化，不能据此归因。"
                  "上述指标只覆盖本轮合成数据的本地 Import，不含重放、复核、排队或清理，不能外推生产表现。", ""])
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("folder", type=Path)
    args = parser.parse_args()
    try:
        body = report(args.folder)
    except (OSError, KeyError, ValueError, TypeError, IndexError, ArithmeticError) as exc:
        sys.exit("未生成敏感性报告，数据不完整或不匹配 " + str(exc))
    sys.stdout.write(body)


if __name__ == "__main__":
    main()
