#!/usr/bin/env python3
"""Run the benchmark grid and write results JSON plus a markdown table.

Only fake agent setups exist so far, so this runs fully offline at
zero API spend and labels its output fake. Live setups land behind
the DESIGN.md spend cap; until then there is deliberately no flag
that can spend money.

Example (the committed smoke run):
    python3 bench/run_benchmark.py --seed 42 --repetitions 3 \
        --out-json bench/results/2026-12-19-fake-harness-smoke.json \
        --out-md bench/results/2026-12-19-fake-harness-smoke.md
"""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from harness.agents import fake_setups  # noqa: E402
from harness.report import render_markdown, write_results_json  # noqa: E402
from harness.runner import run_grid  # noqa: E402
from harness.tasks import CONDITIONS, load_suite  # noqa: E402

DEFAULT_SUITE = Path(__file__).resolve().parent / "tasks" / "sample_suite.json"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--suite", default=str(DEFAULT_SUITE),
                        help="task suite JSON (default: sample suite)")
    parser.add_argument("--seed", type=int, default=42)
    parser.add_argument("--repetitions", type=int, default=1)
    parser.add_argument("--conditions", default=",".join(CONDITIONS),
                        help="comma-separated subset of: " + ",".join(CONDITIONS))
    parser.add_argument("--out-json", help="write raw results JSON here")
    parser.add_argument("--out-md", help="write markdown table here")
    args = parser.parse_args(argv)

    suite = load_suite(args.suite)
    conditions = tuple(c.strip() for c in args.conditions.split(",") if c.strip())
    results = run_grid(
        suite,
        list(fake_setups()),
        conditions=conditions,
        repetitions=args.repetitions,
        seed=args.seed,
    )
    markdown = render_markdown(results)
    if args.out_json:
        write_results_json(results, args.out_json)
        print(f"wrote {args.out_json} ({len(results['runs'])} runs, fake, $0.00)")
    if args.out_md:
        Path(args.out_md).parent.mkdir(parents=True, exist_ok=True)
        Path(args.out_md).write_text(markdown, encoding="utf-8")
        print(f"wrote {args.out_md}")
    if not args.out_json and not args.out_md:
        print(markdown, end="")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
