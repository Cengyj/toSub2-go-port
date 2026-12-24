"""Check Markdown against the validated per-side and comparison tables."""
import csv
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest

import report
import tables
from test_report import record


class Tables(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.src = Path(temp.name)
        self.out = self.src / 'rendered'

    def sample(self, group='flow', size='100', rounds=None, side=None):
        plan = report.select_plan(SimpleNamespace(groups=group, sizes=size, rounds=rounds, side=side))
        rows = []
        for m in plan.values():
            if group=='poll-large':
                count = m[4]
                process = [record(m,'poll.open',100*count),record(m,'poll.stable',0),
                           record(m,kind='AUDITHTTP',initial=100,changed=100,observations=2,
                                  requests=2*count+2,status304=count)]
            else:
                process = [record(m,'http.workflow')]
            report.check_run(process,m)
            rows.extend(process)
        metrics, compare, _ = report.aggregate(rows)
        report.csv_file(self.src/'metrics.csv', metrics)
        report.csv_file(self.src/'comparison.csv', compare)
        report.csv_file(self.src/'coverage.csv', report.coverage(rows,plan))

    def test_operation_labels(self):
        cases = set()
        for decision in report.PLAN.values():
            names, _ = report.expected_run(decision)
            if decision[0] == 'remote':
                cases.update(c+'.observe' for c in names)
            cases.update(names)
        cases.update('ui.'+phase+'.'+action for phase in ('ready','frame') for action in report.ACTIONS)
        self.assertEqual(set(tables.OPERATION), cases)
        for text in tables.OPERATION.values():
            self.assertNotRegex(text, r'[\r\n<>|&]')
            self.assertTrue(text.strip())

    def test_review_flags(self):
        row = dict(group="flow", case="http.workflow", size="100", scope="paired")
        left = dict(timing="timed_loop", p95_ns=100, elapsed_ns_total=190)
        right = dict(timing="timed_loop", p95_ns=105, elapsed_ns_total=200)
        metrics = {("flow", "http.workflow", 100, "before"):left,
                   ("flow", "http.workflow", 100, "after"):right}
        self.assertEqual(tables.review_flags(row, metrics), "")
        right.update(p95_ns=106, elapsed_ns_total=201)
        self.assertEqual(tables.review_flags(row, metrics), "P95 延长、吞吐下降")
        left.update(p95_ns=0, timing="latency_only")
        self.assertEqual(tables.review_flags(row, metrics), "P95 从零增加")
        for scope, mark in [("capacity_only","仅容量"),("incomplete","未配齐"),("unpaired","未配齐")]:
            self.assertEqual(tables.review_flags(dict(row, scope=scope), {}), mark)

    def test_navigation(self):
        self.sample(size="100,1000")
        tables.build(self.src,self.out,True)
        self.assertNotIn('capacity.csv', (self.out/'README.md').read_text())
        text = (self.out/'http.md').read_text()
        self.assertEqual(text.count('<details open>'), 1)
        self.assertEqual(text.count('</details>'), 1)
        self.assertIn(' · http.workflow · 2 档</summary>', text)
        self.assertIn('</summary>\n\n| 场景 |', text)
        self.assertEqual(text.count(chr(96)+'http.workflow'+chr(96)), 4)
        self.assertNotIn('档需复查', text)
        with (self.out/'compare-zh.csv').open(encoding='utf-8-sig', newline='') as fp:
            rows = list(csv.DictReader(fp))
        self.assertEqual([r['规模'] for r in rows], ['100', '1000'])
        self.assertEqual([r['操作'] for r in rows], [tables.OPERATION['http.workflow']]*2)

    def test_pair(self):
        self.sample()
        with self.assertRaises(ValueError):
            tables.build(self.src,self.out)
        tables.build(self.src,self.out,True)
        rendered = (self.out/'http.md').read_text()
        self.assertEqual(rendered.count('`http.workflow`'),2)
        self.assertIn('| 100 | 100 |',rendered)
        self.assertIn('1×',rendered)
        self.assertIn('峰值 RSS',rendered)

    def test_capacity_is_not_a_speedup(self):
        self.sample('poll-large','100000')
        tables.build(self.src,self.out,True)
        text = (self.out/'observation.md').read_text()
        self.assertIn('— → 8',text)
        self.assertIn('`poll.stable` †',text)
        self.assertNotIn('×',text)

    def test_corrupt_or_incomplete_data(self):
        for name, action in [('coverage','missing'),('coverage','drop'),('coverage','duplicate'),
                             ('comparison','duplicate'),('comparison','throughput_speedup'),('comparison','p95_ms_speedup'),
                             ('comparison','planned_rounds_after'),('comparison','rounds_after'),
                             ('metrics','drop'),('metrics','duplicate'),('metrics','change'),('metrics','p95_ns'),
                             ('metrics','elapsed_ns_total')]:
            with self.subTest(mutated=name,action=action):
                self.sample()
                path = self.src/(name+'.csv')
                with path.open(encoding='utf-8-sig',newline='') as f:
                    data = list(csv.DictReader(f))
                if action=='missing':
                    data[0]['state']='missing'
                elif action=='change':
                    data[1]['alloc_B']='100'
                elif action=='drop':
                    data.pop()
                elif action=='duplicate':
                    data.append(data[0])
                else:
                    data[0][action]='999'
                report.csv_file(path,data)
                with self.assertRaises(ValueError):
                    tables.build(self.src,self.out,True)

    def test_reject_dropping_whole_size(self):
        self.sample(size='100,1000')
        for name in ('comparison','metrics'):
            path = self.src/(name+'.csv')
            with path.open(encoding='utf-8-sig',newline='') as f:
                rows = [r for r in csv.DictReader(f) if r['size']=='100']
            report.csv_file(path,rows)
        with self.assertRaises(ValueError):
            tables.build(self.src,self.out,True)

    def test_subset_marks_missing_rounds_and_does_not_compute_rates(self):
        for side,expected in [(None,'1/10 → 1/10'),('after','0/10 → 1/10')]:
            self.sample(rounds='1',side=side)
            tables.build(self.src,self.out,True)
            text = (self.out/'http.md').read_text()
            self.assertIn('‡ '+expected,text)
            self.assertNotIn('×',text)
            path = self.src/'comparison.csv'
            with path.open(encoding='utf-8-sig',newline='') as f:
                data = list(csv.DictReader(f))
            data[0]['throughput_speedup']='100'
            report.csv_file(path,data)
            with self.assertRaises(ValueError):
                tables.build(self.src,self.out,True)

    def test_only_seed_limit(self):
        plan = report.select_plan(SimpleNamespace(groups='restore',sizes='100000',rounds=None,side='after'))
        rows = [record(m,kind='AUDITLIMIT',case='jobs.restore',size=m[3],limit_bytes=256<<20,stage='seed')
                for m in plan.values()]
        report.extras(rows,self.src)
        report.csv_file(self.src/'coverage.csv',report.coverage(rows,plan))
        tables.build(self.src,self.out,True)
        text = (self.out/'README.md').read_text()
        self.assertIn('无计时样本',text)
        self.assertNotIn('×',text)

    def test_zero_time_browser_actions(self):
        plan = report.select_plan(SimpleNamespace(groups='ui',sizes='100',rounds=None,side=None))
        rows = []
        for m in plan.values():
            count = m[4]
            times = {a:[0]*(1 if a=='mount' else count) for a in report.ACTIONS}
            row = record(m,kind='AUDITBROWSER',failed=0,n=m[3],samples=count,ready_us=times,frame_us=times,
                         requests=dict(bootstrap=1,items=1,target=count,automatic=1),policy_options=0,policy_nodes=1,
                         browser_wall_ms=1,children_cpu_ns=1,children_max_rss=1)
            report.check_run([row],m)
            rows.append(row)
        metrics,comparison,_ = report.aggregate(rows)
        report.csv_file(self.src/'metrics.csv',metrics)
        report.csv_file(self.src/'comparison.csv',comparison)
        report.csv_file(self.src/'coverage.csv',report.coverage(rows,plan))
        tables.build(self.src,self.out,True)
        text = (self.out/'browser.md').read_text()
        self.assertIn('`ui.ready.mount` | 100 | 10 | 0 / 0 / 0',text)
        self.assertIn('`ui.ready.page` | 100 | 100 | 0 / 0 / 0',text)
        self.assertNotIn('×',text)

    def test_filter_table(self):
        self.sample()
        tables.build(self.src,self.out,True)
        with (self.out/'compare-zh.csv').open(encoding='utf-8-sig',newline='') as f:
            [r] = csv.DictReader(f)
        self.assertEqual(r['分类'],'本地控制台 HTTP')
        self.assertEqual((r['场景'],r['规模'],r['对照范围']),('http.workflow','100','完整配对'))
        self.assertEqual((r['P95 倍率'],r['吞吐倍率'],r['P99 取样本最大值']),('1','1','否'))
        self.assertIn('开工 进程峰值 RSS B',r)
        self.assertEqual((r['开工 样本数'],r['新版 样本数']),('100','100'))

    def test_filter_table_capacity(self):
        self.sample('poll-large','100000')
        tables.build(self.src,self.out,True)
        with (self.out/'compare-zh.csv').open(encoding='utf-8-sig',newline='') as f:
            rows = list(csv.DictReader(f))
        self.assertEqual(len(rows),2)
        for r in rows:
            self.assertEqual((r['对照范围'],r['P95 倍率'],r['吞吐倍率']),('仅容量','',''))
            self.assertEqual((r['开工 样本数'],r['新版 样本数'],r['P99 取样本最大值']),('','8','是'))

    def test_rounding(self):
        self.assertEqual(tables.both({},'bytes'),'—')
        self.assertEqual(tables.both(dict(n_before=0,n_after=1),'n'),'0 → 1')
        self.assertEqual(tables.both(dict(n_before='200',n_after='200'),'n'),'200')
        rounded = tables.both(dict(n_before='210.0001',n_after='210.0002'),'n')
        left,right = rounded.split(' → ')
        self.assertNotEqual(left,right)
        for value in ('0.999999','99.99999'):
            self.assertEqual(tables.ratio(dict(scope='paired',value=value),'value'),value+'×')
            self.assertEqual(tables.ratio(dict(scope='capacity_only',value=value),'value'),'—')


if __name__=='__main__':
    unittest.main()
