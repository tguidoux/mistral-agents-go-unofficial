package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The remote API (Python Agent.load_from, agents.Client, agents.list_sessions and Agent.load_session): a
// handle to a deployed agent, the client its sessions send through, and the listing of deployed sessions.
// The transport itself lives in internal/transport/remote, which registers as the backend.

// RemoteDeployment is the routing and authentication of one deployed agent handle (Python
// RemoteAgentDeployment): the control plane, the API key, and the agent by name or by ID.
type RemoteDeployment struct {
	// ServerURL is the URL of the Agents control plane.
	ServerURL string
	// APIKey authenticates each request.
	APIKey string
	// AgentDeploymentID starts sessions on that agent version, when set.
	AgentDeploymentID string
	// AgentDeploymentName is the name the agent was deployed under, when set.
	AgentDeploymentName string
	// StartupTimeout bounds how long a session start waits for the session to be ready; 0 for 120s.
	StartupTimeout time.Duration
	// ReconnectBudget bounds how long a dropped event stream is reconnected; 0 for 60s.
	ReconnectBudget time.Duration
	// ContentKey seals and opens the content of encrypted Sessions; nil for plain ones. Experimental.
	ContentKey RemoteContentKey
	// HTTPClient is the client requests go through; nil for the default.
	HTTPClient *http.Client
}

// RemoteContentKey seals and opens the content of encrypted Sessions (internal/transport/remote.ContentKey).
type RemoteContentKey interface {
	Seal(value any) (json.RawMessage, error)
	Open(sealed json.RawMessage) (any, error)
}

// RemoteBackend builds the transport of a remote deployment. internal/transport/remote registers itself.
type RemoteBackend interface {
	// NewTransport returns a transport to the deployment's control plane, bound to no session.
	NewTransport(deployment *RemoteDeployment) (Transport, error)
	// UploadFile uploads one file as the deployment's caller and returns its resource link.
	UploadFile(ctx context.Context, deployment *RemoteDeployment, source any, options UploadOptions) (ResourceLinkContentBlock, error)
}

var (
	remoteBackendMu sync.Mutex
	remoteBackend   RemoteBackend
)

// RegisterRemoteBackend registers the transport of deployed agents. internal/transport/remote calls it.
func RegisterRemoteBackend(backend RemoteBackend) {
	remoteBackendMu.Lock()
	defer remoteBackendMu.Unlock()
	remoteBackend = backend
}

func backend() (RemoteBackend, error) {
	remoteBackendMu.Lock()
	defer remoteBackendMu.Unlock()
	if remoteBackend == nil {
		return nil, NewSdkError("the remote transport is not registered: import github.com/tguidoux/" +
			"mistral-agents-go-unofficial/agents/remote")
	}
	return remoteBackend, nil
}

// LoadFromOptions are the arguments of LoadFrom.
type LoadFromOptions struct {
	// AgentName is the name the agent was deployed under. Pass exactly one of AgentName or AgentID.
	AgentName string
	// AgentID is the ID of one version of the deployed agent, a UUID. Each session runs that version, even
	// when the agent's name resolves to another one.
	AgentID string
	// ServerURL is the Mistral API root, as NewClient takes it.
	ServerURL string
	// APIKey is the API key, as NewClient takes it.
	APIKey string
	// Client is the client the agent and its sessions send their requests through. Pass either Client or
	// ServerURL and APIKey, not both.
	Client *Client
}

// LoadFrom builds a lazy handle to a deployed agent, by its name or its ID (Python Agent.load_from). The
// handle's sessions run on the agent the control plane serves; to continue one, bind a handle to it with
// Agent.Session. Without Client, ServerURL and APIKey build one with no shared connection pool.
func LoadFrom(options LoadFromOptions) (*Agent, error) {
	if (options.AgentName == "") == (options.AgentID == "") {
		return nil, NewSdkError("Pass exactly one of agent_name or agent_id")
	}
	if options.AgentID != "" && !isUUIDString(options.AgentID) {
		return nil, NewSdkError("agent_id must be a UUID")
	}
	if options.Client != nil && (options.ServerURL != "" || options.APIKey != "") {
		return nil, NewSdkError("Pass client= or server_url= and api_key=, not both: the client has its own")
	}
	client := options.Client
	if client == nil {
		var err error
		client, err = NewClient(ClientOptions{APIKey: options.APIKey, ServerURL: options.ServerURL})
		if err != nil {
			return nil, err
		}
	}
	agent, err := build(defaultRemoteModel, nil)
	if err != nil {
		return nil, err
	}
	agent.name = DefaultAgentName
	if options.AgentName != "" {
		agent.name = options.AgentName
	}
	agent.remote = client.deployment(options.AgentID, options.AgentName)
	return agent, nil
}

// defaultRemoteModel is the model a remote handle names: the deployed agent's own settings decide.
const defaultRemoteModel = "mistral-latest"

// Remote is the deployment the agent's sessions run on, or nil for an agent that runs in-process.
func (a *Agent) Remote() *RemoteDeployment { return a.remote }

// remoteTransport is a fresh transport to the agent's deployment: a handle binds a new one for each session.
func (a *Agent) remoteTransport() (Transport, error) {
	b, err := backend()
	if err != nil {
		return nil, err
	}
	return b.NewTransport(a.remote)
}

// UploadFile uploads one file as the deployment's caller and returns its upload://agents/<id> link, to put in
// a message to a session of this agent (Python remote_transport.upload_file). source is a path, a []byte or
// an io.Reader.
func (a *Agent) UploadFile(ctx context.Context, source any, options UploadOptions) (ResourceLinkContentBlock, error) {
	if a.remote == nil {
		return ResourceLinkContentBlock{}, NewUnsupportedSessionProcedureError("upload_file", "local",
			"only local sessions embed files in this version")
	}
	b, err := backend()
	if err != nil {
		return ResourceLinkContentBlock{}, err
	}
	return b.UploadFile(ctx, a.remote, source, options)
}

