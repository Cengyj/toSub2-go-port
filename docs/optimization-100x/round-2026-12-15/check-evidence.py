#!/usr/bin/env python3
"""Recompute all paired CSVs locally and reject incomplete nominal runs."""
import csv
from collections import Counter, defaultdict
import json
from pathlib import Path
import re
from statistics import median
import subprocess
import sys

EVIDENCE = Path(__file__).resolve().parent / "evidence"
SUMMARY = EVIDENCE.parent / "summary.py"


def verify_archives():
    totals = {}
    for table in sorted(EVIDENCE.glob("*.csv")):
        raw = table.with_suffix(".json")
        if table.name == "attributes.csv":
            continue
        with table.open() as src:
            rows = list(csv.DictReader(src))
        cmd = [sys.executable, str(SUMMARY), str(raw)]
        if any(row["suite"] == "locked" for row in rows):
            cmd.append(str(EVIDENCE / "initial-history.txt"))
        if not rows or subprocess.check_output(cmd) != table.read_bytes():
            raise ValueError(f"summary does not match {raw.name}")
        totals[table.stem] = len(rows)
    for group in ("current", "results", "extra-delivery-transport", "extra-delivery-publication",
                  "extra-delivery-recovery", "extra-delivery-small", "extra-variance"):
        if not totals.get(group):
            raise ValueError(f"missing {group}")
    print(f"Recomputed {len(totals)} tables and {sum(totals.values())} metric rows.")


def verify_group(group, required):
    if not (EVIDENCE / (group + ".csv")).is_file():
        raise ValueError(f"missing summary for {group}")
    data = json.loads((EVIDENCE / (group + ".json")).read_text())
    files = set()
    for tag, (rounds, scenarios, samples) in required.items():
        expected = None
        for i in range(1, rounds + 1):
            for version in ("old", "new"):
                name = f"{tag}-{i}-{version}.txt"
                lines = data[name].splitlines()
                files.add(name)
                cases = [line.split() for line in lines if line.startswith("Benchmark")]
                names = {case[0] for case in cases}
                if expected is None:
                    expected = names
                if names != expected or len(names) != scenarios or len(cases) != scenarios:
                    raise ValueError(f"missing or duplicate scenario in {group}/{name}")
                if any(int(case[1]) != samples for case in cases):
                    raise ValueError(f"unexpected sample count in {group}/{name}")
    order = {line.replace(" ", "-") + ".txt" for line in data["order.txt"].splitlines()}
    if files != order or files != set(data) - {"environment.txt", "order.txt"}:
        raise ValueError(f"unexpected workload in {group}")
    return len(files)


