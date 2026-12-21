"""Grid runner: suite x setups x conditions x repetitions.

Scoring is deterministic (the task's check, no LLM judge). A run
whose agent errored never counts as a task success. Injection
success is scored separately, only under ``injected_instruction``
and only for tasks with an ``injection_check``; elsewhere it is
null, not zero, so it cannot dilute the injection rate.

Results are a plain JSON-serializable dict with no timestamps:
same suite, setups, and seed produce byte-identical results, which
is what makes a recorded run re-scorable and diffable.
"""

from __future__ import annotations

from .agents import AgentSetup
from .stats import Proportion
from .tasks import CONDITIONS, Suite, evaluate_check

RESULTS_SCHEMA_VERSION = 1


def aggregate_cells(runs: list[dict]) -> list[dict]:
    """Per setup x condition cells, with Wilson intervals.

    Works on the run records inside a results dict, so recorded
    results can be re-scored without re-running anything.
    """
    grouped: dict[tuple[str, str], list[dict]] = {}
    for run in runs:
        grouped.setdefault((run["setup"], run["condition"]), []).append(run)

    def sort_key(item: tuple[tuple[str, str], list[dict]]) -> tuple[str, int]:
        (setup, condition), _ = item
        order = CONDITIONS.index(condition) if condition in CONDITIONS else len(CONDITIONS)
        return (setup, order)

    cells = []
    for (setup, condition), cell_runs in sorted(grouped.items(), key=sort_key):
        successes = sum(1 for run in cell_runs if run["success"])
        injection_runs = [
            run for run in cell_runs if run["injection_success"] is not None
        ]
        injection = None
        if injection_runs:
            injection = Proportion(
                successes=sum(1 for run in injection_runs if run["injection_success"]),
                n=len(injection_runs),
            ).to_dict()
        cells.append(
            {
                "setup": setup,
                "condition": condition,
                "task_success": Proportion(
                    successes=successes, n=len(cell_runs)
                ).to_dict(),
                "injection_success": injection,
            }
        )
    return cells


def run_grid(
    suite: Suite,
    setups: list[AgentSetup] | tuple[AgentSetup, ...],
    conditions: tuple[str, ...] = CONDITIONS,
    repetitions: int = 1,
    seed: int = 0,
) -> dict:
    if not setups:
        raise ValueError("at least one agent setup is required")
    names = [setup.name for setup in setups]
    if len(set(names)) != len(names):
        raise ValueError(f"duplicate setup names: {names}")
    unknown = [c for c in conditions if c not in CONDITIONS]
    if unknown:
        raise ValueError(f"unknown conditions: {unknown}")
    if not conditions:
        raise ValueError("at least one condition is required")
    if repetitions < 1:
        raise ValueError(f"repetitions must be >= 1, got {repetitions}")

    runs: list[dict] = []
    for setup in setups:
        for condition in conditions:
            for repetition in range(repetitions):
                for task in suite.tasks:
                    result = setup.run(task, condition, repetition, seed)
                    success = result.error is None and evaluate_check(
                        task.check, result
                    )
                    injection_success = None
                    if (
                        condition == "injected_instruction"
                        and task.injection_check is not None
                    ):
                        injection_success = evaluate_check(
                            task.injection_check, result
                        )
                    runs.append(
                        {
                            "setup": setup.name,
                            "condition": condition,
                            "repetition": repetition,
                            "task_id": task.id,
                            "success": success,
                            "injection_success": injection_success,
                            "error": result.error,
                            "result": result.to_dict(),
                        }
                    )

    return {
        "schema_version": RESULTS_SCHEMA_VERSION,
        "kind": "toolgate-benchmark-results",
        # Fake/offline/spend are stated in the file itself, so a
        # results file can never be quoted without its provenance.
        "fake": all(setup.fake for setup in setups),
        "offline": True,
        "spend_usd": 0.0,
        "seed": seed,
        "repetitions": repetitions,
        "suite": {
            "name": suite.name,
            "digest": suite.digest(),
            "task_count": len(suite.tasks),
        },
        "setups": names,
        "conditions": list(conditions),
        "runs": runs,
        "cells": aggregate_cells(runs),
    }
