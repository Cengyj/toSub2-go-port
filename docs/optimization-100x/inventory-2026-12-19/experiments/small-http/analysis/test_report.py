"""Synthetic offline diagnostics. No subprocesses, Go commands or network."""
import copy
import json
import tempfile
import unittest
from pathlib import Path

import report


def step(index):
    def stage(calls,ns):
        return dict(calls=calls,ns=ns,errors=0)
    # Synthetic values for time accounting only. Exactly four commits.
    stages = {k:stage(4,1_000) for k in report.COMMITS}
    stages.update({'ancestor.00':stage(4,6500),'ancestor.01':stage(4,4500),'ancestor.02':stage(2,3000)})
    stages['ensure_chain']['ns']=16_000
    stages['leaf_sync']['ns']=5_000
    stages['directory_sync_only']=stage(14,16_000)
    stages['file_sync']['ns']=10_000+index*20
    stages['write']['ns']=36_000+index*20
    calls = [1100,1200,1300,1400,40_000+index*100,1500,1600]
    return dict(calls_ns=calls,stages=stages)


def fixture(size=100, rounds=10):
    rows=[]
    for turn in range(1,rounds+1):
        for after in ((False,True) if turn%2 else (True,False)):
            start = size*100+len(rows)*2
            row = {k:10 for k in report.COUNTERS}
            steps=[step((turn-1)*10+i+int(after)) for i in range(10)]
            ns=[sum(s['calls_ns'])+100 for s in steps]
            row.update(size=size,case='http.workflow',turn=turn,variant='after' if after else 'before',
                       binary_sha256=('b' if after else 'a')*64,start=start,end=start+1,ns=ns,steps=steps,
                       user_ns=1_000_000,system_ns=2_000_000,
                       elapsed_ns=2_000_000 if after else 3_000_000,body_bytes=140_000,alloc_bytes=100_000)
            rows.append(row)
    return rows


class TestOffline(unittest.TestCase):
    def setUp(self):
        td=tempfile.TemporaryDirectory(dir=Path(__file__).resolve().parent)
        self.addCleanup(td.cleanup)
        self.d=Path(td.name)

    def save(self, rows, name='trace.jsonl'):
        path=self.d/name
        path.write_text(''.join(json.dumps(r)+'\n' for r in rows))
        return path

    def test_complete_reports(self):
        paths=[self.save(fixture(size),str(size)+'.jsonl') for size in (1000,100)]
        out=report.build(paths,self.d/'result')
        self.assertEqual([o['resources'][0]['size'] for o in out],[100,1000])
        for data in out:
            before,after=data['resources']
            self.assertEqual((before['samples'],len(data['samples']),len(data['paired'])),(100,200,10))
            self.assertEqual((before['alloc_B_op'],before['cpu_ms_op'],after['ops_s']),(10_000,.3,5_000))
            self.assertEqual([r['first'] for r in data['paired']],list(report.SIDES)*5)
            slow=[r for r in data['samples'] if r['variant']=='before' and r['tail_rank']]
            self.assertEqual([r['position'] for r in slow],[6,7,8,9,10])
            self.assertEqual([r['tail_rank'] for r in slow],[5,4,3,2,1])
            table={(r['cohort'],r['family'],r['stage']):r for r in data['parts']}
            flow=table['all','nested','workflow']
            self.assertEqual([flow['before_p%d_ms'%p] for p in (50,95,99)],[(48200+100*(p-1))/1e6 for p in (50,95,99)])
            self.assertEqual(table['slowest_5pct','nested','workflow']['samples_per_side'],5)
            self.assertEqual([table['all','requests',k]['calls_per_workflow'] for k in report.CALLS],[1]*7)
            self.assertEqual(table['all','sync','six_get']['calls_per_workflow'],6)
            self.assertEqual(table['all','nested','sync_only']['calls_per_workflow'],18)
            for family in ('requests','preview','sync'):
                for side in report.SIDES:
                    shares = sum(r[side+'_share_pct'] for r in data['parts'] if r['cohort']=='all' and r['family']==family)
                    self.assertAlmostEqual(shares,100)
            for s in data['samples']:
                self.assertEqual(s['workflow_ns'],sum(s[k+'_ns'] for k in report.BLOCKS))
                self.assertEqual(s['preview_ns'],sum(s[k+'_ns'] for k in report.COMMIT_PARTS))
                self.assertEqual((s['ancestor_total_ns'],s['directory_other_ns'],s['write_other_ns']),(14_000,3000,1000))
        self.assertTrue((self.d/'result/report.md').read_text().count('最慢 5% 的耗时分解')==2)
        for name in out[0]:
            self.assertTrue((self.d/('result/'+name+'.csv')).is_file())
        with self.assertRaises(FileExistsError):
            report.build(paths,self.d/'result')

    def test_smoke_is_not_ten_rounds(self):
        path=self.save(fixture(rounds=1))
        with self.assertRaises(ValueError):
            report.build([path],self.d/'full')
        self.assertFalse((self.d/'full').exists())
        out=report.build([path],self.d/'smoke',smoke=True)[0]
        self.assertEqual({p['cohort'] for p in out['parts']},{'all'})
        self.assertFalse(any(s['tail_rank'] for s in out['samples']))

    def test_reject_bad_processes_and_counts(self):
        base=fixture()
        bad=[
            lambda x:x.pop(), lambda x:x.reverse(), lambda x:x[2].update(turn=1),
            lambda x:x[2].update(variant='before'),lambda x:x[5].update(size=1000),
            lambda x:x[2].update(binary_sha256='c'*64),lambda x:x[3].update(start=x[2]['start']),
            lambda x:x[0].update(alloc_bytes=-1),lambda x:x[0].update(gc=True),
            lambda x:x[0].update(start=float('nan')),lambda x:x[0].update(elapsed_ns=200),
            lambda x:x[0]['ns'].pop(),lambda x:x[0]['steps'].pop(),
            lambda x:x[0]['steps'][0]['calls_ns'].pop(),
            lambda x:x[0]['steps'][0]['calls_ns'].__setitem__(0,1000000),
            lambda x:x[0]['steps'][0]['stages'].pop('ancestor.01'),
            lambda x:x[0]['steps'][0]['stages']['file_sync'].update(errors=1),
            lambda x:x[0]['steps'][0]['stages']['rename'].update(calls=3),
            lambda x:x[0]['steps'][0]['stages']['write'].update(ns=42000),
            lambda x:x[0]['steps'][0]['stages']['ensure_chain'].update(ns=14999),
            lambda x:x[0]['steps'][0]['stages']['directory_sync_only'].update(calls=13),
            lambda x:x[0]['steps'][0]['stages']['directory_sync_only'].update(ns=19001)
        ]
        for i,mutate in enumerate(bad):
            with self.subTest(counterexample=i),self.assertRaises(ValueError):
                rows = copy.deepcopy(base)
                mutate(rows)
                report.parse_file(self.save(rows),False)
        path=self.save(base)
        with self.assertRaises(ValueError):
            report.build([path,path],self.d/'dup')
        path.write_text(path.read_text().replace('"case":','"case":"http.workflow","case":',1))
        with self.assertRaises(ValueError):
            report.parse_file(path,False)


if __name__=='__main__':
    unittest.main()
