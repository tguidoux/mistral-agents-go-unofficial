package agents

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// RemoteMCP mirrors vibe_agents.sdk.authoring.contracts.RemoteMCP and the MCP source checks of mcp_sources.

// RemoteMCP is an MCP server the agent reaches over HTTP.
type RemoteMCP struct {
	URL string `json:"url"`
	// AuthHeaderEnvVars maps a header name to the NAME of the environment variable that holds its value.
	AuthHeaderEnvVars map[string]string `json:"auth_header_env_vars"`
	// ModelAccess defaults to "programmatic".
	ModelAccess           ToolModelAccess `json:"model_access"`
	modelAccessSet        bool
	DisabledTools         []string `json:"disabled_tools"`
	StartupTimeoutSeconds float64  `json:"startup_timeout_seconds"`
	ToolTimeoutSeconds    float64  `json:"tool_timeout_seconds"`
	Namespace             *string  `json:"namespace,omitempty"`
	ID                    *string  `json:"id,omitempty"`
	Name                  *string  `json:"name,omitempty"`
}

// RemoteMCPOptions are the optional arguments of NewRemoteMCP; zero values take the defaults.
type RemoteMCPOptions struct {
	AuthHeaderEnvVars     map[string]string
	ModelAccess           ToolModelAccess
	DisabledTools         []string
	StartupTimeoutSeconds float64
	ToolTimeoutSeconds    float64
	Namespace             string
	ID                    string
	Name                  string
}

var (
	httpFieldName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	envVarPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

var credentialPrefixes = []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xoxb", "xoxp", "xoxa", "xoxe"}

// NewRemoteMCP returns a RemoteMCP, or an SdkError that names each problem as Python's "Invalid RemoteMCP: ...".
func NewRemoteMCP(rawURL string, options RemoteMCPOptions) (*RemoteMCP, error) {
	mcp := &RemoteMCP{
		URL:                   strings.TrimSpace(rawURL),
		AuthHeaderEnvVars:     map[string]string{},
		ModelAccess:           ToolAccessProgrammatic,
		DisabledTools:         append([]string{}, options.DisabledTools...),
		StartupTimeoutSeconds: 30,
		ToolTimeoutSeconds:    300,
	}
	var problems []string
	if rawURL == "" {
		problems = append(problems, "url: String should have at least 1 character")
	} else if !isHTTPURL(mcp.URL) {
		problems = append(problems, fmt.Sprintf("url: %s is not an http:// or https:// URL with a host", pyfmt.Repr(rawURL)))
	}
	if options.AuthHeaderEnvVars != nil {
		if problem := checkAuthHeaderEnvVars(options.AuthHeaderEnvVars); problem != "" {
			problems = append(problems, "auth_header_env_vars: "+problem)
		}
		for header, variable := range options.AuthHeaderEnvVars {
			mcp.AuthHeaderEnvVars[header] = variable
		}
	}
	if options.ModelAccess != "" {
		mcp.modelAccessSet = true
		mcp.ModelAccess = options.ModelAccess
		if !options.ModelAccess.valid() {
			problems = append(problems, "model_access: Input should be 'direct', 'programmatic' or 'both'")
		}
	}
	if options.StartupTimeoutSeconds != 0 {
		mcp.StartupTimeoutSeconds = options.StartupTimeoutSeconds
		if options.StartupTimeoutSeconds < 0 {
			problems = append(problems, "startup_timeout_seconds: Input should be greater than 0")
		}
	}
	if options.ToolTimeoutSeconds != 0 {
		mcp.ToolTimeoutSeconds = options.ToolTimeoutSeconds
		if options.ToolTimeoutSeconds < 0 {
			problems = append(problems, "tool_timeout_seconds: Input should be greater than 0")
		}
	}
	for _, field := range []struct {
		name  string
		value string
		into  **string
	}{{"namespace", options.Namespace, &mcp.Namespace}, {"id", options.ID, &mcp.ID}, {"name", options.Name, &mcp.Name}} {
		if field.value != "" {
			value := field.value
			*field.into = &value
		}
	}
	if len(problems) > 0 {
		return nil, NewSdkError("Invalid RemoteMCP: " + strings.Join(problems, "; "))
	}
	return mcp, nil
}

// ModelAccessIsDefault reports whether the server left model_access to its default.
func (m *RemoteMCP) ModelAccessIsDefault() bool { return !m.modelAccessSet }

func isHTTPURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != ""
}

