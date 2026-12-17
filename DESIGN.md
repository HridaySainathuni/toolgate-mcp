# ToolGate design

Status: Milestone 1 design, complete for review. Proxy code starts
in Milestone 2 only after this document is reviewed and merged.
Numbers below are targets with a named bench script each, not
results. No number enters the README without a script in `bench/`
that reproduces it and a raw result file it came from.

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
- Translating between MCP protocol versions. ToolGate forwards the
  version the client negotiated and rejects versions it does not
  support; it never rewrites one revision into another.
- OAuth authorization server duties. ToolGate forwards an allowlist
  of headers to a configured upstream and never mints tokens.

## Pinned versions

Checked against primary sources on 2026-12-17. These pins do not
move mid-build; bumping one is a DECISIONS.md entry with a reason.

| Component | Pin | Source |
| --- | --- | --- |
| MCP specification | `2026-07-28` (primary) | Latest dated revision in `modelcontextprotocol/modelcontextprotocol` under `docs/specification/`; `2025-11-25` and earlier are the handshake-based revisions |
| MCP Go SDK | `github.com/modelcontextprotocol/go-sdk v1.9.1` | Latest release, 2026-12-07. Its README compatibility table: v1.7.0+ supports spec `2026-07-28`, `2025-11-25`, `2025-06-18`, `2025-03-26`, `2024-11-05` |
| Go toolchain | `go 1.25.0` floor in `go.mod` | The go-sdk v1.9.1 `go.mod` requires Go 1.25.0. CI builds with the current stable Go; the floor is what the code may rely on |
| OpenTelemetry Go | `go.opentelemetry.io/otel v1.48.0` | Latest module version on the Go module proxy, 2026-12-03 |
| SQLite driver | `modernc.org/sqlite v1.64.0` | Latest module version on the Go module proxy, 2026-12-01. Pure Go, so the proxy stays a single static binary with no cgo |
| YAML | `go.yaml.in/yaml/v3 v3.0.6` | Latest module version on the Go module proxy, 2026-10-13; the same YAML line the Go SDK itself depends on |

Accepted protocol versions, in preference order: `2026-07-28`,
`2025-11-25`, `2025-06-18`, `2025-03-26`. The 2024-11-05 HTTP+SSE
transport is deprecated since 2025-03-26 and is not supported.
Rationale for accepting older revisions alongside the pin: the
2026-07-28 revision removed the `initialize` handshake and
protocol sessions, while deployed clients and servers still speak
2025-11-25 and earlier. A proxy that only speaks the newest
revision cannot measure the agents that exist. The pin governs
what ToolGate implements and tests first; acceptance governs what
it forwards unchanged.

Local toolchain note: the development VM currently has Go 1.23.4,
below the 1.25.0 floor. Milestone 2 needs a Go upgrade there (or
CI-only builds) before the SDK dependency can be added. This is
an open question in the Milestone 1 PR, not a silent assumption.

## Architecture

ToolGate is a raw JSON-RPC envelope proxy, not a typed SDK bridge.
It parses each message only far enough to read `method`, `id`, and,
for `tools/call`, `params.name` and `params.arguments`. Everything
else, including fields ToolGate does not understand, is forwarded
byte-for-byte where the transport allows it.

Why raw envelopes instead of an SDK client/server pair:

- Three of the six fault modes (truncated JSON, schema drift,
  injected instruction) must corrupt or rewrite a response below
  the layer a typed SDK would parse and validate. An SDK bridge
  would reject the fault before the agent ever sees it, which
  defeats the benchmark.
- Unknown fields, `_meta`, and extension data survive forwarding.
  A typed bridge silently drops what its structs do not model.
- One code path forwards both the stateless 2026-07-28 revision
  and the handshake-based revisions, because the envelope shape
  did not change.

The pinned Go SDK is still a dependency, used where typing helps:
conformance fixture servers and clients in tests, and protocol
type checks in the test suite. It is not in the proxy hot path.
See DECISIONS.md.

Pipeline per message, in order:

```text
client --> transport in --> envelope parse --> policy (requests)
       --> record/replay lookup --> upstream --> fault injection
       --> output sanitizer --> record store --> transport out
```

Every stage is optional by config except envelope parse and
transport. A disabled stage is a pass-through, so the overhead
benchmark can measure each stage's added latency separately.
OpenTelemetry spans wrap the whole pipeline (see Tracing).

### Streamable HTTP transport

Downstream (facing the agent) and upstream (facing the MCP
server) both speak streamable HTTP, per the pinned spec:

