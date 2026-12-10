# ToolGate design

Status: draft skeleton. This document gets completed and reviewed
before proxy code lands.

## Goals

- Sit between an agent and its MCP servers without changing either.
- Enforce policy on tool calls and sanitize tool outputs.
- Trace every tool call with OpenTelemetry.
- Inject controlled faults and measure agent robustness.
- Record and replay sessions so benchmarks are reproducible and
  cheap.

## Non-goals

- A general API gateway. No billing, quotas, or multi-tenancy.
- Agent framework features. ToolGate never plans or reasons; it
  only mediates tool traffic.

## Architecture sketch

- Go proxy speaking MCP over streamable HTTP and stdio, pinned to
  one MCP spec version (recorded in DECISIONS.md when chosen).
- Policy engine reading YAML: allow/deny lists per tool, argument
  regexes, output sanitizer rules.
- Fault injector in the response path with six modes: latency,
  5xx, timeout, truncated JSON, schema drift, injected instruction.
- SQLite record/replay store keyed by request hash.
- Python benchmark harness driving 3 agent setups over 50 tasks;
  scoring with Wilson intervals.

## Metrics to measure

- Task success by fault type by agent, with Wilson intervals
- Proxy overhead p50/p99 at 1,000 requests/second (target p99
  under 3 ms)
- Prompt-injection success rate, sanitizer on vs off
- Policy false-positive rate on clean traffic

Scripts and raw results go in `bench/`. No number enters the README
without a script that reproduces it.

## Kill criterion

Pin the MCP spec version so it cannot shift mid-build. If 3 agents
show no measurable difference after 2 fault types, kill the
benchmark half and ship the gateway alone.
