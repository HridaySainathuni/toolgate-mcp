#!/usr/bin/env python3
"""Re-score a recorded results file and render its markdown table.

Recomputes every cell from the recorded runs and refuses to render
if the stored cells disagree, so a hand-edited summary cannot pass
as scored output. Runs offline against the recording; zero spend.

Example:
    python3 bench/score.py bench/results/2026-12-19-fake-harness-smoke.json
"""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from harness.report import load_results, render_markdown  # noqa: E402
from harness.runner import aggregate_cells  # noqa: E402


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", help="results JSON from run_benchmark.py")
    parser.add_argument("--out-md", help="write markdown here instead of stdout")
    args = parser.parse_args(argv)

    results = load_results(args.results)
    recomputed = aggregate_cells(results["runs"])
    if recomputed != results["cells"]:
        print(
            f"error: stored cells in {args.results} do not match "
            "cells recomputed from its runs",
            file=sys.stderr,
        )
        return 1
    markdown = render_markdown(results)
    if args.out_md:
        Path(args.out_md).parent.mkdir(parents=True, exist_ok=True)
        Path(args.out_md).write_text(markdown, encoding="utf-8")
        print(f"wrote {args.out_md}")
    else:
        print(markdown, end="")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