// closeTransport releases a transport's connections when it has any to release.
func closeTransport(transport Transport) {
	if closer, ok := transport.(interface{ Close() }); ok {
		closer.Close()
	}
}

// deployment is the routing of an agent's handle on this client's control plane, sending through it.
func (c *Client) deployment(agentID, agentName string) *RemoteDeployment {
	return &RemoteDeployment{ServerURL: c.agentsURL, APIKey: c.apiKey, AgentDeploymentID: agentID,
		AgentDeploymentName: agentName, ContentKey: c.contentKey, HTTPClient: c.http}
}

// ListSessions lists the sessions the client reaches, newest first: the deployed sessions of its API key
// when the client has a control plane, else those of its local runtime (Python Client.list_sessions).
func (c *Client) ListSessions(ctx context.Context, params ListSessionsParams) ([]SessionInfo, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	if c.local {
		return c.runtime.ListSessions(ctx, params)
	}
	b, err := backend()
	if err != nil {
		return nil, err
	}
	transport, err := b.NewTransport(c.deployment("", ""))
	if err != nil {
		return nil, err
	}
	defer closeTransport(transport)
	return transport.ListSessions(ctx, params)
}

// Session returns the handle of one of the client's deployed sessions by its ID, without the agent's code or
// name (Python Agent.load_session). It sends nothing: the first call through the handle returns
// SessionNotFoundError for an unknown ID.
func (c *Client) Session(sessionID string, opts ...RunOption) (*Session, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	config := newRunConfig(opts)
	if c.local {
		transport := c.runtime.Transport()
		sessionConfig := &runConfig{onApproval: config.onApproval, onSignIn: config.onSignIn,
			onClientTool: config.onClientTool}
		return &Session{id: sessionID, transport: transport, config: sessionConfig}, nil
	}
	b, err := backend()
	if err != nil {
		return nil, err
	}
	transport, err := b.NewTransport(c.deployment("", ""))
	if err != nil {
		return nil, err
	}
	sessionConfig := &runConfig{onApproval: config.onApproval, onSignIn: config.onSignIn,
		onClientTool: config.onClientTool}
	return &Session{id: sessionID, transport: transport, config: sessionConfig, closer: transport.(interface{ Close() })}, nil
}

// CreateSession starts a session of the deployed agent named by agentID or agentName, exactly one, and
// returns its handle (Python Agent.start_session on a loaded agent).
func (c *Client) CreateSession(ctx context.Context, agentID, agentName string, opts ...RunOption) (*Session, error) {
	if (agentID == "") == (agentName == "") {
		return nil, NewSdkError("Pass exactly one of agent_id or agent_name")
	}
	agent, err := LoadFrom(LoadFromOptions{AgentID: agentID, AgentName: agentName, Client: c})
	if err != nil {
		return nil, err
	}
	return agent.StartSession(ctx, opts...)
}

// Sessions iterates over the client's sessions, newest first, reading pages as they are needed.
func (c *Client) Sessions(ctx context.Context, params ListSessionsParams) iter.Seq2[SessionInfo, error] {
	return func(yield func(SessionInfo, error) bool) {
		infos, err := c.ListSessions(ctx, params)
		if err != nil {
			yield(SessionInfo{}, err)
			return
		}
		for _, info := range infos {
			if !yield(info, nil) {
				return
			}
		}
	}
}

// ListSessionsOn lists the sessions of a host, newest first (Python agents.list_sessions). host "deployed"
// lists the deployed sessions of your API key, through client or a default one from the environment; host
// "local" lists those of the local runtime, as ListSessions does.
func ListSessionsOn(ctx context.Context, params ListSessionsParams, host string, client *Client) ([]SessionInfo, error) {
	switch host {
	case "", "deployed":
		if client == nil {
			var err error
			client, err = NewClient(ClientOptions{})
			if err != nil {
				return nil, err
			}
		}
		return client.ListSessions(ctx, params)
	case "local":
		if client != nil {
			return nil, NewSdkError(`client= lists deployed sessions; host="local" takes no client`)
		}
		return DefaultLocalRuntime().ListSessions(ctx, params)
	}
	return nil, NewSdkError(fmt.Sprintf("host must be 'deployed' or 'local', got %s", pyfmt.Repr(host)))
}

// LoadSession reattaches to a durable session by its ID alone, without the agent's code or name (Python
// Agent.load_session).
//
// Deprecated: use LoadFrom(LoadFromOptions{AgentName: name, ...}) and then Session(id), as Python deprecates
// Agent.load_session for Agent.load_from(agent_name=...).session(session_id).
func LoadSession(ctx context.Context, sessionID string, serverURL, apiKey string, client *Client, opts ...RunOption) (*Session, error) {
	if client == nil {
		if serverURL != "" || apiKey != "" {
			var err error
			client, err = NewClient(ClientOptions{APIKey: apiKey, ServerURL: serverURL})
			if err != nil {
				return nil, err
			}
		} else {
			var err error
			client, err = NewClient(ClientOptions{})
			if err != nil {
				return nil, err
			}
		}
	} else if serverURL != "" || apiKey != "" {
		return nil, NewSdkError("Pass client= or server_url= and api_key=, not both: the client has its own")
	}
	session, err := client.Session(sessionID, opts...)
	if err != nil {
		return nil, err
	}
	if err := session.open(ctx); err != nil {
		return nil, err
	}
	return session, nil
}

func isUUIDString(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for i, r := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}
