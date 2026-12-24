#!/usr/bin/env python3
"""Check and rebuild the archived Darwin steady-read experiments, without invoking Go."""
import argparse
from contextlib import redirect_stdout
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import sys
import tempfile
from typing import NamedTuple
import zlib

import held
import steady_report
from steady_report import check

HERE = Path(__file__).resolve().parent
PROBES = HERE.parents[1] / "probes"
PILOT = "base b16 b32 stack idle3 stamps sum page stamps+sum+page".split()
LARGE = "base s32 s48 s56 stack sum+page stack+sum+page".split()
SMALL = "base s16 s24 s28 s24+sum+page".split()
PROFILES = {100: 1200, 1000: 1000, 10000: 150}
PROFILE_FILES = ("counts.json", "alloc_space-flat.txt", "alloc_space-cum.txt",
                 "alloc_objects-flat.txt", "alloc_objects-cum.txt")
TABLES = ("summary.md", "paired.csv", "trials.csv")


class Batch(NamedTuple):
    name: str
    size: int
    cycles: int
    rounds: int
    variants: list

    def paths(self, primary, followup):
        if self.name == "pilot":
            return primary / "pilot", primary / "early"
        root = followup if self.name.startswith("small-") else primary
        return root / f"sweep{self.size}", root / f"report{self.size}"

    def process_names(self):
        for turn in range(1, self.rounds + 1):
            tags = self.variants if turn % 2 else self.variants[::-1]
            for pos, tag in enumerate(tags, 1):
                yield f"{turn:02}-{pos:02}-{tag}.jsonl"

    def report(self, src, out, soak):
        config = argparse.Namespace(source=src, out=out, reference="base", blocks=2, **self._asdict())
        return steady_report.run(config, soak)


def batches(followup):
    yield Batch("pilot", 1000, 400, 2, PILOT)
    for size, cycles in ((1000, 600), (100, 1600), (10000, 100)):
        yield Batch(f"sweep-{size}", size, cycles, 4, LARGE)
    if followup:
        for size, cycles in ((1000, 330), (100, 800), (10000, 65)):
            yield Batch(f"small-{size}", size, cycles, 4, SMALL)


def files(root):
    return {p.relative_to(root).as_posix(): p for p in root.rglob("*") if p.is_file()}


def compress(src, dest):
    raw = src.read_bytes()
    with dest.open("xb") as sink, gzip.GzipFile(filename="", mode="wb", fileobj=sink, mtime=0) as stream:
        stream.write(raw)
    check(gzip.decompress(dest.read_bytes()) == raw, f"compression changed {src.name}")


def collect(primary, followup, plan, root):
    # Refuse a partial capture even if it happens to have all the expected names.
    raw = root / "raw"
    raw.mkdir()
    originals = {}
    for group in plan:
        src, report = group.paths(primary, followup)
        names = set(group.process_names())
        check({p.name for p in src.iterdir()} == names, f"{group.name}: incomplete or unexpected inputs")
        (raw / group.name).mkdir()
        for name in sorted(names):
            compress(src / name, raw / group.name / (name + ".gz"))
        for name in TABLES:
            originals[group.name + "/" + name] = report / name
    for stem, src in (("held", primary), ("held-small", followup)):
        compress(src / "held.jsonl", raw / (stem + ".jsonl.gz"))
        originals[stem + ".md"] = src / "held.md"
    for size in PROFILES:
        folder = f"baseline-{size}"
        dest = root / "profiles" / folder
        dest.mkdir(parents=True)
        for name in PROFILE_FILES:
            shutil.copyfile(primary / folder / name, dest / name)
    return originals


def manifest(root, plan):
    inventory = {}
    for name in ("raw", "profiles"):
        inventory.update({name + "/" + k: v for k, v in files(root / name).items()})
    expected = {"raw/held.jsonl.gz", "raw/held-small.jsonl.gz"}
    expected.update(f"raw/{g.name}/{name}.gz" for g in plan for name in g.process_names())
    expected.update(f"profiles/baseline-{size}/{name}" for size in PROFILES for name in PROFILE_FILES)
    check(inventory.keys() == expected, "missing or unexpected raw files or profiles")
    lines = []
    for name, path in sorted(inventory.items()):
        raw = path.read_bytes()
        if name.endswith(".gz"):
            check(raw[:8] == b"\x1f\x8b\x08\x00\x00\x00\x00\x00", f"{name}: noncanonical gzip header")
        lines.append(hashlib.sha256(raw).hexdigest() + "  " + name + "\n")
    return "".join(lines).encode("ascii")


def profile_table(root, soak):
    lines = ["# 稳态分配来源", "",
             "每档独立采样。累计分配和 CPU 来自运行时计数。末列来自各自的分配字节采样，按函数自身的占比列出。",
             "采样和强制回收会影响这些数据，不能用它们代替各轮对照。", "",
             "| 条目数 | 组数 | 分配 B/组 | 次数/组 | CPU ms/组 | GC 次数 | WalkVersions 自身占比 |",
             "|---:|---:|---:|---:|---:|---:|---:|"]
    for size, cycles in PROFILES.items():
        prefix = f"../profiles/baseline-{size}"
        folder = root / "profiles" / f"baseline-{size}"
        r = json.loads((folder / "counts.json").read_bytes(), object_pairs_hook=soak.unique)
        check(re.fullmatch("[a-f0-9]{64}", r["binary_sha256"]) and
              all(soak.integer(r[k]) for k in (*soak.DELTA, "items", "groups", "bytes_per_sample")) and
              (r["items"], r["groups"], r["bytes_per_sample"]) == (size, 2 * cycles, 131072) and
              "stage" not in r, f"{size}: invalid profile dimensions or counters")
        for name in PROFILE_FILES[1:]:
            text = (folder / name).read_text(encoding="utf-8")
            check(text.startswith("File: profile.test\nType: " + name.split("-")[0] + "\n") and
                  "flat%" in text and "cum%" in text, f"{size}: invalid pprof table {name}")
            if name == "alloc_space-flat.txt":
                ratios = [line.split()[1] for line in text.splitlines()
                          if line.endswith("tosub2-go-port/internal/privatefile.WalkVersions")]
        check(len(ratios) == 1 and re.fullmatch(r"\d+(?:\.\d+)?%", ratios[0]), f"{size}: missing walk sample")
        groups = r["groups"]
        cpu = (r["user_ns"] + r["system_ns"]) / groups / 1e6
        lines.append(f"| [{size:,}]({prefix}/counts.json) | {groups:,} | {r['alloc_bytes']/groups:,.2f} | "
                     f"{r['allocs']/groups:,.2f} | {cpu:,.3f} | {r['gc']} | [{ratios[0]}]({prefix}/alloc_space-flat.txt) |")
    return lines


