// Package store implements ToolGate's SQLite record/replay store
// per DESIGN.md: one database file per run, WAL mode, versioned
// schema, canonical request hashing so calls that differ only in
// JSON-RPC id or trace context hit the same recording.
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// SchemaVersion is the current on-disk schema. Migrations are
// forward-only; opening a newer database is an error.
const SchemaVersion = 1

// ErrMiss is returned when replay has no recorded response for a
// request hash (or no further recording for a repeated request).
// DESIGN.md: a miss is a hard error, never a silent live call.
var ErrMiss = errors.New("store: replay miss")

// Direction of a recorded message.
const (
	Request  = "request"
	Response = "response"
)

// Entry is one recorded message.
type Entry struct {
	Direction    string
	Method       string
	ToolName     string
	RequestHash  string
	Body         []byte
	Fault        string
	PolicyAction string
	LatencyMS    *float64
}

// Store is a SQLite-backed record/replay store for one run.
type Store struct {
	db    *sql.DB
	runID string
	mu    sync.Mutex // serializes seq assignment
}

// Open opens or creates the store at path for the given run. An
// empty runID records under "default"; replay reads across runs in
// the file, since one file holds one benchmark run by design.
func Open(path, runID string) (*Store, error) {
	if runID == "" {
		runID = "default"
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1) // WAL plus one writer; seq stays gapless.
	s := &Store{db: db, runID: runID}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	stmts := []string{
		`PRAGMA journal_mode=WAL`,
		`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE IF NOT EXISTS calls (
			id INTEGER PRIMARY KEY,
			run_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			direction TEXT NOT NULL,
			method TEXT NOT NULL,
			tool_name TEXT,
			request_hash TEXT NOT NULL,
			body BLOB NOT NULL,
			fault TEXT,
			policy_action TEXT,
			latency_ms REAL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS calls_hash ON calls(request_hash)`,
	}
	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("store: migrate: %w", err)
		}
	}
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		_, err = s.db.ExecContext(ctx,
			`INSERT INTO meta(key, value) VALUES('schema_version', ?)`, fmt.Sprint(SchemaVersion))
		if err != nil {
			return fmt.Errorf("store: migrate: %w", err)
		}
	case err != nil:
		return fmt.Errorf("store: migrate: %w", err)
	case v != fmt.Sprint(SchemaVersion):
		return fmt.Errorf("store: schema_version %s, this build supports %d", v, SchemaVersion)
	}
	return nil
}

// Record appends one message, assigning the next seq in the run.
func (s *Store) Record(ctx context.Context, e Entry) error {
	if e.Direction != Request && e.Direction != Response {
		return fmt.Errorf("store: direction %q, want request or response", e.Direction)
	}
	if e.RequestHash == "" {
		return errors.New("store: empty request hash")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: record: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var seq int64
	err = tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM calls WHERE run_id = ?`, s.runID).Scan(&seq)
	if err != nil {
		return fmt.Errorf("store: record: %w", err)
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO calls(run_id, seq, direction, method, tool_name, request_hash, body, fault, policy_action, latency_ms, created_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.runID, seq, e.Direction, e.Method, nullStr(e.ToolName), e.RequestHash, e.Body,
		nullStr(e.Fault), nullStr(e.PolicyAction), e.LatencyMS,
		time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("store: record: %w", err)
	}
	return tx.Commit()
}

// LookupResponse returns the occurrence-th (0-based) recorded
// response for a request hash, in recording order. Repeated
// identical requests replay their recordings in order; asking past
// the last one is ErrMiss, not a wrap-around.
func (s *Store) LookupResponse(ctx context.Context, hash string, occurrence int) ([]byte, error) {
	if occurrence < 0 {
		return nil, fmt.Errorf("store: negative occurrence %d", occurrence)
	}
	var body []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT body FROM calls WHERE direction='response' AND request_hash=?
		 ORDER BY id LIMIT 1 OFFSET ?`, hash, occurrence).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: no recorded response for hash %s occurrence %d", ErrMiss, hash, occurrence)
	}
	if err != nil {
		return nil, fmt.Errorf("store: lookup: %w", err)
	}
	return body, nil
}

// Count returns recorded rows for a direction, for reports/tests.
func (s *Store) Count(ctx context.Context, direction string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM calls WHERE direction=?`, direction).Scan(&n)
	return n, err
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// HashRequest is the canonical request hash from DESIGN.md:
// SHA-256 over method plus canonical JSON of params. Object keys
// sort, numbers normalize (1, 1.0, and 1e0 hash alike), and _meta
// objects drop at any depth so trace context never changes the
// hash. The JSON-RPC id is not an input at all.
func HashRequest(method string, params json.RawMessage) (string, error) {
	var canon bytes.Buffer
	canon.WriteString(method)
	canon.WriteByte(0)
	if len(params) == 0 {
		canon.WriteString("null")
	} else {
		dec := json.NewDecoder(bytes.NewReader(params))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return "", fmt.Errorf("store: hash params: %w", err)
		}
		if err := writeCanonical(&canon, v); err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256(canon.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if t {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		// Exact rational normalization: 1.0, 1e0, and 1 all become
		// "1"; 0.10 becomes "1/10". No float precision loss.
		r, ok := new(big.Rat).SetString(t.String())
		if !ok {
			return fmt.Errorf("store: hash number %q", t.String())
		}
		buf.WriteString(r.RatString())
	case string:
		b, _ := json.Marshal(t)
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			if k == "_meta" {
				continue // volatile trace context, per DESIGN.md
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonical(buf, t[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		return fmt.Errorf("store: hash value of type %T", v)
	}
	return nil
}

// DescribeMiss builds the clear replay-mismatch message returned to
// the agent. It names method and tool but never argument values.
func DescribeMiss(method, tool, hash string, occurrence int) string {
	var b strings.Builder
	b.WriteString("replay miss: no recorded response for ")
	b.WriteString(method)
	if tool != "" {
		fmt.Fprintf(&b, " tool %q", tool)
	}
	fmt.Fprintf(&b, " (hash %s, occurrence %d); upstream was not called", hash, occurrence)
	return b.String()
}
