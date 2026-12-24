"""Compare conditional status reads against a temporary reverse-patch control."""
import argparse
import ctypes
import ctypes.util
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
FILES = ("run_recent.go", "status_validation.go", "target_status.go", "completion_test.go",
         "run_partial_test.go", "status_validation_test.go")
FILES = tuple(Path("internal/replenish") / f for f in FILES)


def signature(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def usage(pid):
    if sys.platform == "darwin":
        fields = (ctypes.c_uint64 * 20)()
        if ctypes.CDLL(ctypes.util.find_library("proc")).proc_pid_rusage(pid, 2, ctypes.byref(fields)) == 0:
            return dict(rss=fields[8], footprint=fields[9], disk_read=fields[18], disk_write=fields[19])
    elif sys.platform.startswith("linux"):
        path = Path(os.sep) / "proc" / str(pid) / "io"
        io = dict(x.split(": ", 1) for x in path.read_text().splitlines())
        return dict(disk_read=int(io["read_bytes"]), disk_write=int(io["write_bytes"]))
    return {}


def build(root, temp, env, side):
    files = {}
    if side == "base":
        for rel in FILES:
            dst = temp / rel
            dst.parent.mkdir(parents=True, exist_ok=True)
            dst.write_bytes((root / rel).read_bytes())
            files[str(root / rel)] = str(dst)
        subprocess.run(["git", "apply", "--reverse", str(HERE / "candidate.patch")],
                       cwd=temp, env=env, check=True)
        if any(signature(root / rel) == signature(temp / rel) for rel in FILES):
            raise RuntimeError("incomplete reverse control")
    for name in ("recent", "shared"):
        slot = root / "internal/console" / ("zz_audit_console_" + name + "_test.go")
        if slot.exists():
            raise FileExistsError(slot)
        files[str(slot)] = str(HERE / (name + ".gotxt"))
    overlay = temp / (side + ".json")
    overlay.write_text(json.dumps({"Replace": files}))
    binary = temp / (side + ".test")
    subprocess.run(["go", "test", "-mod=readonly", "-c", "-overlay=" + str(overlay), "-o", str(binary),
                    "./internal/console"], cwd=root, env=env, check=True)
    return binary


def measure(binary, temp, env, dest, n, count, group, side, plain):
    md = dict(variant=side, round=group, test="Recent", split=False, procs=env["GOMAXPROCS"],
              start=time.time(), load=os.getloadavg())
    settings = dict(env, AUDIT_BATCH_READ="1", AUDIT_SIZE=str(n), AUDIT_SAMPLES=str(count),
                    AUDIT_CASES="plain.*" if plain else "", AUDIT_IPC="1")
    rows, before, after = {}, {}, {}
    checks = None
    with subprocess.Popen([str(binary), "-test.run=^TestAuditRecent$", "-test.v"], cwd=temp, env=settings,
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT, stdin=subprocess.PIPE,
                          text=True, bufsize=1) as proc:
        try:
            for line in proc.stdout:
                if line.startswith("AUDITPOINT "):
                    _, case, start = line.split()
                    (before if start == "true" else after)[case] = usage(proc.pid)
                    proc.stdin.write("!")
                    proc.stdin.flush()
                elif line.startswith("AUDIT "):
                    r = json.loads(line[6:])
                    case = r["case"]
                    if len(r["ns"]) != count or r["size"] != n or case in rows:
                        raise RuntimeError("inconsistent sample")
                    rows[case] = dict(r, **md, begin=before[case], end=after[case])
                elif line.startswith("AUDITHTTP "):
                    checks = dict(md, kind="AUDITHTTP", size=n, values=json.loads(line.split(" ", 1)[1]))
                else:
                    print(line.rstrip(), file=sys.stderr)
            if proc.wait() or len(rows) != (3 if plain else 7) or checks is None:
                raise RuntimeError("incomplete HTTP experiment")
        finally:
            if proc.poll() is None:
                proc.terminate()
    for r in [*rows.values(), checks]:
        dest.write(json.dumps(r, separators=(",", ":")) + "\n")
    dest.flush()
    return checks["values"]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repo", type=Path, help="project containing the status change")
    parser.add_argument("output", type=Path, help="new result directory")
    parser.add_argument("--smoke", action="store_true")
    args = parser.parse_args()
    root, out = args.repo.resolve(), args.output.resolve()
    if not (root / "go.mod").read_text().startswith("module tosub2-go-port\n"):
        raise ValueError("unexpected project root")
    os.umask(0o077)
    out.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "AUDIT_", "GIT_"))}
    env.update(GOPROXY="off", GOWORK="off", GOFLAGS="-p=3", GOMAXPROCS="4", GOGC="100", TZ="UTC")
    info = json.loads(subprocess.check_output(["go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH",
                                              "GOOS", "GOARCH", "GOVERSION"], cwd=root, env=env))
    env.update({key: info[key] for key in ("GOCACHE", "GOMODCACHE", "GOPATH")})
    with tempfile.TemporaryDirectory(prefix="journal-status-") as work:
        temp = Path(work).resolve()
        env.update(HOME=str(temp), TMPDIR=str(temp) + os.sep, XDG_CACHE_HOME=str(temp / "cache"))
        binaries = {side: build(root, temp, env, side) for side in ("base", "candidate")}
        manifest = {side: {str(rel): signature(directory / rel) for rel in FILES}
                    for side, directory in (("base", temp), ("candidate", root))}
        manifest.update({key: info[key] for key in ("GOOS", "GOARCH", "GOVERSION")})
        (out / "sources.json").write_text(json.dumps(manifest, indent=2) + "\n")
        for plain, matrix in [(False, [(100, 50), (1000, 24), (10000, 9), (100000, 4)]),
                              (True, [(100, 350), (100000, 16)])]:
            if args.smoke:
                matrix = [(100, 2)]
            with (out / ("plain.jsonl" if plain else "results.jsonl")).open("x") as dest:
                for offset in range(2):
                    for n, count in matrix:
                        order = ["base", "candidate"] if not offset else ["candidate", "base"]
                        group = 1 + offset + int(plain) * 2
                        a, b = [measure(binaries[x], temp, env, dest, n, count, group, x, plain) for x in order]
                        if a != b:
                            raise RuntimeError("HTTP evidence changed across variants")
        if any(signature(root / p) != manifest["candidate"][str(p)] for p in FILES):
            raise RuntimeError("source changed during run")


if __name__ == "__main__":
    main()
