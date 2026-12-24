package remote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// Deployment is the routing and authentication of one agent deployment handle (Python RemoteAgentDeployment).
type Deployment struct {
	// ServerURL is the URL of the Agents control plane.
	ServerURL string
	// APIKey authenticates each request.
	APIKey string
	// AgentDeploymentID starts sessions on that agent version, when set.
	AgentDeploymentID string
	// AgentDeploymentName is the name the agent was deployed under, when set.
	AgentDeploymentName string
	// HTTPClient is the client requests go through; nil for the default.
	HTTPClient *http.Client
	// StartupTimeoutSeconds bounds how long a session start waits for the session to be ready; 0 for 120.
	StartupTimeoutSeconds float64
	// ReconnectBudgetSeconds bounds how long a dropped event stream is reconnected; 0 for 60.
	ReconnectBudgetSeconds float64
	// ContentKey is the key of encrypted Sessions: every Session started through this deployment is encrypted,
	// and what it sends is sealed and what it reads is opened with it. Experimental; nil for plain Sessions.
	ContentKey *ContentKey

	mu                       sync.Mutex
	unservedRoutes           map[unservedRoute]bool
	listedControllerFeatures map[string]bool
}

type unservedRoute struct {
	sessionID string
	route     sessionsclient.ProcedureRoute
}

// NewDeployment returns the deployment of an agent, by its name or its ID.
func NewDeployment(serverURL, apiKey, agentID, agentName string) (*Deployment, error) {
	if agentID != "" && agentName != "" {
		return nil, agents.NewSdkError("Remote Agent Deployment takes an id or a name, not both")
	}
	if strings.TrimSpace(serverURL) == "" {
		return nil, agents.NewSdkError("Remote Agent Deployment server_url must not be blank")
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, agents.NewSdkError("Remote Agent Deployment api_key must not be blank")
	}
	return &Deployment{ServerURL: strings.TrimRight(serverURL, "/"), APIKey: apiKey, AgentDeploymentID: agentID,
		AgentDeploymentName: agentName, unservedRoutes: map[unservedRoute]bool{},
		listedControllerFeatures: map[string]bool{}}, nil
}

// Transport drives the sessions of a deployed agent over the Agents API (Python VibeAgentsSessionTransport).
// It implements agents.Transport, so Session and Turn work on a remote session as they do in-process.
type Transport struct {
	deployment *Deployment
	// sessionID is the session this transport is bound to, or "" for the control plane's catalog.
	sessionID string
	sessions  *sessionsclient.Client

	mu               sync.Mutex
	sessionV1Checked bool
	contentEncrypted *bool
	refusedTurnIDs   map[string]bool
	noCallbacksTree  bool
	// startupTimeoutOverride bounds a session start's wait for the session to be ready, when set.
	startupTimeoutOverride *time.Duration
	// reconnectBudget bounds how long a dropped event stream is reconnected, when set.
	reconnectBudget *time.Duration
	// streamLost is the lost-stream error the next Watch returns, after a watch gave up reconnecting.
	streamLost     error
	readProjection *projection
	// readSeen are the frames a reader was given, so Watch reports only a change after them.
	readSeen map[string]bool
	closed   bool
}

// NewTransport returns a transport to the control plane of deployment, bound to no session.
func NewTransport(deployment *Deployment) (*Transport, error) {
	sessions, err := sessionsclient.New(deployment.ServerURL, deployment.APIKey, deployment.HTTPClient)
	if err != nil {
		return nil, agents.NewSdkError(err.Error())
	}
	return &Transport{deployment: deployment, sessions: sessions, refusedTurnIDs: map[string]bool{}}, nil
}

// Bind returns a transport to the remote session sessionID, without asking the control plane. An ID the control
// plane does not know binds too: the first read returns SessionNotFoundError.
func (t *Transport) Bind(sessionID string) *Transport {
	bound := &Transport{deployment: t.deployment, sessionID: sessionID, sessions: t.sessions,
		refusedTurnIDs: map[string]bool{}}
	return bound
}

