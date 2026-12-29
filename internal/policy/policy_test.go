package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleYAML = `
version: 1
mode: enforce
default_action: deny
tools:
  - name: read_file
    action: allow
    arguments:
      - path: $.path
        required: true
        deny_regex: '(^|/)\.\.(/|$)'
        max_length: 4096
      - path: $.tags[*]
        max_length: 8
      - path: $.opts.depth
        allow_regex: '^[0-9]$'
  - name: "search_*"
    action: allow
  - name: delete_*
    action: deny
output:
  redact:
    - name: aws-key
      regex: 'AKIA[0-9A-Z]{16}'
`

func mustParse(t *testing.T, s string) *Engine {
	t.Helper()
	cfg, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return NewEngine(cfg)
}

func TestEvaluateRules(t *testing.T) {
	e := mustParse(t, sampleYAML)
	cases := []struct {
		tool, args string
		action     string
		rule       string
		argPath    string
	}{
		{"read_file", `{"path":"/tmp/a.txt"}`, Allow, "read_file", ""},
		{"read_file", `{"path":"../etc/passwd"}`, Deny, "read_file", "$.path"},
		{"read_file", `{"path":"a/../../b"}`, Deny, "read_file", "$.path"},
		{"read_file", `{}`, Deny, "read_file", "$.path"}, // required
		{"read_file", `{"path":"ok","tags":["fine","waytoolongtag"]}`, Deny, "read_file", "$.tags[*]"},
		{"read_file", `{"path":"ok","opts":{"depth":3}}`, Allow, "read_file", ""},
		{"read_file", `{"path":"ok","opts":{"depth":42}}`, Deny, "read_file", "$.opts.depth"},
		{"search_web", `{"q":"x"}`, Allow, "search_*", ""},
		{"delete_file", `{}`, Deny, "delete_*", ""},
		{"unknown_tool", `{}`, Deny, "default", ""},
	}
	for _, c := range cases {
		d := e.Evaluate(c.tool, json.RawMessage(c.args))
		if d.Action != c.action || d.MatchedRule != c.rule || d.ArgPath != c.argPath {
			t.Errorf("%s %s: got %+v, want action=%s rule=%s path=%s",
				c.tool, c.args, d, c.action, c.rule, c.argPath)
		}
		if c.action == Deny && d.Reason == "" {
			t.Errorf("%s %s: deny with no reason", c.tool, c.args)
		}
	}
}

func TestFirstMatchWinsAndDefaultAllow(t *testing.T) {
	e := mustParse(t, `
version: 1
default_action: allow
tools:
  - name: "search_*"
    action: deny
  - name: search_web
    action: allow
`)
	if d := e.Evaluate("search_web", nil); d.Action != Deny || d.MatchedRule != "search_*" {
		t.Errorf("first match should win: %+v", d)
	}
	if d := e.Evaluate("anything", nil); d.Action != Allow || d.MatchedRule != "default" {
		t.Errorf("default allow: %+v", d)
	}
}

func TestAuditModeNeverBlocks(t *testing.T) {
	e := mustParse(t, strings.Replace(sampleYAML, "mode: enforce", "mode: audit", 1))
	d := e.Evaluate("delete_file", nil)
	if d.Action != Allow || !d.WouldDeny || d.Mode != Audit {
		t.Errorf("audit deny: %+v", d)
	}
	if e.DeniedOutright("delete_file") {
		t.Error("audit mode must not hide tools")
	}
}

func TestDeniedOutrightAndFilterToggle(t *testing.T) {
	e := mustParse(t, sampleYAML)
	for tool, want := range map[string]bool{
		"read_file": false, "search_web": false,
		"delete_file": true, "unknown_tool": true, // default deny
	} {
		if got := e.DeniedOutright(tool); got != want {
			t.Errorf("DeniedOutright(%s)=%v want %v", tool, got, want)
		}
	}
	off := mustParse(t, sampleYAML+"\n")
	cfg := off.Config()
	f := false
	cfg.Output.FilterToolList = &f
	if off.DeniedOutright("delete_file") {
		t.Error("filter_tool_list: false must disable hiding")
	}
}

