package proxy

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/HridaySainathuni/toolgate-mcp/internal/policy"
	"github.com/HridaySainathuni/toolgate-mcp/internal/store"
)

const proxyPolicyYAML = `
version: 1
mode: enforce
default_action: deny
tools:
  - name: read_file
    action: allow
    arguments:
      - path: $.path
        deny_regex: '(^|/)\.\.(/|$)'
  - name: delete_*
    action: deny
output:
  redact:
    - name: aws-key
      regex: 'AKIA[0-9A-Z]{16}'
`

type policyHarness struct {
	harness
	proxy *Proxy
}

func newPolicyHarness(t *testing.T, yaml string) *policyHarness {
	return newPolicyHarnessCfg(t, yaml, nil)
}

func newPolicyHarnessCfg(t *testing.T, yaml string, configure func(*Proxy)) *policyHarness {
	t.Helper()
	cfg, err := policy.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()
	upstreamInR, upstreamInW := io.Pipe()
	upstreamOutR, upstreamOutW := io.Pipe()

	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	logs := &lockedBuffer{}
	p := &Proxy{
		Tracer:          tp.Tracer("test"),
		Logger:          slog.New(slog.NewJSONHandler(logs, nil)),
		MaxMessageBytes: DefaultMaxMessageBytes,
		Policy:          policy.NewEngine(cfg),
	}
	if configure != nil {
		configure(p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ph := &policyHarness{proxy: p}
	ph.toProxy = clientInW
	ph.fromProxy = bufio.NewReader(clientOutR)
	ph.upstreamIn = bufio.NewReader(upstreamInR)
	ph.toClient = upstreamOutW
	ph.serveErr = make(chan error, 1)
	ph.spans = rec
	ph.logs = logs
	ph.cancel = cancel
	go func() { ph.serveErr <- p.Serve(ctx, clientInR, clientOutW, upstreamOutR, upstreamInW) }()
	t.Cleanup(func() {
		cancel()
		_ = clientInW.Close()
		_ = upstreamOutW.Close()
		_ = clientOutR.Close()
		_ = upstreamInR.Close()
	})
	return ph
}

func (h *policyHarness) expectNoUpstream(t *testing.T) {
	t.Helper()
	// The denied response already arrived, so anything forwarded
	// upstream would be readable without blocking the proxy.
	done := make(chan string, 1)
	go func() {
		line, _ := h.upstreamIn.ReadString('\n')
		done <- line
	}()
	select {
	case line := <-done:
		t.Fatalf("denied call reached upstream: %s", line)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestPolicyDenyIsToolErrorNotForwarded(t *testing.T) {
	h := newPolicyHarness(t, proxyPolicyYAML)
	h.send(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"../secret.txt"}}}`)
	got := readLine(t, h.fromProxy)
	if !strings.Contains(got, `"isError":true`) || !strings.Contains(got, "$.path") {
		t.Fatalf("denied response = %s", got)
	}
	if strings.Contains(got, "secret.txt") {
		t.Fatalf("denied response leaked argument value: %s", got)
	}
	h.expectNoUpstream(t)

	spans := h.spans.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if v, ok := spanAttr(spans[0], "toolgate.policy.action"); !ok || v.AsString() != "deny" {
		t.Fatalf("policy action attr = %v (present %v)", v, ok)
	}
	if v, ok := spanAttr(spans[0], "toolgate.policy.rule"); !ok || v.AsString() != "read_file" {
		t.Fatalf("policy rule attr = %v (present %v)", v, ok)
	}
	if strings.Contains(h.logs.String(), "secret.txt") {
		t.Fatalf("log leaked argument value: %s", h.logs.String())
	}
}

func TestPolicyAllowForwardsAndRedacts(t *testing.T) {
	h := newPolicyHarness(t, proxyPolicyYAML)
	req := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"/tmp/x"}}}`
	h.send(t, req)
	if got := readLine(t, h.upstreamIn); got != req {
		t.Fatalf("allowed request changed: %s", got)
	}
	h.upstreamReply(t, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"key AKIAIOSFODNN7EXAMPLE"}],"structuredContent":{"nested":["AKIAIOSFODNN7EXAMPLE"]}}}`)
	got := readLine(t, h.fromProxy)
	if strings.Contains(got, "AKIA") || strings.Count(got, "[redacted:aws-key]") != 2 {
		t.Fatalf("redaction missed a spot: %s", got)
	}
}

func TestPolicyAuditForwardsDeniedTool(t *testing.T) {
	h := newPolicyHarness(t, strings.Replace(proxyPolicyYAML, "mode: enforce", "mode: audit", 1))
	req := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete_file","arguments":{}}}`
	h.send(t, req)
	if got := readLine(t, h.upstreamIn); got != req {
		t.Fatalf("audit mode must forward: %s", got)
	}
	h.upstreamReply(t, `{"jsonrpc":"2.0","id":3,"result":{"content":[]}}`)
	_ = readLine(t, h.fromProxy)
	if !strings.Contains(h.logs.String(), `"mode":"audit"`) {
		t.Fatalf("audit decision not logged: %s", h.logs.String())
	}
}

func TestPolicyFiltersToolList(t *testing.T) {
	h := newPolicyHarness(t, proxyPolicyYAML)
	h.send(t, `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{}}`)
	_ = readLine(t, h.upstreamIn)
	h.upstreamReply(t, `{"jsonrpc":"2.0","id":4,"result":{"tools":[{"name":"read_file"},{"name":"delete_file"},{"name":"mystery"}],"nextCursor":"abc"}}`)
	got := readLine(t, h.fromProxy)
	if !strings.Contains(got, "read_file") || strings.Contains(got, "delete_file") ||
		strings.Contains(got, "mystery") || !strings.Contains(got, "nextCursor") {
		t.Fatalf("filtered tools/list = %s", got)
	}
}

func TestPolicyRedactionBeforeRecord(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "run.db"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	h := newPolicyHarnessCfg(t, proxyPolicyYAML, func(p *Proxy) {
		p.Mode = Record
		p.Store = st
	})

	h.send(t, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"/tmp/x"}}}`)
	_ = readLine(t, h.upstreamIn)
	h.upstreamReply(t, `{"jsonrpc":"2.0","id":5,"result":{"content":[{"type":"text","text":"AKIAIOSFODNN7EXAMPLE"}]}}`)
	_ = readLine(t, h.fromProxy)

	hash, err := store.HashRequest("tools/call",
		[]byte(`{"name":"read_file","arguments":{"path":"/tmp/x"}}`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := st.LookupResponse(context.Background(), hash, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "AKIA") {
		t.Fatalf("recorded body holds the secret: %s", body)
	}
}
