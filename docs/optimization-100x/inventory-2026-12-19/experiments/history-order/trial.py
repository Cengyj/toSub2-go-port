"""Rebuild a single-reader history-order comparison from stage19 using a Go overlay."""
import argparse
import ctypes
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

HERE = Path(__file__).resolve().parent
FILES = ("run_groups.go", "run_index.go", "run_version_darwin.go")
PATHS = ["internal/replenish/" + name for name in FILES]
PATCH = HERE / "directory.patch"
INPUTS = json.loads((HERE / "inputs.json").read_text())


def verify(root, section):
    for rel, expected in INPUTS[section].items():
        if hashlib.sha256((root / rel).read_bytes()).hexdigest() != expected:
            raise ValueError("unexpected " + section + " file: " + rel)


def verify_inputs(src, probes):
    if not (src / "go.mod").read_text().startswith("module tosub2-go-port\n"):
        raise ValueError("expected a stage19 project root")
    verify(src, "stage19")
    verify(probes, "probes")
    verify(HERE, "package")
    if any(sorted(INPUTS[k]) != PATHS for k in ("stage19", "directory")):
        raise ValueError("unexpected file manifest")


def apply_trial(src, root):
    # Work on the three copied files only. Git must not discover a surrounding checkout.
    for rel in PATHS:
        dest = root / rel
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes((src / rel).read_bytes())
    env = {"PATH": os.environ["PATH"], "HOME": str(root), "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CEILING_DIRECTORIES": str(root.parent)}
    for extra in (["--check"], [], ["--reverse", "--check"]):
        subprocess.run(["git", "apply", "--no-index", "--whitespace=error", *extra, str(PATCH)],
                       cwd=root, env=env, check=True)
    verify(root, "directory")


def replace_once(text, part, replacement):
    if text.count(part) != 1:
        raise ValueError("unexpected source context: " + part)
    return text.replace(part, replacement, 1)


def prepare(src, probes, variant, work):
    work.mkdir(parents=True, exist_ok=False)
    source = src
    if variant == "directory":
        source = work / "patched"
        apply_trial(src, source)
    overlays = {}
    pkg = src / "internal/console"
    seed = (probes / "console_http.gotxt").read_text()
    seed = replace_once(seed, "func TestAuditHTTP(", "func TestAuditHistoryOrder(")
    seed = replace_once(seed, '"path/filepath"', '"path/filepath"\n\t"runtime"')
    seed = replace_once(seed, '\tpreview := func() int64 {',
                        (HERE / "cold.gotxt").read_text() + '\tpreview := func() int64 {')
    seed = replace_once(seed, 't.Fatal("read failure", e)', '''if errors.Is(e, context.DeadlineExceeded) {
                fmt.Println(`ORDER_RESULT {"outcome":"navigation_timeout"}`)
                t.Skip("request timed out before history")
            }
            t.Fatal("read failure", e)''')
    shared = replace_once((probes / "shared.gotxt").read_text(), "package audit", "package console")
    for name, content in [("seed", seed), ("shared", shared)]:
        target = pkg / ("zz_cold_order_" + name + "_test.go")
        if target.exists():
            raise FileExistsError(target)
        path = work / (name + ".go")
        path.write_text(content)
        overlays[str(target)] = str(path)
    for name in FILES:
        target = src / "internal/replenish" / name
        actual = source / "internal/replenish" / name
        content = actual.read_text()
        if name == "run_version_darwin.go":
            content = replace_once(content, '"os"', '"os"\n\t"fmt"\n\t"time"')
            content = replace_once(content, 'var scratch []byte', '''var scratch []byte
    fileCount, logicalBytes := 0, int64(0)
    started := time.Now()
    mark := func(event string) {
        fmt.Println("ORDER_WALK", event, fileCount, logicalBytes, time.Since(started).Nanoseconds())
    }
    mark("begin")''')
            content = replace_once(content, 'return v, nil', '''fileCount++
        logicalBytes += v.Size
        if fileCount%4096 == 0 {
            mark("progress")
        }
        return v, nil''')
            content = replace_once(content, 'w.coldJournal = nil', '''mark("release")
        w.coldJournal = nil''')
        path = work / name
        path.write_text(content)
        overlays[str(target)] = str(path)
    overlay = work / "overlay.json"
    overlay.write_text(json.dumps({"Replace": overlays}, indent=2))
    return overlay


def usage(pid):
    fields = (ctypes.c_uint64 * 20)()
    if ctypes.CDLL("libproc.dylib").proc_pid_rusage(pid, 2, ctypes.byref(fields)) != 0:
        raise RuntimeError("proc_pid_rusage failed")
    return {"rss": fields[8], "footprint": fields[9], "disk_read": fields[18], "disk_write": fields[19]}


