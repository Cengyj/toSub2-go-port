#!/usr/bin/env python3
"""Measure the delivered Darwin http.workflow in an isolated Go test overlay."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

from summarize import SIZES, check_process

HERE = Path(__file__).resolve().parent


def once(text, key, replacement):
    if text.count(key) != 1:
        raise ValueError(f"测点缺失或重复 {key!r}")
    return text.replace(key, replacement)


def sources(src, probes):
    """Use the original harness and handler assertions, with timers only."""
    base = src / "internal/privatefile"
    jobs = {}
    for name, old, new in (("durable.go", "file.Sync()", "costSync(file, 3)"),
                           ("durable_unix.go", "dir.Sync()", "costSync(dir, 4)")):
        jobs[base / name] = once((base / name).read_text(), old, new)
    bulk = base / "bulk_darwin.go"
    body = bulk.read_text()
    key, = [line for line in body.splitlines() if "syscall.Syscall6(unix.SYS_GETATTRLISTBULK," in line]
    jobs[bulk] = once(body, key, "costTick := time.Now()\n" + key +
                      "\n costBulk(f, costTick, time.Since(costTick), count, errno)")
    common = once((probes / "shared.gotxt").read_text(), "package audit", "package console")
    common = once(common, '"runtime/pprof"', '"runtime/pprof"\n "tosub2-go-port/internal/privatefile"')
    common = once(common, "var body int64", '''var body int64
        traces := make([][][5]int64, len(samples))
        defer func() {
            data, err := json.Marshal(map[string]any{"events": traces, "ns": samples})
            if err != nil { t.Fatal(err) }
            fmt.Println("COST", string(data))
        }()''')
    common = once(common, "start := time.Now()", '''func() {
        start := privatefile.AuditCostBegin(size)
        defer func() { traces[i] = privatefile.AuditCostEnd() }()''')
    end = "samples[i] = time.Since(start).Nanoseconds()"
    common = once(common, end, end + "\n }()")
    flow = once((probes / "console_http.gotxt").read_text(), '"net/http/httptest"',
                '"net/http/httptest"\n "tosub2-go-port/internal/privatefile"')
    call = "call := func(path string, input any, out any) (int64, error) {"
    flow = once(flow, call, call + "\n defer privatefile.AuditCostRequest(path, input != nil)()")
    for path, text in ((base / "zz_workflow_cost.go", (HERE / "trace.gotxt").read_text()),
                       (src / "internal/console/zz_cost_http_test.go", flow),
                       (src / "internal/console/zz_cost_shared_test.go", common)):
        if path.exists():
            raise FileExistsError(path)
        jobs[path] = text
    return jobs


def build(src, probes, tmp, env):
    paths = {}
    for path, text in sources(src, probes).items():
        copy = tmp / path.name
        copy.write_text(text)
        paths[str(path)] = str(copy)
    spec = tmp / "overlay.json"
    spec.write_text(json.dumps({"Replace": paths}))
    exe = tmp / "workflow.test"
    subprocess.run(["go", "test", "-mod=readonly", "-c", "-overlay=" + str(spec), "-o", str(exe),
                    "./internal/console"], cwd=src, env=env, check=True)
    return exe, hashlib.sha256(exe.read_bytes()).hexdigest()


def measure(args):
    if sys.platform != "darwin":
        raise RuntimeError("仅支持 Darwin")
    os.umask(0o077)
    src, probes = args.after.resolve(strict=True), args.probes.resolve(strict=True)
    if any(args.out.resolve().is_relative_to(root) for root in (src, probes)):
        raise ValueError("输出须在源码及探针目录外")
    env = {k: v for k, v in os.environ.items() if not k.startswith(("SUB2API_", "TOSUB2_", "AUDIT_"))}
    env.update(GOWORK="off", GOPROXY="off", GOTOOLCHAIN="go1.27.4", GOFLAGS="-p=3",
               GOMAXPROCS="4", GOGC="100", TZ="UTC", AUDIT_CASES="http.workflow",
               AUDIT_SAMPLES="1" if args.smoke else "10", AUDIT_BATCH_READ="1",
               TOSUB2_AUDIT_BOUNDARY_EXPECT_OK="1")
    for key in ("GOCACHE", "GOMODCACHE", "GOPATH"):
        env[key] = subprocess.check_output(["go", "env", key], cwd=src, text=True, env=env).strip()
    with tempfile.TemporaryDirectory() as folder, args.out.open("x", encoding="utf-8") as output:
        tmp = Path(folder).resolve()
        env.update(HOME=folder, TMPDIR=folder + "/", XDG_CACHE_HOME=folder + "/cache")
        exe, digest = build(src, probes, tmp, env)
        for size in ([100] if args.smoke else SIZES):
            for turn in ([1] if args.smoke else (1, 2)):
                env["AUDIT_SIZE"] = str(size)
                row = dict(size=size, turn=turn, binary_sha256=digest, smoke=args.smoke,
                           variant="after", start=time.time(), load=os.getloadavg())
                try:
                    p = subprocess.run([str(exe), "-test.v", "-test.run=^TestAuditHTTP$", "-test.timeout=8h"],
                                       cwd=src / "internal/console", env=env, text=True,
                                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
                    row.update(end=time.time(), returncode=p.returncode)
                    for tag in ("COST", "AUDIT"):
                        records = [json.loads(x[len(tag)+1:]) for x in p.stdout.splitlines() if x.startswith(tag + " ")]
                        if records:
                            row[tag.lower()], = records
                    if p.returncode or "--- PASS: TestAuditHTTP" not in p.stdout:
                        print("\n".join(x for x in p.stdout.splitlines() if not x.startswith(("COST ", "AUDIT ")))[-1200:],
                              file=sys.stderr)
                        raise ValueError("Go 合成工作流未通过")
                    check_process(row, args.smoke)
                except BaseException as exc:
                    row["failure"] = type(exc).__name__ + ": " + str(exc)[:240]
                    raise
                finally:
                    print(json.dumps(row, ensure_ascii=False, separators=(",", ":")), file=output, flush=True)
                print(size, turn, "通过", len(row["audit"]["ns"]), "轮", flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("after", "probes", "out"):
        parser.add_argument("--" + name, type=Path, required=True)
    parser.add_argument("--smoke", action="store_true", help="仅 100 条、一个进程、一轮，单独存档")
    measure(parser.parse_args())
