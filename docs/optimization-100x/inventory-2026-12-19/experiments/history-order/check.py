"""Offline parser checks only. In-memory mutations never enter result files."""
from copy import deepcopy
import json
from pathlib import Path

from summarize import render, validate


def require(ok):
    if not ok:
        raise RuntimeError("unexpected offline validation result")


def reject(rows, order="AB"):
    try:
        validate(rows, order, 100)
    except ValueError:
        return
    raise RuntimeError("invalid record accepted")


def main():
    evidence = Path(__file__).resolve().parent / "evidence"
    rows = [json.loads(line) for line in (evidence / "smoke.jsonl").read_text().splitlines()]
    require(render(rows, validate(rows, "AB", 100)) + "\n" == (evidence / "smoke.md").read_text())
    require(validate(rows[1:], "B", 100, True)[0]["files"] == 100)
    # Exercise sequence checks, never display or save synthetic samples as measurements.
    seq = [dict(rows[i], turn=j) for j, i in enumerate((0, 1, 1, 0), 1)]
    require(len(validate(seq, "ABBA", 100)) == 4)
    reject(seq[:-1], "ABBA")
    reject(rows, "BA")
    reject([rows[0], dict(rows[1], turn=3)])
    reject([rows[0], dict(rows[1], binary=rows[0]["binary"])])
    for changed in ({"files": 99}, {"logical_bytes": 1000}, {"phase": "progress"}):
        bad = deepcopy(rows)
        bad[1]["walk"][-1].update(changed)
        reject(bad)
    stopped = deepcopy(rows[0])
    stopped["walk"][-1]["files"] = 70
    stopped.update(outcome="history_timeout", body_bytes=0)
    require(validate([stopped], "A", 100)[0]["files"] == 70)
    reject([dict(stopped, outcome="ok")], "A")
    before = {k: v for k, v in rows[0].items() if k in ("binary", "turn", "size", "variant")}
    before.update(outcome="navigation_timeout", walk=[], points={"navigation_begin": rows[0]["points"]["navigation_begin"]})
    require(validate([before], "A", 100) == [{}])
    reject([dict(before, history_ns=1)], "A")
    print("offline report checks passed")


if __name__ == "__main__":
    main()