def measure(exe, src, env, size, variant, turn):
    args = [str(exe), "-test.run=^TestAuditHistoryOrder$", "-test.v"]
    runtime = dict(env, AUDIT_CASES="http.workflow", AUDIT_SAMPLES="1", AUDIT_SIZE=str(size), AUDIT_IPC="1")
    record = {"variant": variant, "turn": turn, "size": size, "started": time.time(),
              "walk": [], "points": {}, "load": list(os.getloadavg())}
    count = 0
    with subprocess.Popen(args, cwd=src / "internal/console", env=runtime, text=True, bufsize=1,
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT) as proc:
        try:
            for line in proc.stdout:
                if line.startswith("AUDITPOINT "):
                    _, key, opening = line.split()
                    record["points"][key + ("_begin" if opening == "true" else "_end")] = usage(proc.pid)
                    proc.stdin.write("!")
                    proc.stdin.flush()
                elif line.startswith("ORDER_WALK "):
                    _, phase, files, logical_bytes, elapsed = line.split()
                    record["walk"].append(dict(phase=phase, files=int(files), logical_bytes=int(logical_bytes),
                                               elapsed_ns=int(elapsed), **usage(proc.pid)))
                elif line.startswith("ORDER_RESULT "):
                    record.update(json.loads(line.split(" ", 1)[1]))
                    count += 1
                elif "--- FAIL" in line or "panic:" in line:
                    print(line.strip(), flush=True)
        except BaseException:
            proc.kill()
            raise
        if proc.wait() != 0 or count != 1:
            raise RuntimeError("probe failed or receipt missing")
    if record["outcome"] == "ok":
        completed = [p for p in record["walk"] if p["phase"] == "release"]
        if len(completed) != 1 or completed[0]["files"] != size:
            raise RuntimeError("no single versioned walk; diagnose fallback or retry before attributing a speedup")
    return record


def offline_env(src):
    keep = ("PATH", "LANG", "LC_ALL", "GOPATH", "GOMODCACHE", "GOCACHE", "GOTOOLCHAIN", "GOEXPERIMENT")
    env = {k: os.environ[k] for k in keep if k in os.environ}
    env.update(GOPROXY="off", GOVCS="*:off", GOWORK="off", GOMAXPROCS="3", GOFLAGS="-p=2",
               GOGC="100", TZ="UTC")
    missing = [k for k in ("GOPATH", "GOMODCACHE", "GOCACHE") if not env.get(k)]
    if missing:
        info = subprocess.check_output(["go", "env", "-json", *missing], cwd=src,
                                       env=dict(env, HOME=str(Path.home())), text=True)
        env.update(json.loads(info))
    return env


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--src", type=Path, required=True, help="stage19 snapshot")
    parser.add_argument("--probes", type=Path, required=True, help="audit probes directory")
    parser.add_argument("--size", type=int, choices=[100, 1000, 10000, 100000], default=10000)
    parser.add_argument("--order", choices=["A", "B", "AB", "BA", "ABBA", "BAAB", "ABBABAAB"], default="ABBA")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--check-only", action="store_true", help="verify sources and temporary patch, no Go invocation")
    mode.add_argument("--prepare-only", type=Path, help="save diagnostic overlays to a new directory, no Go invocation")
    mode.add_argument("--out", type=Path, help="new output JSONL for actual measurements")
    args = parser.parse_args()
    os.umask(0o077)
    src, probes = args.src.resolve(), args.probes.resolve()
    verify_inputs(src, probes)
    variants = {"A": "base", "B": "directory"}
    if args.prepare_only:
        root = args.prepare_only.resolve()
        root.mkdir(parents=True, exist_ok=False)
        for variant in variants.values():
            prepare(src, probes, variant, root / variant)
        return
    if args.check_only:
        with tempfile.TemporaryDirectory(prefix="history-order-check-") as tmp:
            for variant in variants.values():
                prepare(src, probes, variant, Path(tmp).resolve() / variant)
            verify_inputs(src, probes)
            print("source, fixture, patch and overlay checks passed")
        return
    if os.uname().sysname != "Darwin":
        parser.error("measurements require macOS")
    env = offline_env(src)
    output = args.out.resolve()
    with tempfile.TemporaryDirectory(prefix="history-review-", dir=output.parent) as tmp, output.open("x") as fp:
        work = Path(tmp).resolve()
        env.update(HOME=str(work), TMPDIR=str(work) + os.sep, XDG_CACHE_HOME=str(work / "cache"))
        bins = {}
        for variant in variants.values():
            overlay = prepare(src, probes, variant, work / variant)
            exe = work / (variant + ".test")
            subprocess.run(["go", "test", "-mod=readonly", "-c", "-overlay=" + str(overlay), "-o", str(exe),
                            "./internal/console"], cwd=src, env=env, check=True)
            bins[variant] = (exe, hashlib.sha256(exe.read_bytes()).hexdigest())
        verify_inputs(src, probes)
        for turn, side in enumerate(args.order, 1):
            variant = variants[side]
            exe, binary = bins[variant]
            row = measure(exe, src, env, args.size, variant, turn)
            row.update(binary=binary)
            fp.write(json.dumps(row, separators=(",", ":")) + "\n")
            fp.flush()
            last = row["walk"][-1] if row["walk"] else {}
            print(turn, variant, row["outcome"], row.get("history_ns"), last.get("files"), flush=True)
        verify_inputs(src, probes)


if __name__ == "__main__":
    main()