def verify_workloads():
    # Cases per round and per version. A successful go test with only a
    # partial benchmark regexp match must not be counted as full coverage.
    groups = {
        "results": {
            "main": (15, 3, 40), "http": (5, 3, 40), "accounts": (5, 8, 60),
            "inventory": (3, 12, 20), "metadata": (5, 2, 12), "mix": (3, 3, 12),
            "paths": (5, 24, 8), "chrome": (5, 0, 0), "resources": (1, 0, 0),
        },
        "extra-delivery-small": {
            "inventory": (7, 4, 500), "cold": (7, 2, 60), "paths": (7, 2, 100),
            "writes": (7, 1, 80), "refresh": (5, 1, 40),
        },
        "extra-delivery-publication": {"publish": (5, 3, 12)},
        "extra-delivery-transport": {"transport": (5, 15, 12)},
        "extra-delivery-recovery": {"recovery": (5, 2, 12)},
        "extra-delivery-ui": {"accounts": (7, 4, 600), "compact": (7, 1, 600), "chrome": (7, 0, 0)},
        "row-time-review": {"chrome": (7, 0, 0)},
        "extra-stable-resolution": {"chrome": (7, 0, 0)},
        "extra-lookup": {"paths": (11, 2, 500), "direct": (9, 3, 1000)},
        "extra-transfer": {"transport": (7, 4, 300), "lists": (7, 4, 100)},
        "extra-restart": {"recovery": (9, 1, 40), "large": (5, 1, 20)},
        "extra-query": {"post": (15, 1, 5000), "handler": (15, 1, 5000)},
        "extra-guard": {
            "post": (11, 4, 2000),
            "direct": (11, 1, 5000), "rebuild": (7, 1, 40),
            "inventory": (7, 4, 500), "medium": (7, 4, 200), "large": (7, 4, 60),
            "updates": (7, 2, 100), "accounts": (7, 2, 1000), "cold": (7, 2, 100),
        },
        "extra-first": {"chrome": (11, 0, 0), "http": (7, 1, 40)},
        "extra-variance": {"main": (7, 1, 120)},
        "overlap": {"main": (7, 3, 120), "paths": (5, 2, 20), "resources": (1, 0, 0)},
        "overlap-extended": {"main": (9, 3, 400), "paths": (7, 2, 80), "resources": (1, 0, 0)},
        "overlap-large": {"main": (11, 1, 600)},
        "no-versions": {tag: (5, 3, 40) for tag in ("history", "list", "both")},
        "no-versions-review": {"both": (7, 1, 100)},
        "fallback-digest": {"list": (5, 3, 40)},
        "fallback-buffer": {"list": (5, 3, 40)},
    }
    groups["current"] = groups["results"]
    groups["current-variance"] = groups["extra-variance"]
    groups["current-guard"] = groups["extra-guard"]
    groups["current-cold"] = {"medium": (11, 1, 200), "rebuild": (7, 1, 60)}
    groups["no-versions-current"] = groups["no-versions"]
    groups["no-versions-small"] = {"history": (7, 1, 500), "both": (7, 1, 500)}
    groups["inventory-medium"] = {"cold": (11, 1, 200)}
    for name in ("inventory-buffer", "inventory-buffer-review"):
        groups[name] = {"cold": (5, 3, 40), "warm": (7, 6, 120)}
    groups["current-first"] = groups["extra-first"]
    for tag in ("publication", "transport", "recovery"):
        groups["current-" + tag] = groups["extra-delivery-" + tag]
    groups["no-versions-current-review"] = groups["no-versions-review"]
    count = sum(verify_group(group, required) for group, required in groups.items())
    with (EVIDENCE / "current.csv").open() as table:
        primary = {r["metric"]: r for r in csv.DictReader(table)
                   if r["suite"] == "locked" and r["scenario"] == "BenchmarkLocalRunHistoryPage/rows-10000"}
    for metric in ("p50-ns", "p95-ns", "B/op", "allocs/op", "ops/s"):
        row = primary[metric]
        if (int(row["old_samples"]), int(row["new_samples"])) != (200, 600):
            raise ValueError(f"unexpected primary sample count for {metric}")
        print(metric, row["old_median"], row["new_median"], row["ratio"])
    print(f"Checked {count} outputs including the five-cycle resource run.")


def verify_observations():
    initial = (EVIDENCE / "initial-history.txt").read_text()
    for n in (100, 1000, 10000):
        samples = re.findall(rf"^BenchmarkLocalRunHistoryPage/rows-{n}-\d+\s+(\d+)\s", initial, re.M)
        if samples != ["40"] * 5:
            raise ValueError(f"incomplete opening history for {n} rows")
    diagnostics = (EVIDENCE / "diagnostics.txt").read_text()
    for version in ("old", "new"):
        calls = json.loads(diagnostics.split("==== final-access-" + version + ".txt ====\n")[1].split("\n====")[0])
        for name, size in (("history", 27), ("inventory", 6)):
            if len(calls[name]) != size:
                raise ValueError("incomplete file access counters")
            for row in calls[name].values():
                if row["MaterialRead"] or not (row["BodyOpen"] == row["Verify"] == row["FileStat"] == row["ReadAll"]):
                    raise ValueError("unexpected access trace")
        warm = calls["history"]["rows-10000/warm"]
        if warm["BodyOpen"] != (10000 if version == "old" else 15):
            raise ValueError("unexpected 10000-row warm read count")
    manifest = json.loads((EVIDENCE.parent / "changes.json").read_text())
    for mode in ("bench", "baseline", "restore"):
        if f"{mode} verified, {len(manifest)} paths" not in diagnostics:
            raise ValueError(f"incomplete rollback rehearsal for {mode}")
    if ("changed source rejected before backup or edits" not in diagnostics
            or "restored tree, embedded assets and source match the original" not in diagnostics):
        raise ValueError("missing later-edit refusal or restored source check")
    responses = re.findall(r"^(\d{2}) (?:200|400) \d+ [a-f0-9]{64}$", diagnostics, re.M)
    if list(map(int, responses)) != list(range(28)) or "28/28 matched" not in diagnostics:
        raise ValueError("incomplete response comparison")
    if diagnostics.count(",pending=0,active=0,version=2") != 4 or "four round trips and final file verified" not in diagnostics:
        raise ValueError("incomplete v2 interchange")
    replayed = re.findall(
        r"^(old|new|portable|interrupted-walk) seed=20261215 steps=96 requests=864 writes=(\d+) deletes=(\d+) restarts=6 digest=([a-f0-9]{64})$",
        diagnostics, re.M)
    if ([v[0] for v in replayed] != ["old", "new", "portable", "interrupted-walk"]
            or len({v[1:] for v in replayed}) != 1 or not int(replayed[0][2])):
        raise ValueError("different or incomplete history mutation sequences")
    verified = re.findall(
        r"^(old|new|portable|interrupted-walk) evidence steps=12 reads=48 restarts=1 digest=([a-f0-9]{64})$",
        diagnostics, re.M)
    if ([v[0] for v in verified] != [v[0] for v in replayed] or len({v[1] for v in verified}) != 1):
        raise ValueError("different or incomplete late evidence sequences")
    for side in json.loads((EVIDENCE / "live-heap.json").read_text()).values():
        if list(map(len, side["heap_bytes"])) != [39] * 5:
            raise ValueError("missing heap sample")
    print("Checked initial runs, access counts, heap curves, 28 response digests, four v2 round trips and four readers with 864 pages each.")
    print("Checked late evidence, mismatches, damage, repair and restart for four readers with 48 requests each.")


