#!/usr/bin/env python3
"""Check or archive the published I/O counts, durable-write stages and fallback diagnostics."""
import argparse
from collections import Counter
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

from io_report import read

# Keys are (probe name, fixture size), values are distinct scenarios per side.
COUNTS = {
    "common": {("Write", 10): 9, ("Read", 1000): 9, ("History", 1000): 10, ("HTTP", 1000): 8},
    "more": {("Lifecycle", 3): 13, ("Policy", 1000): 4},
    "extra": {("Read", 1000): 3, ("Policy", 1000): 1},
    "poll": {("Polling", 10000): 2},
    "body": {("HistoryBody", 100000): 3, ("Recent", 100000): 2},
    "large": {("Read", 100000): 5, ("History", 100000): 6, ("HTTP", 100000): 3},
}
SECTIONS = (*COUNTS, "stages", "fallback")
SIDES = ("before", "after")
FIELDS = ("body_bytes,content_reads,file_read_calls,read_bytes,file_writes,write_bytes,"
          "file_sync,dir_sync,renames,lstat,fstat,openat,bulk_calls,bulk_entries")


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def raw_names(sections):
    for group in sections:
        suffix = "txt" if group == "fallback" else "jsonl"
        for side in SIDES:
            yield f"{group}-{side}.{suffix}"


def manifest(raw):
    return "".join(f"{hashlib.sha256(raw[name]).hexdigest()}  {name}\n" for name in sorted(raw))


def check_files(root, sections=SECTIONS, collect=False):
    require(sections and len(set(sections)) == len(sections) and set(sections) <= set(SECTIONS),
            "empty, duplicate or unknown section")
    raw = {name: (root / name).read_bytes() for name in raw_names(sections)}
    sums = root / "SHA256SUMS"
    if not collect or sums.exists():
        # A named subset may be checked independently within a larger archive.
        lines = sums.read_text(encoding="utf-8").splitlines()
        parts = [line.partition("  ") for line in lines]
        names = [name for _, _, name in parts]
        require(names == sorted(set(names)) and set(names) <= set(raw_names(SECTIONS)) and
                all(re.fullmatch("[a-f0-9]{64}", digest) for digest, _, _ in parts) and
                [line for line, name in zip(lines, names) if name in raw] == manifest(raw).splitlines(),
                "file list or SHA-256 mismatch")
    return raw


def check_conditions(row):
    case = row["case"]
    require(all(type(row[k]) is int for k in ("procs", "samples", "size")) and
            (row["platform"], row["procs"], row["samples"]) == ("darwin", 4, 1), f"{case}: unexpected collection conditions")
    require(re.fullmatch("[a-f0-9]{64}", row["binary_sha256"]), f"{case}: missing binary digest")


def check_row(row):
    case = row["case"]
    check_conditions(row)
    require(row["counter_detail"] == 2, f"{case}: unexpected counter detail")
    require(type(row["body_bytes"]) is int and row["body_bytes"] >= 0, f"{case}: invalid HTTP body length")
    groups = row["by_group"]
    total = Counter()
    for key, values in groups.items():
        where = f"{case}/{key}"
        require(all(type(n) is int and n >= 0 for n in values.values()), f"{where}: invalid count")
        x = Counter(values)
        total.update(values)
        require(x["directory_close"] + x["directory_open_errors"] == x["directory_open"] and
                x["unix_dir_open"] <= x["directory_open"] <= x["open"] + x["open_file"] + x["unix_dir_open"] and
                x["dir_sync"] <= x["directory_close"], f"{where}: directory handle counts")
        require(x["relative_close"] + x["openat_errors"] == x["openat"] and
                x["post_read_fstat"] <= x["pre_read_fstat"] == x["relative_close"] and
                x["permission_checks"] - x["permission_errors"] >= x["post_read_fstat"],
                f"{where}: relative open or permission checks")
        stats = x["pre_read_fstat"] + x["post_read_fstat"]
        require(stats <= x["fstat"] and x["raw_fstat"] - x["raw_fstat_eintr"] == stats and
                x["lstat_version"] <= x["lstat"] and not x["raw_lstat"], f"{where}: Darwin metadata counts")
        require(x["raw_read_bytes"] <= x["read_bytes"] and
                x["post_read_fstat"] <= x["raw_read"] - x["raw_read_eintr"] <= x["file_read_calls"] and
                max(x["content_reads"], x["eof"]) <= x["file_read_calls"], f"{where}: reader counts")
        # Temporary observation writes are in control_other. Only the rename
        # targets observation.json. Do not estimate its size from the directory.
        published = x["renames"]
        if key == "control_other":
            published += groups.get("observation", {}).get("renames", 0)
        elif key == "observation":
            published = 0
        require(x["file_writes"] == x["file_sync"] == published, f"{where}: publication counts")
    require(dict(total) == row["total"], f"{case}: group sum mismatch")
    require(total["file_writes"] == total["renames"] and
            not (total["file_sync_errors"] + total["dir_sync_errors"] + total["renames_errors"]),
            f"{case}: incomplete durable write")
    cleanups = total["renames"] if row["variant"] == "before" else 0
    require(total["temp_cleanup_attempts"] == total["temp_cleanup_missing"] == cleanups and
            not total["temp_cleanup_errors"], f"{case}: unexpected temporary cleanup")
    if row["test"] == "Lifecycle":
        traffic = row["http_traffic"]
        require(traffic["case"] == case and traffic["samples"] == row["samples"] and
                traffic["response_bytes"] == row["body_bytes"], f"{case}: console traffic mismatch")