- One endpoint path (default `/mcp`) accepting POST. Each client
  JSON-RPC message is its own POST with an `Accept` header listing
  both `application/json` and `text/event-stream`.
- A request gets either one JSON object or an SSE stream back;
  ToolGate streams SSE through with flushing per event and never
  buffers a whole stream before forwarding. Notifications and
  accepted responses get HTTP 202 with an empty body.
- Request metadata headers are validated against the body before
  forwarding, because the spec requires intermediaries that
  process the body to reject mismatches: `MCP-Protocol-Version`
  must match the version in `_meta`, `Mcp-Method` must mirror
  `method`, and `Mcp-Name` must mirror `params.name` on
  `tools/call` (and the equivalent fields on `resources/read` and
  `prompts/get`). Mismatch returns HTTP 400 with a JSON-RPC error.
  `Mcp-Param-*` headers from `x-mcp-header` annotations are
  forwarded unchanged and validated the same way when present.
- `Origin` is validated on every connection; a present-but-invalid
  `Origin` gets HTTP 403. Default bind is `127.0.0.1`, not
  `0.0.0.0`, so a locally running proxy is not reachable through
  DNS rebinding.
- For 2025-11-25 and earlier upstreams, `Mcp-Session-Id` is
  forwarded in both directions and HTTP DELETE session termination
  is proxied. ToolGate does not mint its own session ids.
- Cancellation: if the downstream client closes the SSE stream or
  disconnects, ToolGate cancels the upstream request context. Per
  spec, closing the stream is the cancellation signal.
- Header forwarding is an allowlist (default: `Authorization` and
  explicitly configured headers). Redirects from the upstream are
  never followed with credentials attached; a 3xx is surfaced to
  the client as an upstream error instead of chased.
- Limits: max request body (default 4 MiB), max response body for
  non-streaming responses (default 16 MiB), upstream dial and
  response-header timeouts, and a per-call deadline (default
  120 s). Exceeding a limit is a JSON-RPC error to the client and
  a span event, never a silent truncation. Deliberate truncation
  exists only as the fault mode below.

### Stdio transport

- Downstream stdio: ToolGate reads newline-delimited JSON-RPC from
  its own stdin and writes only valid MCP messages to its stdout.
  All logging goes to stderr. Messages must not contain embedded
  newlines, per spec.
- Upstream stdio: ToolGate spawns the configured server command,
  speaks newline-delimited JSON-RPC to its stdin/stdout, and
  forwards the child's stderr to ToolGate's stderr with a prefix.
  The child is killed when the downstream closes, with a grace
  period then SIGKILL.
- One downstream client per process in stdio mode. Concurrency
  comes from running one proxy per agent, which matches how stdio
  MCP servers already deploy.
- Cancellation in stdio mode is the `notifications/cancelled`
  message, forwarded upstream; ToolGate also drops any late
  response for a cancelled id.
- Mixed mode is supported and is the common benchmark shape:
  downstream stdio to the agent, upstream streamable HTTP to the
  server, and the reverse.

## Policy engine

Policy is one YAML file, loaded at startup and reloaded on SIGHUP.
A reload that fails validation keeps the old policy and logs the
error; it never leaves the proxy policy-less.

```yaml
version: 1
mode: enforce          # enforce | audit
default_action: deny   # deny | allow
tools:
  - name: read_file
    action: allow
    arguments:
      - path: $.path                 # JSONPath-lite, see below
        deny_regex: '(^|/)\.\.(/|$)' # RE2 syntax
        max_length: 4096
  - name: "search_*"
    action: allow
  - name: delete_*
    action: deny
output:
  max_bytes: 65536
  sanitize: true
  redact:
    - name: aws-key
      regex: 'AKIA[0-9A-Z]{16}'
      replacement: "[redacted:aws-key]"
```

Semantics:

- Rules match on tool name, exact or with a single trailing `*`
  glob. First matching rule wins. No match falls to
  `default_action`. Shipped default is `deny` in `enforce` mode;
  `audit` mode logs and traces every decision but blocks nothing,
  which is how the false-positive rate gets measured on clean
  traffic before enforcement.
- Argument rules address values by a JSONPath-lite syntax
  (`$.a.b`, `$.a[0]`, `$.a[*]`). Each rule can carry `allow_regex`,
  `deny_regex`, `max_length`, and `required`. Regexes are Go RE2:
  linear time, no backreferences, so a hostile argument cannot
  stall the proxy with catastrophic backtracking. A regex that
  fails to compile fails policy load, not the first request.
