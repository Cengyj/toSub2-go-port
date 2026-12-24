#!/usr/bin/env python3
"""Export completed Go top-level cases without test output or parameter values.

Accept one or more GROUP=FILE arguments, where FILE is the output from go test
-json. Subtest names can contain fixture inputs and are deliberately omitted.
"""
import csv
import json
from pathlib import Path
import re
import sys


def cases(name, source):
    if not re.fullmatch(r"[a-z0-9-]+", name):
        raise SystemExit("expected a short group name")
    seen = 0
    with source.open() as handle:
        for line in handle:
            event = json.loads(line)
            test = event.get("Test", "")
            if not test or "/" in test or event["Action"] not in {"pass", "fail", "skip"}:
                continue
            pkg = event["Package"].removeprefix("tosub2-go-port/")
            if not re.fullmatch(r"[A-Za-z0-9_./-]+", pkg) or not test.isidentifier():
                raise SystemExit("invalid package or test name")
            seen += 1
            yield name, pkg, test, event["Action"], event.get("Elapsed", 0)
    if not seen:
        raise SystemExit(f"no top-level results for {name}")


if __name__ == "__main__":
    if len(sys.argv) == 1:
        raise SystemExit("usage: test-events.py GROUP=FILE ...")
    out = csv.writer(sys.stdout, delimiter="\t", lineterminator="\n")
    out.writerow(["group", "package", "test", "result", "elapsed_s"])
    for arg in sys.argv[1:]:
        group, path = arg.split("=", 1)
        out.writerows(cases(group, Path(path)))
