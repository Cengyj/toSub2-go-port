#!/usr/bin/env python3
"""Pack compare.sh outputs in run order without changing benchmark lines."""
import json
from pathlib import Path
import sys


def pack(dirs):
    raw = {}
    order = []
    for directory in dirs:
        environment = (directory / "environment.txt").read_text()
        if raw.setdefault("environment.txt", environment) != environment:
            raise ValueError("different Go toolchains or targets")
        for line in (directory / "order.txt").read_text().splitlines():
            tag, number, side = line.split()
            name = f"{tag}-{number}-{side}.txt"
            if not tag.isalpha() or not number.isdecimal() or side not in ("old", "new") or name in raw:
                raise ValueError("unexpected or duplicate sample")
            contents = (directory / name).read_text()
            if "\nPASS\n" not in contents or "SKIP" in contents or "FAIL" in contents:
                raise ValueError("incomplete sample " + name)
            raw[name] = contents
            order.append(line)
    raw["order.txt"] = "\n".join(order) + "\n"
    return raw


if __name__ == "__main__":
    if len(sys.argv) < 2:
        raise SystemExit("usage: archive.py RESULTS_DIRECTORY [EXTENDED_RESULTS_DIRECTORY]")
    print(json.dumps(pack(map(Path, sys.argv[1:])), indent=2))
