"""Synthetic JSONL only. Imports the same offline validator as the driver."""
import csv
import gzip
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest

import soak_summary as s
import steady_report as report


def write_trial(a,turn,pos,tag):
    start = (turn*10+pos)*100
    cfg = dict(variant=tag.replace('+','-'),size=a.size,blocks=a.blocks,cycles=a.cycles,restarts=1,stops=1,
               race=False,procs=4,gogc=100,binary_sha256=str(a.variants.index(tag)+1)*64,start=start,load=[1,2,3])
    phases = ('baseline','warm','steady','restart','blocked','closed')
    counters = dict.fromkeys(s.DELTA+s.CUMULATIVE+s.LEVEL+('heap_before_gc','heap_sys','heap_released'),0)
    counters.update(fd=4,goroutines=2,elapsed_ns=5000)
    rows = []
    for i,stage in enumerate(phases):
        ns = {k:[1] for k in s.STAGES[stage]}
        if stage=='restart':
            ns['new_to_ready'] = [2]
        row = dict(cfg,**counters,stage=stage,block=int(stage in ('steady','restart','blocked')),
                   process_sample_time=start+i+1,ns=ns or None)
        if stage=='steady':
            ns['five_reads'] = [10]*10 if turn==1 else [1]*9+[1000]
            index = a.variants.index(tag)
            row.update(user_ns=2000,system_ns=3000,alloc_bytes=1000-100*index,allocs=10+index,gc=index,
                       heap_after_gc=200+index,rss=240-index,footprint=210)
        elif stage=='warm':
            row.update(heap_after_gc=185,rss=245,footprint=200)
        rows.append(row)
    path = a.source/f'{turn:02}-{pos:02}-{tag}.jsonl'
    path.write_text(''.join(json.dumps(row)+'\n' for row in rows))


class Review(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.a = SimpleNamespace(source=root,out=root/'report',rounds=2,blocks=1,cycles=10,size=100,
                                 variants=['base','page','stamps+sum+page'],reference='base')
        self.fill()

    def fill(self):
        for turn,tags in [(1,self.a.variants),(2,self.a.variants[::-1])]:
            for pos,tag in enumerate(tags,1):
                write_trial(self.a,turn,pos,tag)

    def test_pool_raw_ranks_and_separate_variants(self):
        path = self.a.source/'02-01-stamps+sum+page.jsonl'
        path.with_suffix('.jsonl.gz').write_bytes(gzip.compress(path.read_bytes()))
        path.unlink()
        report.run(self.a,s)
        with (self.a.out/'paired.csv').open(encoding='utf-8-sig') as f:
            data = {(r['variant'],r['metric']):r for r in csv.DictReader(f)}
        self.assertEqual(data['page','p95_us']['variant_value'],'0.01')
        self.assertEqual(data['page','cpu_us']['reference_value'],'0.5')
        self.assertEqual(data['page','alloc_B']['change_pct'],'-10')
        self.assertEqual(data['stamps+sum+page','alloc_B']['change_pct'],'-20')
        self.assertEqual(data['page','gc_per_1000']['change_pct'],'')
        self.assertEqual(data['page','heap_after_gc_net_B']['variant_value'],'16')
        self.assertEqual(data['page','rss_net_B']['delta'],'-1')
        self.assertEqual(data['page','alloc_B']['lower_rounds'],'2')

    def test_missing_duplicate_and_unfinished(self):
        path = self.a.source/'01-02-page.jsonl'
        duplicate = path.with_suffix('.jsonl.gz')
        duplicate.write_bytes(gzip.compress(path.read_bytes()))
        with self.assertRaises(ValueError):
            report.run(self.a,s)
        duplicate.unlink()
        path.unlink()
        with self.assertRaises(ValueError):
            report.run(self.a,s)
        self.fill()
        (self.a.source/'unfinished.partial').touch()
        with self.assertRaises(ValueError):
            report.run(self.a,s)
        self.assertFalse(self.a.out.exists())

    def test_mixed_binary_dimensions_order_and_resource_leak(self):
        path = self.a.source/'02-02-page.jsonl'
        original = path.read_text()
        for patch in [dict(binary_sha256='f'*64),dict(variant='base'),dict(cycles=9),dict(size=1000),
                      dict(start=1),dict(race=True),dict(stops=3)]:
            with self.subTest(patch=patch),self.assertRaises(ValueError):
                path.write_text(''.join(json.dumps(dict(json.loads(x),**patch))+'\n' for x in original.splitlines()))
                report.run(self.a,s)
        for index,patch in [(2,dict(allocs=-1)),(2,dict(block=2)),(5,dict(fd=7)),(5,dict(goroutines=5))]:
            with self.subTest(patch=patch),self.assertRaises(ValueError):
                rows = [json.loads(x) for x in original.splitlines()]
                rows[index].update(patch)
                path.write_text(''.join(json.dumps(x)+'\n' for x in rows))
                report.run(self.a,s)
        self.assertFalse(self.a.out.exists())


if __name__=='__main__':
    unittest.main()
