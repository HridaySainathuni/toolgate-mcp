"""Proportion statistics for benchmark cells.

Task success per setup x condition cell is a proportion. DESIGN.md
fixes the reporting rule now so it cannot be redefined later to fit
results: every proportion is reported with a Wilson score interval
(95 percent) and its n. Wilson is used instead of the normal
approximation because cells sit near 0 or 1 (clean runs mostly pass,
hard faults mostly fail) and n per cell is small (50 tasks), where
the normal interval can fall outside [0, 1] and undercover.
"""

from __future__ import annotations

import math
from dataclasses import dataclass

# Two-sided 95 percent standard-normal quantile. Spelled out instead
# of looked up so results are identical on every Python version.
Z_95 = 1.959963984540054


def wilson_interval(successes: int, n: int, z: float = Z_95) -> tuple[float, float]:
    """Wilson score interval for ``successes`` out of ``n`` trials.

    Returns ``(low, high)``, always inside [0, 1]. At the extremes
    the interval is one-sided in effect: 0/n gives low exactly 0.0
    and n/n gives high exactly 1.0, with the other bound set by z
    and n alone.
    """
    if n <= 0:
        raise ValueError(f"n must be positive, got {n}")
    if not 0 <= successes <= n:
        raise ValueError(f"successes must be in [0, {n}], got {successes}")
    if z <= 0:
        raise ValueError(f"z must be positive, got {z}")

    p = successes / n
    z2 = z * z
    denominator = 1.0 + z2 / n
    center = (p + z2 / (2 * n)) / denominator
    half = z * math.sqrt(p * (1.0 - p) / n + z2 / (4 * n * n)) / denominator
    low = max(0.0, center - half)
    high = min(1.0, center + half)
    # At the extremes the exact bound is 0 or 1; snap it so float
    # dust never reports 0.999... for a perfect cell.
    if successes == 0:
        low = 0.0
    if successes == n:
        high = 1.0
    return (low, high)


@dataclass(frozen=True)
class Proportion:
    """One reported cell: count, n, rate, and Wilson 95% interval."""

    successes: int
    n: int

    def __post_init__(self) -> None:
        # Reuse the interval validation so a Proportion can never
        # exist in a state wilson_interval would reject.
        wilson_interval(self.successes, self.n)

    @property
    def rate(self) -> float:
        return self.successes / self.n

    @property
    def wilson_low(self) -> float:
        return wilson_interval(self.successes, self.n)[0]

    @property
    def wilson_high(self) -> float:
        return wilson_interval(self.successes, self.n)[1]

    def to_dict(self) -> dict:
        low, high = wilson_interval(self.successes, self.n)
        return {
            "successes": self.successes,
            "n": self.n,
            "rate": self.rate,
            "wilson_95_low": low,
            "wilson_95_high": high,
        }
