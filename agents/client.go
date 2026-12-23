package agents

import (
	"net/http"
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
	// local is true for a client that reaches no control plane, so it lists its local runtime's sessions.
	local bool
	// contentKey seals and opens the content of encrypted Sessions; nil for plain ones.
	contentKey RemoteContentKey
	// http is the client requests go through; nil for the default.
	http   *http.Client
	closed bool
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
	// ContentEncryptionKey is the hex AES key of encrypted Sessions. Experimental.
	ContentEncryptionKey string
	// ContentEncryptionPreviousKey opens what the key before a rotation sealed. Experimental.
	ContentEncryptionPreviousKey string
	// HTTPClient is the client requests go through; nil for the default.
	HTTPClient *http.Client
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
		if options.ServerURL == "" && os.Getenv("MISTRAL_API_URL") == "" {
			// Without server_url, the setting's own default is root + /v2/agents, so the client and the CLI
			// resolve the same control plane (Python ControlPlaneSettings).
			if configured := strings.TrimSpace(os.Getenv("AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL")); configured != "" {
				agents = configured
			} else {
				agents = server + "/v2/agents"
			}
		} else {
			agents = server + "/v2/agents"
		}
	}
	runtime := options.Runtime
	if runtime == nil {
		runtime = DefaultLocalRuntime()
	}
	if options.ContentEncryptionPreviousKey != "" && options.ContentEncryptionKey == "" {
		return nil, NewSdkError("content_encryption_previous_key= needs content_encryption_key=")
	}
	client := &Client{apiKey: key, serverURL: server, agentsURL: strings.TrimRight(agents, "/"), runtime: runtime,
		http: options.HTTPClient, local: options.Runtime != nil}
	if options.ContentEncryptionKey != "" {
		if key, err := NewRemoteContentKey(options.ContentEncryptionKey, options.ContentEncryptionPreviousKey); err != nil {
			return nil, err
		} else {
			client.contentKey = key
		}
	}
	return client, nil
}

// checkOpen refuses a closed client.
func (c *Client) checkOpen() error {
	if c.closed {
		return NewSdkError("This agents.Client is closed: create a new one")
	}
	return nil
}

// NewRemoteContentKey returns the key of encrypted Sessions from hex AES keys, or SdkError when main is not
// a hex AES key of 16, 24 or 32 bytes. The backend registers how; without one, the key is refused.
func NewRemoteContentKey(main, previous string) (RemoteContentKey, error) {
	b, err := backend()
	if err != nil {
		return nil, err
	}
	keyer, ok := b.(RemoteContentKeyer)
	if !ok {
		return nil, NewSdkError("the remote backend builds no content key")
	}
	return keyer.NewContentKey(main, previous)
}

// RemoteContentKeyer is a RemoteBackend that builds the key of encrypted Sessions.
type RemoteContentKeyer interface {
	NewContentKey(main, previous string) (RemoteContentKey, error)
}

// ServerURL is the Mistral API root.
func (c *Client) ServerURL() string { return c.serverURL }

// AgentsURL is the URL of the agents endpoints of the Mistral API.
func (c *Client) AgentsURL() string { return c.agentsURL }

// Close releases the client.
func (c *Client) Close() error {
	c.closed = true
	return nil
}
