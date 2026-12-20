package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/HridaySainathuni/toolgate-mcp/internal/store"
)

// Mode selects the record/replay stage. Off is a pass-through.
type Mode int

const (
	Off Mode = iota
	Record
	Replay
)

func (m Mode) String() string {
	switch m {
	case Record:
		return "record"
	case Replay:
		return "replay"
	default:
		return "off"
	}
}

// DefaultMaxMessageBytes caps one newline-delimited message in each
// direction. DESIGN.md sets 4 MiB for requests; the skeleton applies
// the same cap upstream until the HTTP transport lands with its own
// response limit.
const DefaultMaxMessageBytes = 4 << 20

// ErrUpstreamClosed is returned by Serve when the upstream side
// closes. Pending requests first get a synthesized JSON-RPC error.
var ErrUpstreamClosed = errors.New("proxy: upstream closed")

// Proxy forwards newline-delimited JSON-RPC between one downstream
// client and one upstream MCP server over stdio-shaped streams,
// tracing each request. The zero value is usable; nil fields take
// defaults in New.
type Proxy struct {
	Tracer          trace.Tracer
	Logger          *slog.Logger
	MaxMessageBytes int
	// Mode and Store wire the record/replay stage. Record forwards
	// and stores; Replay answers from the store and never writes
	// upstream, and a miss is a hard JSON-RPC error (DESIGN.md).
	Mode  Mode
	Store *store.Store
}

func New() *Proxy {
	return &Proxy{
		Tracer:          otel.Tracer("github.com/HridaySainathuni/toolgate-mcp/internal/proxy"),
		Logger:          slog.Default(),
		MaxMessageBytes: DefaultMaxMessageBytes,
	}
}

type pendingCall struct {
	span   trace.Span
	method string
	tool   string
	hash   string
	start  time.Time
}

type session struct {
	p *Proxy

	clientOut   io.Writer
	upstreamOut io.Writer
	clientMu    sync.Mutex
	upstreamMu  sync.Mutex

	mu      sync.Mutex
	pending map[string]*pendingCall
	// replaySeen counts replayed occurrences per request hash so
	// repeated identical requests replay recordings in order.
	replaySeen map[string]int
	replayMiss int
}

// Serve pumps messages in both directions until the client closes
// its input (clean return, nil), the upstream closes
// (ErrUpstreamClosed, after failing any pending requests), the
// context is cancelled, or a write fails.
//
// Serve does not own the streams: it never closes them. Callers
// unblock a stuck direction by closing the underlying pipes or
// killing the upstream process.
func (p *Proxy) Serve(ctx context.Context, clientIn io.Reader, clientOut io.Writer, upstreamIn io.Reader, upstreamOut io.Writer) error {
	if p.Tracer == nil {
		p.Tracer = otel.Tracer("github.com/HridaySainathuni/toolgate-mcp/internal/proxy")
	}
	if p.Logger == nil {
		p.Logger = slog.Default()
	}
	if p.MaxMessageBytes <= 0 {
		p.MaxMessageBytes = DefaultMaxMessageBytes
	}
	s := &session{
		p:           p,
		clientOut:   clientOut,
		upstreamOut: upstreamOut,
		pending:     make(map[string]*pendingCall),
		replaySeen:  make(map[string]int),
	}

	errc := make(chan error, 2)
	go func() { errc <- s.pumpClient(ctx, clientIn) }()
	go func() { errc <- s.pumpUpstream(ctx, upstreamIn) }()

	select {
	case <-ctx.Done():
		s.failPending(ctx.Err())
		return ctx.Err()
	case err := <-errc:
		return err
	}
}

func (s *session) scanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), s.p.MaxMessageBytes)
	return sc
}

