"""Cold journal ABBA checks, reversing only the history changes in a Go overlay."""
import argparse
from pathlib import Path
import hashlib
import json
import os
import subprocess
import tempfile

DIR = Path(__file__).resolve().parent


def run(args, cwd, env):
    return subprocess.check_output(args, cwd=cwd, env=env, text=True)


def build(repo, temp, env, side, tiny=False):
    sources = {}
    if side == "base":
        paths = [line[6:] for line in (DIR / "history.patch").read_text().splitlines()
                 if line.startswith("--- a/")]
        # Files introduced by this patch do not exist in the control.
        # Omit them from the control build without touching the checkout.
        for chunk in (DIR / "history.patch").read_text().split("--- /dev/null\n+++ b/")[1:]:
            added = chunk.splitlines()[0]
            if not added.startswith("internal/replenish/") or ".." in added:
                raise ValueError("invalid added path")
            sources[str(repo / added)] = ""
        args = ["git", "apply", "--no-index", "--reverse"]
        for rel in paths:
            source, dest = repo / rel, temp / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_bytes(source.read_bytes())
            sources[str(source)] = str(dest)
            args.append("--include=" + rel)
        run(args + [str(DIR / "history.patch")], temp, env)
        # The trial introduced this import. Later snapshots also need it
        # for the directory safety flags in walkRunFiles, on both sides.
        darwin = temp / "internal/replenish/run_version_darwin.go"
        source = darwin.read_text()
        if "unix." in source and '"golang.org/x/sys/unix"' not in source:
            anchor = '\t"os"\n'
            if source.count(anchor) != 1:
                raise RuntimeError("unrecognized Darwin import block")
            darwin.write_text(source.replace(anchor, anchor + '\n\t"golang.org/x/sys/unix"\n'))
        if not paths or any((temp / p).read_bytes() == (repo / p).read_bytes() for p in paths):
            raise RuntimeError("incomplete control")
    if side in ("allcold","groupwise"):
        # The two designs differ only in the Darwin descriptor threshold.
        source = repo / "internal/replenish/run_index.go"
        row = source.read_text()
        choices = ["if old == nil && w.total " + cond + " {" for cond in ("> 0", "> 128", ">= 10", "> 9")]
        found = [s for s in choices if s in row]
        if len(found) != 1 or row.count(found[0]) != 1:
            raise RuntimeError("unrecognized descriptor threshold")
        override = temp / (side + ".go")
        override.write_text(row.replace(found[0], choices[int(side == "groupwise")]))
        sources[str(source)] = str(override)
    for name in ("tiny" if tiny else "history", "shared"):
        slot = repo / ("internal/replenish/zz_audit_cold_" + name + "_test.go")
        if slot.exists():
            raise FileExistsError(slot)
        sources[str(slot)] = str(DIR / (name + ".gotxt"))
    overlay = temp / (side + ".json")
    overlay.write_text(json.dumps({"Replace": sources}))
    binary = temp / (side + ".test")
    run(["go", "test", "-mod=readonly", "-c", "-overlay=" + str(overlay), "-o", str(binary),
         "./internal/replenish"], repo, env)
    return binary


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("repo", type=Path, help="checkout with the journal read and private file changes")
    p.add_argument("output", type=Path, help="new JSONL file")
    p.add_argument("--smoke", action="store_true", help="run a smaller correctness check")
    p.add_argument("--tiny", action="store_true", help="compare descriptor thresholds with 1, 10, 15 and 100 rows")
    cfg = p.parse_args()
    repo = cfg.repo.resolve()
    if not (repo / "go.mod").read_text().startswith("module tosub2-go-port\n"):
        raise ValueError("invalid project root")
    env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "AUDIT_", "GIT_"))}
    env.update(GOPROXY="off", GOWORK="off", GOFLAGS="-p=3", GOMAXPROCS="4", GOGC="100", TZ="UTC")
    info = json.loads(run(["go", "env", "-json", "GOOS", "GOVERSION", "GOARCH", "GOPATH", "GOMODCACHE",
                           "GOCACHE"], repo, env))
    if info["GOOS"] != "darwin":
        p.error("the descriptor comparison requires Darwin")
    env.update({k: info[k] for k in ("GOPATH", "GOMODCACHE", "GOCACHE")})
    size, samples = (240, 1) if cfg.smoke else (10000, 3)
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="cold-history-") as tmp, cfg.output.open("x") as output:
        temp = Path(tmp).resolve()
        env.update(HOME=tmp, TMPDIR=tmp + os.sep, XDG_CACHE_HOME=str(temp / "cache"),
                   AUDIT_SIZE=str(size), AUDIT_SAMPLES=str(samples), CREATE_FIXTURE="0")
        if cfg.tiny:
            sizes = (1, 10, 15, 100)
            orders = (("groupwise", "base", "allcold"), ("allcold", "groupwise", "base"),
                      ("base", "allcold", "groupwise"))
            bins = {v: build(repo, temp, env, v, tiny=True) for v in orders[0]}
            for n in sizes:
                count = 1 if cfg.smoke else (48 if n == 100 else 150)
                env.update(AUDIT_SIZE=str(n), AUDIT_SAMPLES=str(count), AUDIT_CASES="history.cold")
                for idx, order in enumerate(orders, 1):
                    for side in order:
                        log = run([str(bins[side]), "-test.run=^TestAuditHistory$", "-test.v"], temp, env)
                        rows = [json.loads(l[6:]) for l in log.splitlines() if l.startswith("AUDIT ")]
                        if len(rows) != 1 or rows[0]["case"] != "history.cold":
                            raise ValueError(log)
                        row = rows[0]
                        if row["size"] != n or len(row["ns"]) != count:
                            raise ValueError("wrong sample count")
                        row.update(variant=side, round=idx, go=info["GOVERSION"],
                                   arch=info["GOARCH"], procs=env["GOMAXPROCS"])
                        output.write(json.dumps(row, separators=(",", ":")) + "\n")
                    output.flush()
                    print("size", n, "turn", idx, "ok", flush=True)
            return
        bins = {v: build(repo, temp, env, v) for v in ("base", "candidate")}
        hashes = {v: hashlib.sha256(path.read_bytes()).hexdigest() for v, path in bins.items()}
        for group, order in enumerate(("ABBA", "BAAB"), 1):
            env.update(COLD_FIXTURE=str(temp / ("fixture-%d" % group)))
            test = ["-test.run=^TestAuditHistory$", "-test.v"]
            run([str(bins["base"]), *test], temp, dict(env, CREATE_FIXTURE="1"))
            for i, label in enumerate(order, 1):
                side = "base" if label == "A" else "candidate"
                log = run([str(bins[side]), *test], temp, env)
                rows = [json.loads(l[6:]) for l in log.splitlines() if l.startswith("AUDIT ")]
                if {r["case"] for r in rows} != {"history.cold", "history.cold-three", "history.first"}:
                    raise ValueError(log)
                for row in rows:
                    if row["size"] != size or len(row["ns"]) != samples:
                        raise ValueError("wrong sample count")
                    row.update(variant=side, round=group*10+i, binary=hashes[side], go=info["GOVERSION"],
                               arch=info["GOARCH"], procs=env["GOMAXPROCS"])
                    output.write(json.dumps(row, separators=(",", ":")) + "\n")
                output.flush()
                print("fixture", group, "turn", i, side, "ok", flush=True)


if __name__ == "__main__":
    main()
