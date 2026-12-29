# Decisions

A log of design decisions for ToolGate. Newest first.

## 2026-12-29: Policy engine lands, sanitizer wrap/strip/cap waits

- Choice: `internal/policy` loads one YAML or JSON file (JSON is
  valid YAML, so one strict decoder with unknown keys rejected
  serves both; YAML is the pinned go.yaml.in/yaml/v3 v3.0.6).
  First matching tool rule wins, default deny, audit mode blocks
  nothing. Argument rules use JSONPath-lite with RE2 regexes
  compiled at load; regex and length checks see strings as-is and
  other JSON values as compact JSON, length in runes. Denied calls
  return an `isError` tool result and are not recorded (they never
  reached upstream); allowed and audit calls record
  `policy_action`. Redaction runs on the upstream result before
  the record store and before fault injection, so secrets never
  reach disk and replay re-applies faults to redacted bytes;
  configured fault payloads are not redacted. SIGHUP reload keeps
  the old policy on any error.
- Why: DESIGN.md fixed these semantics in Milestone 1; this slice
  builds the policy half of Milestone 3. Redact-before-record
  closes the gap the 2026-12-20 entry left open for responses.
- Tradeoff accepted: the sanitizer wrap/strip/cap stage is not
  built yet, so `output.max_bytes` and `output.sanitize` are
  rejected as unknown keys rather than silently ignored. Request
  arguments are recorded as sent, so record only traffic whose
  requests are safe to store. Policy evaluation measured about
  5.3 us/allow and 2.0 us/deny in-process
  (`bench/results/2026-12-29-policy-bench.txt`); stage overhead
  under load (`bench/overhead.sh --stages`) is still unbuilt.

## 2026-12-25: Overhead measured on stdio now, target run waits for HTTP

- Choice: `bench/overhead.sh` drives the Go load generator in
  `bench/loadgen/` at offered rates (default 100/500/1,000/2,000
  req/s, 3 s per arm), direct vs through-proxy to the same
  fixture upstream over OS pipes, 1 KiB arguments and 4 KiB result
  per DESIGN.md, raw per-request latencies in the JSON. Overhead
  is a difference of percentiles between the separate arms.
- Why: the DESIGN.md target run (1,000 req/s sustained 60 s over
  streamable HTTP, plus proxy CPU/RSS) cannot run until the HTTP
  transport exists, and an in-process run cannot split proxy CPU
  from client/upstream CPU. The stdio numbers still bound the
  forwarding cost the HTTP run will add transport cost on top of.
- Tradeoff accepted: README reports target and measured side by
  side with the conditions spelled out, and the target stays
  labelled not yet measured. When HTTP lands, the same loadgen
  gains a transport flag and the 60 s run replaces this as the
  headline number; stage overhead (`--stages`) is still unbuilt.

## 2026-12-25: Fault config is strict JSON, decisions hash the seed

- Choice: fault injection is configured by a strict JSON file
  (`--fault-config`, unknown keys rejected), not YAML. Each rule
  has a tool selector (exact or trailing-`*` prefix glob) and a
  probability (default 1). The decision for the Nth eligible call
  is SHA-256 over seed, rule index, mode, tool name, and N, drawn
  at request time in issue order. Counters advance for every
  eligible rule even when an earlier rule wins, so toggling
  `allow_combinations` does not reshuffle later draws. Record mode
  stores original upstream bytes plus the fault mode; replay with
  the same config re-applies the fault. Faults never apply to
  ToolGate's own replay-miss errors.
- Why: JSON needs no new dependency and matches the bench harness
  suite discipline; the YAML pin in DESIGN.md is for the policy
  file, which is a different milestone. Hashing beats a shared RNG
  because the draw for a call does not depend on how many draws
  earlier calls consumed, which is what makes replay reproduce a
  recorded run exactly.
- Tradeoff accepted: JSON is less pleasant to hand-write than
  YAML, and the latency/timeout wait is inline on the stdio pump,
  so a fault head-of-line blocks later upstream messages on that
  stream. Benchmark clients are sequential per proxy; revisit if
  the HTTP transport needs concurrent holds. On stdio, http_5xx
  uses the JSON-RPC error form DESIGN.md specifies; the HTTP 500
  form waits for the HTTP transport.

## 2026-12-20: Record/replay occurrence order and hard miss

- Choice: replay looks up responses by canonical request hash and
  consumes repeated identical requests in recording order
  (occurrence 0, 1, ...). Asking past the last recording is a
  miss. A miss returns JSON-RPC error -32001 naming method, tool,
  hash, and occurrence, with no argument values, and never calls
  upstream. Recorded responses replay byte-identical when the id
  matches; a different id rewrites only the id field.
- Why: DESIGN.md already fixed hard-miss semantics. Occurrence
  order keeps stateful tools (same call, changing answer)
  reproducible instead of always returning the first recording.
