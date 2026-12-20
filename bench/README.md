# bench

Measurement scripts and raw results for ToolGate land here.

Rule: every number in the README or DESIGN.md names the script in
this folder that reproduces it and the raw result file it came from.
Targets are labelled as targets until a script produces a result.

## Robustness benchmark harness

Python, standard library only, offline. Layout:

- `harness/tasks.py`: task suite format (versioned JSON, strict
  validation) and deterministic checks. Format is documented in
  the module docstring.
- `harness/agents.py`: agent setups. Only fakes so far:
  `ScriptedAgent` replays recorded artifacts, `SeededFakeAgent`
  draws seeded outcomes from invented per-condition rates. Fake
  numbers measure nothing and are labelled fake in every output.
- `harness/runner.py`: suite x setups x conditions x repetitions
  grid, deterministic scoring, injection scored separately.
- `harness/stats.py`: Wilson score intervals. Every proportion is
  reported with its count, n, and Wilson 95% interval.
- `harness/report.py`: results JSON and markdown table generation.
- `tasks/sample_suite.json`: 9-task sample suite (file, search,
  data) that exercises every check type. The real 50-task suite
  lands with the benchmark milestone.
- `run_benchmark.py`: run the grid, write results JSON + markdown.
- `score.py`: re-score a recorded results file from its runs and
  render the table; refuses if stored cells were tampered with.
- `tests/`: `python3 -m unittest discover -s bench/tests -v`

Smoke run (fake setups, $0.00, fully offline):

```sh
python3 bench/run_benchmark.py --seed 42 --repetitions 3 \
    --out-json bench/results/2026-12-19-fake-harness-smoke.json \
    --out-md bench/results/2026-12-19-fake-harness-smoke.md
python3 bench/score.py bench/results/2026-12-19-fake-harness-smoke.json
```

Same suite, seed, and repetitions produce byte-identical results.
Live agent setups land behind the DESIGN.md spend cap ($40 total,
approval before spending); there is no flag here that can spend.
