#!/usr/bin/env python3
"""Recompute workflow order and single-pair sensitivity without resampling trials."""
import argparse
from fractions import Fraction
from pathlib import Path

import acceptance
import report


def ratios(rows):
    sides = [[row for row in rows if row['variant'] == side] for side in ('before', 'after')]
    before, after = [sorted(ns for row in side for ns in row['ns']) for side in sides]
    report.check(len(before) == len(after) > 0, 'unequal sample counts')
    i = (95 * len(before) + 99) // 100 - 1
    a, b = [sum(row['elapsed_ns'] for row in side) for side in sides]
    report.check(min(b, after[i]) > 0, 'nonpositive denominator')
    return Fraction(a, b), Fraction(before[i], after[i])


def by_order(rows, size):
    # Check the complete, unmodified block first. Every diagnostic below
    # retains both sides and all measurements of each selected pair.
    goal = acceptance.workflow(rows, size)
    ab = ratios([row for row in rows if row['round'] % 2])
    ba = ratios([row for row in rows if not row['round'] % 2])
    leave = [ratios([r for r in rows if r['round'] != turn]) for turn in range(1, 11)]
    metrics = []
    for index, key in enumerate(('throughput_ratio', 'p95_ratio')):
        values = [pair[index] for pair in leave]
        metrics.append((goal[key], ab[index], ba[index], min(values), max(values)))
    return metrics


def display(x):
    return acceptance.ratio(x.numerator, x.denominator)


def remaining(goal):
    # Keep the full-loop elapsed times distinct from the measured sample
    # quantiles. The same number of requests is completed on either side.
    before, after = goal['before'], goal['after']
    n = before['samples']
    report.check(n == after['samples'] and n > 0, 'sample count mismatch')
    for key, unit in (('elapsed_ns', n), ('p95_ns', 1)):
        old, new = before[key], after[key]
        report.check(min(old, new) > 0, 'positive timings required')
        observed = Fraction(new, unit * 1_000_000)
        target = Fraction(old, unit * 100 * 1_000_000)
        missing_percent = max(Fraction(), 100 * (observed - target) / observed)
        yield observed, target, missing_percent


def gaps(rows, sizes):
    yield '## 距预先约定的 100 倍还有多远'
    yield ''
    yield '吞吐对应的单轮时间取每侧全部计时循环总时长除以 100 轮，含测量循环开销。P95 列使用原始时延的第 95 个次序统计量。'
    yield '下表分别把开工版两项时间除以 100，得到各自的时间预算。还需缩短的百分比以改后实测为分母。'
    yield '两个百分比不能相加，时间预算也不能当作对后续实现的预测。'
    yield ''
    yield '| 每类条数 | 当前每轮 ms | 吞吐要求每轮最多 ms | 还需缩短 | 当前 P95 ms | P95 要求最多 ms | 还需缩短 |'
    yield '|---:|---:|---:|---:|---:|---:|---:|'
    for size in sizes:
        goal = acceptance.workflow([row for row in rows if row['size'] == size], size)
        fields = [f'{size:,}']
        for observed, target, missing in remaining(goal):
            fields.extend((display(observed), display(target), display(missing)+'%'))
        yield '| ' + ' | '.join(fields) + ' |'


def table(rows, sizes):
    yield '# 主流程对运行先后顺序和单对样本的敏感性'
    yield ''
    yield '每档 10 对独立进程，每个进程连续测 10 轮。以下只看七次认证 HTTP 请求合在一起的完整流程。'
    yield '吞吐倍率为改后每秒轮数除以开工版每秒轮数，P95 倍率为开工版 P95 除以改后 P95。'
    yield 'AB 为奇数轮，开工版先跑。BA 为偶数轮，改后版先跑。每个方向各 5 对、每侧 50 轮。'
    yield '逐对留出时，每次同时去掉同轮的两侧，重新计算剩余 9 对、每侧 90 轮的结果，表中列出 10 次计算的最小与最大值。'
    yield ''
    yield '| 每类条数 | 指标 | 全部 | AB | BA | 逐对留出最小值 | 逐对留出最大值 |'
    yield '|---:|---|---:|---:|---:|---:|---:|'
    for size in sizes:
        scenarios = by_order([row for row in rows if row['size'] == size], size)
        for name, (overall, *diagnostics) in zip(('吞吐', 'P95'), scenarios):
            fields = [f'{size:,}', name, overall, *map(display, diagnostics)]
            yield '| ' + ' | '.join(fields) + ' |'
    yield ''
    yield '按计时循环墙钟总和计算吞吐，从各侧所有入选样本的整数纳秒取最近秩 P95。倍率截断到六位小数。'
    yield '各列都来自同一份原始数据。先后次序与主机负载、文件缓存及运行时间交织，差异不能直接解释为顺序的因果影响。'
    yield '逐对留出范围用于检查单轮影响，不是置信区间。正式结论只使用全部样本，不删除慢轮，也不把两种顺序的倍率取平均。'
    yield ''
    yield from gaps(rows, sizes)


def analyze(source, sizes):
    plan = {name: task for name, task in report.PLAN.items()
            if task[0] == 'flow' and task[3] in sizes}
    rows = report.read_rows(source, plan=plan)
    return '\n'.join(table(rows, sizes)) + '\n'


if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('source', type=Path)
    scales = [100, 1000, 10000, 100000]
    p.add_argument('--sizes', type=int, choices=scales, nargs='+', default=scales)
    args = p.parse_args()
    try:
        print(analyze(args.source, sorted(set(args.sizes))), end='')
    except (ValueError, OSError) as e:
        p.error(str(e))
