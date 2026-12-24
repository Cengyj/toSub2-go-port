"""Only synthetic rows. Do not use the resulting numbers as benchmark data."""
from fractions import Fraction
from pathlib import Path
import tempfile
import unittest

import report
from test_report import record
import scale_profile as profile


class Scale(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        rows = []
        for m in report.PLAN.values():
            g, _, names, n, count, _, side = m
            for case in names.split(","):
                if (g,case) in profile.CASES:
                    row = record(m,case)
                    factor = 1 if side=="before" else 2
                    row.update(ns=[n*factor]*count, elapsed_ns=(n*factor+3)*count,
                               user_ns=3*n*count, system_ns=2*n*count,
                               alloc_bytes=(n**2)*count)
                    rows.append(row)
        self.metrics,self.comparison,_=report.aggregate(rows)
        self.publish()

    def publish(self):
        for name, rows in [("metrics",self.metrics),("comparison",self.comparison)]:
            report.csv_file(self.root/(name+".csv"),rows)

    def test_uses_per_operation_raw_values(self):
        results=profile.load(self.root)
        self.assertEqual(len(results),len(profile.CASES)*8)
        # 30 versus 15 samples per round. These averages grow 10x and 100x.
        small,large=(results["parse","write.parse",n,"after"] for n in (100,1000))
        self.assertEqual(large["cpu_ms"]/small["cpu_ms"],10)
        self.assertEqual(large["alloc_B"]/small["alloc_B"],100)
        self.assertEqual(large["p50_ms"],Fraction(2,1000))
        page="\n".join(profile.lines(results,47))
        self.assertIn("第 47 版",page)
        self.assertIn("（10×）",page)
        self.assertIn("（100×）",page)

    def test_zero(self):
        self.assertEqual(list(profile.series([0,0,3,0,5],1)),["0","0（—）","3（—）","0（0×）","5（—）"])

    def test_missing_duplicate_or_inapplicable_is_rejected(self):
        for rows in (self.metrics,self.comparison):
            for method in ("drop","duplicate","scope","bad size"):
                with self.subTest(method=method):
                    copy=rows[:]
                    if method=="drop":rows.pop()
                    elif method=="duplicate":rows.append(rows[0])
                    elif method=="scope":rows[0]=dict(rows[0],scope="capacity_only")
                    else:rows[0]=dict(rows[0],size=1000000)
                    self.publish()
                    with self.assertRaises((ValueError,KeyError)):
                        profile.load(self.root)
                    rows[:]=copy
        for key,value in [("cpu_ns_total",1),("alloc_B_total",""),("p50_ns",1000000),
                          ("samples",1),("rounds",1),("timing","latency_only")]:
            with self.subTest(key=key):
                old=self.metrics[0]
                self.metrics[0]=dict(old,**{key:value})
                self.publish()
                with self.assertRaises(ValueError):
                    profile.load(self.root)
                self.metrics[0]=old


if __name__=="__main__":
    unittest.main()
