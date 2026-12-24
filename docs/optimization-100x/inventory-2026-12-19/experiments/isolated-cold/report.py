#!/usr/bin/env python3
"""Offline report for run.py. Never run the fixture or combine independent builds."""
import argparse
import csv
import hashlib
import json
import math
from pathlib import Path
import re

STAGES = {"stock": "库存首次", "history": "历史首次",
          "stock-repeat": "库存第二次", "history-repeat": "历史第二次"}
ORDERS = ("ABBA", "BAAB", "AB", "BA")
SIZES = (100, 1000, 10000, 100000)
LIMIT = 10_000_000_000
COUNTERS = ("elapsed_ns", "user_ns", "system_ns", "alloc_bytes", "allocs", "gc",
            "direct_ok", "direct_bytes", "helper_attempts", "maxrss", "stock_rows", "history_rows")
POINT = ("rss", "footprint", "disk_read", "disk_write")
TOTAL = COUNTERS[:9] + ("cpu_ns", "disk_read", "disk_write")
MEASURED = COUNTERS + ("cpu_ns", "begin_rss", "end_rss", "begin_footprint", "end_footprint",
                       "disk_read", "disk_write")


def check(ok, message):
    if not ok:
        raise ValueError(message)


def unique(pairs):
    obj = dict(pairs)
    check(len(obj) == len(pairs), "duplicate JSON key")
    return obj


def integers(data, keys):
    check(isinstance(data, dict), "expected object")
    for k in keys:
        check(type(data.get(k)) is int and data[k] >= 0, "invalid counter " + k)


def number(x):
    return type(x) in (int, float) and 0 <= x < math.inf


def segment(row, stage, side):
    integers(row, COUNTERS)
    status = row.get("outcome")
    check(row.get("stage") == stage and status in ("ok", "timeout", "late"), "stage or outcome")
    check(row["elapsed_ns"] > 0 and (status != "ok" or row["elapsed_ns"] <= LIMIT), "deadline")
    expected = (25, 0) if stage.startswith("stock") else (0, 15)
    if status == "timeout":
        expected = (0, 0)
    check((row["stock_rows"], row["history_rows"]) == expected, "page length")
    check(side == "B" or row["helper_attempts"] == 0, "helper on control")
    check(bool(row["direct_ok"]) == bool(row["direct_bytes"]), "file counts")
    for key in ("begin", "end"):
        integers(row.get(key), POINT)
    data = {k: row[k] for k in COUNTERS}
    data.update(outcome=status, cpu_ns=row["user_ns"] + row["system_ns"])
    for key in ("rss", "footprint"):
        for when in ("begin", "end"):
            data[when + "_" + key] = row[when][key]
    for key in ("disk_read", "disk_write"):
        data[key] = row["end"][key] - row["begin"][key]
        check(data[key] >= 0, "decreasing disk counter")
    return data


def inspect(raw, order="ABBA", size=None):
    """Accept only a prefix of whole processes. Never guess a missing process from later rows."""
    check(order in ORDERS, "invalid trial order")
    lines = raw.splitlines()
    check(len(lines) <= len(order), "extra turn")
    check(lines or size is not None, "empty log needs --size")
    rows, hashes, previous_end = [], {}, 0
    for turn, side in enumerate(order, 1):
        reads = []
        if turn <= len(lines):
            obj = json.loads(lines[turn - 1], object_pairs_hook=unique)
            integers(obj, ("turn", "size"))
            if size is None:
                size = obj["size"]
            check(obj["size"] == size and obj["turn"] == turn and obj.get("variant") == side,
                  f"turn {turn}: wrong size, order or variant")
            digest = obj.get("binary_sha256")
            check(isinstance(digest, str) and re.fullmatch("[0-9a-f]{64}", digest), "binary digest")
            check(hashes.setdefault(side, digest) == digest and len(set(hashes.values())) == len(hashes),
                  "binary changed or shared between A and B")
            start, end, load = (obj.get(k) for k in ("started", "ended", "load"))
            check(number(start) and number(end) and previous_end <= start < end, "time order")
            check(isinstance(load, list) and len(load) == 3 and all(map(number, load)), "load")
            previous_end = end
            reads = obj.get("reads")
            check(isinstance(reads, list) and len(reads) == len(STAGES), "incomplete process")
        check(type(size) is int and size in SIZES, "invalid size")
        prior = {}
        for index, stage in enumerate(STAGES):
            row = dict(size=size, order=order, turn=turn, variant=side, stage=stage,
                       binary_sha256=hashes[side] if reads else "",
                       previous=prior.get(stage.split("-")[0], ""), outcome="missing")
            if reads:
                row.update(segment(reads[index], stage, side))
            else:
                row.update(dict.fromkeys(MEASURED, ""))
            prior[stage] = row["outcome"]
            rows.append(row)
    return rows


