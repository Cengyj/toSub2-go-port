"""Validate and summarize raw visits in order, without imputing canceled work."""
import argparse
from collections import Counter
import json
from pathlib import Path
import re

SIDES = {"base": "A", "directory": "B"}
ORDERS = ("A", "B", "AB", "BA", "ABBA", "BAAB", "ABBABAAB")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def counter(record, key):
    value = record.get(key)
    require(type(value) is int and value >= 0, "invalid counter " + key)
    return value


def io_counts(event):
    for key in ("rss", "footprint", "disk_read", "disk_write"):
        counter(event, key)
    return event["disk_read"], event["disk_write"]


def check_walk(row):
    """A release is a closed descriptor, not a published group or a successful request."""
    previous = None
    blocks, releases = [], []
    for event in row["walk"]:
        io_counts(event)
        files = counter(event, "files")
        logical = counter(event, "logical_bytes")
        elapsed = counter(event, "elapsed_ns")
        phase = event["phase"]
        require(files <= row["size"], "too many files")
        if phase == "begin":
            require(previous is None and files == 0 and logical == 0, "unexpected begin")
            previous = event
            continue
        require(previous is not None, "walk missing begin")
        count = files - previous["files"]
        size = logical - previous["logical_bytes"]
        require(elapsed >= previous["elapsed_ns"] and (count == size == 0 or 0 < count <= size),
                "walk time, file or byte count reversed")
        if phase == "progress":
            require(count == 4096, "missing or repeated progress")
            blocks.append(elapsed - previous["elapsed_ns"])
            previous = event
        else:
            require(phase == "release" and count < 4096, "unexpected event or missing progress")
            releases.append(event)
            previous = None
    require(previous is None, "unterminated walk")
    if row["outcome"] == "ok":
        require(len(releases) == 1 and releases[0]["files"] == row["size"], "incomplete successful walk")
    return {"files": sum(e["files"] for e in releases), "logical": sum(e["logical_bytes"] for e in releases),
            "elapsed": sum(e["elapsed_ns"] for e in releases), "max_block": max(blocks, default=None)}


def checked(row):
    require(row["variant"] in SIDES and counter(row, "turn") > 0, "invalid version or turn")
    require(counter(row, "size") in (100, 1000, 10000, 100000), "unexpected fixture size")
    require(re.fullmatch("[a-f0-9]{64}", row["binary"]), "invalid executable digest")
    require(isinstance(row["walk"], list) and isinstance(row["points"], dict), "missing instrument data")
    points = row["points"]
    if row["outcome"] == "navigation_timeout":
        require(not row["walk"] and set(points) == {"navigation_begin"} and "history_ns" not in row,
                "history evidence on a pre-history timeout")
        io_counts(points["navigation_begin"])
        return {}
    require(row["outcome"] in ("ok", "history_timeout"), "unknown outcome")
    keys = ("navigation_begin", "navigation_end", "history_begin", "history_end")
    require(set(points) == set(keys), "missing start/end counters")
    counters = [io_counts(points[key]) for key in keys]
    require(all(list(values) == sorted(values) for values in zip(*counters)), "I/O counter decreased")
    for field in ("alloc_bytes", "allocs", "body_bytes", "gc", "history_ns", "maxrss", "stock_ns", "system_ns", "user_ns"):
        counter(row, field)
    require(row["history_ns"] > 0 and row["stock_ns"] > 0, "missing elapsed time")
    require((row["body_bytes"] > 0) == (row["outcome"] == "ok"), "unexpected response byte count")
    metrics = check_walk(row)
    metrics.update(disk_read=counters[3][0] - counters[2][0], disk_write=counters[3][1] - counters[2][1])
    return metrics


def validate(rows, order=None, size=None, single=False):
    require(rows, "empty input")
    if single:
        require(len(rows) == 1, "--single needs one row or one selected --turn")
    else:
        require([r["turn"] for r in rows] == list(range(1, len(rows) + 1)), "turn sequence mismatch")
    size = size or rows[0]["size"]
    details = []
    hashes = {}
    successful = set()
    for row in rows:
        metrics = checked(row)
        require(row["size"] == size, "unexpected size or mixed sizes")
        digest = hashes.setdefault(row["variant"], row["binary"])
        require(digest == row["binary"], "binary changed within a variant")
        if row["outcome"] == "ok":
            successful.add((metrics["logical"], row["body_bytes"]))
        details.append(metrics)
    require(len(successful) <= 1, "logical or response bytes differ across completed visits")
    require(len(set(hashes.values())) == len(hashes), "identical control and candidate binaries")
    actual = "".join(SIDES[r["variant"]] for r in rows)
    require(actual in ORDERS and (order is None or actual == order), "wrong sequence: " + actual)
    return details


def render(rows, details):
    lines = [
        "| 轮次 | 版本 | 规模 | 结果 | 库存 ms | 历史 ms | 已核验文件 | 逻辑 MB | 磁盘读 MB | 磁盘写 MB | 打开阶段 ms | 每文件 μs | 最慢 4096 条 ms | CPU ms | 分配 MB | GC | 进程峰值 RSS MB |",
        "| ---: | --- | ---: | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
    ]
    for r, m in zip(rows, details):
        cells = [r["turn"], r["variant"], r["size"], r["outcome"]]
        if not m:
            cells.extend(["—"] * 13)
        else:
            files = m["files"]
            cells.extend([
                f"{r['stock_ns']/1e6:.3f}", f"{r['history_ns']/1e6:.3f}", files,
                f"{m['logical']/1e6:.4f}", f"{m['disk_read']/1e6:.4f}", f"{m['disk_write']/1e6:.4f}",
                f"{m['elapsed']/1e6:.3f}" if files else "—",
                f"{m['elapsed']/files/1e3:.2f}" if files else "—",
                f"{m['max_block']/1e6:.3f}" if m["max_block"] is not None else "—",
                f"{(r['user_ns']+r['system_ns'])/1e6:.3f}", f"{r['alloc_bytes']/1e6:.4f}",
                r["gc"], f"{r['maxrss']/1e6:.3f}",
            ])
        lines.append("| " + " | ".join(map(str, cells)) + " |")
    lines.append("")
    for side in SIDES:
        counts = Counter(r["outcome"] for r in rows if r["variant"] == side)
        if counts:
            lines.append(f"- {side} 共 {sum(counts.values())} 次，完成 {counts['ok']} 次，"
                         f"历史超时 {counts['history_timeout']} 次，前置查询超时 {counts['navigation_timeout']} 次。")
    lines.append("\n超时行只表示中止前的观测。每文件耗时包含打开阶段的其他工作。单样本和少量轮次不估算提速倍数或尾部分位数。")
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("source", type=Path)
    parser.add_argument("--order", choices=ORDERS, help="require this complete sequence")
    parser.add_argument("--size", type=int, choices=(100, 1000, 10000, 100000))
    parser.add_argument("--single", action="store_true", help="check one record, preserving its original turn")
    parser.add_argument("--turn", type=int, help="select this turn, only with --single")
    args = parser.parse_args()
    if args.turn is not None and not args.single:
        parser.error("--turn requires --single")
    try:
        rows = [json.loads(line) for line in args.source.read_text().splitlines()]
        if args.turn is not None:
            rows = [r for r in rows if r["turn"] == args.turn]
        metrics = validate(rows, args.order, args.size, args.single)
    except (ValueError, KeyError, TypeError, AttributeError) as exc:
        parser.error(str(exc))
    print(render(rows, metrics))


if __name__ == "__main__":
    main()
