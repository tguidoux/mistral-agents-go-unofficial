package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The model access of an MCP server's tools (Python McpModelAccess).
const (
	AccessDirect       = "direct"
	AccessProgrammatic = "programmatic"
	AccessBoth         = "both"
)

// MCPServer is one remote MCP server of the agent (Python McpHttpSourceConfiguration).
type MCPServer struct {
	// Key is the server's key in the agent's mcps.
	Key string
	// ID, Name and Namespace are the server's, each its key when not set.
	ID, Name, Namespace string
	URL                 string
	// AuthHeaderEnvVars maps a header to the environment variable that holds its value.
	AuthHeaderEnvVars map[string]string
	// ModelAccess is "direct", "programmatic" or "both".
	ModelAccess    string
	DisabledTools  []string
	StartupTimeout time.Duration
	ToolTimeout    time.Duration
}

// The reasons an MCP server's tools are unavailable (Python McpSourceFailureReason).
const (
	reasonCredentialRejected    = "credential_rejected"
	reasonOAuthRequired         = "oauth_required"
	reasonCredentialUnavailable = "credential_unavailable"
	reasonUnreachable           = "unreachable"
	reasonTimeout               = "timeout"
	reasonRequestFailed         = "request_failed"
	reasonInvalidCatalog        = "invalid_catalog"
	// ReasonToolSchemaNotObject is the reason of a notice that leaves out only some of a server's tools.
	ReasonToolSchemaNotObject = "tool_schema_not_object"
)

var unavailableBecause = map[string]string{
	reasonCredentialRejected: "the server rejected the credential",
	reasonOAuthRequired: "the server asks for OAuth sign-in and this source sent no credential; send a token if the " +
		"server takes one, or connect it as a Connector",
	reasonCredentialUnavailable: "its credential is not available",
	reasonUnreachable:           "the server could not be reached",
	reasonTimeout:               "the server did not respond in time",
	reasonRequestFailed:         "the server request failed",
}

// mcpError is an MCP request that failed for a known reason (Python McpSourceUnavailableError and its subclasses).
type mcpError struct {
	reason  string
	message string
}

func (e *mcpError) Error() string { return e.message }

// mcpClientName and mcpClientVersion are what the client says it is (Python mcp DEFAULT_CLIENT_INFO).
const (
	mcpClientName    = "mcp"
	mcpClientVersion = "0.1.0"
)

// mcpProtocolVersion is the protocol version the Python client asks for.
const mcpProtocolVersion = "2025-11-25"

// mcpTool is one tool of a server, as listed.
type mcpTool struct {
	Name         string
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
}

// mcpCatalog is what listing a server returned.
type mcpCatalog struct {
	Tools        []mcpTool
	Instructions string
}

// headerValueLegal reports whether a credential can be sent as a header value (Python _LEGAL_HEADER_VALUE).
func headerValueLegal(value string) bool {
	for _, r := range value {
		if r != '\t' && (r < 0x20 || r == 0x7f || r > 0xff) {
			return false
		}
	}
	return true
}

// resolvedHeaders reads the server's credentials from the environment (Python _resolved_headers).
func (s *MCPServer) resolvedHeaders() (map[string]string, error) {
	resolved := map[string]string{}
	var missing, illegal []string
	for _, header := range sortedKeys(s.AuthHeaderEnvVars) {
		variable := s.AuthHeaderEnvVars[header]
		value := strings.TrimSpace(os.Getenv(variable))
		switch {
		case value == "":
			missing = append(missing, variable)
		case !headerValueLegal(value):
			illegal = append(illegal, variable)
		default:
			resolved[header] = value
		}
	}
	var reasons []string
	if len(missing) > 0 {
		reasons = append(reasons, fmt.Sprintf("%s %s unset or empty here", variablesText(missing),
			plural(missing, "is", "are")))
	}
	if len(illegal) > 0 {
		reasons = append(reasons, fmt.Sprintf("%s %s that cannot be sent as a header", variablesText(illegal),
			plural(illegal, "holds a value", "hold values")))
	}
	if len(reasons) > 0 {
		return nil, &mcpError{reason: reasonCredentialUnavailable, message: fmt.Sprintf("MCP source %s: %s",
			pyfmt.Repr(s.Name), strings.Join(reasons, "; "))}
	}
	return resolved, nil
}

