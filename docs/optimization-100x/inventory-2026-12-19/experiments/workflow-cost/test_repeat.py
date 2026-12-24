from pathlib import Path
import sys
import unittest

import repeat

# Match repeat.main's import order. Both probe directories have a measure.py.
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "probes"))
import report
import test_report
import workflow_envelope


def sample():
    rows = []
    for idx, (stage, n, cycle) in enumerate(repeat.order()):
        plan = report.PLAN[f"flow-{n}-{cycle:02}-after.jsonl"]
        data = test_report.record(plan, "http.workflow", workflow_envelope.workflow(n, 10, True))
        data.update(start=idx+1, binary_sha256="abc"[repeat.STAGES.index(stage)] * 64)
        rows.append({"stage": stage, "measurement": data})
    return rows


def render(rows):
    return repeat.summarize(rows, report, workflow_envelope)


class TestRotation(unittest.TestCase):
    def test_rotation(self):
        seq = [s for s, _, _ in repeat.order()]
        for index in range(3):
            self.assertEqual(seq[index::3].count("after"), 4)
            self.assertEqual(seq[index::3].count("stage19"), 4)
            self.assertEqual(seq[index::3].count("stage47"), 4)
        text = render(sample())
        self.assertEqual(text.count("SHA-256"), 3)
        self.assertEqual(text.count("| 48 |"), 4)

    def test_wrong_order(self):
        rows = sample()
        for short in (rows[:-1], rows[1:], rows[::-1], rows + [rows[-1]]):
            with self.assertRaises(ValueError):
                render(short)
        rows[0], rows[1] = rows[1], rows[0]
        with self.assertRaises(ValueError):
            render(rows)

    def test_process(self):
        for change in [dict(start=1), dict(body_bytes=1), dict(binary_sha256="d"*64),
                       dict(round=2), dict(case="http.read"), dict(ns=[10]*9),
                       dict(procs="3"), dict(elapsed_ns=1), dict(variant="before")]:
            rows = sample()
            rows[1]["measurement"].update(change)
            with self.assertRaises(ValueError, msg=str(change)):
                render(rows)

    def test_build(self):
        rows = sample()
        for row in rows:
            row["measurement"]["binary_sha256"] = "b"*64
        with self.assertRaises(ValueError):
            render(rows)


if __name__ == "__main__":
    unittest.main()
