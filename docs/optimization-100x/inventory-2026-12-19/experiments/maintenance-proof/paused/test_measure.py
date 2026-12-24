"""Exercise validation using synthetic counters only."""
import json
from pathlib import Path
import tempfile
import unittest

import measure


def records():
    for index, (turn, stage) in enumerate(measure.schedule()):
        rows = []
        for target in measure.TARGETS:
            for task in measure.TASKS:
                calls = 1000 if stage == 'stage47' and task == 'paused' else 0
                rows.append(dict(target=target, task=task, connections=calls, wall=1100, ns=[1] * 1000,
                                 alloc=0, allocs=0, gc=0, user=1, system=1))
        yield dict(stage=stage, turn=turn, sha256=str(measure.STAGES.index(stage))*64,
                   start_ns=index * 20000, end_ns=index * 20000 + 19000, rows=rows)


class TestTicks(unittest.TestCase):
    def render(self, runs):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)/'ticks.jsonl'
            path.write_text(''.join(json.dumps(r)+'\n' for r in runs))
            return measure.verify(path)

    def test_table(self):
        result = self.render(records())
        self.assertEqual(len(result.splitlines()), 18)
        self.assertIn('暂停且到期 | cpa | 47 | 6,000 |', result)

    def test_pair_boundaries(self):
        runs = list(records())
        for changes in [dict(start_ns=0), dict(sha256='f'*64), dict(stage='stage47'), dict(turn=6)]:
            with self.assertRaises(ValueError):
                self.render(runs[:1]+[dict(runs[1], **changes)]+runs[2:])
        with self.assertRaises(ValueError):
            self.render(runs[1:])

    def test_counts(self):
        for changes in [dict(target='sub2api'), dict(connections=0), dict(ns=[2] * 1000),
                        dict(ns=[1] * 999), dict(alloc=-1), dict(task='disabled')]:
            runs = list(records())
            runs[0]['rows'][0].update(changes)
            with self.assertRaises(ValueError):
                self.render(runs)
