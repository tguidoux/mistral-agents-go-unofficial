package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// ConnectorSlot is one connector the agent names (Python ConnectorSlot).
type ConnectorSlot struct {
	Name            string
	CredentialsName string
}

// ConnectorDiscovery is the agent's AllConnectors selection.
type ConnectorDiscovery struct {
	Exclude []string
	// MaxConnectors is 0 for no cap... unless Capped.
	MaxConnectors int
	Capped        bool
	// Cap keeps at most MaxConnectors of names, in catalog order; Candidates are the admitted names, in catalog
	// order.
	Cap        func(names []string) []string
	Candidates func(names []string) []string
}

// Connectors are the agent's Mistral connectors (Python MistralConnectorConfiguration).
type Connectors struct {
	Slots     []ConnectorSlot
	Discovery *ConnectorDiscovery
	// Interactive offers request_sign_in (auto_auth); off, a connector that is not signed in stays unusable.
	Interactive bool
	// Client is the Mistral client the connectors API is read with.
	Client func() (*mistral.Client, error)
}

// The statuses of a connector (Python MistralConnectorDescriptor.status).
const (
	statusAuthenticated   = "authenticated"
	statusUnauthenticated = "unauthenticated"
	statusUnsupported     = "unsupported"
	statusUnavailable     = "unavailable"
)

// The reasons of an unusable connector.
const (
	reasonUnsupportedMCP = "it exposes no MCP-compatible tool interface."
	reasonAPIFailed      = "the connectors API failed for it."
	reasonNotFound       = "no connector has this name."
	mcpNotSupported      = "Connector does not support MCP."
)

// connectorsSourceID is the source of the connector notices (Python MISTRAL_CONNECTORS_SOURCE_ID).
const connectorsSourceID = "mistral_connectors"

// connector is one connector of a session (Python MistralConnectorDescriptor).
type connector struct {
	// id is the authored or discovered name the model signs in with.
	id   string
	name string
	// apiID is the connector's ID in the connectors API.
	apiID           string
	status          string
	reason          string
	credentialsName string
	instructions    string
	tools           []mcpTool
	discovered      bool
}

// connectorAPI reads the connectors API (Python MistralConnectorApi).
type connectorAPI struct{ client *mistral.Client }

// bootstrapped is one connector of the bootstrap answer (Python BootstrappedConnector).
type bootstrapped struct {
	id, name     string
	ready        bool
	needsAuth    bool
	tools        []mcpTool
	instructions string
}

