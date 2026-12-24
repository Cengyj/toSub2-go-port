#!/usr/bin/env python3
"""Render the authenticated browser visits, including every timed-out session."""
import argparse
import csv
import json
from pathlib import Path
import tempfile

from summarize import check, summarize

SIDES = {"before": "开工", "after": "改后"}
STEPS = {"navigation": "首屏", "visit": "首访全程", "search": "检索", "detail": "详情", "close": "关闭详情",
         "runs": "运行记录", "expand": "展开记录", "policy": "策略", "stock": "返回库存", "sequence": "连续操作"}
PHASES = {"cold": "", "first": "首次", "warm": "后续"}


def markdown(*line):
    return "| " + " | ".join(str(v) for v in line) + " |"


def read(folder):
    rows = [json.loads(line) for line in (folder / "raw.jsonl").read_text().splitlines()]
    result = {}
    with tempfile.TemporaryDirectory() as directory:
        out = Path(directory)
        summarize(rows, out)
        for name in ("visits", "requests", "latency"):
            file = name + ".csv"
            check((folder / file).read_bytes() == (out / file).read_bytes(), "stale browser table " + file)
            with (out / file).open(encoding="utf-8-sig", newline="") as f:
                result[name] = list(csv.DictReader(f))
    return result["latency"], result["visits"]


def display(row, side):
    count = int(row["count_" + side])
    if not count:
        return "0，未完成"
    return f'{count}，' + " / ".join(f"{float(row[f'p{x}_ms_{side}']):,.1f}" for x in (50, 95, 99))


def render(folder):
    latency, visits = read(folder)
    yield "# Chrome 与本地控制台联合实测"
    yield ""
    yield ("使用新进程与新浏览器配置，在库存和历史各有 N 条的情况下，进入库存，检索、查看和关闭详情，"
           "打开和展开运行记录，查看策略，再返回库存。每次访问的顺序、请求、成功与超时见"
           "[原始记录](raw.jsonl)、[逐访客表](visits.csv)和[请求表](requests.csv)。")
    yield ""
    yield ("下表按真实页面控件满足内容与可用性条件的时点计时，单位为毫秒。首访全程从导航开始到第一次返回库存。"
           "连续操作从本次开始输入算起。同一次访问内的后续操作不独立。P95 和 P99 在本次数量下均为样本最大值。"
           "第二次动画帧另见[两种时钟表](latency.csv)。任何一侧缺样本时只列已完成时延，省略倍率。")
    for details in (False, True):
        yield ""
        yield "## 分步耗时" if details else "## 首访及连续操作"
        yield ""
        yield markdown("N", "操作", "计划每侧", "开工次数，P50 / P95 / P99",
                       "改后次数，P50 / P95 / P99", "P50 倍率")
        yield "|---:|---|---:|---:|---:|---:|"
        for m in latency:
            key = m["action"]
            if m["clock"] != "ready_us" or details == (key in ("navigation", "visit", "sequence")):
                continue
            ratio = m.get("p50_speedup")
            yield markdown(f"{int(m['n']):,}", PHASES[m["phase"]] + STEPS[key], m["expected_per_side"],
                           *(display(m, side) for side in SIDES), f"{float(ratio):.3f}×" if ratio else "—")
    yield ""
    yield "## 每次访问的资源与未完成步骤"
    yield ""
    yield ("按实际执行顺序逐人列示。CPU 和分配覆盖访问、浏览器启动与关闭。内存为进程历史高水位，"
           "Go 一侧包含建数，浏览器子进程一侧不能解释为所有进程同时占用的总和。MB 按百万字节。"
           "本地 API 次数和正文统计服务端观测到的请求，含独立轮询，取消数是其中的子集。"
           "中断行不与完整访问计算资源倍率。所有远端调用计数均核实为零。")
    yield ""
    yield markdown("N", "轮", "版本", "完成序列数", "结果或超时步骤与等待 ms", "API 次数 / 取消 / 正文 B",
                   "Go / 子进程 CPU ms", "Go 分配 MB", "Go GC", "Go / 子进程 RSS MB")
    yield "|---:|---:|---|---:|---|---:|---:|---:|---:|---:|"
    for r in visits:
        status = "完成" if r["outcome"] == "ok" else STEPS[r["failed_action"]] + "超时 " + r["failed_ms"]
        def pair(suffix):
            return " / ".join(f'{int(r[proc + suffix]) / 1e6:,.1f}' for proc in ("go", "children"))
        yield markdown(f"{int(r['n']):,}", r["turn"], SIDES[r["side"]], r["completed_cycles"], status,
                       " / ".join(r[k] for k in ("server_api_requests", "canceled_requests", "server_api_B")),
                       pair("_cpu_ns"), f"{int(r['go_alloc_bytes']) / 1e6:,.2f}", r["go_gc"], pair("_maxrss_bytes"))
    yield ""
    yield "测试步骤、正文计数和时限见[复现说明](../../probes/browser-http/README.md)。"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("folder", type=Path)
    print("\n".join(render(parser.parse_args().folder)))
