"""Synthetic text only. No measurements, filesystem fixtures, or Go executables."""
import csv
import gzip
import json
from pathlib import Path
import tempfile
import unittest
import lookup_report as report


def fixture():
    rows = []
    for size,count in ((1,30),(100,30),(1000,30),(10000,12)):
        for pos in ('first','last'):
            for i in range(4):
                for j in range(2):
                    method = ('original','lstat')[(i+j)%2]
                    duration = 100 if method=='original' else (105 if i<2 else 106)
                    row = dict.fromkeys(report.COUNTERS,0)
                    row.update(case=f'directory.{pos}.{i+1}.{method}',size=size,ns=[duration]*count,
                               elapsed_ns=(duration+10)*count,user_ns=12*count,system_ns=3*count,
                               alloc_bytes=50*count,allocs=count,maxrss=1000+len(rows),
                               started=float(1000+size),binary_sha256='a'*64)
                    rows.append(row)
    return rows


class DirectoryLookup(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.path = self.root/'raw.jsonl'
        self.log = self.root/'check.log'
        self.log.write_text('=== RUN   TestDirectoryTrialAlias\n    trial.go:102: '+report.PROOF+
                            '\n--- PASS: TestDirectoryTrialAlias (0.00s)\nPASS\n')

    def save(self,rows):
        self.path.write_text(''.join(json.dumps(r)+'\n' for r in rows))

    def test_pooled_denominators_and_gzip(self):
        self.save(fixture())
        report.run(self.root,self.root/'plain')
        with (self.root/'plain/comparison.csv').open(encoding='utf-8-sig') as f:
            rows = list(csv.DictReader(f))
        self.assertEqual(len(rows),8)
        self.assertEqual(rows[0]['original_samples'],'120')
        self.assertEqual(rows[-1]['original_samples'],'48')
        self.assertEqual(rows[-1]['original_p99_rank_is_max'],'True')
        self.assertEqual(rows[0]['lstat_p95_slower_rounds'],'4')
        self.assertEqual(rows[0]['lstat_p95_over_5pct_rounds'],'2')
        self.assertEqual(float(rows[0]['original_ops_s']),1e9/110)
        self.assertEqual(float(rows[-1]['original_cpu_ns_op']),15)
        self.assertEqual(float(rows[-1]['lstat_alloc_B_op']),50)
        self.assertEqual([r['directory_candidates'] for r in (rows[0],rows[1],rows[-1])],['1','2','8002'])
        self.assertEqual(len((self.root/'plain/rounds.csv').read_text().splitlines()),33)
        self.path.with_suffix('.jsonl.gz').write_bytes(gzip.compress(self.path.read_bytes()))
        with self.assertRaises(ValueError):
            report.read(self.root)
        self.path.unlink()
        report.run(self.root,self.root/'compressed')
        for p in (self.root/'plain').iterdir():
            self.assertEqual(p.read_bytes(),(self.root/'compressed'/p.name).read_bytes())

    def test_order_size_identity_and_counters(self):
        for key,value in [('size',True),('ns',[1]*29),('ns',[False]*30),('case','directory.last.1.lstat'),
                          ('elapsed_ns',1),('alloc_bytes',-1),('maxrss',1),('started',2),
                          ('body_bytes',1),('binary_sha256','b'*64)]:
            rows = fixture()
            rows[1][key] = value
            self.save(rows)
            with self.subTest(key=key),self.assertRaises(ValueError):
                report.read(self.root)
        good = fixture()
        for rows in [good[:-1],good+[good[0]],good[16:]+good[:16],good[1:2]+good[:1]+good[2:]]:
            self.save(rows)
            with self.assertRaises(ValueError):
                report.read(self.root)

    def test_counterexample_required_and_missing_is_not_zero(self):
        self.save(fixture())
        self.log.write_text('--- PASS: TestDirectoryTrialAlias (0.00s)\nPASS\n')
        with self.assertRaises(ValueError):
            report.run(self.root,self.root/'out')
        self.assertFalse((self.root/'out').exists())
        rows = fixture()
        for r in rows:
            r.update(alloc_bytes=0)
        one = {(1,'first',1,k):r for k,r in zip(report.SIDES,rows)}
        self.assertIsNone(report.pair(one,1,'first',[1])['alloc_B_op_change_pct'])


if __name__=='__main__':
    unittest.main()
