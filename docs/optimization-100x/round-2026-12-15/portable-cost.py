#!/usr/bin/env python3
"""Measure the complete-read fallback, on this host's filesystem only.

Force the two production switches via disposable Go overlays. The extra
control also makes the opening reader re-open every inventory row.
"""
import argparse
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

import access

HERE = Path.cwd()
HISTORY = "./internal/replenish"
INVENTORY = "./internal/inventory"


def replace_once(path, old, new):
    source = path.read_text()
    if source.count(old) != 1:
        raise SystemExit("file version switch changed")
    return source.replace(old, new)


def switches(original):
    version = HERE / "internal/privatefile"
    neutral = (version / "version_other.go").read_text().split("package privatefile", 1)[1]
    no_version = {version / ("version_" + sys.platform + ".go"): "package privatefile" + neutral}
    walker = HERE / "internal/replenish" / ("run_version_" + sys.platform + ".go")
    no_version[walker] = replace_once(walker, "const historyVersions = true", "const historyVersions = false")
    # Control: force a miss on every original inventory lookup. Avoid
    # retaining rows the control cannot reuse. Keep permissions and decoding.
    repo = original / "internal/inventory/repository.go"
    ignore_cache = replace_once(repo, "if value, ok := r.cache.Load(id); ok {",
                                "if value, ok := r.cache.Load(id); ok && false {")
    save = "r.cache.Store(id, cachedRecord{opened, saved})"
    if ignore_cache.count(save) != 1:
        raise SystemExit("old inventory cache changed")
    return no_version, {repo: ignore_cache.replace(save, "_ = opened")}


def write_overlay(tmp, name, sources):
    dest = tmp / name
    dest.mkdir()
    mapping = {}
    for path, content in sources.items():
        output = dest / path.name
        output.write_text(content)
        mapping[str(path)] = str(output)
    overlay = dest / "overlay.json"
    overlay.write_text(json.dumps({"Replace": mapping}))
    return "-overlay=" + str(overlay)


def run(baseline, results, tmp, review):
    no_version, old_forced = switches(baseline)
    env = dict(os.environ, GOTELEMETRY="off", GOPROXY="off")

    def command(root, *args):
        return subprocess.check_output(args, cwd=root, env=dict(env, PWD=str(root)), text=True)

    (results / "environment.txt").write_text(command(HERE, "go", "version") +
        command(HERE, "go", "env", "GOOS", "GOARCH", "CGO_ENABLED"))
    new = write_overlay(tmp, "fallback", no_version)
    control = write_overlay(tmp, "uncached", old_forced)
    pattern = "^Test(RunHistory(PagesAndOwnership|EqualTimes|RechecksEveryJournal|ActiveInterruptedAndFinished|MalformedRows)|PublicInventoryList.*)$"
    stream = command(HERE, "go", "test", "-buildvcs=false", new, "-race", "-shuffle=20261215",
                     "-count=2", "-json", "-run", pattern, HISTORY, INVENTORY)
    events = [json.loads(line) for line in stream.splitlines()]
    status = [e for e in events if e.get("Test") and "/" not in e["Test"]
              and e["Action"] in ("pass", "skip", "fail")]
    expected = 18 if (HERE / INVENTORY / "list_read_test.go").is_file() else 14
    if len(status) != expected or any(e["Action"] != "pass" for e in status):
        raise SystemExit("fallback behavior check incomplete")
    print(f"fallback race: {expected} passed, 0 skipped, 0 failed", flush=True)
    traces = {
        "history": access.collect("replenish", ["storage.go", "run_history.go", "run_index.go"],
                                  access.HISTORY, no_version),
        "inventory": access.collect("inventory", ["repository.go"], access.INVENTORY, no_version),
    }
    for group in traces:
        for n in (100, 1000, 10000):
            entry = traces[group][f"rows-{n}/warm"]
            if entry["BodyOpen"] != n or entry["MaterialRead"] != 0:
                raise SystemExit("did not reach the complete-read fallback")
            print(group, n, json.dumps(entry, sort_keys=True), flush=True)
    for side, root, flags in (("old", baseline, []), ("new", HERE, [new]), ("control", baseline, [control])):
        packages = [INVENTORY] if side == "control" else [INVENTORY, HISTORY]
        for pkg in packages:
            binary = tmp / (side + "." + Path(pkg).name)
            command(root, "go", "test", "-buildvcs=false", *flags, "-c", "-o", str(binary), pkg)
    order = []
    cases = [
        ("history", HISTORY, "^BenchmarkLocalRunHistoryPage$"),
        ("list", INVENTORY, "^BenchmarkPublicInventoryList$/^rows-(100|1000|10000)$/^list$"),
        ("both", INVENTORY, "^BenchmarkPublicInventoryList$/^rows-(100|1000|10000)$/^list$"),
    ]
    rounds, samples, scenarios = 5, 40, 3
    if review == "small":
        cases = [("history", HISTORY, "^BenchmarkLocalRunHistoryPage$/^rows-100$"),
                 ("both", INVENTORY, "^BenchmarkPublicInventoryList$/^rows-100$/^list$")]
        rounds, samples, scenarios = 7, 500, 1
    elif review == "large":
        cases = [("both", INVENTORY, "^BenchmarkPublicInventoryList$/^rows-10000$/^list$")]
        rounds, samples, scenarios = 7, 100, 1
    for tag, pkg, bench in cases:
        for i in range(1, rounds + 1):
            for side in (("old", "new") if i % 2 else ("new", "old")):
                build = "control" if tag == "both" and side == "old" else side
                binary = tmp / (build + "." + Path(pkg).name)
                root = (baseline if side == "old" else HERE) / pkg
                output = command(root, str(binary), "-test.count=1", "-test.run=^$", "-test.timeout=5m",
                                 "-test.benchmem", f"-test.benchtime={samples}x", "-test.bench=" + bench)
                if "\nPASS\n" not in output or "SKIP" in output or output.count("Benchmark") != scenarios:
                    raise SystemExit("missing benchmark")
                (results / f"{tag}-{i}-{side}.txt").write_text(output)
                order.append(f"{tag} {i} {side}\n")
                (results / "order.txt").write_text("".join(order))
            print(tag, i, flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path, help="opening source with common fixtures")
    parser.add_argument("results", type=Path, help="new directory outside the source trees")
    repeat = parser.add_mutually_exclusive_group()
    repeat.add_argument("--review", dest="review", action="store_const", const="large",
                        help="repeat the 10000-row full-read control")
    repeat.add_argument("--review-small", dest="review", action="store_const", const="small",
                        help="repeat the 100-row full-read controls")
    args = parser.parse_args()
    original, out = args.baseline.resolve(), args.results.resolve()
    if sys.platform not in ("darwin", "linux") or original == HERE:
        parser.error("run in the candidate on Darwin or Linux, with a separate opening tree")
    if HERE in out.parents or original in out.parents:
        parser.error("use a new results directory outside both trees")
    out.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(prefix="no-versions-") as tmp:
        run(original, out, Path(tmp), args.review)
