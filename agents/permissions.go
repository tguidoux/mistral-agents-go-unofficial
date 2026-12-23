package agents

import (
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/tguidoux/mistralai-agents-go/internal/pyfmt"
)

// Permissions mirror vibe_agents.sdk.authoring.permissions and the PermissionRule checks of settings_rules.

// PermissionDecision is "allow", "deny" or "ask".
type PermissionDecision string

// The permission decisions.
const (
	PermissionAllow PermissionDecision = "allow"
	PermissionDeny  PermissionDecision = "deny"
	PermissionAsk   PermissionDecision = "ask"
)

// PermissionRule decides the calls of the tools it matches. Tools are glob patterns of stable tool IDs
// ("<namespace>.<name>"). In the matching rule, a Denylist hit denies, a Sensitive hit asks, a non-empty Allowlist
// allows or asks, and otherwise Decision applies.
type PermissionRule struct {
	Tools     []string           `json:"tools"`
	Decision  PermissionDecision `json:"decision"`
	Allowlist []string           `json:"allowlist"`
	Denylist  []string           `json:"denylist"`
	Sensitive []string           `json:"sensitive"`
}

// PermissionPolicy decides each tool call: the first rule that matches the tool wins, and Default applies when none
// does.
type PermissionPolicy struct {
	Default PermissionDecision `json:"default"`
	Rules   []PermissionRule   `json:"rules"`
}

// clone is a deep copy of p, or nil.
func (p *PermissionPolicy) clone() *PermissionPolicy {
	if p == nil {
		return nil
	}
	copied := *p
	if p.Rules != nil {
		copied.Rules = make([]PermissionRule, len(p.Rules))
		for i, rule := range p.Rules {
			rule.Tools = slices.Clone(rule.Tools)
			rule.Allowlist = slices.Clone(rule.Allowlist)
			rule.Denylist = slices.Clone(rule.Denylist)
			rule.Sensitive = slices.Clone(rule.Sensitive)
			copied.Rules[i] = rule
		}
	}
	return &copied
}

// MarshalJSON writes the lists as lists, never null.
func (r PermissionRule) MarshalJSON() ([]byte, error) {
	type plain PermissionRule
	for _, list := range []*[]string{&r.Tools, &r.Allowlist, &r.Denylist, &r.Sensitive} {
		if *list == nil {
			*list = []string{}
		}
	}
	return json.Marshal(plain(r))
}

// MarshalJSON writes rules as a list, never null.
func (p PermissionPolicy) MarshalJSON() ([]byte, error) {
	type plain PermissionPolicy
	if p.Rules == nil {
		p.Rules = []PermissionRule{}
	}
	return json.Marshal(plain(p))
}

func (d PermissionDecision) valid() bool {
	return d == PermissionAllow || d == PermissionDeny || d == PermissionAsk
}