def verify_fallback():
    trace = (EVIDENCE / "no-versions.txt").read_text().splitlines()
    if (len(trace) != 22 or trace[0] != "fallback race: 14 passed, 0 skipped, 0 failed"
            or trace[7:] != [f"{tag} {i}" for tag in ("history", "list", "both") for i in range(1, 6)]):
        raise ValueError("missing fallback validation or timing rounds")
    cases = [(group, n) for group in ("history", "inventory") for n in (100, 1000, 10000)]
    for line, (reader, count) in zip(trace[1:7], cases):
        name, n, counters = line.split(" ", 2)
        counts = json.loads(counters)
        if (reader != name or int(n) != count or counts["ReadDir"] != 1 or counts["BulkCalls"]
                or counts["MaterialRead"] or any(counts[key] != count
                    for key in ("ReadAll", "BodyOpen", "FileStat", "Verify"))):
            raise ValueError("fallback did not recheck the full set")
    extended = (EVIDENCE / "no-versions-review.txt").read_text().splitlines()
    if extended != trace[:7] + [f"both {i}" for i in range(1, 8)]:
        raise ValueError("missing full-read recheck")
    for label in ("fallback-digest", "fallback-buffer"):
        variant = (EVIDENCE / (label + ".txt")).read_text().splitlines()
        if variant[:2] != [side + " race=6 " + trace[6].split(" ", 2)[2] for side in ("old", "new")]:
            raise ValueError("inventory experiment changed the number of file checks")
        order = [f"{side} {i}" for i in range(1, 6) for side in
                 (("old", "new") if i % 2 else ("new", "old"))]
        if len(variant[2:]) != len(order):
            raise ValueError("missing inventory heap measurements")
        for fields, prefix in zip(variant[2:], order):
            side, i, *pairs = fields.split()
            heap = {k: int(v) for k, v in (pair.split("=") for pair in pairs)}
            if (f"{side} {i}" != prefix or set(heap) != {"rows", "initial", "warm", "steady", "stopped"}
                    or heap["rows"] != (10000 if side == "new" and label == "fallback-digest" else 0)
                    or any(value <= 0 for key, value in heap.items() if key != "rows")):
                raise ValueError("unexpected heap or cache size")
    current = (EVIDENCE / "no-versions-current.txt").read_text().splitlines()
    if current != ["fallback race: 18 passed, 0 skipped, 0 failed"] + trace[1:]:
        raise ValueError("incomplete delivery fallback or changed file access")
    for name, tags in [("no-versions-current-review", ["both"]), ("no-versions-small", ["history", "both"])]:
        extended = (EVIDENCE / (name + ".txt")).read_text().splitlines()
        if extended != current[:7] + [f"{tag} {i}" for tag in tags for i in range(1, 8)]:
            raise ValueError("missing extended delivery full-read control")
    for label in ("inventory-buffer", "inventory-buffer-review", "inventory-medium"):
        report = (EVIDENCE / (label + ".txt")).read_text().splitlines()
        expected = ["old 6 race checks passed", "new 6 race checks passed"]
        workloads = [("cold", 11)] if label == "inventory-medium" else [("cold", 5), ("warm", 7)]
        expected += [f"{tag} {i+1}" for tag, n in workloads for i in range(n)]
        if report != expected:
            raise ValueError("missing native inventory runs")
    cases = (EVIDENCE / "buffer-tests.txt").read_text()
    if ("incomplete list workload" not in cases or "inherited fixture matches 0" not in cases
            or "resolved fixture matches 1" not in cases):
        raise ValueError("missing path alias reproduction")
    initial = cases.split("==== post-buffer-smoke.txt ====")[0]
    sections = re.split(r"^(?:before|after|fallback)$", initial, flags=re.M)
    if len(sections) != 4 or any(group.count("--- PASS: TestPublicInventoryList") != 12 or
                                 "FAIL" in group or "SKIP" in group for group in sections[1:]):
        raise ValueError("missing mixed-size or boundary checks")
    if "Restored pre-buffer source, list fixture and final repository match measured revisions." not in cases:
        raise ValueError("missing inventory source comparison")
    if cases.count("10000 opens, checks and complete reads, 0 protected body reads") != 2 or (
            cases.count("verified CPU metric, no samples included in report") != 2):
        raise ValueError("missing path alias diagnostics")
    print("Checked full-read counters, the larger control, twenty heap curves and 52 initial race executions.")
    print("Checked 54 final fallback, 36 native comparison and 36 mixed-size race executions.")


