package harness

import (
	"encoding/json"
	"path"
	"strings"
)

// Decide is the policy's decision for a call of toolID with arguments: the first rule that matches the tool decides
// (a Denylist hit denies, a Sensitive hit asks, a non-empty Allowlist allows a hit and asks otherwise, else the rule's
// Decision), and Default applies when none matches. Argument patterns are globs over the arguments as JSON with
// sorted keys, written with or without a space after ':' and ','.
func (p *Policy) Decide(toolID string, arguments json.RawMessage) string {
	if p == nil {
		return DecisionAllow
	}
	texts := []string{CanonicalJSON(arguments), SpacedJSON(arguments)}
	hit := func(patterns []string) bool {
		for _, pattern := range patterns {
			for _, text := range texts {
				if GlobMatch(pattern, text) {
					return true
				}
			}
		}
		return false
	}
	for _, rule := range p.Rules {
		if !rule.matchesTool(toolID) {
			continue
		}
		switch {
		case hit(rule.Denylist):
			return DecisionDeny
		case hit(rule.Sensitive):
			return DecisionAsk
		case len(rule.Allowlist) > 0:
			if hit(rule.Allowlist) {
				return DecisionAllow
			}
			return DecisionAsk
		}
		return orAllow(rule.Decision)
	}
	return orAllow(p.Default)
}

func orAllow(decision string) string {
	if decision == "" {
		return DecisionAllow
	}
	return decision
}

func (r PolicyRule) matchesTool(toolID string) bool {
	for _, pattern := range r.Tools {
		if GlobMatch(pattern, toolID) {
			return true
		}
	}
	return false
}

// GlobMatch matches name against a shell glob as Python's fnmatchcase: '*' also matches dots and slashes.
func GlobMatch(pattern, name string) bool {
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
				if GlobMatch(pattern, name[i:]) {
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
			if end < 0 {
				if name == "" || name[0] != '[' {
					return false
				}
				pattern, name = pattern[1:], name[1:]
				continue
			}
			if name == "" {
				return false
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
