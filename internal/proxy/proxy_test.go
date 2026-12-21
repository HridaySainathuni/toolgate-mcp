package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// harness wires a Proxy between in-memory pipes:
//
//	test client <-> proxy <-> fake upstream
type harness struct {
	toProxy    *io.PipeWriter // client writes requests here
	fromProxy  *bufio.Reader  // client reads responses here
	upstreamIn *bufio.Reader  // fake upstream reads requests here
	toClient   *io.PipeWriter // fake upstream writes responses here

	serveErr chan error
	spans    *tracetest.SpanRecorder
	logs     *lockedBuffer
	cancel   context.CancelFunc
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()
	upstreamInR, upstreamInW := io.Pipe() // proxy -> upstream
	upstreamOutR, upstreamOutW := io.Pipe()

	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	logs := &lockedBuffer{}
	p := &Proxy{
		Tracer:          tp.Tracer("test"),
		Logger:          slog.New(slog.NewJSONHandler(logs, nil)),
		MaxMessageBytes: DefaultMaxMessageBytes,
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{
		toProxy:    clientInW,
		fromProxy:  bufio.NewReader(clientOutR),
		upstreamIn: bufio.NewReader(upstreamInR),
		toClient:   upstreamOutW,
		serveErr:   make(chan error, 1),
		spans:      rec,
		logs:       logs,
		cancel:     cancel,
	}
	_ = upstreamInW
	go func() {
		h.serveErr <- p.Serve(ctx, clientInR, clientOutW, upstreamOutR, upstreamInW)
	}()
	t.Cleanup(func() {
		cancel()
		_ = clientInW.Close()
		_ = upstreamOutW.Close()
		_ = clientOutR.Close()
		_ = upstreamInR.Close()
	})
	return h
}

func (h *harness) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(h.toProxy, line+"\n"); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func readLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := r.ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("read line: %v", res.err)
		}
		return strings.TrimRight(res.line, "\n")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reading line")
		return ""
	}
}

func (h *harness) upstreamReply(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(h.toClient, line+"\n"); err != nil {
		t.Fatalf("upstream reply: %v", err)
	}
}

func spanAttr(span sdktrace.ReadOnlySpan, key string) (attribute.Value, bool) {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value, true
		}
	}
	return attribute.Value{}, false
}

func TestForwardToolCallByteIdentical(t *testing.T) {
	h := newHarness(t)

	// Unknown fields and _meta must survive untouched, spacing included.
	req := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"/tmp/x","secret":"hunter2"}},"_meta":{"traceparent":"00-abc-def-01"},"x-unknown":[1,2]}`
	h.send(t, req)
	if got := readLine(t, h.upstreamIn); got != req {
		t.Fatalf("request not forwarded byte-identical:\n got %s\nwant %s", got, req)
	}

	resp := `{"jsonrpc":"2.0","id":7,"result":{"content":[{"type":"text","text":"hello"}],"structuredContent":{"n":1}},"x-extra":true}`
	h.upstreamReply(t, resp)
	if got := readLine(t, h.fromProxy); got != resp {
		t.Fatalf("response not forwarded byte-identical:\n got %s\nwant %s", got, resp)
	}
}

func TestSpanPerToolCall(t *testing.T) {
	h := newHarness(t)

	h.send(t, `{"jsonrpc":"2.0","id":"a1","method":"tools/call","params":{"name":"search","arguments":{"q":"secret-query"}}}`)
	_ = readLine(t, h.upstreamIn)
	h.upstreamReply(t, `{"jsonrpc":"2.0","id":"a1","result":{"content":[]}}`)
	_ = readLine(t, h.fromProxy)

	spans := h.spans.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.Name() != "toolgate.call" {
		t.Fatalf("span name = %q, want toolgate.call", span.Name())
	}
	if v, ok := spanAttr(span, "toolgate.tool.name"); !ok || v.AsString() != "search" {
		t.Fatalf("toolgate.tool.name = %v (present %v), want search", v, ok)
	}
	if v, ok := spanAttr(span, "toolgate.method"); !ok || v.AsString() != "tools/call" {
		t.Fatalf("toolgate.method = %v (present %v), want tools/call", v, ok)
	}
	if span.Status().Code == codes.Error {
		t.Fatalf("span status = error on success: %+v", span.Status())
	}

	// Structured log names the tool but never argument values.
	logs := h.logs.String()
	if !strings.Contains(logs, `"tool":"search"`) {
		t.Fatalf("log missing tool name: %s", logs)
	}
	if strings.Contains(logs, "secret-query") {
		t.Fatalf("log leaked argument value: %s", logs)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logs)), &entry); err != nil {
		t.Fatalf("log line is not JSON: %v (%s)", err, logs)
	}
}

func TestErrorPropagation(t *testing.T) {
	h := newHarness(t)

	h.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"boom","arguments":{}}}`)
	_ = readLine(t, h.upstreamIn)
	resp := `{"jsonrpc":"2.0","id":2,"error":{"code":-32602,"message":"invalid params"}}`
	h.upstreamReply(t, resp)
	if got := readLine(t, h.fromProxy); got != resp {
		t.Fatalf("error response not forwarded:\n got %s\nwant %s", got, resp)
	}

	spans := h.spans.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if spans[0].Status().Code != codes.Error {
		t.Fatalf("span status = %v, want error", spans[0].Status().Code)
	}
	if v, ok := spanAttr(spans[0], "toolgate.error.code"); !ok || v.AsInt64() != -32602 {
		t.Fatalf("toolgate.error.code = %v (present %v), want -32602", v, ok)
	}
	if !strings.Contains(h.logs.String(), "invalid params") {
		t.Fatalf("log missing error: %s", h.logs.String())
	}
}

