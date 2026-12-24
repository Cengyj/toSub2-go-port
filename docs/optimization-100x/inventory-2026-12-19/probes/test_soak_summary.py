"""Small self-contained captures. No service or benchmark process is started."""
from copy import deepcopy
import gzip
import json
from pathlib import Path
import tempfile
import unittest
import soak_summary as s


def fixture():
    rows = []
    meta = dict(variant='after-long',size=100,blocks=2,cycles=10,restarts=1,stops=1,
                race=False,procs=4,gogc=100,start=100,load=[1,2,3],binary_sha256='a'*64)
    counters = dict.fromkeys(s.DELTA+s.CUMULATIVE+s.LEVEL+('heap_sys','heap_released','heap_before_gc'),0)
    counters.update(fd=4,goroutines=2,elapsed_ns=200)
    for stage,block in [('baseline',0),('warm',0),('steady',1),('steady',2),('restart',1),('blocked',1),('closed',0)]:
        ns = {k:[1] for k in s.STAGES[stage]}
        if stage=='steady':
            ns['five_reads'] = list(range(20-block+1,0,-2))
        if stage=='restart':
            ns['new_to_ready'] = [2]
        rows.append(dict(meta,**counters,stage=stage,block=block,ns=ns or None,process_sample_time=101+len(rows)))
    return rows


class Summary(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.path = self.root/'example.jsonl'

    def save(self,rows):
        self.path.write_text(''.join(json.dumps(r)+'\n' for r in rows))

    def test_interleaved_ranks_and_gzip(self):
        self.save(fixture())
        latency,stages = s.summarize(self.path)
        r = next(x for x in latency if x['metric']=='five_reads')
        self.assertEqual([r[k] for k in ('samples','min_ns','p50_ns','p95_ns','p99_ns','max_ns')],[20,1,10,19,20,20])
        self.assertEqual(r['work_ns'],210)
        self.assertFalse(r['p95_rank_is_max'])
        self.assertTrue(r['p99_rank_is_max'])
        self.assertEqual(stages[2]['elapsed_ns'],400)
        compressed = self.path.with_suffix('.jsonl.gz')
        compressed.write_bytes(gzip.compress(self.path.read_bytes()))
        self.assertEqual((latency,stages),s.summarize(compressed))
        with self.assertRaises(ValueError):
            s.run([self.path,compressed],self.root/'out')
        self.assertFalse((self.root/'out').exists())
        compressed.write_bytes(compressed.read_bytes()[:-2])
        with self.assertRaises(ValueError):
            s.run([compressed],self.root/'out')

    def test_reject_counterexamples(self):
        base = fixture()
        for i,patch in [(2,dict(block=2)),(2,dict(variant='other')),(3,dict(stage='restart')),
                        (0,dict(ns={})),(1,dict(ns={'first_reads':[-1]})),(1,dict(ns={'first_reads':[True]})),
                        (1,dict(ns={'first_reads':[201]})),(1,dict(ns={'first_reads':[]})),
                        (2,dict(ns={'five_reads':[0]*10})),(3,dict(cycles=9)),(4,dict(elapsed_ns=-1)),
                        (5,dict(goroutines=0)),(5,dict(user_ns=-1)),(5,dict(disk_read=10)),
                        (6,dict(fd=5)),(6,dict(goroutines=3)),(6,dict(process_sample_time=-1))]:
            with self.subTest(i=i,patch=patch),self.assertRaises(ValueError):
                rows = deepcopy(base)
                rows[i].update(patch)
                self.save(rows)
                s.summarize(self.path)
        for rows in ([],base[:-1],base+[base[-1]],base[:2]+base[3:]):
            self.save(rows)
            with self.assertRaises(ValueError):
                s.summarize(self.path)
        base[4]['ns']['new_to_ready'] = [1]
        self.save(base)
        with self.assertRaises(ValueError):
            s.summarize(self.path)

    def test_linux_and_same_variant_independent_runs(self):
        rows = fixture()
        self.save(rows)
        linux = self.root/'linux.jsonl'
        for r in rows:
            del r['footprint']
            r['start'] += 1
        linux.write_text(''.join(json.dumps(r)+'\n' for r in rows))
        s.run([linux,self.path],self.root/'out')
        self.assertEqual(len((self.root/'out'/'soak-latency.csv').read_text().splitlines()),25)
        self.assertEqual(len((self.root/'out'/'soak-stages.csv').read_text().splitlines()),13)
        report = (self.root/'out'/'summary.md').read_text()
        self.assertEqual(report.count('并发完成五项读取'),2)
        self.assertEqual(report.count('95,238,095.24'),2)
        self.assertNotIn('None',report)


if __name__=='__main__':
    unittest.main()
