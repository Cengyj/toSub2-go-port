"""Small synthetic envelopes only. Never builds or runs a Go binary."""
import json
from pathlib import Path
import tempfile
import unittest

import summarize as s


def events(n=100, i=0):
    out = []
    for step, count in enumerate([n, n, 0, n+i, n, 0, n+i+1]):
        start = 10 + step*100
        k = 1 if step in (0, 1, 4) else 2
        if count:
            out += [[k, start+1, 2, count, 0], [k, start+4, 1, 0, 0]]
        if step == 6:
            out.append([2, start+6, 1, 0, 0])
        if step == 4:
            t = start + 8
            for depth in (3, 2, 3, 2):
                out.extend([4, t+x, 1, x, 0] for x in range(depth))
                out.extend([[3, t+depth, 1, 0, 0], [4, t+depth+1, 1, depth, 0]])
                t += depth + 2
        out.append([step+10, start, 90, 0, 0])
    return out


def process(n, turn):
    times = list(range(710, 720))
    return dict(binary_sha256="b"*64, variant="after", smoke=False, size=n, turn=turn, returncode=0,
                audit=dict(size=n, ns=times, body_bytes=100, elapsed_ns=8000, case="http.workflow"),
                cost=dict(ns=times, events=[events(n, i) for i in range(10)]))


class Checks(unittest.TestCase):
    def test_exact_costs(self):
        d, trace = s.sample(100, 2, 710, events(100, 2))
        self.assertEqual(len(trace), 36)
        self.assertEqual([d[k] for k in s.COUNTS], [6, 5, 300, 205, 4, 14])
        self.assertEqual([d[k] for k in s.PARTS], [9, 7, 4, 14, 676])
        self.assertEqual(d["六次 GET"], 540)
        self.assertEqual(d["属性及同步"], 710 - d["其余时间"])
        self.assertEqual(s.percentile(list(range(20)), 95), 18)

    def test_same_sample_only(self):
        totals = []
        for i in range(20):
            a = events()
            # The two longest calls occur in distinct samples.
            if i in (2, 3):
                a[1][2] += 5
            if i in (4, 5):
                next(v for v in reversed(a) if v[0] == 4)[2] += 5
            d, _ = s.sample(100, 0, 710, a)
            totals.append(d)
        def rank(key):
            return s.percentile([x[key] for x in totals], 95)
        self.assertEqual(rank("属性及同步"), 39)
        self.assertLess(rank("属性及同步"), rank("属性调用合计") + rank("Sync 合计"))

    def test_broken_events(self):
        for label, change in (
                ("lost sync", lambda e: e.pop(next(i for i, v in enumerate(e) if v[0] == 3))),
                ("failed", lambda e: e[0].__setitem__(4, 5)),
                ("wrong step", lambda e: e[2].__setitem__(0, 11)),
                ("overlap", lambda e: e[1].__setitem__(1, e[0][1])),
                ("wrong count", lambda e: e[0].__setitem__(3, 99)),
                ("depth gap", lambda e: next(v for v in e if v[0] == 4).__setitem__(3, 2)),
                ("zero lost", lambda e: e.pop(1))):
            a = events()
            change(a)
            with self.subTest(case=label), self.assertRaises(ValueError):
                s.sample(100, 0, 710, a)

    def test_plan_and_output(self):
        with tempfile.TemporaryDirectory() as tmp:
            src, dst = Path(tmp)/"data", Path(tmp)/"out"
            rows = [process(n, t) for n in s.SIZES for t in (1, 2)]
            for broken in (rows[:-1], rows[::-1], rows+[rows[-1]],
                           [dict(rows[0], failure="test"), *rows[1:]],
                           [dict(rows[0], binary_sha256="a"*64), *rows[1:]]):
                src.write_text("".join(json.dumps(r)+"\n" for r in broken))
                with self.assertRaises(ValueError):
                    s.write_report(src, dst)
                self.assertFalse(dst.exists())
            src.write_text("".join(json.dumps(r)+"\n" for r in rows))
            s.write_report(src, dst)
            self.assertEqual(len((dst/"samples.csv").read_text().splitlines()), 81)
            self.assertEqual(len((dst/"events.csv").read_text().splitlines()), 80*36+1)
            self.assertIn("100,000 条，20 轮", (dst/"report.md").read_text())


if __name__ == "__main__":
    unittest.main()