func variablesText(variables []string) string {
	unique := slices.Clone(variables)
	sort.Strings(unique)
	unique = slices.Compact(unique)
	return plural(variables, "environment variable", "environment variables") + " " + strings.Join(unique, ", ")
}

func plural(variables []string, one, several string) string {
	unique := slices.Clone(variables)
	sort.Strings(unique)
	if len(slices.Compact(unique)) > 1 {
		return several
	}
	return one
}

// headerTransport adds the server's credentials to each request and records the credential refusals.
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
	refusal *statusRefusal
}

// statusRefusal is a 401 or 403 answer: the Python client raises on it before reading the body. failedStatus is
// another failed answer, which the Python client turns into a JSON-RPC error.
type statusRefusal struct {
	status        int
	authenticates string
	failedStatus  int
	sessionKnown  bool
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 {
		req = req.Clone(req.Context())
		for header, value := range t.headers {
			req.Header.Set(header, value)
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		if t.refusal.status == 0 {
			t.refusal.status = resp.StatusCode
			t.refusal.authenticates = strings.Join(resp.Header.Values("WWW-Authenticate"), ", ")
		}
	case resp.StatusCode >= 400 && req.Method == http.MethodPost && t.refusal.failedStatus == 0 &&
		!strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "application/json"):
		t.refusal.failedStatus = resp.StatusCode
		t.refusal.sessionKnown = req.Header.Get("Mcp-Session-Id") != ""
	}
	return resp, nil
}

// mcpSession opens a session with the server and runs fn in it (Python _open_mcp_session).
func (s *MCPServer) mcpSession(ctx context.Context, startup time.Duration, fn func(context.Context, *mcp.ClientSession) error) error {
	headers, err := s.resolvedHeaders()
	if err != nil {
		return err
	}
	refusal := &statusRefusal{}
	client := &http.Client{Transport: &headerTransport{base: http.DefaultTransport, headers: headers, refusal: refusal}}
	if len(headers) > 0 {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	transport := &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: client, MaxRetries: -1,
		DisableStandaloneSSE: true}
	connectCtx, cancel := context.WithTimeout(ctx, startup)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: mcpClientName, Version: mcpClientVersion}, nil).
		Connect(connectCtx, transport, &mcp.ClientSessionOptions{ProtocolVersion: mcpProtocolVersion})
	if err != nil {
		return requestError(err, refusal, len(headers) > 0, connectCtx)
	}
	defer session.Close()
	if err := fn(ctx, session); err != nil {
		var known *mcpError
		if errors.As(err, &known) {
			return err
		}
		return requestError(err, refusal, len(headers) > 0, ctx)
	}
	return nil
}

// oauthMetadata matches a Bearer challenge that names its resource metadata (Python _names_oauth_metadata).
var oauthMetadata = regexp.MustCompile(`(?i)(^|,)\s*bearer\b[^,]*\bresource_metadata\s*=`)

// requestError classifies a failed request (Python _request_error).
func requestError(err error, refusal *statusRefusal, sentCredentials bool, ctx context.Context) error {
	if refusal.status != 0 {
		message := fmt.Sprintf("MCP request failed: HTTP %d %s", refusal.status, http.StatusText(refusal.status))
		if refusal.status == http.StatusUnauthorized && oauthMetadata.MatchString(refusal.authenticates) {
			if sentCredentials {
				return &mcpError{reason: reasonCredentialRejected, message: message + "; the server also accepts OAuth sign-in"}
			}
			return &mcpError{reason: reasonOAuthRequired, message: message}
		}
		return &mcpError{reason: reasonCredentialRejected, message: message}
	}
	var netErr net.Error
	var opErr *net.OpError
	switch {
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return &mcpError{reason: reasonUnreachable, message: "MCP request failed: ConnectError"}
	case errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || errors.As(err, &netErr) && netErr.Timeout():
		return &mcpError{reason: reasonTimeout, message: "MCP request failed: ReadTimeout"}
	}
	if refusal.failedStatus != 0 {
		// The Python client answers a failed POST with a JSON-RPC error of its own.
		code := -32603
		if refusal.failedStatus == http.StatusNotFound {
			code = -32601
			if refusal.sessionKnown {
				code = -32600
			}
		}
		return &mcpError{reason: reasonRequestFailed, message: fmt.Sprintf("MCP request failed: McpError %d", code)}
	}
	var wire *jsonrpc.Error
	if errors.As(err, &wire) {
		return &mcpError{reason: reasonRequestFailed, message: fmt.Sprintf("MCP request failed: McpError %d", wire.Code)}
	}
	return err
}

