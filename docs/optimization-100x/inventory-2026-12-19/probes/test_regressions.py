"""Offline synthetic checks. The matrix writer supplies the real CSV schema."""
import tempfile
import unittest
from fractions import Fraction
from pathlib import Path

import report
from regressions import FIELDS, SIDES, analyze, change, max_rank, write


def fixture(group='parse', size=100):
    # The parse fixture has two rounds of 30 operations on each side.
    # Resource means intentionally have recurring decimal expansions.
    raw = []
    for meta in report.PLAN.values():
        g,test,names,n,count,turn,side = meta
        if (g,n)!=(group,size):
            continue
        after = side=='after'
        row = dict(group=g,test=test,size=n,round=turn,variant=side,split=False,procs='4',
                   binary_sha256='a'*64,start=turn*10+(after==(turn%2==1)),load=[1,2,3])
        if g=='ui':
            actions = {k:[100+10*after]*(1 if k=='mount' else count) for k in report.ACTIONS}
            raw.append(dict(row,kind='AUDITBROWSER',values=dict(ready_us=actions,frame_us=actions)))
            continue
        row.update({k:0 for k in report.COUNTERS})
        row.update(case=names,ns=[10_500_000 if after else 10_000_000]*count,begin={},end={},
                   elapsed_ns=1_000_000_000 if after else 950_000_000,
                   user_ns=42_000_000 if after else 40_000_000,
                   alloc_bytes=42 if after else 40,allocs=21 if after else 20)
        raw.append(row)
    return raw


def tables(raw):
    metrics,summary,rounds = report.aggregate(raw)
    plan = {(r['group'],r['size'],r['round'],r['variant']) for r in raw}
    plan = {name:m for name,m in report.PLAN.items() if (m[0],m[3],m[5],m[6]) in plan}
    return dict(metrics=metrics,comparison=summary,coverage=report.coverage(raw,plan),
                **{'paired-rounds':rounds})