// Validate refuses a rule that cannot match, as Python's PermissionRule does.
func (r PermissionRule) Validate() error {
	label := "PermissionRule for tools " + pyfmt.ListRepr(r.Tools)
	if !r.Decision.valid() {
		return sdkErrorf("%s: decision must be 'allow', 'deny' or 'ask', not %s", label, pyfmt.Repr(string(r.Decision)))
	}
	if len(r.Tools) == 0 {
		return sdkErrorf("%s: tools is empty, so the rule matches no tool call", label)
	}
	for _, pattern := range r.Tools {
		if err := checkPermissionPattern(label, "tools", pattern); err != nil {
			return err
		}
		if !strings.Contains(pattern, ".") && !strings.ContainsAny(pattern, "*?[") {
			return sdkErrorf("%s: tools pattern %s matches no tool. Rules match the stable tool ID "+
				"'<namespace>.<name>', not the name the model sees; for an SDK tool use '%s', or its own namespace "+
				"if it declares one", label, pyfmt.Repr(pattern), "client."+pattern)
		}
	}
	for _, field := range []struct {
		name     string
		patterns []string
	}{{"allowlist", r.Allowlist}, {"denylist", r.Denylist}, {"sensitive", r.Sensitive}} {
		for _, pattern := range field.patterns {
			if err := checkPermissionPattern(label, field.name, pattern); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkPermissionPattern(label, field, pattern string) error {
	if pattern == "" {
		return sdkErrorf("%s: %s pattern %s is empty", label, field, pyfmt.Repr(pattern))
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return sdkErrorf("%s: %s pattern %s is not a valid glob pattern", label, field, pyfmt.Repr(pattern))
	}
	return nil
}

// Validate checks the default and each rule.
func (p PermissionPolicy) Validate() error {
	if !p.Default.valid() {
		return sdkErrorf("PermissionPolicy default must be 'allow', 'deny' or 'ask', not %s", pyfmt.Repr(string(p.Default)))
	}
	for _, rule := range p.Rules {
		if err := rule.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// globMatch matches name against a shell glob, as Python's fnmatchcase: `*` also matches dots and slashes.
func globMatch(pattern, name string) bool {
	return globMatchAt(pattern, name)
}

func globMatchAt(pattern, name string) bool {
	for len(pattern) > 0 {
		switch pattern[0] {
		case '*':
			for len(pattern) > 0 && pattern[0] == '*' {
				pattern = pattern[1:]
			}
			if pattern == "" {
				return true
			}
			for i := 0; i <= len(name); i++ {
				if globMatchAt(pattern, name[i:]) {
					return true
				}
			}
			return false
		case '?':
			if name == "" {
				return false
			}
			pattern, name = pattern[1:], name[1:]
		case '[':
			end := strings.IndexByte(pattern[1:], ']')
			if end < 0 || name == "" {
				if name == "" || name[0] != '[' {
					return false
				}
				pattern, name = pattern[1:], name[1:]
				continue
			}
			class := pattern[1 : end+1]
			negate := strings.HasPrefix(class, "!")
			if negate {
				class = class[1:]
			}
			if matched, _ := path.Match("["+class+"]", name[:1]); matched == negate {
				return false
			}
			pattern, name = pattern[end+2:], name[1:]
		default:
			if name == "" || pattern[0] != name[0] {
				return false
			}
			pattern, name = pattern[1:], name[1:]
		}
	}
	return name == ""
}

func matchesAnyText(pattern string) bool {
	return pattern != "" && strings.Trim(pattern, "*") == ""
}

// AlwaysDenies reports whether policy denies every call to toolID, whatever its arguments.
func (p PermissionPolicy) AlwaysDenies(toolID string) bool {
	for _, rule := range p.Rules {
		if !rule.matchesTool(toolID) {
			continue
		}
		for _, pattern := range rule.Denylist {
			if matchesAnyText(pattern) {
				return true
			}
		}
		if len(rule.Allowlist) > 0 || len(rule.Sensitive) > 0 {
			return false
		}
		return rule.Decision == PermissionDeny
	}
	return p.Default == PermissionDeny
}

// AlwaysAllows reports whether policy runs every call to toolID without asking, whatever its arguments.
func (p PermissionPolicy) AlwaysAllows(toolID string) bool {
	for _, rule := range p.Rules {
		if !rule.matchesTool(toolID) {
			continue
		}
		if len(rule.Denylist) > 0 || len(rule.Sensitive) > 0 {
			return false
		}
		if len(rule.Allowlist) > 0 {
			for _, pattern := range rule.Allowlist {
				if matchesAnyText(pattern) {
					return true
				}
			}
			return false
		}
		return rule.Decision == PermissionAllow
	}
	return p.Default == PermissionAllow
}

func (r PermissionRule) matchesTool(toolID string) bool {
	for _, pattern := range r.Tools {
		if globMatch(pattern, toolID) {
			return true
		}
	}
	return false
}

func checkPermissions(mode PermissionMode, hasPolicy bool) error {
	if hasPolicy && mode != PermissionModeAuto && mode != "" {
		return NewSdkError("A custom permission policy cannot be combined with permission_mode='ask' or 'deny'")
	}
	return nil
}
