// Package redaction mirrors mistralai.agents.redaction: the redaction policies Agent(redaction=) takes.
//
// A policy is an OperationDataTransformer: Transform returns the value to record, or nil to drop it. An
// AttributeMaskCallback, a (key, value) -> value | nil function, is agents.RedactionPolicy; CallbackRedactionPolicy
// turns one into a policy. Give policies to the agent with agents.WithRedaction(redaction.Policies(...)...) or
// redaction.WithRedaction(...).
package redaction

import (
	"regexp"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// Policy is one way the agent's traces mask secrets and personal data (Python OperationDataTransformer).
type Policy interface {
	// Transform returns the value to record, or nil to drop it.
	Transform(value any) any
}

// DefaultRedactedValue replaces a masked secret (Python DEFAULT_REDACTED_VALUE).
const DefaultRedactedValue = "[REDACTED]"

// The default patterns (Python EMAIL_PATTERN, IPV4_PATTERN, CARD_NUMBER_PATTERN, DEFAULT_TOKEN_PATTERNS,
// DEFAULT_PII_SECRET_PATTERNS).
var (
	// EmailPattern matches an email address.
	EmailPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	// IPv4Pattern matches an IPv4 address.
	IPv4Pattern = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	// CardNumberPattern matches a 13 to 19 digit card number, with optional spaces or dashes.
	CardNumberPattern = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
	// DefaultTokenPatterns match the secret tokens of common services.
	DefaultTokenPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}\b`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{16,}\b`),
		regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
	}
	// DefaultPIISecretPatterns are the personal data and secret patterns RegexRedactionPolicy masks by default.
	DefaultPIISecretPatterns = append([]*regexp.Regexp{EmailPattern, IPv4Pattern, CardNumberPattern},
		DefaultTokenPatterns...)
)

// DefaultSensitiveAttributeKeys are the attribute keys AttributeRedactionPolicy masks by name.
var DefaultSensitiveAttributeKeys = []string{
	"authorization", "api_key", "apikey", "password", "passwd", "secret", "token", "access_token", "refresh_token",
	"client_secret", "private_key", "credit_card", "card_number", "ssn", "cookie", "set-cookie",
}

// DefaultSensitiveAttributeFragments are the key fragments AttributeRedactionPolicy masks.
var DefaultSensitiveAttributeFragments = []string{"secret", "password", "token", "apikey", "api_key", "credential",
	"authorization", "private_key", "credit_card", "card_number"}

// DefaultSafeAttributeKeys are the keys that hold a secret-like name but no secret.
var DefaultSafeAttributeKeys = []string{"token_count", "tokens", "input_tokens", "output_tokens", "total_tokens",
	"has_password", "token_type"}

// RegexRedactionPolicy masks what its patterns match in strings, and in the strings of lists and maps (Python
// RegexRedactionPolicy). With no patterns, it uses DefaultPIISecretPatterns.
type RegexRedactionPolicy struct {
	// Patterns are matched in order; nil for DefaultPIISecretPatterns.
	Patterns []*regexp.Regexp
	// Redacted replaces a match. Default: DefaultRedactedValue.
	Redacted string
}

// NewRegexRedactionPolicy returns a RegexRedactionPolicy masking what patterns match, or the default patterns.
func NewRegexRedactionPolicy(patterns ...*regexp.Regexp) *RegexRedactionPolicy {
	return &RegexRedactionPolicy{Patterns: patterns}
}

// Transform masks the patterns' matches.
func (p *RegexRedactionPolicy) Transform(value any) any {
	replacement := p.Redacted
	if replacement == "" {
		replacement = DefaultRedactedValue
	}
	patterns := p.Patterns
	if patterns == nil {
		patterns = DefaultPIISecretPatterns
	}
	return maskValue(value, patterns, replacement)
}

func maskValue(value any, patterns []*regexp.Regexp, replacement string) any {
	switch v := value.(type) {
	case string:
		for _, pattern := range patterns {
			v = pattern.ReplaceAllString(v, replacement)
		}
		return v
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = maskValue(item, patterns, replacement)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = maskValue(item, patterns, replacement)
		}
		return out
	}
	return value
}

// AttributeRedactionPolicy masks the values of attributes whose key names a secret, and leaves the others (Python
// AttributeRedactionPolicy).
type AttributeRedactionPolicy struct {
	// SensitiveKeys are masked as a whole; nil for DefaultSensitiveAttributeKeys.
	SensitiveKeys []string
	// SensitiveFragments mask a key that contains one; nil for DefaultSensitiveAttributeFragments.
	SensitiveFragments []string
	// SafeKeys are never masked, whatever they contain; nil for DefaultSafeAttributeKeys.
	SafeKeys []string
	// Redacted replaces a masked value. Default: DefaultRedactedValue.
	Redacted string
}

