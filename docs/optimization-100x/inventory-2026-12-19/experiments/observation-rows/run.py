#!/usr/bin/env python3
"""Offline comparison of observation ownership, without editing either source tree."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
FILES = ("internal/inventoryremote/types.go", "internal/replenish/service.go", "internal/replenish/source.go")


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def invoke(args, cwd, env):
    p = subprocess.run(args, cwd=cwd, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if p.returncode:
        raise RuntimeError(p.stdout)
    return p.stdout


def sources(root, tmp, env):
    # Apply the exact reverse patch only to three disposable copies. Go's
    # overlay supplies these to build A while both sides use the same checkout.
    for rel in FILES:
        dest = tmp / rel
        dest.parent.mkdir(exist_ok=True, parents=True)
        dest.write_bytes((root / rel).read_bytes())
    invoke(["patch", "-f", "-R", "-F", "0", "-p1", "-i", str(HERE / "ownership.patch")], tmp, env)
    if any(sha(root / rel) == sha(tmp / rel) for rel in FILES):
        raise ValueError("incomplete ownership control")
    return {str(root / rel): str(tmp / rel) for rel in FILES}


def build(root, tmp, env, control, side, race=False):
    overlay = tmp / (side + ".json")
    replacements = dict(control if side == "A" else {})
    for name in ("owned", "interleave", "shared"):
        src = root / "internal/replenish" / ("zz_observe_" + name + "_test.go")
        if src.exists():
            raise FileExistsError(src)
        replacements[str(src)] = str(HERE / (name + ".gotxt"))
    overlay.write_text(json.dumps({"Replace": replacements}))
    binary = tmp / (side + (".race" if race else "") + ".test")
    invoke(["go", "test", "-c", "-mod=readonly", "-o", str(binary), "-overlay=" + str(overlay)]
           + (["-race"] if race else []) + ["./internal/replenish"], root, env)
    return binary, sha(binary)


def batch(bins, tmp, env, out, matrix, order):
    with out.open("x") as data:
        for n, samples in matrix:
            for turn, side in enumerate(order, 1):
                binary, digest = bins[side]
                result = invoke([str(binary), "-test.run=^TestAuditOwned$", "-test.v"], tmp,
                                dict(env, AUDIT_SAMPLES=str(samples), AUDIT_SIZE=str(n)))
                rows = {}
                for line in result.splitlines():
                    tag, _, raw = line.partition(" ")
                    if tag == "AUDIT":
                        row = json.loads(raw)
                        rows[row["case"]] = row
                    elif tag == "AUDITHTTP":
                        row = json.loads(raw)
                        rows[row["case"]].update(row)
                if len(rows) != 4:
                    raise RuntimeError(result)
                for row in rows.values():
                    if row["writes"] or row["gets"] != n // 100 * samples or row["body_bytes"] != row["bytes"]:
                        raise ValueError("HTTP accounting")
                    row.update(side=side, turn=turn, binary=digest)
                    data.write(json.dumps(row, separators=(",", ":")) + "\n")
                data.flush()
            print(out.name, n, "verified", flush=True)


def take(proc, tag):
    proc.stdin.write("!")
    proc.stdin.flush()
    lines = []
    for line in proc.stdout:
        if line.startswith(tag):
            return [int(s) for s in line.split()[1:]]
        lines.append(line)
    raise RuntimeError((tag, proc.wait(), "".join(lines)))


def paced(bins, tmp, env, out, order, cases):
    samples = order.count("A")
    with out.open("x") as data:
        for scope, created in cases:
            case = "owned." + scope + (".created" if created == "yes" else ".missing")
            procs = {}
            try:
                for side, (binary, _) in bins.items():
                    home = tmp / side
                    home.mkdir(exist_ok=True)
                    e = dict(env, AUDIT_SIZE="100", AUDIT_SAMPLES=str(samples), SELECT_CREATED=created,
                             SELECT_SCOPE=scope, HOME=str(home), TMPDIR=str(home) + os.sep)
                    procs[side] = subprocess.Popen(
                        [str(binary), "-test.run=^TestOwnedInterleave$", "-test.v"], cwd=home, env=e,
                        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, bufsize=1)
                    take(procs[side], "OWNREADY")
                rows = {"A": [], "B": []}
                for turn, side in enumerate(order, 1):
                    ns, cpu, allocated, objects, gc = take(procs[side], "OWNSAMPLE")
                    rows[side].append(dict(side=side, case=case, turn=turn, ns=ns, cpu=cpu,
                                           allocated=allocated, objects=objects, gc=gc))
                for side, proc in procs.items():
                    size, gets, writes, body = take(proc, "OWNEND")
                    # Drain test output, including cleanup failures, before accepting a sample.
                    remaining = proc.stdout.read()
                    if proc.wait() or gets != samples + 3 or writes:
                        raise RuntimeError((case, side, gets, writes, remaining))
                    row = dict(case=case, side=side, order=order, warm=3, rows=rows[side], sha=bins[side][1],
                               saved=size, gets=gets, mutations=writes, bytes=body)
                    data.write(json.dumps(row, separators=(",", ":")) + "\n")
                data.flush()
                print(out.name, case, "verified", flush=True)
            finally:
                for proc in procs.values():
                    if proc.poll() is None:
                        proc.terminate()
                        proc.wait()
                    proc.stdin.close()
                    proc.stdout.close()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("repo", type=Path, help="project root with ownership change")
    p.add_argument("output", type=Path, help="new directory for raw results")
    p.add_argument("--smoke", action="store_true", help="only check both adapters and test drivers")
    p.add_argument("--race", action="store_true", help="also run B isolation tests with the Go race detector")
    args = p.parse_args()
    os.umask(0o077)
    root, out = args.repo.resolve(), args.output.resolve()
    if not (root / "go.mod").read_text().startswith("module tosub2-go-port\n"):
        raise ValueError("invalid project root")
    out.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "AUDIT_", "SELECT_", "GIT_"))}
    env.update(GOPROXY="off", GOWORK="off", GOFLAGS="-p=2", GOMAXPROCS="4", GOGC="100", TZ="UTC")
    # Resolve the installed Go toolchain and offline caches before isolating HOME.
    cache = json.loads(invoke(["go", "env", "-json", "GOCACHE", "GOPATH", "GOMODCACHE", "GOVERSION",
                               "GOARCH", "GOOS"], root, env))
    env.update({k: cache[k] for k in ("GOCACHE", "GOPATH", "GOMODCACHE")})
    with tempfile.TemporaryDirectory(prefix="observe-ab-") as work:
        tmp = Path(work).resolve()
        env.update(HOME=work, TMPDIR=work + os.sep, XDG_CACHE_HOME=str(tmp / "cache"))
        control = sources(root, tmp, env)
        versions = {side: {rel: sha(base / rel) for rel in FILES} for side, base in (("A", tmp), ("B", root))}
        versions.update({k: cache[k] for k in ("GOVERSION", "GOARCH", "GOOS")})
        (out / "sources.json").write_text(json.dumps(versions, indent=2) + "\n")
        bins = {side: build(root, tmp, env, control, side) for side in "AB"}
        for binary, _ in bins.values():
            invoke([str(binary), "-test.run=^Test(OwnedAdapterIsolation|AuditOwned)$", "-test.v"], tmp,
                   dict(env, AUDIT_SIZE="100", AUDIT_SAMPLES="1"))
        print("isolated adapters and batch smoke checks passed", flush=True)
        cases = [(scope, created) for scope in ("all", "project") for created in ("no", "yes")]
        if args.smoke:
            paced(bins, tmp, env, out / "smoke.jsonl", "ABBABAAB", [("project", "no")])
        else:
            batch(bins, tmp, env, out / "timings.jsonl", [(100, 8), (10000, 3)], "ABBA")
            batch(bins, tmp, env, out / "small.jsonl", [(100, 12)], "BAABABBABAABABBA")
            paced(bins, tmp, env, out / "interleave.jsonl", "ABBABAAB" * 16, cases)
            paced(bins, tmp, env, out / "tail.jsonl", "BAABABBA" * 64, [("project", "no")])
        if args.race:
            binary, _ = build(root, tmp, env, control, "B", race=True)
            invoke([str(binary), "-test.run=^TestOwnedAdapterIsolation$", "-test.v"], tmp, env)
            print("candidate ownership race checks passed", flush=True)
        for rel, digest in versions["B"].items():
            if sha(root / rel) != digest:
                raise ValueError("source changed during run")


if __name__ == "__main__":
    main()