def verify_directory_costs():
    with (EVIDENCE / "attributes.csv").open() as table:
        bulk = list(csv.DictReader(table))
    lines = (EVIDENCE / "parallel-stat.txt").read_text().splitlines()
    if lines[0] != "same_size_restored_mtime=detected chmod=detected replacement=detected":
        raise ValueError("incomplete same-name or permission probes")
    stat = list(csv.DictReader(lines[1:]))
    variants = ["name-only", "name-inode-generation", "full-small", "full", "full-large"]
    for rows, key, options in ((bulk, "variant", variants), (stat, "workers", ["1", "2", "4", "8", "12"])):
        order = [(str(i+1), v) for i in range(5) for v in options[i:] + options[:i]]
        if [(r["round"], r[key]) for r in rows] != order:
            raise ValueError("missing or unordered directory probe")
        for row in rows:
            if row["reads"] != "40" or row["entries"] != "10000" or not 0 < int(row["p50_ns"]) <= int(row["p95_ns"]):
                raise ValueError("directory probe workload or quantile mismatch")
        for option in options:
            p95 = [int(r["p95_ns"]) for r in rows if r[key] == option]
            print(key, option, "P95 ns", median(p95), "range", min(p95), max(p95))
    resumed = (EVIDENCE / "directory-positions.txt").read_text().splitlines()
    if (len(resumed) != 5 or resumed[0] != "control entries=10000 nonempty_batches=19"
            or resumed[1] != "sequential_replay distinct=10000"):
        raise ValueError("missing directory position control")
    for number, row in enumerate(resumed[2:], 1):
        values = {key: int(value) for key, value in (field.split("=") for field in row.split())}
        if (values["pass"] != number or values["batches_with_eof"] != 20
                or values["distinct"] + values["missing"] != 10000
                or values["observed_entries"] - values["duplicates"] != values["distinct"]
                or not values["missing"] or not values["duplicates"]):
            raise ValueError("unexpected directory position observation")
    print("Checked three counterexamples to reusing directory offsets and a sequential control.")


def verify_publication():
    outcomes = {}
    lines = (EVIDENCE / "commit-boundary.txt").read_text().splitlines()
    for line in lines[:-1]:
        row = dict(value.split("=") for value in line.split())
        if row.pop("consistent") != "true":
            raise ValueError("inconsistent local metadata")
        fault = row.pop("fault")
        outcomes[fault] = tuple(row[k] for k in ("status", "attempts", "replacements", "syncs", "uncertain"))
    rejected = ("409", "1", "0", "0", "false")
    expected = {k: rejected for k in ("short", "full", "file-sync", "rename")}
    expected.update({"cancel": ("409", "0", "0", "0", "false"),
                     "confirmed": ("200", "1", "1", "1", "false"),
                     "directory": ("503", "1", "1", "1", "true")})
    if (len(lines) != 8 or outcomes != expected or lines[-1] !=
            "21/21 checks passed, 42 restarts from captured metadata, 21 later edits, 0 duplicate writes"):
        raise ValueError("incomplete HTTP to restart matrix")
    print("Checked seven local expiry outcomes, including refusal, uncertainty, duplicate and restart.")


