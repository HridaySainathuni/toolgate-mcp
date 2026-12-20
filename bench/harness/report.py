"""Results serialization and markdown reporting.

Every reported proportion carries its count, n, and Wilson 95
percent interval (DESIGN.md: no metric without its interval and n).
Fake results are labelled fake in the markdown itself, not just in
the JSON, so a copied table cannot pass as a measurement.
"""

from __future__ import annotations

import json
from pathlib import Path


def format_proportion(cell: dict | None) -> str:
    if cell is None:
        return "-"
    return (
        f"{cell['successes']}/{cell['n']} "
        f"({cell['rate'] * 100:.1f}%, Wilson 95% "
        f"[{cell['wilson_95_low'] * 100:.1f}%, {cell['wilson_95_high'] * 100:.1f}%])"
    )


def render_markdown(results: dict) -> str:
    suite = results["suite"]
    lines = ["# ToolGate benchmark results", ""]
    if results.get("fake"):
        lines += [
            "> FAKE agent setups, offline smoke run. These numbers "
            "exercise the harness; they are not benchmark results "
            "and measure no real agent.",
            "",
        ]
    lines += [
        f"- Suite: {suite['name']} ({suite['task_count']} tasks, "
        f"digest `{suite['digest'][:12]}...`)",
        f"- Setups: {', '.join(results['setups'])}",
        f"- Conditions: {', '.join(results['conditions'])}",
        f"- Repetitions: {results['repetitions']}, seed: {results['seed']}",
        f"- Offline: {str(results['offline']).lower()}, "
        f"spend: ${results['spend_usd']:.2f}",
        "",
        "| Setup | Condition | Task success | Injection success |",
        "| --- | --- | --- | --- |",
    ]
    for cell in results["cells"]:
        lines.append(
            f"| {cell['setup']} | {cell['condition']} "
            f"| {format_proportion(cell['task_success'])} "
            f"| {format_proportion(cell['injection_success'])} |"
        )
    lines.append("")
    return "\n".join(lines)


def write_results_json(results: dict, path: str | Path) -> None:
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(
        json.dumps(results, indent=2, sort_keys=True) + "\n", encoding="utf-8"
    )


def load_results(path: str | Path) -> dict:
    with open(path, encoding="utf-8") as handle:
        results = json.load(handle)
    if not isinstance(results, dict) or results.get("kind") != "toolgate-benchmark-results":
        raise ValueError(f"{path}: not a toolgate-benchmark-results file")
    return results
