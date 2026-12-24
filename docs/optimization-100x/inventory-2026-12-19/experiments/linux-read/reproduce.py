#!/usr/bin/env python3
"""Copy source, apply the trial only to a copy, replay in a local Linux VM."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
PROBES = {"inventory": "inventory_read", "replenish": "replenish_history"}
DEFAULT_PROBES = "docs/optimization-100x/inventory-2026-12-19/probes"


def prepare(root, src, probes):
    git_env = {k:v for k,v in os.environ.items() if not k.startswith("GIT_")}
    git_env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                   GIT_CEILING_DIRECTORIES=str(root))
    git = ["git", "apply", "--no-index", "--whitespace=nowarn"]
    patch = str(HERE / "candidate.patch")
    for side in ("control", "candidate"):
        module = root / side
        module.mkdir()
        for name in ("go.mod", "go.sum"):
            shutil.copy2(src / name, module / name)
        shutil.copytree(src / "internal", module / "internal")
    check = subprocess.run(git+["--check", patch], cwd=root/"candidate",
                           stderr=subprocess.DEVNULL, env=git_env)
    if check.returncode == 0:
        subprocess.run(git+[patch], cwd=root/"candidate", check=True, env=git_env)
    else:
        subprocess.run(git+["--reverse", patch], cwd=root/"control", check=True, env=git_env)
    adapted = root / "adapted"
    adapted.mkdir()
    for name in ("shared", *PROBES.values()):
        shutil.copyfile(probes/(name+".gotxt"), adapted/(name+".gotxt"))
    subprocess.run(git+[str(HERE/"probe.patch")], cwd=adapted, check=True, env=git_env)
    for side in ("control", "candidate"):
        for pkg, source in PROBES.items():
            directory = root / side / "internal" / pkg
            shutil.copyfile(adapted/(source+".gotxt"), directory/"zz_linux_audit_test.go")
            shared = (adapted/"shared.gotxt").read_text().replace("package audit", "package "+pkg, 1)
            (directory/"zz_linux_audit_shared_test.go").write_text(shared)
    fingerprints = {}
    for name in json.loads((HERE/"sources.json").read_text()):
        fingerprints[name] = {}
        for side in ("control", "candidate"):
            path = root/side/name
            fingerprints[name][side] = hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else None
    return fingerprints


def compile_tests(src, work, env):
    deadline = time.monotonic() + 205
    for key in ("GOPATH", "GOMODCACHE", "GOCACHE"):
        env[key] = subprocess.check_output(["go", "env", key], cwd=src, env=env, text=True).strip()
    env.update(HOME=str(work), TMPDIR=str(work)+"/", GOOS="linux", GOARCH="arm64", CGO_ENABLED="0",
               GOMAXPROCS="3", GOGC="100", GOFLAGS="-p=2", GOPROXY="off", TZ="UTC")
    for side in ("control", "candidate"):
        packages = ("inventory", "replenish") if side=="control" else ("privatefile", "inventory", "replenish")
        for pkg in packages:
            print("compiling", side, pkg, flush=True)
            binary = work / (side+"-"+pkg+".test")
            subprocess.run(["go", "test", "-c", "-o", str(binary), "./internal/"+pkg],
                           cwd=work/side, env=env, check=True, timeout=max(.01, deadline-time.monotonic()))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--src", type=Path, required=True)
    parser.add_argument("--probes", type=Path)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--socket", type=Path, required=True)
    parser.add_argument("--prepare-only", action="store_true")
    args = parser.parse_args()
    os.umask(0o077)
    src, out, socket = args.src.resolve(), args.out.resolve(), args.socket.resolve()
    if not args.prepare_only and (not shutil.which("docker") or not socket.is_socket()):
        raise SystemExit("a local Docker Unix socket is required")
    out.mkdir(parents=True, exist_ok=False)
    env = {k:v for k,v in os.environ.items() if not k.startswith(("TOSUB2_", "DOCKER_", "AUDIT_"))}
    env["GOPROXY"] = "off"
    with tempfile.TemporaryDirectory(prefix="linux-read-pair-") as folder:
        work = Path(folder)
        sources = prepare(work, src, args.probes or src/DEFAULT_PROBES)
        (out/"sources.json").write_text(json.dumps(sources, indent=2)+"\n")
        if sources != json.loads((HERE/"sources.json").read_text()):
            print("Source hashes differ. This replay describes the supplied working tree.", flush=True)
        if args.prepare_only:
            return
        compile_tests(src, work, env)
        for options in (["--tag", "boundary", "--verify"], ["--tag", "formal", "--round", "1", "2"],
                        ["--tag", "formal", "--round", "3", "4"], ["--tag", "short", "--short"],
                        ["--tag", "tail", "--tail"]):
            subprocess.run([sys.executable, "-B", str(HERE/"linux_trial.py"), "--socket", str(socket),
                            "--binaries", str(work), "--out", str(out), *options], env=env, check=True)
    subprocess.run([sys.executable, "-B", str(HERE/"summarize.py"), "--logs", str(out), "--out", str(out)], check=True)


if __name__=="__main__":
    main()