def verify_tests():
    counts = defaultdict(Counter)
    cases = defaultdict(Counter)
    with (EVIDENCE / "test-events.tsv").open() as source:
        for row in csv.DictReader(source, delimiter="\t"):
            group, name, result = row["group"], row["test"], row["result"]
            if not name.isidentifier() or result not in ("pass", "skip", "fail"):
                raise ValueError("invalid test event")
            counts[group][result] += 1
            cases[group][row["package"], name] += 1
    summaries = json.loads((EVIDENCE / "tests.json").read_text())
    browsers = {"recheck-delivery-browser", "recheck-extra-browser",
                "recheck-display-browser", "recheck-copy-browser"}
    required = {"ordinary", "race", "minor-126", "final-shuffle", "final-runtime",
                "recheck-public-pages", "recheck-log-view", "recheck-soak"} | browsers
    required.update(f"{stage}-{pkg}" for pkg in ("replenish", "jobs", "console", "storage")
                    for stage in ("pre", "final"))
    if set(counts) != required:
        raise ValueError("missing or unexpected test group")
    for group in required:
        if counts[group] != summaries[group]["tests"]:
            raise ValueError(f"test total mismatch in {group}")
        if (not counts[group]["pass"] or counts[group]["fail"] or summaries[group]["packages_failed"]
                or summaries[group]["subtests"].get("fail", 0)):
            raise ValueError(f"unexpected failure in {group}")
        expected = 3 if group == "final-shuffle" else 1
        if set(cases[group].values()) != {expected}:
            raise ValueError(f"unexpected repetition count in {group}")
    skipped = {k for k in summaries["ordinary"]["details"]["child_skip"]
               if " TestFrontendInventoryProtocolInBrowser/" in k}
    browser = summaries["recheck-delivery-browser"]["details"]["child_pass"]
    if len(skipped) != 17 or not skipped.issubset(browser):
        raise ValueError("inventory protocol cases were not exercised in the real browser")
    actual = Counter()
    for group in browsers:
        if counts[group]["skip"] or counts[group]["fail"]:
            raise ValueError("incomplete real browser group")
        actual.update(name for _, name in cases[group])
    expected = {name for _, name in cases["ordinary"]
                if name.startswith("TestFrontend") and name.endswith("InBrowser")}
    if len(expected) != 16 or actual != Counter(expected):
        raise ValueError("real browser results do not cover all discovered entry points")
    prefixes = {
        "replenish": ("ReadWithInfo", "StatusRejectsMalformedRunIndex", "ActiveStatusDoesNotRead"),
        "jobs": ("PublicAccounts", "AccountSnapshots", "MetadataProjection", "MetadataLogProjection",
                 "TrashDurabilityUncertain", "ShutdownTimeoutRetains"),
        "console": ("AccountSelectionCompact", "FrontendAccountPolling", "FrontendPolling",
                    "ConsoleClose", "Maintenance"),
    }
    for stage in ("pre", "final"):
        for package, names in prefixes.items():
            group = stage + "-" + package
            if counts[group]["skip"] or any(
                    not any(test.startswith("Test" + prefix) for _, test in cases[group]) for prefix in names):
                raise ValueError(f"missing or skipped prefix in {group}")
    control = (EVIDENCE / "checks.txt").read_text()
    verify = control.split("==== verify.txt ====\n")[1].split("\n====", 1)[0]
    current = control.split("==== current delivery, after public list buffer ====")[1].split("\n====", 1)[0]
    outcomes = re.findall(r"end ([\w-]+) exit=(\d+)", current)
    passed = ["qa-delivery", "qa-delivery-chrome", "minor-126", "qa-full",
              "platforms", "production-build", "qa-long"]
    if outcomes != [(name, "0") for name in passed] + [("verify", "1")]:
        raise ValueError("missing or unexpected final command exit status")
    if (not summaries["nested"]["packages_failed"] or "module lookup disabled by GOPROXY=off" not in verify
            or "tosub2-engine-probe [setup failed]" not in verify or "nested vet failed" not in control
            or "go vet ./... passed" not in control or "Cross-build pass" not in control):
        raise ValueError("missing build outcome or expected offline nested module error")
    modules = Counter(line.split()[1] for line in verify.splitlines() if line.startswith(("ok ", "ok\t")))
    if (len(modules) != 35 or sum(modules.values()) != 73
            or any(n != (3 if pkg.endswith(("/jshost", "/legacyruntime", "/cmd/tosub2")) else 2)
                   for pkg, n in modules.items())):
        raise ValueError("verify.sh did not finish both root test groups and the runtime checks")
    print("Checked two runs of all 14 requested test prefixes, with no skipped prefix.")
    print("Confirmed the recorded verify.sh failure at the offline nested module.")
    print("Checked all 16 real browser entry points and the 17 previously skipped protocol cases.")
    print(f"Checked top-level test tallies for {len(counts)} runs, including skipped cases.")


if __name__ == "__main__":
    verify_archives()
    verify_workloads()
    verify_observations()
    verify_fallback()
    verify_directory_costs()
    verify_publication()
    verify_tests()