// pumpClient forwards client -> upstream, starting a span per
// request. A clean client EOF ends the session with nil.
func (s *session) pumpClient(ctx context.Context, in io.Reader) error {
	sc := s.scanner(in)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		if len(line) == 0 {
			continue
		}
		env, err := parseEnvelope(line)
		if err != nil {
			// A malformed client message never reaches the
			// upstream; answer with a JSON-RPC parse error.
			s.p.Logger.Warn("malformed client message", "error", err.Error())
			if werr := s.writeClient(errorResponse(nil, -32700, "parse error")); werr != nil {
				return werr
			}
			continue
		}

		if env.isRequest() {
			_, span := s.startSpan(ctx, env)
			hash := ""
			if s.p.Mode != Off && s.p.Store != nil {
				h, herr := store.HashRequest(env.Method, env.Params)
				if herr != nil {
					span.RecordError(herr)
					span.SetStatus(codes.Error, "record/replay hash failed")
					span.End()
					if werr := s.writeClient(errorResponse(env.ID, -32602, "record/replay: cannot hash request params")); werr != nil {
						return werr
					}
					continue
				}
				hash = h
			}
			if s.p.Mode == Replay && s.p.Store != nil {
				if err := s.replay(ctx, env, span, hash); err != nil {
					return err
				}
				continue
			}
			if s.p.Mode == Record && s.p.Store != nil {
				if err := s.p.Store.Record(ctx, store.Entry{
					Direction: store.Request, Method: env.Method,
					ToolName: env.toolName(), RequestHash: hash, Body: line,
				}); err != nil {
					s.p.Logger.Warn("record request failed", "error", err.Error())
				}
			}
			s.mu.Lock()
			s.pending[idKey(env.ID)] = &pendingCall{
				span:   span,
				method: env.Method,
				tool:   env.toolName(),
				hash:   hash,
				start:  time.Now(),
			}
			s.mu.Unlock()
			if err := s.writeUpstream(line); err != nil {
				pc := s.takePending(env.ID)
				span.RecordError(err)
				span.SetStatus(codes.Error, "upstream write failed")
				span.End()
				dur := time.Duration(0)
				if pc != nil {
					dur = time.Since(pc.start)
				}
				s.logCall(env.Method, env.toolName(), dur, err)
				return fmt.Errorf("proxy: write to upstream: %w", err)
			}
			continue
		}

		if env.isNotification() {
			_, span := s.startSpan(ctx, env)
			err := s.writeUpstream(line)
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "upstream write failed")
			}
			span.End()
			s.logCall(env.Method, env.toolName(), 0, err)
			if err != nil {
				return fmt.Errorf("proxy: write to upstream: %w", err)
			}
			continue
		}

		// A response from the client (answering a server-initiated
		// request) or anything else: forward untouched.
		if err := s.writeUpstream(line); err != nil {
			return fmt.Errorf("proxy: write to upstream: %w", err)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("proxy: read from client: %w", err)
	}
	return nil
}

// pumpUpstream forwards upstream -> client, ending the span of the
// request each response answers.
func (s *session) pumpUpstream(ctx context.Context, in io.Reader) error {
	sc := s.scanner(in)
	for sc.Scan() {
		line := append([]byte(nil), sc.Bytes()...)
		if len(line) == 0 {
			continue
		}
		env, err := parseEnvelope(line)
		if err != nil {
			// Forward malformed upstream bytes untouched. Fault
			// injection (Milestone 4) deliberately produces
			// these; the proxy must not repair them.
			s.p.Logger.Warn("malformed upstream message, forwarding as-is", "error", err.Error())
			if werr := s.writeClient(line); werr != nil {
				return werr
			}
			continue
		}

		if env.isResponse() {
			if pc := s.takePending(env.ID); pc != nil {
				if s.p.Mode == Record && s.p.Store != nil && pc.hash != "" {
					latency := float64(time.Since(pc.start).Microseconds()) / 1000.0
					if err := s.p.Store.Record(ctx, store.Entry{
						Direction: store.Response, Method: pc.method,
						ToolName: pc.tool, RequestHash: pc.hash, Body: line,
						LatencyMS: &latency,
					}); err != nil {
						s.p.Logger.Warn("record response failed", "error", err.Error())
					}
				}
				s.finishCall(pc, env)
			}
		}
		// Server-initiated requests and notifications are
		// forwarded untouched.
		if err := s.writeClient(line); err != nil {
			return fmt.Errorf("proxy: write to client: %w", err)
		}
	}
	if err := sc.Err(); err != nil {
		s.failPending(err)
		return fmt.Errorf("proxy: read from upstream: %w", err)
	}
	s.failPending(ErrUpstreamClosed)
	return ErrUpstreamClosed
}

