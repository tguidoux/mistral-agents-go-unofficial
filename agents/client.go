package agents

import (
	"context"
	"os"
	"strings"
)

// Client mirrors vibe_agents.sdk.client.api_client.Client: a connection to the Mistral API with one API key, for
// deployed agents. This phase runs agents in-process only, so a Client lists the sessions of its local runtime;
// Agent.LoadFrom and the remote transport (a Transport over the Agents API) come in a later phase.
type Client struct {
	apiKey    string
	serverURL string
	agentsURL string
	runtime   *LocalRuntime
}

// ClientOptions are the arguments of NewClient.
type ClientOptions struct {
	// APIKey defaults to MISTRAL_API_KEY.
	APIKey string
	// ServerURL defaults to MISTRAL_API_URL, else https://api.mistral.ai.
	ServerURL string
	// AgentsURL defaults to ServerURL + "/v2/agents".
	AgentsURL string
	// Runtime is the local runtime the client reads; nil for DefaultLocalRuntime.
	Runtime *LocalRuntime
}

// NewClient returns a client, or SdkError without an API key from the options or the environment.
func NewClient(options ClientOptions) (*Client, error) {
	key := options.APIKey
	if key == "" {
		key = os.Getenv("MISTRAL_API_KEY")
	}
	if key == "" {
		return nil, NewSdkError("Client needs an API key: pass api_key or set MISTRAL_API_KEY")
	}
	server := options.ServerURL
	if server == "" {
		server = os.Getenv("MISTRAL_API_URL")
	}
	if server == "" {
		server = "https://api.mistral.ai"
	}
	server = strings.TrimRight(server, "/")
	agents := options.AgentsURL
	if agents == "" {
		agents = server + "/v2/agents"
	}
	runtime := options.Runtime
	if runtime == nil {
		runtime = DefaultLocalRuntime()
	}
	return &Client{apiKey: key, serverURL: server, agentsURL: strings.TrimRight(agents, "/"), runtime: runtime}, nil
}

// ServerURL is the Mistral API root.
func (c *Client) ServerURL() string { return c.serverURL }

// AgentsURL is the URL of the agents endpoints of the Mistral API.
func (c *Client) AgentsURL() string { return c.agentsURL }

// ListSessions lists the sessions the client reaches, newest first: in this phase, those of its local runtime.
func (c *Client) ListSessions(ctx context.Context, params ListSessionsParams) ([]SessionInfo, error) {
	return c.runtime.ListSessions(ctx, params)
}

// Close releases the client.
func (c *Client) Close() error { return nil }
