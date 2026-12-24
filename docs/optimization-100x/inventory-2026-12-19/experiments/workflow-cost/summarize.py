#!/usr/bin/env python3
"""离线核验七步工作流，按单轮互斥区间统计，不启动 Go。"""
import argparse
from collections import Counter
import csv
import json
import math
from pathlib import Path
import re

SIZES = (100, 1000, 10000, 100000)
CALLS = ("GET 库存首页", "GET 搜索", "GET 详情", "GET CPA 状态", "POST 预览", "GET 回执", "GET 历史首页")
PARTS = ("库存属性调用", "历史属性调用", "文件 Sync", "目录 Sync", "其余时间")
METRICS = ("整轮", *CALLS, "六次 GET", "请求间检查与衔接", *PARTS, "属性调用合计", "Sync 合计", "属性及同步")
COUNTS = ("库存批次", "历史批次", "库存属性行", "历史属性行", "文件同步次数", "目录同步次数")


def check(ok, reason):
    if not ok:
        raise ValueError(reason)


def number(n):
    return type(n) is int and n >= 0


def sample(size, index, ns, events):
    check(number(ns) and ns > 0 and isinstance(events, list), "整轮耗时或事件数组无效")
    for e in events:
        check(isinstance(e, list) and len(e) == 5 and all(map(number, e)), "事件字段无效")
        check(e[4] == 0 and e[2] > 0 and e[1] + e[2] <= ns, "事件失败或区间越界")
    calls = [e for e in events if e[0] >= 10]
    check([e[0] for e in calls] == list(range(10, 17)), "七次请求不完整或顺序错误")
    check(all(a[1] + a[2] <= b[1] for a, b in zip(calls, calls[1:])), "请求重叠")
    check(all(e[3] == 0 for e in calls), "请求事件含多余计数")
    d = Counter({"整轮": ns})
    d.update({k: e[2] for k, e in zip(CALLS, calls)})
    d["六次 GET"] = sum(c[2] for c in calls) - calls[4][2]
    d["请求间检查与衔接"] = ns - d["六次 GET"] - calls[4][2]
    entries, ends, commits, chain, trace = [0]*7, [0]*7, [], [], []
    last = 0
    for kind, at, duration, count, _ in events:
        if kind >= 10:
            trace.append((at, duration, CALLS[kind-10], "请求", "", ""))
            continue
        check(1 <= kind <= 4 and at >= last, "底层事件未知或重叠")
        last = at + duration
        slot, = [i for i, c in enumerate(calls) if c[1] <= at and last <= c[1]+c[2]]
        key = PARTS[kind-1]
        d[key] += duration
        trace.append((at, duration, CALLS[slot], key, count if kind <= 2 else "", count if kind == 4 else ""))
        if kind <= 2:
            check(slot in ((0, 1, 4) if kind == 1 else (3, 6)), "目录与所属请求不符")
            d[COUNTS[kind-1]] += 1
            d[COUNTS[kind+1]] += count
            entries[slot] += count
            ends[slot] += count == 0
        else:
            check(slot == 4, "预览外发生同步")
            d[COUNTS[kind+1]] += 1
            if kind == 3:
                check(count == 0 and chain and chain[-1] != -1, "文件同步顺序异常")
                chain.append(-1)
            elif chain and chain[-1] == -1:
                check(chain[:-1] == list(range(len(chain)-1)) and count == len(chain)-1, "目录同步链断开")
                commits.append(count)
                chain.clear()
            else:
                chain.append(count)
    check(entries == [size, size, 0, size+index, size, 0, size+index+1], "分请求属性行数不符")
    check(sum(entries) == 5*size + 2*index + 1 and ends == [1, 1, 0, 1, 1, 0, 2],
          "属性行数或收尾批次不符")
    check(len(commits) == 4 and not chain and sorted(commits) == [min(commits)]*2 + [min(commits)+1]*2,
          "四次完整提交或层级不符")
    d["属性调用合计"] = d[PARTS[0]] + d[PARTS[1]]
    d["Sync 合计"] = d[PARTS[2]] + d[PARTS[3]]
    d["属性及同步"] = d["属性调用合计"] + d["Sync 合计"]
    d["其余时间"] = ns - d["属性及同步"]
    check(min(d.values()) >= 0 and sum(d[k] for k in PARTS) == ns, "互斥归因未闭合")
    return d, sorted(trace)


def check_process(row, smoke=False):
    check("failure" not in row and row.get("returncode") == 0, "存在失败进程，保留原始记录并停止汇总")
    check(row["smoke"] is smoke and row["variant"] == "after" and
          re.fullmatch("[0-9a-f]{64}", row["binary_sha256"]), "版本、模式或可执行文件摘要无效")
    audit, cost, size = row["audit"], row["cost"], row["size"]
    values = audit["ns"]
    check(audit["case"] == "http.workflow" and audit["size"] == size and size in SIZES and
          values == cost["ns"] and len(values) == len(cost["events"]) == (1 if smoke else 10),
          "工作负载、样本数或测量时间不符")
    check(number(audit["elapsed_ns"]) and audit["elapsed_ns"] >= sum(values) and
          number(audit["body_bytes"]) and audit["body_bytes"] > 0, "响应体或进程计时无效")
    return [sample(size, i, ns, events) for i, (ns, events) in enumerate(zip(values, cost["events"]))]


def unique(pairs):
    result = dict(pairs)
    check(len(result) == len(pairs), "JSON 字段重复")
    return result


