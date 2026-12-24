"""Recount the saved browser probes without starting a browser."""
from collections import Counter
import json
from pathlib import Path


def records(name, cases):
    path = Path(__file__).with_name("results") / (name + ".jsonl")
    rows = {}
    for line in path.read_text().splitlines():
        row = json.loads(line)
        step, = row["steps"]
        key = row["side"], step["scenario"]
        if key in rows:
            raise ValueError(f"duplicate {key} in {path}")
        rows[key] = (step, row.get("accessibility"))
    if set(rows) != {(side, case) for side in ("before", "after") for case in cases}:
        raise ValueError(f"incomplete comparison in {path}")
    return rows


def count(stages, *keys):
    passed = sum(all(s[key] is True for key in keys) for s in stages)
    return f"{passed}/{len(stages)}"


traffic = {"before": Counter(), "after": Counter()}
peers = ("split", "merge", "existing")
print("width side selected max_visible_shift_px adjacent_diagnostics adjacent_enter adjacent_visible")
for width in (1280, 320):
    guarded = records(f"guarded-{width}", peers + ("direct",))
    neighbors = records(f"adjacent-{width}", peers)
    for side in traffic:
        selected, adjacent = [], []
        for rows, stages in ((guarded, selected), (neighbors, adjacent)):
            for (variant, case), (step, _) in rows.items():
                if variant != side:
                    continue
                moves = [s for s in step["stages"] if s.get("label") in (None, "move", "return")]
                if step["width"] != width or [s["zone"] for s in moves] != ["America/Lima", "America/New_York"]:
                    raise ValueError(f"unexpected viewport or timezone sequence in {case}-{width}")
                traffic[side].update(step["responseCodes"])
                stages.extend(moves)
        shift = max((abs(s["topDelta"]) for s in selected if s["visible"]), default="—")
        print(width, side, count(selected, "disclosure", "copyFeedback", "focus", "visible", "tab", "nextCopy"),
              shift, count(adjacent, "diagnostics", "copyFeedback"), count(adjacent, "focus", "activate"),
              count(adjacent, "visible"))
for side, codes in traffic.items():
    print(side, "GET", sum(codes.values()), dict(sorted(codes.items())))

print("layout side headings regions grouped_articles visible next")
for layout in ("flat", "owned", "anchored", "guarded"):
    for (side, _), (step, tree) in records("ax-" + layout, ("existing",)).items():
        ax = tree[1]
        print(layout, side, ax["day_headings"], ax["day_regions"], ax["articles_in_day"],
              step["after"]["visible"], step["after"]["next"])