// replay answers one request from the store. It never writes
// upstream. A miss returns a clear JSON-RPC error naming method,
// tool, and hash (never argument values) and counts in the log.
func (s *session) replay(ctx context.Context, env *envelope, span trace.Span, hash string) error {
	start := time.Now()
	s.mu.Lock()
	occurrence := s.replaySeen[hash]
	s.replaySeen[hash]++
	s.mu.Unlock()

	body, err := s.p.Store.LookupResponse(ctx, hash, occurrence)
	if err != nil {
		s.mu.Lock()
		s.replayMiss++
		misses := s.replayMiss
		s.mu.Unlock()
		msg := store.DescribeMiss(env.Method, env.toolName(), hash, occurrence)
		span.SetAttributes(attribute.Bool("toolgate.replay.hit", false))
		span.SetStatus(codes.Error, msg)
		span.End()
		s.p.Logger.Warn("toolgate replay miss",
			"method", env.Method, "tool", env.toolName(),
			"hash", hash, "occurrence", occurrence, "misses", misses)
		return s.writeClient(errorResponse(env.ID, -32001, msg))
	}
	// Recorded bytes carry the original id; answer under the
	// current request id, everything else byte-identical.
	out, err := rewriteID(body, env.ID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "recorded response is malformed")
		span.End()
		return s.writeClient(errorResponse(env.ID, -32001,
			"replay: recorded response for hash "+hash+" is malformed; upstream was not called"))
	}
	span.SetAttributes(attribute.Bool("toolgate.replay.hit", true))
	span.End()
	s.logCall(env.Method, env.toolName(), time.Since(start), nil)
	return s.writeClient(out)
}

// rewriteID replaces the id field of a recorded response, keeping
// every other field's raw bytes.
func rewriteID(body []byte, id json.RawMessage) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	if string(fields["id"]) == string(id) {
		return body, nil // byte-identical replay
	}
	fields["id"] = id
	return json.Marshal(fields)
}

func (s *session) startSpan(ctx context.Context, env *envelope) (context.Context, trace.Span) {
	name := "toolgate." + env.Method
	if env.Method == "tools/call" {
		name = "toolgate.call"
	}
	attrs := []attribute.KeyValue{
		attribute.String("toolgate.method", env.Method),
	}
	if tool := env.toolName(); tool != "" {
		attrs = append(attrs, attribute.String("toolgate.tool.name", tool))
	}
	if env.isNotification() {
		attrs = append(attrs, attribute.Bool("toolgate.notification", true))
	}
	return s.p.Tracer.Start(ctx, name, trace.WithAttributes(attrs...))
}

func (s *session) finishCall(pc *pendingCall, env *envelope) {
	dur := time.Since(pc.start)
	if env.Error != nil {
		pc.span.SetAttributes(attribute.Int("toolgate.error.code", env.Error.Code))
		pc.span.SetStatus(codes.Error, env.Error.Message)
		s.logCall(pc.method, pc.tool, dur, fmt.Errorf("json-rpc error %d: %s", env.Error.Code, env.Error.Message))
	} else {
		if env.resultIsError() {
			pc.span.SetAttributes(attribute.Bool("toolgate.tool.is_error", true))
		}
		s.logCall(pc.method, pc.tool, dur, nil)
	}
	pc.span.End()
}

// failPending answers every in-flight request with a JSON-RPC error
// and ends its span. Used when the upstream dies mid-call so the
// client is never left waiting on a response that cannot come.
func (s *session) failPending(cause error) {
	s.mu.Lock()
	pending := s.pending
	s.pending = make(map[string]*pendingCall)
	s.mu.Unlock()

	for id, pc := range pending {
		pc.span.RecordError(cause)
		pc.span.SetStatus(codes.Error, "upstream closed before responding")
		pc.span.End()
		s.logCall(pc.method, pc.tool, time.Since(pc.start), cause)
		// Best effort: the client may already be gone.
		_ = s.writeClient(errorResponse(json.RawMessage(id), -32000, "upstream closed before responding"))
	}
}

func (s *session) takePending(id json.RawMessage) *pendingCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	pc := s.pending[idKey(id)]
	delete(s.pending, idKey(id))
	return pc
}

// logCall emits one structured line per completed call. Argument and
// result values are never logged.
func (s *session) logCall(method, tool string, dur time.Duration, err error) {
	attrs := []any{
		"method", method,
		"duration_ms", float64(dur.Microseconds()) / 1000.0,
	}
	if tool != "" {
		attrs = append(attrs, "tool", tool)
	}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
		s.p.Logger.Warn("toolgate call failed", attrs...)
		return
	}
	s.p.Logger.Info("toolgate call", attrs...)
}

func (s *session) writeClient(line []byte) error {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	return writeLine(s.clientOut, line)
}

func (s *session) writeUpstream(line []byte) error {
	s.upstreamMu.Lock()
	defer s.upstreamMu.Unlock()
	return writeLine(s.upstreamOut, line)
}

func writeLine(w io.Writer, line []byte) error {
	if _, err := w.Write(line); err != nil {
		return err
	}
	_, err := w.Write([]byte("\n"))
	return err
}

func errorResponse(id json.RawMessage, code int, message string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	resp := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   *rpcError       `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: message},
	}
	b, _ := json.Marshal(resp)
	return b
}
