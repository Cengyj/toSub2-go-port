#!/usr/bin/env python3
"""Offline secondary resource screen. Run next to the published inventory probes."""
import argparse
from collections import Counter, defaultdict
import csv
from decimal import Decimal, localcontext
from fractions import Fraction
import gzip
import hashlib
import json
from pathlib import Path
import re

import report
import tables

# Distinguish per-operation totals from process state. CPU, allocation, rate
# and latency already have an exact screen in regressions.py.
PER_CALL = {
    "disk_read_B": "B/op", "disk_write_B": "B/op", "gc_per_op": "GC/op",
    "gc_pause_us": "us/op", "body_B": "B/op",
    "voluntary_switches": "switches/op", "involuntary_switches": "switches/op",
}
STATE = {"heap_before_B": "heap_before", "heap_after_GC_B": "heap_after",
         "rss_begin_B": "begin", "rss_end_B": "end",
         "footprint_begin_B": "begin", "footprint_end_B": "end"}
UNITS = {**PER_CALL, **dict.fromkeys(STATE, "mean_process_B"), "maxrss_B": "peak_process_B"}
FLAGS = {"over_5pct", "from_zero"}
CHECK = report.check


def number(x):
    if x is None:
        return ""
    with localcontext() as ctx:
        ctx.prec = 30
        return format((Decimal(x.numerator) / Decimal(x.denominator)).normalize(), "f")


def outcome(a, b):
    if a is None or b is None:
        return "missing_both" if a is b else "missing_before" if a is None else "missing_after"
    if a == 0:
        return "from_zero" if b else "both_zero"
    if b == 0:
        return "to_zero"
    return "over_5pct" if 20*b > 21*a else "within_limit"


def values(rows):
    """Reconstruct report.py units, keeping the source integers until display."""
    n = sum(len(r["ns"]) for r in rows)
    count = len(rows)
    result = {}
    for name, src in (("gc_per_op","gc"), ("gc_pause_us","gc_pause_ns"), ("body_B","body_bytes"),
                      ("voluntary_switches","voluntary_switches"), ("involuntary_switches","involuntary_switches")):
        result[name] = Fraction(sum(r[src] for r in rows), n * (1000 if name=="gc_pause_us" else 1))
    for key in ("disk_read", "disk_write"):
        complete = all(key in r["begin"] and key in r["end"] for r in rows)
        result[key+"_B"] = (Fraction(sum(r["end"][key]-r["begin"][key] for r in rows), n)
                            if complete else None)
    for name, src in STATE.items():
        if src in ("begin","end"):
            field = name.split("_")[0]
            points = [r[src].get(field) for r in rows]
        else:
            points = [r[src] for r in rows]
        result[name] = None if None in points else Fraction(sum(points), count)
    peaks = [report.maxrss_bytes(r) for r in rows]
    result["maxrss_B"] = None if None in peaks else Fraction(max(peaks))
    return result


def load(root, subset):
    path = root / "raw.jsonl.gz"
    digest = hashlib.sha256(gzip.decompress(path.read_bytes())).hexdigest()
    CHECK((root / "raw.jsonl.sha256").read_text().split() == [digest, "raw.jsonl"], "archive digest")
    raw = report.read_rows(path, partial=subset)
    _, coverage, metrics = tables.load_groups(root, allow_subset=subset)
    # The archive contains only selected processes. Reject missing processes
    # even in --subset mode, and ensure nothing in it was left out of the CSV.
    selected = {report.filename((r["group"],None,None,r["size"],None,r["round"],r["variant"]))
                for r in raw}
    expected = report.coverage(raw, selected)
    actual = {(r["group"], int(r["size"]), int(r["round"]), r["variant"]): r for r in coverage}
    for proc in expected:
        k = tuple(proc[x] for x in ("group", "size", "round", "variant"))
        printed = {field: str(report.display(value)) for field, value in proc.items() if value != ""}
        CHECK(printed == {key:v for key,v in actual[k].items() if v != ""}, f"coverage disagrees with archive {k}")
    # Darwin and Linux counters have different units and semantics.
    formats = {frozenset(r[p]) for r in raw if "ns" in r for p in ("begin", "end") if r[p]}
    CHECK(len(formats) <= 1, "mixed resource counter layouts")
    return raw, metrics, digest


