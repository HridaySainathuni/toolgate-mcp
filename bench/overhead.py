#!/usr/bin/env python3
"""Proxy overhead benchmark: raw JSON out.

Runs the in-process Go benchmarks for one tools/call round trip
through the proxy (fault stage off, then on with a 0 ms latency
fault) and writes every sample plus medians as JSON.

This measures in-process forwarding cost over pipes. It is not
the DESIGN.md target (p99 under 3 ms at 1,000 requests/second
against a fixture server); that needs the HTTP transport and a
load generator, and stays labelled a target until then.

Usage:
    python3 bench/overhead.py --go ~/workspace/tools/go127/bin/go \
        --out bench/results/2026-12-25-proxy-overhead.json
"""

import argparse
import datetime
import json
import platform
import re
import statistics
import subprocess
import sys
from pathlib import Path

BENCH_RE = re.compile(
    r"^(Benchmark\w+)-\d+\s+(\d+)\s+([\d.]+) ns/op"
    r"(?:\s+(\d+) B/op\s+(\d+) allocs/op)?"
)


def parse_bench_output(text):
    """Return {benchmark_name: [sample, ...]} from `go test -bench` output."""
    samples = {}
    for line in text.splitlines():
        m = BENCH_RE.match(line.strip())
        if not m:
            continue
        name, iterations, ns_per_op, bytes_per_op, allocs_per_op = m.groups()
        sample = {
            "iterations": int(iterations),
            "ns_per_op": float(ns_per_op),
        }
        if bytes_per_op is not None:
            sample["bytes_per_op"] = int(bytes_per_op)
            sample["allocs_per_op"] = int(allocs_per_op)
        samples.setdefault(name, []).append(sample)
    return samples


def summarize(samples):
    return {
        name: {
            "samples": rows,
            "median_ns_per_op": statistics.median(r["ns_per_op"] for r in rows),
        }
        for name, rows in sorted(samples.items())
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--go", default="go", help="go binary (default: go on PATH)")
    parser.add_argument("--count", type=int, default=3)
    parser.add_argument("--benchtime", default="2000x")
    parser.add_argument("--out", required=True, help="raw JSON results path")
    args = parser.parse_args()

    repo = Path(__file__).resolve().parent.parent
    cmd = [
        args.go, "test", "-run", "^$",
        "-bench", "BenchmarkProxyForward",
        "-benchmem",
        "-benchtime", args.benchtime,
        "-count", str(args.count),
        "./internal/proxy/",
    ]
    proc = subprocess.run(cmd, cwd=repo, capture_output=True, text=True)
    if proc.returncode != 0:
        sys.stderr.write(proc.stdout + proc.stderr)
        return proc.returncode
    samples = parse_bench_output(proc.stdout)
    if not samples:
        sys.stderr.write("no benchmark samples in output:\n" + proc.stdout)
        return 1

    go_version = subprocess.run(
        [args.go, "version"], capture_output=True, text=True
    ).stdout.strip()
    git_rev = subprocess.run(
        ["git", "rev-parse", "HEAD"], cwd=repo, capture_output=True, text=True
    ).stdout.strip()

    result = {
        "benchmark": "proxy_overhead_in_process_round_trip",
        "note": (
            "In-process pipe round trip, 1 KiB argument. Not the "
            "DESIGN.md p99-at-1000-rps target."
        ),
        "date": datetime.date.today().isoformat(),
        "go_version": go_version,
        "platform": platform.platform(),
        "git_rev": git_rev,
        "command": " ".join(cmd),
        "results": summarize(samples),
        "raw_output": proc.stdout,
    }
    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text(json.dumps(result, indent=2) + "\n")
    for name, summary in result["results"].items():
        print(f"{name}: median {summary['median_ns_per_op']:.0f} ns/op "
              f"over {len(summary['samples'])} samples")
    print(f"raw JSON: {out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
