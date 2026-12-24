#!/usr/bin/env python3
"""Reproduce six local failure cases against unmodified inventory source."""
import argparse
import os
from pathlib import Path
import subprocess
import sys
import tempfile

from multi_import import HERE, build


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--src", type=Path, required=True)
    p.add_argument("--temp-parent", type=Path, default=Path(tempfile.gettempdir()))
    args = p.parse_args()
    src, parent = args.src.resolve(), args.temp_parent.resolve()
    if sys.platform not in ("darwin", "linux") or parent == src or src in parent.parents:
        p.error("require macOS or Linux and a temporary directory outside the source tree")
    os.umask(0o077)
    parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="isolated-alias-", dir=parent) as name:
        work = Path(name)
        binary, env = build(src, work, {
            "inventory/zz_alias_faults_test.go": HERE / "alias_faults.gotxt",
            "privatefile/zz_alias_test_seam.go": HERE / "alias_seam.gotxt",
        }, int(os.environ.get("GOMAXPROCS", "4")))
        env["WRITE_NEXT_OK"] = "isolated"
        result = subprocess.run([str(binary), "-test.run=^TestWriteNextCases$", "-test.v", "-test.parallel=1"],
                                cwd=work, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        print(result.stdout, end="")
        if result.returncode or result.stdout.count("--- PASS: TestWriteNextCases/") != 6:
            raise SystemExit("missing or failed alias case")


if __name__ == "__main__":
    main()
