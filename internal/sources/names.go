// Package sources runs the capability sources of a local session: remote MCP servers, Mistral connectors (with
// their sign-ins) and skills (Python vibe_agents.sdk.assembly connectors, registry_skills, sandbox_skills and
// workspace_skills, and the harness's mcp, mistral_connectors and skills capability plugins). It gives the harness
// loop the sources' tools, notices, context messages and prompt sections through [harness.Sources].
package sources

import (
	"regexp"
	"strings"
	"unicode"
)

var sourceIdentifierSeparators = regexp.MustCompile(`[^a-zA-Z0-9_]+`)

// NormalizeSourceIdentifier is Python normalize_source_identifier: a source name as a lower-case identifier.
func NormalizeSourceIdentifier(value string) string {
	normalized := strings.ToLower(strings.Trim(sourceIdentifierSeparators.ReplaceAllString(value, "_"), "_"))
	if normalized == "" {
		return "source"
	}
	return normalized
}

// NormalizeCoreToolIdentifier is Python normalize_core_tool_identifier: a name every model and program accepts.
func NormalizeCoreToolIdentifier(value string) string {
	var b strings.Builder
	for _, r := range value {
		if r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '$') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	normalized := b.String()
	if normalized == "" {
		return "_"
	}
	first := normalized[0]
	if first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z' || first == '_' || first == '$' {
		return normalized
	}
	return "_" + normalized
}

// ConnectorNamespace is the namespace of a connector's tools, such as connector_gmail (Python connector_namespace,
// whose str.isalnum keeps every Unicode letter and digit).
func ConnectorNamespace(connectorName string) string {
	var b strings.Builder
	for _, r := range connectorName {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	safe := strings.Trim(b.String(), "_")
	if safe == "" {
		safe = "connector"
	}
	return "connector_" + safe
}