def summary(group):
    result = {k: group[0][k] for k in ("size", "order", "stage", "variant")}
    for field in ("outcome", "previous"):
        for status in ("ok", "timeout", "late", "missing"):
            key = status if field == "outcome" else "after_" + status
            result[key] = sum(r[field] == status for r in group)
    sampled = [r for r in group if r["outcome"] != "missing"]
    times = sorted(r["elapsed_ns"] for r in sampled)
    n = len(times)
    result.update(planned=len(group), measured=n)
    for p in (50, 95, 99):
        result[f"p{p}_ns"] = times[(n * p + 99) // 100 - 1] if n else ""
    for k in TOTAL:
        result["sum_" + k] = sum(r[k] for r in sampled) if n else ""
    result["maxrss"] = max((r["maxrss"] for r in sampled), default="")
    return result


def compare(rows):
    for stage in STAGES:
        pair = [summary([r for r in rows if r["stage"] == stage and r["variant"] == side])
                for side in "AB"]
        eligible = all(x["ok"] == x["planned"] and not any(
            x["after_" + status] for status in ("timeout", "late", "missing")) for x in pair)
        for x in pair:
            x["wall_ratio_A_over_B"] = ""
        if eligible:
            pair[1]["wall_ratio_A_over_B"] = "%.6f" % (pair[0]["sum_elapsed_ns"] / pair[1]["sum_elapsed_ns"])
        yield from pair


def table(summary_rows):
    yield "|阶段|版本|按时/超时/逾期/缺测|首次按时/超时/逾期/缺测|P50 / P95 / P99 ms|平均 CPU ms|耗时比 A/B|"
    yield "|---|---|---|---|---|---:|---:|"
    for x in summary_rows:
        n = x["measured"]
        def counts(prefix):
            return "/".join(str(x[prefix + s]) for s in ("ok", "timeout", "late", "missing"))
        prior = counts("after_") if x["stage"].endswith("-repeat") else "—"
        p = " / ".join("%.3f" % (x[f"p{q}_ns"] / 1e6) for q in (50, 95, 99)) if n else "—"
        cpu = "%.3f" % (x["sum_cpu_ns"] / n / 1e6) if n else "—"
        yield f'|{STAGES[x["stage"]]}|{x["variant"]}|{counts("")}|{prior}|{p}|{cpu}|{x["wall_ratio_A_over_B"] or "—"}|'
    yield ""
    yield "|阶段|版本|实测数|分配 B / 次数|GC|直接读成功数 / B|辅助尝试|磁盘读 / 写 B|进程 RSS 高水位 B|"
    yield "|---|---|---:|---:|---:|---:|---:|---:|---:|"
    for x in summary_rows:
        cells = []
        for key in ("alloc_bytes allocs", "gc", "direct_ok direct_bytes", "helper_attempts", "disk_read disk_write"):
            cells.append(" / ".join(str(x["sum_" + k]) for k in key.split()) if x["measured"] else "—")
        yield "|%s|%s|%d|%s|%s|" % (STAGES[x["stage"]], x["variant"], x["measured"], "|".join(cells),
                                     x["maxrss"] if x["measured"] else "—")


def report(inputs, out):
    details, totals = [], []
    md = ["# 独立限时读取", "",
          "A 为对照，B 为候选。耗时比只在同一阶段两侧都按时完成时计算，第二次还要求相应首次均按时完成。"
          "分位与资源保留超时和逾期样本。缺测不补零。资源表除高水位外均为实测累计值。", ""]
    for index, (raw, order, size) in enumerate(inputs, 1):
        rows = inspect(raw, order, size)
        results = list(compare(rows))
        details.extend(dict(batch=index, **x) for x in rows)
        totals.extend(dict(batch=index, **x) for x in results)
        md.extend([f'## 第 {index} 组，{rows[0]["size"]:,} 条，{order}', "",
                   "原始 JSONL 的 SHA-256 为 `" + hashlib.sha256(raw).hexdigest() + "`。", "",
                   *table(results), ""])
    check(bool(details), "no input")
    out.mkdir(parents=True, exist_ok=False)
    for name, rows in (("reads", details), ("summary", totals)):
        keys = list(rows[0])
        with (out / (name + ".csv")).open("x", encoding="utf-8", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=keys, lineterminator="\n")
            writer.writeheader()
            writer.writerows(rows)
    (out / "report.md").write_bytes("\n".join(md).encode("utf-8"))
    return any(x["missing"] for x in totals)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("files", type=Path, nargs="+")
    parser.add_argument("--order", default="ABBA", help="one order, or comma-separated orders in file order")
    parser.add_argument("--size", help="expected size(s) in file order, required for empty logs")
    parser.add_argument("--out", type=Path, required=True, help="new output directory")
    args = parser.parse_args()
    def expand(value):
        values = value.split(",")
        if len(values) == 1:
            return values * len(args.files)
        check(len(values) == len(args.files), "one value per file required")
        return values
    try:
        orders = expand(args.order)
        sizes = list(map(int, expand(args.size))) if args.size else [None] * len(args.files)
        missing = report(((f.read_bytes(), order, n) for f, order, n in zip(args.files, orders, sizes)), args.out)
    except (OSError, ValueError) as e:
        parser.error(str(e))
    if missing:
        parser.exit(1, "unfinished trial, missing measurements marked in report\n")


if __name__ == "__main__":
    main()
