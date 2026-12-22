package mistral

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
)

// Connector is a connector of the connectors API (Python `client.beta.connectors.get_async` answer). Raw keeps
// the whole answer, since the server's connector union grows faster than the client.
type Connector struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Title           *string         `json:"title,omitempty"`
	Description     *string         `json:"description,omitempty"`
	IsAuthenticated *bool           `json:"is_authenticated,omitempty"`
	SystemPrompt    *string         `json:"system_prompt,omitempty"`
	IconURL         *string         `json:"icon_url,omitempty"`
	Raw             json.RawMessage `json:"-"`
}

// UnmarshalJSON decodes the connector and keeps the raw answer.
func (c *Connector) UnmarshalJSON(data []byte) error {
	type plain Connector
	if err := json.Unmarshal(data, (*plain)(c)); err != nil {
		return err
	}
	c.Raw = append(json.RawMessage(nil), data...)
	return nil
}

// GetConnector returns a connector by ID or name (GET /v1/connectors/{connector_id_or_name}).
func (c *Client) GetConnector(ctx context.Context, idOrName string, fetchUserData bool, opts ...RequestOption) (*Connector, error) {
	if fetchUserData {
		opts = append([]RequestOption{WithQuery("fetch_user_data", "true")}, opts...)
	}
	var connector Connector
	if err := c.Do(ctx, http.MethodGet, "/v1/connectors/"+PathEscape(idOrName), nil, &connector, opts...); err != nil {
		return nil, err
	}
	return &connector, nil
}

// ListConnectorToolsParams filters [Client.ListConnectorTools]; zero fields are not sent.
type ListConnectorToolsParams struct {
	CredentialsName string
	PageSize        int
	Refresh         bool
	Pretty          bool
}

// ListConnectorTools lists an MCP connector's tools (GET /v1/connectors/{connector_id_or_name}/tools). Each tool
// is an MCP tool definition kept as received.
func (c *Client) ListConnectorTools(ctx context.Context, idOrName string, params ListConnectorToolsParams, opts ...RequestOption) ([]json.RawMessage, error) {
	query := url.Values{}
	if params.CredentialsName != "" {
		query.Set("credentials_name", params.CredentialsName)
	}
	if params.PageSize > 0 {
		query.Set("page_size", strconv.Itoa(params.PageSize))
	}
	if params.Refresh {
		query.Set("refresh", "true")
	}
	if params.Pretty {
		query.Set("pretty", "true")
	}
	opts = append([]RequestOption{WithQueryValues(query)}, opts...)
	var tools []json.RawMessage
	if err := c.Do(ctx, http.MethodGet, "/v1/connectors/"+PathEscape(idOrName)+"/tools", nil, &tools, opts...); err != nil {
		return nil, err
	}
	return tools, nil
}

// ConnectorToolCallResult is the answer of a connector tool call: MCP content blocks kept as received.
type ConnectorToolCallResult struct {
	Content  []json.RawMessage          `json:"content"`
	Metadata *ConnectorToolCallMetadata `json:"metadata,omitempty"`
}

// ConnectorToolCallMetadata carries the MCP metadata of a tool call.
type ConnectorToolCallMetadata struct {
	MCPMeta *struct {
		IsError bool `json:"is_error"`
	} `json:"mcp_meta,omitempty"`
}

// IsError reports whether the tool reported an error.
func (r *ConnectorToolCallResult) IsError() bool {
	return r.Metadata != nil && r.Metadata.MCPMeta != nil && r.Metadata.MCPMeta.IsError
}

// Text joins the text of the result's text blocks.
func (r *ConnectorToolCallResult) Text() string {
	var text string
	for _, raw := range r.Content {
		var block struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &block) == nil && (block.Type == "" || block.Type == "text") {
			text += block.Text
		}
	}
	return text
}

// CallConnectorTool calls a tool of an MCP connector (POST /v1/connectors/{connector_id_or_name}/tools/{tool_name}/call).
func (c *Client) CallConnectorTool(ctx context.Context, idOrName, toolName string, arguments map[string]any, credentialsName string, opts ...RequestOption) (*ConnectorToolCallResult, error) {
	if credentialsName != "" {
		opts = append([]RequestOption{WithQuery("credentials_name", credentialsName)}, opts...)
	}
	if arguments == nil {
		arguments = map[string]any{}
	}
	body := map[string]any{"arguments": arguments}
	path := "/v1/connectors/" + PathEscape(idOrName) + "/tools/" + PathEscape(toolName) + "/call"
	var result ConnectorToolCallResult
	if err := c.Do(ctx, http.MethodPost, path, body, &result, opts...); err != nil {
		return nil, err
	}
	return &result, nil
}

// BootstrapResponse is the answer of GET /v1/connectors/bootstrap; each connector is kept as received, since
// the SDK reads it leniently.
type BootstrapResponse struct {
	Connectors []json.RawMessage `json:"connectors"`
}

// BootstrapConnectors resolves the caller's MCP connectors and their tools in one request
// (GET /v1/connectors/bootstrap?supports_mcp=true&include_auth_actionable_connectors=true).
func (c *Client) BootstrapConnectors(ctx context.Context, builtinConnectors []string, opts ...RequestOption) (*BootstrapResponse, error) {
	query := url.Values{}
	query.Set("supports_mcp", "true")
	query.Set("include_auth_actionable_connectors", "true")
	for _, name := range builtinConnectors {
		query.Add("builtin_connectors", name)
	}
	opts = append([]RequestOption{WithQueryValues(query)}, opts...)
	var resp BootstrapResponse
	if err := c.Do(ctx, http.MethodGet, "/v1/connectors/bootstrap", nil, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ConnectorGatewayPath returns the MCP gateway path of a connector (`/v1/connectors-gateway/{id_or_name}/mcp`).
func ConnectorGatewayPath(idOrName string) string {
	return "/v1/connectors-gateway/" + PathEscape(idOrName) + "/mcp"
}
