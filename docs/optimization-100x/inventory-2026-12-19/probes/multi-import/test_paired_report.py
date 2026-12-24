import copy
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

import paired_report as pr


def fixture():
    # Two rows are enough to distinguish AB and BA and to detect a lost pair.
    top = dict(target=2, batch_size=1, procs=3)
    meta = dict(marks=[1, 2], volume_free_start=50000000, seconds=0)
    end = dict(total=2, verified_total=2, complete=True, stop_reason="target")
    def event(group, ts, stage, **fields):
        return dict(stage=stage, lock_groups=group, wall_seconds=ts, lock_wait_seconds=0, **fields)
    result = {"pairs": [event(1, 0, "start", **top, **meta)]}
    for side in pr.SIDES:
        result[side] = [event(1, 0, "start", **meta, reserve_mib=0, max_growth_mib=0, binary_sha256=side),
                        event(1, 0, "controls", accepted_boundary_requests=2, rejected_over_limit=2,
                              item_limit=2000, file_limit=64, seals_total=0, opens_total=0, total=0)]
    for k, order in [(1, "AB"), (2, "BA")]:
        base = 6 * (k - 1)
        group = event(k+1, base+5, "pair", order=order, pair=k, total=k, pair_active_seconds=5)
        for position, s in enumerate(pr.SIDES if k == 1 else pr.SIDES[::-1]):
            ns = (1 if s == "before" else 2)*10**9
            group[s] = dict(elapsed_ns=ns, input_bytes=400)
            props = dict(order=order, pair=k, total=k, seals_total=k, rss_bytes=1)
            counts = dict.fromkeys(pr.SUMS, 1)
            counts.update(elapsed_ns=ns)
            t = base + 2*position + 1
            result[s].append(event(k+1, t, "batch", **props, batch=k, rows=1, http_calls=0,
                                   input_bytes=400, opens_total=k*k, heap_before=2, heap_after=2,
                                   heap_inuse=3, maxrss_bytes=4, **counts,
                                   **{f + "_total": k*x for f, x in counts.items()}))
            result[s].append(event(k+1, t+1, "checkpoint", **props, public_verified=k,
                                   journals_verified=k, material_samples=k, replay_ns=[1,1],
                                   replay_seals=0, replay_opens=0, opens_total=k*k+2*k,
                                   checkpoint_ns=4, reopen_ns=1, snapshot_and_checks_ns=1))
        result["pairs"].append(group)
    for s in pr.SIDES:
        total = {f + "_total": result[s][-2][f + "_total"] for f in pr.SUMS}
        ns = total["elapsed_ns_total"]//2
        result[s].append(event(4, 12, "done", **end, **total, seals_total=2, opens_total=8, http_calls=0,
                               batches=2, identity_checks=[1, 2], batch_percentiles_ns=pr.pct([ns]),
                               rows_per_import_second=1e9/ns))
        for r in result[s]:
            r.update(variant=s, schema=1, platform="darwin", paired=True, gogc=100, free_bytes=49000000, **top)
    result["pairs"].append(event(4, 12, "done", **end, pairs=2, before_import_ns=2*10**9, after_import_ns=4*10**9))
    return result


class ReportTest(unittest.TestCase):
    def test_exact_counterexamples(self):
        original = fixture()
        text = pr.report(original)
        self.assertIn("| AB | 1 |", text)
        self.assertIn("| BA | 1 |", text)
        for name, edit in {
            "budget": lambda d: d["pairs"][-1].update(complete=False, stop_reason="seconds"),
            "ab_twice": lambda d: d["pairs"][2].update(order="AB"),
            "crossed": lambda d: d["after"][2].update(wall_seconds=1),
            "counts": lambda d: d["after"][4].update(alloc_bytes_total=1),
            "bytes": lambda d: d["pairs"][2]["before"].update(input_bytes=401),
            "sum": lambda d: d["pairs"][-1].update(after_import_ns=1),
            "missing": lambda d: d["after"].pop(3),
            "history": lambda d: d["before"][5].update(journals_verified=1),
            "replay": lambda d: d["before"][3].update(replay_seals=1),
            "percentile": lambda d: d["before"][-1]["batch_percentiles_ns"].update({"99": 0}),
        }.items():
            with self.subTest(name=name), self.assertRaises(ValueError):
                data = copy.deepcopy(original)
                edit(data)
                pr.report(data)

    def test_every_storage_checkpoint_or_none(self):
        data = fixture()
        self.assertIn("旧格式未采集单仓库", pr.report(data))
        for which, side in enumerate(pr.SIDES):
            for row in data[side]:
                if row["stage"] == "checkpoint":
                    n = row["total"]
                    row["storage"] = dict(files=6*n+2, dirs=n+5, logical_bytes=9101*n+which,
                                          allocated_bytes=512*n*(11+which), scan_ns=500000)
        text = pr.report(data)
        self.assertIn("分版本库存目录占用", text)
        self.assertIn("| 9,101 | 5,632 |", text)
        self.assertIn("| 9,102 | 6,144 |", text)
        for name, edit in {
            "one side": lambda d: [r.pop("storage",None) for r in d["before"]],
            "one point": lambda d: d["after"][3].pop("storage"),
            "null": lambda d: d["after"][5].update(storage=None),
            "absent field": lambda d: d["before"][5]["storage"].pop("scan_ns"),
            "negative": lambda d: d["before"][5]["storage"].update(files=-1),
            "non-block": lambda d: d["before"][5]["storage"].update(allocated_bytes=513),
        }.items():
            with self.subTest(name=name), self.assertRaises(ValueError):
                changed = copy.deepcopy(data)
                edit(changed)
                pr.report(changed)

    def test_unfinished_or_ambiguous_jsonl(self):
        with TemporaryDirectory() as root:
            root = Path(root)
            for k, rows in fixture().items():
                (root / (k + ".jsonl")).write_text("".join(json.dumps(r)+"\n" for r in rows))
            self.assertIn("累计导入", pr.report(pr.read(root)))
            dst = root / "pairs.jsonl"
            lines = dst.read_text().splitlines()
            dst.write_text("\n".join(lines[:-1]))
            with self.assertRaises(ValueError):
                pr.read(root)
            dst.write_text("\n".join(lines[:-1]+['{"stage":"start","stage":"done"}']))
            with self.assertRaises(ValueError):
                pr.read(root)


if __name__ == "__main__":
    unittest.main()
