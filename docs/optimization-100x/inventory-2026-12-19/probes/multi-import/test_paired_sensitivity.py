from fractions import Fraction
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

import paired_report as pr
import paired_sensitivity as ps
from test_paired_report import fixture


def contrasting():
    # Per-pair ratios 2 and 1/3 have a mean above 1; the totals give 3/4.
    d = fixture()
    for s, seconds in (("before", [2, 1]), ("after", [1, 3])):
        elapsed = [x*10**9 for x in seconds]
        rows = d[s]
        for k, ns in enumerate(elapsed, 1):
            d["pairs"][k][s]["elapsed_ns"] = ns
            rows[k*2].update(elapsed_ns=ns, elapsed_ns_total=sum(elapsed[:k]))
        d["pairs"][-1][s+"_import_ns"] = sum(elapsed)
        rows[-1].update(elapsed_ns_total=sum(elapsed), batch_percentiles_ns=pr.pct(elapsed),
                        rows_per_import_second=round(2e9/sum(elapsed), 6))
    return d


def pair(k, a, b):
    return tuple(dict(pair=k, order="AB" if k % 2 else "BA", elapsed_ns=t) for t in (a, b))


class TestSensitivity(unittest.TestCase):
    def run_report(self, data):
        with TemporaryDirectory() as name:
            folder = Path(name)
            for key, rows in data.items():
                (folder / (key+".jsonl")).write_text("".join(json.dumps(r)+"\n" for r in rows))
            saved = {p:p.read_bytes() for p in folder.iterdir()}
            text = ps.report(folder)
            self.assertEqual({p:p.read_bytes() for p in folder.iterdir()}, saved)
            return text

    def test_totals_order_and_omission(self):
        text = self.run_report(contrasting())
        self.assertIn("| 全程 | 2 | 1 / 0 / 1 | 0.667 | 0.500 | 0.750000× |", text)
        self.assertIn("| 全程 AB | 1 | 1 / 0 / 0 | 0.500 | 1.000 | 2.000000× |", text)
        self.assertIn("| 全程 BA | 1 | 0 / 0 / 1 | 1.000 | 0.333 | 0.333333× |", text)
        self.assertIn("| 1 | AB | B 快 | -1.000000 | 0.333333× | 无剩余对 |", text)
        self.assertIn("| 2 | BA | B 慢 | +2.000000 | 2.000000× | 无剩余对 |", text)
        self.assertIn("不同的情况有 1/2 次", text)
        self.assertIn("B 版最慢批次耗时 3.000000 秒，所在对号为 2", text)
        self.assertNotIn("逐批记录", text)

    def test_original_completion_gate(self):
        for name, alter in {
            "prefix": lambda d: d["pairs"].pop(),
            "stop": lambda d: d["after"][-1].update(complete=False),
            "history": lambda d: d["before"][5].update(journals_verified=1),
            "order": lambda d: d["pairs"][1].update(order="BA"),
            "totals": lambda d: d["before"][-1].update(gc_total=100),
            "rate": lambda d: d["after"][-1].update(rows_per_import_second=1.0),
            "unequal": lambda d: d["pairs"][2]["before"].update(input_bytes=401),
        }.items():
            with self.subTest(name=name), self.assertRaises(ValueError):
                data = contrasting()
                alter(data)
                self.run_report(data)

    def test_contiguous_blocks_tail_and_order(self):
        pairs = [pair(k, 3*k, 2*k) for k in range(1, 22)]
        parts = list(ps.groups(pairs, 1000))
        self.assertEqual([key for key, _ in parts], ["全程", "全程 AB", "全程 BA",
            "1–10,000", "1–10,000 AB", "1–10,000 BA", "10,001–20,000",
            "10,001–20,000 AB", "10,001–20,000 BA", "20,001–21,000 尾段", "20,001–21,000 尾段 AB"])
        self.assertEqual(parts[3][1]+parts[6][1]+parts[9][1], pairs)
        for _, block in parts:
            self.assertEqual(ps.summary("", block, 1000)[-1], "1.500000×")
        for k, order, _, full, same in ps.omissions(pairs):
            keep = [p for p in pairs if p[0]["pair"] != k]
            self.assertEqual(full, Fraction(*ps.times(keep)))
            self.assertEqual(same, Fraction(*ps.times(p for p in keep if p[0]["order"] == order)))

    def test_order_changes_and_equal_times(self):
        pairs = [pair(1, 4, 4), pair(2, 9, 1), pair(3, 1, 3), pair(4, 3, 4)]
        self.assertEqual(list(ps.omissions(pairs)), [
            (1, "AB", 0, Fraction(13, 8), Fraction(1, 3)),
            (2, "BA", -8, Fraction(8, 11), Fraction(3, 4)),
            (3, "AB", 2, Fraction(16, 9), Fraction(1, 1)),
            (4, "BA", 1, Fraction(14, 8), Fraction(9, 1))])
        self.assertEqual(ps.summary("", pairs, 1)[2], "1 / 1 / 2")
        self.assertEqual(list(ps.omissions(pairs[:1])), [(1, "AB", 0, None, None)])
        self.assertEqual(ps.direction(10**20+1, 10**20), 1)

    def test_resources_and_zero_base(self):
        a = dict(user_ns=2*10**9, system_ns=10**9, alloc_bytes=pr.MIB, allocs=6, gc=0, gc_pause_ns=0)
        b = dict(user_ns=10**9, system_ns=10**9, alloc_bytes=pr.MIB//2, allocs=3, gc=2, gc_pause_ns=700000)
        self.assertEqual(ps.resources("g", [(a, b)]),
                         ["g", "-1.000 (-33.33%)", "-0.500 (-50.00%)", "-3 (-50.00%)",
                          "+2 (基线为零)", "+0.700 (基线为零)"])
        d = fixture()
        d["before"][0]["binary_sha256"] = d["after"][0]["binary_sha256"]
        self.assertIn("仅能检视重复测量", self.run_report(d))


if __name__ == "__main__":
    unittest.main()
