import unittest
import acceptance


class Acceptance(unittest.TestCase):
    def test_core_scope(self):
        import gzip
        import hashlib
        import json
        from pathlib import Path
        from tempfile import TemporaryDirectory
        from test_report import record

        tasks = [task for task in acceptance.report.PLAN.values() if task[0] == 'flow']
        rows = [dict(record(task, 'http.workflow'), start=i+1) for i, task in enumerate(tasks)]
        with TemporaryDirectory() as temp:
            folder = Path(temp)

            def write(records):
                content = ''.join(json.dumps(r)+'\n' for r in records).encode()
                (folder/'raw.jsonl.gz').write_bytes(gzip.compress(content))
                (folder/'raw.jsonl.sha256').write_text(hashlib.sha256(content).hexdigest() + '  raw.jsonl\n')

            write(rows)
            checks, saved = acceptance.load(folder, core_only=True)
            self.assertEqual(saved, rows)
            self.assertEqual(checks['scope'], 'workflow_only')
            self.assertEqual(checks['ordered_pairs'], 40)
            self.assertFalse(checks['all_four_pass'])
            with self.assertRaises(ValueError):
                acceptance.verify(folder)
            for invalid in (rows[:-1], rows + rows[:1], [*rows[:-1], dict(rows[-1], start=1)]):
                write(invalid)
                with self.assertRaises(ValueError):
                    acceptance.load(folder, core_only=True)
            extra = next(m for m in acceptance.report.PLAN.values() if m[0] == 'beyond')
            write(rows+[record(extra, 'http.workflow')])
            with self.assertRaisesRegex(ValueError, 'outside the workflow'):
                acceptance.load(folder, core_only=True)

    def test_exact_cutoff(self):
        rows = [dict(group='flow', size=100, case='http.workflow', variant=v, round=t,
                     ns=[a] * 10, elapsed_ns=10 * a)
                for t in range(1, 11) for v, a in [('before', 100_000_000), ('after', 1_000_000)]]
        self.assertTrue(acceptance.workflow(rows, 100)['both_pass'])
        rows[0]['ns'][0] -= 1
        rows[0]['elapsed_ns'] -= 1
        result = acceptance.workflow(rows, 100)
        self.assertFalse(result['both_pass'])
        self.assertEqual(result['throughput_ratio'], '99.999999')
        self.assertEqual(result['pairs_at_least_100x_throughput'], 9)
        self.assertTrue(result['p95_pass'])
        rows[1]['ns'] = [2_000_000]*6 + [1]*4
        rows[1]['elapsed_ns'] = sum(rows[1]['ns'])
        self.assertFalse(acceptance.workflow(rows, 100)['p95_pass'])
        with self.assertRaises(ValueError):
            acceptance.workflow(rows[1:], 100)
        with self.assertRaises(ValueError):
            acceptance.workflow(rows + rows[:1], 100)

    def test_adjacent_processes(self):
        runs = [dict(group="flow",size=n,round=1,variant=v,start=i,elapsed_ns=1_000_000_000)
                for i,(n,v) in enumerate([(100,"before"),(100,"after"),(1000,"before"),(1000,"after")])]
        single = dict(group="poll-large",size=100000,round=1,variant="after",start=4)
        result = acceptance.check_sequence([single, *runs, dict(runs[0], kind='AUDITHTTP', elapsed_ns=0)])
        self.assertEqual(result, dict(processes=5, timed_processes=4, measured_lower_bound_ns=4_000_000_000))
        with self.assertRaisesRegex(ValueError,"interleaved"):
            acceptance.check_sequence([runs[0],dict(runs[1],start=4),*runs[2:]])
        with self.assertRaisesRegex(ValueError,"interleaved"):
            acceptance.check_sequence([dict(single,start=1),runs[0],dict(runs[1],start=2)])
        with self.assertRaisesRegex(ValueError,"overlapping"):
            acceptance.check_sequence([*runs,dict(runs[0],elapsed_ns=1_100_000_000)])
        with self.assertRaisesRegex(ValueError,"unfinished"):
            acceptance.check_sequence(runs[:-1])

    def test_cross_series_and_outer_loops(self):
        def pair(t):
            return [dict(group='api', size=100, round=1, variant=v, start=t+i, elapsed_ns=600_000_000)
                    for i, v in ((0, 'before'), (1, 'after'))]
        first, second = pair(0), pair(2)
        extra = dict(first[1], elapsed_ns=400_000_000)
        self.assertEqual(acceptance.check_sequence([*first, extra], second)['processes'], 4)
        with self.assertRaisesRegex(ValueError, 'overlapping'):
            acceptance.check_sequence([*first, dict(extra, elapsed_ns=400_000_001)], second)
        with self.assertRaisesRegex(ValueError, 'overlapping'):
            acceptance.check_sequence([*first, dict(extra, elapsed_ns=0, kind='AUDITBROWSER',
                                                       values={'browser_wall_ms':401})], second)
        with self.assertRaisesRegex(ValueError, 'inconsistent process start'):
            acceptance.check_sequence([*first, dict(extra, start=5)])
        with self.assertRaisesRegex(ValueError, 'interleaved'):
            acceptance.check_sequence([first[0], dict(first[1], start=3)], pair(1))

    def test_source_and_order(self):
        rows = [dict(test='HTTP', group='flow', size=100, round=i//2 + 1, state='recorded',
                     binary_sha256=side, variant=side, start_unix_s=i)
                for i, side in enumerate(['before', 'after', 'after', 'before'])]
        self.assertEqual(acceptance.check_processes(rows)['ordered_pairs'], 2)
        for field, value in [('state', 'missing'), ('binary_sha256', 'mixed'), ('start_unix_s', 1),
                             ('start_unix_s', 2)]:
            with self.assertRaises(ValueError):
                acceptance.check_processes(rows[:3] + [dict(rows[3], **{field: value})])
        with self.assertRaises(ValueError):
            acceptance.check_processes(rows[:3])
        with self.assertRaises(ValueError):
            acceptance.check_processes([dict(rows[0], group='poll-large')])