// Transform masks the value when key is sensitive. The key comes from the attribute the value is recorded under;
// TransformAttributes gives it.
func (p *AttributeRedactionPolicy) Transform(value any) any { return value }

// TransformAttributes masks the sensitive values of attributes.
func (p *AttributeRedactionPolicy) TransformAttributes(attributes map[string]any) map[string]any {
	replacement := p.Redacted
	if replacement == "" {
		replacement = DefaultRedactedValue
	}
	out := make(map[string]any, len(attributes))
	for key, value := range attributes {
		if p.IsSensitive(key) {
			out[key] = replacement
			continue
		}
		out[key] = value
	}
	return out
}

// IsSensitive reports whether key names a secret.
func (p *AttributeRedactionPolicy) IsSensitive(key string) bool {
	lowered := strings.ToLower(strings.TrimSpace(key))
	safe := p.SafeKeys
	if safe == nil {
		safe = DefaultSafeAttributeKeys
	}
	for _, candidate := range safe {
		if strings.Contains(lowered, strings.ToLower(candidate)) {
			return false
		}
	}
	keys := p.SensitiveKeys
	if keys == nil {
		keys = DefaultSensitiveAttributeKeys
	}
	for _, candidate := range keys {
		if strings.EqualFold(candidate, lowered) {
			return true
		}
	}
	fragments := p.SensitiveFragments
	if fragments == nil {
		fragments = DefaultSensitiveAttributeFragments
	}
	for _, fragment := range fragments {
		if strings.Contains(lowered, strings.ToLower(fragment)) {
			return true
		}
	}
	return false
}

// CallbackRedactionPolicy is a policy of a (key, value) -> value | nil function (Python CallbackRedactionPolicy,
// which wraps an AttributeMaskCallback).
type CallbackRedactionPolicy struct {
	// Callback returns the value to record, or false to drop it.
	Callback agents.RedactionPolicy
}

// NewCallbackRedactionPolicy returns a CallbackRedactionPolicy of callback.
func NewCallbackRedactionPolicy(callback agents.RedactionPolicy) *CallbackRedactionPolicy {
	return &CallbackRedactionPolicy{Callback: callback}
}

// Transform applies the callback to the value under an empty key.
func (p *CallbackRedactionPolicy) Transform(value any) any {
	if p.Callback == nil {
		return value
	}
	masked, keep := p.Callback("", value)
	if !keep {
		return nil
	}
	return masked
}

// TransformAttributes applies the callback to each attribute.
func (p *CallbackRedactionPolicy) TransformAttributes(attributes map[string]any) map[string]any {
	if p.Callback == nil {
		return attributes
	}
	out := make(map[string]any, len(attributes))
	for key, value := range attributes {
		masked, keep := p.Callback(key, value)
		if keep {
			out[key] = masked
		}
	}
	return out
}

// Policies turns each policy into the agents.RedactionPolicy the agent applies to a trace attribute: the policy
// sees the attribute's key and value, and returns what to record.
func Policies(policies ...Policy) []agents.RedactionPolicy {
	out := make([]agents.RedactionPolicy, 0, len(policies))
	for _, policy := range policies {
		out = append(out, policyAsAgentPolicy(policy))
	}
	return out
}

// WithRedaction is agents.WithRedaction(redaction.Policies(...)). No policies turn redaction off.
func WithRedaction(policies ...Policy) agents.Option {
	return agents.WithRedaction(Policies(policies...)...)
}

func policyAsAgentPolicy(policy Policy) agents.RedactionPolicy {
	return func(key string, value any) (any, bool) {
		if attributes, ok := value.(map[string]any); ok && key == "" {
			return transformAttributes(policy, attributes), true
		}
		if keyed, ok := policy.(interface {
			TransformAttributes(map[string]any) map[string]any
		}); ok && key != "" {
			masked := keyed.TransformAttributes(map[string]any{key: value})
			if _, kept := masked[key]; !kept {
				return nil, false
			}
			return masked[key], true
		}
		masked := policy.Transform(value)
		if masked == nil {
			return nil, false
		}
		return masked, true
	}
}

func transformAttributes(policy Policy, attributes map[string]any) map[string]any {
	if keyed, ok := policy.(interface {
		TransformAttributes(map[string]any) map[string]any
	}); ok {
		return keyed.TransformAttributes(attributes)
	}
	out := make(map[string]any, len(attributes))
	for key, value := range attributes {
		out[key] = policy.Transform(value)
	}
	return out
}
