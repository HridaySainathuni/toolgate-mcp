# ToolGate

A proxy between agents and MCP servers that adds policy, tracing,
record/replay, and fault injection, plus a published benchmark of
how agents break when tools misbehave.

## Status

Milestone 2 in progress (draft PR), with the Milestone 4
record/replay slice built on top of it. The architecture and
measurement plan are in [DESIGN.md](DESIGN.md). The proxy skeleton
does raw JSON-RPC forwarding over stdio, one OpenTelemetry span
per tool call, and structured logging to stderr. Run it with
`toolgate serve -- <upstream MCP server command>`.

Record/replay: `toolgate serve --record-db run.db -- <upstream>`
forwards and stores every request/response in SQLite (WAL,
canonical request hash ignoring id and trace context).
`toolgate serve --replay-db run.db` answers from the recording
without calling upstream; a request with no recording is a hard
JSON-RPC error naming the method, tool, and hash, never a silent
live call. Repeated identical requests replay their recordings in
order. The numbers below are targets, not results.

## Problem

Tool outputs are an untrusted input channel: prompt injection rides
in through them. Real MCP servers also time out, change schemas,
and return malformed JSON. Existing MCP gateways focus on routing
and auth. ToolGate measures what they do not: how much an agent's
task success drops under each fault type, and how much a policy
layer recovers.

## Planned shape

- Go proxy for MCP over streamable HTTP and stdio.
- YAML policy: tool allow/deny lists, argument regexes, output
  sanitizer.
- OpenTelemetry span per tool call.
- Record/replay store in SQLite, so benchmark runs never pay for
  the same LLM call twice.
- Six fault modes: added latency, 5xx errors, timeouts, truncated
  JSON, schema drift, and an injected instruction in tool output.
- Benchmark: 50 tasks through 3 agent setups, scored with Wilson
  intervals.

## Targets (not results yet)

- Task-success drop by fault type by agent, with Wilson intervals
- Proxy overhead under 3 ms p99 at 1,000 requests/second
- Prompt-injection success rate with and without the sanitizer

Measurement scripts and raw results will live in `bench/`.

## Milestones

1. Design doc
2. MCP proxy with tracing
3. Policy engine and output sanitizer
4. Fault injection and record/replay
5. Robustness benchmark and results writeup

## Spend cap

Benchmark API spend is capped at $40 total, with approval before
spending. Record/replay exists so no run pays twice.
