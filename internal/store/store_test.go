package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "run.db")
	s, err := Open(path, "test-run")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

func TestHashCanonical(t *testing.T) {
	a, err := HashRequest("tools/call", json.RawMessage(
		`{"name":"echo","arguments":{"x":1.0,"y":[2,3]},"_meta":{"traceparent":"00-a-b-01"}}`))
	if err != nil {
		t.Fatal(err)
	}
	// Key order, number spelling, and trace context must not matter.
	b, err := HashRequest("tools/call", json.RawMessage(
		`{"_meta":{"traceparent":"00-c-d-01"},"arguments":{"y":[2.0,3e0],"x":1},"name":"echo"}`))
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("canonical hashes differ:\n%s\n%s", a, b)
	}
	// A different argument or method must differ.
	c, _ := HashRequest("tools/call", json.RawMessage(`{"name":"echo","arguments":{"x":2,"y":[2,3]}}`))
	if c == a {
		t.Fatal("different arguments hashed alike")
	}
	d, _ := HashRequest("tools/list", json.RawMessage(`{"name":"echo","arguments":{"x":1,"y":[2,3]}}`))
	if d == a {
		t.Fatal("different methods hashed alike")
	}
	if _, err := HashRequest("tools/call", json.RawMessage(`{bad`)); err == nil {
		t.Fatal("invalid params hashed without error")
	}
}

func TestRecordLookupAndMiss(t *testing.T) {
	s, path := openTemp(t)
	ctx := context.Background()
	hash, _ := HashRequest("tools/call", json.RawMessage(`{"name":"echo","arguments":{"x":1}}`))

	if _, err := s.LookupResponse(ctx, hash, 0); !errors.Is(err, ErrMiss) {
		t.Fatalf("lookup before record err = %v, want ErrMiss", err)
	}

	req := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"x":1}}}`)
	resp1 := []byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"one"}]}}`)
	resp2 := []byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"two"}]}}`)
	for _, e := range []Entry{
		{Direction: Request, Method: "tools/call", ToolName: "echo", RequestHash: hash, Body: req},
		{Direction: Response, Method: "tools/call", ToolName: "echo", RequestHash: hash, Body: resp1},
		{Direction: Response, Method: "tools/call", ToolName: "echo", RequestHash: hash, Body: resp2},
	} {
		if err := s.Record(ctx, e); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}

	// Repeated identical requests replay recordings in order.
	got0, err := s.LookupResponse(ctx, hash, 0)
	if err != nil || string(got0) != string(resp1) {
		t.Fatalf("occurrence 0 = %s, %v; want first response", got0, err)
	}
	got1, err := s.LookupResponse(ctx, hash, 1)
	if err != nil || string(got1) != string(resp2) {
		t.Fatalf("occurrence 1 = %s, %v; want second response", got1, err)
	}
	if _, err := s.LookupResponse(ctx, hash, 2); !errors.Is(err, ErrMiss) {
		t.Fatalf("occurrence 2 err = %v, want ErrMiss", err)
	}

	// Survives reopen (restart).
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path, "test-run")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = s2.Close() }()
	got, err := s2.LookupResponse(ctx, hash, 0)
	if err != nil || string(got) != string(resp1) {
		t.Fatalf("after reopen = %s, %v", got, err)
	}
	if n, err := s2.Count(ctx, Response); err != nil || n != 2 {
		t.Fatalf("response count = %d, %v; want 2", n, err)
	}
}

func TestRecordValidation(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	if err := s.Record(ctx, Entry{Direction: "sideways", RequestHash: "h"}); err == nil {
		t.Fatal("bad direction recorded without error")
	}
	if err := s.Record(ctx, Entry{Direction: Request}); err == nil {
		t.Fatal("empty hash recorded without error")
	}
}