// Backend is "vibe_agents".
func (t *Transport) Backend() string { return "vibe_agents" }

// Close releases the transport's connections.
func (t *Transport) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.closed = true
	t.sessions.Close()
}

// requireSessionID is the bound session's ID.
func (t *Transport) requireSessionID() (string, error) {
	if t.sessionID == "" {
		return "", agents.NewAgentsError("Remote Session transport is not attached")
	}
	return t.sessionID, nil
}

// Open makes sessionID ready for calls. A saved session reopens; an unknown one returns SessionNotFoundError.
func (t *Transport) Open(ctx context.Context, _ *agents.Agent, sessionID string) error {
	if t.closed {
		return agents.NewAgentsError("Remote Session transport is closed")
	}
	if !isUUID(sessionID) {
		return agents.NewSdkError(fmt.Sprintf("Remote Session id must be a UUID: %s", pyfmt.Repr(sessionID)))
	}
	// The handle that calls Open keeps this transport, so the session it opens is bound here.
	t.mu.Lock()
	t.sessionID = sessionID
	t.mu.Unlock()
	product, err := t.readBoundSession(ctx)
	if err != nil {
		return err
	}
	// A session's protocol is fixed at creation: one in the legacy task protocol cannot be read.
	projection, err := NewProjection(product, t.refusedTurnIDs)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.readProjection = projection
	t.sessionV1Checked = true
	t.mu.Unlock()
	return nil
}

// readBoundSession reads the row of the bound session (Python _read_bound_session). Binding never checked that
// the session exists, so a 404 here means the control plane does not know it.
func (t *Transport) readBoundSession(ctx context.Context) (*sessionsclient.AgentSessionResponse, error) {
	if t.sessionID == "" {
		return nil, agents.NewAgentsError("Remote Session transport is not attached")
	}
	product, err := t.sessions.GetSession(ctx, t.sessionID)
	if err != nil {
		var apiErr *vibehttp.APIResponseError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, agents.NewSessionNotFoundError(t.sessionID, vibehttp.DetailMessage(apiErr.Detail))
		}
		return nil, publicError(err)
	}
	if t.deployment.ContentKey != nil && !product.ContentEncrypted {
		// A client with the key talks only to encrypted Sessions, so nothing it sends goes out in clear. The
		// same error as the Agents API's refusal of this mistake.
		return nil, &agents.SessionEncryptionMismatchError{AgentsError: agents.AgentsError{Message: fmt.Sprintf(
			"The Session %s is not encrypted: a client with an encryption key takes only encrypted Sessions",
			t.sessionID)}}
	}
	t.mu.Lock()
	encrypted := product.ContentEncrypted
	t.contentEncrypted = &encrypted
	t.mu.Unlock()
	return product, nil
}

// SessionInfo reads the session's description.
func (t *Transport) SessionInfo(ctx context.Context, sessionID string) (agents.SessionInfo, error) {
	if err := t.requireBound(sessionID); err != nil {
		return agents.SessionInfo{}, err
	}
	product, err := t.readBoundSession(ctx)
	if err != nil {
		return agents.SessionInfo{}, err
	}
	return sessionInfoOf(buildSessionFromProduct(product)), nil
}

// requireBound checks that the transport is bound to sessionID.
func (t *Transport) requireBound(sessionID string) error {
	if t.sessionID == "" {
		return agents.NewAgentsError("Remote Session transport is not attached")
	}
	if t.sessionID != sessionID {
		return agents.NewAgentsError(fmt.Sprintf("Transport is attached to %s, not %s", t.sessionID, sessionID))
	}
	return nil
}

// SetStreamIdleTimeout bounds how long an open event stream may send nothing, heartbeats included.
func (t *Transport) SetStreamIdleTimeout(idle time.Duration) { t.sessions.SetStreamIdleTimeout(idle) }
