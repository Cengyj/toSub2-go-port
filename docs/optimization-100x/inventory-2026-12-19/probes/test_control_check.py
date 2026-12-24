import unittest
from unittest.mock import patch

import control_check


def archive(offset, digest, binary="a"):
    records = []
    for n in (100, 1000, 10000, 100000, 200000):
        group, turns, count = ("beyond", 2, 3) if n == 200000 else ("flow", 10, 10)
        for turn in range(1, turns + 1):
            start = (turn - 1) * count + 1
            ns = [v * 1_000_000 for v in range(start, start + count)]
            for side in (("before", "after") if turn % 2 else ("after", "before")):
                row = dict(group=group, case="http.workflow", size=n, round=turn, variant=side,
                           start=offset + 2 * len(records), ns=ns, elapsed_ns=sum(ns) + count * 1_000_000,
                           user_ns=500_000 * count, system_ns=250_000 * count,
                           alloc_bytes=1024 * count, body_bytes=1, allocs=1, gc=0, gc_pause_ns=0,
                           heap_before=0, heap_after=1, maxrss=1, load=[1, 1, 1],
                           voluntary_switches=0, involuntary_switches=0,
                           begin=dict(disk_read=31, disk_write=1),
                           end=dict(disk_read=31 + 2048 * count, disk_write=1),
                           binary_sha256=(binary if side == "before" else digest) * 64)
                records.append(row)
    return dict(raw_sha256=digest * 64, binaries={"before/console": binary * 64}), records


class ControlCheck(unittest.TestCase):
    def compare(self, first, second):
        with patch.object(control_check.acceptance, "load", side_effect=[first, second]):
            return control_check.compare("first", "second")

    def test_workflows(self):
        first, second = archive(0, "b"), archive(200, "c")
        second[1][0]["end"] = {}
        result = self.compare(first, second)
        self.assertEqual(result.count(" | 首轮 | "), 5)
        self.assertEqual(result.count(" | 复测 | "), 5)
        self.assertIn("| 100 | 首轮 | 100 / 10 | 51.500 | 6.500 – 96.500 | 95.000 | "
                      "0.500 | 0.250 | 1.000 | 2.000 | 0.000 |", result)
        self.assertIn("| 200,000 压力 | 复测 | 6 / 2 | 4.500 | 3.000 – 6.000 | 6.000 |", result)
        self.assertEqual(result.count("| — | — |"), 1)

    def test_incompatible_controls(self):
        first = archive(0, "b")
        for second, reason in [(first, "same archive"), (archive(0, "c"), "overlapping"),
                               (archive(200, "c", binary="d"), "different control binaries")]:
            with self.assertRaisesRegex(ValueError, reason):
                self.compare(first, second)


if __name__ == "__main__":
    unittest.main()
