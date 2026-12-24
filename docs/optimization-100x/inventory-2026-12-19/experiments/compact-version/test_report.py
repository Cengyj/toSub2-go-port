"""Exercise the offline statistics using generated values, without Go or application data."""
import json
import unittest

import report


def synthetic_rows():
    rows = []
    for n, count in report.SAMPLES.items():
        for pair, order in ((1, "AB"), (2, "BA")):
            for side in order:
                start = (len(rows) + 1) * 1_000_000_000
                row = dict(n=n, rounds=count, pair=pair, side=side, begin=start, end=start + 900_000_000,
                           slot_bytes={"A": 88, "B": 64}[side], sha=side.lower() * 64,
                           cold_ns=1_000_000 * pair, home_ns=[pair * 10] * count, filtered_ns=[47] * count)
                for i, name in enumerate(report.SNAPS, 1):
                    snap = {k: i * 100 for k in report.FIELDS}
                    snap.update(UserNS=i * 2_000_000, SystemNS=i * 3_000_000,
                                GC=i, HeapBytes=1000 - i * 20, ScanBytes=1000 - i * 10,
                                MaxRSS=1000 * pair + i)
                    row[name] = snap
                rows.append(row)
    return rows


def dump(rows):
    return "".join(json.dumps(row) + "\n" for row in rows)


def comparison():
    lines = []
    for turn, order in enumerate(("AB", "BA", "AB", "BA"), 1):
        for side in order:
            lines.extend([f"round {turn} {side}", "goos: darwin", "goarch: arm64",
                          "pkg: tosub2-go-port/internal/inventory", "cpu: simulated",
                          f"BenchmarkProjectionVersionComparison-4   100   {turn}.5 ns/op  0 B/op  0 allocs/op",
                          "PASS"])
    return "\n".join(lines) + "\n"


class TestReport(unittest.TestCase):
    def test_nearest_rank_and_combining_samples(self):
        self.assertEqual(report.percentile([7, 2], 50), 2)
        self.assertEqual(report.percentile([7, 2], 95), 7)
        self.assertEqual(report.percentile(list(range(100, 0, -1)), 99), 99)
        self.assertEqual(report.percentile([30] * 40 + [20] * 40, 99), 30)
        self.assertRaises(ValueError, report.percentile, [], 50)
        self.assertRaises(ValueError, report.percentile, [1], 0)
        self.assertRaises(ValueError, report.percentile, [1], 101)

    def test_units_and_gc_boundaries(self):
        rows = report.read_rows(dump(synthetic_rows()))
        batch = [rows[0], rows[3]]
        self.assertEqual(report.readings(batch, "cold"), [1_000_000, 2_000_000])
        self.assertEqual(len(report.readings(batch, "home")), 240)
        self.assertEqual(report.percentile(report.readings(batch, "home"), 50), 10)
        self.assertEqual(report.percentile(report.readings(batch, "home"), 95), 20)
        cold = report.counters(batch, False)
        hot = report.counters(batch, True)
        self.assertEqual(cold["count"], 2)
        self.assertEqual(cold["cpu_ms"], 5)
        self.assertEqual(cold["bytes"], 100)
        self.assertEqual(hot["count"], 480)
        self.assertAlmostEqual(hot["cpu_ms"], 10 / 480)
        self.assertAlmostEqual(hot["bytes"], 200 / 480)
        self.assertEqual(hot["gc"], 2)
        heap = report.memory(batch)
        self.assertEqual(heap["live_heap"], 900)
        self.assertEqual(heap["cache_delta"], 20)
        self.assertEqual(heap["scan_delta"], 10)
        self.assertEqual(heap["peak_rss"], 2006)

    def test_missing_or_duplicated_data(self):
        rows = synthetic_rows()
        for bad in (rows[:-1], rows + rows[:1], rows[:1] + rows[:1] + rows[2:], rows[::-1]):
            with self.assertRaises(ValueError):
                report.read_rows(dump(bad))
        with self.assertRaises(ValueError):
            report.read_rows(dump(rows).replace('{"n":', '{"n": 100, "n":', 1))

    def test_detect_corrupt_or_incompatible_record(self):
        for edit in (
            lambda r: r.update(sha="b" * 64), lambda r: r.update(slot_bytes=64),
            lambda r: r.update(rounds=121), lambda r: r.update(cold_ns=0),
            lambda r: r["home_ns"].pop(), lambda r: r["filtered_ns"].__setitem__(0, False),
            lambda r: r["retained"].update(GC=r["after_hot"]["GC"]),
            lambda r: r["after_hot"].update(Mallocs=0), lambda r: r["before"].pop("HeapBytes"),
            lambda r: r.update(end=r["begin"] + 1),
        ):
            rows = synthetic_rows()
            edit(rows[0])
            with self.assertRaises(ValueError):
                report.read_rows(dump(rows))

    def test_microbench_and_race_check(self):
        raw = comparison()
        micro = report.read_micro(raw)
        self.assertEqual(len(micro), 8)
        self.assertEqual(micro[0], (1, "A", 100, 1.5, 0, 0))
        for bad in (raw.replace("round 2 B", "round 2 A"), raw.replace("PASS", "FAIL", 1),
                    raw.replace("1.5 ns/op", "1.5 us/op", 1), raw.replace("100   ", "0   ", 1),
                    raw.replace("simulated", "other", 1)):
            with self.assertRaises(ValueError):
                report.read_micro(bad)
        checks = "".join(f"--- PASS: {name} (0.00s)\n" for name in sorted(report.TESTS))
        checks += "PASS\nok  tosub2-go-port/internal/inventory 0.01s\n"
        self.assertEqual(set(report.read_checks(checks)), report.TESTS)
        for bad in (checks.split("\n", 1)[1], "WARNING: DATA RACE\n" + checks, checks.replace("ok ", "FAIL ")):
            with self.assertRaises(ValueError):
                report.read_checks(bad)

    def test_table_shape(self):
        rows = report.read_rows(dump(synthetic_rows()))
        csv = report.process_table(rows)
        self.assertEqual(len(csv.splitlines()), 13)
        table = report.summary(rows, report.read_micro(comparison()), report.TESTS)
        self.assertIn("| 100 | A | 热首页 | 240 | 0.000015 | 0.000010 | 0.000020 | 0.000020 |", table)
        self.assertIn("| 10,000 | B | 热筛选 | 80 |", table)
        self.assertIn("| A | 1.500 | 2.500 | 3.500 | 4.500 | 3.00000 | 2.500 | 4.500 | 4.500 |", table)


if __name__ == "__main__":
    unittest.main()
