# Decisions

A log of design decisions for ToolGate. Newest first.

## 2026-12-09: Go proxy, Python benchmark harness

- Choice: the proxy is Go; the benchmark harness is Python.
- Why: the proxy needs low overhead and sits in the request path.
  The harness drives agent setups that live in Python. Scoring
  reuses the Wilson-interval approach from JudgeCheck.
- Tradeoff accepted: two languages in one repo, with the boundary
  kept at the process level (proxy binary, harness scripts).

## 2026-12-09: Record/replay before live benchmark runs

- Choice: benchmark sessions are recorded and replayed by default.
- Why: reproducible results and no repeat API spend. Live runs are
  capped at $40 total with approval before spending.
