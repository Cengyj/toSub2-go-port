#!/usr/bin/env python3
"""Check all paired cumulative-import records before producing a Markdown report."""
import argparse
import json
import math
from pathlib import Path
import statistics
import sys

SIDES = ("before", "after")
LABEL = {"before": "优化前", "after": "优化后"}
SUMS = ("elapsed_ns", "user_ns", "system_ns", "alloc_bytes", "allocs", "gc", "gc_pause_ns")
MIB = 1 << 20


def require(ok, what):
    if not ok:
        raise ValueError(what)


def unique(fields):
    data = dict(fields)
    require(len(data) == len(fields), "JSON 中有重复字段")
    return data


def invalid_number(_):
    raise ValueError("JSON 中有非有限数值")


def read(folder):
    result = {}
    for key in ("pairs", *SIDES):
        with (folder / (key + ".jsonl")).open(encoding="utf-8") as f:
            rows = [json.loads(line, object_pairs_hook=unique, parse_constant=invalid_number) for line in f]
        require(len(rows) >= 2 and rows[0]["stage"] == "start" and rows[-1]["stage"] == "done",
                key + " 缺少启动或结束记录")
        result[key] = rows
    return result


def natural(x):
    return type(x) is int and x >= 0


def pct(values):
    xs = sorted(values)
    return {str(p): xs[(len(xs) * p + 99) // 100 - 1] for p in (50, 95, 99)}


def check(data):
    groups = data["pairs"]
    meta, finish = groups[0], groups[-1]
    n, width, marks = meta["target"], meta["batch_size"], meta["marks"]
    require(natural(n) and natural(width) and 0 < width <= 2000 and width <= n <= 1000000 and n % width == 0,
            "无效批次规模")
    count = n // width
    required = {x for x in (100, 1000, 10000, 100000, n) if x <= n and x % width == 0}
    require(marks == sorted(set(marks)) and required <= set(marks)
            and all(natural(x) and width <= x <= n and x % width == 0 for x in marks), "核验点不一致")
    require(len(groups) == count + 2 and finish["pairs"] == count and finish["total"] == finish["verified_total"] == n,
            "配对不完整")
    require(finish["lock_groups"] == count + 2 and meta["lock_groups"] == 1, "缺少独占锁分组")
    for key, rows in data.items():
        require(rows[-1]["complete"] is True and rows[-1]["stop_reason"] == "target", key + " 未完成")
        wall = wait = 0
        for r in rows:
            require(math.isfinite(r["wall_seconds"]) and wall <= r["wall_seconds"]
                    and wait <= r["lock_wait_seconds"] <= r["wall_seconds"], key + " 墙钟或排队时间错误")
            wall, wait = r["wall_seconds"], r["lock_wait_seconds"]
            if key != "pairs":
                require(r["variant"] == key and r["paired"] is True and r["schema"] == 1
                        and r["batch_size"] == width and r["target"] == n and r["procs"] == meta["procs"]
                        and r["platform"] == data["before"][0]["platform"] and r["gogc"] == 100
                        and natural(r["free_bytes"]), key + " 测量条件变化")
    stages = ["start", "controls"]
    for end in range(width, n + 1, width):
        stages.append("batch")
        if end in marks:
            stages.append("checkpoint")
    stages.append("done")
    batches, checks = {}, {}
    for side in SIDES:
        rows = data[side]
        require([r["stage"] for r in rows] == stages, side + " 批次或核验顺序错误")
        first, control, last = rows[0], rows[1], rows[-1]
        for k in ("marks", "volume_free_start", "seconds"):
            require(first[k] == meta[k], side + " 运行参数不匹配")
        for k in ("max_growth_mib", "reserve_mib"):
            require(first[k] == data["before"][0][k], side + " 预算不一致")
        require(control["total"] == control["seals_total"] == control["opens_total"] == 0
                and control["accepted_boundary_requests"] == control["rejected_over_limit"] == 2
                and control["item_limit"] == 2000 and control["file_limit"] == 64, side + " 控制项不完整")
        batches[side], checks[side] = [], {}
        totals = dict.fromkeys(SUMS, 0)
        opens = 0
        for row in rows[2:-1]:
            isbatch = row["stage"] == "batch"
            k = len(batches[side]) + int(isbatch)
            end = k * width
            require(row["pair"] == k and row["order"] == ("AB" if k % 2 else "BA") and row["lock_groups"] == k+1
                    and row["total"] == row["seals_total"] == end and natural(row["rss_bytes"]) and row["rss_bytes"] > 0,
                    side + " 顺序、位置或密封数不符")
            if isbatch:
                require(row["batch"] == k and row["rows"] == width and row["http_calls"] == 0
                        and all(natural(row[f]) and row[f] > 0 for f in
                                ("elapsed_ns", "input_bytes", "heap_before", "heap_after", "heap_inuse", "maxrss_bytes")),
                        side + " 样本缺项")
                for f in SUMS:
                    require(natural(row[f]), side + " 无效计数 " + f)
                    totals[f] += row[f]
                    require(row[f + "_total"] == totals[f], side + " 累计值不符 " + f)
                opens += width
                batches[side].append(row)
            else:
                samples = len({1, (end+1)//2, end} | ({width, width+1} if end > width else set()))
                require(row["public_verified"] == row["journals_verified"] == end and row["material_samples"] == samples
                        and row["replay_opens"] == row["replay_seals"] == 0 and len(row["replay_ns"]) == 2
                        and all(natural(x) and x > 0 for x in row["replay_ns"])
                        and row["checkpoint_ns"] >= row["reopen_ns"] + row["snapshot_and_checks_ns"] + sum(row["replay_ns"]),
                        side + " 重放或里程碑证据不符")
                opens += 2 * samples
                checks[side][end] = row
            require(row["opens_total"] == opens, side + " 材料读取次数异常")
        require(last["verified_total"] == last["total"] == last["seals_total"] == n
                and last["batches"] == count and last["identity_checks"] == marks
                and last["opens_total"] == opens and last["http_calls"] == 0 and last["lock_groups"] == count+2,
                side + " 未达到已核验目标")
        for f, total in totals.items():
            require(last[f + "_total"] == total, side + " 最终累计数不符 " + f)
        require(finish[side + "_import_ns"] == totals["elapsed_ns"]
                and last["batch_percentiles_ns"] == pct(r["elapsed_ns"] for r in batches[side])
                and last["rows_per_import_second"] == round(n * 1e9 / totals["elapsed_ns"], 6),
                side + " 耗时、吞吐或分位数不符")
    points = [r for side in SIDES for r in checks[side].values()]
    if any("storage" in r for r in points):
        for row in points:
            store = row.get("storage")
            require(isinstance(store, dict) and all(natural(store.get(f)) and store[f] > 0
                    for f in ("files", "dirs", "logical_bytes", "scan_ns"))
                    and natural(store.get("allocated_bytes")) and store["allocated_bytes"] % 512 == 0,
                    "两侧所有核验点必须包含完整的单仓库目录统计")
    for k, pair in enumerate(groups[1:-1], 1):
        end = width * k
        order = "AB" if k % 2 else "BA"
        require(pair["stage"] == "pair" and pair["pair"] == k and pair["order"] == order and pair["total"] == end
                and pair["lock_groups"] == k+1, "组号或 AB/BA 不符")
        prev = groups[k-1]["wall_seconds"]
        for key in SIDES if order == "AB" else SIDES[::-1]:
            batch = batches[key][k-1]
            require(all(pair[key][f] == batch[f] for f in ("elapsed_ns", "input_bytes"))
                    and prev <= batch["wall_seconds"] and pair["lock_wait_seconds"] == batch["lock_wait_seconds"],
                    "单侧样本与组间顺序不符")
            prev = checks[key].get(end, batch)["wall_seconds"]
        require(pair["before"]["input_bytes"] == pair["after"]["input_bytes"]
                and prev <= pair["wall_seconds"] and pair["pair_active_seconds"] + 1e-6 >=
                sum(pair[key]["elapsed_ns"] for key in SIDES) / 1e9, "分组计时或载荷不符")
    return batches, checks


def report(data):
    batches, checks = check(data)
    meta, finish = data["pairs"][0], data["pairs"][-1]
    width, count = meta["batch_size"], finish["pairs"]
    rows = ["# 单仓库累计导入配对测试", "",
            f"每版 {meta['target']:,} 条，{count} 批，每批 {width:,} 条。两版串行交错，共用 {meta['procs']} 个 Go 逻辑处理器。",
            f"总墙钟 {finish['wall_seconds']:.3f} 秒，其中等待共享锁 {finish['lock_wait_seconds']:.3f} 秒。"
            "下表计时仅含本地 Import，排除两侧准备、重放、复核、排队和清理。", ""]
    if data["before"][0]["binary_sha256"] == data["after"][0]["binary_sha256"]:
        rows.extend(["两个测试二进制的摘要相同。本次只能用于核对重复测量的波动。", ""])
    def table(title, header, values):
        rows.extend(["## " + title, "", "| " + " | ".join(header) + " |", "|" + "---|"*len(header)])
        rows.extend("| " + " | ".join(map(str, v)) + " |" for v in values)
        rows.append("")
    def cpu(r):
        return (r["user_ns"] + r["system_ns"])/1e9
    def distribution(rs):
        return " / ".join(f"{x/1e6:.2f}" for x in pct(r["elapsed_ns"] for r in rs).values())
    def summary(label, side, group):
        secs = sum(r["elapsed_ns"] for r in group)/1e9
        return [label, LABEL[side], len(group), f"{secs:.3f}", distribution(group), f"{len(group)*width/secs:.2f}",
                f"{sum(cpu(r) for r in group):.3f}", f"{sum(r['alloc_bytes'] for r in group)/MIB:.2f}",
                sum(r["gc"] for r in group), f"{max(r['rss_bytes'] for r in group)/MIB:.2f}"]
    header = ["累计区间", "版本", "批数", "导入秒", "批 P50 / P95 / P99 毫秒", "条/秒", "CPU 秒", "累计分配 MiB", "GC 次", "批后 RSS 最大 MiB"]
    segments = [summary("全程", s, batches[s]) for s in SIDES]
    begin = 0
    for end in meta["marks"]:
        if begin or end != meta["target"]:
            segments.extend(summary(f"{begin+1:,}–{end:,}", s, batches[s][begin//width:end//width]) for s in SIDES)
        begin = end
    table("随库存增长的分段表现", header, segments)
    rows.extend(["分位数取完整批次的最近秩。少于 100 批时 P99 可能就是最大值。CPU 为进程用户态和内核态之和。", ""])
    order_rows = []
    for order in ("AB", "BA"):
        a, b = ([r for r in batches[s] if r["order"] == order] for s in SIDES)
        if not a:
            continue
        ratios = [x["elapsed_ns"]/y["elapsed_ns"] for x, y in zip(a,b)]
        order_rows.append([order, len(a), distribution(a), distribution(b), f"{statistics.median(ratios):.4f}×",
                           f"{sum(r['elapsed_ns'] for r in a)/sum(r['elapsed_ns'] for r in b):.4f}×"])
    table("执行先后与测量差异", ["顺序", "对数", "优化前 P50 / P95 / P99 毫秒", "优化后 P50 / P95 / P99 毫秒",
          "每对耗时比中位数", "总耗时比"], order_rows)
    rows.extend(["A 为优化前，B 为优化后。比值均为前版耗时除以后版耗时。AB 与 BA 各自覆盖不同库存区间和时间点，"
                 "差异同时受执行先后、规模及环境波动影响，无法单独归因于顺序。", ""])
    points = []
    for n in meta["marks"]:
        for side in SIDES:
            v = checks[side][n]
            points.append([f"{n:,}", LABEL[side], v["journals_verified"], v["material_samples"],
                           f"{v['reopen_ns']/1e6:.2f}", f"{v['snapshot_and_checks_ns']/1e6:.2f}",
                           " / ".join(f"{x/1e6:.2f}" for x in v["replay_ns"]),
                           f"{v['checkpoint_ns']/1e6:.2f}", f"{v['rss_bytes']/MIB:.2f}"])
    table("同目录重开与重放", ["累计条数", "版本", "已核历史", "材料抽样", "重开毫秒", "公开扫描与校验毫秒",
                         "首批 / 末批重放毫秒", "核验总毫秒", "核验后 RSS MiB"], points)
    rows.extend(["重放不增加密封或解密。只有一批时按原批号重放两次。两侧 HTTP 调用数均为零。", ""])
    if "storage" in checks["before"][meta["marks"][0]]:
        storage = []
        for n in meta["marks"]:
            for side in SIDES:
                v = checks[side][n]["storage"]
                storage.append([f"{n:,}", LABEL[side], f"{v['files']:,}", f"{v['dirs']:,}",
                                f"{v['logical_bytes']:,}", f"{v['allocated_bytes']:,}",
                                f"{v['allocated_bytes']/MIB:.2f}", f"{v['scan_ns']/1e6:.3f}"])
        table("分版本库存目录占用", ["累计条数", "版本", "常规文件", "目录", "逻辑字节", "文件分配字节",
                             "文件分配 MiB", "遍历毫秒"], storage)
        rows.extend(["仅统计当前测试库存树。目录数含根目录。分配空间按常规文件的已分配块统计，"
                     "不含目录本身、树外租约或测试程序。遍历时间独立于 Import 和核验总时间。", ""])
    else:
        rows.extend(["本轮旧格式未采集单仓库目录统计，无法比较两版在盘占用。", ""])
    details = []
    for k in range(count):
        n = (k+1)*width
        for s in SIDES if k % 2 == 0 else SIDES[::-1]:
            r = batches[s][k]
            details.append([k+1, f"{n:,}", r["order"], LABEL[s], f"{r['elapsed_ns']/1e6:.2f}",
                            f"{width*1e9/r['elapsed_ns']:.2f}", f"{cpu(r):.3f}", f"{r['alloc_bytes']/MIB:.2f}",
                            f"{r['gc']} / {r['gc_pause_ns']/1e6:.2f}", f"{r['heap_after']/MIB:.2f}",
                            f"{r['rss_bytes']/MIB:.2f}", f"{r['maxrss_bytes']/MIB:.2f}",
                            f"{(meta['volume_free_start']-r['free_bytes'])/MIB:+.2f}"])
    table("逐批记录", ["组", "累计", "顺序", "版本", "毫秒", "条/秒", "CPU 秒", "分配 MiB", "GC 次 / 暂停毫秒",
                     "批后堆 MiB", "RSS MiB", "进程历史峰值 MiB", "卷可用空间累计减少 MiB"], details)
    rows.append("卷可用空间按两侧启动前及各批后的共同卷差额估算，包括两仓库、临时锁和其他任务。"
                "负值表示卷可用空间增加。差额不能用作单版写入字节数或设备 IOPS。RSS 是单个进程的快照，历史峰值含准备与复核。")
    return "\n".join(rows) + "\n"


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("folder", type=Path)
    args = cli.parse_args()
    try:
        body = report(read(args.folder))
    except (OSError, KeyError, ValueError, TypeError, IndexError, ArithmeticError) as e:
        sys.exit("未生成报告，数据不完整或不匹配 " + str(e))
    sys.stdout.write(body)


if __name__ == "__main__":
    main()