def check_conditional(rows, side, prefix, n):
    opened, stable = (rows[(prefix + suffix, n)] for suffix in (".open", ".stable"))
    requests = opened["http_workload_totals"]
    require(requests == stable["http_workload_totals"] and requests["requests"] == 4 and
            requests["status304"] == int(side == "after") and requests["initial"] == opened["body_bytes"] > 0 and
            requests["changed"] > 0 and (stable["body_bytes"] == 0) == (side == "after"),
            f"{prefix}: conditional response mismatch")
    if prefix == "poll" and side == "after":
        obs = Counter(stable["by_group"]["observation"])
        require(obs["status_versions"] == obs["fstat"] == 2 and
                obs["permission_checks"] == obs["open"] == obs["lstat"] == 1 and
                not (obs["status_version_misses"] + obs["content_reads"] + obs["read_bytes"]),
                "unverified observation reuse")
    if prefix == "recent":
        require(all(stable["by_group"][key]["content_reads"] == 1 for key in ("runs", "control_other")),
                "missing authoritative journal or hint")


def check_stages(path, side):
    rows = [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines()]
    require([r["case"] for r in rows] == ["write.fresh", "write.pause"] and
            len({r["binary_sha256"] for r in rows}) == 1, f"{side}: incomplete or mixed stage workloads")
    commits = ("write", "ensure_chain", "ensure_parent", "create_temp", "write_payload",
               "file_sync", "close_file", "rename", "leaf_sync")
    for row in rows:
        case = row["case"]
        check_conditions(row)
        require((row["mode"], row["test"], row["variant"], row["size"]) ==
                ("durable-stage-timing", "Write", side, 10), f"{case}: unexpected stage input")
        require(type(row["elapsed_ns"]) is int and row["elapsed_ns"] > 0 and
                row["ns"] == [row["elapsed_ns"]] and type(row["ns"][0]) is int,
                f"{case}: invalid elapsed time")
        stages = row["stages"]
        levels = sorted(k for k in stages if k.startswith("ancestor."))
        require(levels and levels == [f"ancestor.{n:02}" for n in range(len(levels))] and
                set(stages) == {*commits, *levels, "ancestor_total", "directory_sync_only"},
                f"{case}: incomplete or unknown stage")
        for key, values in stages.items():
            require(set(values) == {"calls", "errors", "ns"} and
                    all(type(v) is int and v >= 0 for v in values.values()) and
                    values["calls"] > 0 and not values["errors"], f"{case}/{key}: invalid stage result")
        expected = 6 * row["size"] + 2 if case == "write.fresh" else row["size"]
        require(all(stages[k]["calls"] == expected for k in (*commits, "ancestor.00")) and
                all(stages[x]["calls"] >= stages[y]["calls"] for x, y in zip(levels, levels[1:])),
                f"{case}: wrong commit or ancestor count")
        require(stages["directory_sync_only"]["ns"] <= stages["ancestor_total"]["ns"] + stages["leaf_sync"]["ns"],
                f"{case}: directory sync exceeds enclosing stages")
    # The original renderer also checks ancestor and call sums, and that
    # subtracting nested stages leaves nonnegative disjoint durations.
    return {row["case"]: {key: v["calls"] for key, v in row["stages"].items()} for row in rows}


FALLBACK = ("exact", "whitespace", "corrupt", "missing", "wrong-mode",
            "unreadable-journal", "directory-fallback")
LOG = re.compile(r"\s+zz_io_fallback_test\.go:\d+: runs reads=(\d+) bytes=(\d+) sync=(\d+) "
                 r"bulk=(\d+) dirList=(\d+) last reads=(\d+) bytes=(\d+) open=(\d+) fstat=(\d+)")