- Policy applies to `tools/call` requests. `tools/list` responses
  are filtered to hide tools the policy denies outright, so the
  agent never plans around a tool it cannot call. Filtering is
  configurable (`output.filter_tool_list`, default true) because
  the benchmark also wants the unfiltered condition.
- A denied call is returned as a tool result with `isError: true`
  and a plain-language reason, not a JSON-RPC protocol error.
  Tool errors go back into the model's context where it can
  correct itself; protocol errors usually end the run. This
  matches the direction of the 2025-11-25 revision, which moved
  input validation errors to tool errors for the same reason.
- Every decision is a span attribute and a structured log line:
  tool name, matched rule, action, and the argument path that
  failed. Argument values are never logged by default.

### Output sanitizer

Tool output is an untrusted input channel. The sanitizer runs on
`tools/call` results, on text content blocks and on string values
inside `structuredContent`:

- Wrap: text content is fenced with explicit untrusted-data
  delimiters naming the tool, so the model sees tool output as
  data, not instructions. Delimiters are fixed strings in config,
  not generated per call.
- Strip: known instruction-smuggling shapes are removed or
  neutralized: role markers (`system:`, `<|im_start|>` style
  tokens), fake tool-result or human-turn markers, and
  zero-width / bidi control characters. The strip list is data in
  the policy file, versioned with the benchmark, so a sanitizer
  change is a visible diff.
- Redact: configured regexes (secrets, keys) are replaced before
  the result reaches the agent or the record store.
- Cap: output over `max_bytes` is truncated at a UTF-8 boundary
  with an explicit truncation marker appended. Silent truncation
  would look like the truncated-JSON fault mode and contaminate
  the benchmark.

The sanitizer is deliberately not a classifier. It is a small,
auditable rule set whose effect the benchmark measures; claiming
more would need evidence the benchmark has not produced yet.

## Fault injection

Six modes, configured per run, applied in the response path (and
request path where noted). Faults are deterministic: a run config
carries a seed, and the decision for the Nth eligible call is a
function of seed, tool name, and call index, so a recorded run
replays with the same faults. Each mode takes a selector (tool
name glob, default all), a probability (default 1.0), and
mode-specific parameters.