// listTools lists the server's tools (Python StreamableHttpMcpClient.list_tools).
func (s *MCPServer) listTools(ctx context.Context) (mcpCatalog, error) {
	var catalog mcpCatalog
	err := s.mcpSession(ctx, s.StartupTimeout, func(ctx context.Context, session *mcp.ClientSession) error {
		if initialized := session.InitializeResult(); initialized != nil {
			catalog.Instructions = initialized.Instructions
		}
		listCtx, cancel := context.WithTimeout(ctx, s.StartupTimeout)
		defer cancel()
		cursor := ""
		for {
			result, err := session.ListTools(listCtx, &mcp.ListToolsParams{Cursor: cursor})
			if err != nil {
				return err
			}
			for _, tool := range result.Tools {
				input, _ := json.Marshal(tool.InputSchema)
				var output json.RawMessage
				if tool.OutputSchema != nil {
					output, _ = json.Marshal(tool.OutputSchema)
				}
				catalog.Tools = append(catalog.Tools, mcpTool{Name: tool.Name, Description: tool.Description,
					InputSchema: input, OutputSchema: output})
			}
			if result.NextCursor == "" {
				return nil
			}
			cursor = result.NextCursor
		}
	})
	return catalog, err
}

// callTool calls one tool of the server (Python StreamableHttpMcpClient.call_tool).
func (s *MCPServer) callTool(ctx context.Context, name string, arguments json.RawMessage) (*mcp.CallToolResult, error) {
	var result *mcp.CallToolResult
	err := s.mcpSession(ctx, s.StartupTimeout, func(ctx context.Context, session *mcp.ClientSession) error {
		callCtx, cancel := context.WithTimeout(ctx, s.ToolTimeout)
		defer cancel()
		var args map[string]any
		if len(arguments) > 0 {
			if err := json.Unmarshal(arguments, &args); err != nil {
				return err
			}
		}
		if args == nil {
			args = map[string]any{}
		}
		called, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			var wire *jsonrpc.Error
			if errors.As(err, &wire) && wire.Message != "" && callCtx.Err() == nil {
				return &mcpError{reason: reasonRequestFailed, message: fmt.Sprintf("MCP request failed: McpError %d: %s", wire.Code, wire.Message)}
			}
			return err
		}
		result = called
		return nil
	})
	return result, err
}

// listFailureNotice is the notice of a server whose tools could not be listed (Python _list_failure_notice).
func (s *MCPServer) listFailureNotice(err error) Notice {
	var known *mcpError
	if !errors.As(err, &known) {
		return Notice{SourceID: s.ID, Public: s.Name + " tools are temporarily unavailable.",
			Context: s.Name + " tools are temporarily unavailable, so you cannot call them; they are checked again " +
				"on later user messages. Do not guess what they would return: tell the user that you cannot reach " +
				s.Name + " right now."}
	}
	return s.sourceNotice(fmt.Sprintf("%s tools are unavailable because %s (%s).", s.Name,
		unavailableBecause[known.reason], known.message), known.reason)
}

func (s *MCPServer) sourceNotice(message, reason string) Notice {
	return Notice{SourceID: s.ID, Public: message, Reason: reason, Context: message + " You cannot call them; they " +
		"are checked again when the user sends their next message. Do not guess what they would return: tell the " +
		"user that you cannot reach " + s.Name + " right now."}
}

// droppedToolsNotice names the tools left out for an input schema that is not an object (Python
// _dropped_tools_notice).
func (s *MCPServer) droppedToolsNotice(names []string) Notice {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = pyfmt.Repr(name)
	}
	listed := strings.Join(quoted, ", ")
	var message, rest string
	if len(names) == 1 {
		message = fmt.Sprintf(`%s tool %s is unavailable because the type of its input schema is not "object".`,
			s.Name, listed)
		rest = "it"
	} else {
		message = fmt.Sprintf(`%s tools %s are unavailable because the type of their input schemas is not "object".`,
			s.Name, listed)
		rest = "them"
	}
	return Notice{SourceID: s.ID, Public: message, Reason: ReasonToolSchemaNotObject,
		Context: fmt.Sprintf("%s You cannot call %s; the other %s tools work.", message, rest, s.Name)}
}