- Tradeoff accepted: replay must issue calls in the recorded
  order per hash. Out-of-order identical calls get each other's
  answers, which the hash alone cannot distinguish. Redaction
  before storage waits for the Milestone 3 policy engine; until
  then recordings hold exact bytes, so record only traffic that
  is safe to store.

## 2026-12-19: Go floor rises to 1.26.0 for pinned OTel

- Choice: `go.mod` declares `go 1.26.0`, above the 1.25.0 floor in
  the Milestone 1 pin table.
- Why: the pinned OpenTelemetry Go v1.48.0 modules declare
  `go 1.26.0` in their own go.mod files, so a 1.25.0 floor cannot
  build against the pin. The pin itself does not move. The local
  toolchain is Go 1.27.5, which satisfies the new floor; the older
  Go 1.23.4 install does not and is not used for this repo.
- Tradeoff accepted: contributors need Go 1.26 or newer. CI should
  build with current stable Go, as DESIGN.md already planned.

## 2026-12-19: Benchmark harness is stdlib-only Python, suites are JSON

- Choice: the benchmark harness (`bench/harness/`) uses only the
  Python standard library, tests run on `unittest`, and task suites
  are versioned JSON files with strict validation (unknown keys
  rejected), not YAML.
- Why: the harness must run offline against recorded and fake agent
  setups with nothing installed and no API spend. JSON needs no
  dependency; strict validation catches suite typos at load time
  instead of silently scoring a task zero. Every results file
  records the suite's SHA-256 digest, so a number ties to the exact
  tasks that produced it.
- Tradeoff accepted: JSON is less pleasant to hand-write than YAML
  for 50 tasks. The sample suite is the template; if authoring
  pain shows up, a generator can emit the JSON without changing
  the format.

## 2026-12-17: Pin MCP spec 2026-07-28 and Go SDK v1.9.1

- Choice: primary spec pin is `2026-07-28`, the latest dated
  revision in the spec repo as of 2026-12-17. ToolGate also
  accepts and forwards `2025-11-25`, `2025-06-18`, and
  `2025-03-26` unchanged, and does not support the deprecated
  2024-11-05 HTTP+SSE transport. Go SDK pin is
  `github.com/modelcontextprotocol/go-sdk v1.9.1` (released
  2026-12-07; supports spec 2026-07-28 down to 2024-11-05 per its
  README table). Also pinned: Go 1.25.0 floor (the SDK's go.mod
  requirement), OpenTelemetry Go v1.48.0, modernc.org/sqlite
  v1.64.0, go.yaml.in/yaml/v3 v3.0.6.
- Why: 2026-07-28 removed the initialize handshake and protocol
  sessions, but deployed clients still speak 2025-11-25 and
  earlier. Pinning only the newest revision would make the
  benchmark unable to measure existing agents. The pin governs
  what is implemented and tested first; acceptance governs what
  is forwarded. No version translation, ever.
- Tradeoff accepted: two session models to handle (stateless
  per-request metadata vs Mcp-Session-Id forwarding). The raw
  envelope design keeps this at the transport edge.

## 2026-12-17: Raw JSON-RPC envelope proxy, SDK for fixtures

- Choice: the proxy parses only method, id, and tools/call name
  and arguments, and forwards everything else byte-for-byte. The
  pinned Go SDK is used for conformance fixture clients/servers
  in tests, not in the hot path.
- Why: truncated-JSON, schema-drift, and injected-instruction
  faults must corrupt responses below the layer a typed SDK
  parses and validates. An SDK bridge would reject the fault
  before the agent sees it. Raw envelopes also preserve unknown
  fields and _meta, and one path serves both stateless and
  handshake-based revisions.
- Tradeoff accepted: ToolGate owns header/body consistency
  validation (MCP-Protocol-Version, Mcp-Method, Mcp-Name) that an
  SDK server would do for free, and must test it against SDK
  fixtures.

## 2026-12-17: Policy denial is a tool error, default deny

- Choice: a denied tools/call returns a result with isError true
  and a plain-language reason, not a JSON-RPC protocol error.
  Default action is deny in enforce mode; audit mode logs without
  blocking. Denied tools are hidden from tools/list by default.
- Why: tool errors re-enter the model's context where it can
  self-correct; protocol errors usually end the run. This matches
  the 2025-11-25 revision moving input validation errors to tool
  errors. Audit mode exists to measure the false-positive rate on
  clean traffic before enforcement.
- Tradeoff accepted: a denied call costs one model turn. That is
  the point; the alternative is a dead run.

## 2026-12-17: Pure-Go SQLite via modernc.org/sqlite

- Choice: record/replay store uses modernc.org/sqlite v1.64.0.
- Why: no cgo, so the proxy stays a single static binary and
  cross-compiles cleanly. Record/replay is not in the latency
  path that the overhead target measures with stages off, and
  stage overhead is measured separately when it is on.
- Tradeoff accepted: larger binary and slower raw writes than the
  cgo driver. Acceptable for a benchmark store; revisit only if
  stage-overhead results say otherwise.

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