func checkAuthHeaderEnvVars(value map[string]string) string {
	seen := map[string]string{}
	for _, header := range sortedKeys(value) {
		variable := value[header]
		if strings.TrimSpace(header) == "" {
			return "auth_header_env_vars maps a header name to an environment variable name; a header name may not be blank"
		}
		if !httpFieldName.MatchString(header) {
			return fmt.Sprintf("auth_header_env_vars has an invalid header name %s: a header name is an HTTP token "+
				"such as 'Authorization' or 'X-Api-Key', without spaces, colons or other separators", pyfmt.Repr(header))
		}
		if previous, ok := seen[strings.ToLower(header)]; ok && previous != header {
			return fmt.Sprintf("auth_header_env_vars sets the same header twice, as %s and %s; header names are "+
				"case-insensitive", pyfmt.Repr(previous), pyfmt.Repr(header))
		}
		seen[strings.ToLower(header)] = header
		credential := false
		for _, prefix := range credentialPrefixes {
			credential = credential || strings.HasPrefix(variable, prefix)
		}
		if !envVarPattern.MatchString(variable) || credential {
			return fmt.Sprintf("auth_header_env_vars[%s] must be the NAME of an environment variable holding the "+
				"header value, such as 'MY_MCP_TOKEN', never the value itself", pyfmt.Repr(header))
		}
	}
	return ""
}

var sourceIdentifierSeparators = regexp.MustCompile(`[^a-zA-Z0-9_]+`)

func normalizeSourceIdentifier(value string) string {
	normalized := strings.ToLower(strings.Trim(sourceIdentifierSeparators.ReplaceAllString(value, "_"), "_"))
	if normalized == "" {
		return "source"
	}
	return normalized
}

func normalizeCoreToolIdentifier(value string) string {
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

func stringOr(value *string, fallback string) string {
	if value != nil {
		return *value
	}
	return fallback
}

// checkMCPSources refuses MCP sources whose IDs, namespaces or direct tool names collide; programmatic is nil when
// not known.
func checkMCPSources(mcps map[string]*RemoteMCP, programmatic *bool, owner string) error {
	where := ""
	if owner != "" {
		where = owner + ": "
	}
	ids := map[string]string{}
	namespaces := map[string]string{}
	prefixes := map[string]string{}
	for _, key := range sortedKeys(mcps) {
		source := mcps[key]
		if source == nil {
			return sdkErrorf("%sMCP source %s must be an agents.RemoteMCP", where, pyfmt.Repr(key))
		}
		sourceID := stringOr(source.ID, key)
		if previous, ok := ids[sourceID]; ok && previous != key {
			return sdkErrorf("%sMCP sources %s and %s both have id %s; give one of them another id= or leave id unset",
				where, pyfmt.Repr(previous), pyfmt.Repr(key), pyfmt.Repr(sourceID))
		}
		ids[sourceID] = key
		namespace := normalizeCoreToolIdentifier(stringOr(source.Namespace, key))
		if IsReservedNamespace(namespace) {
			return sdkErrorf("%sMCP source %s: namespace %s holds the Harness's or the SDK's own tools; give the "+
				"source another namespace= or key", where, pyfmt.Repr(key), pyfmt.Repr(namespace))
		}
		if previous, ok := namespaces[namespace]; ok && previous != key {
			return sdkErrorf("%sMCP sources %s and %s both put their tools in namespace %s; give one of them another "+
				"namespace= or key", where, pyfmt.Repr(previous), pyfmt.Repr(key), pyfmt.Repr(namespace))
		}
		namespaces[namespace] = key
		direct := source.ModelAccess == ToolAccessDirect || source.ModelAccess == ToolAccessBoth ||
			(programmatic != nil && !*programmatic && source.ModelAccessIsDefault())
		if !direct {
			continue
		}
		prefix := normalizeSourceIdentifier(stringOr(source.Name, key))
		if previous, ok := prefixes[prefix]; ok && previous != key {
			return sdkErrorf("%sMCP sources %s and %s both name their direct tools '%s_<tool>', so a tool both "+
				"servers list would collide; give one of them another name= or key", where, pyfmt.Repr(previous),
				pyfmt.Repr(key), prefix)
		}
		prefixes[prefix] = key
	}
	return nil
}

// refuseToolNamespaces refuses a tool whose namespace holds an MCP source's tools.
func refuseToolNamespaces(tools []Tool, mcps map[string]*RemoteMCP, subagent []string) error {
	sources := map[string]string{}
	for _, key := range sortedKeys(mcps) {
		sources[normalizeCoreToolIdentifier(stringOr(mcps[key].Namespace, key))] = key
	}
	where := ""
	if len(subagent) > 0 {
		where = " in subagent " + pyfmt.Repr(strings.Join(subagent, "/"))
	}
	for _, tool := range tools {
		if source, ok := sources[tool.Namespace()]; ok {
			return sdkErrorf("Tool %s%s: namespace %s holds the tools of MCP source %s; give the tool another "+
				"namespace= or the source another name", pyfmt.Repr(tool.Definition().Name), where,
				pyfmt.Repr(tool.Namespace()), pyfmt.Repr(source))
		}
	}
	return nil
}
