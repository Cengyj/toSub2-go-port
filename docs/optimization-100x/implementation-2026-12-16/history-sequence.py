#!/usr/bin/env python3
"""Run the unchanged prior differential oracle against both walkers and partial fallback."""
from pathlib import Path
import runpy
import sys

prior = Path(__file__).resolve().parent.parent / "round-2026-12-15/history-sequence.py"
source = prior.read_text()
# Adapt the walk's local variable only. Do not change a single oracle assertion.
anchor = "err := walkRunFiles(ctx, s.runDir(t),"
assert source.count(anchor) == 1
candidate = anchor.replace("s.runDir(t)", "s.runDir(target)")
assert (Path.cwd() / "internal/replenish/run_index.go").read_text().count(candidate)==1
exec(compile(source.replace(anchor, candidate), str(prior), "exec"), {"__name__":"__main__", "__file__":str(prior)})