def percentile(values, p):
    return sorted(values)[math.ceil(len(values)*p/100)-1]


def write_report(src, out, smoke=False):
    rows = [json.loads(line, object_pairs_hook=unique) for line in src.read_text(encoding="utf-8").splitlines()]
    sizes = [100] if smoke else SIZES
    plan = [(n, turn) for n in sizes for turn in ([1] if smoke else [1, 2])]
    check(all("failure" not in r for r in rows), "输入含失败进程，不输出成功汇总")
    check([(r["size"], r["turn"]) for r in rows] == plan, "缺失、重复或错序的进程")
    check(len({r["binary_sha256"] for r in rows}) == 1, "混入不同二进制文件")
    samples, traces = [], []
    for r in rows:
        try:
            records = check_process(r, smoke)
        except (KeyError, ValueError, TypeError) as error:
            raise ValueError(f"{r['size']} 条，第 {r['turn']} 个进程，{error}") from error
        for i, (data, trace) in enumerate(records, 1):
            ident = (r["size"], r["turn"], i)
            samples.append((*ident, data))
            traces.extend((*ident, *e) for e in trace)
    check(len({x[-1]["目录同步次数"] for x in samples}) == 1, "临时目录深度不一致")
    out.mkdir()
    prefix = ("规模", "进程序号", "进程内轮次")
    with (out / "samples.csv").open("x", encoding="utf-8-sig", newline="") as fp:
        w = csv.writer(fp)
        w.writerow([*prefix, *(k+" ns" for k in METRICS), *COUNTS])
        for n, t, i, d in samples:
            w.writerow([n, t, i, *(d[k] for k in METRICS+COUNTS)])
    with (out / "events.csv").open("x", encoding="utf-8-sig", newline="") as fp:
        w = csv.writer(fp)
        w.writerow([*prefix, "距整轮开始 ns", "耗时 ns", "所属请求", "事件", "返回属性行", "目录深度"])
        w.writerows(traces)
    lines = ["# 七步本地工作流分段计时" + ("（缩尺调试）" if smoke else ""), "",
             "本组只对一个版本插桩。每轮沿用原夹具的六次 GET 和一次 POST 预览，目标是内存模拟服务。"
             "每个进程先预热库存与历史首页。预热、造数和关闭不计入整轮。",
             "计时包含回环传输和解码。单调时钟覆盖每次属性系统调用及文件或目录 Sync，保留各次收尾空批。"
             "插桩会产生开销，不能据此推导真实端到端提速倍率。", "",
             "各行分位按单轮值合并后取最近秩。占比为该项累计时长除以同规模整轮累计时长。"
             "整轮仅能按七个请求加衔接，或按库存属性、历史属性、两类 Sync 与其余时间拆分。"
             "六次 GET、属性合计、Sync 合计和属性及同步均为重叠小计。不能相加分位数。", "",
             "下表把每轮的属性调用和同步等待相加，假设它们各自耗时不变，其余工作瞬间完成。"
             "均值比和 P95 比都只在同一插桩组内比较。它们描述此假设下还能加快多少，不是实测收益或物理极限。", "",
             "| 规模 | 整轮均值 ms | 仅属性及同步均值 ms | 均值比 | 整轮 P95 ms | 仅属性及同步 P95 ms | P95 比 |",
             "|---:|---:|---:|---:|---:|---:|---:|"]
    for size in sizes:
        ds = [d for n, _, _, d in samples if n == size]
        full, fixed = [[d[k] for d in ds] for k in ("整轮", "属性及同步")]
        p95, retained = percentile(full, 95), percentile(fixed, 95)
        lines.append(f"| {size:,} | {sum(full)/len(ds)/1e6:,.4f} | {sum(fixed)/len(ds)/1e6:,.4f} | "
                     f"{sum(full)/sum(fixed):.3f}× | {p95/1e6:,.4f} | {retained/1e6:,.4f} | {p95/retained:.3f}× |")
    lines += ["",
             "其余时间包括目录开关、版本解析、排序、序列化、回环传输、断言和计时开销。"
             "每档只有少量样本，P99 等于样本最大值。见[逐轮原值](samples.csv)和[逐事件时序](events.csv)。", ""]
    for size in sizes:
        ds = [d for n, _, _, d in samples if n == size]
        total = sum(d["整轮"] for d in ds)
        lines += [f"## {size:,} 条，{len(ds)} 轮", "",
                  "| 项目 | 均值 ms | P50 ms | P95 ms | P99 ms | 占整轮 |",
                  "|---|---:|---:|---:|---:|---:|"]
        for key in METRICS:
            vs = [d[key] for d in ds]
            ms = [sum(vs)/len(vs), *(percentile(vs, p) for p in (50, 95, 99))]
            lines.append(f"| {key} | " + " | ".join(f"{v/1e6:,.4f}" for v in ms) + f" | {sum(vs)/total:.2%} |")
        lines += ["", "| 每轮计数 | 最小 | 最大 | 合计 |", "|---|---:|---:|---:|"]
        for key in COUNTS:
            vs = [d[key] for d in ds]
            lines.append(f"| {key} | {min(vs):,} | {max(vs):,} | {sum(vs):,} |")
        lines.append("")
    (out / "report.md").write_bytes("\n".join(lines).encode("utf-8"))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("src", type=Path)
    parser.add_argument("--out", type=Path, required=True, help="新建结果目录")
    parser.add_argument("--smoke", action="store_true")
    args = parser.parse_args()
    write_report(args.src, args.out, args.smoke)
