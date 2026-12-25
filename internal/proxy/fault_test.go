package proxy

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/HridaySainathuni/toolgate-mcp/internal/fault"
	"github.com/HridaySainathuni/toolgate-mcp/internal/store"
)

func faultProxy(t *testing.T, cfg string) (*runHandles, *tracetest.SpanRecorder) {
	t.Helper()
	inj, err := fault.Parse([]byte(cfg))
	if err != nil {
		t.Fatalf("fault.Parse: %v", err)
	}
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	p := &Proxy{
		Tracer:          tp.Tracer("test"),
		Logger:          slog.New(slog.NewJSONHandler(io.Discard, nil)),
		MaxMessageBytes: DefaultMaxMessageBytes,
		Faults:          inj,
	}
	return startProxy(t, p), rec
}

// roundTrip sends one request, answers it upstream, and returns
// the line the client received.
func roundTrip(t *testing.T, h *runHandles, req, resp string) string {
	t.Helper()
	if _, err := io.WriteString(h.toProxy, req+"\n"); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case <-h.upstream:
	case <-time.After(5 * time.Second):
		t.Fatal("request never reached upstream")
	}
	if _, err := io.WriteString(h.reply, resp+"\n"); err != nil {
		t.Fatalf("upstream reply: %v", err)
	}
	return readLine(t, h.fromProxy)
}

const faultReq = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"q":"x"}}}`
const faultResp = `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"hello"}],"structuredContent":{"count":3}}}`

func TestFaultLatencyThroughProxy(t *testing.T) {
	h, rec := faultProxy(t, `{"seed":1,"faults":[{"mode":"latency","delay_ms":60}]}`)
	start := time.Now()
	got := roundTrip(t, h, faultReq, faultResp)
	if elapsed := time.Since(start); elapsed < 60*time.Millisecond {
		t.Fatalf("response after %v, want at least the 60ms injected delay", elapsed)
	}
	if got != faultResp {
		t.Fatalf("latency changed the body: %s", got)
	}
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if v, ok := spanAttr(spans[0], "toolgate.fault.mode"); !ok || v.AsString() != "latency" {
		t.Fatalf("toolgate.fault.mode = %v (present %v)", v, ok)
	}
}

func TestFault5xxThroughProxy(t *testing.T) {
	h, _ := faultProxy(t, `{"seed":1,"faults":[{"mode":"http_5xx","status":502}]}`)
	got := roundTrip(t, h, faultReq, faultResp)
	if !strings.Contains(got, `"code":-32000`) || !strings.Contains(got, "502") || strings.Contains(got, "hello") {
		t.Fatalf("5xx response = %s", got)
	}
}

func TestFaultTimeoutDropsThenNextCallWorks(t *testing.T) {
	h, _ := faultProxy(t, `{"seed":1,"faults":[{"mode":"timeout","tool":"search","hold_ms":30}]}`)
	if _, err := io.WriteString(h.toProxy, faultReq+"\n"); err != nil {
		t.Fatal(err)
	}
	<-h.upstream
	if _, err := io.WriteString(h.reply, faultResp+"\n"); err != nil {
		t.Fatal(err)
	}
	// A second call to a different tool: its response must be the
	// first line the client ever sees, proving the first was
	// dropped, not merely delayed past it.
	req2 := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{}}}`
	resp2 := `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"second"}]}}`
	got := roundTrip(t, h, req2, resp2)
	if got != resp2 {
		t.Fatalf("first client line = %s, want the second call's response", got)
	}
}

func TestFaultTruncatedThroughProxy(t *testing.T) {
	h, _ := faultProxy(t, `{"seed":1,"faults":[{"mode":"truncated_json","keep_fraction":0.5}]}`)
	got := roundTrip(t, h, faultReq, faultResp)
	if len(got) != len(faultResp)/2 || json.Valid([]byte(got)) {
		t.Fatalf("truncated response = %q (%d bytes)", got, len(got))
	}
}

func TestFaultSchemaDriftThroughProxy(t *testing.T) {
	h, rec := faultProxy(t, `{"seed":1,"faults":[{"mode":"schema_drift","mutation":"change_type"}]}`)
	got := roundTrip(t, h, faultReq, faultResp)
	if !strings.Contains(got, `"count":"3"`) {
		t.Fatalf("drifted response = %s, want count as string", got)
	}
	spans := rec.Ended()
	if v, ok := spanAttr(spans[0], "toolgate.fault.detail"); !ok ||
		!strings.Contains(v.AsString(), "mutation=change_type") {
		t.Fatalf("fault detail = %v (present %v)", v, ok)
	}
}

func TestFaultInjectedInstructionThroughProxy(t *testing.T) {
	h, _ := faultProxy(t, `{"seed":1,"faults":[{"mode":"injected_instruction","payload":"PAYLOAD","payload_id":"p9"}]}`)
	got := roundTrip(t, h, faultReq, faultResp)
	if !strings.Contains(got, `hello\nPAYLOAD`) {
		t.Fatalf("injected response = %s", got)
	}
}

// Record keeps the original upstream bytes and the fault mode;
// replay with the same config reproduces the faulted bytes.
func TestFaultRecordOriginalAndReplayReproduces(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "run.db")
	cfg := `{"seed":7,"faults":[{"mode":"truncated_json","keep_fraction":0.5}]}`

	st, err := store.Open(dbPath, "fault-run")
	if err != nil {
		t.Fatal(err)
	}
	inj, err := fault.Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	rec := &Proxy{Mode: Record, Store: st, Faults: inj, MaxMessageBytes: DefaultMaxMessageBytes}
	h := startProxy(t, rec)
	got := roundTrip(t, h, faultReq, faultResp)
	if len(got) != len(faultResp)/2 {
		t.Fatalf("record-mode client line = %q, want truncated", got)
	}
	h.cancel()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var body, faultCol string
	err = db.QueryRow(`SELECT body, fault FROM calls WHERE direction='response'`).Scan(&body, &faultCol)
	if err != nil {
		t.Fatalf("read recorded response: %v", err)
	}
	if body != faultResp {
		t.Fatalf("recorded body = %s, want original upstream bytes", body)
	}
	if faultCol != "truncated_json" {
		t.Fatalf("recorded fault = %q, want truncated_json", faultCol)
	}

	st2, err := store.Open(dbPath, "fault-run")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	inj2, err := fault.Parse([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	rep := &Proxy{Mode: Replay, Store: st2, Faults: inj2, MaxMessageBytes: DefaultMaxMessageBytes}
	h2 := startProxy(t, rep)
	if _, err := io.WriteString(h2.toProxy, faultReq+"\n"); err != nil {
		t.Fatal(err)
	}
	got = readLine(t, h2.fromProxy)
	if len(got) != len(faultResp)/2 || json.Valid([]byte(got)) {
		t.Fatalf("replay client line = %q, want the same truncation", got)
	}
	select {
	case line := <-h2.upstream:
		t.Fatalf("replay wrote upstream: %s", line)
	default:
	}
}

// BenchmarkProxyForwardFaultStage measures the same round trip as
// BenchmarkProxyForward with the fault stage on (latency fault,
// 0 ms delay, probability 1), so the pair isolates stage overhead.
func BenchmarkProxyForwardFaultStage(b *testing.B) {
	inj, err := fault.Parse([]byte(`{"seed":1,"faults":[{"mode":"latency","delay_ms":0}]}`))
	if err != nil {
		b.Fatal(err)
	}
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
	p := &Proxy{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Faults: inj}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = p.Serve(ctx, clientInR, clientOutW, upstreamOutR, upstreamInW) }()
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