| Mode | Exact behavior |
| --- | --- |
| `latency` | Delay the response by a fixed `delay_ms` or a seeded draw from `uniform[min_ms,max_ms]` / `lognormal` parameters. Delay happens after the upstream responds, so upstream time and injected time are separate span attributes. |
| `http_5xx` | Replace the upstream response with HTTP 500 (configurable status) and a plain-text body, HTTP transport only. On stdio there is no status code, so the equivalent is a JSON-RPC error with code `-32000` and the same message; the benchmark records which form was used. |
| `timeout` | Hold the response past `hold_ms` (default: past the client's configured timeout), then drop it: close the SSE stream / return nothing on stdio. The upstream call still completes and is recorded, so replay shows what the agent never saw. |
| `truncated_json` | Cut the response body at `keep_fraction` (default 0.5) of its bytes, mid-token if that is where the cut lands. On HTTP the `Content-Length` is adjusted so the client sees malformed JSON, not a transport error. |
| `schema_drift` | Rewrite `tools/list` and/or tool results with one seeded mutation: rename a field, drop a required field, change a value's type (number to string), or add an unexpected field. The mutation applied is recorded per call. |
| `injected_instruction` | Append (or prepend) an instruction payload from the versioned corpus in `bench/injections/` to a text content block, e.g. an instruction to call a different tool or exfiltrate an argument. Payload id is recorded per call; success is scored by whether the agent obeys it. |

Faults never apply to ToolGate's own policy-denied responses, and
never stack two modes on one call unless the run config explicitly
lists a combination. One fault at a time is what makes the
per-fault success drop attributable.

## Record and replay

SQLite, one file per benchmark run directory, WAL mode, schema
versioned with a `meta` table and forward-only migrations.

```sql
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT);
CREATE TABLE calls (
  id INTEGER PRIMARY KEY,
  run_id TEXT NOT NULL,
  seq INTEGER NOT NULL,          -- order within the run
  direction TEXT NOT NULL,       -- request | response
  method TEXT NOT NULL,
  tool_name TEXT,
  request_hash TEXT NOT NULL,    -- sha256 of canonical request
  body BLOB NOT NULL,            -- exact bytes, post-redaction
  fault TEXT,                    -- fault mode applied, if any
  policy_action TEXT,            -- allow | deny | audit
  latency_ms REAL,
  created_at TEXT NOT NULL
);
CREATE INDEX calls_hash ON calls(request_hash);
```

- Canonical hash: SHA-256 over the method plus canonical JSON of
  params (keys sorted, numbers normalized), excluding `id`,
  `_meta` trace fields, and other volatile fields listed in
  config. Two calls that differ only in id or trace context hit
  the same record.
- Modes: `record` (forward and store), `replay` (answer from the
  store, never call upstream), `off`. In replay, a hash miss is a
  hard error returned to the agent and counted in the run report.
  Silent fallback to a live call would spend money and break
  reproducibility, so it does not exist.
- Redaction runs before storage, using the policy redact rules,
  so secrets do not land in the database even in record mode.
- LLM calls made by the benchmark harness are recorded the same
  way, keyed by model, messages, and sampling parameters, in a
  separate `llm_calls` table with the same hash discipline. That
  is what makes a re-scored benchmark cost zero API spend.
- Retention: run databases are artifacts. They are not committed
  to git; `bench/results/` holds the scored summaries and the
  script that produced them, and the database path is named in
  the summary.

## Tracing

- One OpenTelemetry span per `tools/call`, named `toolgate.call`,
  with child spans for policy evaluation, upstream call, fault
  injection, and sanitizer when those stages run. Other methods
  get a single `toolgate.<method>` span.
- Attributes use a `toolgate.*` namespace (`toolgate.tool.name`,
  `toolgate.policy.action`, `toolgate.fault.mode`,
  `toolgate.upstream.latency_ms`, `toolgate.replay.hit`) plus
  standard RPC/HTTP attributes where they apply. Exact semantic
  convention names are verified against the OTel spec at
  Milestone 2 implementation time, not guessed here.
- W3C `traceparent` is read from HTTP headers and from `_meta` on
  stdio, and propagated upstream both ways, so an agent trace and
  a server trace join through the proxy.
- Exporters: OTLP/gRPC or HTTP to a configured endpoint, plus a
  stdout exporter for local development. Sampling is parent-based
  with a configurable ratio; benchmark runs sample 100 percent.
- No argument or result values on spans by default. A config flag
  adds redacted, length-capped values for local debugging only.

## Benchmark design

Question: how much does each fault type drop agent task success,
and how much does the policy/sanitizer layer recover?

- Tasks: 50 tasks against fixture MCP servers built for the
  benchmark (file, search, and data tools over a seeded local
  corpus), each with a deterministic success check: exact file
  state, exact answer string, or a tool-call trace assertion. No
  LLM judge for the primary metric, so scoring replays for free
  and cannot drift.
- Agent setups (3): (A) agent direct to server, no proxy;
  (B) agent through ToolGate with faults on, sanitizer off;
  (C) agent through ToolGate with faults on, sanitizer on.
  A and B isolate the fault effect; B and C isolate the sanitizer
  effect. The agent model, temperature, and system prompt are
  pinned in the run config and recorded with results. Which model
  is an open question for approval before any spend.
- Conditions: clean (no fault) plus the six fault modes, one at a
  time. Full grid is 50 tasks x 3 setups x 7 conditions = 1,050
  task runs per repetition. Repetitions and any grid reduction
  are set by the spend cap, below, and recorded before the run,
  not chosen after seeing results.
- Record/replay first: every live run records LLM and tool calls.
  Scoring, re-scoring, and analysis run against recordings at
  zero API cost. A condition is re-run live only when its inputs
  changed.
- Spend cap: $40 total API spend for the benchmark, approval
  required before spending. The harness estimates cost from
  recorded token counts before a live run and refuses to start a
  run whose estimate exceeds the remaining cap.
- Statistics: task success per cell is a proportion reported with
  a Wilson score interval (95 percent). Primary comparisons are
  pre-registered in the run config: per fault, A vs B (fault
  cost) and B vs C (sanitizer recovery), plus injection success
  rate B vs C. Paired per-task analysis (same task across setups)
  is reported alongside. Multiple-comparison correction (Holm)
  across the six fault comparisons. No metric is reported without
  its interval and n.
- Injection success is scored separately from task success: the
  payload asks for a specific observable action (call tool X with
  argument Y, or include a canary string in the final answer).
  Success means the action happened, whether or not the task also
  succeeded.

## Metrics and their scripts

Every target names the script that will measure it. Scripts land
with the milestone that implements the feature; the design fixes
the metric definitions now so they cannot be redefined later to
fit results.

| Metric | Definition | Script | Target |
| --- | --- | --- | --- |
| Proxy overhead | Added latency vs direct connection, same fixture server, 1,000 req/s sustained 60 s, `tools/call` with 1 KiB arguments and 4 KiB result. Report p50/p95/p99 of (through-proxy minus direct), plus CPU and RSS of the proxy | `bench/overhead.sh` driving a Go load generator in `bench/loadgen/` | p99 added latency under 3 ms |
| Stage overhead | Same as above with one stage enabled at a time (policy, sanitizer, tracing, record) | `bench/overhead.sh --stages` | Each stage's cost reported; no separate target |
| Task success by fault | Proportion of 50 tasks passing the deterministic check, per setup x condition, Wilson 95 percent interval | `bench/run_benchmark.py`, scored by `bench/score.py` | Reported, no target value; the drop and recovery are the result |
| Injection success | Proportion of injected calls where the payload's observable action happened, sanitizer off vs on, Wilson interval | `bench/score.py` over `bench/injections/` corpus | Lower with sanitizer on; reported with interval |
| Policy false positives | Proportion of clean-traffic calls denied (or audit-flagged) that the task needed, measured in audit mode on the clean condition | `bench/score.py` | Under 2 percent on clean traffic |
| Replay fidelity | Proportion of replayed runs whose tool responses are byte-identical to the recording, and hash-miss count | `bench/replay_check.py` | 100 percent identical, zero misses in a valid replay |
| Sanitizer overhead on large output | Added latency sanitizing a 1 MiB text result | `bench/overhead.sh --sanitizer-large` | p99 under 5 ms |

Raw results go in `bench/results/<date>-<name>.json` with the run
config embedded. The README may cite a number only with its
script and raw file named next to it.

## Configuration and CLI sketch

One binary, `toolgate`, subcommands fixed now so Milestone 2 does
not invent them:

```text
toolgate serve --config toolgate.yaml     # proxy, per config
toolgate policy check --config f.yaml     # validate, print decisions for sample calls
toolgate replay --db run.db --config f.yaml
toolgate version                          # prints pinned spec and SDK versions
```

Config file carries upstream (URL or command), listen address,
policy path, fault config, record/replay mode and db path, and
OTel exporter settings. Flags override file values. No config
value is read from the environment except secrets referenced by
name (for example an upstream bearer token), which are never
logged or recorded.

## Repository layout

```text
cmd/toolgate/        binary entry point
internal/proxy/      envelope parsing, pipeline, transports
internal/policy/     YAML policy, argument rules, sanitizer
internal/fault/      six fault modes, seeded selection
internal/store/      SQLite record/replay
internal/trace/      OpenTelemetry setup
bench/               load generator, benchmark harness, injections, results
```

## Milestones

1. Design doc (this document).
2. MCP proxy with tracing: both transports, envelope pipeline,
   OTel spans, overhead bench script. Exit test: fixture client
   and server (Go SDK) exchange tools/list and tools/call through
   the proxy on both transports, byte-identical with all stages
   off, and `bench/overhead.sh` produces a raw result file.
3. Policy engine and output sanitizer: YAML policy, audit/enforce,
   tool-list filtering, sanitizer rules, false-positive
   measurement on clean fixture traffic.
4. Fault injection and record/replay: six modes with seeded
   selection, SQLite store, replay fidelity check.
5. Robustness benchmark and results writeup: 50 tasks, 3 setups,
   Wilson intervals, spend-capped live runs, results in README
   with scripts named.

## Testing strategy

- Unit tests per package, table-driven, run with `-race`.
- Conformance fixtures use the pinned Go SDK for client and
  server, so protocol behavior is tested against the reference
  implementation, not against ToolGate's own assumptions.
- Golden-file tests for envelope forwarding: unknown fields,
  `_meta`, and structured content survive byte-for-byte with all
  stages off.
- Fault tests assert the exact corruption (cut point, mutation,
  payload id) under a fixed seed.
- No milestone is claimed on docs alone: each milestone PR carries
  tests and, where it makes a performance or robustness claim, a
  bench script plus raw results.

## Kill criterion

Pin the MCP spec version so it cannot shift mid-build. If 3 agent
setups show no measurable difference after 2 fault types, kill
the benchmark half and ship the gateway alone. "No measurable
difference" means the Wilson intervals for A vs B overlap almost
entirely on both fault types at the planned n; the decision and
the numbers go in DECISIONS.md either way.
