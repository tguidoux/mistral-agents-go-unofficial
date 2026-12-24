package tests

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/redaction"
)

func TestRegexRedactionPolicyMasksDefaults(t *testing.T) {
	policy := redaction.NewRegexRedactionPolicy()
	assert.Equal(t, "Contact [REDACTED] from [REDACTED] with [REDACTED]",
		policy.Transform("Contact bob@example.com from 10.0.0.1 with sk-abcdefghijklmnopqrstuvwx"))
	assert.Equal(t, []any{"a [REDACTED]", 42}, policy.Transform([]any{"a bob@example.com", 42}))
	assert.Equal(t, map[string]any{"note": "[REDACTED]"}, policy.Transform(map[string]any{"note": "x@y.io"}))
	assert.Equal(t, 7, policy.Transform(7))
}

func TestRegexRedactionPolicyCustomPatterns(t *testing.T) {
	policy := &redaction.RegexRedactionPolicy{Patterns: []*regexp.Regexp{regexp.MustCompile(`cat`)},
		Redacted: "***"}
	assert.Equal(t, "a *** in a ***alog", policy.Transform("a cat in a catalog"))
}

func TestAttributeRedactionPolicy(t *testing.T) {
	policy := &redaction.AttributeRedactionPolicy{}
	masked := policy.TransformAttributes(map[string]any{
		"Authorization": "Bearer x", "api_key": "k", "MY_TOKEN_COUNT": 12, "user": "bob", "db_password": "p",
		"token_type": "bearer",
	})
	assert.Equal(t, "[REDACTED]", masked["Authorization"])
	assert.Equal(t, "[REDACTED]", masked["api_key"])
	assert.Equal(t, "[REDACTED]", masked["db_password"])
	assert.Equal(t, 12, masked["MY_TOKEN_COUNT"], "a safe key is kept")
	assert.Equal(t, "bearer", masked["token_type"])
	assert.Equal(t, "bob", masked["user"])
}

func TestCallbackRedactionPolicy(t *testing.T) {
	policy := redaction.NewCallbackRedactionPolicy(func(key string, value any) (any, bool) {
		if key == "drop" {
			return nil, false
		}
		if key == "secret" {
			return "hidden", true
		}
		return value, true
	})
	masked := policy.TransformAttributes(map[string]any{"drop": 1, "secret": "s", "other": 2})
	assert.Equal(t, map[string]any{"secret": "hidden", "other": 2}, masked)
	dropping := redaction.NewCallbackRedactionPolicy(func(_ string, _ any) (any, bool) { return nil, false })
	assert.Nil(t, dropping.Transform(1), "a dropped value is nil")
}

func TestWithRedactionWiresPolicies(t *testing.T) {
	agent, err := agents.New("mistral-medium-latest", redaction.WithRedaction(
		redaction.NewRegexRedactionPolicy(regexp.MustCompile(`cat`)),
		redaction.NewCallbackRedactionPolicy(func(_ string, value any) (any, bool) { return value, true }),
	))
	require.NoError(t, err)
	policies, set := agent.Redaction()
	require.True(t, set)
	require.Len(t, policies, 2)
	masked, keep := policies[0]("", "a cat")
	assert.True(t, keep)
	assert.Equal(t, "a [REDACTED]", masked)

	masked, keep = policies[0]("", map[string]any{"note": "cat"})
	assert.True(t, keep)
	assert.Equal(t, map[string]any{"note": "[REDACTED]"}, masked)

	// An attribute policy masks by key through the agent's (key, value) callback.
	agent, err = agents.New("mistral-medium-latest", redaction.WithRedaction(&redaction.AttributeRedactionPolicy{}))
	require.NoError(t, err)
	policies, _ = agent.Redaction()
	masked, keep = policies[0]("api_key", "k")
	assert.True(t, keep)
	assert.Equal(t, "[REDACTED]", masked)
	masked, keep = policies[0]("city", "Paris")
	assert.True(t, keep)
	assert.Equal(t, "Paris", masked)
}

func TestRegexRedactionPolicyMasksNestedValues(t *testing.T) {
	policy := redaction.NewRegexRedactionPolicy()
	nested := map[string]any{"list": []any{map[string]any{"ip": "192.168.1.1"}}, "n": 1.5, "b": true, "nil": nil}
	masked := policy.Transform(nested)
	assert.Equal(t, map[string]any{"list": []any{map[string]any{"ip": "[REDACTED]"}}, "n": 1.5, "b": true, "nil": nil}, masked)
	assert.Equal(t, "a [REDACTED] b [REDACTED] c [REDACTED]", policy.Transform(
		"a bob@example.com b 10.0.0.1 c 4111 1111 1111 1111"))
	assert.Equal(t, "gh[pousr]_ token", policy.Transform("gh[pousr]_ token"), "a pattern that does not match is left")
}

func TestAttributeRedactionPolicyCustomLists(t *testing.T) {
	policy := &redaction.AttributeRedactionPolicy{SensitiveKeys: []string{"secret"}, SensitiveFragments: []string{"frag"},
		SafeKeys: []string{"safe"}, Redacted: "***"}
	assert.True(t, policy.IsSensitive("SECRET"))
	assert.True(t, policy.IsSensitive("a-frag-z"))
	assert.False(t, policy.IsSensitive("api_key"), "the default keys no longer apply")
	assert.False(t, policy.IsSensitive("safe-frag"), "a safe key wins")
	assert.Equal(t, "***", policy.TransformAttributes(map[string]any{"secret": "x"})["secret"])
}

func TestPoliciesApplyInOrderThroughTheAgent(t *testing.T) {
	agent, err := agents.New("mistral-medium-latest", redaction.WithRedaction(
		redaction.NewRegexRedactionPolicy(regexp.MustCompile(`cat`)),
		redaction.NewCallbackRedactionPolicy(func(key string, value any) (any, bool) {
			if key == "drop" {
				return nil, false
			}
			return value, true
		}),
	))
	require.NoError(t, err)
	policies, set := agent.Redaction()
	require.True(t, set)
	require.Len(t, policies, 2)
	_, keep := policies[1]("drop", "x")
	assert.False(t, keep, "a callback policy drops a key")
	value, keep := policies[1]("keep", "x")
	assert.True(t, keep)
	assert.Equal(t, "x", value)

	// No policies turn redaction off.
	agent, err = agents.New("mistral-medium-latest", redaction.WithRedaction())
	require.NoError(t, err)
	policies, set = agent.Redaction()
	assert.True(t, set)
	assert.Empty(t, policies)
}
