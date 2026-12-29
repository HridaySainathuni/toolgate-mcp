package proxy

import (
	"encoding/json"

	"github.com/HridaySainathuni/toolgate-mcp/internal/policy"
)

// policyDeniedResponse is a tool result with isError true, not a
// JSON-RPC protocol error (DESIGN.md): the reason goes back into
// the model's context where it can correct itself.
func policyDeniedResponse(id json.RawMessage, reason string) []byte {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	resp := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": "ToolGate policy denied this call: " + reason},
			},
			"isError": true,
		},
	}
	b, _ := json.Marshal(resp)
	return b
}

// filterToolList hides tools the policy denies outright from a
// tools/list response. Other result fields keep their raw bytes.
// A response it cannot parse is returned unchanged.
func filterToolList(line []byte, eng *policy.Engine) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return line
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(fields["result"], &result); err != nil {
		return line
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(result["tools"], &tools); err != nil {
		return line
	}
	kept := make([]json.RawMessage, 0, len(tools))
	removed := false
	for _, raw := range tools {
		var tool struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &tool); err == nil && eng.DeniedOutright(tool.Name) {
			removed = true
			continue
		}
		kept = append(kept, raw)
	}
	if !removed {
		return line
	}
	toolsJSON, _ := json.Marshal(kept)
	result["tools"] = toolsJSON
	resultJSON, _ := json.Marshal(result)
	fields["result"] = resultJSON
	out, err := json.Marshal(fields)
	if err != nil {
		return line
	}
	return out
}

// redactResult applies the policy redact rules to a tools/call
// result: text content blocks and every string inside
// structuredContent. It runs before the record store and before
// fault injection, so a secret never reaches disk and a replay
// re-applies faults to already-redacted bytes. Configured fault
// payloads are benchmark data, not secrets, and are not redacted.
func redactResult(line []byte, eng *policy.Engine) []byte {
	if !eng.HasRedaction() {
		return line
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return line
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(fields["result"], &result); err != nil {
		return line
	}
	changed := false
	if raw, ok := result["content"]; ok {
		var blocks []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &blocks); err == nil {
			for _, block := range blocks {
				var text string
				if err := json.Unmarshal(block["text"], &text); err == nil {
					if redacted := eng.Redact(text); redacted != text {
						b, _ := json.Marshal(redacted)
						block["text"] = b
						changed = true
					}
				}
			}
			if changed {
				b, _ := json.Marshal(blocks)
				result["content"] = b
			}
		}
	}
	if raw, ok := result["structuredContent"]; ok {
		var v any
		if err := json.Unmarshal(raw, &v); err == nil {
			if redacted, did := redactValue(v, eng); did {
				b, _ := json.Marshal(redacted)
				result["structuredContent"] = b
				changed = true
			}
		}
	}
	if !changed {
		return line
	}
	resultJSON, _ := json.Marshal(result)
	fields["result"] = resultJSON
	out, err := json.Marshal(fields)
	if err != nil {
		return line
	}
	return out
}

func redactValue(v any, eng *policy.Engine) (any, bool) {
	switch c := v.(type) {
	case string:
		r := eng.Redact(c)
		return r, r != c
	case []any:
		changed := false
		for i, item := range c {
			if nv, did := redactValue(item, eng); did {
				c[i] = nv
				changed = true
			}
		}
		return c, changed
	case map[string]any:
		changed := false
		for k, item := range c {
			if nv, did := redactValue(item, eng); did {
				c[k] = nv
				changed = true
			}
		}
		return c, changed
	default:
		return v, false
	}
}
