package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sources"
)

var ctx = context.Background()

func mcpServer(t *testing.T, wrap func(http.Handler) http.Handler) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "get-weather", Description: "Weather.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`)},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "sunny " + string(req.Params.Arguments)}}}, nil
		})
	server.AddTool(&mcp.Tool{Name: "broken", Description: "Fails.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "it broke"}}}, nil
		})
	server.AddTool(&mcp.Tool{Name: "rejects", Description: "Rejects.", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return nil, &jsonrpc.Error{Code: -32001, Message: "nope"}
		})
	// The SDK's server refuses a schema that is not an object, so the listing is rewritten on its way out.
	server.AddTool(&mcp.Tool{Name: "listy", Description: "Array input.", InputSchema: json.RawMessage(`{"type":"object","title":"LISTY"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	var handler http.Handler = arraySchema(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	if wrap != nil {
		handler = wrap(handler)
	}
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	return httpServer.URL + "/mcp"
}

// arraySchema gives the tool titled LISTY an array input schema in the server's answers.
func arraySchema(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := httptest.NewRecorder()
		next.ServeHTTP(recorder, r)
		for key, values := range recorder.Header() {
			if key != "Content-Length" {
				w.Header()[key] = values
			}
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(bytes.ReplaceAll(recorder.Body.Bytes(), []byte(`"type":"object","title":"LISTY"`), []byte(`"type":"array"`)))
	})
}

func server(url, access string) *sources.MCPServer {
	return &sources.MCPServer{Key: "My Server", ID: "My Server", Name: "My Server", Namespace: "My Server", URL: url,
		ModelAccess: access, StartupTimeout: 5 * time.Second, ToolTimeout: 5 * time.Second}
}

func names(tools []*harness.ToolSpec) []string {
	var out []string
	for _, tool := range tools {
		out = append(out, tool.ID+"="+tool.ModelName)
	}
	return out
}

func TestMCPToolNamesFollowModelAccess(t *testing.T) {
	url := mcpServer(t, nil)
	for access, want := range map[string][]string{
		// In the server's order: the SDK's server lists its tools by name.
		sources.AccessDirect:       {"My_Server.broken=my_server_broken", "My_Server.get_weather=my_server_get_weather", "My_Server.rejects=my_server_rejects"},
		sources.AccessProgrammatic: {"My_Server.broken=broken", "My_Server.get_weather=get_weather", "My_Server.rejects=rejects"},
	} {
		set := sources.New(sources.Config{MCPs: []*sources.MCPServer{server(url, access)}, Programmatic: true})
		update, err := set.Prepare(ctx, "s1")
		require.NoError(t, err)
		assert.Equal(t, want, names(set.Tools("s1")), access)
		// The tool whose input schema is not an object is left out, behind a notice that names it.
		require.Len(t, update.Notices, 1)
		assert.Equal(t, `My Server tool 'listy' is unavailable because the type of its input schema is not "object".`,
			update.Notices[0].Message)
		assert.Equal(t, map[string]any{"source_id": "My Server", "reason": "tool_schema_not_object"}, update.Notices[0].Details)
		assert.False(t, sources.LeftOutSource(update.Notices[0].Details))
	}
	// Programmatic tool calling off makes every tool direct.
	set := sources.New(sources.Config{MCPs: []*sources.MCPServer{server(url, sources.AccessProgrammatic)}})
	_, err := set.Prepare(ctx, "s1")
	require.NoError(t, err)
	for _, tool := range set.Tools("s1") {
		assert.False(t, tool.ProgrammaticOnly, tool.ID)
	}
}

func TestMCPToolCallOutcomes(t *testing.T) {
	url := mcpServer(t, nil)
	set := sources.New(sources.Config{MCPs: []*sources.MCPServer{server(url, sources.AccessDirect)}, Programmatic: true})
	_, err := set.Prepare(ctx, "s1")
	require.NoError(t, err)
	byName := map[string]*harness.ToolSpec{}
	for _, tool := range set.Tools("s1") {
		byName[tool.ModelName] = tool
	}
	outcome := byName["my_server_get_weather"].Run(ctx, harness.ToolInvocation{Arguments: json.RawMessage(`{"city":"Paris"}`)})
	assert.False(t, outcome.IsError)
	assert.Equal(t, `sunny {"city":"Paris"}`, outcome.Content.Text())
	outcome = byName["my_server_broken"].Run(ctx, harness.ToolInvocation{Arguments: json.RawMessage(`{}`)})
	require.NotNil(t, outcome.Error)
	assert.Equal(t, "mcp_tool_execution_failed", outcome.Error.Code)
	assert.Equal(t, "it broke", outcome.Error.Message)
	outcome = byName["my_server_rejects"].Run(ctx, harness.ToolInvocation{Arguments: json.RawMessage(`{}`)})
	require.NotNil(t, outcome.Error)
	assert.Equal(t, "MCP request failed: McpError -32001: nope", outcome.Error.Message)
}

func TestMCPListFailuresAreClassifiedAsPython(t *testing.T) {
	refuse := func(status int, challenge string) func(http.Handler) http.Handler {
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if challenge != "" {
					w.Header().Set("WWW-Authenticate", challenge)
				}
				w.WriteHeader(status)
			})
		}
	}
	t.Setenv("MCP_TOK", "Bearer t")
	oauth := `Bearer resource_metadata="https://example.com/.well-known/oauth-protected-resource"`
	cases := []struct {
		wrap    func(http.Handler) http.Handler
		headers map[string]string
		message string
	}{
		{refuse(401, ""), nil, "My Server tools are unavailable because the server rejected the credential (MCP request " +
			"failed: HTTP 401 Unauthorized)."},
		{refuse(403, ""), nil, "My Server tools are unavailable because the server rejected the credential (MCP request " +
			"failed: HTTP 403 Forbidden)."},
		{refuse(401, oauth), nil, "My Server tools are unavailable because the server asks for OAuth sign-in and this " +
			"source sent no credential; send a token if the server takes one, or connect it as a Connector (MCP request " +
			"failed: HTTP 401 Unauthorized)."},
		{refuse(401, oauth), map[string]string{"Authorization": "MCP_TOK"}, "My Server tools are unavailable because " +
			"the server rejected the credential (MCP request failed: HTTP 401 Unauthorized; the server also accepts " +
			"OAuth sign-in)."},
		{refuse(500, ""), nil, "My Server tools are unavailable because the server request failed (MCP request failed: " +
			"McpError -32603)."},
		{nil, map[string]string{"Authorization": "MCP_UNSET_VARIABLE"}, "My Server tools are unavailable because its " +
			"credential is not available (MCP source 'My Server': environment variable MCP_UNSET_VARIABLE is unset or " +
			"empty here)."},
	}
	for _, c := range cases {
		source := server(mcpServer(t, c.wrap), sources.AccessDirect)
		source.AuthHeaderEnvVars = c.headers
		set := sources.New(sources.Config{MCPs: []*sources.MCPServer{source}, Programmatic: true})
		update, err := set.Prepare(ctx, "s1")
		require.NoError(t, err)
		require.Len(t, update.Notices, 1)
		assert.Equal(t, c.message, update.Notices[0].Message)
		assert.True(t, sources.LeftOutSource(update.Notices[0].Details))
		assert.Empty(t, set.Tools("s1"))
	}
}

func TestMCPRecoveryIsReported(t *testing.T) {
	up := false
	url := mcpServer(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !up {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	set := sources.New(sources.Config{MCPs: []*sources.MCPServer{server(url, sources.AccessDirect)}, Programmatic: true})
	update, err := set.Prepare(ctx, "s1")
	require.NoError(t, err)
	assert.True(t, update.AtStart)
	require.Len(t, update.Context, 1)
	// Still failing: the notice is not shown again.
	update, err = set.Prepare(ctx, "s1")
	require.NoError(t, err)
	assert.False(t, update.AtStart)
	assert.Empty(t, update.Notices)
	assert.Empty(t, update.Context)
	up = true
	update, err = set.Prepare(ctx, "s1")
	require.NoError(t, err)
	// The recovery and the notice still standing are one message, as Python joins them.
	assert.Equal(t, []harness.SourceContext{{SourceID: "My Server", Text: "My Server tools are available again. My " +
		`Server tool 'listy' is unavailable because the type of its input schema is not "object". You cannot call it; ` +
		"the other My Server tools work."}}, update.Context)
	assert.NotEmpty(t, set.Tools("s1"))
}

func TestStrictSourcesSetting(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "false": false, "off": false, "no": false, "1": true, "yes": true} {
		t.Setenv(sources.StrictSourcesEnv, value)
		assert.Equal(t, want, sources.StrictSources(), value)
	}
}
