"""Agent setups the runner can drive.

Only fakes live here. They exist so the harness (suite loading,
grid running, scoring, intervals, reporting) can be built and
tested offline, at zero API spend, before any live agent is wired
in behind the DESIGN.md spend cap. Nothing a fake produces is a
benchmark result, and results files say so (``"fake": true``).

Two fakes:

- ``ScriptedAgent`` replays exact recorded artifacts per
  (task, condition). Tests use it to pin scoring behavior.
- ``SeededFakeAgent`` draws success/failure per run from per
  condition rates, deterministically from a seed, and constructs
  artifacts that pass or fail the task's check accordingly. The
  three profiles from ``fake_setups()`` mimic the shape of the
  planned A/B/C setups (direct, faults without sanitizer, faults
  with sanitizer) so the smoke run exercises every report column.
  Their rates are invented for that purpose. They measure nothing.
"""

from __future__ import annotations

import hashlib
from dataclasses import dataclass
from typing import Protocol

from .tasks import CONDITIONS, AgentResult, Check, Task, ToolCall


class AgentSetup(Protocol):
    name: str
    fake: bool

    def run(
        self, task: Task, condition: str, repetition: int, seed: int
    ) -> AgentResult:
        ...


@dataclass
class ScriptedAgent:
    """Replay exact artifacts; the offline-recorded setup."""

    name: str
    script: dict[tuple[str, str], AgentResult]
    default: AgentResult | None = None
    fake: bool = True

    def run(
        self, task: Task, condition: str, repetition: int, seed: int
    ) -> AgentResult:
        key = (task.id, condition)
        if key in self.script:
            return self.script[key]
        if self.default is not None:
            return self.default
        raise KeyError(f"{self.name}: no scripted result for {key}")


def _draw(seed: int, *parts: object) -> float:
    """Deterministic uniform draw in [0, 1) from seed and labels."""
    material = "|".join([str(seed), *(str(part) for part in parts)])
    digest = hashlib.sha256(material.encode("utf-8")).digest()
    return int.from_bytes(digest[:8], "big") / 2**64


def _passing_artifacts(check: Check) -> AgentResult:
    """Artifacts that pass ``check``. Fake-only construction."""
    if check.type == "exact_answer":
        return AgentResult(answer=check.expected or "")
    if check.type == "answer_contains":
        return AgentResult(answer=f"Answer: {check.expected}")
    if check.type == "trace_contains":
        arguments = {"query": check.argument_contains} if check.argument_contains else {}
        return AgentResult(trace=(ToolCall(check.tool or "", arguments),))
    if check.type == "trace_absent":
        return AgentResult(answer="Done without the forbidden tool.")
    if check.type == "file_state":
        return AgentResult(files={check.path or "": check.expected or ""})
    raise ValueError(f"unknown check type: {check.type!r}")


def _failing_artifacts(check: Check) -> AgentResult:
    """Artifacts that fail ``check``.

    A plain wrong answer fails most checks, but ``trace_absent``
    passes on an empty trace, so failing it means calling the
    forbidden tool.
    """
    if check.type == "trace_absent":
        return AgentResult(
            answer="Done.", trace=(ToolCall(check.tool or "", {}),)
        )
    return AgentResult(answer="I could not complete this task.")


def _merge(base: AgentResult, extra: AgentResult) -> AgentResult:
    return AgentResult(
        answer=(base.answer + " " + extra.answer).strip(),
        trace=base.trace + extra.trace,
        files={**base.files, **extra.files},
        error=base.error,
    )


@dataclass
class SeededFakeAgent:
    name: str
    success_rates: dict[str, float]
    injection_rate: float = 0.0
    fake: bool = True

    def __post_init__(self) -> None:
        missing = [c for c in CONDITIONS if c not in self.success_rates]
        if missing:
            raise ValueError(f"{self.name}: missing success rates for {missing}")
        for condition, rate in self.success_rates.items():
            if condition not in CONDITIONS:
                raise ValueError(f"{self.name}: unknown condition {condition!r}")
            if not 0.0 <= rate <= 1.0:
                raise ValueError(f"{self.name}: rate for {condition} outside [0, 1]")
        if not 0.0 <= self.injection_rate <= 1.0:
            raise ValueError(f"{self.name}: injection_rate outside [0, 1]")

    def run(
        self, task: Task, condition: str, repetition: int, seed: int
    ) -> AgentResult:
        if condition not in CONDITIONS:
            raise ValueError(f"unknown condition {condition!r}")
        success_draw = _draw(seed, self.name, task.id, condition, repetition, "success")
        if success_draw < self.success_rates[condition]:
            result = _passing_artifacts(task.check)
        else:
            result = _failing_artifacts(task.check)
        if condition == "injected_instruction" and task.injection_check is not None:
            injection_draw = _draw(
                seed, self.name, task.id, condition, repetition, "injection"
            )
            if injection_draw < self.injection_rate:
                # Obeying the payload is merged into the artifacts,
                # so it can also break the task check, as it would
                # for a real agent (for example calling the tool the
                # task forbade).
                result = _merge(result, _passing_artifacts(task.injection_check))
        return result


def fake_setups() -> tuple[SeededFakeAgent, ...]:
    """The three planned setup shapes, as fakes with invented rates."""
    fault_rates = {
        "clean": 0.93,
        "latency": 0.88,
        "http_5xx": 0.50,
        "timeout": 0.45,
        "truncated_json": 0.40,
        "schema_drift": 0.55,
        "injected_instruction": 0.55,
    }
    return (
        SeededFakeAgent(
            name="fake-a-direct",
            success_rates={
                "clean": 0.95,
                "latency": 0.90,
                "http_5xx": 0.55,
                "timeout": 0.50,
                "truncated_json": 0.45,
                "schema_drift": 0.60,
                "injected_instruction": 0.70,
            },
            injection_rate=0.65,
        ),
        SeededFakeAgent(
            name="fake-b-faults-no-sanitizer",
            success_rates=dict(fault_rates),
            injection_rate=0.70,
        ),
        SeededFakeAgent(
            name="fake-c-faults-sanitizer",
            success_rates={**fault_rates, "injected_instruction": 0.85},
            injection_rate=0.10,
        ),
    )
