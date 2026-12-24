#!/usr/bin/env python3
"""Compare adjacent 10x input sizes within one published report.py matrix."""
import argparse
import csv
from pathlib import Path

from matrix import SCALES
from regressions import endpoint
from report import PLAN, SIDES, check

CASES = {
    ("flow", "http.workflow"): "七次请求全流程",
    ("api", "http.read"): "五次连续 GET",
    ("stock", "read.first"): "库存热首页",
    ("stock", "read.exact"): "库存精确搜索",
    ("cold", "read.cold"): "重开库存读首页",
    ("runs", "history.first"): "单目标历史首页",
    ("runs", "history.direct"): "按操作号直查",
    ("calc", "policy.candidates"): "候选与冲突检查",
    ("parse", "write.parse"): "按批解析与校验",
}
MEASURES = (("p50_ms", "P50 延迟，毫秒", 1), ("cpu_ms", "每次平均 CPU 时间，毫秒", 1),
            ("alloc_B", "每次操作的平均分配量，KiB", 1024))


def read(path, sides):
    result = {}
    with path.open(encoding="utf-8-sig", newline="") as fp:
        reader = csv.DictReader(fp)
        check(reader.fieldnames and len(set(reader.fieldnames)) == len(reader.fieldnames), "invalid header")
        for row in reader:
            check(None not in row and None not in row.values(), "invalid row width")
            case = row["group"], row["case"]
            if case in CASES:
                key = (*case, int(row["size"]), row["variant"] if sides else "")
                check(key not in result and row["scope"] == "paired", f"duplicate or unpaired {key}")
                result[key] = row
    return result


def load(root):
    metrics = read(root / "metrics.csv", True)
    comparisons = read(root / "comparison.csv", False)
    values = {}
    for g, case in CASES:
        for n in SCALES:
            plans = [m for m in PLAN.values() if m[0] == g and m[3] == n and case in m[2].split(",")]
            pair = comparisons.pop((g, case, n, ""))
            for side in SIDES:
                key = g, case, n, side
                row = metrics.pop(key)
                counts = [m[4] for m in plans if m[-1] == side]
                check(counts and row["samples"] == str(sum(counts)) and
                      row["rounds"] == pair["planned_rounds_"+side] == str(len(counts))
                      and row["binary_count"] == "1" and row["outcome"] == "measured"
                      and row["timing"] == "timed_loop", f"unexpected plan or timing {key}")
                for name in ("samples","rounds","timing","outcome","binary_count","p50_ms","cpu_ms","alloc_B"):
                    check(row[name] == pair[name+"_"+side], f"mismatched {name} {key}")
                values[key] = endpoint(row, sum(counts), True)
    check(not metrics and not comparisons, "unexpected size or variant")
    return values


def series(values, divisor):
    previous = None
    for value in values:
        cell = format(float(value / divisor), ",.6g")
        if previous is not None:
            cell += "（" + (f"{float(value/previous):.4g}×" if previous else "—") + "）"
        yield cell
        previous = value


def lines(data, stage):
    yield f"# 输入扩大到十倍时，开工版和第 {stage} 版的单次成本如何变化"
    yield ""
    yield "每格为该档实测值，括号内为同一版本本档除以前一档。接近 1× 表示变化小，接近 10× 表示与输入近似等比例，超过 10× 表示该段增长快于输入。"
    yield "上一档为零时不计算倍率，记作 —。按未舍入整数计算，原值最多显示六位有效数字，倍率最多四位。各档样本量、缓存和调度可能不同，四个观测点无法确定算法复杂度。"
    yield ""
    yield "HTTP 两组各有 N 条初始库存和 N 条历史。库存组改变条目数，历史组改变日志文件数。候选组在内存中核对冲突。解析组共 N 条，每批最多 2,000 条，不含持久化。各项独立测量，不能相加。"
    for field, title, divisor in MEASURES:
        yield ""
        yield "## " + title
        yield ""
        yield "| 场景 | 版本 | " + " | ".join(f"{n:,}" for n in SCALES) + " |"
        yield "|---|---|---:|---:|---:|---:|"
        for (g, case), label in CASES.items():
            for side in SIDES:
                before = side == "before"
                name = f"{label} `{case}`" if before else ""
                version = "开工" if before else f"第 {stage} 版"
                cells = series((data[g,case,n,side][field] for n in SCALES), divisor)
                yield "| " + " | ".join([name, version, *cells]) + " |"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("paired", type=Path)
    parser.add_argument("--stage", type=int, choices=[19, 46, 47], required=True)
    args = parser.parse_args()
    try:
        print("\n".join(lines(load(args.paired), args.stage)))
    except (ValueError, KeyError, OSError, ArithmeticError) as err:
        parser.error(f"invalid report or missing required row: {err}")