func (a connectorAPI) bootstrap(ctx context.Context) ([]bootstrapped, error) {
	var payload struct {
		Connectors []json.RawMessage `json:"connectors"`
	}
	query := url.Values{"supports_mcp": {"true"}, "include_auth_actionable_connectors": {"true"}}
	if err := a.client.Do(ctx, http.MethodGet, "/v1/connectors/bootstrap", nil, &payload,
		mistral.WithQueryValues(query)); err != nil {
		return nil, err
	}
	var out []bootstrapped
	for _, raw := range payload.Connectors {
		var row struct {
			ID     *string `json:"id"`
			Name   *string `json:"name"`
			Status *struct {
				IsReady bool `json:"is_ready"`
			} `json:"status"`
			AuthAction   json.RawMessage   `json:"auth_action"`
			Tools        []json.RawMessage `json:"tools"`
			SystemPrompt *string           `json:"system_prompt"`
		}
		if json.Unmarshal(raw, &row) != nil || row.ID == nil || row.Name == nil {
			continue
		}
		entry := bootstrapped{id: *row.ID, name: *row.Name, ready: row.Status != nil && row.Status.IsReady,
			needsAuth: bytes.HasPrefix(bytes.TrimSpace(row.AuthAction), []byte("{"))}
		if row.SystemPrompt != nil {
			entry.instructions = *row.SystemPrompt
		}
		for _, tool := range row.Tools {
			if parsed, ok := remoteTool(tool); ok {
				entry.tools = append(entry.tools, parsed)
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// remoteTool reads one tool the connectors API lists (Python McpRemoteToolDefinition).
func remoteTool(raw json.RawMessage) (mcpTool, bool) {
	var tool struct {
		Name         *string         `json:"name"`
		Description  string          `json:"description"`
		InputSchema  json.RawMessage `json:"inputSchema"`
		OutputSchema json.RawMessage `json:"outputSchema"`
	}
	if json.Unmarshal(raw, &tool) != nil || tool.Name == nil {
		return mcpTool{}, false
	}
	if len(tool.InputSchema) == 0 {
		tool.InputSchema = json.RawMessage(`{"type":"object"}`)
	}
	return mcpTool{Name: *tool.Name, Description: tool.Description, InputSchema: tool.InputSchema,
		OutputSchema: tool.OutputSchema}, true
}

// errNotFound is a connector name the connectors API does not know.
var errNotFound = errors.New("connector not found")

func (a connectorAPI) resolve(ctx context.Context, name string) (id, resolvedName, instructions string, err error) {
	var connector struct {
		ID           *string `json:"id"`
		Name         *string `json:"name"`
		SystemPrompt *string `json:"system_prompt"`
	}
	err = a.client.Do(ctx, http.MethodGet, "/v1/connectors/"+mistral.PathEscape(name), nil, &connector,
		mistral.WithQuery("fetch_user_data", "false"))
	var status *mistral.APIStatusError
	if errors.As(err, &status) && status.StatusCode == http.StatusNotFound {
		return "", "", "", errNotFound
	}
	if err != nil {
		return "", "", "", err
	}
	if connector.ID == nil || connector.Name == nil {
		return "", "", "", fmt.Errorf("Mistral returned an unsupported connector for %s", name)
	}
	if connector.SystemPrompt != nil {
		instructions = *connector.SystemPrompt
	}
	return *connector.ID, *connector.Name, instructions, nil
}

// errAuthRequired and errMCPNotSupported are the documented failures of a tool listing.
var (
	errAuthRequired    = errors.New("connector authentication required")
	errMCPNotSupported = errors.New(mcpNotSupported)
)

func (a connectorAPI) listTools(ctx context.Context, id, credentialsName string) ([]mcpTool, error) {
	query := url.Values{"page_size": {"100"}, "refresh": {"false"}, "pretty": {"false"}}
	if credentialsName != "" {
		query.Set("credentials_name", credentialsName)
	}
	var raws []json.RawMessage
	err := a.client.Do(ctx, http.MethodGet, "/v1/connectors/"+mistral.PathEscape(id)+"/tools", nil, &raws,
		mistral.WithQueryValues(query))
	var status *mistral.APIStatusError
	if errors.As(err, &status) {
		var detail struct {
			Detail *string `json:"detail"`
		}
		decoder := json.NewDecoder(bytes.NewReader(status.Body))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&detail) == nil && detail.Detail != nil {
			switch {
			case status.StatusCode == http.StatusUnauthorized:
				return nil, errAuthRequired
			case status.StatusCode == http.StatusBadRequest && *detail.Detail == mcpNotSupported:
				return nil, errMCPNotSupported
			}
		}
	}
	if err != nil {
		return nil, err
	}
	var tools []mcpTool
	for _, raw := range raws {
		tool, ok := remoteTool(raw)
		if !ok {
			return nil, fmt.Errorf("the connectors API listed a tool without a name")
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func (a connectorAPI) callTool(ctx context.Context, id, tool string, arguments json.RawMessage, credentialsName string) harness.ToolOutcome {
	if strings.ContainsAny(tool, "/?#") || tool == "." || tool == ".." {
		message := fmt.Sprintf("Connector tool %s cannot be called: its name would change the request path",
			pyfmt.Repr(tool))
		return harness.ErrorOutcome("mcp_tool_execution_failed", message)
	}
	var args map[string]any
	_ = json.Unmarshal(arguments, &args)
	if args == nil {
		args = map[string]any{}
	}
	result, err := a.client.CallConnectorTool(ctx, id, tool, args, credentialsName)
	if err != nil {
		return harness.ErrorOutcome("mcp_tool_execution_failed", err.Error())
	}
	var texts []string
	for _, raw := range result.Content {
		var block struct {
			Text *string `json:"text"`
		}
		if json.Unmarshal(raw, &block) == nil && block.Text != nil {
			texts = append(texts, *block.Text)
			continue
		}
		texts = append(texts, harness.SpacedJSON(raw))
	}
	text := strings.Join(texts, "\n")
	content := harness.Content{}
	if text != "" {
		content = harness.TextContent(text)
	}
	if result.IsError() {
		message := text
		if message == "" {
			message = fmt.Sprintf("Connector tool %s returned an error", pyfmt.Repr(tool))
		}
		outcome := harness.ErrorOutcome("mcp_tool_execution_failed", message)
		outcome.Content = content
		if text != "" {
			outcome.StructuredContent = structuredFromText(text)
		}
		return outcome
	}
	return harness.ToolOutcome{Content: content}
}

// structuredFromText is the JSON a text holds, or the text itself (Python _structured_content_from_text).
func structuredFromText(text string) json.RawMessage {
	if json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	encoded, _ := json.Marshal(text)
	return encoded
}

// describe lists the session's connectors (Python AgentsSdkConnectorResource.list_connectors).
func (c *Connectors) describe(ctx context.Context) ([]*connector, error) {
	client, err := c.Client()
	if err != nil {
		return nil, err
	}
	api := connectorAPI{client: client}
	var connectors []*connector
	var bootstrap []bootstrapped
	if c.Discovery != nil {
		bootstrap, err = api.bootstrap(ctx)
		if err != nil {
			return nil, err
		}
	}
	// The slots are probed together, as Python gathers them; the result keeps their order.
	described := make([]*connector, len(c.Slots))
	var wg sync.WaitGroup
	for i, slot := range c.Slots {
		wg.Add(1)
		go func() {
			defer wg.Done()
			described[i] = c.describeSlot(ctx, api, slot, bootstrap)
		}()
	}
	wg.Wait()
	connectors = append(connectors, described...)
	if c.Discovery != nil {
		connectors = append(connectors, c.discovered(bootstrap)...)
	}
	return connectors, nil
}

// describeSlot resolves and probes one named connector (Python _describe_slot).
func (c *Connectors) describeSlot(ctx context.Context, api connectorAPI, slot ConnectorSlot, bootstrap []bootstrapped) *connector {
	id, name, instructions, err := api.resolve(ctx, slot.Name)
	if errors.Is(err, errNotFound) {
		reason := reasonNotFound
		if matches := c.closeNames(ctx, api, slot.Name, bootstrap); len(matches) > 0 {
			quoted := make([]string, len(matches))
			for i, match := range matches {
				quoted[i] = pyfmt.Repr(match)
			}
			reason += " Did you mean " + strings.Join(quoted, " or ") + "?"
		}
		return &connector{id: slot.Name, name: slot.Name, status: statusUnsupported, reason: reason}
	}
	if err != nil {
		return &connector{id: slot.Name, name: slot.Name, status: statusUnavailable, reason: reasonAPIFailed}
	}
	tools, err := api.listTools(ctx, id, slot.CredentialsName)
	switch {
	case errors.Is(err, errAuthRequired):
		return &connector{id: slot.Name, name: name, apiID: id, status: statusUnauthenticated,
			credentialsName: slot.CredentialsName, instructions: instructions}
	case errors.Is(err, errMCPNotSupported):
		return &connector{id: slot.Name, name: name, status: statusUnsupported, reason: reasonUnsupportedMCP}
	case err != nil:
		return &connector{id: slot.Name, name: slot.Name, status: statusUnavailable, reason: reasonAPIFailed}
	}
	return &connector{id: slot.Name, name: name, apiID: id, status: statusAuthenticated,
		credentialsName: slot.CredentialsName, instructions: instructions, tools: tools}
}

// closeNames are the connector names a misspelled one was likely meant to be (Python _close_connector_names).
func (c *Connectors) closeNames(ctx context.Context, api connectorAPI, name string, bootstrap []bootstrapped) []string {
	if bootstrap == nil {
		listed, err := api.bootstrap(ctx)
		if err != nil {
			return nil
		}
		bootstrap = listed
	}
	byFolded := map[string][]string{}
	var folded []string
	for _, entry := range bootstrap {
		key := strings.ToLower(entry.name)
		if _, ok := byFolded[key]; !ok {
			folded = append(folded, key)
		}
		byFolded[key] = append(byFolded[key], entry.name)
	}
	var out []string
	for _, match := range closeMatches(strings.ToLower(name), folded, 3, 0.6) {
		candidates := slices.Clone(byFolded[match])
		slices.Sort(candidates)
		out = append(out, candidates...)
	}
	return out
}

// discovered are the connectors AllConnectors selects from the bootstrap answer (Python _discovered_descriptor and
// _capped_out).
func (c *Connectors) discovered(bootstrap []bootstrapped) []*connector {
	named := map[string]bool{}
	for _, slot := range c.Slots {
		named[slot.Name] = true
	}
	byName := map[string]bootstrapped{}
	var names []string
	for _, entry := range bootstrap {
		if named[entry.name] {
			continue
		}
		if _, ok := byName[entry.name]; !ok {
			byName[entry.name] = entry
			names = append(names, entry.name)
		}
	}
	candidates := c.Discovery.Candidates(names)
	cappedOut := map[string]bool{}
	if c.Discovery.Capped {
		var signedIn []string
		for _, name := range candidates {
			if !byName[name].needsAuth {
				signedIn = append(signedIn, name)
			}
		}
		kept := c.Discovery.Cap(signedIn)
		for _, name := range signedIn {
			if !slices.Contains(kept, name) {
				cappedOut[name] = true
			}
		}
		if len(kept) >= c.Discovery.MaxConnectors {
			for _, name := range candidates {
				if byName[name].needsAuth {
					cappedOut[name] = true
				}
			}
		}
	}
	var out []*connector
	for _, name := range candidates {
		if cappedOut[name] {
			continue
		}
		entry := byName[name]
		switch {
		case !entry.ready && !entry.needsAuth:
			out = append(out, &connector{id: name, name: entry.name, status: statusUnavailable, reason: reasonAPIFailed,
				discovered: true})
		case !entry.ready:
			out = append(out, &connector{id: name, name: entry.name, apiID: entry.id, status: statusUnauthenticated,
				discovered: true})
		default:
			out = append(out, &connector{id: name, name: entry.name, apiID: entry.id, status: statusAuthenticated,
				instructions: entry.instructions, tools: entry.tools, discovered: true})
		}
	}
	return out
}

// toolSpecs are the programmatic tools of an authenticated connector.
func (c *Connectors) toolSpecs(conn *connector) []*harness.ToolSpec {
	group := NormalizeCoreToolIdentifier(ConnectorNamespace(conn.name))
	var specs []*harness.ToolSpec
	for _, tool := range conn.tools {
		if typeIsNotObject(tool.InputSchema) {
			continue
		}
		function := NormalizeCoreToolIdentifier(tool.Name)
		remote, apiID, credentials := tool.Name, conn.apiID, conn.credentialsName
		specs = append(specs, &harness.ToolSpec{ID: group + "." + function, ModelName: function, Kind: "connector",
			Description: tool.Description, InputSchema: tool.InputSchema, OutputSchema: tool.OutputSchema,
			ProgrammaticOnly: true,
			Run: func(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
				client, err := c.Client()
				if err != nil {
					return harness.ErrorOutcome("mcp_tool_execution_failed", err.Error())
				}
				return connectorAPI{client: client}.callTool(ctx, apiID, remote, call.Arguments, credentials)
			}})
	}
	return specs
}

// notice is the notice of a connector the session cannot use (Python _connector_notice).
func (c *Connectors) notice(conn *connector) Notice {
	name := pyfmt.Repr(conn.name)
	notice := Notice{SourceID: connectorsSourceID + ":" + conn.id, Connector: conn.name, Status: conn.status}
	switch conn.status {
	case statusUnsupported:
		notice.Reason = conn.reason
		notice.Public = fmt.Sprintf("Connector %s is unavailable: %s", name, conn.reason)
		notice.Context = fmt.Sprintf("%s The tools of connector %s cannot be used in this session.", notice.Public, name)
	case statusUnavailable:
		notice.Reason = conn.reason
		notice.Public = fmt.Sprintf("Connector %s is temporarily unavailable: %s", name, conn.reason)
		notice.Context = notice.Public + " Its tools may come back later in this session."
	case statusUnauthenticated:
		notice.Public = fmt.Sprintf("Connector %s is not signed in.", name)
		if c.Interactive {
			notice.Context = fmt.Sprintf(`Connector %s is not signed in. Call request_sign_in with {"sources": `+
				`[{"type": "connector", "id": "%s"}]} to ask the user to sign in.`, name, conn.id)
		} else {
			notice.Context = fmt.Sprintf("Connector %s is not signed in, so its tools cannot be used in this session.",
				name)
		}
	}
	return notice
}

// notices are the notices of a session's connectors (Python prepare_mistral_connectors).
func (c *Connectors) notices(connectors []*connector) []Notice {
	var notices []Notice
	for _, conn := range connectors {
		if conn.status == statusAuthenticated {
			continue
		}
		if conn.status == statusUnauthenticated && c.Discovery != nil {
			continue
		}
		notices = append(notices, c.notice(conn))
	}
	return notices
}

// healthy are the recovery messages of the session's connectors (Python recovery_context).
func healthyConnectors(connectors []*connector) map[string]string {
	healthy := map[string]string{connectorsSourceID: "Connector information is available again."}
	for _, conn := range connectors {
		if conn.status == statusAuthenticated {
			healthy[connectorsSourceID+":"+conn.id] = fmt.Sprintf("Connector %s tools are now available.",
				pyfmt.Repr(conn.name))
		}
	}
	return healthy
}

// unavailableConnectorsCatalog is the notice of a connector listing that failed (Python _unavailable_catalog).
func unavailableConnectorsCatalog() Notice {
	return Notice{SourceID: connectorsSourceID, Public: "Mistral connector tools are temporarily unavailable.",
		Context: "Mistral connector tools are temporarily unavailable. They may come back later in this session."}
}
