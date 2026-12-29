// Package proxy implements ToolGate's raw JSON-RPC envelope proxy.
//
// The proxy parses each message only far enough to read method, id,
// and, for tools/call, params.name. Everything else is forwarded
// byte-for-byte. See DESIGN.md for why this is not a typed SDK bridge.
package proxy

import "encoding/json"

// envelope is the minimal view of a JSON-RPC message the proxy needs
// for routing, tracing, and logging. Raw fields keep the original
// bytes so ids round-trip exactly (number, string, or null).
type envelope struct {
	Method string          `json:"method"`
	ID     json.RawMessage `json:"id"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// toolCallParams is the slice of tools/call params the proxy reads.
// Arguments stay raw: the policy engine decodes them, and they are
// never logged and never put on spans.
type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// toolResult is the slice of a tools/call result the proxy reads.
type toolResult struct {
	IsError bool `json:"isError"`
}

func parseEnvelope(line []byte) (*envelope, error) {
	var env envelope
	if err := json.Unmarshal(line, &env); err != nil {
		return nil, err
	}
	return &env, nil
}

// isRequest reports whether the message expects a response: it has a
// method and an id.
func (e *envelope) isRequest() bool {
	return e.Method != "" && len(e.ID) > 0
}

// isNotification reports whether the message is a notification: a
// method with no id.
func (e *envelope) isNotification() bool {
	return e.Method != "" && len(e.ID) == 0
}

// isResponse reports whether the message answers an earlier request:
// no method, with a result or an error.
func (e *envelope) isResponse() bool {
	return e.Method == "" && len(e.ID) > 0 && (len(e.Result) > 0 || e.Error != nil)
}

// toolName returns params.name for a tools/call request, else "".
func (e *envelope) toolName() string {
	if e.Method != "tools/call" || len(e.Params) == 0 {
		return ""
	}
	var p toolCallParams
	if err := json.Unmarshal(e.Params, &p); err != nil {
		return ""
	}
	return p.Name
}

// toolArguments returns params.arguments for a tools/call, else nil.
func (e *envelope) toolArguments() json.RawMessage {
	if e.Method != "tools/call" || len(e.Params) == 0 {
		return nil
	}
	var p toolCallParams
	if err := json.Unmarshal(e.Params, &p); err != nil {
		return nil
	}
	return p.Arguments
}

// resultIsError reports whether a response result carries
// isError: true (a tool error, distinct from a JSON-RPC error).
func (e *envelope) resultIsError() bool {
	if len(e.Result) == 0 {
		return false
	}
	var r toolResult
	if err := json.Unmarshal(e.Result, &r); err != nil {
		return false
	}
	return r.IsError
}

// idKey is the pending-request map key for a raw id. The raw bytes
// distinguish 1 from "1", which JSON-RPC treats as different ids.
func idKey(id json.RawMessage) string {
	return string(id)
}
