"""Offline checks and deterministic tables for the projection-cache experiment."""
import argparse
import csv
import hashlib
import io
import json
import math
import re
from pathlib import Path
from statistics import mean

ROOT = Path(__file__).resolve().parent
SAMPLES = {100: 120, 1000: 80, 10000: 40}
SNAPS = ("before", "after_first", "warm", "after_hot", "retained", "released")
COUNTERS = {"UserNS", "SystemNS", "AllocBytes", "Mallocs", "MaxRSS", "GC"}
FIELDS = COUNTERS | {"HeapBytes", "HeapObjects", "ScanBytes"}
MEASUREMENTS = ("run1/raw.jsonl", "run1/compare.txt", "run1/checks.txt")
INPUTS = ("candidate.patch", "tests.patch", "probe.gotxt", "trial.py") + MEASUREMENTS
TESTS = {
    "TestProjectionVersionMatchesOriginal", "TestProjectionVersionRejectsNoncanonicalTimes",
    "TestProjectionVersionLayout", "TestPublicInventoryListInvalidationAndFallback",
    "TestPublicInventoryListConcurrentPublication", "TestPublicInventoryListSearchAndPageParity",
    "TestPublicInventoryListOrderedWindow", "TestPublicInventoryListOwnsMixedSizeRows",
    "TestPublicInventoryListReadLimitAndRecovery", "TestPublicInventoryListKeepsCountsOrderAndDetails",
    "TestPublicInventoryListRejectsDamagedCachedRecord",
}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def order(pair):
    return "AB" if pair % 2 else "BA"


