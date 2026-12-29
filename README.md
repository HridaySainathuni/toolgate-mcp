# ToolGate

A proxy between agents and MCP servers that adds policy, tracing,
record/replay, and fault injection, plus a published benchmark of
how agents break when tools misbehave.

## Status

Milestones 1, 2, and 4 are built, plus the policy-engine half of
Milestone 3: design doc, stdio proxy with tracing, record/replay,
fault injection, and YAML/JSON policy. The output sanitizer
(wrap/strip/cap), the streamable HTTP transport, and the
robustness benchmark (Milestone 5) are not built yet. The architecture and
measurement plan are in [DESIGN.md](DESIGN.md). The proxy does raw
JSON-RPC forwarding over stdio, one OpenTelemetry span per tool
call, and structured logging to stderr. Run it with
`toolgate serve -- <upstream MCP server command>`.

Record/replay: `toolgate serve --record-db run.db -- <upstream>`
forwards and stores every request/response in SQLite (WAL,
canonical request hash ignoring id and trace context).
`toolgate serve --replay-db run.db` answers from the recording
without calling upstream; a request with no recording is a hard
JSON-RPC error naming the method, tool, and hash, never a silent
live call. Repeated identical requests replay their recordings in
order.

Fault injection: `toolgate serve --fault-config faults.json -- <upstream>`
applies the six DESIGN.md modes (latency, http_5xx, timeout,
truncated_json, schema_drift, injected_instruction) from a strict
JSON run config with a seed. Decisions are a deterministic function
of seed, rule, tool name, and eligible-call index, so the same
config over a replay reproduces the same faults. One fault per
call unless the config sets `allow_combinations`. On stdio,
http_5xx takes its JSON-RPC error form (code -32000); the HTTP
form waits for the HTTP transport. Record mode stores the original
upstream bytes plus the fault mode. Examples live in `examples/`,
the injection payload corpus in `bench/injections/corpus.json`.
Policy: `toolgate serve --policy policy.yaml -- <upstream>`
enforces one YAML or JSON policy file (strict: unknown keys
rejected, regexes compiled at load). First matching tool rule
wins (exact name or single trailing `*` glob), no match falls to
`default_action` (deny unless set). Allow rules can constrain
arguments by JSONPath-lite path (`$.a.b`, `$.a[0]`, `$.a[*]`) with
`allow_regex`, `deny_regex`, `max_length`, and `required`. A
denied call returns a tool result with `isError: true` and a
plain-language reason naming the rule and argument path, never
argument values, and never reaches upstream. `mode: audit` logs
and traces every would-be denial and blocks nothing. Tools denied
outright are hidden from `tools/list` (`output.filter_tool_list`,
default true, enforce mode only). `output.redact` regexes replace
matches in text content and `structuredContent` strings before
the result reaches the client or the record store. SIGHUP reloads
the policy; a failed reload keeps the old one.
`toolgate policy check <file>` validates a policy without serving.
Examples in `examples/policy.yaml` and `examples/policy.json`.
Policy evaluation cost, measured 2026-12-29 on the test policy
(3 tool rules, 3 argument rules): about 5.3 us per allow decision
and 2.0 us per deny, raw output in
`bench/results/2026-12-29-policy-bench.txt`. That is in-process
evaluation only, not proxy overhead under load.
The numbers below are targets, not results, except the overhead
measurements in the next section.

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

## Proxy overhead: target vs measured

Target (DESIGN.md, not yet measured under target conditions):
p99 added latency under 3 ms at 1,000 requests/second sustained
60 s over the streamable HTTP transport, 1 KiB arguments, 4 KiB
result, plus proxy CPU/RSS. The HTTP transport is not built yet.

Measured 2026-12-25 with `bench/overhead.sh` (Go load generator
in `bench/loadgen/`), raw per-request latencies in
`bench/results/2026-12-25-proxy-overhead-load.json`: in-process
over OS pipes (stdio shape), pipelined `tools/call`, 1 KiB
arguments, 4 KiB result, same fixture upstream in both arms, all
proxy stages off, no OpenTelemetry provider configured (spans are
no-ops), 3 s per arm per level after 200 warmup requests.
Overhead is proxy minus direct per percentile (separate runs, not
paired per request). Achieved rate matched offered rate at every
level, with zero errors.

| Offered | Direct p50/p99 | Proxy p50/p99 | Overhead p50 | Overhead p99 |
| --- | --- | --- | --- | --- |
| 100 req/s | 0.054 / 0.146 ms | 0.147 / 0.265 ms | +0.093 ms | +0.119 ms |
| 500 req/s | 0.032 / 0.116 ms | 0.088 / 0.210 ms | +0.056 ms | +0.094 ms |
| 1,000 req/s | 0.029 / 0.100 ms | 0.088 / 0.255 ms | +0.059 ms | +0.155 ms |
| 2,000 req/s | 0.047 / 0.146 ms | 0.120 / 0.399 ms | +0.073 ms | +0.253 ms |

So stdio forwarding adds roughly 0.06-0.09 ms at p50 and
0.09-0.25 ms at p99 across these levels, well under the 3 ms
target number, but this does not verify the target: different
transport, 3 s instead of 60 s, in-process pipes instead of a
separate proxy process, and no CPU/RSS split. Earlier in-process
samples (`bench/results/2026-12-25-proxy-overhead.json`, via
`bench/overhead.py`): median 30.2 us/op fault stage off, 46.7
us/op with a 0 ms latency fault firing every call, sequential
round trips.

## Targets (not results yet)

- Task-success drop by fault type by agent, with Wilson intervals
- Proxy overhead under 3 ms p99 at 1,000 requests/second
  (target conditions above; stdio short-run numbers measured)
- Prompt-injection success rate with and without the sanitizer

Measurement scripts and raw results live in `bench/`.

## Milestones

1. Design doc
2. MCP proxy with tracing
3. Policy engine and output sanitizer
4. Fault injection and record/replay
5. Robustness benchmark and results writeup

## Spend cap

Benchmark API spend is capped at $40 total, with approval before
spending. Record/replay exists so no run pays twice.
