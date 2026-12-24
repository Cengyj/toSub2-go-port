#!/usr/bin/env python3
"""Time alternating Linux inventory readers on one isolated synthetic dataset."""
import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time

HERE = Path(__file__).resolve().parent
SIDES = ("control", "path", "candidate")
PLATFORM = "linux/arm64"


def prepare(args, work):
    sys.path.insert(0, str(args.experiment.resolve()))
    from reproduce import prepare as base_prepare
    identities = base_prepare(work, args.src, args.probes)
    if identities != json.loads((args.experiment / "sources.json").read_text()):
        raise ValueError("Use the recorded stage17 snapshot to isolate this candidate")
    shutil.copytree(work / "control", work / "path")
    path = work / "path/internal/inventory/repository.go"
    source = path.read_text()
    left, right = source.split("func (r *Repository) cachedRecord(", 1)
    if right.count("path := r.itemPath(id)") != 1:
        raise ValueError("unexpected item path")
    right = right.replace("path := r.itemPath(id)",
                          'path := r.itemDirs[len(r.itemDirs)-1] + string(filepath.Separator) + id + ".json"')
    path.write_text(left + "func (r *Repository) cachedRecord(" + right)
    probe = (HERE / "trial.gotxt").read_text()
    if args.long:
        # Keep all three processes and their warm-up; only the two endpoints read timed blocks.
        for before, after in (
            ("const diagBlockSize = 32", "const diagBlockSize = 200"),
            ('{"control", "candidate"}, {"control", "path"}, {"path", "candidate"}', '{"control", "candidate"}'),
            ("for turn := range 20 {", "for turn := range 10 {"),
            ("if seq != 120 {", "if seq != 20 {"),
        ):
            if probe.count(before) != 1:
                raise ValueError("unexpected probe source")
            probe = probe.replace(before, after)
    for side in SIDES:
        (work / side / "internal/inventory/zz_linux_tail_test.go").write_text(probe)


def build(args, work, deadline):
    env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "DOCKER_", "AUDIT_"))}
    env["GOPROXY"] = "off"
    for key in ("GOCACHE", "GOPATH", "GOMODCACHE"):
        env[key] = subprocess.check_output(["go", "env", key], cwd=args.src, env=env, text=True).strip()
    env.update(HOME=str(work), TMPDIR=str(work)+"/", GOOS="linux", GOARCH="arm64",
               CGO_ENABLED="0", GOMAXPROCS="3", GOGC="100", GOFLAGS="-p=2", TZ="UTC")
    for side in SIDES:
        print("compile", side, flush=True)
        subprocess.run(["go", "test", "-c", "-o", str(work/(side+".test")), "./internal/inventory"],
                       cwd=work/side, check=True, env=env, timeout=max(.1, deadline-time.monotonic()))
    archive = work / "tests.tar"
    with tarfile.open(archive, "w") as tar:
        for name in ("tmp", "tests"):
            meta = tarfile.TarInfo(name)
            meta.type = tarfile.DIRTYPE
            meta.mode = 0o1777 if name == "tmp" else 0o555
            tar.addfile(meta)
        for side in SIDES:
            binary = work/(side+".test")
            meta = tarfile.TarInfo("tests/"+binary.name)
            meta.mode = 0o555
            meta.size = binary.stat().st_size
            with binary.open("rb") as fp:
                tar.addfile(meta, fp)
    return archive


def run(args, work, deadline):
    docker = shutil.which("docker")
    socket = args.socket.resolve()
    if not docker or not socket.is_socket():
        raise SystemExit("a local Docker Unix socket is required")
    prepare(args, work)
    archive = build(args, work, deadline)
    env = {"PATH": os.environ["PATH"], "HOME": str(work), "DOCKER_CONFIG": str(work/"client")}
    (work/"client").mkdir()

    def engine(*command, **opts):
        return subprocess.run([docker, "--host", "unix://"+str(socket), *command], env=env, **opts)

    nonce = "inventory-tail-" + secrets.token_hex(12)
    if deadline-time.monotonic() < 75:
        raise TimeoutError("insufficient time remaining for the paired run")
    with archive.open("rb") as fp:
        image = engine("image", "import", "--platform="+PLATFORM, "--message="+nonce, "-",
                       stdin=fp, stdout=subprocess.PIPE, check=True, timeout=30).stdout.decode().strip()
    if not re.fullmatch("sha256:[0-9a-f]{64}", image):
        raise RuntimeError("unexpected image import response")
    try:
        cmd = ["run", "--rm", "--name="+nonce, "--pull=never", "--platform="+PLATFORM,
               "--network=none", "--read-only", "--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=768m,mode=1777",
               "--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges",
               "--pids-limit=128", "--cpus=3", "--memory=1536m", "--memory-swap=1536m",
               "--log-driver=none", "--workdir=/tmp", "--env=HOME=/tmp", "--env=TMPDIR=/tmp",
               "--env=TZ=UTC", "--env=GOMAXPROCS=3", "--env=GOGC=100", "--env=SYNTHETIC_DIAG=1",
               "--entrypoint=/tests/control.test", image, "-test.v", "-test.timeout=175s",
               "-test.run=^TestTailSupervisor$"]
        try:
            print("start alternating blocks", flush=True)
            proc = engine(*cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                          timeout=min(185, deadline-time.monotonic()))
        except subprocess.TimeoutExpired:
            engine("container", "rm", "--force", nonce, timeout=8, check=False)
            raise
        lines = proc.stdout.splitlines()
        validation = "\n".join(line for line in lines if not line.startswith("BLOCK "))+"\n"
        (args.out/"test.txt").write_text(validation)
        print(validation, flush=True)
        if proc.returncode or "--- PASS: TestTailSupervisor " not in validation:
            raise RuntimeError("supervisor or worker failed")
        raw = "".join(line[6:]+"\n" for line in lines if line.startswith("BLOCK ")).encode()
        if len(raw.splitlines()) != (20 if args.long else 120):
            raise RuntimeError("incomplete experiment")
        (args.out/"blocks.jsonl.gz").write_bytes(gzip.compress(raw,mtime=0))
        (args.out/"blocks.jsonl.sha256").write_text(hashlib.sha256(raw).hexdigest()+"  blocks.jsonl\n")
    finally:
        engine("image", "rm", image, stdout=subprocess.DEVNULL, check=True, timeout=15)
        print("temporary test image removed", flush=True)


if __name__=="__main__":
    parser = argparse.ArgumentParser()
    for name in ("src", "experiment", "probes", "socket", "out"):
        parser.add_argument("--"+name, type=Path, required=True)
    parser.add_argument("--long",action="store_true",help="10 pairs of 200 consecutive exact searches")
    opts = parser.parse_args()
    os.umask(0o077)
    start = time.monotonic()
    opts.out.mkdir(parents=True, exist_ok=False)
    with tempfile.TemporaryDirectory(prefix="inventory-paired-tail-") as temporary:
        run(opts, Path(temporary), start+205)
    print("total seconds",round(time.monotonic()-start,2))