def read_fallback(path, side):
    # Only accept the complete serial output of TestAuditFallback, including
    # the parent, every child, and the final package success marker.
    lines = path.read_text(encoding="utf-8").splitlines()
    require(len(lines) == 4 + 3 * len(FALLBACK) and lines[0] == "=== RUN   TestAuditFallback" and
            lines[-2] == "PASS" and re.fullmatch(r"ok\s+tosub2-go-port/internal/replenish\s+\d+\.\d+s", lines[-1]),
            f"{side}: incomplete fallback log")
    for i, name in enumerate(("", *FALLBACK)):
        test = "TestAuditFallback" + ("/" + name if name else "")
        require(re.fullmatch(r"\s*--- PASS: " + test + r" \(\d+\.\d+s\)", lines[1 + 2 * len(FALLBACK) + i]),
                f"{side}/{test}: missing fallback PASS")
    rows = {}
    for i, case in enumerate(FALLBACK):
        run, log = lines[1 + 2 * i:3 + 2 * i]
        hit = LOG.fullmatch(log)
        require(run == "=== RUN   TestAuditFallback/" + case and hit, f"{side}/{case}: invalid fallback entry")
        rows[case] = tuple(map(int, hit.groups()))
    length = rows["exact"][1]
    require(length > 1, f"{side}: invalid journal length")
    for case, (reads, size, sync, bulk, lists, hints, hint_bytes, opens, stats) in rows.items():
        where = f"{side}/{case}"
        blocked = case == "unreadable-journal"
        require(reads == int(not blocked) and size == reads * length, f"{where}: unexpected journal read")
        skip = blocked and side == "after"
        want = {"corrupt": 1, "whitespace": length + 1, "missing": 0, "wrong-mode": 0}.get(case, length)
        if skip:
            want = 0
        require((hints, hint_bytes) == (int(want > 0), want), f"{where}: unexpected hint read")
        require((opens, stats) == ((0, 0) if skip or case == "missing" else (1, 2)),
                f"{where}: hint verification mismatch")
        if case in ("corrupt", "missing", "wrong-mode"):
            require(sync == 1, f"{where}: missing directory sync")
        if case == "directory-fallback":
            require(bulk > 0 and lists > 0, f"{where}: missing fallback enumeration")
    return rows


def fallback_report(paths):
    before, after = (read_fallback(path, side) for path, side in zip(paths, SIDES))
    require(before["exact"][1] == after["exact"][1], "different fallback fixture sizes")
    lines = ["| 场景 | 日志读取 | 日志字节 | 日志目录同步 | 批量枚举 | 普通枚举 | 提示读取 | 提示字节 | 提示打开 | 提示句柄查询 |",
             "|---|" + "---:|" * 9]
    for case in FALLBACK:
        values = [str(x) if x == y else f"{x} → {y}" for x, y in zip(before[case], after[case])]
        lines.append("| `" + case + "` | " + " | ".join(values) + " |")
    return ("\n".join(lines) + "\n").encode("utf-8")


def report(script, *args):
    return subprocess.check_output([sys.executable, "-B", "-X", "utf8", str(Path(__file__).with_name(script)),
                                    *map(str, args)])


def verify(root, output=None, sections=SECTIONS, archive=None):
    raw = check_files(root, sections, collect=archive is not None)
    rendered = {}
    count = 0
    for group in sections:
        paths = [root / name for name in raw_names([group])]
        if group == "fallback":
            rendered["fallback.md"] = fallback_report(paths)
            print(f"fallback: {len(FALLBACK)} paired diagnostics verified")
            continue
        if group == "stages":
            before, after = (check_stages(path, side) for path, side in zip(paths, SIDES))
            require(before == after, "unmatched stage call counts or directory depths")
            for path in paths:
                rendered[path.stem + ".md"] = report("io_stage_report.py", path)
            print("stages: two paired durable-write workloads verified")
            continue
        sizes = COUNTS[group]
        for path, side in zip(paths, SIDES):
            rows = read(path, side)
            require(Counter((r["test"], r["size"]) for r in rows.values()) == sizes,
                    f"{group}/{side}: incomplete or unexpected workloads")
            for row in rows.values():
                check_row(row)
            if group == "poll":
                check_conditional(rows, side, "poll", 10000)
            if group == "body":
                check_conditional(rows, side, "recent", 100000)
        rendered[group + ".md"] = report("io_report.py", *paths, "--fields", FIELDS)
        count += sum(sizes.values())
        print(f"{group}: {sum(sizes.values())} logical I/O pairs verified")
    for name, data in rendered.items():
        # paired.py emits only Go test logs for fallback. The offline archive
        # adds its own deterministic table and checks it on every later run.
        if (archive is not None and name == "fallback.md" and not (root / name).exists()
                and not (root / "SHA256SUMS").exists()):
            continue
        require(data == (root / name).read_bytes(), f"{name}: report mismatch")
    tables = len(rendered)
    if archive is not None:
        require(all(data == (root / name).read_bytes() for name, data in raw.items()), "source changed during export")
        output = archive
        rendered = {**rendered, "SHA256SUMS": manifest(raw).encode("ascii"), **raw}
    if output is not None:
        output.mkdir(mode=0o700, parents=True, exist_ok=False)
        for name, data in rendered.items():
            (output / name).write_bytes(data)
    print(f"Verified {count} logical I/O pairs. Rebuilt {tables} reports.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path, help="published evidence/io or paired.py output with --archive")
    parser.add_argument("--sections", default=",".join(SECTIONS), help="comma-separated subset of " + ",".join(SECTIONS))
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--out", type=Path, help="new directory for regenerated Markdown reports")
    modes.add_argument("--archive", type=Path, help="new directory for verified raw files, digests and reports")
    args = parser.parse_args()
    os.umask(0o077)
    try:
        verify(args.root, args.out, args.sections.split(","), args.archive)
    except (KeyError, OSError, TypeError, ValueError, subprocess.CalledProcessError) as exc:
        parser.error(str(exc))