def percentile(values, p):
    require(values and 1 <= p <= 100, "invalid percentile input")
    return sorted(values)[(len(values) * p + 99) // 100 - 1]


def positive(x):
    return type(x) is int and x > 0


def distinct_keys(pairs):
    obj = dict(pairs)
    require(len(obj) == len(pairs), "duplicate JSON field")
    return obj


def read_rows(raw):
    rows = [json.loads(line, object_pairs_hook=distinct_keys) for line in raw.splitlines()]
    plan = [(n, pair, side) for n in SAMPLES for pair in (1, 2) for side in order(pair)]
    require(len(rows) == len(plan), "incomplete or duplicated process set")
    last_end = 0
    versions = {}
    for row, (n, pair, side) in zip(rows, plan):
        label = f"{n} / {pair} / {side}"
        require(positive(row["n"]) and positive(row["pair"]) and
                (row["n"], row["pair"], row["side"]) == (n, pair, side), "unexpected order " + label)
        require(positive(row["rounds"]) and row["rounds"] == SAMPLES[n], "invalid rounds " + label)
        require(positive(row["slot_bytes"]) and row["slot_bytes"] == {"A": 88, "B": 64}[side],
                "unexpected cachedRecord size " + label)
        sha = row["sha"]
        require(re.fullmatch("[0-9a-f]{64}", sha) and versions.setdefault(side, sha) == sha,
                "inconsistent binary " + label)
        require(positive(row["begin"]) and positive(row["end"]) and last_end <= row["begin"] < row["end"],
                "overlapping or invalid process times " + label)
        last_end = row["end"]
        require(positive(row["cold_ns"]), "invalid first read " + label)
        for key in ("home_ns", "filtered_ns"):
            ns = row[key]
            require(isinstance(ns, list) and len(ns) == SAMPLES[n] and all(map(positive, ns)),
                    "invalid hot sample set " + label)
        elapsed = row["cold_ns"] + sum(row["home_ns"]) + sum(row["filtered_ns"])
        require(elapsed <= row["end"] - row["begin"], "samples longer than process " + label)
        for tag in SNAPS:
            snap = row[tag]
            require(set(snap) == FIELDS and all(type(x) is int and x >= 0 for x in snap.values()),
                    "invalid resource snapshot " + label)
        for start, stop in zip(SNAPS, SNAPS[1:]):
            require(all(row[stop][k] >= row[start][k] for k in COUNTERS), "counter reversal " + label)
            if stop in ("warm", "retained", "released"):
                require(row[stop]["GC"] > row[start]["GC"], "missing explicit GC " + label)
    require(versions["A"] != versions["B"], "same binary on both sides")
    return rows


def read_micro(raw):
    lines = raw.splitlines()
    plan = [(i, side) for i in range(1, 5) for side in order(i)]
    require(len(lines) == 7 * len(plan), "expected four complete microbenchmark pairs")
    results = []
    machine = None
    for pos, (turn, side) in enumerate(plan):
        tag, os_name, arch, pkg, cpu, data, status = lines[pos * 7:pos * 7 + 7]
        require(tag == f"round {turn} {side}" and os_name == "goos: darwin" and
                arch.startswith("goarch: ") and pkg == "pkg: tosub2-go-port/internal/inventory" and
                cpu.startswith("cpu: ") and status == "PASS", "invalid microbenchmark block")
        if machine is None:
            machine = (arch, cpu)
        require(machine == (arch, cpu), "mixed benchmark architecture or processor")
        match = re.fullmatch(r"BenchmarkProjectionVersionComparison-4\s+([0-9]+)\s+([0-9.]+) ns/op"
                             r"\s+([0-9]+) B/op\s+([0-9]+) allocs/op", data)
        require(match, "invalid benchmark line")
        iters, ns, alloc, objects = match.groups()
        require(int(iters) and math.isfinite(float(ns)) and float(ns) > 0, "invalid microbenchmark duration")
        results.append((turn, side, int(iters), float(ns), int(alloc), int(objects)))
    return results


def read_checks(raw):
    names = re.findall(r"^--- PASS: (Test\w+) \([0-9.]+s\)$", raw, re.M)
    require(len(names) == len(set(names)) and TESTS.issubset(names), "unit or race checks missing")
    require(not re.search(r"FAIL|WARNING: DATA RACE|--- SKIP:", raw) and
            re.search(r"^PASS\nok\s+tosub2-go-port/internal/inventory\s+[0-9.]+s\s*\Z", raw, re.M),
            "unverified test result")
    return names


def readings(rows, key):
    if key == "cold":
        return [r["cold_ns"] for r in rows]
    return [x for r in rows for x in r[key + "_ns"]]


def counters(rows, hot):
    start, end = ("warm", "after_hot") if hot else ("before", "after_first")
    count = sum(r["rounds"] * 2 if hot else 1 for r in rows)

    def delta(field):
        return sum(r[end][field] - r[start][field] for r in rows)

    return dict(count=count, cpu_ms=(delta("UserNS") + delta("SystemNS")) / count / 1e6,
                user_ms=delta("UserNS") / count / 1e6, system_ms=delta("SystemNS") / count / 1e6,
                bytes=delta("AllocBytes") / count, objects=delta("Mallocs") / count, gc=delta("GC"))


def memory(rows):
    def average(tag, key):
        return mean(r[tag][key] for r in rows)

    live, free = (average(t, "HeapBytes") for t in ("retained", "released"))
    scan = average("retained", "ScanBytes")
    return dict(slot=rows[0]["slot_bytes"], warm_heap=average("warm", "HeapBytes"),
                live_heap=live, released_heap=free, cache_delta=live - free,
                live_objects=average("retained", "HeapObjects"), scan=scan,
                scan_delta=scan - average("released", "ScanBytes"),
                peak_rss=max(r["released"]["MaxRSS"] for r in rows))


def process_table(rows):
    records = []
    for row in rows:
        result = {k: row[k] for k in ("n", "pair", "side", "rounds", "cold_ns")}
        for phase in ("home", "filtered"):
            values = readings([row], phase)
            result[phase + "_mean_ns"] = mean(values)
            for p in (50, 95, 99):
                result[f"{phase}_p{p}_ns"] = percentile(values, p)
        for hot, prefix in ((False, "cold_"), (True, "hot_")):
            result.update({prefix + k: v for k, v in counters([row], hot).items()})
        result.update(memory([row]))
        records.append(result)
    text = io.StringIO()
    writer = csv.DictWriter(text, fieldnames=list(records[0]), lineterminator="\n")
    writer.writeheader()
    writer.writerows(records)
    return text.getvalue()


def table(lines, headers, rows):
    lines.append("| " + " | ".join(headers) + " |")
    lines.append("|" + "---|" * len(headers))
    for row in rows:
        require(len(row) == len(headers), "wrong number of columns")
        lines.append("| " + " | ".join(map(str, row)) + " |")
    lines.append("")


def summary(rows, micro, tests):
    groups = [(n, side, [r for r in rows if r["n"] == n and r["side"] == side])
              for n in SAMPLES for side in "AB"]
    lines = ["# 库存缓存版本键的配对结果", "",
             "A 为第 21 版，B 为紧凑键。每档两对独立进程，先 AB 再 BA。"
             "下表合并同规模同侧的原始样本。[逐进程数据](processes.csv)保留每对的分位数和资源计数。",
             "", "## 请求延迟", "",
             "单位为毫秒，均值与最近秩分位数分别计算。首读每侧只有两次，P50 为较小值，P95 和 P99 均为较大值。"
             "一万条的每种热读只有 80 次，P99 也为最大值。", ""]
    body = []
    for n, side, batch in groups:
        for key, phase in (("cold", "首读"), ("home", "热首页"), ("filtered", "热筛选")):
            ns = readings(batch, key)
            measures = (mean(ns), *(percentile(ns, p) for p in (50, 95, 99)))
            body.append((f"{n:,}", side, phase, len(ns), *(f"{x/1e6:.6f}" for x in measures)))
    table(lines, ("库存", "侧", "请求", "次数", "均值", "P50", "P95", "P99"), body)

    lines.extend(["## 各对的热首页", "", "变化按 B 除以 A 再减一计算。正值表示耗时增加。", ""])
    body = []
    for n in SAMPLES:
        for pair in (1, 2):
            batch = [r for r in rows if r["n"] == n and r["pair"] == pair]
            times = {r["side"]: r["home_ns"] for r in batch}
            a, b = (mean(times[s]) for s in "AB")
            pa, pb = (percentile(times[s], 50) for s in "AB")
            body.append((f"{n:,}", order(pair), f"{a/1e6:.6f}", f"{b/1e6:.6f}", f"{b/a-1:+.2%}",
                         f"{pa/1e6:.6f}", f"{pb/1e6:.6f}"))
    table(lines, ("库存", "顺序", "A 均值 ms", "B 均值 ms", "均值变化", "A P50 ms", "B P50 ms"), body)

    lines.extend(["## CPU 与累计分配", "",
                  "热读合并首页与筛选。CPU 为每次读取的进程用户态和内核态时间之和。"
                  "分配字节和对象按每次读取计，GC 为两进程计时段内合计次数。", ""])
    body = []
    for n, side, batch in groups:
        for hot in (False, True):
            c = counters(batch, hot)
            body.append((f"{n:,}", side, "热读" if hot else "首读", c["count"],
                         *(f"{c[k]:.6f}" for k in ("cpu_ms", "user_ms", "system_ms")),
                         f'{c["bytes"]:,.2f}', f'{c["objects"]:,.2f}', c["gc"]))
    table(lines, ("库存", "侧", "阶段", "次数", "CPU ms", "用户 ms", "内核 ms", "分配 B", "对象", "GC"), body)

    lines.extend(["## 内存", "",
                  "单位为字节。每侧两进程取算术平均，峰值 RSS 取两进程较高值。"
                  "活堆和可扫描堆在热读结束并显式 GC 后采样，清空后再次显式 GC，堆差为清空前减清空后。", ""])
    body = []
    for n, side, batch in groups:
        m = memory(batch)
        body.append((f"{n:,}", side, *(f"{m[k]:,}" for k in
                     ("slot", "live_heap", "released_heap", "cache_delta", "scan", "scan_delta", "peak_rss"))))
    table(lines, ("库存", "侧", "缓存项", "活堆", "清空后活堆", "活堆差", "可扫描堆", "可扫描堆差", "峰值 RSS"), body)

    lines.extend(["## 仅比较文件版本", "",
                  "每侧四次独立的 Go 微基准，各次以其输出的 ns/op 为一个样本，等权计算。"
                  "分位描述四次测量均值的分布，不能表示单次比较或请求的尾延迟。", ""])
    body = []
    for side in "AB":
        items = [r for r in micro if r[1] == side]
        ns = [x[3] for x in items]
        body.append((side, *(f"{x:.3f}" for x in ns), f"{mean(ns):.5f}",
                     *(f"{percentile(ns, p):.3f}" for p in (50, 95, 99)),
                     max(x[4] for x in items), max(x[5] for x in items)))
    table(lines, ("侧", "第 1 次", "第 2 次", "第 3 次", "第 4 次", "均值", "P50", "P95", "P99",
                  "最大 B/op", "最大分配次数/op"), body)
    lines.extend([f"候选侧 [竞态检测记录](run1/checks.txt) 中 {len(tests)} 个定向测试通过。"
                  "原始数据见 [12 个进程的记录](run1/raw.jsonl) 和 [微基准输出](run1/compare.txt)。", ""])
    return "\n".join(lines)


def build(directory):
    rows = read_rows((directory / "raw.jsonl").read_text(encoding="utf-8"))
    micro = read_micro((directory / "compare.txt").read_text(encoding="utf-8"))
    tests = read_checks((directory / "checks.txt").read_text(encoding="utf-8"))
    return {"summary.md": summary(rows, micro, tests), "processes.csv": process_table(rows)}


def check_inputs(root):
    manifest = "".join(f"{hashlib.sha256((root / p).read_bytes()).hexdigest()}  {p}\n" for p in INPUTS)
    require(manifest.encode() == (root / "SHA256SUMS").read_bytes(), "archive inputs differ from manifest")


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    mode = cli.add_mutually_exclusive_group(required=True)
    mode.add_argument("--check", action="store_true", help="verify archive checksums and regenerate tables in memory")
    mode.add_argument("--out", type=Path, help="write tables to a fresh directory")
    cli.add_argument("--data", type=Path, help="a new run with the same three scales and two pairs")
    args = cli.parse_args()
    if args.check and args.data:
        cli.error("--check is for the bundled data only")
    if args.data is None:
        check_inputs(ROOT)
    results = build(args.data or ROOT / "run1")
    if args.check:
        for name, text in results.items():
            require((ROOT / name).read_bytes() == text.encode("utf-8"), name + " differs")
        print("Verified 7 inputs, 12 processes, 8 comparison runs and 2 tables.")
    else:
        args.out.mkdir(parents=True, exist_ok=False)
        (args.out / "run1").mkdir()
        for path in MEASUREMENTS:
            original = (args.data or ROOT / "run1") / Path(path).name
            (args.out / path).write_bytes(original.read_bytes())
        for name, text in results.items():
            (args.out / name).write_bytes(text.encode("utf-8"))


if __name__ == "__main__":
    main()