class Screening(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def check(self, reports):
        for name,rows in reports.items():
            report.csv_file(self.root/(name+'.csv'),rows)
        return analyze(self.root)

    def test_direction_threshold_and_zero(self):
        self.assertEqual(change('ops_s',Fraction(100),Fraction(95)),(True,5))
        self.assertEqual(change('cpu_ms',Fraction(100),Fraction(105)),(True,5))
        self.assertEqual(change('alloc_B',Fraction(0),Fraction(1)),(True,None))
        self.assertEqual(change('p50_ms',Fraction(0),Fraction(0)),(False,None))
        self.assertFalse(change('ops_s',Fraction(10),Fraction(11))[0])

    def test_rank_is_max(self):
        for field,n in [('p50_ms',2),('p95_ms',20),('p99_ms',100)]:
            self.assertTrue(max_rank(field,n-1))
            self.assertFalse(max_rank(field,n))
        self.assertIsNone(max_rank('ops_s',1))

    def test_recurring_decimal_does_not_cross_five_percent(self):
        # 80 / 60 -> 84 / 60 CPU ms is exactly +5%. Rounding the old mean
        # to 1.33333333333333 would incorrectly flag a >5% change.
        raw = fixture()
        flags,groups = self.check(tables(raw))
        self.assertEqual((flags,groups[0]['checked']),([],7))
        for row in raw:
            if row['variant']=='after' and row['round']==2:
                row['user_ns']+=1
                row['elapsed_ns']+=1
                row['alloc_bytes']+=1
                row['allocs']+=1
                row['ns'][-1]+=1
        flags,groups = self.check(tables(raw))
        self.assertEqual({f['metric'] for f in flags},{'cpu_ms','ops_s','alloc_B','allocations','p99_ms'})
        for f in flags:
            self.assertGreater(f['loss_pct'],5)
            self.assertEqual((f['worse_rounds'],f['over_5pct_rounds'],f['after_first_worse']),(2,1,1))
        self.assertEqual(groups[0]['over_5pct'],5)

    def test_from_zero_and_mixed_round_direction(self):
        raw = fixture()
        for row in raw:
            row['alloc_bytes'] = 0 if row['variant']=='before' else 30
            if row['variant']=='after':
                row['elapsed_ns']=1_500_000_000 if row['round']==1 else 875_000_000
        flags,groups = self.check(tables(raw))
        byfield = {r['metric']:r for r in flags}
        self.assertEqual(set(byfield),{'ops_s','alloc_B'})
        self.assertEqual(byfield['ops_s']['loss_pct'],20)
        self.assertEqual(byfield['ops_s']['cost_delta'],Fraction(95,12))
        self.assertEqual(byfield['ops_s']['before_first_worse'],1)
        self.assertEqual(byfield['ops_s']['after_first_worse'],0)
        self.assertEqual(byfield['alloc_B']['reason'],'from_zero')
        self.assertEqual(byfield['alloc_B']['round_loss_pct'],'1=NA 2=NA')
        self.assertEqual((groups[0]['over_5pct'],groups[0]['from_zero']),(1,1))
        write(self.root/'regressions.csv',flags)
        self.assertIn('from_zero',(self.root/'regressions.csv').read_text())

    def test_only_latency_is_applicable_to_browser_actions(self):
        flags,groups = self.check(tables(fixture('ui')))
        self.assertEqual(groups[0]['checked'],26*3)
        self.assertEqual({r['metric'] for r in flags},set(FIELDS[:3]))
        self.assertEqual({r['samples_per_side'] for r in flags},{10,100})

    def test_partial_runs_are_accounted_without_speed_claim(self):
        for raw,scope in ((fixture()[:1],'unpaired'),(fixture()[:2],'incomplete')):
            flags,groups = self.check(tables(raw))
            self.assertEqual((flags,groups[0]['checked'],groups[0][scope]),([],0,1))

    def test_unknown_or_changed_scope_and_timing(self):
        for name in ('metrics','paired-rounds','comparison'):
            for scope in ('bogus','unpaired','capacity_only','incomplete'):
                with self.subTest(name=name,scope=scope),self.assertRaises(ValueError):
                    data = tables(fixture())
                    data[name][0]['scope']=scope
                    self.check(data)
        for field,value in [('variant','bogus'),('timing','unsupported'),('timing','latency_only')]:
            with self.subTest(field=field,value=value),self.assertRaises(ValueError):
                data = tables(fixture())
                for metric in data['metrics']:
                    metric[field]=value
                for side in SIDES:
                    data['comparison'][0][field+'_'+side]=value
                self.check(data)

    def test_missing_on_both_sides_is_not_a_pass(self):
        for field in (*FIELDS,*report.RANK_NS,*report.TOTALS):
            with self.subTest(field=field),self.assertRaises(ValueError):
                data = tables(fixture())
                for metric in data['metrics']:
                    metric.pop(field)
                for side in SIDES:
                    data['comparison'][0].pop(field+'_'+side,None)
                self.check(data)
        for field in (*FIELDS[:3],*FIELDS[4:],*report.RANK_NS,*report.TOTALS):
            with self.subTest(round_field=field),self.assertRaises(ValueError):
                data = tables(fixture())
                for row in data['paired-rounds']:
                    for side in SIDES:
                        row.pop(side+'_'+field)
                self.check(data)

    def test_coverage_rejects_dropped_case_and_missing_process(self):
        data = tables(fixture('ui'))
        for table in ('metrics','comparison','paired-rounds'):
            data[table] = [r for r in data[table] if r['case']!='ui.ready.mount']
        with self.assertRaises(ValueError):
            self.check(data)
        data = tables(fixture())
        absent = next(r for r in data['coverage'] if r['state']=='outside_selection')
        absent['state']='missing'
        with self.assertRaises(ValueError):
            self.check(data)

    def test_threshold_uses_integers_even_when_display_is_identical(self):
        raw = fixture()
        for row in raw:
            row['alloc_bytes'] = 10**16 if row['variant']=='before' else 105*10**14
        exact = tables(raw)
        self.assertEqual(self.check(exact)[0],[])
        raw[1]['alloc_bytes']+=1
        changed = tables(raw)
        self.assertEqual(report.display(exact['metrics'][1]['alloc_B']),
                         report.display(changed['metrics'][1]['alloc_B']))
        flags,_ = self.check(changed)
        self.assertEqual([f['metric'] for f in flags],['alloc_B'])
        self.assertGreater(flags[0]['loss_pct'],5)
        self.assertEqual(flags[0]['over_5pct_rounds'],1)

    def test_broken_rounds_fail_even_without_pooled_regressions(self):
        for mutation in ('missing','duplicate','wrong-total','bad-display','no-ratio','negative','wrong-order','wrong-load'):
            with self.subTest(mutation=mutation),self.assertRaises(ValueError):
                data = tables(fixture())
                rows = data['paired-rounds']
                if mutation=='missing':
                    rows.pop()
                elif mutation=='duplicate':
                    rows[1]=rows[0]
                elif mutation=='wrong-total':
                    rows[0]['before_cpu_ns_total']+=1
                elif mutation=='bad-display':
                    rows[0]['before_p50_ms']=123
                elif mutation=='no-ratio':
                    rows[0].pop('throughput_speedup')
                elif mutation=='negative':
                    rows[0]['after_allocations_total']=-1
                elif mutation=='wrong-order':
                    rows[0]['actual_first']='after'
                elif mutation=='wrong-load':
                    rows[0]['load_before']=999
                self.check(data)


if __name__=='__main__':
    unittest.main()
