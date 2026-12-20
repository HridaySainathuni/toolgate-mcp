# Decisions

A log of design decisions for ToolGate. Newest first.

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
