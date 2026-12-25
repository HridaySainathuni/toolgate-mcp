import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from overhead import parse_bench_output, summarize

SAMPLE = """goos: linux
goarch: amd64
BenchmarkProxyForward-4              2000       12345 ns/op        4096 B/op         42 allocs/op
BenchmarkProxyForward-4              2000       11000 ns/op        4096 B/op         42 allocs/op
BenchmarkProxyForwardFaultStage-4    2000       13000 ns/op        4608 B/op         48 allocs/op
PASS
"""


class TestParseBenchOutput(unittest.TestCase):
    def test_parses_samples_and_medians(self):
        samples = parse_bench_output(SAMPLE)
        self.assertEqual(len(samples["BenchmarkProxyForward"]), 2)
        self.assertEqual(samples["BenchmarkProxyForward"][0]["iterations"], 2000)
        self.assertEqual(samples["BenchmarkProxyForward"][0]["bytes_per_op"], 4096)
        summary = summarize(samples)
        self.assertEqual(
            summary["BenchmarkProxyForward"]["median_ns_per_op"], 11672.5
        )
        self.assertEqual(
            summary["BenchmarkProxyForwardFaultStage"]["median_ns_per_op"], 13000.0
        )

    def test_no_samples(self):
        self.assertEqual(parse_bench_output("PASS\n"), {})


if __name__ == "__main__":
    unittest.main()
