"""Exact-value tests for the Wilson interval.

Expected bounds are fixed constants, computed from the Wilson
formula independently of this package and cross-checked against
published values (5/10 at 95 percent is [0.2366, 0.7634]). A change
to the formula, the z value, or the clamping must break these tests
loudly, because every benchmark number will carry this interval.
"""

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from harness.stats import Proportion, wilson_interval  # noqa: E402

# (successes, n, expected_low, expected_high)
EXACT_CASES = [
    (0, 10, 0.0, 0.277532799863),
    (10, 10, 0.722467200137, 1.0),
    (5, 10, 0.236593090513, 0.763406909487),
    (25, 50, 0.366445143168, 0.633554856832),
    (40, 50, 0.669628940678, 0.887562499842),
    (3, 7, 0.158219855251, 0.749541635472),
    (1, 1, 0.206549314377, 1.0),
    (0, 1, 0.0, 0.793450685623),
    (95, 100, 0.888249530768, 0.978456320846),
]


class WilsonIntervalTest(unittest.TestCase):
    def test_exact_values(self):
        for successes, n, low, high in EXACT_CASES:
            with self.subTest(successes=successes, n=n):
                got_low, got_high = wilson_interval(successes, n)
                self.assertAlmostEqual(got_low, low, places=12)
                self.assertAlmostEqual(got_high, high, places=12)

    def test_symmetry(self):
        # k/n and (n-k)/n mirror around 0.5.
        for successes, n in [(3, 10), (7, 50), (1, 7), (49, 50)]:
            low, high = wilson_interval(successes, n)
            mirror_low, mirror_high = wilson_interval(n - successes, n)
            self.assertAlmostEqual(low, 1.0 - mirror_high, places=15)
            self.assertAlmostEqual(high, 1.0 - mirror_low, places=15)

    def test_interval_shrinks_with_n_at_same_rate(self):
        widths = []
        for n in (10, 50, 250, 1250):
            low, high = wilson_interval(n // 2, n)
            widths.append(high - low)
        self.assertEqual(widths, sorted(widths, reverse=True))

    def test_bounds_stay_in_unit_interval(self):
        for n in (1, 2, 3, 50):
            for successes in range(n + 1):
                low, high = wilson_interval(successes, n)
                self.assertGreaterEqual(low, 0.0)
                self.assertLessEqual(high, 1.0)
                self.assertLessEqual(low, high)

    def test_rejects_invalid_inputs(self):
        for successes, n in [(0, 0), (1, 0), (-1, 10), (11, 10), (5, -10)]:
            with self.subTest(successes=successes, n=n):
                with self.assertRaises(ValueError):
                    wilson_interval(successes, n)
        with self.assertRaises(ValueError):
            wilson_interval(5, 10, z=0.0)


class ProportionTest(unittest.TestCase):
    def test_to_dict_exact(self):
        cell = Proportion(successes=40, n=50).to_dict()
        self.assertEqual(cell["successes"], 40)
        self.assertEqual(cell["n"], 50)
        self.assertEqual(cell["rate"], 0.8)
        self.assertAlmostEqual(cell["wilson_95_low"], 0.669628940678, places=12)
        self.assertAlmostEqual(cell["wilson_95_high"], 0.887562499842, places=12)

    def test_rejects_invalid_counts(self):
        with self.assertRaises(ValueError):
            Proportion(successes=3, n=2)
        with self.assertRaises(ValueError):
            Proportion(successes=0, n=0)


if __name__ == "__main__":
    unittest.main()
