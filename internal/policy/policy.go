// Package policy implements ToolGate's policy engine from
// DESIGN.md: one YAML (or JSON) file, first-matching tool rule
// wins, allow/deny with argument constraints, enforce or audit
// mode, tools/list filtering, and output redaction hooks.
//
// Argument values are never logged or returned in a Decision;
// a denial names the tool, the matched rule, and the argument
// path that failed, nothing else.
package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Modes and actions, as written in policy files.
const (
	Enforce = "enforce"
	Audit   = "audit"
	Allow   = "allow"
	Deny    = "deny"
)

// Config is one policy file. Unknown keys are rejected at load.
type Config struct {
	Version       int          `yaml:"version" json:"version"`
	Mode          string       `yaml:"mode,omitempty" json:"mode,omitempty"`
	DefaultAction string       `yaml:"default_action,omitempty" json:"default_action,omitempty"`
	Tools         []ToolRule   `yaml:"tools,omitempty" json:"tools,omitempty"`
	Output        OutputConfig `yaml:"output,omitempty" json:"output,omitempty"`
}

// ToolRule matches a tool name exactly or with a single trailing
// "*" glob. The first matching rule wins.
type ToolRule struct {
	Name      string         `yaml:"name" json:"name"`
	Action    string         `yaml:"action" json:"action"`
	Arguments []ArgumentRule `yaml:"arguments,omitempty" json:"arguments,omitempty"`

	allowRe []*regexp.Regexp
	denyRe  []*regexp.Regexp
	paths   [][]pathStep
}

// ArgumentRule constrains values at one JSONPath-lite path
// ($.a.b, $.a[0], $.a[*]) inside the call arguments.
type ArgumentRule struct {
	Path       string `yaml:"path" json:"path"`
	AllowRegex string `yaml:"allow_regex,omitempty" json:"allow_regex,omitempty"`
	DenyRegex  string `yaml:"deny_regex,omitempty" json:"deny_regex,omitempty"`
	MaxLength  int    `yaml:"max_length,omitempty" json:"max_length,omitempty"`
	Required   bool   `yaml:"required,omitempty" json:"required,omitempty"`
}

// OutputConfig carries the output hooks this slice builds:
// redaction and tools/list filtering. The full sanitizer
// (wrap/strip/cap) is a later slice; see DECISIONS.md.
type OutputConfig struct {
	FilterToolList *bool        `yaml:"filter_tool_list,omitempty" json:"filter_tool_list,omitempty"`
	Redact         []RedactRule `yaml:"redact,omitempty" json:"redact,omitempty"`
}

// RedactRule replaces every match of Regex in tool output text
// with Replacement (default "[redacted:<name>]").
type RedactRule struct {
	Name        string `yaml:"name" json:"name"`
	Regex       string `yaml:"regex" json:"regex"`
	Replacement string `yaml:"replacement,omitempty" json:"replacement,omitempty"`

	re *regexp.Regexp
}

type pathStep struct {
	key      string
	index    int
	wildcard bool
	isIndex  bool
}

// Decision is the outcome for one tools/call. Action is what the
// proxy does (allow forwards, deny blocks); in audit mode Action
// is always allow and WouldDeny carries the enforce outcome.
type Decision struct {
	Action      string
	WouldDeny   bool
	Mode        string
	MatchedRule string // rule name, or "default"
	ArgPath     string // argument path that failed, if any
	Reason      string // plain language, no argument values
}

// Engine holds the current policy and swaps it atomically on
// reload. A failed reload keeps the old policy (DESIGN.md).
type Engine struct {
	cur  atomic.Pointer[Config]
	path string
}

// Load reads and validates a policy file (YAML or JSON; JSON is
// valid YAML, so one strict decoder serves both).
func Load(path string) (*Engine, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("policy: read: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, err
	}
	e := &Engine{path: path}
	e.cur.Store(cfg)
	return e, nil
}

