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

	"github.com/HridaySainathuni/toolgate-mcp/internal/store"
)

// runProxy drives one Proxy over pipes, returning client-side and
// upstream-side handles. upstreamWrites counts lines the proxy sent
// upstream, proving replay never calls downstream.
type runHandles struct {
	toProxy   *io.PipeWriter
	fromProxy *bufio.Reader
	upstream  chan string
	reply     *io.PipeWriter
	cancel    context.CancelFunc
}

func startProxy(t *testing.T, p *Proxy) *runHandles {
	t.Helper()
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()
	upstreamInR, upstreamInW := io.Pipe()
	upstreamOutR, upstreamOutW := io.Pipe()
	if p.Logger == nil {
		p.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = p.Serve(ctx, clientInR, clientOutW, upstreamOutR, upstreamInW) }()
	h := &runHandles{
		toProxy:   clientInW,
		fromProxy: bufio.NewReader(clientOutR),
		upstream:  make(chan string, 16),
		reply:     upstreamOutW,
		cancel:    cancel,
	}
	go func() {
		sc := bufio.NewScanner(upstreamInR)
		for sc.Scan() {
			h.upstream <- sc.Text()
		}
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

func (h *runHandles) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(h.toProxy, line+"\n"); err != nil {
		t.Fatalf("send: %v", err)
	}
}

func (h *runHandles) expectUpstream(t *testing.T) string {
	t.Helper()
	select {
	case line := <-h.upstream:
		return line
	case <-time.After(5 * time.Second):
		t.Fatal("upstream saw nothing")
		return ""
	}
}

func (h *runHandles) expectNoUpstream(t *testing.T) {
	t.Helper()
	select {
	case line := <-h.upstream:
		t.Fatalf("upstream was called in replay: %s", line)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestRecordThenReplayDownstreamNotCalled(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "run.db")
	st, err := store.Open(dbPath, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"x":1}}}`
	resp := `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"hi"}]}}`

	rec := startProxy(t, &Proxy{Mode: Record, Store: st})
	rec.send(t, req)
	if got := rec.expectUpstream(t); got != req {
		t.Fatalf("record mode forwarded %s, want %s", got, req)
	}
	if _, err := io.WriteString(rec.reply, resp+"\n"); err != nil {
		t.Fatal(err)
	}
	if got := readLine(t, rec.fromProxy); got != resp {
		t.Fatalf("record mode response = %s, want %s", got, resp)
	}
	rec.cancel()

	// Replay the same call under a different id and trace context:
	// canonical hash must still hit, id must be rewritten, and the
	// upstream must see nothing.
	rep := startProxy(t, &Proxy{Mode: Replay, Store: st})
	rep.send(t, `{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"arguments":{"x":1.0},"name":"echo","_meta":{"traceparent":"00-a-b-01"}}}`)
	got := readLine(t, rep.fromProxy)
	if !strings.Contains(got, `"id":99`) || !strings.Contains(got, `"text":"hi"`) {
		t.Fatalf("replay response = %s, want id 99 with recorded result", got)
	}
	rep.expectNoUpstream(t)
}

func TestReplayMismatchIsClearError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "run.db"), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	rep := startProxy(t, &Proxy{Mode: Replay, Store: st})
	rep.send(t, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"echo","arguments":{"x":2}}}`)
	got := readLine(t, rep.fromProxy)
	if !strings.Contains(got, `"id":5`) ||
		!strings.Contains(got, "replay miss") ||
		!strings.Contains(got, `tool \"echo\"`) ||
		!strings.Contains(got, "upstream was not called") {
		t.Fatalf("mismatch response = %s, want clear replay-miss error", got)
	}
	if strings.Contains(got, `"x":2`) {
		t.Fatalf("mismatch error leaked argument values: %s", got)
	}
	rep.expectNoUpstream(t)
}
