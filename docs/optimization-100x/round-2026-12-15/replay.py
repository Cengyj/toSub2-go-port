#!/usr/bin/env python3
"""Recreate the original dirty sources or revert only this round.

Run from the candidate root. All modes require a new destination outside it.
'baseline', 'bench' and 'before-buffer' only write the new directory.
'before-buffer' restores the measured version before the last inventory change.
'restore' also updates
the explicitly listed working files after verifying both revisions and saving
the candidate files. No Git index, branch, credentials or data are changed.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
FILES = json.loads((HERE / "changes.json").read_text())
BEFORE_BUFFER = {
    "internal/inventory/repository.go": "c26f54fa8226580321796335ca7715d58826e8954e958458ccfcd4bbda0082aa",
    "internal/inventory/list_read_test.go": None,
}


def check(root, version):
    for name, entry in FILES.items():
        p = root / name
        if p.is_symlink() or p.resolve() != p or (p.exists() and not p.is_file()):
            raise SystemExit(f"unsafe path {name}")
        got = hashlib.sha256(p.read_bytes()).hexdigest() if p.exists() else None
        expected = BEFORE_BUFFER.get(name, entry["after"]) if version == "before-buffer" else entry[version]
        if got != expected:
            raise SystemExit(f"unexpected {version} content for {name}, stopping")


def copy_source(root, out):
    exclude = shutil.ignore_patterns(".DS_Store", ".local-run", ".git", "node_modules")
    for directory in ("cmd", "internal", "scripts", "web"):
        shutil.copytree(root / directory, out / directory, symlinks=True, ignore=exclude)
    for name in ("go.mod", "go.sum", "Makefile"):
        shutil.copy2(root / name, out / name)


def prepare(root, out, fixtures, before_buffer=False):
    copy_source(root, out)
    check(out, "after")
    env = dict(os.environ, PWD=str(out), GOPROXY="off", GOTELEMETRY="off")
    # Do not allow an inherited Git environment to redirect patch application.
    for name in list(env):
        if name.startswith("GIT_"):
            del env[name]

    def run(*args):
        subprocess.run(args, cwd=out, env=env, check=True)

    patch = str(HERE / ("before-list-buffer.patch" if before_buffer else "rollback.patch"))
    run("git", "apply", "--unidiff-zero", "--check", patch)
    run("git", "apply", "--unidiff-zero", patch)
    if before_buffer:
        (out / "internal/inventory/list_read_test.go").unlink()
        run("go", "run", "./cmd/build-web", "-check")
        check(out, "before-buffer")
        return
    for name, info in FILES.items():
        if info["before"] is None and not info.get("generated"):
            (out / name).unlink()
    run("make", "frontend")
    run("go", "run", "./cmd/build-web", "-check")
    check(out, "before")
    if fixtures:
        for name, info in FILES.items():
            if info.get("fixture"):
                shutil.copy2(root / name, out / name)


def install(root, before, backup):
    # Recheck before any live write. Back up all affected candidate files
    # first. Replace files atomically, then retire only the listed additions.
    check(root, "after")
    for name, entry in FILES.items():
        if entry["after"] is not None:
            (backup / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(root / name, backup / name)
    check(backup, "after")
    check(root, "after")
    for name, entry in FILES.items():
        if entry["before"] is None:
            continue
        dest = root / name
        with tempfile.TemporaryDirectory(dir=dest.parent) as tmp:
            staged = Path(tmp) / dest.name
            shutil.copy2(before / name, staged)
            os.replace(staged, dest)
    for name, entry in FILES.items():
        if entry["before"] is None:
            (root / name).unlink()
    check(root, "before")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=["baseline", "bench", "before-buffer", "restore"])
    parser.add_argument("destination", type=Path, help="new directory outside the source tree")
    args = parser.parse_args()
    root, out = Path.cwd(), args.destination.resolve()
    if out == root or root in out.parents:
        parser.error("choose a new directory outside the source tree")
    check(root, "after")
    out.mkdir(mode=0o700)
    if args.mode == "restore":
        with tempfile.TemporaryDirectory(dir=out) as tmp:
            before = Path(tmp)
            prepare(root, before, False)
            install(root, before, out)
    else:
        prepare(root, out, args.mode == "bench", args.mode == "before-buffer")
    print(f"{args.mode} verified, {len(FILES)} paths")


if __name__ == "__main__":
    main()
