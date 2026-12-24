"""Darwin-only recovery check using the same generated history and an unsupported directory entry."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from types import ModuleType

import trial

HERE = Path(__file__).resolve().parent
VERSIONS = ("sparse", "spans", "single")
FIXTURE = "zz_audit_first_stream_overflow_test.go"


def check(ok, label):
    if not ok:
        raise ValueError(label)


def replace(path, old, new):
    code = path.read_text()
    check(code.count(old) == 1, "fixture drift " + path.name)
    path.write_text(code.replace(old, new))


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def prepare(src, patch, work, version):
    generated = work / "generated"
    generated.mkdir()
    trial.prepare(HERE.parent / "history-overflow", generated)
    test = generated / "overflow.gotxt"
    replace(test, "\t\tidx := s.history[target]", '''\t\tidx := s.history[target]
        if stage == "fallback" {
            if idx != prev || overflowOpens != len(order) || prev != nil && (prev.seal != seal || !prev.valid(target)) {
                t.Fatal("unexpected fallback publication or count", prev == nil, idx == prev, overflowOpens)
            }
            t.Logf("FALLBACK size=%d warm=%v bodies=%d digest=%x", total, prev != nil, overflowOpens, sha256.Sum256(raw))
            return
        }''')
    replace(test, "\tpages := func(stage string)", '''\tfallback := func() {
        t.Helper()
        dir := s.runDir(target)
        marker := filepath.Join(dir, "non-journal-directory")
        if err := os.Mkdir(marker, 0700); err != nil {
            t.Fatal(err)
        }
        err := walkRunFiles(t.Context(), dir, func(_ []byte, _ runVersion) error { return nil })
        if err != errRunWalkUnsupported {
            t.Fatal("bulk walk unexpectedly supported", err)
        }
        query("fallback", 1, -1, 0)
        if err := os.Remove(marker); err != nil {
            t.Fatal(err)
        }
    }
    pages := func(stage string)''')
    replace(test, '\tquery("cold", 1, -1, 0)', '\tfallback()\n\tquery("cold", 1, -1, 0)')
    replace(test, '\t\tquery(stage, 1, group, commitNS)',
            '\t\tif revision == 1 {\n\t\t\tfallback()\n\t\t}\n\t\tquery(stage, 1, group, commitNS)')
    script = generated / "run.py"
    if version == "single":
        (generated / "full-spans.patch").write_bytes(
            (HERE.parent / "history-single-spans" / "single-spans.patch").read_bytes())
        replace(script, "{'run_ranges.go'})] if variant",
                "{'run_order.go','run_ranges.go','run_merge.go'})] if variant")
    module = ModuleType("overlay")
    module.__file__ = str(script)
    exec(compile(script.read_text(), script.name, "exec"), module.__dict__)
    spec, files = module.prepare(src, patch, work / "overlay", "sparse" if version == "sparse" else "spans")
    check(files[FIXTURE] == digest(test), "different test")
    return spec, files


def verify(data, programs, results):
    reference = None
    for version in VERSIONS:
        record = programs[version]
        check(record["files"] == data[version] and re.fullmatch("[a-f0-9]{64}", record["binary"]), "binary info")
        text = (results / (version + ".txt")).read_text()
        check("FAIL" not in text and "SKIP" not in text and "--- PASS: TestHistoryFirstStreamOverflowAudit " in text
              and text.rstrip().endswith("PASS"), "test status")
        fallback = re.findall(r"FALLBACK size=(\d+) warm=(\w+) bodies=(\d+) digest=(\w+)", text)
        points = [json.loads(row[9:]) for row in text.splitlines() if row.startswith("OVERFLOW ")]
        check(len(points) == 16 and len(fallback) == 2, "coverage")
        check([p["Stage"] for p in points] == ["cold"] + ["before"] * 3 + ["first-loss"] + ["after"] * 3
              + ["more"] + ["grown"] * 3 + ["other"] + ["final"] * 3, "stages")
        for (count, warm, opened, sha), n, mode, st in zip(fallback, (39219, 39220), ("false", "true"), ("cold", "first-loss")):
            point, = [p for p in points if p["Stage"] == st]
            check((count, warm, opened) == (str(n), mode, str(n)), "fallback count")
            check(point["Total"] == n and point["Digest"] == sha and point["Page"] == 1, "recovered page")
            check(point["Ranges"] == (version != "sparse") and 0 < point["IndexBytes"] <= 352 << 10, "index")
        current = [tuple(p[k] for k in ("Stage", "Total", "Page", "Returned", "Digest")) for p in points]
        check(reference is None or reference == current, "page difference")
        reference = current
    print("verified 6 fallback queries and 48 indexed queries in three processes")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--src", required=True, type=Path)
    parser.add_argument("--sparse", type=Path, default=HERE.parent / "history-spans" / "sparse.patch")
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--verify", action="store_true")
    parser.add_argument("--prepare", action="store_true")
    args = parser.parse_args()
    src = args.src.resolve(strict=True)
    patch = args.sparse.resolve(strict=True)
    results = args.out.resolve()
    os.umask(0o077)
    files, programs = {}, {}
    if not args.verify and not args.prepare:
        check(sys.platform == "darwin", "requires Darwin bulk enumeration")
        results.mkdir()
    with tempfile.TemporaryDirectory() as td:
        folder = Path(td)
        for version in VERSIONS:
            work = folder / version
            work.mkdir()
            spec, files[version] = prepare(src, patch, work, version)
            if args.prepare or args.verify:
                continue
            env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "SUB2API_", "OVERFLOW_", "AUDIT_"))}
            env.update(GOWORK="off", GOPROXY="off", GOMAXPROCS="4", GOGC="100", TZ="UTC", GOFLAGS="-p=2",
                       OVERFLOW_MODE="normal", OVERFLOW_APPEND="2",
                       OVERFLOW_VARIANT="sparse" if version == "sparse" else "spans")
            for key in ("GOCACHE", "GOPATH", "GOMODCACHE"):
                env[key] = subprocess.check_output(["go", "env", key], cwd=src, env=env, text=True).strip()
            env.update(HOME=str(work), TMPDIR=str(work) + "/")
            binary = work / "recovery.test"
            subprocess.run(["go", "test", "-mod=readonly", "-c", "-overlay=" + str(spec), "-o", str(binary),
                            "./internal/replenish"], cwd=src, env=env, check=True)
            programs[version] = dict(files=files[version], binary=digest(binary))
            with (results / (version + ".txt")).open("x") as f:
                subprocess.run([str(binary), "-test.run=^TestHistoryFirstStreamOverflowAudit$", "-test.v", "-test.timeout=5m"],
                               cwd=src / "internal/replenish", env=env, stdout=f, stderr=subprocess.STDOUT, check=True)
            print(version, "passed", flush=True)
    check(len(set(row[FIXTURE] for row in files.values())) == 1, "unequal fixtures")
    if args.prepare:
        print("three overlays prepared")
        return
    path = results / "programs.json"
    if not args.verify:
        path.write_text(json.dumps(programs, indent=2, sort_keys=True) + "\n")
    verify(files, json.loads(path.read_text()), results)


if __name__ == "__main__":
    main()