def screen(raw, metrics, series):
    by_case = defaultdict(dict)
    for r in raw:
        if "ns" in r:
            by_case[report.by_case(r) + (r["variant"],)][r["round"]] = r
    entries, skipped = [], []
    for g, case, n in sorted({k[:3] for k in metrics}):
        key = g,case,n
        head = {"id": f"{series}:{g}:{case}:{n}", "group":g, "case":case, "size":n}
        present = [metrics[key+(s,)] for s in report.SIDES if key+(s,) in metrics]
        scope = present[0]["scope"]
        if scope != "paired" or present[0]["timing"] != "timed_loop":
            skipped.append(dict(head, reason=scope if scope!="paired" else "latency_only"))
            continue
        sides = [by_case[key+(s,)] for s in report.SIDES]
        turns = sorted(sides[0])
        CHECK(turns and set(turns)==set(sides[1]) and len(present)==2, f"unpaired raw data {key}")
        pooled, per_turn = [], []
        for rows, metric in zip(sides, present):
            group = [rows[t] for t in turns]
            # Check exact CSV formatting with the original arithmetic. Decisions
            # below are calculated independently, without CSV rounding.
            published = report.calculate(group)
            for field in UNITS:
                CHECK((metric.get(field) or "") == str(report.display(published.get(field,""))),
                      f"inconsistent {field} in {key}")
            pooled.append(values(group))
            per_turn.append([values([r]) for r in group])
        for field, unit in UNITS.items():
            if field == "body_B" and not report.has_body(g, case):
                CHECK(not any(x[field] for x in pooled), f"unexpected payload {key}")
                skipped.append(dict(head,id=head["id"]+":body_B",reason="body_not_instrumented"))
                continue
            old,new = (d[field] for d in pooled)
            status = outcome(old,new)
            usable = old is not None and new is not None
            diff = new-old if usable else None
            pairs = [(a[field], b[field]) for a,b in zip(*per_turn)]
            measured = [(a,b) for a,b in pairs if a is not None and b is not None]
            entries.append(dict(head,id=head["id"]+":"+field, metric=field, unit=unit,
                samples=int(present[0]["samples"]), rounds=len(turns), status=status,
                before=number(old), after=number(new), change=number(diff),
                loss_pct=number(100*diff/old if usable and old else None),
                measured_pairs=len(measured), worse_pairs=sum(b>a for a,b in measured),
                over_5pct_pairs=sum(outcome(a,b)=="over_5pct" for a,b in measured),
                from_zero_pairs=sum(outcome(a,b)=="from_zero" for a,b in measured),
                round_status=" ".join(f"{t}={outcome(a,b)}" for t,(a,b) in zip(turns,pairs))))
    # Pure capacity receipts (e.g. an oversized restore seed) have no
    # metrics rows. Name them once per group/size/side, never as a zero.
    limits = {(r["group"],r["size"],r["variant"]) for r in raw
              if r.get("kind")=="AUDITLIMIT" and r["group"] in ("restore","remote-limit")}
    for g,n,side in sorted(limits):
        skipped.append(dict(id=f"{series}:{g}:receipt:{n}:{side}",group=g,case="receipt."+side,
                            size=n,reason="capacity_receipt_only"))
    return entries, skipped


def write(path, rows, fields):
    with path.open("x", encoding="utf-8-sig", newline="") as f:
        out = csv.DictWriter(f, fieldnames=fields, lineterminator="\n")
        out.writeheader()
        out.writerows(rows)


def build(root, out, subset=False, series=None):
    raw, metrics, digest = load(root, subset)
    series = series or digest[:12]
    CHECK(re.fullmatch("[A-Za-z0-9][A-Za-z0-9._-]{0,62}", series), "invalid series ID")
    entries, skipped = screen(raw, metrics, series)
    flagged = [r for r in entries if r["status"] in FLAGS]
    fields = ("id group case size metric unit samples rounds status before after change loss_pct "
              "measured_pairs worse_pairs over_5pct_pairs from_zero_pairs round_status").split()
    result = dict(series=series, raw_sha256=digest, subset=subset, rows=len(entries), flags=len(flagged),
                  statuses=Counter(r["status"] for r in entries), skipped=Counter(r["reason"] for r in skipped))
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    write(out/"resources.csv", entries, fields)
    write(out/"resource-flags.csv", flagged, fields)
    write(out/"resource-skips.csv", skipped, "id group case size reason".split())
    result["coverage_sha256"] = report.csv_digests(root,["coverage.csv"])["coverage.csv"]
    result["csv_sha256"] = report.csv_digests(out,["resources.csv","resource-flags.csv","resource-skips.csv"])
    (out/"resource-summary.json").write_bytes((json.dumps(result,sort_keys=True,indent=2)+"\n").encode())
    return result


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("report", type=Path)
    p.add_argument("out", type=Path)
    p.add_argument("--subset", action="store_true", help="allow explicitly unselected processes")
    p.add_argument("--series", help="independent label, defaults to the first 12 raw SHA-256 digits")
    args = p.parse_args()
    try:
        print(json.dumps(build(args.report,args.out,args.subset,args.series),sort_keys=True))
    except (ValueError, OSError, EOFError, ArithmeticError, KeyError) as exc:
        p.error(str(exc))
