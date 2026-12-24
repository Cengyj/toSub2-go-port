"""Synthetic reopen pairs. No build, credential or network access."""
import csv
import gzip
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest

import recheck
import soak_summary as ss


def capture(turn,side):
    after = side=='after'
    tag = f'{turn:02}-{side}'
    start = turn*1000+100*int(after==(turn%2==1))
    cfg = dict(variant=tag,size=1000,blocks=1,cycles=40,restarts=25,stops=1,race=False,procs=4,gogc=100,
               start=start,load=[1,2,3],binary_sha256=('b' if after else 'a')*64)
    stats = dict.fromkeys(ss.DELTA+ss.CUMULATIVE+ss.LEVEL+('heap_sys','heap_released','heap_before_gc'),0)
    stats.update(fd=4,goroutines=2,elapsed_ns=10000)
    plan = [('baseline',0),('warm',0),('steady',1)]+[('restart',i+1) for i in range(25)]+[('blocked',1),('closed',0)]
    rows = []
    for i,(stage,block) in enumerate(plan):
        ns = {k:[1] for k in ss.STAGES[stage]}
        if stage=='steady':
            ns['five_reads'] = [10]*40
        if stage=='restart':
            # The component tails occur on different samples.
            opened = (210 if turn%2 else 180) if after else (200 if block<=2 else 100)
            first = 500 if after else (2000 if 3<=block<=4 else 1000)
            ns.update(new_start=[opened],first_reads=[first],new_to_ready=[opened+first+2],
                      idle_close=[(105 if turn<=3 else 106) if after else 100])
        rows.append(dict(cfg,**stats,stage=stage,block=block,ns=ns or None,process_sample_time=start+i+1))
    return rows


def save(path,rows):
    path.write_text(''.join(json.dumps(r)+'\n' for r in rows))


class Reopen(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.a = SimpleNamespace(raw=root/'raw',out=root/'out',probes=Path(ss.__file__).parent)
        self.a.raw.mkdir()
        for turn in range(1,7):
            for side in ('before','after'):
                save(self.a.raw/f'{turn:02}-{side}.jsonl',capture(turn,side))
        self.first = self.a.raw/'01-before.jsonl'

    def test_direct_ready_and_order_effect(self):
        self.first.with_suffix('.jsonl.gz').write_bytes(gzip.compress(self.first.read_bytes()))
        self.first.unlink()
        recheck.run(self.a)
        with (self.a.out/'comparison.csv').open(encoding='utf-8-sig') as f:
            table = {r['metric']:r for r in csv.DictReader(f)}
        self.assertEqual(table['new_to_ready']['n_per_side'],'150')
        self.assertEqual(table['new_to_ready']['before_p95_ns'],'2102')
        self.assertEqual(table['new_to_ready']['slower_pairs'],'0')
        self.assertEqual(table['new_start']['slower_before_first'],'3')
        self.assertEqual(table['new_start']['slower_after_first'],'0')
        self.assertEqual(table['idle_close']['over_5pct_pairs'],'3')
        self.assertEqual(len((self.a.out/'pairs.csv').read_text().splitlines()),31)
        self.assertTrue((self.a.out/'details/summary.md').exists())

    def test_reject_partial_duplicate_and_wrong_order(self):
        extra = self.first.with_suffix('.jsonl.gz')
        extra.write_bytes(gzip.compress(self.first.read_bytes()))
        with self.assertRaises(ValueError):
            recheck.run(self.a)
        extra.unlink()
        self.first.unlink()
        with self.assertRaises(ValueError):
            recheck.run(self.a)
        for change in ('overlap','swap','truncated','nested','resource','counter','race'):
            rows = capture(1,'before')
            if change=='overlap':
                rows[-1]['process_sample_time'] += 2000
            elif change=='swap':
                rows[3],rows[4] = rows[4],rows[3]
            elif change=='truncated':
                rows.pop()
            elif change=='nested':
                rows[4]['ns']['new_to_ready'] = [1]
            elif change=='resource':
                rows[-1]['fd'] = 5
            elif change=='counter':
                rows[0]['elapsed_ns'] = -1
            elif change=='race':
                for r in rows: r['race'] = True
            save(self.first,rows)
            with self.subTest(variant=change),self.assertRaises(ValueError):
                recheck.run(self.a)
        self.assertFalse(self.a.out.exists())

    def test_zero_denominator_and_max_rank(self):
        r = recheck.comparison('idle_close',[0]*25,[1]*25)
        self.assertIsNone(r['p95_change_pct'])
        self.assertTrue(r['p99_rank_is_max'])
        self.assertEqual(recheck.ranks(list(range(1,151))),dict(p50_ns=75,p95_ns=143,p99_ns=149))


if __name__=='__main__':
    unittest.main()