def rebuild(root, dest, plan, soak):
    dest.mkdir()
    overview = ["# 稳态并发读取实测", "",
                "每组含四个调用者、五次本地服务读取。各批只与同批的 base 比较。P50、P95、P99 合并原始样本后取最近秩。",
                "CPU 是用户态和内核态之和。末块 RSS 与物理占用分别取各轮末块采样的平均值，二者有重叠。", "",
                "[分配采样](profiles.md) · [常规栈试验](held.md) · [小栈试验](held-small.md)", ""]
    for group in plan:
        name = group.name
        summary = group.report(root / "raw" / name, dest / name, soak)
        label = "初筛" if name == "pilot" else ("小栈复测" if name.startswith("small-") else "常规复测")
        overview.extend([f"## {label}，{group.size:,} 条", "",
                         f"各方案 {group.rounds} 轮，共 {2*group.rounds*group.cycles:,} 组。"
                         f"[分配与回收]({name}/summary.md) · [逐轮原值]({name}/trials.csv) · [配对差]({name}/paired.csv)", "",
                         "| 方案 | P50 ms | P95 ms | P99 ms | CPU ms/组 | 分配 B/组 | 末块 RSS MiB | 末块物理占用 MiB |",
                         "|---|---:|---:|---:|---:|---:|---:|---:|"])
        for tag, r in summary.items():
            cells = [r[k] / 1000 for k in ("p50_us", "p95_us", "p99_us", "cpu_us")]
            cells += [r["alloc_B"], r["rss_end_B"] / 2**20, r["footprint_end_B"] / 2**20]
            overview.append(f"| `{tag}` | " + " | ".join(f"{float(v):,.3f}" for v in cells) + " |")
        overview.append("")
    for stem, variants in (("held", held.VARIANTS), ("held-small", held.SMALL)):
        with redirect_stdout(io.StringIO()) as output:
            held.summarize(root / "raw" / (stem + ".jsonl.gz"), variants)
        (dest / (stem + ".md")).write_bytes(output.getvalue().encode("utf-8"))
    (dest / "overview.md").write_bytes("\n".join(overview).encode("utf-8"))
    (dest / "profiles.md").write_bytes(("\n".join(profile_table(root, soak)) + "\n").encode("utf-8"))


def compare(actual, expected):
    check(actual.keys() == expected.keys(), "report inventory mismatch")
    for name, path in expected.items():
        check(actual[name].read_bytes() == path.read_bytes(), f"{name}: report mismatch")


def run(args, soak):
    check(not args.out or not args.out.exists(), "use a new output directory")
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        tables = work / "tables"
        if args.collect:
            check(args.out is not None, "--collect requires --out")
            plan = list(batches(args.with_followup))
            originals = collect(*args.collect, plan, work)
            (work / "SHA256SUMS").write_bytes(manifest(work, plan))
            rebuild(work, tables, plan, soak)
            copies = files(tables)
            for name in ("overview.md", "profiles.md"):
                del copies[name]  # computed by this package, absent from the source reports
            compare(copies, originals)
            shutil.copytree(work, args.out)
        else:
            root = args.root
            extra = args.with_followup or any((root / "raw").glob("small-*"))
            plan = list(batches(extra))
            check((root / "SHA256SUMS").read_bytes() == manifest(root, plan), "SHA-256 mismatch")
            rebuild(root, tables, plan, soak)
            compare(files(tables), files(root / "tables"))
            if args.out:
                shutil.copytree(tables, args.out)
        processes = sum(g.rounds * len(g.variants) for g in plan)
        groups = sum(g.rounds * len(g.variants) * 2 * g.cycles for g in plan)
        print(f"{len(plan)} batches, {processes} service processes, {groups} steady groups, "
              f"160 held processes, {len(PROFILES)} profiles, {len(files(tables))} reports verified.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--probes", type=Path, default=PROBES, help="directory containing soak_summary.py")
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--root", type=Path, default=HERE, help="directory with raw, profiles, tables and SHA256SUMS")
    modes.add_argument("--collect", nargs=2, type=Path, metavar=("PRIMARY", "FOLLOWUP"),
                       help="package two completed capture directories, including both held runs")
    parser.add_argument("--out", type=Path, help="new directory for regenerated tables or for --collect output")
    parser.add_argument("--with-followup", action="store_true", help="require all three small-stack service batches")
    options = parser.parse_args()
    sys.path.insert(0, str(options.probes.resolve()))
    import soak_summary
    os.umask(0o077)
    try:
        run(options, soak_summary)
    except (KeyError, TypeError, ValueError, OSError, OverflowError, EOFError, zlib.error) as exc:
        parser.error(str(exc))
