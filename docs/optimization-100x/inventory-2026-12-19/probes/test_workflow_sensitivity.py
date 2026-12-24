import unittest
from fractions import Fraction

import workflow_sensitivity as sensitivity


def sample():
    return [dict(group='flow', case='http.workflow', size=100, round=t, variant=side,
                 ns=[latency]*10, elapsed_ns=latency*10)
            for t in range(1, 11)
            for side, latency in [('before', 6 if t % 2 else 4), ('after', 2)]]


class Sensitivity(unittest.TestCase):
    def test_equal_weight_per_sample(self):
        speed, tail = sensitivity.by_order(sample(), 100)
        self.assertEqual(speed, ('2.500000', 3, 2, Fraction(22, 9), Fraction(23, 9)))
        self.assertEqual(tail, ('3.000000', 3, 2, 3, 3))

    def test_cluster_not_individual_exclusion(self):
        rows = sample()
        rows[1].update(ns=[1]*4 + [9]*6, elapsed_ns=58)
        speed, tail = sensitivity.by_order(rows, 100)
        self.assertEqual(tail[1:], (Fraction(2, 3), 2, Fraction(2, 3), 3))
        self.assertEqual(speed[-1], Fraction(22, 9))
        self.assertEqual(sensitivity.display(tail[1]), '0.666666')

    def test_does_not_accept_incomplete_or_duplicate_pairs(self):
        rows = sample()
        for bad in (rows[:-1], rows + rows[:1], rows[:-1] + rows[:1]):
            with self.assertRaises(ValueError):
                sensitivity.by_order(bad, 100)

    def test_rank_uses_ceiling(self):
        rows = sample()
        rows[1]['ns'] = [2]*5 + [9]*5
        self.assertEqual(sensitivity.ratios(rows)[1], 3)
        self.assertEqual(sensitivity.ratios(rows[:-2])[1], Fraction(2, 3))

    def test_goal_budget_and_timing_are_distinct(self):
        g = sensitivity.acceptance.workflow(sample(), 100)
        avg, tail = list(sensitivity.remaining(g))
        self.assertEqual(avg, (Fraction(2, 10**6), Fraction(5, 10**8), Fraction(195, 2)))
        self.assertEqual(tail, (Fraction(2, 10**6), Fraction(6, 10**8), Fraction(97)))
        g['before']['elapsed_ns'] = 100 * g['after']['elapsed_ns']
        g['before']['p95_ns'] = 101 * g['after']['p95_ns']
        self.assertEqual([v[-1] for v in sensitivity.remaining(g)], [0, 0])
        g['after']['samples'] -= 1
        with self.assertRaises(ValueError):
            list(sensitivity.remaining(g))
