#!/usr/bin/env python3
"""Apply comparison patches only to new, isolated copies of the input source."""
import argparse
import os
from pathlib import Path
import shutil
import subprocess

cli = argparse.ArgumentParser(description=__doc__)
cli.add_argument("base", type=Path, help="source snapshot before these two experiments")
cli.add_argument("output", type=Path, help="new destination outside the source tree")
args = cli.parse_args()
root = args.base.resolve()
out = args.output.resolve()
if root in out.parents or out == root:
    raise SystemExit("output must be outside the source directory")
os.umask(0o077)
out.mkdir(parents=True, exist_ok=False)
patches = Path(__file__).resolve().parent / "patches"
variants = {"base": (), "depth": ("depth",), "lazy": ("depth", "lazy")}
for name, changes in variants.items():
    dest = out / name
    dest.mkdir()
    for filename in ("go.mod", "go.sum"):
        shutil.copyfile(root / filename, dest / filename)
    shutil.copytree(root / "internal", dest / "internal")
    for mode in changes:
        patch = patches / (mode + ".patch")
        subprocess.run(["git", "apply", "--no-index", "--whitespace=error", str(patch)], cwd=dest, check=True)