func TestToolErrorResultMarksSpan(t *testing.T) {
	h := newHarness(t)

	h.send(t, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"read_file","arguments":{}}}`)
	_ = readLine(t, h.upstreamIn)
	h.upstreamReply(t, `{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"no such file"}],"isError":true}}`)
	_ = readLine(t, h.fromProxy)

	spans := h.spans.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if v, ok := spanAttr(spans[0], "toolgate.tool.is_error"); !ok || !v.AsBool() {
		t.Fatalf("toolgate.tool.is_error = %v (present %v), want true", v, ok)
	}
}

func TestNotificationForwardedWithoutResponse(t *testing.T) {
	h := newHarness(t)

	note := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9}}`
	h.send(t, note)
	if got := readLine(t, h.upstreamIn); got != note {
		t.Fatalf("notification not forwarded:\n got %s\nwant %s", got, note)
	}
	// A following request still works, proving no response was
	// synthesized for the notification ahead of it.
	h.send(t, `{"jsonrpc":"2.0","id":10,"method":"tools/list","params":{}}`)
	_ = readLine(t, h.upstreamIn)
	h.upstreamReply(t, `{"jsonrpc":"2.0","id":10,"result":{"tools":[]}}`)
	got := readLine(t, h.fromProxy)
	if !strings.Contains(got, `"id":10`) {
		t.Fatalf("first client message = %s, want tools/list response", got)
	}
}

func TestMalformedClientMessageGetsParseError(t *testing.T) {
	h := newHarness(t)

	h.send(t, `this is not json`)
	got := readLine(t, h.fromProxy)
	var resp struct {
		ID    json.RawMessage `json:"id"`
		Error *rpcError       `json:"error"`
	}
	if err := json.Unmarshal([]byte(got), &resp); err != nil {
		t.Fatalf("parse-error response is not JSON: %v (%s)", err, got)
	}
	if resp.Error == nil || resp.Error.Code != -32700 {
		t.Fatalf("error = %+v, want code -32700", resp.Error)
	}
	if string(resp.ID) != "null" {
		t.Fatalf("id = %s, want null", resp.ID)
	}

	// The malformed line was not forwarded: the next thing the
	// upstream sees is a later valid request.
	h.send(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	if got := readLine(t, h.upstreamIn); !strings.Contains(got, `"ping"`) {
		t.Fatalf("upstream first saw %s, want the ping request", got)
	}
}

func TestUpstreamCloseFailsPendingCall(t *testing.T) {
	h := newHarness(t)

	h.send(t, `{"jsonrpc":"2.0","id":42,"method":"tools/call","params":{"name":"slow","arguments":{}}}`)
	_ = readLine(t, h.upstreamIn)

	// Upstream dies without responding.
	_ = h.toClient.Close()

	got := readLine(t, h.fromProxy)
	var resp struct {
		ID    int       `json:"id"`
		Error *rpcError `json:"error"`
	}
	if err := json.Unmarshal([]byte(got), &resp); err != nil {
		t.Fatalf("synthesized response is not JSON: %v (%s)", err, got)
	}
	if resp.ID != 42 || resp.Error == nil || resp.Error.Code != -32000 {
		t.Fatalf("synthesized response = %s, want id 42 code -32000", got)
	}

	select {
	case err := <-h.serveErr:
		if err == nil || !strings.Contains(err.Error(), "upstream closed") {
			t.Fatalf("Serve error = %v, want upstream closed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after upstream close")
	}

	spans := h.spans.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error {
		t.Fatalf("spans = %v, want one error span", spans)
	}
}

// BenchmarkProxyForward measures in-process forwarding cost of one
// tools/call round trip through the proxy with a fake upstream. It
// is a regression check, not the DESIGN.md overhead claim; that
// needs bench/overhead.sh against a fixture server (later slice).
func BenchmarkProxyForward(b *testing.B) {
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()
	upstreamInR, upstreamInW := io.Pipe()
	upstreamOutR, upstreamOutW := io.Pipe()
	defer func() {
		_ = clientInW.Close()
		_ = upstreamOutW.Close()
		_ = clientOutR.Close()
		_ = upstreamInR.Close()
	}()

	p := &Proxy{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = p.Serve(ctx, clientInR, clientOutW, upstreamOutR, upstreamInW) }()

	// Fake upstream: answer every request with a fixed result.
	go func() {
		sc := bufio.NewScanner(upstreamInR)
		for sc.Scan() {
			var env envelope
			if err := json.Unmarshal(sc.Bytes(), &env); err != nil || !env.isRequest() {
				continue
			}
			resp := `{"jsonrpc":"2.0","id":` + string(env.ID) + `,"result":{"content":[{"type":"text","text":"ok"}]}}`
			_, _ = io.WriteString(upstreamOutW, resp+"\n")
		}
	}()

	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"x":"` +
		strings.Repeat("a", 1024) + `"}}}` + "\n"
	reader := bufio.NewReader(clientOutR)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := io.WriteString(clientInW, req); err != nil {
			b.Fatal(err)
		}
		if _, err := reader.ReadString('\n'); err != nil {
			b.Fatal(err)
		}
	}
}
