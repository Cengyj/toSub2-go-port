"""Compare maintenance ticks on temporary local CPA and Sub2API fixtures."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

HERE = Path(__file__).resolve().parent
STAGES = ("stage47", "stage48")
TASKS = ("paused", "early", "unselected", "disabled")
TARGETS = ("cpa", "sub2api")


def check(ok, message):
    if not ok:
        raise ValueError(message)


def schedule():
    for i in range(1, 7):
        for stage in (STAGES if i % 2 else STAGES[::-1]):
            yield i, stage


def collect(pair, dest, overlay):
    env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "AUDIT_", "SOAK_"))}
    env.update(GOMAXPROCS="4", GOGC="100", GOFLAGS="-p=3", GOWORK="off", GOPROXY="off", TZ="UTC")
    paths = {stage: pair / folder for stage, folder in zip(STAGES, ("stage47", "after"))}
    if overlay:
        paths["stage48"] = paths["stage47"]
    dest.mkdir()
    with tempfile.TemporaryDirectory() as tmp:
        scratch = Path(tmp)
        for key in ("GOPATH", "GOMODCACHE", "GOCACHE"):
            env[key] = subprocess.check_output(["go", "env", key], env=env, text=True).strip()
        env.update(HOME=str(scratch), TMPDIR=tmp, XDG_CACHE_HOME=str(scratch / "cache"))
        hashes = {}
        for stage, src in paths.items():
            pkg = src / "internal/replenish"
            extra = pkg / "zz_check_pause_test.go"
            check(pkg.is_dir() and not extra.exists(), "unexpected module")
            files = {str(extra): str(HERE / "paused.gotxt")}
            if overlay and stage == "stage48":
                for name in ("service.go", "automatic_target.go", "scheduler_test.go"):
                    files[str(pkg/name)] = str(overlay / name)
            spec = scratch / (stage + ".json")
            spec.write_text(json.dumps({"Replace": files}))
            subprocess.run(["go", "test", "-mod=readonly", "-c", "-overlay=" + str(spec),
                            "-o", scratch / stage, "./internal/replenish"], cwd=src, check=True, env=env)
            hashes[stage] = hashlib.sha256((scratch / stage).read_bytes()).hexdigest()
        with (dest/"raw.jsonl").open("x") as out:
            for turn, stage in schedule():
                now = time.time_ns()
                output = subprocess.check_output([scratch / stage, "-test.run=^TestAuditMaintenanceTicks$", "-test.v"],
                                                 cwd=paths[stage] / "internal/replenish", env=env, text=True)
                rows = [json.loads(line[6:]) for line in output.splitlines() if line.startswith("TICKS ")]
                record = dict(stage=stage, turn=turn, sha256=hashes[stage], start_ns=now, end_ns=time.time_ns(), rows=rows)
                print(json.dumps(record, separators=(",", ":")), file=out, flush=True)
                print(turn, stage, len(rows), flush=True)


def verify(path):
    records = [json.loads(line) for line in path.read_text().splitlines()]
    check(len(records) == 12, "missing cycles")
    measurements, builds = {}, {}
    prior = 0
    for rec, (turn, stage) in zip(records, schedule()):
        check(rec["stage"] == stage and rec["turn"] == turn, "changed execution order")
        check(prior <= rec["start_ns"] < rec["end_ns"], "non-serial processes")
        prior = rec["end_ns"]
        sha = rec["sha256"]
        check(len(bytes.fromhex(sha)) == 32 and builds.setdefault(stage, sha) == sha, "binary changed")
        check([(r["target"], r["task"]) for r in rec["rows"]] ==
              [(t, k) for t in TARGETS for k in TASKS], "missing or duplicate measurement")
        for row in rec["rows"]:
            key = (row["task"], row["target"], stage)
            expected = 1000 if stage == "stage47" and row["task"] == "paused" else 0
            check(row["connections"] == expected, "unexpected connection count")
            ns = row["ns"]
            check(len(ns) == 1000 and all(type(n) is int and n >= 0 for n in ns) and
                  0 < sum(ns) <= row["wall"] <= rec["end_ns"] - rec["start_ns"], "invalid time")
            check(all(type(row[k]) is int and row[k] >= 0 for k in
                      ("wall", "alloc", "allocs", "gc", "user", "system")), "invalid resource counters")
            measurements.setdefault(key, []).append(row)
    check(len(set(builds.values())) == 2, "same build")
    lines = ["| 情形 | 已选目标 | 版 | 工厂调用 | P50 / P95 / P99 ns | 次/秒 | CPU ns/次 | 分配 B/次 | 分配数/次 | GC 总数 |",
             "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|"]
    labels = dict(zip(TASKS, ("暂停且到期", "暂停未到期", "未选中", "策略关闭")))
    for task in TASKS:
        for target in TARGETS:
            for stage in STAGES:
                rows = measurements[task, target, stage]
                ns = sorted(n for row in rows for n in row["ns"])
                count = len(ns)
                total = lambda k: sum(r[k] for r in rows)
                ranks = " / ".join(f"{ns[(count*p+99)//100-1]:,}" for p in (50,95,99))
                lines.append(f"| {labels[task]} | {target} | {stage[5:]} | {total('connections'):,} | {ranks} | "
                             f"{count*1e9/total('wall'):,.0f} | {(total('system')+total('user'))/count:,.1f} | "
                             f"{total('alloc')/count:,.2f} | {total('allocs')/count:,.3f} | {total('gc')} |")
    return "\n".join(lines)+"\n"


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--pair", type=Path)
    p.add_argument("--overlay", type=Path, help="temporary source directory for an unpublished candidate")
    p.add_argument("--out", type=Path, required=True)
    args = p.parse_args()
    os.umask(0o077)
    dest = args.out.resolve()
    if args.pair:
        collect(args.pair.resolve(), dest, args.overlay and args.overlay.resolve())
    elif args.overlay:
        p.error("--overlay requires --pair")
    text = verify(dest/"raw.jsonl")
    if args.pair:
        with (dest/"table.md").open("x") as f:
            f.write(text)
    else:
        check((dest/"table.md").read_text() == text, "summary differs")
    print(text)
