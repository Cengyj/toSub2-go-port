import copy
import unittest

import restart_report as subject


def synthetic():
    rows = []
    for turn, sides in enumerate((("before", "after"), ("after", "before")), 1):
        for side in sides:
            for phase in subject.PHASES:
                rows.append(dict({k: 0 for k in subject.report.COUNTERS},
                                 test="ProcessRestart", start=(len(rows) // 11) + 1, variant=side,
                                 round=turn, case=phase, rounds=2, size=1, procs="3", split=False,
                                 binary_sha256=("a" if side == "before" else "b") * 64,
                                 ns=[turn * 100], elapsed_ns=1000, load=[0, 0, 0],
                                 begin={"disk_read": 0, "disk_write": 0},
                                 end={"disk_read": 32, "disk_write": 17}))
    return rows


class RestartTests(unittest.TestCase):
    def test_order_and_values(self):
        data = subject.read(synthetic(), 2)
        self.assertEqual(len(data), 22)
        self.assertNotIn("body_B", data["projection", "before"])
        self.assertEqual(data["projection", "before"]["p50_ns"], 100)
        self.assertEqual(data["sealed", "after"]["p95_ns"], 200)
        self.assertEqual(data["alias-3", "before"]["disk_write_B"], 17)
        self.assertIn("墓碑发布", "\n".join(subject.lines(data, 2)))

    def test_no_damaged_comparisons(self):
        rows = synthetic()
        for edited in (rows[:-1], rows[11:] + rows[:11], rows[:22] + rows[:22]):
            with self.assertRaises(ValueError):
                subject.read(edited, 2)
        for field, value in (("start", 1), ("case", "admission"), ("ns", [None]), ("ns", [9, 10]),
                             ("binary_sha256", "c" * 64), ("procs", "4"), ("elapsed_ns", 5),
                             ("begin", {"disk_read": 33, "disk_write": 0})):
            edited = copy.deepcopy(rows)
            edited[-1][field] = value
            with self.subTest(field=field), self.assertRaises(ValueError):
                subject.read(edited, 2)


if __name__ == "__main__":
    unittest.main()
