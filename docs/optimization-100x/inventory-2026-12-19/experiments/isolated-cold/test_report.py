"""Tiny synthetic JSONL only. No service, filesystem fixture, compiler or subprocess."""
import csv
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from report import LIMIT, compare, inspect, report


def trial(order="ABBA"):
    rows = []
    for n, side in enumerate(order, 1):
        parts = []
        for i, stage in enumerate(("stock", "history", "stock-repeat", "history-repeat")):
            start = dict(rss=1024, footprint=900, disk_read=100*i, disk_write=10*i)
            end = dict(rss=980, footprint=850, disk_read=100*i+75, disk_write=10*i+3)
            parts.append(dict(stage=stage, outcome="ok", stock_rows=0 if i%2 else 25,
                              history_rows=15 if i%2 else 0, elapsed_ns=1000*n*(2 if side == "A" else 1),
                              user_ns=200, system_ns=100, maxrss=1024, alloc_bytes=400, allocs=3,
                              gc=0, direct_ok=100000 if i < 2 else 0, direct_bytes=900000 if i < 2 else 0,
                              helper_attempts=5 if side == "B" and i < 2 else 0, begin=start, end=end))
        rows.append(dict(size=100000, turn=n, variant=side, binary_sha256=side.lower()*64,
                         started=50*n, ended=50*n+45, load=[1.0, 1, 0], reads=parts))
    return rows


def encode(rows):
    return b"".join(json.dumps(row).encode() + b"\n" for row in rows)


def summarized(rows):
    return {(x["stage"], x["variant"]): x for x in compare(inspect(encode(rows)))}


class ReportTest(unittest.TestCase):
    def test_abba_rounds_and_nearest_rank(self):
        rows = trial()
        details = inspect(encode(rows))
        self.assertEqual([r["variant"] for r in details[::4]], list("ABBA"))
        self.assertEqual(len(details), 16)
        self.assertEqual(details[7]["previous"], "ok")
        a, b = list(compare(details))[:2]
        self.assertEqual([a["p50_ns"], a["p95_ns"], a["p99_ns"]], [2000, 8000, 8000])
        self.assertEqual([a["wall_ratio_A_over_B"], b["wall_ratio_A_over_B"]], ["", "2.000000"])
        self.assertEqual([b[k] for k in ("sum_cpu_ns", "sum_allocs", "sum_alloc_bytes", "sum_direct_ok",
                                          "sum_direct_bytes", "sum_helper_attempts", "sum_disk_read", "sum_disk_write")],
                         [600, 6, 800, 200000, 1800000, 10, 150, 6])

    def test_order_is_explicit(self):
        for order in ("ABBA", "BAAB", "AB", "BA"):
            self.assertEqual(len(inspect(encode(trial(order)), order)), len(order)*4)
        with self.assertRaises(ValueError):
            inspect(encode(trial("BAAB")))

    def test_timeout_and_retry_are_not_success_pairs(self):
        rows = trial()
        rows[1]["reads"][0].update(outcome="timeout", stock_rows=0, elapsed_ns=LIMIT+123)
        s = summarized(rows)
        b = s["stock", "B"]
        self.assertEqual((b["ok"], b["timeout"], b["p95_ns"]), (1, 1, LIMIT+123))
        self.assertEqual(b["sum_direct_ok"], 200000)
        repeat = s["stock-repeat", "B"]
        self.assertEqual((repeat["ok"], repeat["after_timeout"], repeat["after_ok"]), (2, 1, 1))
        self.assertFalse(b["wall_ratio_A_over_B"] or repeat["wall_ratio_A_over_B"])
        self.assertEqual(s["history", "B"]["wall_ratio_A_over_B"], "2.000000")

    def test_late_full_page_counts_but_cannot_win(self):
        rows = trial()
        rows[0]["reads"][1].update(outcome="late", elapsed_ns=LIMIT)
        s = summarized(rows)
        self.assertEqual(s["history", "A"]["late"], 1)
        self.assertEqual(s["history-repeat", "A"]["after_late"], 1)
        self.assertFalse(s["history", "B"]["wall_ratio_A_over_B"])
        self.assertFalse(s["history-repeat", "B"]["wall_ratio_A_over_B"])

    def test_missing_tail_is_not_a_shorter_plan(self):
        keys = list(inspect(encode(trial()))[0])
        for n in range(4):
            details = inspect(encode(trial()[:n]), size=100000)
            self.assertEqual(list(details[-1]), keys)
            self.assertEqual(sum(x["outcome"] == "missing" for x in details), 4*(4-n))
            self.assertFalse(any(x["wall_ratio_A_over_B"] for x in compare(details)))
            for x in compare(details):
                if not x["measured"]:
                    self.assertEqual((x["p95_ns"], x["sum_disk_read"]), ("", ""))

    def test_process_and_identity_rejections(self):
        for updates in (dict(variant="A"), dict(size=1000), dict(turn=2), dict(turn=True),
                        dict(started=51), dict(ended=0), dict(load=[1, 2, float("inf")]),
                        dict(binary_sha256="c"*64), dict(binary_sha256="a"*64), dict(binary_sha256="X")):
            with self.subTest(updates=updates), self.assertRaises(ValueError):
                r = trial()
                r[2].update(updates)
                inspect(encode(r))
        for r in (trial()[1:], trial()+trial()[:1], [trial()[0], trial()[2]]):
            with self.assertRaises(ValueError):
                inspect(encode(r))
        with self.assertRaises(ValueError):
            inspect(encode(trial()), size=1000)

    def test_corrupt_input_and_counters(self):
        for updates in (dict(stage="history"), dict(outcome="unknown"), dict(outcome="timeout"),
                        dict(outcome="late", stock_rows=1), dict(elapsed_ns=LIMIT+1), dict(user_ns=True),
                        dict(user_ns=-1), dict(alloc_bytes=None), dict(helper_attempts=1), dict(history_rows=2),
                        dict(direct_bytes=0), dict(end={}), dict(begin=None)):
            with self.subTest(updates=updates), self.assertRaises(ValueError):
                r = trial()
                r[0]["reads"][0].update(updates)
                inspect(encode(r))
        r = trial()
        r[2]["reads"][1]["end"]["disk_write"] = 0
        with self.assertRaises(ValueError):
            inspect(encode(r))
        r = trial()
        r[0]["reads"].pop()
        for data in (b"", b"{", b'{"size": 100, "size": 100}', encode(r)):
            with self.assertRaises(ValueError):
                inspect(data)

    def test_output_is_separate_and_never_overwritten(self):
        with TemporaryDirectory() as tmp:
            out = Path(tmp) / "tables"
            inputs = [(encode(trial()), "ABBA", 100000), (b"", "BA", 100)]
            self.assertTrue(report(inputs, out))
            with (out / "summary.csv").open(encoding="utf-8", newline="") as f:
                rows = list(csv.DictReader(f))
            self.assertEqual([r["batch"] for r in rows], ["1"]*8 + ["2"]*8)
            self.assertEqual(rows[8]["missing"], "1")
            with self.assertRaises(FileExistsError):
                report(inputs, out)
            bad = Path(tmp) / "reject"
            with self.assertRaises(ValueError):
                report(inputs + [(b"{", "BA", 100)], bad)
            self.assertFalse(bad.exists())


if __name__ == "__main__":
    unittest.main()