// Reload re-reads the file Load was given. On any error the old
// policy stays in force and the error is returned for logging.
func (e *Engine) Reload() error {
	data, err := os.ReadFile(e.path)
	if err != nil {
		return fmt.Errorf("policy: reload read: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return err
	}
	e.cur.Store(cfg)
	return nil
}

// Parse validates policy bytes. Regexes compile here, at load,
// never on the first request.
func Parse(data []byte) (*Config, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("policy: parse: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// NewEngine wraps an already-validated config (tests, embedding).
func NewEngine(cfg *Config) *Engine {
	e := &Engine{}
	e.cur.Store(cfg)
	return e
}

// Config returns the current policy snapshot.
func (e *Engine) Config() *Config { return e.cur.Load() }

func (c *Config) validate() error {
	if c.Version != 1 {
		return fmt.Errorf("policy: version %d, want 1", c.Version)
	}
	if c.Mode == "" {
		c.Mode = Enforce
	}
	if c.Mode != Enforce && c.Mode != Audit {
		return fmt.Errorf("policy: mode %q, want enforce or audit", c.Mode)
	}
	if c.DefaultAction == "" {
		c.DefaultAction = Deny
	}
	if c.DefaultAction != Allow && c.DefaultAction != Deny {
		return fmt.Errorf("policy: default_action %q, want allow or deny", c.DefaultAction)
	}
	for i := range c.Tools {
		if err := c.Tools[i].validate(); err != nil {
			return fmt.Errorf("policy: tools[%d]: %w", i, err)
		}
	}
	for i := range c.Output.Redact {
		r := &c.Output.Redact[i]
		if r.Name == "" || r.Regex == "" {
			return fmt.Errorf("policy: output.redact[%d]: name and regex are required", i)
		}
		re, err := regexp.Compile(r.Regex)
		if err != nil {
			return fmt.Errorf("policy: output.redact[%d] %s: %w", i, r.Name, err)
		}
		r.re = re
		if r.Replacement == "" {
			r.Replacement = "[redacted:" + r.Name + "]"
		}
	}
	return nil
}

func (t *ToolRule) validate() error {
	if t.Name == "" {
		return fmt.Errorf("name is required")
	}
	if strings.Count(t.Name, "*") > 1 || (strings.Contains(t.Name, "*") && !strings.HasSuffix(t.Name, "*")) {
		return fmt.Errorf("name %q: only a single trailing * glob is supported", t.Name)
	}
	if t.Action != Allow && t.Action != Deny {
		return fmt.Errorf("action %q, want allow or deny", t.Action)
	}
	t.allowRe = make([]*regexp.Regexp, len(t.Arguments))
	t.denyRe = make([]*regexp.Regexp, len(t.Arguments))
	t.paths = make([][]pathStep, len(t.Arguments))
	for i, a := range t.Arguments {
		steps, err := parsePath(a.Path)
		if err != nil {
			return fmt.Errorf("arguments[%d]: %w", i, err)
		}
		t.paths[i] = steps
		if a.MaxLength < 0 {
			return fmt.Errorf("arguments[%d]: max_length must be >= 0", i)
		}
		if a.AllowRegex != "" {
			re, err := regexp.Compile(a.AllowRegex)
			if err != nil {
				return fmt.Errorf("arguments[%d] allow_regex: %w", i, err)
			}
			t.allowRe[i] = re
		}
		if a.DenyRegex != "" {
			re, err := regexp.Compile(a.DenyRegex)
			if err != nil {
				return fmt.Errorf("arguments[%d] deny_regex: %w", i, err)
			}
			t.denyRe[i] = re
		}
	}
	return nil
}

func matchName(pattern, name string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	return pattern == name
}

// parsePath parses $.a.b, $.a[0], $.a[*], and bare $.
func parsePath(p string) ([]pathStep, error) {
	if p == "$" {
		return nil, nil
	}
	if !strings.HasPrefix(p, "$") {
		return nil, fmt.Errorf("path %q must start with $", p)
	}
	rest := p[1:]
	var steps []pathStep
	for len(rest) > 0 {
		switch rest[0] {
		case '.':
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			if end == 0 {
				return nil, fmt.Errorf("path %q: empty key", p)
			}
			steps = append(steps, pathStep{key: rest[:end]})
			rest = rest[end:]
		case '[':
			end := strings.IndexByte(rest, ']')
			if end < 0 {
				return nil, fmt.Errorf("path %q: unclosed [", p)
			}
			inner := rest[1:end]
			if inner == "*" {
				steps = append(steps, pathStep{wildcard: true})
			} else {
				n, err := strconv.Atoi(inner)
				if err != nil || n < 0 {
					return nil, fmt.Errorf("path %q: bad index %q", p, inner)
				}
				steps = append(steps, pathStep{index: n, isIndex: true})
			}
			rest = rest[end+1:]
		default:
			return nil, fmt.Errorf("path %q: unexpected %q", p, rest[:1])
		}
	}
	return steps, nil
}

// lookup walks steps from root, expanding wildcards. Object
// wildcard expansion is sorted by key so decisions are stable.
func lookup(root any, steps []pathStep) []any {
	cur := []any{root}
	for _, st := range steps {
		var next []any
		for _, v := range cur {
			switch {
			case st.wildcard:
				switch c := v.(type) {
				case []any:
					next = append(next, c...)
				case map[string]any:
					keys := make([]string, 0, len(c))
					for k := range c {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						next = append(next, c[k])
					}
				}
			case st.isIndex:
				if arr, ok := v.([]any); ok && st.index < len(arr) {
					next = append(next, arr[st.index])
				}
			default:
				if obj, ok := v.(map[string]any); ok {
					if val, present := obj[st.key]; present {
						next = append(next, val)
					}
				}
			}
		}
		cur = next
		if len(cur) == 0 {
			break
		}
	}
	return cur
}

// valueString is the string a regex or length rule sees: strings
// as-is, everything else as compact JSON.
func valueString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// Evaluate decides one tools/call. arguments is params.arguments
// (may be nil). In audit mode the returned Action is allow and
// WouldDeny reports the enforce outcome.
func (e *Engine) Evaluate(tool string, arguments json.RawMessage) Decision {
	cfg := e.cur.Load()
	d := Decision{Mode: cfg.Mode, Action: Allow, MatchedRule: "default"}
	deny := func(reason, argPath string) Decision {
		d.WouldDeny = true
		d.Reason = reason
		d.ArgPath = argPath
		if cfg.Mode == Enforce {
			d.Action = Deny
		}
		return d
	}
	for i := range cfg.Tools {
		rule := &cfg.Tools[i]
		if !matchName(rule.Name, tool) {
			continue
		}
		d.MatchedRule = rule.Name
		if rule.Action == Deny {
			return deny(fmt.Sprintf("tool %q is denied by policy rule %q", tool, rule.Name), "")
		}
		if len(rule.Arguments) == 0 {
			return d
		}
		var root any = map[string]any{}
		if len(arguments) > 0 {
			if err := json.Unmarshal(arguments, &root); err != nil {
				return deny(fmt.Sprintf("tool %q arguments are not valid JSON", tool), "")
			}
		}
		for j, a := range rule.Arguments {
			vals := lookup(root, rule.paths[j])
			if len(vals) == 0 {
				if a.Required {
					return deny(fmt.Sprintf("tool %q requires argument %s", tool, a.Path), a.Path)
				}
				continue
			}
			for _, v := range vals {
				s := valueString(v)
				if a.MaxLength > 0 && utf8.RuneCountInString(s) > a.MaxLength {
					return deny(fmt.Sprintf("tool %q argument %s exceeds max_length %d", tool, a.Path, a.MaxLength), a.Path)
				}
				if rule.allowRe[j] != nil && !rule.allowRe[j].MatchString(s) {
					return deny(fmt.Sprintf("tool %q argument %s does not match the allowed pattern", tool, a.Path), a.Path)
				}
				if rule.denyRe[j] != nil && rule.denyRe[j].MatchString(s) {
					return deny(fmt.Sprintf("tool %q argument %s matches a denied pattern", tool, a.Path), a.Path)
				}
			}
		}
		return d
	}
	if cfg.DefaultAction == Deny {
		return deny(fmt.Sprintf("tool %q matches no allow rule and default_action is deny", tool), "")
	}
	return d
}

// DeniedOutright reports whether tools/list should hide tool:
// enforce mode only (audit blocks nothing), first match deny or
// default deny. Argument rules do not hide a tool.
func (e *Engine) DeniedOutright(tool string) bool {
	cfg := e.cur.Load()
	if cfg.Mode != Enforce {
		return false
	}
	if cfg.Output.FilterToolList != nil && !*cfg.Output.FilterToolList {
		return false
	}
	for i := range cfg.Tools {
		if matchName(cfg.Tools[i].Name, tool) {
			return cfg.Tools[i].Action == Deny
		}
	}
	return cfg.DefaultAction == Deny
}

// Redact applies every output redact rule to text, in order.
func (e *Engine) Redact(text string) string {
	cfg := e.cur.Load()
	for i := range cfg.Output.Redact {
		r := &cfg.Output.Redact[i]
		text = r.re.ReplaceAllLiteralString(text, r.Replacement)
	}
	return text
}

// HasRedaction reports whether any redact rule is configured, so
// the proxy can skip re-marshalling results it would not change.
func (e *Engine) HasRedaction() bool {
	return len(e.cur.Load().Output.Redact) > 0
}

// Summary is a one-line description for startup logs and
// `toolgate policy check`. No rule contents beyond counts.
func (e *Engine) Summary() string {
	cfg := e.cur.Load()
	return fmt.Sprintf("mode=%s default_action=%s tool_rules=%d redact_rules=%d",
		cfg.Mode, cfg.DefaultAction, len(cfg.Tools), len(cfg.Output.Redact))
}