func TestJSONPolicyAndDefaults(t *testing.T) {
	e := mustParse(t, `{"version":1,"tools":[{"name":"ping","action":"allow"}]}`)
	if e.Config().Mode != Enforce || e.Config().DefaultAction != Deny {
		t.Errorf("defaults: %+v", e.Config())
	}
	if d := e.Evaluate("ping", nil); d.Action != Allow {
		t.Errorf("ping: %+v", d)
	}
	if d := e.Evaluate("pong", nil); d.Action != Deny {
		t.Errorf("pong should hit default deny: %+v", d)
	}
}

func TestValidationErrors(t *testing.T) {
	bad := []string{
		`version: 2`,
		"version: 1\nmode: block\n",
		"version: 1\ndefault_action: maybe\n",
		"version: 1\nunknown_key: true\n",
		"version: 1\ntools:\n  - name: 'a*b'\n    action: allow\n",
		"version: 1\ntools:\n  - name: x\n    action: maybe\n",
		"version: 1\ntools:\n  - name: x\n    action: allow\n    arguments:\n      - path: 'path'\n",
		"version: 1\ntools:\n  - name: x\n    action: allow\n    arguments:\n      - path: $.a\n        deny_regex: '(['\n",
		"version: 1\noutput:\n  redact:\n    - name: r\n      regex: '(['\n",
		"version: 1\ntools:\n  - name: x\n    action: allow\n    arguments:\n      - path: $.a[-1]\n",
	}
	for _, s := range bad {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("expected error for %q", s)
		}
	}
}

func TestIndexPathAndRedact(t *testing.T) {
	e := mustParse(t, `
version: 1
tools:
  - name: run
    action: allow
    arguments:
      - path: $.argv[0]
        allow_regex: '^(ls|cat)$'
output:
  redact:
    - name: aws-key
      regex: 'AKIA[0-9A-Z]{16}'
    - name: token
      regex: 'tok_[a-z]+'
      replacement: '[gone]'
`)
	if d := e.Evaluate("run", json.RawMessage(`{"argv":["rm","-rf"]}`)); d.Action != Deny {
		t.Errorf("argv[0] allow_regex: %+v", d)
	}
	if d := e.Evaluate("run", json.RawMessage(`{"argv":["ls"]}`)); d.Action != Allow {
		t.Errorf("argv[0] ok: %+v", d)
	}
	got := e.Redact("key AKIAIOSFODNN7EXAMPLE and tok_abc end")
	want := "key [redacted:aws-key] and [gone] end"
	if got != want {
		t.Errorf("Redact = %q, want %q", got, want)
	}
	if !e.HasRedaction() {
		t.Error("HasRedaction false with rules configured")
	}
}

func TestReloadKeepsOldOnError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yaml")
	good := "version: 1\ntools:\n  - name: ping\n    action: allow\n"
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("version: 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err == nil {
		t.Fatal("reload of bad policy should error")
	}
	if d := e.Evaluate("ping", nil); d.Action != Allow {
		t.Errorf("old policy must stay in force: %+v", d)
	}
	// A good reload swaps.
	if err := os.WriteFile(path, []byte("version: 1\ndefault_action: allow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	if d := e.Evaluate("anything", nil); d.Action != Allow {
		t.Errorf("reloaded policy: %+v", d)
	}
}

func BenchmarkEvaluate(b *testing.B) {
	cfg, err := Parse([]byte(sampleYAML))
	if err != nil {
		b.Fatal(err)
	}
	e := NewEngine(cfg)
	args := json.RawMessage(`{"path":"/tmp/a.txt","tags":["one","two"],"opts":{"depth":2}}`)
	b.ReportAllocs()
	for b.Loop() {
		if d := e.Evaluate("read_file", args); d.Action != Allow {
			b.Fatal(d)
		}
	}
}

func BenchmarkEvaluateDeny(b *testing.B) {
	cfg, err := Parse([]byte(sampleYAML))
	if err != nil {
		b.Fatal(err)
	}
	e := NewEngine(cfg)
	args := json.RawMessage(`{"path":"../etc/passwd"}`)
	b.ReportAllocs()
	for b.Loop() {
		if d := e.Evaluate("read_file", args); d.Action != Deny {
			b.Fatal(d)
		}
	}
}