// typeIsNotObject reports whether a schema declares a type other than "object" (Python type_is_not_object).
func typeIsNotObject(schema json.RawMessage) bool {
	var decoded map[string]json.RawMessage
	if json.Unmarshal(schema, &decoded) != nil {
		return true
	}
	raw, ok := decoded["type"]
	if !ok {
		return false
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return single != "object"
	}
	var several []string
	if json.Unmarshal(raw, &several) == nil {
		return !slices.Contains(several, "object")
	}
	return true
}

// toolSpecs are the harness tools of a listed server (Python _build_provided_tools).
func (s *MCPServer) toolSpecs(catalog mcpCatalog, programmatic bool) ([]*harness.ToolSpec, *Notice) {
	group := NormalizeCoreToolIdentifier(s.Namespace)
	access := s.ModelAccess
	if !programmatic {
		access = AccessDirect
	}
	var dropped []string
	var specs []*harness.ToolSpec
	for _, tool := range catalog.Tools {
		if slices.Contains(s.DisabledTools, tool.Name) {
			continue
		}
		if typeIsNotObject(tool.InputSchema) {
			dropped = append(dropped, tool.Name)
			continue
		}
		spec := &harness.ToolSpec{ID: group + "." + NormalizeCoreToolIdentifier(tool.Name), Kind: "mcp",
			Description: tool.Description, InputSchema: tool.InputSchema, OutputSchema: tool.OutputSchema,
			Run: s.runner(tool.Name)}
		switch access {
		case AccessProgrammatic:
			spec.ModelName = NormalizeCoreToolIdentifier(tool.Name)
			spec.ProgrammaticOnly = true
		default:
			spec.ModelName = NormalizeCoreToolIdentifier(NormalizeSourceIdentifier(s.Name) + "_" + tool.Name)
			spec.AlsoProgrammatic = access == AccessBoth
		}
		specs = append(specs, spec)
	}
	if len(dropped) > 0 {
		notice := s.droppedToolsNotice(dropped)
		return specs, &notice
	}
	return specs, nil
}

// runner calls the remote tool name (Python _McpToolCallableAdapter).
func (s *MCPServer) runner(remote string) func(context.Context, harness.ToolInvocation) harness.ToolOutcome {
	return func(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
		result, err := s.callTool(ctx, remote, call.Arguments)
		if err != nil {
			var known *mcpError
			if errors.As(err, &known) && known.reason == reasonCredentialUnavailable {
				return harness.ErrorOutcome("mcp_credential_unavailable", known.message+". No request was sent to "+
					"the server. Do not guess what the tool would return.")
			}
			return harness.ErrorOutcome("mcp_tool_execution_failed", err.Error())
		}
		return mcpOutcome(result)
	}
}

// mcpOutcome turns a call's result into the harness's (Python build_mcp_tool_call_result).
func mcpOutcome(result *mcp.CallToolResult) harness.ToolOutcome {
	if result.IsError {
		var texts []string
		for _, block := range result.Content {
			if text, ok := block.(*mcp.TextContent); ok {
				texts = append(texts, text.Text)
			}
		}
		message := strings.Join(texts, "\n")
		if message == "" {
			message = "MCP tool returned an error"
		}
		return harness.ErrorOutcome("mcp_tool_execution_failed", message)
	}
	var content harness.Content
	for _, block := range result.Content {
		encoded, err := json.Marshal(block)
		if err != nil {
			continue
		}
		if _, ok := block.(*mcp.AudioContent); ok {
			encoded = harness.TextBlock("[The tool returned audio, which no completion provider takes; a new call " +
				"cannot show it to you either, so answer with what you have.]")
		}
		content = append(content, encoded)
	}
	outcome := harness.ToolOutcome{Content: content}
	if result.StructuredContent != nil {
		structured, err := json.Marshal(result.StructuredContent)
		if err == nil {
			outcome.StructuredContent = structured
			if len(content) == 0 {
				outcome.Content = harness.TextContent(harness.SpacedJSON(structured))
			}
		}
	}
	if outcome.Content == nil {
		outcome.Content = harness.Content{}
	}
	return outcome
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
